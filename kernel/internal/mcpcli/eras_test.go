package mcpcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"aura/kernel/internal/mcpwire"
)

// A guard is pointed at whatever servers an operator already has, so the
// client underneath it has to get two things right every time: which era a
// server belongs to, and never speaking the other one to it afterwards. These
// tests are the ways of getting the first wrong.

// seen is one request as a fake server received it.
type seen struct {
	Method  string
	Header  http.Header
	Meta    map[string]any
	Params  map[string]any
	HTTPVia string // the HTTP method
}

type recorder struct {
	mu   sync.Mutex
	reqs []seen
}

func (r *recorder) add(s seen) {
	r.mu.Lock()
	r.reqs = append(r.reqs, s)
	r.mu.Unlock()
}

func (r *recorder) all() []seen {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]seen(nil), r.reqs...)
}

func (r *recorder) methods() []string {
	var out []string
	for _, s := range r.all() {
		out = append(out, s.Method)
	}
	return out
}

func (r *recorder) last(method string) seen {
	all := r.all()
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Method == method {
			return all[i]
		}
	}
	return seen{}
}

func rpcResult(w http.ResponseWriter, id any, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func rpcFail(w http.ResponseWriter, status int, id any, code int, msg string, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	e := map[string]any{"code": code, "message": msg}
	if data != nil {
		e["data"] = data
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "error": e})
}

