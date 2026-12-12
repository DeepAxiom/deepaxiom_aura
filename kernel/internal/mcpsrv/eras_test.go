package mcpsrv

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aura/kernel/internal/mcpwire"
)

// One endpoint, two eras. These tests are the 2026-07-28 revision read as a
// list of things a server must do and must refuse, plus the one thing that
// must not change: a client that opens with `initialize` is served as before.

// modern builds a request the way a 2026-07-28 client does: the version and
// capabilities in `_meta`, and the same facts mirrored into headers. mutate
// may then break it.
func modern(method string, params map[string]any, mutate func(body map[string]any, h http.Header)) *http.Request {
	if params == nil {
		params = map[string]any{}
	}
	meta, _ := params["_meta"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	meta[mcpwire.MetaProtocolVersion] = mcpwire.V20260728
	meta[mcpwire.MetaClientCapabilities] = map[string]any{}
	meta[mcpwire.MetaClientInfo] = map[string]any{"name": "test", "version": "0"}
	params["_meta"] = meta
	body := map[string]any{"jsonrpc": "2.0", "id": 7, "method": method, "params": params}

	h := http.Header{}
	h.Set(mcpwire.HeaderProtocolVersion, mcpwire.V20260728)
	h.Set(mcpwire.HeaderMethod, method)
	if name, ok := params["name"].(string); ok {
		h.Set(mcpwire.HeaderName, mcpwire.EncodeHeaderValue(name))
	}
	if mutate != nil {
		mutate(body, h)
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(string(raw)))
	req.Header = h
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	return req
}

func do(t *testing.T, s *Server, req *http.Request) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.Handler()(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("response is not JSON: %s", rec.Body.String())
		}
	}
	return rec.Code, out
}

func errCode(out map[string]any) float64 {
	e, _ := out["error"].(map[string]any)
	code, _ := e["code"].(float64)
	return code
}

// ── the handshake that must keep working ────────────────────────────

func TestInitializeAnswersTheVersionTheClientAskedFor(t *testing.T) {
	node := newNodeStub(t, nil)
	s := &Server{BaseURL: node.srv.URL, Version: "9.9.9", Log: testLogger()}

	for asked, want := range map[string]string{
		mcpwire.V20251125: mcpwire.V20251125,
		mcpwire.V20250618: mcpwire.V20250618,
		mcpwire.V20250326: mcpwire.V20250326,
		// A revision this server does not have: it offers its newest legacy one
		// and the client decides.
		"2030-01-01":      mcpwire.LatestLegacy,
		mcpwire.V20241105: mcpwire.LatestLegacy,
		// Asking for the modern revision through the handshake cannot work:
		// the handshake is exactly what that revision removed.
		mcpwire.V20260728: mcpwire.LatestLegacy,
	} {
		res, _ := call(t, s, "initialize", map[string]any{"protocolVersion": asked})["result"].(map[string]any)
		if res["protocolVersion"] != want {
			t.Errorf("asked %s: answered %v, want %s", asked, res["protocolVersion"], want)
		}
	}
}

// What a legacy client sends after the handshake carries the negotiated
// version in a header and nothing in `_meta`. It must be served, not mistaken
// for a modern request that forgot its metadata.
func TestALegacyClientIsServedAfterItsHandshake(t *testing.T) {
	node := newNodeStub(t, []map[string]any{skill("a/x", "cognitive.x", "cognitive")})
	s := &Server{BaseURL: node.srv.URL, Log: testLogger()}

	for _, v := range []string{mcpwire.V20251125, mcpwire.V20250618, mcpwire.V20250326, ""} {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		if v != "" {
			req.Header.Set(mcpwire.HeaderProtocolVersion, v)
		}
		code, out := do(t, s, req)
		res, _ := out["result"].(map[string]any)
		if code != http.StatusOK || res["tools"] == nil {
			t.Errorf("version header %q: status %d, body %v", v, code, out)
		}
		if _, marked := res["resultType"]; marked {
			t.Errorf("version header %q: a legacy result gained a resultType", v)
		}
	}
}

func TestPingStillAnswersALegacyClient(t *testing.T) {
	node := newNodeStub(t, nil)
	s := &Server{BaseURL: node.srv.URL, Log: testLogger()}
	if out := call(t, s, "ping", nil); out["result"] == nil {
		t.Errorf("ping: %v", out)
	}
}

// ── the modern revision ─────────────────────────────────────────────

