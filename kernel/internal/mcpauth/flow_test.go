package mcpauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

// world is one protected MCP server, the authorization server it names, and an
// empty store.
type world struct {
	rs    *fakeRS
	as    *fakeAS
	store *Store
	b     *browser
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{rs: newFakeRS(t), as: newFakeAS(t, ""), store: Open(t.TempDir()), b: &browser{t: t}}
	w.rs.publish("/.well-known/oauth-protected-resource/mcp", w.as.issuer())
	return w
}

// login is a login against the world with the given settings; change adjusts
// it before it runs.
func (w *world) login(t *testing.T, s Settings, change func(*Login)) (*Result, error) {
	t.Helper()
	l := Login{ServerURL: w.rs.mcp(), Settings: s, Store: w.store, Show: w.b.open, Wait: 10 * time.Second,
		Challenge: Challenge{ResourceMetadata: w.rs.srv.URL + "/.well-known/oauth-protected-resource/mcp"}}
	if change != nil {
		change(&l)
	}
	return l.Run(context.Background())
}

func TestLoginWithAClientTheOperatorRegistered(t *testing.T) {
	w := newWorld(t)
	w.as.clients["my-client"] = &fakeClient{}
	w.as.tweak = func(m map[string]any) { m["scopes_supported"] = []string{"files:read", "offline_access"} }

	res, err := w.login(t, Settings{ClientID: "my-client"}, func(l *Login) {
		l.Challenge.Scope = []string{"files:read", "files:list"}
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Client != "configured" || res.Server != w.rs.mcp() {
		t.Fatalf("result %+v", res)
	}
	if !strings.Contains(w.b.page, "Authorized") || w.b.status != http.StatusOK {
		t.Fatalf("the browser was shown %d %q", w.b.status, w.b.page)
	}

	// What the authorization server was asked. It checked the PKCE verifier
	// against this challenge and the redirect against this address itself; the
	// rest is checked here.
	a := w.as.lastAuthorize()
	if a.Get("resource") != w.rs.mcp() {
		t.Errorf("authorization request names resource %q", a.Get("resource"))
	}
	if a.Get("scope") != "files:read files:list offline_access" {
		t.Errorf("authorization request asks for scope %q", a.Get("scope"))
	}
	if len(a.Get("state")) < 20 || len(a.Get("code_challenge")) != 43 {
		t.Errorf("state %q or challenge %q is not what a random value looks like", a.Get("state"), a.Get("code_challenge"))
	}
	if !strings.HasPrefix(a.Get("redirect_uri"), "http://localhost:") || !strings.HasSuffix(a.Get("redirect_uri"), "/callback") {
		t.Errorf("redirect address %q", a.Get("redirect_uri"))
	}
	tk := w.as.lastToken()
	if tk.Get("resource") != w.rs.mcp() || tk.Get("client_id") != "my-client" || tk.Get("redirect_uri") != a.Get("redirect_uri") {
		t.Errorf("token request %v", tk)
	}
	if n := len(tk.Get("code_verifier")); n < 43 || n > 128 {
		t.Errorf("code verifier of %d characters", n)
	}

	// What was kept, and where.
	g, err := w.store.Grant(w.rs.mcp())
	if err != nil || g == nil {
		t.Fatalf("no grant filed under the server: %v", err)
	}
	if g.AccessToken != res.Grant.AccessToken || g.RefreshToken == "" || g.Issuer != w.as.issuer() ||
		g.Resource != w.rs.mcp() || g.AuthMethod != "none" || g.Expiry.Before(time.Now().Add(50*time.Minute)) {
		t.Errorf("grant %+v", g)
	}
	if !reflect.DeepEqual(g.Requested, []string{"files:read", "files:list", "offline_access"}) {
		t.Errorf("requested scopes recorded as %v", g.Requested)
	}
	if len(w.as.registrations) != 0 {
		t.Error("a client was registered although one was configured")
	}
}

func TestAConfidentialClientProvesItselfAtTheTokenEndpoint(t *testing.T) {
	for _, c := range []struct {
		supported []string
		post      bool
		want      string
	}{
		{nil, false, "basic"},
		{[]string{"client_secret_post", "client_secret_basic"}, false, "basic"},
		{[]string{"client_secret_post"}, true, "post"},
	} {
		w := newWorld(t)
		w.as.clients["conf"] = &fakeClient{secret: "s3cret:with/odd chars", post: c.post}
		w.as.tweak = func(m map[string]any) {
			if c.supported != nil {
				m["token_endpoint_auth_methods_supported"] = c.supported
			}
		}
		res, err := w.login(t, Settings{ClientID: "conf"}, func(l *Login) { l.ClientSecret = "s3cret:with/odd chars" })
		if err != nil {
			t.Fatalf("supported=%v: %v", c.supported, err)
		}
		if got := w.as.tokenAuth[len(w.as.tokenAuth)-1]; got != c.want {
			t.Errorf("supported=%v: authenticated with %s, want %s", c.supported, got, c.want)
		}
		if res.Grant.ClientSecret == "" || !strings.HasPrefix(res.Grant.AuthMethod, "client_secret_") {
			t.Errorf("the grant does not keep what a renewal needs: %+v", res.Grant)
		}
	}
}

func TestLoginRegistersAClientWhereTheServerAllowsItAndUsesItAgainNextTime(t *testing.T) {
	w := newWorld(t)
	first, err := w.login(t, Settings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.Client != "registered" || len(w.as.registrations) != 1 {
		t.Fatalf("client %q after %d registration(s)", first.Client, len(w.as.registrations))
	}
	reg := w.as.registrations[0]
	if reg["application_type"] != "native" {
		t.Errorf("application_type = %v; left out, an OpenID provider takes the client for a web one", reg["application_type"])
	}
	if reg["token_endpoint_auth_method"] != "none" || fmt.Sprint(reg["redirect_uris"]) != "["+w.as.lastAuthorize().Get("redirect_uri")+"]" {
		t.Errorf("registration %v", reg)
	}
	if !strings.Contains(fmt.Sprint(reg["grant_types"]), "refresh_token") {
		t.Errorf("grant_types %v leave out refresh_token", reg["grant_types"])
	}
	stored, _ := w.store.Registration(w.as.issuer())
	if stored == nil || stored.ClientID != first.Grant.ClientID {
		t.Fatalf("the registration was not filed under its issuer: %+v", stored)
	}

	second, err := w.login(t, Settings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if second.Client != "registered earlier" || len(w.as.registrations) != 1 {
		t.Fatalf("second login: client %q after %d registration(s)", second.Client, len(w.as.registrations))
	}
	if second.Grant.ClientID != first.Grant.ClientID {
		t.Errorf("second login used client %q, the first %q", second.Grant.ClientID, first.Grant.ClientID)
	}

	// A different port is a different redirect address, and the old
	// registration does not cover it.
	free, err := listen(0)
	if err != nil {
		t.Fatal(err)
	}
	free.close()
	third, err := w.login(t, Settings{CallbackPort: free.port}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if third.Client != "registered" || len(w.as.registrations) != 2 {
		t.Fatalf("third login on another port: client %q after %d registration(s)", third.Client, len(w.as.registrations))
	}
	if got := w.as.lastAuthorize().Get("redirect_uri"); got != fmt.Sprintf("http://localhost:%d/callback", free.port) {
		t.Errorf("the configured callback port was not used: %s", got)
	}
}

func TestAClientMetadataDocumentIsTheClientIDWhereTheServerReadsThem(t *testing.T) {
	const doc = "https://tools.example.com/aura-guard.json"

	w := newWorld(t)
	w.as.tweak = func(m map[string]any) { m["client_id_metadata_document_supported"] = true }
	w.as.clients[doc] = &fakeClient{}
	res, err := w.login(t, Settings{ClientMetadataURL: doc}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Client != "metadata document" || res.Grant.ClientID != doc || len(w.as.registrations) != 0 {
		t.Fatalf("client %q id %q after %d registration(s)", res.Client, res.Grant.ClientID, len(w.as.registrations))
	}

	// Where the server does not read them, the address is not sent as an id it
	// would not understand: registration is the fallback.
	w2 := newWorld(t)
	res, err = w2.login(t, Settings{ClientMetadataURL: doc}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Client != "registered" {
		t.Fatalf("client %q", res.Client)
	}

	// And an address that could not be a client id is refused before it is sent.
	w3 := newWorld(t)
	w3.as.tweak = func(m map[string]any) { m["client_id_metadata_document_supported"] = true }
	for _, bad := range []string{"http://tools.example.com/c.json", "https://tools.example.com", "https://tools.example.com/"} {
		if _, err := w3.login(t, Settings{ClientMetadataURL: bad}, nil); err == nil || !strings.Contains(err.Error(), "https address with a path") {
			t.Errorf("%s: err = %v", bad, err)
		}
	}
}

func TestWithNoWayToGetAClientIDTheErrorSaysWhatToDo(t *testing.T) {
	w := newWorld(t)
	w.as.tweak = func(m map[string]any) { delete(m, "registration_endpoint") }
	_, err := w.login(t, Settings{}, nil)
	if err == nil || !strings.Contains(err.Error(), `"clientId"`) || !strings.Contains(err.Error(), "/callback") {
		t.Fatalf("err = %v", err)
	}
	if len(w.as.authorize) != 0 {
		t.Error("the browser was sent off without a client id")
	}
}

func TestAResponseFromAnotherIssuerIsRejectedAndWhatItSaysIsNotRepeated(t *testing.T) {
	w := newWorld(t)
	w.as.clients["c"] = &fakeClient{}
	w.as.iss = "https://attacker.example"
	w.as.refuseWith = "access_denied"
	_, err := w.login(t, Settings{ClientID: "c"}, nil)
	if !errors.Is(err, errMixUp) {
		t.Fatalf("err = %v", err)
	}
	for _, leaked := range []string{"access_denied", "DESCRIPTION-FROM-THE-SERVER"} {
		if strings.Contains(err.Error(), leaked) {
			t.Errorf("the error repeats %q from a response that was not trusted: %v", leaked, err)
		}
	}
	if strings.Contains(w.b.page, "DESCRIPTION") || strings.Contains(w.b.page, "access_denied") {
		t.Errorf("the page repeats the response: %q", w.b.page)
	}
	if len(w.as.tokens) != 0 {
		t.Error("the token endpoint was asked after a response from the wrong issuer")
	}

	// With a code in it rather than an error, it is rejected the same way, and
	// the code goes nowhere.
	w2 := newWorld(t)
	w2.as.clients["c"] = &fakeClient{}
	w2.as.iss = w2.as.issuer() + "/" // one character off
	if _, err := w2.login(t, Settings{ClientID: "c"}, nil); !errors.Is(err, errMixUp) {
		t.Fatalf("err = %v", err)
	}
	if len(w2.as.tokens) != 0 {
		t.Error("a code from a response with the wrong issuer was sent to the token endpoint")
	}
	if g, _ := w2.store.Grant(w2.rs.mcp()); g != nil {
		t.Error("a grant was filed")
	}
}

func TestAResponseThatNamesNoIssuerIsJudgedByWhatTheServerPromised(t *testing.T) {
	// Promised and missing: not from this server.
	w := newWorld(t)
	w.as.clients["c"] = &fakeClient{}
	w.as.iss = "-"
	if _, err := w.login(t, Settings{ClientID: "c"}, nil); !errors.Is(err, errMixUp) {
		t.Fatalf("err = %v", err)
	}
	if len(w.as.tokens) != 0 {
		t.Error("the code was sent on")
	}

	// Not promised and missing: there is nothing to compare, and the flow goes on.
	w2 := newWorld(t)
	w2.as.clients["c"] = &fakeClient{}
	w2.as.iss = "-"
	w2.as.tweak = func(m map[string]any) { delete(m, "authorization_response_iss_parameter_supported") }
	if _, err := w2.login(t, Settings{ClientID: "c"}, nil); err != nil {
		t.Fatal(err)
	}

	// Not promised and present: compared all the same.
	w3 := newWorld(t)
	w3.as.clients["c"] = &fakeClient{}
	w3.as.iss = "https://attacker.example"
	w3.as.tweak = func(m map[string]any) { delete(m, "authorization_response_iss_parameter_supported") }
	if _, err := w3.login(t, Settings{ClientID: "c"}, nil); !errors.Is(err, errMixUp) {
		t.Fatalf("err = %v", err)
	}
}

func TestARequestThatIsNotTheAnswerDoesNotEndTheWait(t *testing.T) {
	w := newWorld(t)
	w.as.clients["c"] = &fakeClient{}
	var strayStatus int
	var strayPage string
	w.b.before = func(redirect string) {
		u, _ := url.Parse(redirect)
		q := u.Query()
		q.Set("state", "guessed")
		q.Set("code", "stolen-or-invented")
		u.RawQuery = q.Encode()
		strayPage, strayStatus = get(t, u.String())
		// And something that is not the callback at all.
		u.Path, u.RawQuery = "/", ""
		if _, status := get(t, u.String()); status != http.StatusNotFound {
			t.Errorf("a request for %s was answered %d", u, status)
		}
	}
	res, err := w.login(t, Settings{ClientID: "c"}, nil)
	if err != nil {
		t.Fatalf("the real answer was not accepted after a stray one: %v", err)
	}
	if strayStatus != http.StatusBadRequest || strings.Contains(strayPage, "Authorized") {
		t.Errorf("the stray request was answered %d %q", strayStatus, strayPage)
	}
	if got := w.as.lastToken().Get("code"); got == "stolen-or-invented" || res.Grant.AccessToken == "" {
		t.Errorf("the code sent on was %q", got)
	}
}

func TestTheAuthorizationServersRefusalIsReportedOnceItIsKnownToBeIts(t *testing.T) {
	w := newWorld(t)
	w.as.clients["c"] = &fakeClient{}
	w.as.refuseWith = "access_denied"
	_, err := w.login(t, Settings{ClientID: "c"}, nil)
	var ae *AuthorizationError
	if !errors.As(err, &ae) || ae.Code != "access_denied" || ae.Description != "DESCRIPTION-FROM-THE-SERVER" {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(w.b.page, "DESCRIPTION") {
		t.Errorf("the server's words were put in the page: %q", w.b.page)
	}
}

func TestTheRedirectAddressCanBeEnteredByHand(t *testing.T) {
	w := newWorld(t)
	w.as.clients["c"] = &fakeClient{}
	pasted := make(chan string, 3)
	var notes bytes.Buffer
	w.b.keep = func(redirect string) {
		pasted <- "not an address"
		// Somebody else's redirect, or last time's.
		pasted <- strings.Replace(redirect, "state=", "state=x", 1)
		pasted <- "  " + redirect + "\n"
	}
	res, err := w.login(t, Settings{ClientID: "c"}, func(l *Login) { l.Pasted, l.Notes = pasted, &notes })
	if err != nil {
		t.Fatal(err)
	}
	if res.Grant.AccessToken == "" {
		t.Fatal("no token")
	}
	if !strings.Contains(notes.String(), "not a redirect address") || !strings.Contains(notes.String(), "does not answer this request") {
		t.Errorf("the two wrong entries were not explained: %q", notes.String())
	}
}

func TestATokenThatIsNotABearerTokenIsRefused(t *testing.T) {
	for _, kind := range []string{"DPoP", "mac", ""} {
		w := newWorld(t)
		w.as.clients["c"] = &fakeClient{}
		w.as.tokenType = kind
		_, err := w.login(t, Settings{ClientID: "c"}, nil)
		if err == nil || !strings.Contains(err.Error(), "Bearer") {
			t.Errorf("token_type %q: err = %v", kind, err)
		}
		if g, _ := w.store.Grant(w.rs.mcp()); g != nil {
			t.Errorf("token_type %q: a grant was filed", kind)
		}
	}
}

func TestTheTokenEndpointsRefusalIsReported(t *testing.T) {
	w := newWorld(t)
	w.as.clients["c"] = &fakeClient{}
	w.as.failToken = "invalid_grant"
	_, err := w.login(t, Settings{ClientID: "c"}, nil)
	var te *TokenError
	if !errors.As(err, &te) || te.Code != "invalid_grant" || te.Status != http.StatusBadRequest {
		t.Fatalf("err = %v", err)
	}
}

func TestNobodyAuthorizingIsATimeoutAndACancelledLoginStops(t *testing.T) {
	w := newWorld(t)
	w.as.clients["c"] = &fakeClient{}
	_, err := w.login(t, Settings{ClientID: "c"}, func(l *Login) {
		l.Show, l.Wait = func(string) {}, 50*time.Millisecond
	})
	if err == nil || !strings.Contains(err.Error(), "nobody finished authorizing") {
		t.Fatalf("err = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	l := Login{ServerURL: w.rs.mcp(), Settings: Settings{ClientID: "c"}, Store: w.store,
		Show: func(string) { cancel() }, Wait: 10 * time.Second}
	if _, err := l.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestWhatIsAskedForIsWhatTheOperatorSaidOrWhatTheServerDidPlusWhatWasAskedBefore(t *testing.T) {
	as := &Server{Issuer: "https://as.example"}
	offline := &Server{Issuer: "https://as.example", ScopesSupported: []string{"offline_access", "a"}}
	prev := &Grant{Issuer: "https://as.example", Requested: []string{"a", "b"}, Wanted: []string{"c"}}
	elsewhere := &Grant{Issuer: "https://other.example", Requested: []string{"z"}}

	for name, c := range map[string]struct {
		l       Login
		as      *Server
		offered []string
		prev    *Grant
		want    []string
	}{
		"the refusal's scope, over what the server publishes": {
			Login{Challenge: Challenge{Scope: []string{"x"}}}, as, []string{"p", "q"}, nil, []string{"x"}},
		"what the server publishes, when the refusal named none": {
			Login{}, as, []string{"p", "q"}, nil, []string{"p", "q"}},
		"nothing at all, when neither says": {Login{}, as, nil, nil, nil},
		"together with what was asked and found missing before": {
			Login{Challenge: Challenge{Scope: []string{"x", "a"}}}, as, nil, prev, []string{"x", "a", "b", "c"}},
		"but not what was asked of another authorization server": {
			Login{Challenge: Challenge{Scope: []string{"x"}}}, as, nil, elsewhere, []string{"x"}},
		"the operator's list replaces all of it": {
			Login{Settings: Settings{Scopes: Scopes{"only", "these"}}, Challenge: Challenge{Scope: []string{"x"}}},
			as, []string{"p"}, prev, []string{"only", "these"}},
		"offline_access is added where the authorization server lists it": {
			Login{Challenge: Challenge{Scope: []string{"x"}}}, offline, nil, nil, []string{"x", "offline_access"}},
	} {
		if got := c.l.scopes(c.as, c.offered, c.prev); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: asked for %v, want %v", name, got, c.want)
		}
	}
}

func TestScopesAreReadAsAStringOrAList(t *testing.T) {
	for raw, want := range map[string]Scopes{
		`{"scopes": "channels:read  chat:write"}`:     {"channels:read", "chat:write"},
		`{"scopes": ["channels:read", "chat:write"]}`: {"channels:read", "chat:write"},
		`{"clientId": "x"}`:                           nil,
	} {
		var s Settings
		if err := json.Unmarshal([]byte(raw), &s); err != nil || !reflect.DeepEqual(s.Scopes, want) {
			t.Errorf("%s: read %v, %v", raw, s.Scopes, err)
		}
	}
	var s Settings
	if err := json.Unmarshal([]byte(`{"scopes": 7}`), &s); err == nil {
		t.Error("a number was read as scopes")
	}
}

func TestAnAddressTheOperatorGivesReplacesDiscoveryOfTheAuthorizationServer(t *testing.T) {
	// A server that asks for a token and publishes nothing about where to get
	// one: without the operator's help there is nowhere to go.
	w := newWorld(t)
	w.rs.docs = map[string]map[string]any{}
	w.as.clients["c"] = &fakeClient{}
	if _, err := w.login(t, Settings{ClientID: "c"}, func(l *Login) { l.Challenge = Challenge{} }); err == nil {
		t.Fatal("login went ahead with no metadata and no address")
	}

	// Metadata kept somewhere the standards do not look.
	w.as.metaAt = "nowhere-standard"
	odd := w.as.srv.URL + "/odd/place"
	w.as.mu.Lock()
	meta := w.as.metadata()
	w.as.mu.Unlock()
	w.rs.docs["/odd/place"] = meta
	res, err := w.login(t, Settings{ClientID: "c", AuthServerMetadataURL: w.rs.srv.URL + "/odd/place"},
		func(l *Login) { l.Challenge = Challenge{} })
	if err != nil {
		t.Fatalf("with %s: %v", odd, err)
	}
	// With no metadata from the server, the token is asked for the server's
	// own address.
	if res.Grant.Resource != w.rs.mcp() || w.as.lastToken().Get("resource") != w.rs.mcp() {
		t.Errorf("resource %q", res.Grant.Resource)
	}
}

func TestAClientIDIsNotCarriedToAnAuthorizationServerItWasNotRegisteredWith(t *testing.T) {
	w := newWorld(t)
	w.as.clients["c"] = &fakeClient{}
	if _, err := w.login(t, Settings{ClientID: "c"}, nil); err != nil {
		t.Fatal(err)
	}
	// The server starts naming another authorization server.
	other := newFakeAS(t, "")
	other.clients["c"] = &fakeClient{}
	w.rs.publish("/.well-known/oauth-protected-resource/mcp", other.issuer())
	_, err := w.login(t, Settings{ClientID: "c"}, nil)
	if err == nil || !strings.Contains(err.Error(), "now names the authorization server") {
		t.Fatalf("err = %v", err)
	}
	if len(other.authorize) != 0 {
		t.Error("the client id was presented to the new authorization server")
	}
	// Forgetting the old grant is the operator saying the move is real.
	if had, err := w.store.DeleteGrant(w.rs.mcp()); !had || err != nil {
		t.Fatalf("delete: %v %v", had, err)
	}
	w.b = &browser{t: t}
	if _, err := w.login(t, Settings{ClientID: "c"}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestLoginRefusesAServerATokenShouldNotTravelTo(t *testing.T) {
	l := Login{ServerURL: "http://mcp.example.com/mcp", Store: Open(t.TempDir())}
	if _, err := l.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "plain http") {
		t.Fatalf("err = %v", err)
	}
	if _, err := (Login{ServerURL: "https://mcp.example.com/mcp"}).Run(context.Background()); err == nil {
		t.Fatal("login ran with nowhere to keep the grant")
	}
}
