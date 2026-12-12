package mcpauth

// A small authorization server and a small protected resource, for the tests.
//
// The authorization server enforces what a real one enforces — the redirect
// address must be the registered one, the PKCE verifier must hash to the
// challenge, the token request must name the resource the code was issued for —
// so a flow that passes here has actually done those things, rather than having
// sent parameters nobody looked at.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

type fakeClient struct {
	secret   string
	redirect string // "" accepts any loopback redirect
	post     bool   // authenticates in the form rather than with Basic
}

type issued struct {
	client, redirect, challenge, resource, scope string
}

type fakeAS struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex
	// path is the issuer's path component ("" or "/tenant"), and metaAt which
	// of the well-known forms the metadata is served under: "oauth", "oidc" or
	// "oidc-appended".
	path   string
	metaAt string
	// tweak edits the metadata document before it is served.
	tweak func(map[string]any)

	clients map[string]*fakeClient
	codes   map[string]issued
	refresh map[string]issued

	// What the redirect back carries, besides the code.
	iss        string // "-" omits it; "" sends the real issuer
	refuseWith string // an `error` to send back instead of a code
	// What the token endpoint does.
	tokenType string
	expiresIn int
	noRefresh bool
	failToken string // an `error` for the token endpoint to answer with

	fetched       []string
	authorize     []url.Values
	tokens        []url.Values
	tokenAuth     []string
	registrations []map[string]any
	n             int
}

func newFakeAS(t *testing.T, path string) *fakeAS {
	t.Helper()
	as := &fakeAS{t: t, path: path, metaAt: "oauth",
		clients: map[string]*fakeClient{}, codes: map[string]issued{}, refresh: map[string]issued{},
		tokenType: "Bearer", expiresIn: 3600}
	as.srv = httptest.NewServer(http.HandlerFunc(as.handle))
	t.Cleanup(as.srv.Close)
	return as
}

func (as *fakeAS) issuer() string { return as.srv.URL + as.path }

func (as *fakeAS) metadata() map[string]any {
	m := map[string]any{
		"issuer":                           as.issuer(),
		"authorization_endpoint":           as.issuer() + "/authorize",
		"token_endpoint":                   as.issuer() + "/token",
		"registration_endpoint":            as.issuer() + "/register",
		"code_challenge_methods_supported": []string{"S256"},
		"authorization_response_iss_parameter_supported": true,
		"scopes_supported": []string{"files:read", "files:write"},
	}
	if as.tweak != nil {
		as.tweak(m)
	}
	return m
}

func (as *fakeAS) handle(w http.ResponseWriter, r *http.Request) {
	as.mu.Lock()
	defer as.mu.Unlock()
	as.fetched = append(as.fetched, r.URL.Path)

	wellKnown := map[string]string{
		"oauth":         "/.well-known/oauth-authorization-server" + as.path,
		"oidc":          "/.well-known/openid-configuration" + as.path,
		"oidc-appended": as.path + "/.well-known/openid-configuration",
	}
	switch r.URL.Path {
	case wellKnown[as.metaAt]:
		writeJSON(w, http.StatusOK, as.metadata())
	case as.path + "/authorize":
		as.authorizeRequest(w, r)
	case as.path + "/token":
		as.tokenRequest(w, r)
	case as.path + "/register":
		as.registerRequest(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (as *fakeAS) authorizeRequest(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	as.authorize = append(as.authorize, q)
	c, ok := as.clients[q.Get("client_id")]
	if !ok {
		http.Error(w, "unknown client", http.StatusBadRequest)
		return
	}
	redirect := q.Get("redirect_uri")
	if c.redirect != "" && c.redirect != redirect {
		http.Error(w, "redirect_uri is not the registered one", http.StatusBadRequest)
		return
	}
	if q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		http.Error(w, "not a code request with PKCE", http.StatusBadRequest)
		return
	}
	back := url.Values{}
	back.Set("state", q.Get("state"))
	switch as.iss {
	case "-":
	case "":
		back.Set("iss", as.issuer())
	default:
		back.Set("iss", as.iss)
	}
	if as.refuseWith != "" {
		back.Set("error", as.refuseWith)
		back.Set("error_description", "DESCRIPTION-FROM-THE-SERVER")
	} else {
		as.n++
		code := fmt.Sprintf("code-%d", as.n)
		as.codes[code] = issued{client: q.Get("client_id"), redirect: redirect,
			challenge: q.Get("code_challenge"), resource: q.Get("resource"), scope: q.Get("scope")}
		back.Set("code", code)
	}
	http.Redirect(w, r, redirect+"?"+back.Encode(), http.StatusFound)
}

func (as *fakeAS) tokenRequest(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f := r.PostForm
	as.tokens = append(as.tokens, f)

	id, secret, basic := r.BasicAuth()
	how := "none"
	if basic {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
		how = "basic"
	} else {
		id, secret = f.Get("client_id"), f.Get("client_secret")
		if secret != "" {
			how = "post"
		}
	}
	as.tokenAuth = append(as.tokenAuth, how)

	fail := func(code string) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": code, "error_description": "said the token endpoint"})
	}
	if as.failToken != "" {
		fail(as.failToken)
		return
	}
	c, ok := as.clients[id]
	if !ok || c.secret != secret || (c.secret != "" && c.post == basic) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_client"})
		return
	}

	var rec issued
	switch f.Get("grant_type") {
	case "authorization_code":
		rec, ok = as.codes[f.Get("code")]
		delete(as.codes, f.Get("code")) // a code is good once
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		if !ok || rec.client != id || rec.redirect != f.Get("redirect_uri") ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != rec.challenge {
			fail("invalid_grant")
			return
		}
	case "refresh_token":
		rec, ok = as.refresh[f.Get("refresh_token")]
		delete(as.refresh, f.Get("refresh_token")) // rotated: the old one is spent
		if !ok || rec.client != id {
			fail("invalid_grant")
			return
		}
	default:
		fail("unsupported_grant_type")
		return
	}
	if f.Get("resource") != rec.resource {
		fail("invalid_target")
		return
	}

	as.n++
	out := map[string]any{
		"access_token": fmt.Sprintf("at-%d", as.n),
		"token_type":   as.tokenType,
		"expires_in":   as.expiresIn,
		"scope":        rec.scope,
	}
	if !as.noRefresh {
		rt := fmt.Sprintf("rt-%d", as.n)
		as.refresh[rt] = rec
		out["refresh_token"] = rt
	}
	writeJSON(w, http.StatusOK, out)
}

