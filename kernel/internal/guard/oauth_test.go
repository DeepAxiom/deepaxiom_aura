package guard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"aura/kernel/internal/channel"
	"aura/kernel/internal/gateway"
	"aura/kernel/internal/mcpauth"
)

// A guard in front of a server that wants OAuth, end to end: the login a person
// does once, and what a guard started afterwards does with what it left — with
// the real gateway and executor on one side, and on the other an authorization
// server and a protected MCP server that check what they are sent.

// authServer issues tokens for one protected server, to anyone who completes
// an authorization code flow with PKCE.
type authServer struct {
	*httptest.Server
	mu sync.Mutex
	n  int
	// valid is the access tokens currently good at the protected server.
	valid   map[string]bool
	codes   map[string][2]string // code → challenge, resource
	refresh map[string]string    // refresh token → resource
	// refuseRefresh makes the token endpoint turn every renewal down.
	refuseRefresh bool
	// worthless makes it issue tokens the protected server does not honour.
	worthless bool
	renewals  int
}

func newAuthServer(t *testing.T) *authServer {
	t.Helper()
	as := &authServer{valid: map[string]bool{}, codes: map[string][2]string{}, refresh: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": as.URL, "authorization_endpoint": as.URL + "/authorize", "token_endpoint": as.URL + "/token",
			"registration_endpoint":                          as.URL + "/register",
			"code_challenge_methods_supported":               []string{"S256"},
			"authorization_response_iss_parameter_supported": true,
		})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "guard-client"})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		as.mu.Lock()
		as.n++
		code := fmt.Sprintf("code-%d", as.n)
		as.codes[code] = [2]string{q.Get("code_challenge"), q.Get("resource")}
		as.mu.Unlock()
		back := url.Values{"code": {code}, "state": {q.Get("state")}, "iss": {as.URL}}
		http.Redirect(w, r, q.Get("redirect_uri")+"?"+back.Encode(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		as.mu.Lock()
		defer as.mu.Unlock()
		refuse := func() {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant"})
		}
		resource := ""
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			rec, ok := as.codes[r.PostForm.Get("code")]
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != rec[0] || rec[1] != r.PostForm.Get("resource") {
				refuse()
				return
			}
			resource = rec[1]
		case "refresh_token":
			as.renewals++
			res, ok := as.refresh[r.PostForm.Get("refresh_token")]
			if !ok || as.refuseRefresh || res != r.PostForm.Get("resource") {
				refuse()
				return
			}
			delete(as.refresh, r.PostForm.Get("refresh_token"))
			resource = res
		default:
			refuse()
			return
		}
		as.n++
		access, renew := fmt.Sprintf("access-%d", as.n), fmt.Sprintf("refresh-%d", as.n)
		as.valid[access], as.refresh[renew] = !as.worthless, resource
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": access, "token_type": "Bearer",
			"expires_in": 3600, "refresh_token": renew})
	})
	as.Server = httptest.NewServer(mux)
	t.Cleanup(as.Close)
	return as
}

// revoke makes every access token issued so far worthless at the protected
// server, which is what a token running out looks like from outside.
func (as *authServer) revoke() {
	as.mu.Lock()
	defer as.mu.Unlock()
	as.valid = map[string]bool{}
}

// protectedUpstream is the fake MCP server of the other tests behind a door
// that wants one of the authorization server's tokens.
type protectedUpstream struct {
	*httptest.Server
	inner *upstream
	mu    sync.Mutex
	// unauthorized counts requests turned away, and let those let through.
	unauthorized, let int
}

func newProtectedUpstream(t *testing.T, as *authServer) *protectedUpstream {
	t.Helper()
	p := &protectedUpstream{inner: newUpstream(t)}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource": p.URL + "/mcp", "authorization_servers": []string{as.URL},
		})
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		as.mu.Lock()
		ok := as.valid[token]
		as.mu.Unlock()
		p.mu.Lock()
		if ok {
			p.let++
		} else {
			p.unauthorized++
		}
		p.mu.Unlock()
		if !ok {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(
				`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp"`, p.URL))
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		p.inner.Config.Handler.ServeHTTP(w, r)
	})
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

func (p *protectedUpstream) entry() Upstream {
	return Upstream{Name: "fs", URL: p.URL + "/mcp"}
}

