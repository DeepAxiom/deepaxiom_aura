package infer

import (
	"net/http"
	"sync"
	"testing"
)

// finishes collects what a plane reports about the requests it relayed.
type finishes struct {
	mu  sync.Mutex
	got []Finished
}

func (f *finishes) record(done Finished) {
	f.mu.Lock()
	f.got = append(f.got, done)
	f.mu.Unlock()
}

func (f *finishes) all() []Finished {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Finished(nil), f.got...)
}

func (f *finishes) one(t *testing.T) Finished {
	t.Helper()
	waitFor(t, "the request to be reported", func() bool { return len(f.all()) == 1 })
	return f.all()[0]
}

func TestAFinishedRequestIsReportedWithWhatTheNodeSaw(t *testing.T) {
	e := newEngine(t)
	var seen finishes
	n := newNode(t, e, Config{OnFinish: seen.record},
		resolveTo(Resolved{Session: "s", Graph: "g", Root: "root-1", Cause: "cause-1", Known: true}))

	read(t, n.post("chat/completions", chatBody, delivery("s", "d1")))
	done := seen.one(t)

	if done.Session != "s" || done.Delivery != "d1" || done.Graph != "g" {
		t.Errorf("reported for %q/%q in graph %q, want the delivery the caller named", done.Session, done.Delivery, done.Graph)
	}
	if done.Route != "chat/completions" || done.Model != "m" || !done.Stream {
		t.Errorf("route %q model %q stream %v", done.Route, done.Model, done.Stream)
	}
	if done.Status != http.StatusOK || done.Stopped != "" {
		t.Errorf("status %d stopped %q for a request that completed", done.Status, done.Stopped)
	}
	// The same figures the per-graph counters got, read off the engine.
	if !done.Usage.Reported || done.Usage.Input != 120 || done.Usage.Output != 2 || done.Usage.Cached != 100 {
		t.Errorf("usage %+v, want 120/2/100 as the engine reported", done.Usage)
	}
	if done.FirstToken.IsZero() || done.Sent.IsZero() || done.Ended.Before(done.Sent) {
		t.Errorf("times: sent %v first %v ended %v", done.Sent, done.FirstToken, done.Ended)
	}
}

func TestARequestForNoDeliveryIsReportedAsNobodys(t *testing.T) {
	e := newEngine(t)
	var seen finishes
	n := newNode(t, e, Config{OnFinish: seen.record}, nil)

	read(t, n.post("embeddings", `{"model":"e5","input":"x"}`, nil))
	done := seen.one(t)
	if done.Session != "" || done.Delivery != "" || done.Graph != "" {
		t.Errorf("a request that named no delivery was reported under %q/%q/%q", done.Session, done.Delivery, done.Graph)
	}
	if done.Route != "embeddings" || done.Model != "e5" || done.Stream {
		t.Errorf("route %q model %q stream %v", done.Route, done.Model, done.Stream)
	}
}

func TestARequestTheNodeCutIsReportedWithTheReason(t *testing.T) {
	e := newEngine(t)
	e.hold = make(chan struct{})
	var seen finishes
	n := newNode(t, e, Config{OnFinish: seen.record},
		resolveTo(Resolved{Session: "s", Graph: "g", Root: "root-1", Cause: "cause-1", Known: true}))
	_, stream := n.open(e, delivery("s", "d1"))

	n.plane.Cancel("s", "root-1", "", StopChain, "the chain was cancelled")
	released(t, e, "a chain was cancelled")
	ended(t, stream)
	if done := seen.one(t); done.Stopped != StopChain {
		t.Errorf("stopped %q, want %q", done.Stopped, StopChain)
	}
}

func TestAnEngineThatNeverAnsweredIsReportedWithNoStatus(t *testing.T) {
	e := newEngine(t)
	var seen finishes
	n := newNode(t, e, Config{OnFinish: seen.record}, nil)
	e.srv.Close()

	read(t, n.post("chat/completions", chatBody, nil))
	if done := seen.one(t); done.Status != 0 || done.Stopped != "" {
		t.Errorf("status %d stopped %q, want no status and no stop of the node's", done.Status, done.Stopped)
	}
}

func TestARefusedRequestIsNotReported(t *testing.T) {
	e := newEngine(t)
	var seen finishes
	n := newNode(t, e, Config{OnFinish: seen.record},
		func(Ref, Who) (Resolved, error) { return Resolved{}, ErrForeign })

	resp := n.post("chat/completions", chatBody, delivery("s", "someone-elses"))
	read(t, resp)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d", resp.StatusCode)
	}
	// It never reached the engine, so there is no inference to report.
	if got := seen.all(); len(got) != 0 || e.calls() != 0 {
		t.Errorf("reported %d request(s) and called the engine %d time(s)", len(got), e.calls())
	}
}

func TestTheEnginesAddressIsReadFromItsURL(t *testing.T) {
	for url, want := range map[string]struct {
		host string
		port int
	}{
		"http://127.0.0.1:8000/v1":    {"127.0.0.1", 8000},
		"https://engine.internal/v1":  {"engine.internal", 443},
		"http://engine.internal/v1":   {"engine.internal", 80},
		"http://[::1]:11434/v1":       {"::1", 11434},
		"https://user:pw@gpu:8443/v1": {"gpu", 8443},
	} {
		p, err := New(Config{Upstream: url}, nil)
		if err != nil {
			t.Fatalf("%s: %v", url, err)
		}
		if host, port := p.UpstreamAddr(); host != want.host || port != want.port {
			t.Errorf("%s: %s:%d, want %s:%d", url, host, port, want.host, want.port)
		}
	}
}
