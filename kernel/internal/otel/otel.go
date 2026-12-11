// Package otel turns the causal event log into OpenTelemetry spans.
//
// The log is already a trace: every envelope names the envelope that caused
// it, so one span per envelope with parent = cause renders the causal tree in
// any OTLP backend. This package holds that mapping in one place, used twice —
// by `aura trace`, which exports a finished session after the fact, and by
// the live Exporter, which ships spans while the node runs.
//
// # Joining someone else's trace
//
// Until C3 v1.7 a session's trace id was derived from the session id, so the
// node's spans were a tree of their own that an operator had to line up with
// their application's trace by timestamp. An envelope may now carry a W3C
// `traceparent`; when the chain it belongs to has one, its spans take that
// trace id and the chain's first span hangs off the caller's span. The
// request that started in someone's backend and the effect this node sealed
// are then one trace.
//
// A chain with no context keeps the derived id, exactly as before.
//
// # What is exported about a model
//
// Two things, and they are different kinds of fact.
//
// Where an envelope carries a C5 attestation, its span gets GenAI attributes
// for what the Expertise *declared*: the model, the engine, and the token
// usage the engine reported to it. The span is still the envelope's, so it
// has no operation name: an attestation does not say whether the model was
// chatting, transcribing or embedding, and this package does not guess.
//
// Where inference goes through the node, the node saw the request itself, and
// InferenceSpan is a `gen_ai.client.inference` span with the node as the
// client: the operation, the model asked for, the usage the node read off the
// engine, and how long the first chunk took. It hangs off the span of the
// delivery the request was made for.
//
// The names are those of the OpenTelemetry GenAI semantic conventions v0.1.0
// (github.com/open-telemetry/semantic-conventions-genai), which are at
// Development stability: they have been renamed before and may be again.
// SemconvGenAI below is the one place that says which version this follows.
package otel

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"aura/kernel/internal/channel"
)

// SemconvGenAI is the version of the GenAI semantic conventions the gen_ai.*
// names in this package were taken from.
const SemconvGenAI = "0.1.0"

// SpanID is the span id of an envelope: stable, so the batch export and the
// live one agree and a re-export does not duplicate a tree.
func SpanID(envelopeID string) string {
	sum := sha256.Sum256([]byte("span:" + envelopeID))
	return hex.EncodeToString(sum[:8])
}

// TraceID is the trace id of a session that has no trace context of its own.
func TraceID(session string) string {
	sum := sha256.Sum256([]byte("trace:" + session))
	return hex.EncodeToString(sum[:16])
}

// traceparentIDs splits a validated traceparent into its trace and parent ids.
func traceparentIDs(tp string) (traceID, parentID string, ok bool) {
	if !channel.ValidTraceparent(tp) {
		return "", "", false
	}
	return tp[3:35], tp[36:52], true
}

// SpanInput is everything one span needs.
type SpanInput struct {
	Session  string
	Envelope channel.Envelope
	// TSMillis is when the envelope was persisted.
	TSMillis int64
	// ParentKnown is whether the envelope's cause is a span in the same trace.
	// A span is only given a parent the backend will actually receive.
	ParentKnown bool
	// Trace is the chain's trace context, or "" for the derived trace id.
	Trace string
	// Payload, when non-empty, is attached as `aura.payload`. The live
	// exporter never sets it: payloads are user content, and a telemetry
	// backend is one more place for it to be retained that nobody chose.
	Payload string
	// ErrorMessage is attached to the span status of an `error` envelope.
	ErrorMessage string
	// WithSession adds an `aura.session` attribute, for a document that mixes
	// several sessions under one resource.
	WithSession bool
}

