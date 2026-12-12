package mcpauth

// The flow: authorization code with PKCE, for a client that is a command on
// somebody's machine.
//
// The operator's browser does the part only a person can do. Everything either
// side of that is here: the request the browser is sent off with, the loopback
// listener the answer comes back to, and the checks on that answer before the
// code in it is sent anywhere.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Settings is what an operator may say about one server's authorization: the
// `oauth` object of an `mcpServers` entry.
//
// The first four keys are spelled as Claude Code spells them in the same place,
// so an entry written for it means the same thing here. `clientMetadataUrl` is
// this client's own.
type Settings struct {
	// ClientID is a client the operator registered with the authorization
	// server by hand. It takes priority over every other way of getting one.
	ClientID string `json:"clientId,omitempty"`
	// CallbackPort fixes the port of the redirect address,
	// http://localhost:PORT/callback, for servers that want it registered
	// exactly. Zero picks a free one.
	CallbackPort int `json:"callbackPort,omitempty"`
	// AuthServerMetadataURL is where to read the authorization server's
	// metadata, for one that does not publish it where the standards say.
	AuthServerMetadataURL string `json:"authServerMetadataUrl,omitempty"`
	// Scopes replaces the scopes the server asked for.
	Scopes Scopes `json:"scopes,omitempty"`
	// ClientMetadataURL is an https address serving a client metadata document
	// that describes this client. Where the authorization server accepts those,
	// the address is the client id and nothing has to be registered.
	ClientMetadataURL string `json:"clientMetadataUrl,omitempty"`
}

// Scopes is a list of scopes, written either as one space-separated string or
// as an array.
type Scopes []string

func (s *Scopes) UnmarshalJSON(raw []byte) error {
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		*s = strings.Fields(one)
		return nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err != nil {
		return fmt.Errorf("\"scopes\" is neither a string nor a list of strings")
	}
	*s = many
	return nil
}

// Login is one run of the flow for one MCP server.
type Login struct {
	// ServerURL is the MCP server's address as configured, and Challenge what
	// it said when it refused a request without a token.
	ServerURL string
	Challenge Challenge
	Settings  Settings
	// ClientSecret goes with Settings.ClientID when that client is a
	// confidential one. It is not part of Settings because Settings is read
	// from a file that gets copied around.
	ClientSecret string
	Store        *Store

	// Show is handed the address the operator must open in a browser.
	Show func(authorizationURL string)
	// Pasted delivers redirect addresses entered by hand, for when the browser
	// that did the authorizing cannot reach this machine. May be nil.
	Pasted <-chan string
	// Notes receives the few lines worth saying while waiting. May be nil.
	Notes io.Writer
	// Wait bounds the browser step. Zero means five minutes.
	Wait time.Duration

	// HTTP is the client for metadata, registration and the token endpoint.
	// Nil uses one that does not follow redirects.
	HTTP *http.Client
}

// Result is what a login produced.
type Result struct {
	// Server is the canonical address the grant is filed under.
	Server string
	Grant  Grant
	// Client says how the client id was come by: "configured", "metadata
	// document", "registered" or "registered earlier".
	Client string
}

// AuthorizationError is an authorization server saying no, in the response it
// sent back through the browser.
type AuthorizationError struct {
	Code        string
	Description string
}

func (e *AuthorizationError) Error() string {
	if e.Description == "" {
		return "the authorization server refused: " + e.Code
	}
	return fmt.Sprintf("the authorization server refused: %s (%s)", e.Code, e.Description)
}

// TokenError is a token endpoint saying no.
type TokenError struct {
	Status      int
	Code        string
	Description string
}

func (e *TokenError) Error() string {
	switch {
	case e.Code == "":
		return fmt.Sprintf("the token endpoint answered %d", e.Status)
	case e.Description == "":
		return fmt.Sprintf("the token endpoint refused: %s", e.Code)
	}
	return fmt.Sprintf("the token endpoint refused: %s (%s)", e.Code, e.Description)
}

// errMixUp is an authorization response that says it came from a server other
// than the one that was asked. Nothing else in such a response is read.
var errMixUp = errors.New("authorization response from the wrong issuer")

