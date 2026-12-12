package mcpcli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"aura/kernel/internal/mcpwire"
)

// stdio is how nearly every MCP server in the wild actually ships, so it is the
// transport that most needs exercising against a real subprocess rather than a
// mock. The subprocess here is this test binary re-invoked with a marker in the
// environment — portable, and no fixture script to keep in sync with the code.

const fakeServerEnv = "MCPCLI_FAKE_STDIO_SERVER"

func TestMain(m *testing.M) {
	switch os.Getenv(fakeServerEnv) {
	case "":
		os.Exit(m.Run())
	case "crash":
		os.Exit(1) // exits before answering anything
	default:
		fakeStdioServer(os.Getenv(fakeServerEnv))
	}
}

// fakeStdioServer speaks newline-delimited JSON-RPC on stdin/stdout.
//
// The mode is the kind of server it is:
//
//	ok, slow     legacy; answers what it does not know with an empty success
//	strict       legacy; exits if anything arrives before `initialize`
//	silent       legacy; ignores anything that arrives before `initialize`
//	modern       2026-07-28 only: no handshake, every request carries its version
//	slowmodern   the same, and slow to start
func fakeStdioServer(mode string) {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 64<<10), 4<<20)
	out := bufio.NewWriter(os.Stdout)
	defer out.Flush()

	// Noise on stderr: a server that logs must not deadlock the client, which
	// it would if nothing drained the pipe.
	fmt.Fprintln(os.Stderr, "fake mcp server starting")
	if mode == "slowmodern" {
		time.Sleep(700 * time.Millisecond)
	}
	modern := mode == "modern" || mode == "slowmodern"
	initialized := false

	answer := func(id int64, result any, rpcErr map[string]any) {
		msg := map[string]any{"jsonrpc": "2.0", "id": id}
		if rpcErr != nil {
			msg["error"] = rpcErr
		} else {
			msg["result"] = result
		}
		line, _ := json.Marshal(msg)
		_, _ = out.Write(append(line, '\n'))
		_ = out.Flush()
	}

	for in.Scan() {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
				Meta      map[string]any `json:"_meta"`
			} `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &req) != nil || req.ID == 0 {
			continue // a notification: no reply, by design
		}
		if !modern && !initialized && req.Method != "initialize" {
			switch mode {
			case "strict":
				os.Exit(3)
			case "silent":
				continue
			}
		}
		if modern {
			version, _ := req.Params.Meta[mcpwire.MetaProtocolVersion].(string)
			_, declared := req.Params.Meta[mcpwire.MetaClientCapabilities]
			switch {
			case req.Method == "initialize":
				answer(req.ID, nil, map[string]any{"code": -32601,
					"message": "initialize is not part of MCP " + mcpwire.V20260728 + ", the only version served here"})
				continue
			case version != mcpwire.V20260728:
				answer(req.ID, nil, map[string]any{"code": mcpwire.CodeUnsupportedProtocolVersion,
					"message": "Unsupported protocol version",
					"data":    map[string]any{"supported": []string{mcpwire.V20260728}, "requested": version}})
				continue
			case !declared:
				answer(req.ID, nil, map[string]any{"code": -32602, "message": "no client capabilities"})
				continue
			}
		}
		var result any
		switch req.Method {
		case "server/discover":
			if modern {
				result = map[string]any{
					"resultType": "complete", "supportedVersions": []string{mcpwire.V20260728},
					"capabilities": map[string]any{"tools": map[string]any{}},
					"ttlMs":        0, "cacheScope": "public",
					"_meta": map[string]any{mcpwire.MetaServerInfo: map[string]any{
						"name": "stdio-modern", "version": "2.0"}},
				}
			}
		case "initialize":
			initialized = true
			result = map[string]any{
				"protocolVersion": mcpwire.V20250618,
				"serverInfo":      map[string]any{"name": "stdio-fake", "version": "0.1"},
			}
		case "tools/list":
			result = map[string]any{"tools": []any{
				map[string]any{"name": "echo", "description": "echoes"},
				map[string]any{"name": "peek", "annotations": map[string]any{"readOnlyHint": true}},
			}}
		case "tools/call":
			if mode == "slow" {
				time.Sleep(30 * time.Second)
			}
			res := map[string]any{"content": []any{map[string]any{
				"type": "text", "text": fmt.Sprintf("%s:%v", req.Params.Name, req.Params.Arguments["v"])}}}
			if modern {
				res["resultType"] = "complete"
			}
			result = res
		}
		answer(req.ID, result, nil)
	}
}

func dialFake(t *testing.T, mode string) *Client {
	t.Helper()
	c, err := DialStdio(context.Background(), os.Args[0], nil,
		[]string{fakeServerEnv + "=" + mode})
	if err != nil {
		t.Fatalf("DialStdio: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestStdioInitializeListAndCall(t *testing.T) {
	c := dialFake(t, "ok")
	if c.ServerName != "stdio-fake" {
		t.Errorf("server name = %q", c.ServerName)
	}
	tools, err := c.ListTools(context.Background())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(tools) != 2 || tools[0].Name != "echo" {
		t.Fatalf("tools = %+v", tools)
	}
	if tools[0].ReadOnly() {
		t.Error("an unannotated tool must not read as read-only")
	}
	if !tools[1].ReadOnly() {
		t.Error("the annotated tool should read as read-only")
	}
	res, err := c.CallTool(context.Background(), "echo", map[string]any{"v": 42})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if got := res.Text(); got != "echo:42" {
		t.Errorf("text = %q", got)
	}
}

// Concurrent calls must not cross-deliver: the transport demultiplexes by id,
// and getting that wrong would hand one tool's answer to another's caller.
func TestStdioDemultiplexesConcurrentCalls(t *testing.T) {
	c := dialFake(t, "ok")
	const n = 24
	type got struct {
		want, have string
	}
	results := make(chan got, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			res, err := c.CallTool(context.Background(), "echo", map[string]any{"v": i})
			if err != nil {
				results <- got{fmt.Sprintf("echo:%d", i), "error: " + err.Error()}
				return
			}
			results <- got{fmt.Sprintf("echo:%d", i), res.Text()}
		}(i)
	}
	for i := 0; i < n; i++ {
		select {
		case g := <-results:
			if g.want != g.have {
				t.Errorf("answer mismatch: want %q, got %q", g.want, g.have)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("a concurrent call never returned")
		}
	}
}

// A server that dies must release everyone waiting on it rather than leaving
// each caller to time out separately.
func TestStdioServerExitIsReported(t *testing.T) {
	_, err := DialStdio(context.Background(), os.Args[0], nil,
		[]string{fakeServerEnv + "=crash"})
	if err == nil {
		t.Fatal("dialling a server that exits immediately must fail")
	}
}

func TestStdioCallAfterCloseIsRefused(t *testing.T) {
	c := dialFake(t, "ok")
	if err := c.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := c.CallTool(context.Background(), "echo", nil); err == nil {
		t.Error("a call on a closed client must fail, not hang")
	}
}

func TestStdioRespectsContextCancellation(t *testing.T) {
	c := dialFake(t, "slow")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.CallTool(ctx, "echo", nil); err == nil {
		t.Fatal("a cancelled call must return an error")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("cancellation took %v; it should be immediate", elapsed)
	}
}

func TestStdioDialingSomethingThatIsNotAServer(t *testing.T) {
	_, err := DialStdio(context.Background(), "definitely-not-a-real-binary-xyz", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "start") {
		t.Fatalf("want a start failure, got %v", err)
	}
}

// ── which era ───────────────────────────────────────────────────────

// A legacy server that answered the probe — with anything — is handed its
// handshake on the same process, and ends up on the revision it named.
func TestStdioLegacyServerEndsUpOnItsOwnRevision(t *testing.T) {
	c := dialFake(t, "ok")
	if c.Modern || c.Version != mcpwire.V20250618 {
		t.Errorf("era = modern:%v version:%q; want the legacy revision the server answered with", c.Modern, c.Version)
	}
}

func TestStdioModernServerIsUsedWithoutAHandshake(t *testing.T) {
	c := dialFake(t, "modern")
	if !c.Modern || c.Version != mcpwire.V20260728 {
		t.Fatalf("era = modern:%v version:%q", c.Modern, c.Version)
	}
	if c.ServerName != "stdio-modern" || c.ServerVersion != "2.0" {
		t.Errorf("server identity = %q/%q; with no handshake it comes from discovery", c.ServerName, c.ServerVersion)
	}
	// The fake refuses any request that does not carry its version and
	// capabilities, so these two succeeding is the check.
	tools, err := c.ListTools(context.Background())
	if err != nil || len(tools) != 2 {
		t.Fatalf("list: %v %+v", err, tools)
	}
	res, err := c.CallTool(context.Background(), "echo", map[string]any{"v": 7})
	if err != nil || res.Text() != "echo:7" {
		t.Fatalf("call: %v %+v", err, res)
	}
}

// Some legacy servers treat a request before `initialize` as fatal. The probe
// is such a request, so a server that dies of it has to be given a clean start
// and its handshake — or adding the probe would have broken every one of them.
func TestStdioServerKilledByTheProbeIsStartedAgain(t *testing.T) {
	c := dialFake(t, "strict")
	if c.Modern || c.ServerName != "stdio-fake" {
		t.Fatalf("era = modern:%v server:%q", c.Modern, c.ServerName)
	}
	res, err := c.CallTool(context.Background(), "echo", map[string]any{"v": 1})
	if err != nil || res.Text() != "echo:1" {
		t.Fatalf("call after the restart: %v %+v", err, res)
	}
}

// Others say nothing at all. Silence has to end in the handshake too, and soon.
func TestStdioServerThatIgnoresTheProbeGetsItsHandshake(t *testing.T) {
	quickProbe(t)
	start := time.Now()
	c := dialFake(t, "silent")
	if c.Modern || c.ServerName != "stdio-fake" {
		t.Fatalf("era = modern:%v server:%q", c.Modern, c.ServerName)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("dialling took %v; the probe should give up quickly", took)
	}
}

// A modern server that starts slower than the probe waits looks, at first, like
// a legacy one that said nothing. It has no handshake to fall back on, and it
// must not be written off for being slow.
func TestStdioSlowModernServerIsNotMistakenForLegacy(t *testing.T) {
	quickProbe(t)
	c := dialFake(t, "slowmodern")
	if !c.Modern || c.Version != mcpwire.V20260728 {
		t.Fatalf("era = modern:%v version:%q", c.Modern, c.Version)
	}
	if _, err := c.ListTools(context.Background()); err != nil {
		t.Fatalf("list: %v", err)
	}
}

// Over stdio there is no connection to hang up, so a call the caller abandons
// has to be cancelled in words — or the server goes on with work nobody is
// waiting for.
func TestStdioAbandonedCallIsCancelledAtTheServer(t *testing.T) {
	// What the client writes, this test reads; and the "server" never answers.
	serverReads, clientWrites := io.Pipe()
	neverAnswers, hold := io.Pipe()
	defer hold.Close()
	defer clientWrites.Close()

	tr := &stdioTransport{in: clientWrites, out: bufio.NewReader(neverAnswers),
		pending: map[int64]chan rpcResponse{}}
	c := &Client{tr: tr, Version: mcpwire.V20250618}

	lines := make(chan string, 4)
	go func() {
		sc := bufio.NewScanner(serverReads)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := c.CallTool(ctx, "echo", nil); err == nil {
		t.Fatal("the call should have been abandoned")
	}

	var call, cancelled map[string]any
	for _, into := range []*map[string]any{&call, &cancelled} {
		select {
		case line := <-lines:
			_ = json.Unmarshal([]byte(line), into)
		case <-time.After(5 * time.Second):
			t.Fatal("the server was never told the call was abandoned")
		}
	}
	if cancelled["method"] != "notifications/cancelled" {
		t.Fatalf("after the call the server heard %v", cancelled)
	}
	if _, isRequest := cancelled["id"]; isRequest {
		t.Error("a cancellation is a notification and must carry no id")
	}
	params, _ := cancelled["params"].(map[string]any)
	if params["requestId"] != call["id"] {
		t.Errorf("cancelled request %v, and the call was %v", params["requestId"], call["id"])
	}
}