func TestDiscoverSaysWhatThisServerSpeaks(t *testing.T) {
	node := newNodeStub(t, nil)
	s := &Server{BaseURL: node.srv.URL, Version: "9.9.9", Log: testLogger()}

	code, out := do(t, s, modern(mcpwire.MethodDiscover, nil, nil))
	if code != http.StatusOK {
		t.Fatalf("status %d: %v", code, out)
	}
	res, _ := out["result"].(map[string]any)
	if res["resultType"] != "complete" {
		t.Errorf("resultType = %v", res["resultType"])
	}
	versions, _ := res["supportedVersions"].([]any)
	seen := map[string]bool{}
	for _, v := range versions {
		seen[v.(string)] = true
	}
	for _, want := range []string{mcpwire.V20260728, mcpwire.V20251125, mcpwire.V20250618} {
		if !seen[want] {
			t.Errorf("supportedVersions %v lacks %s", versions, want)
		}
	}
	if len(versions) == 0 || versions[0] != mcpwire.V20260728 {
		t.Errorf("supportedVersions = %v; the newest should come first", versions)
	}
	caps, _ := res["capabilities"].(map[string]any)
	if _, ok := caps["tools"]; !ok {
		t.Errorf("capabilities = %v; a server with tools must say so", caps)
	}
	if ttl, ok := res["ttlMs"].(float64); !ok || ttl < 0 {
		t.Errorf("ttlMs = %v; a discover result must carry one, zero or more", res["ttlMs"])
	}
	if res["cacheScope"] != "public" && res["cacheScope"] != "private" {
		t.Errorf("cacheScope = %v", res["cacheScope"])
	}
	meta, _ := res["_meta"].(map[string]any)
	info, _ := meta[mcpwire.MetaServerInfo].(map[string]any)
	if info["name"] != "aura" || info["version"] != "9.9.9" {
		t.Errorf("serverInfo = %v; with no handshake this is where the server says who it is", info)
	}
}

func TestAModernToolListIsMarkedAndInAStableOrder(t *testing.T) {
	node := newNodeStub(t, []map[string]any{
		skill("a/z", "cognitive.zeta", "cognitive"),
		skill("a/a", "cognitive.alpha", "cognitive"),
		skill("a/m", "motor.mid", "motor"),
	})
	s := &Server{BaseURL: node.srv.URL, Log: testLogger()}

	code, out := do(t, s, modern(mcpwire.MethodToolsList, nil, nil))
	res, _ := out["result"].(map[string]any)
	if code != http.StatusOK || res["resultType"] != "complete" {
		t.Fatalf("status %d, result %v", code, res)
	}
	if ttl, ok := res["ttlMs"].(float64); !ok || ttl != 0 {
		t.Errorf("ttlMs = %v; the catalogue changes without notice, so nothing should be cached", res["ttlMs"])
	}
	if res["cacheScope"] != "private" {
		t.Errorf("cacheScope = %v; the list is read with the caller's token", res["cacheScope"])
	}
	var names []string
	for _, tl := range res["tools"].([]any) {
		names = append(names, tl.(map[string]any)["name"].(string))
	}
	want := []string{"cognitive_alpha", "cognitive_zeta", "motor_mid"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("tools = %v, want %v", names, want)
	}
}

// The headers repeat the body so a proxy can route on them. A server that
// acted on a body its headers contradict would let a request show a gateway
// one tool and call another.
func TestAModernRequestIsCheckedAgainstItsOwnHeaders(t *testing.T) {
	node := newNodeStub(t, []map[string]any{skill("a/x", "cognitive.x", "cognitive")})
	s := &Server{BaseURL: node.srv.URL, Log: testLogger()}
	callParams := func() map[string]any {
		return map[string]any{"name": "cognitive_x", "arguments": map[string]any{"text": "hi"}}
	}

	cases := []struct {
		name   string
		method string
		params map[string]any
		break_ func(map[string]any, http.Header)
	}{
		{"no version header", mcpwire.MethodToolsList, nil,
			func(_ map[string]any, h http.Header) { h.Del(mcpwire.HeaderProtocolVersion) }},
		{"version header disagrees with the body", mcpwire.MethodToolsList, nil,
			func(_ map[string]any, h http.Header) { h.Set(mcpwire.HeaderProtocolVersion, mcpwire.V20251125) }},
		{"no method header", mcpwire.MethodToolsList, nil,
			func(_ map[string]any, h http.Header) { h.Del(mcpwire.HeaderMethod) }},
		{"method header names another method", mcpwire.MethodToolsList, nil,
			func(_ map[string]any, h http.Header) { h.Set(mcpwire.HeaderMethod, mcpwire.MethodDiscover) }},
		{"a tool call with no name header", mcpwire.MethodToolsCall, callParams(),
			func(_ map[string]any, h http.Header) { h.Del(mcpwire.HeaderName) }},
		{"name header names another tool", mcpwire.MethodToolsCall, callParams(),
			func(_ map[string]any, h http.Header) { h.Set(mcpwire.HeaderName, "motor_wire_money") }},
		{"name header claims base64 and is not", mcpwire.MethodToolsCall, callParams(),
			func(_ map[string]any, h http.Header) { h.Set(mcpwire.HeaderName, "=?base64?***?=") }},
	}
	for _, c := range cases {
		code, out := do(t, s, modern(c.method, c.params, c.break_))
		if code != http.StatusBadRequest || errCode(out) != mcpwire.CodeHeaderMismatch {
			t.Errorf("%s: status %d, error %v; want 400 and %d",
				c.name, code, out["error"], mcpwire.CodeHeaderMismatch)
		}
	}
	if n := len(node.graphs); n != 0 {
		t.Errorf("%d graph(s) were registered by requests that should have been refused whole", n)
	}
}