// Run performs the login and files the grant.
func (l Login) Run(ctx context.Context) (*Result, error) {
	if l.Store == nil {
		return nil, errors.New("no token store to keep the grant in")
	}
	key, err := Canonical(l.ServerURL)
	if err != nil {
		return nil, err
	}
	if err := SafeForToken(l.ServerURL); err != nil {
		return nil, err
	}
	server, _ := url.Parse(l.ServerURL)
	hc := l.HTTP
	if hc == nil {
		hc = authClient()
	}
	d := newDiscoverer(hc, server)
	notes := l.Notes
	if notes == nil {
		notes = io.Discard
	}

	// Who vouches for this server, and under what name a token for it is asked.
	res, resErr := d.resource(ctx, server, l.Challenge)
	if resErr != nil && l.Settings.AuthServerMetadataURL == "" {
		return nil, resErr
	}
	resource := key
	var offered []string
	if res != nil {
		resource, offered = res.Resource, res.ScopesSupported
	}

	var as *Server
	if l.Settings.AuthServerMetadataURL != "" {
		if as, err = d.serverAt(ctx, l.Settings.AuthServerMetadataURL); err != nil {
			return nil, err
		}
	} else {
		var firstErr error
		for _, issuer := range res.AuthorizationServers {
			if as, err = d.server(ctx, issuer); err == nil {
				break
			}
			if firstErr == nil {
				firstErr = err
			}
		}
		if as == nil {
			return nil, firstErr
		}
	}

	previous, err := l.Store.Grant(key)
	if err != nil {
		return nil, err
	}
	// A client id registered by hand is good at one authorization server. If
	// the server now names another, presenting it there is a guess, and the
	// operator is the one who knows whether the move is real.
	if l.Settings.ClientID != "" && previous != nil &&
		previous.ClientID == l.Settings.ClientID && previous.Issuer != as.Issuer {
		return nil, fmt.Errorf("this server now names the authorization server %s, and the configured "+
			"client id was last used at %s. If the change is expected, forget the old grant "+
			"(`aura guard logout`) and log in again", as.Issuer, previous.Issuer)
	}

	// Where the answer comes back to. For a client an authorization server
	// registered earlier, the port it was registered with is tried first, so
	// that logging in twice does not mean registering twice.
	var earlier *Registration
	if l.Settings.ClientID == "" && !l.usesMetadataDocument(as) && as.RegistrationEndpoint != "" {
		if earlier, err = l.Store.Registration(as.Issuer); err != nil {
			return nil, err
		}
	}
	port := l.Settings.CallbackPort
	if port == 0 && earlier != nil {
		port = portOf(earlier.RedirectURI)
	}
	back, err := listen(port)
	if err != nil && port != 0 && l.Settings.CallbackPort == 0 {
		back, err = listen(0)
	}
	if err != nil {
		return nil, fmt.Errorf("cannot listen for the authorization response: %w", err)
	}
	defer back.close()
	redirect := fmt.Sprintf("http://localhost:%d/callback", back.port)

	tc := &tokenClient{hc: hc, allowed: d.allowed}
	client, how, err := l.client(ctx, tc, as, earlier, redirect)
	if err != nil {
		return nil, err
	}

	scopes := l.scopes(as, offered, previous)
	verifier, err := random(32)
	if err != nil {
		return nil, err
	}
	state, err := random(24)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(verifier))

	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", client.id)
	q.Set("redirect_uri", redirect)
	q.Set("state", state)
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
	q.Set("code_challenge_method", "S256")
	q.Set("resource", resource)
	if len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	}
	authURL, err := withQuery(as.AuthorizationEndpoint, q)
	if err != nil {
		return nil, err
	}

	// From here the issuer, the verifier and the state are one record: the
	// response is checked against all three before the code goes anywhere.
	w := &waiter{state: state, issuer: as.Issuer, issParam: as.IssParameter, done: make(chan answer, 1)}
	back.serve(w)
	if l.Show != nil {
		l.Show(authURL)
	}

	wait := l.Wait
	if wait == 0 {
		wait = 5 * time.Minute
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var got answer
waiting:
	for {
		select {
		case got = <-w.done:
			break waiting
		case line, ok := <-l.Pasted:
			if !ok {
				l.Pasted = nil
				continue
			}
			pasted, perr := url.Parse(strings.TrimSpace(line))
			if perr != nil || pasted.RawQuery == "" {
				fmt.Fprintln(notes, "  that is not a redirect address: it should start with "+redirect+"?")
				continue
			}
			a, ignore := w.judge(pasted.Query())
			if ignore {
				fmt.Fprintln(notes, "  that address does not answer this request (its state is not the one sent)")
				continue
			}
			got = a
			break waiting
		case <-timer.C:
			return nil, fmt.Errorf("nobody finished authorizing within %s", wait)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if got.err != nil {
		return nil, got.err
	}

	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", got.code)
	form.Set("redirect_uri", redirect)
	form.Set("code_verifier", verifier)
	form.Set("resource", resource)
	tok, err := tc.token(ctx, as.TokenEndpoint, client, form)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	g := Grant{
		Issuer: as.Issuer, TokenEndpoint: as.TokenEndpoint, Resource: resource,
		ClientID: client.id, ClientSecret: client.secret, AuthMethod: client.method,
		AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken,
		ObtainedAt: now, Granted: strings.Fields(tok.Scope), Requested: scopes,
	}
	if tok.ExpiresIn > 0 {
		g.Expiry = now.Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	if err := l.Store.PutGrant(key, g); err != nil {
		return nil, fmt.Errorf("the server authorized this client and the grant could not be saved: %w", err)
	}
	return &Result{Server: key, Grant: g, Client: how}, nil
}

func (l Login) usesMetadataDocument(as *Server) bool {
	return l.Settings.ClientID == "" && l.Settings.ClientMetadataURL != "" && as.ClientIDMetadata
}

// client settles which client id this flow runs under, in the order the
// specification gives: one the operator registered, then a metadata document
// where the server reads those, then asking the server to register one.
func (l Login) client(ctx context.Context, tc *tokenClient, as *Server, earlier *Registration, redirect string) (client, string, error) {
	if id := l.Settings.ClientID; id != "" {
		return client{id: id, secret: l.ClientSecret,
			method: authMethod(l.ClientSecret, "", as.TokenAuthMethods)}, "configured", nil
	}
	if l.usesMetadataDocument(as) {
		u, err := url.Parse(l.Settings.ClientMetadataURL)
		if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || strings.Trim(u.Path, "/") == "" {
			return client{}, "", fmt.Errorf("clientMetadataUrl %q must be an https address with a path: "+
				"it is used as the client id, and that is the form a client id of this kind has",
				l.Settings.ClientMetadataURL)
		}
		return client{id: l.Settings.ClientMetadataURL, method: "none"}, "metadata document", nil
	}
	if as.RegistrationEndpoint != "" {
		if earlier != nil && earlier.RedirectURI == redirect {
			return client{id: earlier.ClientID, secret: earlier.ClientSecret,
				method: authMethod(earlier.ClientSecret, earlier.AuthMethod, as.TokenAuthMethods)}, "registered earlier", nil
		}
		reg, err := tc.register(ctx, as.RegistrationEndpoint, redirect)
		if err != nil {
			return client{}, "", err
		}
		if err := l.Store.PutRegistration(as.Issuer, *reg); err != nil {
			return client{}, "", err
		}
		return client{id: reg.ClientID, secret: reg.ClientSecret,
			method: authMethod(reg.ClientSecret, reg.AuthMethod, as.TokenAuthMethods)}, "registered", nil
	}
	why := "it does not register clients on request"
	if as.ClientIDMetadata {
		why += ", and it reads client metadata documents but none is configured"
	}
	return client{}, "", fmt.Errorf("the authorization server %s needs a client id and there is none: %s. "+
		"Register a client there with the redirect address http://localhost:<port>/callback and put "+
		"\"oauth\": {\"clientId\": \"…\", \"callbackPort\": <port>} in the server's entry", as.Issuer, why)
}

// scopes is what to ask for: what the operator said if they said; otherwise
// what the refusal named, or failing that what the server publishes — together
// with everything asked for or found missing before, so that authorizing again
// for one tool does not drop the scopes of another.
func (l Login) scopes(as *Server, offered []string, previous *Grant) []string {
	var out []string
	switch {
	case len(l.Settings.Scopes) > 0:
		out = union(nil, l.Settings.Scopes)
	default:
		if len(l.Challenge.Scope) > 0 {
			out = union(nil, l.Challenge.Scope)
		} else {
			out = union(nil, offered)
		}
		if previous != nil && previous.Issuer == as.Issuer {
			out = union(union(out, previous.Requested), previous.Wanted)
		}
	}
	// A refresh token is asked for the one way a server may want it asked.
	if slices.Contains(as.ScopesSupported, "offline_access") {
		out = union(out, []string{"offline_access"})
	}
	return out
}

// ── the response ────────────────────────────────────────────────────

type answer struct {
	code string
	err  error
}

// waiter holds the record an authorization response is checked against.
type waiter struct {
	state    string
	issuer   string
	issParam bool

	once sync.Once
	done chan answer
}

// judge reads an authorization response. ignore is true for one that is not an
// answer to this request at all, which changes nothing: the port is open to
// anything on the machine, and a stray request must not end the wait.
func (w *waiter) judge(q url.Values) (a answer, ignore bool) {
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(w.state)) != 1 {
		return answer{}, true
	}
	// Before the code, and before any error text: which server is speaking. The
	// comparison is of the strings as they are — two spellings of one address
	// are two issuers here.
	if q.Has("iss") {
		if q.Get("iss") != w.issuer {
			return answer{err: fmt.Errorf("%w: it names %q and the request went to %q; nothing in it is acted on",
				errMixUp, q.Get("iss"), w.issuer)}, false
		}
	} else if w.issParam {
		return answer{err: fmt.Errorf("%w: %s says its responses name it, and this one names nobody",
			errMixUp, w.issuer)}, false
	}
	if code := q.Get("error"); code != "" {
		return answer{err: &AuthorizationError{Code: code, Description: q.Get("error_description")}}, false
	}
	if q.Get("code") == "" {
		return answer{err: errors.New("the authorization response carries neither a code nor an error")}, false
	}
	return answer{code: q.Get("code")}, false
}

func (w *waiter) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/callback" || r.Method != http.MethodGet {
		http.NotFound(rw, r)
		return
	}
	a, ignore := w.judge(r.URL.Query())
	// Plain text, and nothing a server sent is echoed into it.
	rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
	rw.Header().Set("Cache-Control", "no-store")
	if ignore {
		rw.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(rw, "This is not the answer to the authorization request that is waiting.\n")
		return
	}
	w.once.Do(func() { w.done <- a })
	if a.err != nil {
		rw.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(rw, "Authorization did not complete. The terminal says why.\n")
		return
	}
	_, _ = io.WriteString(rw, "Authorized. You can close this window and go back to the terminal.\n")
}