// Span builds the OTLP/JSON span for one envelope.
func Span(in SpanInput) map[string]any {
	e := in.Envelope
	ts := in.TSMillis
	if ts <= 0 {
		ts = time.Now().UnixMilli()
	}
	startNano := ts * int64(time.Millisecond)

	name := e.Kind
	if e.Node != "" {
		name = e.Node
		if e.Port != "" {
			name += "." + e.Port
		}
		name += " " + e.Kind
	}

	tid := TraceID(in.Session)
	callerSpan := ""
	if t, parent, ok := traceparentIDs(in.Trace); ok {
		tid, callerSpan = t, parent
	}

	attrs := []map[string]any{
		StrAttr("aura.kind", e.Kind),
		StrAttr("aura.node", e.Node),
		StrAttr("aura.port", e.Port),
		StrAttr("aura.schema", e.Schema),
		StrAttr("aura.envelope_id", e.ID),
	}
	if in.Payload != "" {
		attrs = append(attrs, StrAttr("aura.payload", in.Payload))
	}
	if in.WithSession {
		attrs = append(attrs, StrAttr("aura.session", in.Session))
	}
	if e.Receipt != "" {
		// The join between a span and the effect ledger: the hash `aura
		// receipt` and `aura verify` take.
		attrs = append(attrs, StrAttr("aura.receipt", e.Receipt))
	}
	attrs = append(attrs, genAIAttrs(e.Attest)...)

	span := map[string]any{
		"traceId":           tid,
		"spanId":            SpanID(e.ID),
		"name":              name,
		"kind":              1, // SPAN_KIND_INTERNAL
		"startTimeUnixNano": fmt.Sprint(startNano),
		"endTimeUnixNano":   fmt.Sprint(startNano + int64(time.Millisecond)),
		"attributes":        attrs,
	}
	switch {
	case e.CauseID != "" && in.ParentKnown:
		span["parentSpanId"] = SpanID(e.CauseID)
	case callerSpan != "":
		// The first span of a chain the caller started: it hangs off theirs.
		span["parentSpanId"] = callerSpan
	}
	if e.Kind == channel.KindError {
		span["status"] = map[string]any{"code": 2, "message": in.ErrorMessage}
	}
	return span
}

