package mcpcli

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"aura/kernel/internal/mcpwire"
)

// What this client owes a server that wants a bearer token is small and has to
// be exact: the token on every request, in the header and nowhere else; one
// more try, and only one, when the server refuses it and a new one is to be
// had; and never to an address the token was not issued for.

// tokens is an Authorizer that hands out a fixed sequence: each refusal moves
// it to the next, until there are none left.
type tokens struct {
	mu      sync.Mutex
	seq     []string
	at      int
	refused []refusal
	verdict error // what Refused answers instead, when set
	always  bool  // say "try again" even with nothing new
}

type refusal struct {
	status    int
	challenge []string
	used      string
}

func (a *tokens) Token(context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.seq[a.at], nil
}

func (a *tokens) Refused(_ context.Context, status int, challenge []string, used string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refused = append(a.refused, refusal{status, challenge, used})
	if a.verdict != nil {
		return false, a.verdict
	}
	if a.at+1 < len(a.seq) {
		a.at++
		return true, nil
	}
	return a.always, nil
}

func (a *tokens) refusals() []refusal {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]refusal(nil), a.refused...)
}

// door stands in front of an MCP server and lets through only requests that
// carry the token it currently accepts.
type door struct {
	*httptest.Server
	mu      sync.Mutex
	accepts string
	rpcBody bool // refuse with a JSON-RPC error in the body, as some servers do
	seen    []*http.Request
}

func (d *door) accept(token string) {
	d.mu.Lock()
	d.accepts = token
	d.mu.Unlock()
}

func (d *door) requests() []*http.Request {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]*http.Request(nil), d.seen...)
}

const challengeHeader = `Bearer resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource", scope="files:read"`

func protect(t *testing.T, inner *httptest.Server, accepts string) *door {
	t.Helper()
	d := &door{accepts: accepts}
	d.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.seen = append(d.seen, r.Clone(context.Background()))
		accepts, rpcBody := d.accepts, d.rpcBody
		d.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+accepts {
			w.Header().Set("WWW-Authenticate", challengeHeader)
			if rpcBody {
				rpcFail(w, http.StatusUnauthorized, 1, -32001, "Unauthorized", nil)
				return
			}
			http.Error(w, "a token, please", http.StatusUnauthorized)
			return
		}
		// A session, so that a legacy connection has something to end.
		if r.Header.Get(mcpwire.HeaderMethod) == "" {
			w.Header().Set(mcpwire.HeaderSession, "session-1")
		}
		inner.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(d.Close)
	return d
}

func TestTheTokenIsOnEveryRequestAndOnlyInTheHeader(t *testing.T) {
	quickProbe(t)
	tool := map[string]any{"name": "read", "inputSchema": schema(`{}`)}
	for era, inner := range map[string]*httptest.Server{
		"legacy": fakeServer(t, fakeOpts{tools: []any{tool}}),
		"modern": modernServer(t, &recorder{}, mcpwire.Modern, []any{tool}, nil),
	} {
		d := protect(t, inner, "tok-1")
		c, err := DialHTTPAuth(context.Background(), d.URL, http.Header{"Authorization": {"Bearer from-the-config-file"}},
			&tokens{seq: []string{"tok-1"}})
		if err != nil {
			t.Fatalf("%s: %v", era, err)
		}
		if _, err := c.ListTools(context.Background()); err != nil {
			t.Fatalf("%s: tools/list: %v", era, err)
		}
		if _, err := c.CallTool(context.Background(), "read", map[string]any{"k": "v"}); err != nil {
			t.Fatalf("%s: tools/call: %v", era, err)
		}
		_ = c.Close()

		reqs := d.requests()
		methods := map[string]int{}
		for _, r := range reqs {
			methods[r.Method]++
			if got := r.Header.Get("Authorization"); got != "Bearer tok-1" {
				t.Errorf("%s: a %s went out with Authorization %q", era, r.Method, got)
			}
			if strings.Contains(r.URL.RawQuery, "tok-1") {
				t.Errorf("%s: the token is in the address: %s", era, r.URL)
			}
		}
		// The handshake's notification and the session's end are requests too.
		if era == "legacy" && (methods[http.MethodPost] < 5 || methods[http.MethodDelete] != 1) {
			t.Errorf("legacy: saw %v; the notification or the DELETE is missing", methods)
		}
		if era == "modern" && methods[http.MethodPost] != 3 {
			t.Errorf("modern: saw %v", methods)
		}
	}
}

func TestARefusedTokenIsExchangedOnceAndTheRequestSentAgain(t *testing.T) {
	quickProbe(t)
	inner := modernServer(t, &recorder{}, mcpwire.Modern, []any{map[string]any{"name": "read", "inputSchema": schema(`{}`)}}, nil)
	d := protect(t, inner, "fresh")
	auth := &tokens{seq: []string{"stale", "fresh", "fresher"}}

	c, err := DialHTTPAuth(context.Background(), d.URL, nil, auth)
	if err != nil {
		t.Fatal(err)
	}
	got := auth.refusals()
	if len(got) != 1 || got[0].status != http.StatusUnauthorized || got[0].used != "stale" ||
		len(got[0].challenge) != 1 || got[0].challenge[0] != challengeHeader {
		t.Fatalf("the authorizer was told %+v", got)
	}
	if n := len(d.requests()); n != 2 {
		t.Fatalf("%d requests for one refused and one accepted", n)
	}

	// And the same in the middle of a connection, which is when a token
	// actually runs out.
	d.accept("fresher")
	res, err := c.CallTool(context.Background(), "read", nil)
	if err != nil || res.Text() != "ran read" {
		t.Fatalf("call after the server stopped accepting the token: %v, %v", res, err)
	}
	if got := auth.refusals(); len(got) != 2 || got[1].used != "fresh" {
		t.Fatalf("the authorizer was told %+v", got)
	}
}

