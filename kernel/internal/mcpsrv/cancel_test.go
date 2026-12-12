package mcpsrv

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"aura/kernel/internal/channel"
	"aura/kernel/internal/mcpwire"
)

// What a caller that goes away means.
//
// The modern revision makes closing the connection the way a call is cancelled,
// and says a server MUST treat it as that. The revisions before it say the
// opposite: connections drop, and a drop is not a cancellation. So the same
// event has to be passed on to the kernel in one era and kept from it in the
// other — and "passed on" has to mean a `cancel` naming the delivery, because
// closing the session socket only stops the answer from being delivered. It
// does not tell an Expertise that is halfway through the work to stop.

// hangingNode is a kernel whose Expertise never answers. It reports what the
// session socket was sent after the call's own delivery, and when it closed.
type hangingNode struct {
	srv     *httptest.Server
	started chan channel.Envelope // the delivery the call made
	after   chan channel.Envelope // anything sent after it
	closed  chan struct{}         // the session socket went away

	mu    sync.Mutex
	conns []*websocket.Conn
}

func newHangingNode(t *testing.T) *hangingNode {
	t.Helper()
	n := &hangingNode{
		started: make(chan channel.Envelope, 1),
		after:   make(chan channel.Envelope, 4),
		closed:  make(chan struct{}, 1),
	}
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/skills", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(textSkill())
	})
	mux.HandleFunc("/v1/graphs", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	})
	mux.HandleFunc("/v1/stream", func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		n.mu.Lock()
		n.conns = append(n.conns, conn)
		n.mu.Unlock()
		defer conn.Close()
		_ = conn.WriteJSON(channel.Envelope{
			V: channel.ProtocolMajor, ID: channel.NewID(), Kind: channel.KindStatus})
		var in channel.Envelope
		if err := conn.ReadJSON(&in); err != nil {
			return
		}
		n.started <- in
		for {
			var env channel.Envelope
			if err := conn.ReadJSON(&env); err != nil {
				n.closed <- struct{}{}
				return
			}
			n.after <- env
		}
	})
	n.srv = httptest.NewServer(mux)
	t.Cleanup(n.srv.Close)
	return n
}

// release closes the session sockets, which is what lets a call that was left
// running on purpose come to an end when the test does.
func (n *hangingNode) release() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, c := range n.conns {
		_ = c.Close()
	}
}

// hangUp starts a tools/call against a real listener, waits until the kernel
// has the delivery, and drops the connection. It returns that delivery.
func hangUp(t *testing.T, n *hangingNode, modernEra, stream bool) channel.Envelope {
	t.Helper()
	s := &Server{BaseURL: n.srv.URL, Version: "test", Log: testLogger()}
	front := httptest.NewServer(s.Handler())
	// Registered after the node's own cleanup, so it runs before it: the calls
	// that are still open are let go first, then the listeners are closed.
	t.Cleanup(front.Close)
	t.Cleanup(n.release)

	params := map[string]any{"name": "cognitive_write", "arguments": map[string]any{"text": "hi"}}
	if modernEra {
		params["_meta"] = map[string]any{
			mcpwire.MetaProtocolVersion:    mcpwire.Latest,
			mcpwire.MetaClientCapabilities: map[string]any{},
		}
	}
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, front.URL, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if stream {
		req.Header.Set("Accept", "application/json, text/event-stream")
	}
	if modernEra {
		req.Header.Set(mcpwire.HeaderProtocolVersion, mcpwire.Latest)
		req.Header.Set(mcpwire.HeaderMethod, "tools/call")
		req.Header.Set(mcpwire.HeaderName, "cognitive_write")
	}
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return
		}
		// A stream's headers arrive at once, and closing the body then would be
		// the hang-up — before the call had got anywhere. It is read until the
		// test's own cancellation ends it.
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()

	select {
	case in := <-n.started:
		cancel()
		return in
	case <-time.After(10 * time.Second):
		t.Fatal("the call never reached the kernel")
		return channel.Envelope{}
	}
}

func TestAModernCallerThatHangsUpCancelsTheChain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stream bool
	}{{"answered as a stream", true}, {"answered as one JSON body", false}} {
		t.Run(tc.name, func(t *testing.T) {
			n := newHangingNode(t)
			in := hangUp(t, n, true, tc.stream)

			select {
			case env := <-n.after:
				if env.Kind != channel.KindCancel {
					t.Fatalf("after the hang-up the kernel was sent a %q, want a cancel", env.Kind)
				}
				if env.CauseID != in.ID {
					t.Errorf("the cancel names %q; it has to name the delivery this call made, %q",
						env.CauseID, in.ID)
				}
			case <-n.closed:
				t.Fatal("the session was closed without a cancel: the answer is dropped, " +
					"but nothing was asked to stop working")
			case <-time.After(5 * time.Second):
				t.Fatal("the hang-up never reached the kernel")
			}
		})
	}
}

// A legacy client asking for a stream: the wait ends, as it did before this
// server knew two eras, and the kernel is not told to stop anything.
func TestALegacyStreamThatDropsIsNotACancellation(t *testing.T) {
	n := newHangingNode(t)
	hangUp(t, n, false, true)

	select {
	case env := <-n.after:
		t.Fatalf("a dropped legacy connection was passed on to the kernel as a %q", env.Kind)
	case <-n.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the session was left open after its caller went away")
	}
}

// A legacy client waiting on one JSON body: the call runs to its end whether or
// not anyone is still listening.
func TestALegacyCallThatDropsRunsToItsEnd(t *testing.T) {
	n := newHangingNode(t)
	hangUp(t, n, false, false)

	select {
	case env := <-n.after:
		t.Fatalf("a dropped legacy connection was passed on to the kernel as a %q", env.Kind)
	case <-n.closed:
		t.Fatal("a dropped legacy connection ended the call")
	case <-time.After(700 * time.Millisecond):
	}
}