// genAIAttrs maps a C5 attestation to GenAI semantic-convention attributes.
//
// `engine` is whatever the Expertise wrote, passed through as the provider
// name: the convention asks for one of its well-known values where one
// applies (`ollama`, `openai`, `anthropic`, …) and allows any other string
// where none does, which is the case for a local engine such as llama.cpp.
func genAIAttrs(attest json.RawMessage) []map[string]any {
	if len(attest) == 0 {
		return nil
	}
	var a struct {
		Engine string `json:"engine"`
		Model  string `json:"model"`
		Usage  *struct {
			Input  *int64 `json:"input_tokens"`
			Output *int64 `json:"output_tokens"`
			Cached *int64 `json:"cached_input_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(attest, &a) != nil || a.Model == "" {
		return nil
	}
	out := []map[string]any{
		StrAttr("gen_ai.provider.name", a.Engine),
		StrAttr("gen_ai.request.model", a.Model),
	}
	if a.Usage != nil {
		if v := a.Usage.Input; v != nil && *v >= 0 {
			out = append(out, IntAttr("gen_ai.usage.input_tokens", *v))
		}
		if v := a.Usage.Output; v != nil && *v >= 0 {
			out = append(out, IntAttr("gen_ai.usage.output_tokens", *v))
		}
		// "When available and non-zero", in the convention's words: a zero
		// here would read as a measured miss on engines that report no cache.
		if v := a.Usage.Cached; v != nil && *v > 0 {
			out = append(out, IntAttr("gen_ai.usage.cache_read.input_tokens", *v))
		}
	}
	return out
}

// Inference is one request this node relayed to its inference engine.
type Inference struct {
	Session string
	// Delivery is the envelope the request was made for: the span's parent.
	Delivery string
	// Operation is a gen_ai.operation.name value: chat, text_completion,
	// embeddings, or the route's own name where the convention has none.
	Operation string
	// Provider is a gen_ai.provider.name value.
	Provider string
	// Model is the model the request named, or "".
	Model  string
	Graph  string
	Stream bool
	// Start is when the node sent the request to the engine; End when the
	// response finished or was cut.
	Start, End time.Time
	// FirstChunk is when the first content arrived; zero when none did.
	FirstChunk time.Time
	// UsageReported is false when the engine said nothing about tokens, and
	// then no usage attribute is written: zeros would read as a free request.
	UsageReported         bool
	Input, Output, Cached int64
	// Status is the engine's HTTP status, 0 when it never answered.
	Status int
	// Stopped is why the node ended the request early, or "".
	Stopped string
	// ServerAddress and ServerPort are the engine's.
	ServerAddress string
	ServerPort    int
}

// inferenceSpanID is stable for one request: a re-export does not duplicate it.
func inferenceSpanID(in Inference) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("inference:%s:%s:%d", in.Session, in.Delivery, in.Start.UnixNano())))
	return hex.EncodeToString(sum[:8])
}

// errorType is the low-cardinality reason an inference did not complete, or
// "" when it did. The node's own reason comes first: a request it cut for a
// deadline often also has an engine status, and the status is not why.
func (in Inference) errorType() string {
	switch {
	case in.Stopped != "":
		return in.Stopped
	case in.Status == 0:
		return "engine_unreachable"
	case in.Status >= 400:
		return fmt.Sprint(in.Status)
	}
	return ""
}

// InferenceSpan builds the OTLP/JSON `gen_ai.client.inference` span for a
// request the node relayed. trace is the trace context of the chain the
// delivery belongs to, or "" for the session's derived trace id; parentKnown
// is whether the delivery's own span is one the backend will receive.
func InferenceSpan(in Inference, trace string, parentKnown bool) map[string]any {
	tid := TraceID(in.Session)
	if t, _, ok := traceparentIDs(trace); ok {
		tid = t
	}
	name := in.Operation
	if in.Model != "" {
		name += " " + in.Model
	}
	attrs := []map[string]any{
		StrAttr("gen_ai.operation.name", in.Operation),
		StrAttr("gen_ai.provider.name", in.Provider),
	}
	if in.Model != "" {
		attrs = append(attrs, StrAttr("gen_ai.request.model", in.Model))
	}
	if in.Stream {
		// Set if and only if the request is streaming.
		attrs = append(attrs, BoolAttr("gen_ai.request.stream", true))
		if !in.FirstChunk.IsZero() && !in.FirstChunk.Before(in.Start) {
			attrs = append(attrs, DoubleAttr("gen_ai.response.time_to_first_chunk",
				in.FirstChunk.Sub(in.Start).Seconds()))
		}
	}
	if in.UsageReported {
		attrs = append(attrs,
			IntAttr("gen_ai.usage.input_tokens", in.Input),
			IntAttr("gen_ai.usage.output_tokens", in.Output))
		if in.Cached > 0 {
			attrs = append(attrs, IntAttr("gen_ai.usage.cache_read.input_tokens", in.Cached))
		}
	}
	if in.ServerAddress != "" {
		attrs = append(attrs, StrAttr("server.address", in.ServerAddress))
		if in.ServerPort > 0 {
			attrs = append(attrs, IntAttr("server.port", int64(in.ServerPort)))
		}
	}
	attrs = append(attrs, StrAttr("aura.session", in.Session))
	if in.Graph != "" {
		attrs = append(attrs, StrAttr("aura.graph", in.Graph))
	}
	if in.Delivery != "" {
		attrs = append(attrs, StrAttr("aura.delivery", in.Delivery))
	}

	end := in.End
	if end.Before(in.Start) {
		end = in.Start
	}
	span := map[string]any{
		"traceId":           tid,
		"spanId":            inferenceSpanID(in),
		"name":              name,
		"kind":              3, // SPAN_KIND_CLIENT: the node is the engine's client
		"startTimeUnixNano": fmt.Sprint(in.Start.UnixNano()),
		"endTimeUnixNano":   fmt.Sprint(end.UnixNano()),
		"attributes":        attrs,
	}
	if in.Delivery != "" && parentKnown {
		span["parentSpanId"] = SpanID(in.Delivery)
	}
	if et := in.errorType(); et != "" {
		span["attributes"] = append(attrs, StrAttr("error.type", et))
		span["status"] = map[string]any{"code": 2, "message": et}
	}
	return span
}

// Document wraps spans in an OTLP/JSON export request.
func Document(resource []map[string]any, version string, spans []map[string]any) map[string]any {
	attrs := append([]map[string]any{StrAttr("service.name", "aura")}, resource...)
	return map[string]any{
		"resourceSpans": []map[string]any{{
			"resource": map[string]any{"attributes": attrs},
			"scopeSpans": []map[string]any{{
				"scope": map[string]any{"name": "aura.causal-log", "version": version},
				"spans": spans,
			}},
		}},
	}
}

// StrAttr is an OTLP string attribute.
func StrAttr(key, value string) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"stringValue": value}}
}

// IntAttr is an OTLP integer attribute. OTLP/JSON carries int64 as a string.
func IntAttr(key string, value int64) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"intValue": fmt.Sprint(value)}}
}

// BoolAttr is an OTLP boolean attribute.
func BoolAttr(key string, value bool) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"boolValue": value}}
}

// DoubleAttr is an OTLP floating-point attribute.
func DoubleAttr(key string, value float64) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"doubleValue": value}}
}

// ChainTraces resolves the trace context of every envelope in a session by
// following cause links.
//
// Needed because the context is only guaranteed to be on the envelopes the
// kernel itself forwarded. What a skill emits carries it only if the skill's
// SDK echoes it, and every SDK released before v1.7 does not — so the answer
// for a skill's envelope is "whatever its cause had".
func ChainTraces(events []channel.Envelope) map[string]string {
	out := make(map[string]string, len(events))
	for _, e := range events {
		trace := ""
		if channel.ValidTraceparent(e.Trace) {
			trace = e.Trace
		} else if e.CauseID != "" {
			trace = out[e.CauseID]
		}
		if trace != "" {
			out[e.ID] = trace
		}
	}
	return out
}