// callback is the loopback listener the browser is redirected to.
type callback struct {
	port      int
	listeners []net.Listener
	servers   []*http.Server
}

// listen binds the callback port on this machine and nowhere else. `localhost`
// is one name for two addresses and a browser may pick either, so the IPv6 one
// is bound as well where there is one.
func listen(port int) (*callback, error) {
	l4, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	c := &callback{port: l4.Addr().(*net.TCPAddr).Port, listeners: []net.Listener{l4}}
	if l6, err := net.Listen("tcp6", net.JoinHostPort("::1", strconv.Itoa(c.port))); err == nil {
		c.listeners = append(c.listeners, l6)
	}
	return c, nil
}

func (c *callback) serve(h http.Handler) {
	for _, l := range c.listeners {
		srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
		c.servers = append(c.servers, srv)
		go func(l net.Listener) { _ = srv.Serve(l) }(l)
	}
}

func (c *callback) close() {
	for _, s := range c.servers {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = s.Shutdown(ctx)
		cancel()
	}
	for _, l := range c.listeners {
		_ = l.Close()
	}
}

func portOf(redirect string) int {
	u, err := url.Parse(redirect)
	if err != nil {
		return 0
	}
	p, _ := strconv.Atoi(u.Port())
	return p
}

// ── the token endpoint ──────────────────────────────────────────────

