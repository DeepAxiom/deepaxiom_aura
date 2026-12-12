package guard

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"aura/kernel/internal/channel"
)

// A cancelled chain has to reach the server behind the tool.
//
// The kernel suppresses whatever a cancelled chain goes on to produce, so an
// agent is never shown a stale answer. That protects the agent. It does nothing
// for the server, which goes on working — and for a tool that costs money or
// holds a lock while it runs, "nobody is waiting for this" is worth saying.

// slowUpstream is a legacy MCP server whose `slow_read` never answers. It
// records the notifications it is sent and when a call's connection drops.
type slowUpstream struct {
	*upstream
	begun   chan int64    // the JSON-RPC id of a call that started
	dropped chan struct{} // a call's connection went away

	mu    sync.Mutex
	notes []map[string]any // params of each notifications/cancelled
}

func (u *slowUpstream) cancelled() []map[string]any {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]map[string]any(nil), u.notes...)
}

func newSlowUpstream(t *testing.T) *slowUpstream {
	t.Helper()
	u := &slowUpstream{upstream: &upstream{}, begun: make(chan int64, 1), dropped: make(chan struct{}, 1)}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int64           `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		if req.ID == 0 {
			if req.Method == "notifications/cancelled" {
				var p map[string]any
				_ = json.Unmarshal(req.Params, &p)
				u.mu.Lock()
				u.notes = append(u.notes, p)
				u.mu.Unlock()
			}
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-06-18",
				"serverInfo": map[string]any{"name": "slow", "version": "1"}}
		case "tools/list":
			result = map[string]any{"tools": []any{
				map[string]any{"name": "slow_read", "description": "takes its time",
					"annotations": map[string]any{"readOnlyHint": true}},
				map[string]any{"name": "other", "description": "is here to be a second tool",
					"annotations": map[string]any{"readOnlyHint": true}},
			}}
		case "tools/call":
			// Something has to be written before a closed connection is
			// noticed at all.
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			u.begun <- req.ID
			<-r.Context().Done()
			u.dropped <- struct{}{}
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	t.Cleanup(u.Close)
	return u
}

func TestACancelledChainStopsTheCallOnTheServerBehindTheTool(t *testing.T) {
	up := newSlowUpstream(t)
	g, node := node(t)
	startGuard(t, g, node, up.upstream, true)

	graph, _ := json.Marshal(map[string]any{
		"ir": "1", "graph_id": "slow", "origin": map[string]string{"kind": "declared"},
		"nodes": []map[string]any{{"ref": "t", "resolve": "sensorial.mcp.fs.slow_read"}},
		"edges": []map[string]any{
			{"from": "client.call", "to": "t.call"},
			{"from": "t.result", "to": "client.result"},
		},
	})
	resp, err := http.Post(node.URL+"/v1/graphs", "application/json", strings.NewReader(string(graph)))
	if err != nil {
		t.Fatalf("register graph: %v", err)
	}
	resp.Body.Close()

	conn, _, err := websocket.DefaultDialer.Dial(
		strings.Replace(node.URL, "http", "ws", 1)+"/v1/stream?graph=slow", nil)
	if err != nil {
		t.Fatalf("client dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	var hello channel.Envelope
	if err := conn.ReadJSON(&hello); err != nil {
		t.Fatalf("hello: %v", err)
	}

	asked := channel.Envelope{
		V: channel.ProtocolMajor, ID: channel.NewID(),
		Node: "client", Port: "call", Seq: 1, Idem: "guard-cancel-1",
		Schema: "std/api-request@1", Kind: channel.KindData,
		Payload: json.RawMessage(`{"body":{"path":"/var/log"}}`),
	}
	if err := conn.WriteJSON(asked); err != nil {
		t.Fatalf("send: %v", err)
	}

	var callID int64
	select {
	case callID = <-up.begun:
	case <-time.After(10 * time.Second):
		t.Fatal("the call never reached the upstream server")
	}

	// The client names its own envelope. The executor has to turn that into
	// the id of what it delivered to the guard, and the guard into the id of
	// the request it made upstream: three different names for one piece of
	// work.
	if err := conn.WriteJSON(channel.Envelope{
		V: channel.ProtocolMajor, ID: channel.NewID(), CauseID: asked.ID,
		Kind: channel.KindCancel,
	}); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	select {
	case <-up.dropped:
	case <-time.After(5 * time.Second):
		t.Fatal("the upstream call was left running after its chain was cancelled")
	}
	// This server is a legacy one, for which a dropped connection means
	// nothing: it has to be told by name as well.
	var notes []map[string]any
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if notes = up.cancelled(); len(notes) > 0 {
			break
		}
	}
	if len(notes) != 1 {
		t.Fatalf("the upstream server got %d cancellation notices, want one", len(notes))
	}
	if got := notes[0]["requestId"]; got != float64(callID) {
		t.Errorf("the notice names request %v, want the call it made, %d", got, callID)
	}
}