// A name that cannot travel in a header travels as base64, and the server has
// to compare what it decodes to, not the encoding.
func TestAnEncodedNameHeaderIsDecodedBeforeItIsCompared(t *testing.T) {
	node := newNodeStub(t, nil)
	s := &Server{BaseURL: node.srv.URL, Log: testLogger()}

	name := "herramienta_año"
	req := modern(mcpwire.MethodToolsCall, map[string]any{"name": name}, nil)
	if got := req.Header.Get(mcpwire.HeaderName); got != "=?base64?"+base64.StdEncoding.EncodeToString([]byte(name))+"?=" {
		t.Fatalf("the test did not send an encoded name: %q", got)
	}
	code, out := do(t, s, req)
	// Past the header check, the call fails for the honest reason: there is no
	// such tool.
	if code != http.StatusOK || errCode(out) != mcpwire.CodeInvalidParams {
		t.Errorf("status %d, error %v; want the unknown-tool error, not a header mismatch", code, out["error"])
	}
}

func TestAnUnsupportedVersionIsToldWhichOnesAre(t *testing.T) {
	node := newNodeStub(t, nil)
	s := &Server{BaseURL: node.srv.URL, Log: testLogger()}

	future := func(body map[string]any, h http.Header) {
		body["params"].(map[string]any)["_meta"].(map[string]any)[mcpwire.MetaProtocolVersion] = "2031-01-01"
		h.Set(mcpwire.HeaderProtocolVersion, "2031-01-01")
	}
	// A header with no `_meta` at all, naming a revision nobody ever shipped.
	headerOnly := func(body map[string]any, h http.Header) {
		delete(body["params"].(map[string]any), "_meta")
		h.Set(mcpwire.HeaderProtocolVersion, "1900-01-01")
	}
	for name, mutate := range map[string]func(map[string]any, http.Header){
		"2031-01-01": future, "1900-01-01": headerOnly,
	} {
		code, out := do(t, s, modern(mcpwire.MethodToolsList, nil, mutate))
		if code != http.StatusBadRequest || errCode(out) != mcpwire.CodeUnsupportedProtocolVersion {
			t.Fatalf("%s: status %d, error %v", name, code, out["error"])
		}
		data, _ := out["error"].(map[string]any)["data"].(map[string]any)
		if data["requested"] != name {
			t.Errorf("%s: data.requested = %v", name, data["requested"])
		}
		supported, _ := data["supported"].([]any)
		if len(supported) == 0 || supported[0] != mcpwire.V20260728 {
			t.Errorf("%s: data.supported = %v; a client can only retry with what it is told", name, supported)
		}
	}
}

func TestAModernRequestWithoutItsMetadataIsMalformed(t *testing.T) {
	node := newNodeStub(t, nil)
	s := &Server{BaseURL: node.srv.URL, Log: testLogger()}

	for name, mutate := range map[string]func(map[string]any, http.Header){
		"no _meta, modern header": func(body map[string]any, _ http.Header) {
			delete(body["params"].(map[string]any), "_meta")
		},
		"no client capabilities": func(body map[string]any, _ http.Header) {
			delete(body["params"].(map[string]any)["_meta"].(map[string]any), mcpwire.MetaClientCapabilities)
		},
	} {
		code, out := do(t, s, modern(mcpwire.MethodToolsList, nil, mutate))
		if code != http.StatusBadRequest || errCode(out) != mcpwire.CodeInvalidParams {
			t.Errorf("%s: status %d, error %v; want 400 and -32602", name, code, out["error"])
		}
	}
}