// client is a client id and how it proves itself.
type client struct {
	id     string
	secret string
	method string
}

// authMethod picks how a client authenticates at the token endpoint. One with
// no secret does not: it is a public client and PKCE is what stands in.
func authMethod(secret, registered string, supported []string) string {
	if secret == "" {
		return "none"
	}
	if registered == "client_secret_basic" || registered == "client_secret_post" {
		return registered
	}
	if len(supported) == 0 || slices.Contains(supported, "client_secret_basic") {
		return "client_secret_basic"
	}
	if slices.Contains(supported, "client_secret_post") {
		return "client_secret_post"
	}
	return "client_secret_basic"
}

type tokenClient struct {
	hc      *http.Client
	allowed func(string) error
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"-"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

// token makes one request to a token endpoint: a code for a token, or a
// refresh token for a new one.
func (t *tokenClient) token(ctx context.Context, endpoint string, c client, form url.Values) (*tokenResponse, error) {
	if err := t.allowed(endpoint); err != nil {
		return nil, err
	}
	switch c.method {
	case "client_secret_post":
		form.Set("client_id", c.id)
		form.Set("client_secret", c.secret)
	case "client_secret_basic":
	default:
		form.Set("client_id", c.id)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if c.method == "client_secret_basic" {
		// Form-encoded before being joined, as the OAuth framework asks, so an
		// id or secret with a colon in it survives.
		req.SetBasicAuth(url.QueryEscape(c.id), url.QueryEscape(c.secret))
	}
	resp, err := t.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDocument))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		_ = json.Unmarshal(raw, &e)
		return nil, &TokenError{Status: resp.StatusCode, Code: e.Error, Description: e.Description}
	}
	var out tokenResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("the token endpoint's answer is not JSON: %w", err)
	}
	// expires_in is a number, and is a string from enough servers to read both.
	var loose struct {
		ExpiresIn json.RawMessage `json:"expires_in"`
	}
	_ = json.Unmarshal(raw, &loose)
	out.ExpiresIn, _ = strconv.ParseInt(strings.Trim(string(loose.ExpiresIn), `"`), 10, 64)
	if out.AccessToken == "" {
		return nil, errors.New("the token endpoint answered without an access token")
	}
	if !strings.EqualFold(out.TokenType, "Bearer") {
		return nil, fmt.Errorf("the token endpoint issued a %q token, and only a Bearer token can be presented to an MCP server",
			out.TokenType)
	}
	return &out, nil
}

