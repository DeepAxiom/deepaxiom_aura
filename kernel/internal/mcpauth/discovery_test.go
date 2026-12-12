package mcpauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestTheBearerChallengeIsReadOutOfWhateverElseIsInTheHeader(t *testing.T) {
	cases := []struct {
		name   string
		values []string
		want   Challenge
		found  bool
	}{
		{"the form the specification shows",
			[]string{`Bearer resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource", scope="files:read"`},
			Challenge{ResourceMetadata: "https://mcp.example.com/.well-known/oauth-protected-resource", Scope: []string{"files:read"}}, true},
		{"a refusal for scope, with a comma inside a quoted description",
			[]string{`Bearer error="insufficient_scope", scope="files:write files:admin", error_description="Write access, and nothing less, is required"`},
			Challenge{Error: "insufficient_scope", Scope: []string{"files:write", "files:admin"},
				ErrorDescription: "Write access, and nothing less, is required"}, true},
		{"after another scheme in the same header",
			[]string{`Basic realm="ops, staging", Bearer realm="mcp", resource_metadata="https://a.example/prm"`},
			Challenge{ResourceMetadata: "https://a.example/prm"}, true},
		{"before another scheme, whose parameters are not taken for its own",
			[]string{`Bearer scope="a", Digest realm="x", scope="b"`},
			Challenge{Scope: []string{"a"}}, true},
		{"in the second of two headers",
			[]string{`Negotiate abc==`, `bearer resource_metadata=https://a.example/prm`},
			Challenge{ResourceMetadata: "https://a.example/prm"}, true},
		{"with an escaped quote", []string{`Bearer error_description="the \"mcp\" scope"`},
			Challenge{ErrorDescription: `the "mcp" scope`}, true},
		{"bare, with nothing said", []string{`Bearer`}, Challenge{}, true},
		{"absent: another scheme only", []string{`Basic realm="x", scope="a"`}, Challenge{}, false},
		{"absent: no header", nil, Challenge{}, false},
	}
	for _, c := range cases {
		got, found := ParseChallenge(c.values)
		if found != c.found || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %+v (found=%v)\nwant %+v (found=%v)", c.name, got, found, c.want, c.found)
		}
	}
	if !(Challenge{Error: "insufficient_scope"}).InsufficientScope() || (Challenge{Error: "invalid_token"}).InsufficientScope() {
		t.Error("InsufficientScope does not tell the two refusals apart")
	}
}

