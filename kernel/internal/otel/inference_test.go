package otel

import (
	"encoding/json"
	"testing"
	"time"

	"aura/kernel/internal/channel"
)

// value reads an attribute of a span built in this process, whatever its type.
func value(span map[string]any, key string) (any, bool) {
	for _, a := range span["attributes"].([]map[string]any) {
		if a["key"] == key {
			for _, inner := range a["value"].(map[string]any) {
				return inner, true
			}
		}
	}
	return nil, false
}

func anInference() Inference {
	start := time.Unix(1_800_000_000, 0)
	return Inference{
		Session: "s1", Delivery: "D1", Graph: "chat",
		Operation: "chat", Provider: "vllm", Model: "Qwen/Q", Stream: true,
		Start: start, End: start.Add(900 * time.Millisecond), FirstChunk: start.Add(250 * time.Millisecond),
		UsageReported: true, Input: 900, Output: 40, Cached: 768,
		Status: 200, ServerAddress: "127.0.0.1", ServerPort: 8000,
	}
}

func TestAnInferenceSpanIsTheConventionsInferenceSpan(t *testing.T) {
	span := InferenceSpan(anInference(), "", true)

	if span["name"] != "chat Qwen/Q" {
		t.Errorf("name %q, want the operation and the model", span["name"])
	}
	if span["kind"] != 3 {
		t.Errorf("kind %v, want 3 (CLIENT): the node is the engine's client", span["kind"])
	}
	want := map[string]any{
		// Required by the convention.
		"gen_ai.operation.name": "chat",
		"gen_ai.provider.name":  "vllm",
		// Conditionally required, and the conditions hold here.
		"gen_ai.request.model":  "Qwen/Q",
		"gen_ai.request.stream": true,
		"server.port":           "8000",
		// Recommended.
		"server.address":                       "127.0.0.1",
		"gen_ai.usage.input_tokens":            "900",
		"gen_ai.usage.output_tokens":           "40",
		"gen_ai.usage.cache_read.input_tokens": "768",
		"gen_ai.response.time_to_first_chunk":  0.25,
		// The node's own, to join the span to everything else it records.
		"aura.session": "s1", "aura.graph": "chat", "aura.delivery": "D1",
	}
	for k, v := range want {
		if got, ok := value(span, k); !ok || got != v {
			t.Errorf("%s = %v (present %v), want %v", k, got, ok, v)
		}
	}
	if span["parentSpanId"] != SpanID("D1") {
		t.Errorf("parent %v, want the span of the delivery the request was made for", span["parentSpanId"])
	}
	if span["traceId"] != TraceID("s1") {
		t.Errorf("trace %v, want the session's", span["traceId"])
	}
	if span["startTimeUnixNano"] != "1800000000000000000" || span["endTimeUnixNano"] != "1800000000900000000" {
		t.Errorf("the span runs %v..%v", span["startTimeUnixNano"], span["endTimeUnixNano"])
	}
	if _, has := value(span, "error.type"); has {
		t.Error("a request that completed carries an error type")
	}
	if _, has := span["status"]; has {
		t.Error("a request that completed carries an error status")
	}
}

func TestAnInferenceSpanSaysOnlyWhatWasSeen(t *testing.T) {
	in := anInference()
	in.Stream, in.UsageReported, in.Model, in.Delivery = false, false, "", ""
	span := InferenceSpan(in, "", false)

	if span["name"] != "chat" {
		t.Errorf("name %q for a request that named no model", span["name"])
	}
	for _, absent := range []string{
		"gen_ai.request.stream",               // set if and only if the request streams
		"gen_ai.response.time_to_first_chunk", // a streaming measurement
		"gen_ai.usage.input_tokens",           // the engine reported none: not a zero
		"gen_ai.usage.output_tokens",
		"gen_ai.usage.cache_read.input_tokens",
		"gen_ai.request.model",
		"aura.delivery",
	} {
		if _, has := value(span, absent); has {
			t.Errorf("%s was written for something the node did not see", absent)
		}
	}
	if _, has := span["parentSpanId"]; has {
		t.Error("a request for no delivery was given a parent")
	}

	// A stream that never produced a chunk has no time to first chunk, and a
	// cache that served nothing is not a measurement.
	in = anInference()
	in.FirstChunk, in.Cached = time.Time{}, 0
	span = InferenceSpan(in, "", true)
	for _, absent := range []string{"gen_ai.response.time_to_first_chunk", "gen_ai.usage.cache_read.input_tokens"} {
		if _, has := value(span, absent); has {
			t.Errorf("%s was written with nothing behind it", absent)
		}
	}
	// A parent the backend was never sent is not named.
	if _, has := InferenceSpan(anInference(), "", false)["parentSpanId"]; has {
		t.Error("the span names a parent that was not exported")
	}
}