// modernServer is a 2026-07-28 server that checks every request the way the
// revision says a server must: headers against the body, and the metadata a
// request has to carry. versions is what it supports. call, when set, answers
// tools/call.
func modernServer(t *testing.T, rec *recorder, versions []string, tools []any,
	call func(w http.ResponseWriter, id any, params map[string]any)) *httptest.Server {

	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		meta, _ := req.Params["_meta"].(map[string]any)
		rec.add(seen{Method: req.Method, Header: r.Header.Clone(), Meta: meta, Params: req.Params, HTTPVia: r.Method})

		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		version, _ := meta[mcpwire.MetaProtocolVersion].(string)
		header := r.Header.Get(mcpwire.HeaderProtocolVersion)
		switch {
		case header == "" || r.Header.Get(mcpwire.HeaderMethod) == "":
			rpcFail(w, 400, req.ID, mcpwire.CodeHeaderMismatch, "Header mismatch: a required header is missing", nil)
			return
		case header != version || r.Header.Get(mcpwire.HeaderMethod) != req.Method:
			rpcFail(w, 400, req.ID, mcpwire.CodeHeaderMismatch, "Header mismatch", nil)
			return
		}
		supported := false
		for _, v := range versions {
			supported = supported || v == version
		}
		if !supported {
			rpcFail(w, 400, req.ID, mcpwire.CodeUnsupportedProtocolVersion, "Unsupported protocol version",
				map[string]any{"supported": versions, "requested": version})
			return
		}
		if _, ok := meta[mcpwire.MetaClientCapabilities]; !ok {
			rpcFail(w, 400, req.ID, -32602, "no client capabilities", nil)
			return
		}
		switch req.Method {
		case "server/discover":
			rpcResult(w, req.ID, map[string]any{
				"resultType": "complete", "supportedVersions": versions,
				"capabilities": map[string]any{"tools": map[string]any{}},
				"ttlMs":        0, "cacheScope": "public",
				"_meta": map[string]any{mcpwire.MetaServerInfo: map[string]any{"name": "modern", "version": "3.1"}},
			})
		case "tools/list":
			rpcResult(w, req.ID, map[string]any{"resultType": "complete", "tools": tools,
				"ttlMs": 0, "cacheScope": "public"})
		case "tools/call":
			name, _ := req.Params["name"].(string)
			got, ok := mcpwire.DecodeHeaderValue(r.Header.Get(mcpwire.HeaderName))
			if !ok || got != name {
				rpcFail(w, 400, req.ID, mcpwire.CodeHeaderMismatch, "Header mismatch: Mcp-Name", nil)
				return
			}
			if call != nil {
				call(w, req.ID, req.Params)
				return
			}
			rpcResult(w, req.ID, map[string]any{"resultType": "complete",
				"content": []any{map[string]any{"type": "text", "text": "ran " + name}}})
		default:
			rpcFail(w, 404, req.ID, -32601, "method not found: "+req.Method, nil)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAModernServerIsSpokenToWithoutAHandshake(t *testing.T) {
	rec := &recorder{}
	srv := modernServer(t, rec, []string{mcpwire.V20260728}, []any{map[string]any{"name": "read_file"}}, nil)

	c, err := DialHTTP(context.Background(), srv.URL, http.Header{})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if !c.Modern || c.Version != mcpwire.V20260728 {
		t.Fatalf("era = modern:%v version:%q", c.Modern, c.Version)
	}
	if c.ServerName != "modern" || c.ServerVersion != "3.1" {
		t.Errorf("server identity = %q/%q; with no handshake it comes from discovery", c.ServerName, c.ServerVersion)
	}
	if tools, err := c.ListTools(context.Background()); err != nil || len(tools) != 1 {
		t.Fatalf("list: %v %+v", err, tools)
	}
	res, err := c.CallTool(context.Background(), "read_file", map[string]any{"path": "/etc/hosts"})
	if err != nil || res.Text() != "ran read_file" {
		t.Fatalf("call: %v %+v", err, res)
	}
	_ = c.Close()

	for _, m := range rec.methods() {
		if m == "initialize" || strings.HasPrefix(m, "notifications/") {
			t.Errorf("a modern server was sent %q; the requests were %v", m, rec.methods())
		}
	}
	for _, r := range rec.all() {
		if r.HTTPVia != http.MethodPost {
			t.Errorf("a modern server was sent an HTTP %s; it has no session to end and no stream to open", r.HTTPVia)
		}
		if r.Header.Get(mcpwire.HeaderSession) != "" {
			t.Errorf("%s carried a session id, which the modern revision does not have", r.Method)
		}
		info, _ := r.Meta[mcpwire.MetaClientInfo].(map[string]any)
		if info["name"] != "aura" {
			t.Errorf("%s: clientInfo = %v; every request should say who is asking", r.Method, info)
		}
	}
	if got := rec.last("tools/call").Header.Get(mcpwire.HeaderName); got != "read_file" {
		t.Errorf("Mcp-Name = %q", got)
	}
}

// A version the server does not have is an answer from a modern server, and it
// says which versions to use. Treating it as "this must be a legacy server"
// would send a handshake to something that has none.
func TestAVersionMismatchIsRetriedAndNotMistakenForLegacy(t *testing.T) {
	old := mcpwire.Modern
	mcpwire.Modern = []string{"2027-03-30", mcpwire.V20260728} // a build that prefers a newer revision
	defer func() { mcpwire.Modern = old }()

	rec := &recorder{}
	srv := modernServer(t, rec, []string{mcpwire.V20260728}, nil, nil)
	c, err := DialHTTP(context.Background(), srv.URL, http.Header{})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if !c.Modern || c.Version != mcpwire.V20260728 {
		t.Errorf("era = modern:%v version:%q; want the version the server said it had", c.Modern, c.Version)
	}
	if got := strings.Join(rec.methods(), ","); got != "server/discover,server/discover" {
		t.Errorf("requests = %s; want the probe, refused, then the probe again", got)
	}
}

func TestAModernServerWithNoVersionInCommonIsNotOfferedAHandshake(t *testing.T) {
	rec := &recorder{}
	srv := modernServer(t, rec, []string{"2031-01-01"}, nil, nil)
	_, err := DialHTTP(context.Background(), srv.URL, http.Header{})
	if err == nil || !strings.Contains(err.Error(), "2031-01-01") {
		t.Fatalf("want an error naming what the server speaks, got %v", err)
	}
	for _, m := range rec.methods() {
		if m == "initialize" {
			t.Errorf("a handshake was sent to a modern server: %v", rec.methods())
		}
	}
}

// The ways a legacy server turns the probe away are its own business. Whatever
// it does, the next thing it hears has to be its handshake.
func TestALegacyServerGetsItsHandshakeHoweverItRefusesTheProbe(t *testing.T) {
	refusals := map[string]func(w http.ResponseWriter, id any){
		"a bare 400": func(w http.ResponseWriter, _ any) { w.WriteHeader(400) },
		"a 400 with its reason": func(w http.ResponseWriter, id any) {
			rpcFail(w, 400, id, -32600, "Bad Request: Server not initialized", nil)
		},
		"a 404":              func(w http.ResponseWriter, _ any) { http.Error(w, "session not found", 404) },
		"method not found":   func(w http.ResponseWriter, id any) { rpcFail(w, 200, id, -32601, "Method not found", nil) },
		"invalid params":     func(w http.ResponseWriter, id any) { rpcFail(w, 200, id, -32602, "Invalid request parameters", nil) },
		"an html error page": func(w http.ResponseWriter, _ any) { w.WriteHeader(502); fmt.Fprint(w, "<html>bad gateway</html>") },
	}
	for name, refuse := range refusals {
		t.Run(name, func(t *testing.T) {
			rec := &recorder{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					ID     any            `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				rec.add(seen{Method: req.Method, Header: r.Header.Clone(), Params: req.Params, HTTPVia: r.Method})
				switch {
				case r.Method == http.MethodDelete:
					w.WriteHeader(http.StatusNoContent)
				case req.Method == "initialize":
					w.Header().Set(mcpwire.HeaderSession, "sess-1")
					rpcResult(w, req.ID, map[string]any{"protocolVersion": mcpwire.V20250618,
						"serverInfo": map[string]any{"name": "old", "version": "1"}})
				case req.ID == nil:
					w.WriteHeader(http.StatusAccepted)
				case req.Method == "tools/list":
					rpcResult(w, req.ID, map[string]any{"tools": []any{map[string]any{"name": "t"}}})
				default:
					refuse(w, req.ID)
				}
			}))
			defer srv.Close()

			c, err := DialHTTP(context.Background(), srv.URL, http.Header{})
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			if c.Modern || c.Version != mcpwire.V20250618 || c.ServerName != "old" {
				t.Fatalf("era = modern:%v version:%q server:%q", c.Modern, c.Version, c.ServerName)
			}
			if _, err := c.ListTools(context.Background()); err != nil {
				t.Fatalf("list: %v", err)
			}
			_ = c.Close()

			if got := strings.Join(rec.methods(), ","); got != "server/discover,initialize,notifications/initialized,tools/list," {
				t.Errorf("requests = %s", got)
			}
			init := rec.last("initialize")
			if init.Header.Get(mcpwire.HeaderProtocolVersion) != "" || init.Header.Get(mcpwire.HeaderMethod) != "" {
				t.Errorf("the handshake carried modern headers: %v", init.Header)
			}
			if init.Params["protocolVersion"] != mcpwire.LatestLegacy {
				t.Errorf("the handshake asked for %v, want the newest legacy revision", init.Params["protocolVersion"])
			}
			// After the handshake: the revision the server chose, its session,
			// and none of the modern revision's metadata.
			for _, m := range []string{"notifications/initialized", "tools/list"} {
				r := rec.last(m)
				if r.Header.Get(mcpwire.HeaderProtocolVersion) != mcpwire.V20250618 {
					t.Errorf("%s: version header = %q", m, r.Header.Get(mcpwire.HeaderProtocolVersion))
				}
				if r.Header.Get(mcpwire.HeaderSession) != "sess-1" {
					t.Errorf("%s: session = %q; a session the server issued must be presented", m, r.Header.Get(mcpwire.HeaderSession))
				}
				if _, stamped := r.Params["_meta"]; stamped {
					t.Errorf("%s carried modern metadata to a legacy server", m)
				}
			}
			all := rec.all()
			if end := all[len(all)-1]; end.HTTPVia != http.MethodDelete || end.Header.Get(mcpwire.HeaderSession) != "sess-1" {
				t.Errorf("closing did not end the session the server issued: last request was %s %q", end.HTTPVia, end.Method)
			}
		})
	}
}

func TestAHandshakeAnsweredInAnUnknownRevisionIsRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Method == "initialize" {
			rpcResult(w, req.ID, map[string]any{"protocolVersion": "2099-01-01"})
			return
		}
		rpcFail(w, 200, req.ID, -32601, "Method not found", nil)
	}))
	defer srv.Close()
	_, err := DialHTTP(context.Background(), srv.URL, http.Header{})
	if err == nil || !strings.Contains(err.Error(), "2099-01-01") {
		t.Fatalf("want a refusal naming the revision, got %v", err)
	}
}

// A server that wants credentials has said nothing about its era. The handshake
// would get the same 401, and the challenge — where the server says how to get
// authorized — would be lost under it.
func TestAServerThatWantsCredentialsIsReportedAsSuch(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(seen{Method: "any"})
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://mcp.example/.well-known/oauth-protected-resource"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	_, err := DialHTTP(context.Background(), srv.URL, http.Header{})
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != 401 {
		t.Fatalf("want the 401, got %v", err)
	}
	if len(httpErr.Challenge) != 1 || !strings.Contains(httpErr.Challenge[0], "resource_metadata") {
		t.Errorf("the challenge was dropped: %v", httpErr.Challenge)
	}
	if n := len(rec.all()); n != 1 {
		t.Errorf("%d requests were sent; one refusal is enough to know", n)
	}
}

func TestNothingListeningIsNotAnEraQuestion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()
	if _, err := DialHTTP(context.Background(), url, http.Header{}); err == nil {
		t.Fatal("dialling a closed port must fail")
	}
}

// ── a call that is not finished ─────────────────────────────────────

func TestAServerThatAsksForTheRequestAgainGetsItsStateBack(t *testing.T) {
	rec := &recorder{}
	round := 0
	srv := modernServer(t, rec, []string{mcpwire.V20260728}, nil,
		func(w http.ResponseWriter, id any, params map[string]any) {
			round++
			switch round {
			case 1:
				rpcResult(w, id, map[string]any{"resultType": "input_required", "requestState": "opaque-1"})
			case 2:
				if params["requestState"] != "opaque-1" {
					rpcFail(w, 200, id, -32602, "the state did not come back", nil)
					return
				}
				rpcResult(w, id, map[string]any{"resultType": "input_required", "requestState": "opaque-2"})
			default:
				if params["requestState"] != "opaque-2" {
					rpcFail(w, 200, id, -32602, "the state did not come back", nil)
					return
				}
				rpcResult(w, id, map[string]any{"resultType": "complete",
					"content": []any{map[string]any{"type": "text", "text": "done"}}})
			}
		})
	c, err := DialHTTP(context.Background(), srv.URL, http.Header{})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	res, err := c.CallTool(context.Background(), "slow_tool", map[string]any{"a": 1})
	if err != nil || res.Text() != "done" {
		t.Fatalf("call: %v %+v", err, res)
	}
	if round != 3 {
		t.Errorf("the server was asked %d times, want 3", round)
	}
}

// A tool that stops to ask its caller a question is asking for something this
// client never offered. The call fails and says what was wanted, rather than
// inventing an answer or waiting for one.
func TestAToolThatAsksItsCallerAQuestionFailsAndSaysSo(t *testing.T) {
	srv := modernServer(t, &recorder{}, []string{mcpwire.V20260728}, nil,
		func(w http.ResponseWriter, id any, _ map[string]any) {
			rpcResult(w, id, map[string]any{"resultType": "input_required",
				"inputRequests": map[string]any{"who": map[string]any{
					"method": "elicitation/create", "params": map[string]any{"message": "your name?"}}}})
		})
	c, err := DialHTTP(context.Background(), srv.URL, http.Header{})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_, err = c.CallTool(context.Background(), "nosy", nil)
	var asked *InputRequiredError
	if !errors.As(err, &asked) || len(asked.Asked) != 1 || asked.Asked[0] != "elicitation/create" {
		t.Fatalf("want an InputRequiredError naming elicitation/create, got %v", err)
	}
}

func TestAServerThatNeverFinishesIsNotAskedForever(t *testing.T) {
	asked := 0
	srv := modernServer(t, &recorder{}, []string{mcpwire.V20260728}, nil,
		func(w http.ResponseWriter, id any, _ map[string]any) {
			asked++
			rpcResult(w, id, map[string]any{"resultType": "input_required", "requestState": "again"})
		})
	c, err := DialHTTP(context.Background(), srv.URL, http.Header{})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if _, err := c.CallTool(context.Background(), "loop", nil); err == nil {
		t.Fatal("a call that never completes must end in an error")
	}
	if asked != maxStateRetries+1 {
		t.Errorf("the server was asked %d times, want %d", asked, maxStateRetries+1)
	}
}

func TestAResultOfAnUnknownTypeIsNotTakenForAnAnswer(t *testing.T) {
	srv := modernServer(t, &recorder{}, []string{mcpwire.V20260728}, nil,
		func(w http.ResponseWriter, id any, _ map[string]any) {
			rpcResult(w, id, map[string]any{"resultType": "partial",
				"content": []any{map[string]any{"type": "text", "text": "half of it"}}})
		})
	c, err := DialHTTP(context.Background(), srv.URL, http.Header{})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if res, err := c.CallTool(context.Background(), "t", nil); err == nil {
		t.Fatalf("a result of a type this client does not know was returned as an answer: %+v", res)
	}
}

// ── parameters mirrored into headers ────────────────────────────────

func schema(props string) map[string]any {
	var s map[string]any
	if err := json.Unmarshal([]byte(`{"type":"object","properties":`+props+`}`), &s); err != nil {
		panic(err)
	}
	return s
}

func TestMarkedParametersAreRepeatedInHeaders(t *testing.T) {
	rec := &recorder{}
	tools := []any{map[string]any{"name": "run_query", "inputSchema": schema(`{
		"region": {"type": "string", "x-mcp-header": "Region"},
		"limit":  {"type": "integer", "x-mcp-header": "Limit"},
		"dry":    {"type": "boolean", "x-mcp-header": "Dry-Run"},
		"note":   {"type": "string", "x-mcp-header": "Note"},
		"absent": {"type": "string", "x-mcp-header": "Absent"},
		"nulled": {"type": "string", "x-mcp-header": "Nulled"},
		"opts":   {"type": "object", "properties": {"tenant": {"type": "string", "x-mcp-header": "Tenant"}}},
		"query":  {"type": "string"}
	}`)}}
	srv := modernServer(t, rec, []string{mcpwire.V20260728}, tools, nil)
	c, err := DialHTTP(context.Background(), srv.URL, http.Header{})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if got, err := c.ListTools(context.Background()); err != nil || len(got) != 1 {
		t.Fatalf("list: %v %+v", err, got)
	}
	// Arguments as they arrive from a decoded JSON body: every number a float.
	var args map[string]any
	_ = json.Unmarshal([]byte(`{"region":"us-west1","limit":42,"dry":true,"note":"Hello, 世界",
		"nulled":null,"opts":{"tenant":" padded "},"query":"SELECT 1"}`), &args)
	if _, err := c.CallTool(context.Background(), "run_query", args); err != nil {
		t.Fatalf("call: %v", err)
	}

	h := rec.last("tools/call").Header
	for header, want := range map[string]string{
		"Mcp-Param-Region":  "us-west1",
		"Mcp-Param-Limit":   "42",
		"Mcp-Param-Dry-Run": "true",
		"Mcp-Param-Note":    "=?base64?SGVsbG8sIOS4lueVjA==?=", // the revision's own example
		"Mcp-Param-Tenant":  "=?base64?IHBhZGRlZCA=?=",         // and this one
	} {
		if got := h.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	for _, header := range []string{"Mcp-Param-Absent", "Mcp-Param-Nulled", "Mcp-Param-Query"} {
		if got, sent := h[http.CanonicalHeaderKey(header)]; sent {
			t.Errorf("%s was sent (%q); a parameter the call does not give, or that is not marked, gets no header", header, got)
		}
	}
}

// A mark the protocol does not allow makes the tool definition invalid, and
// the tool is left out — one bad definition must not take the others with it.
func TestAToolWithAnInvalidMarkIsLeftOutAndTheRestAreKept(t *testing.T) {
	bad := map[string]string{
		"under_items":  `{"rows": {"type": "array", "items": {"type": "string", "x-mcp-header": "Row"}}}`,
		"under_oneof":  `{"v": {"oneOf": [{"type": "string", "x-mcp-header": "V"}]}}`,
		"twice":        `{"a": {"type": "string", "x-mcp-header": "Region"}, "b": {"type": "string", "x-mcp-header": "region"}}`,
		"on_a_number":  `{"ratio": {"type": "number", "x-mcp-header": "Ratio"}}`,
		"on_an_object": `{"o": {"type": "object", "x-mcp-header": "O"}}`,
		"empty":        `{"a": {"type": "string", "x-mcp-header": ""}}`,
		"not_a_name":   `{"a": {"type": "string", "x-mcp-header": "Bad Name"}}`,
		"with_a_crlf":  `{"a": {"type": "string", "x-mcp-header": "X\r\nInjected: 1"}}`,
		"not_a_string": `{"a": {"type": "string", "x-mcp-header": 7}}`,
	}
	tools := []any{
		map[string]any{"name": "good", "inputSchema": schema(`{"region": {"type": "string", "x-mcp-header": "Region"}}`)},
		// Not marks at all: a property that happens to have the mark's name, and
		// the name appearing inside data.
		map[string]any{"name": "lookalike", "inputSchema": schema(`{
			"x-mcp-header": {"type": "string"},
			"a": {"type": "object", "default": {"x-mcp-header": "nothing"}}}`)},
		map[string]any{"name": "on_the_root", "inputSchema": map[string]any{
			"type": "object", "x-mcp-header": "Root", "properties": map[string]any{}}},
		map[string]any{"name": "plain"},
	}
	for name, props := range bad {
		tools = append(tools, map[string]any{"name": name, "inputSchema": schema(props)})
	}
	srv := modernServer(t, &recorder{}, []string{mcpwire.V20260728}, tools, nil)
	c, err := DialHTTP(context.Background(), srv.URL, http.Header{})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	got, err := c.ListTools(context.Background())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	kept := map[string]bool{}
	for _, tl := range got {
		kept[tl.Name] = true
	}
	for _, name := range []string{"good", "lookalike", "plain"} {
		if !kept[name] {
			t.Errorf("%q was left out and there is nothing wrong with it", name)
		}
	}
	rejected := map[string]string{}
	for _, r := range c.Rejected() {
		rejected[r.Name] = r.Reason
	}
	bad["on_the_root"] = ""
	for name := range bad {
		if kept[name] {
			t.Errorf("%q was kept with an invalid mark", name)
		}
		if rejected[name] == "" {
			t.Errorf("%q was left out without a reason anyone could read", name)
		}
	}
	if len(got)+len(rejected) != len(tools) {
		t.Errorf("%d kept and %d rejected of %d", len(got), len(rejected), len(tools))
	}
}

// The marks are a rule of the modern revision over HTTP. A legacy server's
// schema is not read for them, and no tool of its is dropped on their account.
func TestALegacyServersToolsAreNotJudgedByAModernRule(t *testing.T) {
	srv := fakeServer(t, fakeOpts{tools: []any{map[string]any{"name": "t",
		"inputSchema": schema(`{"rows": {"type": "array", "items": {"type": "string", "x-mcp-header": "Row"}}}`)}}})
	c, err := DialHTTP(context.Background(), srv.URL, http.Header{})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if got, err := c.ListTools(context.Background()); err != nil || len(got) != 1 {
		t.Fatalf("list: %v %+v", err, got)
	}
}

// Stopping a call that is under way. The two eras say it differently over HTTP,
// and each has to be told in its own way or the server goes on working for
// nobody.

// hangingServer answers the handshake or the probe, lists nothing, and holds
// every tools/call until its caller goes away. gone receives one value each
// time that happens.
func hangingServer(t *testing.T, rec *recorder, modern bool, gone chan<- struct{}) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		rec.add(seen{Method: req.Method, Header: r.Header.Clone(), Params: req.Params, HTTPVia: r.Method})
		switch {
		case r.Method != http.MethodPost:
			w.WriteHeader(http.StatusMethodNotAllowed)
		case req.ID == nil:
			w.WriteHeader(http.StatusAccepted)
		case req.Method == "server/discover" && modern:
			rpcResult(w, req.ID, map[string]any{"resultType": "complete",
				"supportedVersions": []string{mcpwire.V20260728}, "capabilities": map[string]any{},
				"ttlMs": 0, "cacheScope": "public"})
		case req.Method == "initialize" && !modern:
			w.Header().Set(mcpwire.HeaderSession, "sess-7")
			rpcResult(w, req.ID, map[string]any{"protocolVersion": mcpwire.V20251125,
				"serverInfo": map[string]any{"name": "old", "version": "1"}})
		case req.Method == "tools/call":
			// Flushing the headers is what lets this handler learn that the
			// caller left: until something is written, a closed connection
			// goes unnoticed.
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			gone <- struct{}{}
		default:
			rpcFail(w, 400, req.ID, -32601, "method not found", nil)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func abandon(t *testing.T, c *Client) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := c.CallTool(ctx, "slow", map[string]any{})
		done <- err
	}()
	time.Sleep(150 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the abandoned call returned %v, want the caller's cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the caller was not released")
	}
}

func TestAnAbandonedCallToALegacyHTTPServerIsCancelledByName(t *testing.T) {
	rec, gone := &recorder{}, make(chan struct{}, 1)
	srv := hangingServer(t, rec, false, gone)
	c, err := DialHTTP(context.Background(), srv.URL, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	abandon(t, c)

	// The notification is sent off the caller's time, so it is waited for.
	var note seen
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if note = rec.last("notifications/cancelled"); note.Method != "" {
			break
		}
	}
	if note.Method == "" {
		t.Fatalf("a legacy server was never told the call was abandoned; it saw %v", rec.methods())
	}
	call := rec.last("tools/call")
	// The call was the last request this client made, so its id is the last
	// one the client handed out.
	if got, want := note.Params["requestId"], float64(c.next); got != want {
		t.Errorf("the notification names request %v, want the call's own id %v", got, want)
	}
	if note.Header.Get(mcpwire.HeaderSession) != "sess-7" || call.Header.Get(mcpwire.HeaderSession) != "sess-7" {
		t.Errorf("the notification has to travel in the session the call did; got %q",
			note.Header.Get(mcpwire.HeaderSession))
	}
	if got := note.Header.Get(mcpwire.HeaderProtocolVersion); got != mcpwire.V20251125 {
		t.Errorf("the notification carries protocol version %q, want the negotiated one", got)
	}
}

func TestAnAbandonedCallToAModernHTTPServerIsCancelledByHangingUp(t *testing.T) {
	rec, gone := &recorder{}, make(chan struct{}, 1)
	srv := hangingServer(t, rec, true, gone)
	c, err := DialHTTP(context.Background(), srv.URL, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	abandon(t, c)

	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the server never saw its caller leave: the connection was not closed")
	}
	// In this revision the dropped connection is the whole message. A
	// notification on top of it is a request the server has no method for.
	time.Sleep(200 * time.Millisecond)
	for _, m := range rec.methods() {
		if m == "notifications/cancelled" {
			t.Fatalf("a modern server was sent a cancellation notice over HTTP; it saw %v", rec.methods())
		}
	}
}