// register asks an authorization server for a client id (RFC 7591).
//
// `application_type` is said because leaving it out means "web" to an OpenID
// provider, and a web client is not allowed a loopback redirect address.
func (t *tokenClient) register(ctx context.Context, endpoint, redirect string) (*Registration, error) {
	if err := t.allowed(endpoint); err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]any{
		"client_name":                "AURA guard",
		"redirect_uris":              []string{redirect},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
		"application_type":           "native",
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := t.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDocument))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		var e struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		_ = json.Unmarshal(raw, &e)
		detail := strings.TrimSpace(e.Error + " " + e.Description)
		if detail == "" {
			detail = fmt.Sprintf("status %d", resp.StatusCode)
		}
		return nil, fmt.Errorf("the authorization server would not register this client (%s). "+
			"Register one there by hand and give its id as \"oauth\": {\"clientId\": \"…\"}", detail)
	}
	var out struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		AuthMethod   string `json:"token_endpoint_auth_method"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.ClientID == "" {
		return nil, errors.New("the authorization server's registration answer has no client id")
	}
	return &Registration{ClientID: out.ClientID, ClientSecret: out.ClientSecret,
		AuthMethod: out.AuthMethod, RedirectURI: redirect, RegisteredAt: time.Now().UTC()}, nil
}

// ── small things ────────────────────────────────────────────────────

// random is n bytes from the system's generator, in the URL-safe alphabet both
// a PKCE verifier and a state value are drawn from.
func random(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// withQuery adds parameters to an endpoint that may already have some.
func withQuery(endpoint string, add url.Values) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	q := u.Query()
	for k, v := range add {
		q[k] = v
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}