func (as *fakeAS) registerRequest(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	raw, _ := io.ReadAll(r.Body)
	if json.Unmarshal(raw, &body) != nil {
		http.Error(w, "not JSON", http.StatusBadRequest)
		return
	}
	as.registrations = append(as.registrations, body)
	uris, _ := body["redirect_uris"].([]any)
	if len(uris) != 1 {
		http.Error(w, "one redirect address, please", http.StatusBadRequest)
		return
	}
	as.n++
	id := fmt.Sprintf("registered-%d", as.n)
	as.clients[id] = &fakeClient{redirect: uris[0].(string)}
	writeJSON(w, http.StatusCreated, map[string]any{"client_id": id, "token_endpoint_auth_method": "none"})
}

// lastToken is the form of the most recent token request.
func (as *fakeAS) lastToken() url.Values {
	as.mu.Lock()
	defer as.mu.Unlock()
	if len(as.tokens) == 0 {
		as.t.Fatal("the token endpoint was never asked")
	}
	return as.tokens[len(as.tokens)-1]
}

func (as *fakeAS) lastAuthorize() url.Values {
	as.mu.Lock()
	defer as.mu.Unlock()
	if len(as.authorize) == 0 {
		as.t.Fatal("the authorization endpoint was never asked")
	}
	return as.authorize[len(as.authorize)-1]
}

// fakeRS is the protected MCP server, as far as discovery is concerned: the
// place its metadata is served from.
type fakeRS struct {
	srv *httptest.Server

	mu   sync.Mutex
	docs map[string]map[string]any // path → document
	hits []string
}

func newFakeRS(t *testing.T) *fakeRS {
	t.Helper()
	rs := &fakeRS{docs: map[string]map[string]any{}}
	rs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rs.mu.Lock()
		defer rs.mu.Unlock()
		rs.hits = append(rs.hits, r.URL.Path)
		if doc, ok := rs.docs[r.URL.Path]; ok {
			writeJSON(w, http.StatusOK, doc)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(rs.srv.Close)
	return rs
}

// mcp is the address of the MCP endpoint on this server.
func (rs *fakeRS) mcp() string { return rs.srv.URL + "/mcp" }

// publish serves protected resource metadata for the MCP endpoint at path,
// naming the given authorization servers.
func (rs *fakeRS) publish(path string, issuers ...string) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.docs[path] = map[string]any{
		"resource":              rs.srv.URL + "/mcp",
		"authorization_servers": issuers,
		"scopes_supported":      []string{"files:read"},
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// browser plays the operator's browser: it opens the authorization address,
// and follows the redirect the authorization server answers with back to the
// loopback listener.
type browser struct {
	t *testing.T
	// before runs against the redirect address before it is followed.
	before func(redirect string)
	// keep stops short of following the redirect and hands it over instead, as
	// a browser on another machine would leave it in its address bar.
	keep func(redirect string)

	redirect string
	page     string
	status   int
}

func (b *browser) open(authURL string) {
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Get(authURL)
	if err != nil {
		b.t.Errorf("the browser could not open the authorization address: %v", err)
		return
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		b.t.Errorf("the authorization server refused the request: %d %s", resp.StatusCode, strings.TrimSpace(string(body)))
		return
	}
	b.redirect = resp.Header.Get("Location")
	if b.before != nil {
		b.before(b.redirect)
	}
	if b.keep != nil {
		b.keep(b.redirect)
		return
	}
	b.page, b.status = get(b.t, b.redirect)
}

func get(t *testing.T, target string) (string, int) {
	t.Helper()
	resp, err := http.Get(target)
	if err != nil {
		t.Errorf("GET %s: %v", target, err)
		return "", 0
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return string(body), resp.StatusCode
}
