package main

// serve-protected: an MCP server that wants OAuth.
//
//	mcp_interop serve-protected --addr 127.0.0.1:9405 --era modern|legacy
//
// Two halves, and it matters which is which.
//
// The protected resource is the official SDK's: its bearer-token middleware
// writes the 401 and the WWW-Authenticate challenge, its handler serves the
// protected resource metadata, and its transport serves MCP behind them. What
// `aura guard` has to read and obey here is therefore somebody else's output.
//
// The authorization server is a stand-in written for this check, mounted under
// /as on the same listener. It is not an identity provider and proves nothing
// about any real one. What it does do is refuse what a real one refuses — a
// redirect address that was not registered, a verifier that does not hash to
// the challenge, a token request for a different resource than the code was
// issued for — and keep a tally of what it was asked, which the driving script
// reads back. There is nobody to sign in: /as/authorize approves at once, which
// is the one step a script cannot do through a browser.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// requiredScope is what the protected server asks of a token, and names in its
// refusal. publishedScopes is what its metadata lists — more than that, on
// purpose: a client is to ask for what the refusal named, and one that asked
// for everything on offer instead would show up in the tally.
const requiredScope = "notes:read"

var publishedScopes = []string{requiredScope, "notes:write"}

type grantRec struct {
	client, redirect, challenge, resource, scope string
}

type accessRec struct {
	scopes  []string
	expires time.Time
}

// tally is what the stand-in was asked, for the script to read back.
type tally struct {
	Registrations      int      `json:"registrations"`
	ApplicationTypes   []string `json:"application_types"`
	Authorizations     int      `json:"authorizations"`
	AuthorizeResources []string `json:"authorize_resources"`
	AuthorizeScopes    []string `json:"authorize_scopes"`
	CodeGrants         int      `json:"code_grants"`
	Refreshes          int      `json:"refreshes"`
	TokenResources     []string `json:"token_resources"`
	Refused            []string `json:"refused"`
}

type standIn struct {
	base string // http://127.0.0.1:9405

	mu      sync.Mutex
	n       int
	clients map[string]string // client id → the redirect address it registered
	codes   map[string]grantRec
	access  map[string]*accessRec
	refresh map[string]grantRec
	tally   tally
}

func (s *standIn) issuer() string   { return s.base + "/as" }
func (s *standIn) resource() string { return s.base + "/mcp" }

func secret() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func asJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// refuse answers an OAuth error and notes why, so a check that fails says
// which rule the client broke.
func (s *standIn) refuse(w http.ResponseWriter, code, why string) {
	s.tally.Refused = append(s.tally.Refused, why)
	asJSON(w, http.StatusBadRequest, map[string]any{"error": code, "error_description": why})
}

func (s *standIn) metadata(w http.ResponseWriter, _ *http.Request) {
	asJSON(w, http.StatusOK, map[string]any{
		"issuer":                                         s.issuer(),
		"authorization_endpoint":                         s.issuer() + "/authorize",
		"token_endpoint":                                 s.issuer() + "/token",
		"registration_endpoint":                          s.issuer() + "/register",
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"code_challenge_methods_supported":               []string{"S256"},
		"scopes_supported":                               append([]string{"offline_access"}, publishedScopes...),
		"authorization_response_iss_parameter_supported": true,
	})
}

func (s *standIn) register(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RedirectURIs    []string `json:"redirect_uris"`
		ApplicationType string   `json:"application_type"`
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	s.mu.Lock()
	defer s.mu.Unlock()
	if json.Unmarshal(raw, &body) != nil || len(body.RedirectURIs) != 1 {
		s.refuse(w, "invalid_client_metadata", "registration without exactly one redirect address")
		return
	}
	// What an OpenID provider enforces: a loopback redirect belongs to a native
	// client, and a client that does not say it is one is taken for a web one.
	if u, err := url.Parse(body.RedirectURIs[0]); err != nil || u.Hostname() != "localhost" ||
		body.ApplicationType != "native" {
		s.refuse(w, "invalid_redirect_uri", fmt.Sprintf("a %q client may not register %s",
			body.ApplicationType, body.RedirectURIs[0]))
		return
	}
	s.n++
	id := fmt.Sprintf("registered-%d", s.n)
	s.clients[id] = body.RedirectURIs[0]
	s.tally.Registrations++
	s.tally.ApplicationTypes = append(s.tally.ApplicationTypes, body.ApplicationType)
	asJSON(w, http.StatusCreated, map[string]any{"client_id": id, "redirect_uris": body.RedirectURIs,
		"token_endpoint_auth_method": "none"})
}