// approve plays the person at the browser: it opens the address and follows the
// authorization server's redirect back to the waiting listener.
func approve(t *testing.T) func(string) {
	return func(address string) {
		resp, err := http.Get(address)
		if err != nil {
			t.Errorf("the browser could not complete the authorization: %v", err)
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
}

// guarded starts a guard for the protected server against a real node, with
// the given token store, and returns it with what it logged.
func guarded(t *testing.T, g *gateway.Gateway, node *httptest.Server, p *protectedUpstream,
	tokens *mcpauth.Store) (*Guard, *syncBuffer, chan error) {
	t.Helper()
	logs := &syncBuffer{}
	cfg := &Config{Servers: map[string]Upstream{"fs": p.entry()}}
	gd := New(cfg, Options{
		BaseURL: node.URL, TrustAnnotations: true, Tokens: tokens,
		Log:       slog.New(slog.NewTextHandler(logs, nil)),
		LoginHint: func(server string) string { return "aura guard login --config c.json --server " + server },
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- gd.Run(ctx) }()
	return gd, logs, done
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// read drives one call to the guarded read-only tool through the node and
// returns the payload that came back.
func read(t *testing.T, node *httptest.Server, idem string) map[string]any {
	t.Helper()
	graph := map[string]any{
		"ir": "1", "graph_id": "reads", "origin": map[string]string{"kind": "declared"},
		"nodes": []map[string]any{{"ref": "t", "resolve": "sensorial.mcp.fs.read_file"}},
		"edges": []map[string]any{
			{"from": "client.call", "to": "t.call"},
			{"from": "t.result", "to": "client.result"},
		},
	}
	body, _ := json.Marshal(graph)
	if resp, err := http.Post(node.URL+"/v1/graphs", "application/json", bytes.NewReader(body)); err == nil {
		resp.Body.Close()
	}
	conn, _, err := websocket.DefaultDialer.Dial(strings.Replace(node.URL, "http", "ws", 1)+"/v1/stream?graph=reads", nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	var hello channel.Envelope
	_ = conn.ReadJSON(&hello)
	payload, _ := json.Marshal(map[string]any{"body": map[string]any{"path": "/etc/hosts"}})
	_ = conn.WriteJSON(channel.Envelope{
		V: channel.ProtocolMajor, ID: channel.NewID(),
		Node: "client", Port: "call", Seq: 1, Idem: idem,
		Schema: "std/api-request@1", Kind: channel.KindData, Payload: payload,
	})
	for {
		var env channel.Envelope
		if err := conn.ReadJSON(&env); err != nil {
			t.Fatalf("waiting for the result: %v", err)
		}
		if env.Kind == channel.KindData {
			var out map[string]any
			_ = json.Unmarshal(env.Payload, &out)
			return out
		}
	}
}

func waitRegistered(t *testing.T, g *gateway.Gateway, n int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if len(g.Reg.Catalog()) >= n {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("the guard registered %d tool(s), want %d", len(g.Reg.Catalog()), n)
}

func TestAServerThatWantsAuthorizationIsSaidToWantItNotCalledUnreachable(t *testing.T) {
	as := newAuthServer(t)
	p := newProtectedUpstream(t, as)
	g, node := node(t)
	_, logs, done := guarded(t, g, node, p, mcpauth.Open(t.TempDir()))

	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "no upstream MCP server could be reached") {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the guard kept running with no server to front")
	}
	out := logs.String()
	if !strings.Contains(out, "guard: upstream wants authorization") ||
		!strings.Contains(out, `run="aura guard login --config c.json --server fs"`) ||
		!strings.Contains(out, "nobody has authorized this client yet") {
		t.Errorf("the log does not say what to do:\n%s", out)
	}
	if strings.Contains(out, "unreachable") {
		t.Errorf("a server that answered was called unreachable:\n%s", out)
	}
	if len(g.Reg.Catalog()) != 0 || len(p.inner.calls()) != 0 {
		t.Error("something was registered or called without authorization")
	}
}

func TestAfterALoginTheGuardPresentsTheTokenAndKeepsItCurrent(t *testing.T) {
	as := newAuthServer(t)
	p := newProtectedUpstream(t, as)
	tokens := mcpauth.Open(t.TempDir())

	res, err := Login(context.Background(), p.entry(), LoginOptions{Tokens: tokens, Show: approve(t), Wait: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if res.Tools != 2 || res.Client != "registered" || res.Grant.Resource != p.URL+"/mcp" || res.Server != p.URL+"/mcp" {
		t.Fatalf("login result %+v", res)
	}

	g, node := node(t)
	_, logs, _ := guarded(t, g, node, p, tokens)
	waitRegistered(t, g, 2)

	if out := read(t, node, "oauth-read-1"); out["ok"] != true {
		t.Fatalf("the call through the guard came back %v", out)
	}
	if got := p.inner.calls(); len(got) != 1 || got[0] != "read_file(/etc/hosts)" {
		t.Fatalf("upstream calls = %v", got)
	}
	p.mu.Lock()
	turnedAway := p.unauthorized
	p.mu.Unlock()
	// One request was turned away in all of this: the one Login makes without a
	// token, to hear what the server wants. The guard never sent one bare.
	if turnedAway != 1 {
		t.Errorf("%d requests reached the server without a good token, want the login's one", turnedAway)
	}

	// The token runs out while the guard is up. The next call is refused once,
	// the guard renews, and the caller sees a call that worked.
	as.revoke()
	if out := read(t, node, "oauth-read-2"); out["ok"] != true {
		t.Fatalf("the call after the token ran out came back %v", out)
	}
	as.mu.Lock()
	renewals := as.renewals
	as.mu.Unlock()
	if renewals != 1 || len(p.inner.calls()) != 2 {
		t.Fatalf("%d renewal(s), %d upstream call(s)", renewals, len(p.inner.calls()))
	}
	after, _ := tokens.Grant(p.URL + "/mcp")
	if after.AccessToken == res.Grant.AccessToken || after.RefreshToken == res.Grant.RefreshToken {
		t.Error("the renewed grant was not written back for the next guard to find")
	}

	// It runs out again and this time cannot be renewed. That needs a person:
	// the caller is told the call failed and why, and the operator is told how
	// to fix it.
	as.revoke()
	as.mu.Lock()
	as.refuseRefresh = true
	as.mu.Unlock()
	out := read(t, node, "oauth-read-3")
	if out["ok"] != false || !strings.Contains(fmt.Sprint(out["error"]), "needs authorization") {
		t.Fatalf("the call with a dead grant came back %v", out)
	}
	if len(p.inner.calls()) != 2 {
		t.Error("the call reached the tool without a good token")
	}
	if l := logs.String(); !strings.Contains(l, "guard: upstream wants authorization") ||
		!strings.Contains(l, "aura guard login --config c.json --server fs") {
		t.Errorf("the log does not say a login is needed:\n%s", l)
	}
}

func TestLoginSaysSoWhenThereIsNothingToLogInTo(t *testing.T) {
	tokens := mcpauth.Open(t.TempDir())
	open := newUpstream(t)
	_, err := Login(context.Background(), Upstream{Name: "open", URL: open.URL}, LoginOptions{Tokens: tokens})
	if !errors.Is(err, ErrNotProtected) {
		t.Fatalf("an open server: err = %v", err)
	}
	_, err = Login(context.Background(), Upstream{Name: "local", Command: "some-server"}, LoginOptions{Tokens: tokens})
	if err == nil || !strings.Contains(err.Error(), "stdio server") {
		t.Fatalf("a stdio server: err = %v", err)
	}
	gone := httptest.NewServer(nil)
	gone.Close()
	_, err = Login(context.Background(), Upstream{Name: "gone", URL: gone.URL}, LoginOptions{Tokens: tokens})
	if err == nil || errors.Is(err, ErrNotProtected) || !strings.Contains(err.Error(), "could not be asked") {
		t.Fatalf("a server that is not there: err = %v", err)
	}
	if list, _ := tokens.Servers(); len(list) != 0 {
		t.Errorf("grants were filed: %v", list)
	}
}

func TestALoginThatEndsWithATokenTheServerRefusesHasNotWorked(t *testing.T) {
	as := newAuthServer(t)
	p := newProtectedUpstream(t, as)
	// The authorization server issues tokens the MCP server does not honour —
	// the wrong audience, say.
	as.worthless = true
	_, err := Login(context.Background(), p.entry(), LoginOptions{Tokens: mcpauth.Open(t.TempDir()), Show: approve(t), Wait: 10 * time.Second})
	if err == nil || !strings.Contains(err.Error(), "does not accept it") {
		t.Fatalf("err = %v", err)
	}
}

func TestTheOAuthSettingsAreReadFromTheEntryAndASecretIsNotAmongThem(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{"mcpServers": {"crm": {"url": "https://mcp.example.com/mcp",
		"oauth": {"clientId": "abc", "callbackPort": 8080, "scopes": "read write",
		          "authServerMetadataUrl": "https://as.example.com/.well-known/openid-configuration",
		          "clientMetadataUrl": "https://tools.example.com/aura.json", "clientSecret": "must-not-be-read"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	o := cfg.Servers["crm"].OAuth
	if o == nil || o.ClientID != "abc" || o.CallbackPort != 8080 || strings.Join(o.Scopes, ",") != "read,write" ||
		o.AuthServerMetadataURL == "" || o.ClientMetadataURL == "" {
		t.Fatalf("read %+v", o)
	}
	if raw, _ := json.Marshal(o); strings.Contains(string(raw), "must-not-be-read") {
		t.Errorf("a secret in the file was taken in: %s", raw)
	}
	if cfg2, _ := ParseConfig([]byte(`{"mcpServers": {"x": {"url": "https://mcp.example.com/mcp"}}}`)); cfg2.Servers["x"].OAuth != nil {
		t.Error("an entry with no oauth object got one")
	}
}