// `ping` and `initialize` are not part of the modern revision. The status is
// the one the revision asks for, and the body is what tells a client this is a
// modern server without that method rather than a wrong URL.
func TestAMethodTheModernRevisionDoesNotHaveIsNotFound(t *testing.T) {
	node := newNodeStub(t, nil)
	s := &Server{BaseURL: node.srv.URL, Log: testLogger()}

	for _, method := range []string{"ping", "logging/setLevel", "no/such/method"} {
		code, out := do(t, s, modern(method, nil, nil))
		if code != http.StatusNotFound || errCode(out) != mcpwire.CodeMethodNotFound {
			t.Errorf("%s: status %d, error %v; want 404 and -32601", method, code, out["error"])
		}
	}
}

func TestAModernToolCallSaysItIsCompleteAndWhoAnswered(t *testing.T) {
	n := newStreamingNode(t, textSkill(), false, []string{"Hola", " mundo"})
	s := &Server{BaseURL: n.srv.URL, Version: "test", Log: testLogger()}
	params := func() map[string]any {
		return map[string]any{"name": "cognitive_write", "arguments": map[string]any{"text": "hi"},
			"_meta": map[string]any{"progressToken": "p1"}}
	}

	// Buffered.
	code, out := do(t, s, modern(mcpwire.MethodToolsCall, params(), nil))
	res, _ := out["result"].(map[string]any)
	if code != http.StatusOK || res["resultType"] != "complete" {
		t.Fatalf("buffered: status %d, body %v", code, out)
	}
	content, _ := res["content"].([]any)
	if len(content) != 1 || content[0].(map[string]any)["text"] != "Hola mundo" {
		t.Errorf("buffered: content = %v", content)
	}
	if meta, _ := res["_meta"].(map[string]any); meta[mcpwire.MetaServerInfo] == nil {
		t.Errorf("buffered: _meta = %v; no serverInfo", meta)
	}

	// Streamed: progress first, and the last frame is the marked result.
	req := modern(mcpwire.MethodToolsCall, params(), nil)
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	s.Handler()(rec, req)
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("streamed: Content-Type = %q", ct)
	}
	if rec.Header().Get("X-Accel-Buffering") != "no" {
		t.Error("streamed: a buffering proxy was not told to stand aside")
	}
	var frames []map[string]any
	sc := bufio.NewScanner(strings.NewReader(rec.Body.String()))
	for sc.Scan() {
		if line := sc.Text(); strings.HasPrefix(line, "data:") {
			var m map[string]any
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data:")), &m) == nil {
				frames = append(frames, m)
			}
		}
	}
	if len(frames) != 3 {
		t.Fatalf("streamed: %d frames, want two of progress and the result: %v", len(frames), frames)
	}
	last, _ := frames[2]["result"].(map[string]any)
	if last["resultType"] != "complete" {
		t.Errorf("streamed: the final frame is %v", frames[2])
	}
	for _, f := range frames[:2] {
		p, _ := f["params"].(map[string]any)
		if f["method"] != "notifications/progress" || p["progressToken"] != "p1" {
			t.Errorf("streamed: an early frame is not progress for this request: %v", f)
		}
	}
}

// ── the door a browser could reach ──────────────────────────────────

func TestARequestFromAnotherOriginIsRefused(t *testing.T) {
	node := newNodeStub(t, nil)
	s := &Server{BaseURL: node.srv.URL, Log: testLogger()}

	post := func(origin string, s *Server) int {
		req := httptest.NewRequest(http.MethodPost, "http://node.local:9080/mcp",
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		s.Handler()(rec, req)
		return rec.Code
	}
	if got := post("", s); got != http.StatusOK {
		t.Errorf("no Origin (not a browser): %d", got)
	}
	if got := post("http://node.local:9080", s); got != http.StatusOK {
		t.Errorf("same origin: %d", got)
	}
	if got := post("https://evil.example", s); got != http.StatusForbidden {
		t.Errorf("another origin: %d, want 403", got)
	}
	if got := post("null", s); got != http.StatusForbidden {
		t.Errorf("an opaque origin: %d, want 403", got)
	}

	// The node's own allowlist decides when one is wired in.
	listed := &Server{BaseURL: node.srv.URL, Log: testLogger(),
		CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "https://console.example" }}
	if got := post("https://console.example", listed); got != http.StatusOK {
		t.Errorf("an allowlisted origin: %d", got)
	}
	if got := post("http://node.local:9080", listed); got != http.StatusForbidden {
		t.Errorf("the allowlist was asked and said no, and the request went through: %d", got)
	}
}