func (s *standIn) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tally.Authorizations++
	s.tally.AuthorizeResources = append(s.tally.AuthorizeResources, q.Get("resource"))
	s.tally.AuthorizeScopes = append(s.tally.AuthorizeScopes, q.Get("scope"))

	registered, known := s.clients[q.Get("client_id")]
	switch {
	case !known:
		s.refuse(w, "invalid_client", "unknown client "+q.Get("client_id"))
	case registered != q.Get("redirect_uri"):
		// Not redirected anywhere: an address that was not registered is the
		// one place an error must not be sent.
		s.refuse(w, "invalid_request", "redirect address "+q.Get("redirect_uri")+" is not the registered "+registered)
	case q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "":
		s.refuse(w, "invalid_request", "not an authorization code request with an S256 challenge")
	case q.Get("resource") != s.resource():
		s.refuse(w, "invalid_target", "asked for a token for "+q.Get("resource"))
	case q.Get("state") == "":
		s.refuse(w, "invalid_request", "no state")
	default:
		code := secret()
		s.codes[code] = grantRec{client: q.Get("client_id"), redirect: registered,
			challenge: q.Get("code_challenge"), resource: q.Get("resource"), scope: q.Get("scope")}
		back := url.Values{"code": {code}, "state": {q.Get("state")}, "iss": {s.issuer()}}
		http.Redirect(w, r, registered+"?"+back.Encode(), http.StatusFound)
	}
}

func (s *standIn) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f := r.PostForm
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tally.TokenResources = append(s.tally.TokenResources, f.Get("resource"))

	var rec grantRec
	var ok bool
	switch f.Get("grant_type") {
	case "authorization_code":
		rec, ok = s.codes[f.Get("code")]
		delete(s.codes, f.Get("code")) // good once, whatever comes of it
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		switch {
		case !ok || rec.client != f.Get("client_id"):
			s.refuse(w, "invalid_grant", "unknown code, or not this client's")
			return
		case rec.redirect != f.Get("redirect_uri"):
			s.refuse(w, "invalid_grant", "the redirect address is not the one the code was sent to")
			return
		case base64.RawURLEncoding.EncodeToString(sum[:]) != rec.challenge:
			s.refuse(w, "invalid_grant", "the verifier does not hash to the challenge")
			return
		}
		s.tally.CodeGrants++
	case "refresh_token":
		rec, ok = s.refresh[f.Get("refresh_token")]
		delete(s.refresh, f.Get("refresh_token")) // rotated: a refresh token is spent by use
		if !ok || rec.client != f.Get("client_id") {
			s.refuse(w, "invalid_grant", "unknown or spent refresh token")
			return
		}
		s.tally.Refreshes++
	default:
		s.refuse(w, "unsupported_grant_type", f.Get("grant_type"))
		return
	}
	if f.Get("resource") != rec.resource {
		s.refuse(w, "invalid_target", "token asked for "+f.Get("resource")+", authorized for "+rec.resource)
		return
	}

	access, renew := secret(), secret()
	s.access[access] = &accessRec{scopes: strings.Fields(rec.scope), expires: time.Now().Add(time.Hour)}
	s.refresh[renew] = rec
	asJSON(w, http.StatusOK, map[string]any{"access_token": access, "token_type": "Bearer",
		"expires_in": 3600, "refresh_token": renew, "scope": rec.scope})
}

// expire makes every access token issued so far a thing of the past, which is
// how the script gets to watch a guard renew one without waiting an hour.
func (s *standIn) expire(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.access {
		a.expires = time.Now().Add(-time.Minute)
	}
	asJSON(w, http.StatusOK, map[string]any{"expired": len(s.access)})
}

func (s *standIn) stats(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	asJSON(w, http.StatusOK, s.tally)
}

// verify is the token check the SDK's middleware calls. Expiry and scope are
// the middleware's to judge; this only says whose token it is.
func (s *standIn) verify(_ context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.access[token]
	if !ok {
		return nil, fmt.Errorf("%w: not a token this server issued", auth.ErrInvalidToken)
	}
	return &auth.TokenInfo{Scopes: a.scopes, Expiration: a.expires}, nil
}

func serveProtected(args []string) {
	fs := flag.NewFlagSet("serve-protected", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:9405", "listen address")
	era := fs.String("era", "modern", "modern, legacy or both")
	_ = fs.Parse(args)

	as := &standIn{base: "http://" + *addr, clients: map[string]string{}, codes: map[string]grantRec{},
		access: map[string]*accessRec{}, refresh: map[string]grantRec{}}
	metadataURL := as.base + "/.well-known/oauth-protected-resource/mcp"

	server := newServer(*era, "http")
	mcpHandler := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: *era != "legacy", PropagateRequestCancellation: true},
	)
	// The SDK's own door in front of the SDK's own server.
	protected := auth.RequireBearerToken(as.verify, &auth.RequireBearerTokenOptions{
		ResourceMetadataURL: metadataURL,
		Scopes:              []string{requiredScope},
	})(mcpHandler)

	mux := http.NewServeMux()
	mux.Handle("/mcp", protected)
	mux.Handle("/.well-known/oauth-protected-resource/mcp", auth.ProtectedResourceMetadataHandler(
		&oauthex.ProtectedResourceMetadata{
			Resource:             as.resource(),
			AuthorizationServers: []string{as.issuer()},
			ScopesSupported:      publishedScopes,
		}))
	mux.HandleFunc("/.well-known/oauth-authorization-server/as", as.metadata)
	mux.HandleFunc("/as/register", as.register)
	mux.HandleFunc("/as/authorize", as.authorize)
	mux.HandleFunc("/as/token", as.token)
	mux.HandleFunc("/as/expire", as.expire)
	mux.HandleFunc("/as/stats", as.stats)
	mux.HandleFunc("/ready", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		die(err)
	}
}