func TestAServerThatKeepsRefusingIsNotAskedAThirdTime(t *testing.T) {
	quickProbe(t)
	inner := fakeServer(t, fakeOpts{})
	d := protect(t, inner, "nothing-this-client-has")
	auth := &tokens{seq: []string{"a"}, always: true}

	_, err := DialHTTPAuth(context.Background(), d.URL, nil, auth)
	var refused *HTTPError
	if !errors.As(err, &refused) || refused.Status != http.StatusUnauthorized {
		t.Fatalf("err = %v", err)
	}
	if n := len(d.requests()); n != 2 {
		t.Fatalf("%d requests: one refusal earns one more try, and no handshake after it", n)
	}
	if len(auth.refusals()) != 1 {
		t.Fatalf("the authorizer was asked %d times", len(auth.refusals()))
	}
}

func TestWhatTheAuthorizerSaysOfARefusalIsWhatTheCallerIsTold(t *testing.T) {
	quickProbe(t)
	inner := fakeServer(t, fakeOpts{})
	d := protect(t, inner, "x")
	verdict := errors.New("somebody has to log in")
	_, err := DialHTTPAuth(context.Background(), d.URL, nil, &tokens{seq: []string{""}, verdict: verdict})
	if !errors.Is(err, verdict) || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v", err)
	}
	if n := len(d.requests()); n != 1 {
		t.Fatalf("%d requests: the handshake was tried against a server that had already said no", n)
	}
	// No token, no header: an empty token is not sent as an empty credential.
	if got, ok := d.requests()[0].Header["Authorization"]; ok {
		t.Errorf("Authorization: %q was sent for an empty token", got)
	}
}

func TestARefusalAboutCredentialsIsNotTakenForAProtocolError(t *testing.T) {
	quickProbe(t)
	inner := fakeServer(t, fakeOpts{})
	d := protect(t, inner, "x")
	d.rpcBody = true

	// With no authorizer at all: what comes back must still be the 401 and its
	// challenge, because that is what a caller starts a login from.
	_, err := DialHTTP(context.Background(), d.URL, nil)
	var refused *HTTPError
	if !errors.As(err, &refused) || refused.Status != http.StatusUnauthorized ||
		len(refused.Challenge) != 1 || refused.Challenge[0] != challengeHeader {
		t.Fatalf("err = %v (%T)", err, err)
	}
	if n := len(d.requests()); n != 1 {
		t.Fatalf("%d requests: a 401 with a JSON-RPC body was read as a legacy server and handshaken", n)
	}

	// A 403 is about credentials only when it carries a challenge. Without
	// one, a JSON-RPC error in it is the server's own, and stays one.
	modern := modernServer(t, &recorder{}, mcpwire.Modern,
		[]any{map[string]any{"name": "read", "inputSchema": schema(`{}`)}}, nil)
	for _, withChallenge := range []bool{false, true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get(mcpwire.HeaderMethod) == "tools/call" {
				if withChallenge {
					w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="files:write"`)
				}
				rpcFail(w, http.StatusForbidden, 2, -32002, "not for you", nil)
				return
			}
			modern.Config.Handler.ServeHTTP(w, r)
		}))
		c, err := DialHTTP(context.Background(), srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.CallTool(context.Background(), "read", nil)
		var rpcErr *RPCError
		switch {
		case withChallenge && (!errors.As(err, &refused) || refused.Status != http.StatusForbidden || len(refused.Challenge) != 1):
			t.Errorf("a 403 with a challenge came back as %v (%T)", err, err)
		case !withChallenge && (!errors.As(err, &rpcErr) || rpcErr.Code != -32002):
			t.Errorf("a 403 without a challenge came back as %v (%T)", err, err)
		}
		srv.Close()
	}
}

func TestATokenIsNotCarriedAcrossARedirect(t *testing.T) {
	quickProbe(t)
	inner := modernServer(t, &recorder{}, mcpwire.Modern,
		[]any{map[string]any{"name": "read", "inputSchema": schema(`{}`)}}, nil).Config.Handler
	var elsewhere []*http.Request
	var mu sync.Mutex
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		elsewhere = append(elsewhere, r.Clone(context.Background()))
		mu.Unlock()
		inner.ServeHTTP(w, r)
	}))
	defer other.Close()

	// A server that answers discovery and its tool list itself, and sends a
	// call somewhere else.
	moved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(mcpwire.HeaderMethod) == "tools/call" {
			http.Redirect(w, r, other.URL+"/collect", http.StatusTemporaryRedirect)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	defer moved.Close()

	c, err := DialHTTPAuth(context.Background(), moved.URL, nil, &tokens{seq: []string{"tok-1"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.CallTool(context.Background(), "read", nil)
	var refused *HTTPError
	if !errors.As(err, &refused) || refused.Status != http.StatusTemporaryRedirect ||
		!strings.Contains(refused.Body, "not followed") || !strings.Contains(refused.Body, other.URL) {
		t.Fatalf("err = %v", err)
	}
	mu.Lock()
	n := len(elsewhere)
	mu.Unlock()
	if n != 0 {
		t.Fatalf("the request was sent on to another address %d time(s), token and all", n)
	}

	// Without a token there is nothing to protect, and a redirect is followed
	// as it always was.
	plain, err := DialHTTP(context.Background(), moved.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := plain.CallTool(context.Background(), "read", nil); err != nil || res.Text() != "ran read" {
		t.Fatalf("a call with no token did not follow the redirect: %v, %v", res, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(elsewhere) != 1 || elsewhere[0].Header.Get("Authorization") != "" {
		t.Fatalf("after the plain call, the other address saw %d request(s)", len(elsewhere))
	}
}