func TestTheCanonicalAddressDropsOnlyWhatDoesNotIdentifyAServer(t *testing.T) {
	for in, want := range map[string]string{
		"https://MCP.Example.com/mcp":                    "https://mcp.example.com/mcp",
		"HTTPS://mcp.example.com/":                       "https://mcp.example.com",
		"https://mcp.example.com":                        "https://mcp.example.com",
		"https://mcp.example.com:8443/Server/x/":         "https://mcp.example.com:8443/Server/x/",
		"https://user:pw@mcp.example.com/mcp?key=1#frag": "https://mcp.example.com/mcp",
		"http://localhost:9000/mcp":                      "http://localhost:9000/mcp",
	} {
		got, err := Canonical(in)
		if err != nil || got != want {
			t.Errorf("Canonical(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"mcp.example.com", "ftp://mcp.example.com/x", "", "/mcp"} {
		if got, err := Canonical(bad); err == nil {
			t.Errorf("Canonical(%q) = %q, and it is not the address of an MCP server", bad, got)
		}
	}
}

func TestATokenTravelsOverTLSOrNotOffThisMachine(t *testing.T) {
	for _, ok := range []string{"https://mcp.example.com/mcp", "http://localhost:9000/mcp", "http://127.0.0.1/mcp", "http://[::1]:8/mcp"} {
		if err := SafeForToken(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"http://mcp.example.com/mcp", "http://10.0.0.7/mcp", "ws://localhost/mcp"} {
		if SafeForToken(bad) == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func discovererFor(t *testing.T, serverURL string) (*discoverer, *url.URL) {
	t.Helper()
	u, err := url.Parse(serverURL)
	if err != nil {
		t.Fatal(err)
	}
	return newDiscoverer(authClient(), u), u
}

func TestResourceMetadataIsFoundWhereTheChallengeSaysAndOtherwiseWhereTheStandardSays(t *testing.T) {
	ctx := context.Background()

	t.Run("at the address in the challenge, and nowhere else is asked", func(t *testing.T) {
		rs := newFakeRS(t)
		rs.publish("/somewhere/else", "https://as.example")
		d, u := discovererFor(t, rs.mcp())
		res, err := d.resource(ctx, u, Challenge{ResourceMetadata: rs.srv.URL + "/somewhere/else"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Resource != rs.mcp() || !reflect.DeepEqual(res.AuthorizationServers, []string{"https://as.example"}) {
			t.Fatalf("read %+v", res)
		}
		if !reflect.DeepEqual(rs.hits, []string{"/somewhere/else"}) {
			t.Fatalf("asked %v", rs.hits)
		}
	})

	t.Run("at the well-known address for the server's own path", func(t *testing.T) {
		rs := newFakeRS(t)
		rs.publish("/.well-known/oauth-protected-resource/mcp", "https://as.example")
		rs.publish("/.well-known/oauth-protected-resource", "https://wrong.example")
		d, u := discovererFor(t, rs.mcp())
		res, err := d.resource(ctx, u, Challenge{})
		if err != nil {
			t.Fatal(err)
		}
		if res.AuthorizationServers[0] != "https://as.example" {
			t.Fatalf("the root document was preferred over the one for the path: %+v", res)
		}
	})

	t.Run("at the root, when there is nothing for the path", func(t *testing.T) {
		rs := newFakeRS(t)
		rs.publish("/.well-known/oauth-protected-resource", "https://as.example")
		d, u := discovererFor(t, rs.mcp())
		if _, err := d.resource(ctx, u, Challenge{}); err != nil {
			t.Fatal(err)
		}
		want := []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource"}
		if !reflect.DeepEqual(rs.hits, want) {
			t.Fatalf("asked %v, want %v", rs.hits, want)
		}
	})

	t.Run("and a server that publishes nothing is said to publish nothing", func(t *testing.T) {
		rs := newFakeRS(t)
		d, u := discovererFor(t, rs.mcp())
		_, err := d.resource(ctx, u, Challenge{})
		if err == nil || !strings.Contains(err.Error(), "publishes no protected resource metadata") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestMetadataThatDescribesAnotherServerIsRefused(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		resource func(rs *fakeRS) any
		ok       bool
	}{
		"the endpoint itself":                         {func(rs *fakeRS) any { return rs.srv.URL + "/mcp" }, true},
		"the origin the endpoint lives under":         {func(rs *fakeRS) any { return rs.srv.URL }, true},
		"the origin, with its slash":                  {func(rs *fakeRS) any { return rs.srv.URL + "/" }, true},
		"another host":                                {func(rs *fakeRS) any { return "https://victim.example/mcp" }, false},
		"a sibling whose path merely starts the same": {func(rs *fakeRS) any { return rs.srv.URL + "/mc" }, false},
		"a path below the endpoint":                   {func(rs *fakeRS) any { return rs.srv.URL + "/mcp/admin" }, false},
		"nothing at all":                              {func(rs *fakeRS) any { return nil }, false},
	} {
		rs := newFakeRS(t)
		rs.publish("/prm", "https://as.example")
		if r := c.resource(rs); r == nil {
			delete(rs.docs["/prm"], "resource")
		} else {
			rs.docs["/prm"]["resource"] = r
		}
		d, u := discovererFor(t, rs.mcp())
		_, err := d.resource(ctx, u, Challenge{ResourceMetadata: rs.srv.URL + "/prm"})
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want accepted = %v", name, err, c.ok)
		}
	}

	t.Run("and one that names no authorization server is no use", func(t *testing.T) {
		rs := newFakeRS(t)
		rs.publish("/prm")
		d, u := discovererFor(t, rs.mcp())
		_, err := d.resource(ctx, u, Challenge{ResourceMetadata: rs.srv.URL + "/prm"})
		if err == nil || !strings.Contains(err.Error(), "names no authorization server") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestAuthorizationServerMetadataIsLookedForInTheOrderTheSpecificationGives(t *testing.T) {
	ctx := context.Background()
	rs := newFakeRS(t)
	d, _ := discovererFor(t, rs.mcp())

	withPath := []string{
		"/.well-known/oauth-authorization-server/tenant",
		"/.well-known/openid-configuration/tenant",
		"/tenant/.well-known/openid-configuration",
	}
	for i, at := range []string{"oauth", "oidc", "oidc-appended"} {
		as := newFakeAS(t, "/tenant")
		as.metaAt = at
		s, err := d.server(ctx, as.issuer())
		if err != nil {
			t.Fatalf("metadata served as %s: %v", at, err)
		}
		if s.TokenEndpoint != as.issuer()+"/token" || !s.IssParameter {
			t.Fatalf("metadata served as %s read as %+v", at, s)
		}
		if !reflect.DeepEqual(as.fetched, withPath[:i+1]) {
			t.Errorf("issuer with a path, metadata served as %s: asked %v, want %v", at, as.fetched, withPath[:i+1])
		}
	}

	bare := []string{"/.well-known/oauth-authorization-server", "/.well-known/openid-configuration"}
	for i, at := range []string{"oauth", "oidc"} {
		as := newFakeAS(t, "")
		as.metaAt = at
		if _, err := d.server(ctx, as.issuer()); err != nil {
			t.Fatalf("metadata served as %s: %v", at, err)
		}
		if !reflect.DeepEqual(as.fetched, bare[:i+1]) {
			t.Errorf("issuer without a path, metadata served as %s: asked %v, want %v", at, as.fetched, bare[:i+1])
		}
	}
}

func TestAnAuthorizationServerThatAnswersToAnotherNameIsRefused(t *testing.T) {
	rs := newFakeRS(t)
	d, _ := discovererFor(t, rs.mcp())
	as := newFakeAS(t, "")
	as.tweak = func(m map[string]any) { m["issuer"] = "https://honest.example" }
	_, err := d.server(context.Background(), as.issuer())
	if err == nil || !strings.Contains(err.Error(), `is for issuer "https://honest.example"`) {
		t.Fatalf("err = %v", err)
	}

	// The same address spelled with a trailing slash is another name. The
	// comparison is of strings, on purpose.
	as2 := newFakeAS(t, "")
	as2.tweak = func(m map[string]any) { m["issuer"] = as2.issuer() + "/" }
	if _, err := d.server(context.Background(), as2.issuer()); err == nil {
		t.Fatal("an issuer that differs by a trailing slash was accepted")
	}
}

func TestAnAuthorizationServerThatDoesNotPromisePKCEIsNotUsed(t *testing.T) {
	rs := newFakeRS(t)
	d, _ := discovererFor(t, rs.mcp())
	for name, tweak := range map[string]func(map[string]any){
		"says nothing about it": func(m map[string]any) { delete(m, "code_challenge_methods_supported") },
		"offers only plain":     func(m map[string]any) { m["code_challenge_methods_supported"] = []string{"plain"} },
	} {
		as := newFakeAS(t, "")
		as.tweak = tweak
		_, err := d.server(context.Background(), as.issuer())
		if err == nil || !strings.Contains(err.Error(), "PKCE") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestAServerElsewhereCannotPointThisClientAtPlainHTTP(t *testing.T) {
	// A local server that would answer, to show the refusal is not for want of
	// anything listening.
	hits := 0
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		writeJSON(w, http.StatusOK, map[string]any{"resource": "https://mcp.example.com/mcp",
			"authorization_servers": []string{"https://as.example"}})
	}))
	defer local.Close()

	d, u := discovererFor(t, "https://mcp.example.com/mcp")
	_, err := d.resource(context.Background(), u, Challenge{ResourceMetadata: local.URL + "/prm"})
	if err == nil || !strings.Contains(err.Error(), "plain http") {
		t.Fatalf("err = %v", err)
	}
	if _, err := d.server(context.Background(), local.URL); err == nil || !strings.Contains(err.Error(), "plain http") {
		t.Fatalf("an authorization server over plain http was accepted for a remote MCP server: %v", err)
	}
	if hits != 0 {
		t.Fatalf("the local address was fetched %d time(s)", hits)
	}

	// The same documents are fine for an MCP server that is itself local.
	as := newFakeAS(t, "")
	as.tweak = func(m map[string]any) { m["token_endpoint"] = "http://as.example.com/token" }
	dl, _ := discovererFor(t, "http://localhost:9000/mcp")
	if _, err := dl.server(context.Background(), as.issuer()); err == nil || !strings.Contains(err.Error(), "plain http") {
		t.Fatalf("a token endpoint over plain http on another machine was accepted: %v", err)
	}
}

func TestMetadataIsNotFollowedThroughARedirect(t *testing.T) {
	as := newFakeAS(t, "")
	hop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, as.srv.URL+r.URL.Path, http.StatusFound)
	}))
	defer hop.Close()
	rs := newFakeRS(t)
	d, _ := discovererFor(t, rs.mcp())
	if _, err := d.server(context.Background(), hop.URL); err == nil {
		t.Fatal("metadata reached through a redirect was used")
	}
	if len(as.fetched) != 0 {
		t.Fatalf("the redirect was followed to %v", as.fetched)
	}
}