func TestAnInferenceThatDidNotCompleteSaysWhy(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		stopped string
		want    string
	}{
		{"the node cut it for a deadline", 200, "deadline", "deadline"},
		{"its chain was cancelled", 200, "chain_cancelled", "chain_cancelled"},
		{"the engine refused it", 422, "", "422"},
		{"the engine never answered", 0, "", "engine_unreachable"},
		// The node's reason wins over a status that is not the reason.
		{"cut before the engine answered", 0, "caller_gone", "caller_gone"},
	}
	for _, c := range cases {
		in := anInference()
		in.Status, in.Stopped = c.status, c.stopped
		span := InferenceSpan(in, "", true)
		if got, _ := value(span, "error.type"); got != c.want {
			t.Errorf("%s: error.type = %v, want %q", c.name, got, c.want)
		}
		status, _ := span["status"].(map[string]any)
		if status["code"] != 2 {
			t.Errorf("%s: span status %v, want ERROR", c.name, span["status"])
		}
	}
}

func TestAnInferenceSpanJoinsTheTraceOfTheDeliveryItWasFor(t *testing.T) {
	c := newCollector(t, 200)
	x, _ := NewExporter(Config{Endpoint: c.srv.URL, SampleRatio: 1, FlushEvery: 10 * time.Millisecond, Log: quiet()})
	root, _ := json.Marshal(channel.Envelope{V: "1", ID: "c1", Session: "s1", Node: "client", Kind: "data", Trace: tp})
	x.Observe("s1", root, 1)
	x.Observe("s1", rawEnvelope("D1", "c1", "s1", `{}`), 2) // the delivery, with no trace field of its own
	x.ObserveInference(anInference())

	orphan := anInference()
	orphan.Delivery = "never-exported"
	orphan.Start = orphan.Start.Add(time.Second)
	x.ObserveInference(orphan)

	unattributed := anInference()
	unattributed.Session = ""
	x.ObserveInference(unattributed) // belongs to no session: not exported

	until(t, "four spans", func() bool { return c.count() == 4 })
	x.Close()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.spans) != 4 {
		t.Fatalf("%d spans exported, want 4: a request for no session has no trace to be in", len(c.spans))
	}
	joined, loose := c.spans[2], c.spans[3]
	if joined["traceId"] != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("the inference span is in trace %v, not the caller's", joined["traceId"])
	}
	if joined["parentSpanId"] != SpanID("D1") {
		t.Errorf("the inference span hangs off %v, not its delivery", joined["parentSpanId"])
	}
	if got, _ := attrAny(joined, "gen_ai.operation.name"); got != "chat" {
		t.Errorf("gen_ai.operation.name = %q on the wire", got)
	}
	if _, has := loose["parentSpanId"]; has {
		t.Error("a span was given a parent the backend never received")
	}
	if loose["traceId"] != TraceID("s1") {
		t.Errorf("a request whose delivery is unknown is in trace %v, not its session's", loose["traceId"])
	}
	if joined["spanId"] == loose["spanId"] {
		t.Error("two requests share a span id")
	}
}

func TestANilExporterIgnoresInference(t *testing.T) {
	var x *Exporter
	x.ObserveInference(anInference()) // must not panic
}
