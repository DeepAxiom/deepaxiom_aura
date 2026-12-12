// Package rosbridge is a client for the rosbridge v2 protocol: the JSON a
// `rosbridge_server` speaks over one WebSocket, which is how a program that
// is not a ROS node reads a robot's topics, publishes to them, calls its
// services and sends goals to its actions.
//
// It is here because it is the one way into ROS 2 that needs no ROS on this
// side: no rcl, no DDS, no CGO, nothing to build per distribution. The cost is
// the one rosbridge itself has — everything is JSON, a byte array travels as
// base64, and one bridge process stands between this and the graph.
//
// A Client is one connection and does not survive it. When the socket goes,
// every call in flight fails with ErrClosed, every subscription's channel is
// closed, and whoever owns the Client dials another. That is deliberate: a
// goal that was under way when the link dropped is in an unknown state, and a
// client that quietly reconnected would be hiding that from the one party that
// has to decide what to do about it.
package rosbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// ErrClosed is what an operation fails with when the connection is gone,
// whether it went before the operation started or under it.
var ErrClosed = errors.New("the connection to the ROS bridge is closed")

// RefusedError is the bridge saying no to one operation: a type it cannot
// resolve, a message that does not fit its type, a service nobody serves.
type RefusedError struct {
	// Op is what was asked: "publish", "call_service", "send_action_goal"…
	Op string
	// Reason is the bridge's own text.
	Reason string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("the ROS bridge refused %s: %s", e.Op, e.Reason)
}

// Options are what a connection can be told. The zero value is usable.
type Options struct {
	// Header is sent with the WebSocket handshake. rosbridge itself asks for
	// nothing; this is for whatever stands in front of it.
	Header http.Header
	// Log receives what the bridge says that belongs to no operation.
	Log *slog.Logger
	// MaxMessage bounds one incoming message. Default 16 MiB: a camera frame
	// as base64 inside JSON is megabytes, and an unbounded read is a way for a
	// peer to take this process's memory.
	MaxMessage int64
	// Heartbeat is how often the link is probed. A robot's network goes away
	// without closing anything, and a socket nobody writes to never finds out.
	// The connection is given up when nothing — no message, no answer to a
	// probe — has arrived for three of these. Default 5 s; negative disables.
	Heartbeat time.Duration
	// Buffer is how many messages a subscription holds for a reader that is
	// behind. When it is full the oldest is discarded, because for a sensor
	// the stale reading is the worthless one. Default 16.
	Buffer int
}

func (o Options) withDefaults() Options {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.MaxMessage <= 0 {
		o.MaxMessage = 16 << 20
	}
	if o.Heartbeat == 0 {
		o.Heartbeat = 5 * time.Second
	}
	if o.Buffer <= 0 {
		o.Buffer = 16
	}
	return o
}

// frame is every field this client reads or writes, in one struct. The
// protocol is flat — an `op` and whatever that op needs — so one shape with
// everything optional is the honest model of it.
type frame struct {
	Op           string          `json:"op"`
	ID           string          `json:"id,omitempty"`
	Topic        string          `json:"topic,omitempty"`
	Type         string          `json:"type,omitempty"`
	Msg          json.RawMessage `json:"msg,omitempty"`
	ThrottleRate int             `json:"throttle_rate,omitempty"`
	QueueLength  int             `json:"queue_length,omitempty"`
	Service      string          `json:"service,omitempty"`
	Args         json.RawMessage `json:"args,omitempty"`
	Timeout      float64         `json:"timeout,omitempty"`
	Values       json.RawMessage `json:"values,omitempty"`
	Result       *bool           `json:"result,omitempty"`
	Action       string          `json:"action,omitempty"`
	ActionType   string          `json:"action_type,omitempty"`
	Feedback     bool            `json:"feedback,omitempty"`
	Status       *int            `json:"status,omitempty"`
	Level        string          `json:"level,omitempty"`
}

// Client is one connection to a rosbridge server.
type Client struct {
	conn *websocket.Conn
	opts Options
	url  string

	writeMu sync.Mutex

	seq atomic.Uint64

	mu         sync.Mutex
	pending    map[string]*pending                 // service calls and goals, by id
	topics     map[string]map[string]*Subscription // topic -> subscription id -> it
	advertised map[string]string                   // topic -> the type it was advertised with
	err        error

	closed    chan struct{}
	closeOnce sync.Once
}

// pending is one interaction the bridge still owes an answer to.
type pending struct {
	op       string
	answer   chan frame // buffered 1: the terminal frame
	feedback func(json.RawMessage)
}

// Dial connects to a rosbridge server at a ws:// or wss:// address.
func Dial(ctx context.Context, url string, o Options) (*Client, error) {
	o = o.withDefaults()
	d := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, resp, err := d.DialContext(ctx, url, o.Header)
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("dial %s: %w (HTTP %d)", url, err, resp.StatusCode)
		}
		return nil, fmt.Errorf("dial %s: %w", url, err)
	}
	conn.SetReadLimit(o.MaxMessage)
	c := &Client{
		conn: conn, opts: o, url: url,
		pending:    map[string]*pending{},
		topics:     map[string]map[string]*Subscription{},
		advertised: map[string]string{},
		closed:     make(chan struct{}),
	}
	c.arm()
	conn.SetPongHandler(func(string) error { c.arm(); return nil })
	go c.read()
	if o.Heartbeat > 0 {
		go c.probe()
	}
	return c, nil
}

// arm pushes the moment the link is declared dead three heartbeats out.
func (c *Client) arm() {
	if c.opts.Heartbeat > 0 {
		_ = c.conn.SetReadDeadline(time.Now().Add(3 * c.opts.Heartbeat))
	}
}

func (c *Client) probe() {
	t := time.NewTicker(c.opts.Heartbeat)
	defer t.Stop()
	for {
		select {
		case <-c.closed:
			return
		case <-t.C:
			c.writeMu.Lock()
			err := c.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(c.opts.Heartbeat))
			c.writeMu.Unlock()
			if err != nil {
				c.fail(fmt.Errorf("%w: %v", ErrClosed, err))
				return
			}
		}
	}
}

// URL is the address this client was dialled at.
func (c *Client) URL() string { return c.url }

// Done is closed when the connection is gone.
func (c *Client) Done() <-chan struct{} { return c.closed }

// Err is why the connection went, once Done is closed.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Close ends the connection. The bridge drops this client's subscriptions and
// advertisements with it.
func (c *Client) Close() error {
	c.fail(ErrClosed)
	return nil
}

// fail ends the connection once, and tells everything waiting on it.
func (c *Client) fail(err error) {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.err = err
		waiting := c.pending
		c.pending = map[string]*pending{}
		subs := c.topics
		c.topics = map[string]map[string]*Subscription{}
		c.mu.Unlock()

		close(c.closed)
		_ = c.conn.Close()
		// Pending calls are not sent anything: they select on c.closed.
		_ = waiting
		for _, byID := range subs {
			for _, s := range byID {
				s.end()
			}
		}
	})
}

func (c *Client) nextID(kind string) string {
	return "aura:" + kind + ":" + strconv.FormatUint(c.seq.Add(1), 10)
}

func (c *Client) send(f frame) error {
	select {
	case <-c.closed:
		return c.gone()
	default:
	}
	c.writeMu.Lock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	err := c.conn.WriteJSON(f)
	c.writeMu.Unlock()
	if err != nil {
		c.fail(fmt.Errorf("%w: %v", ErrClosed, err))
		return c.gone()
	}
	return nil
}

// gone is ErrClosed carrying the reason, so `errors.Is(err, ErrClosed)` holds
// and the text still says what happened.
func (c *Client) gone() error {
	if err := c.Err(); err != nil {
		return err
	}
	return ErrClosed
}

func (c *Client) read() {
	for {
		_, raw, err := c.conn.ReadMessage()
		if err != nil {
			c.fail(fmt.Errorf("%w: %v", ErrClosed, err))
			return
		}
		c.arm()
		var f frame
		if err := json.Unmarshal(raw, &f); err != nil {
			c.opts.Log.Warn("rosbridge: a message that is not a protocol object", "err", err)
			continue
		}
		c.dispatch(f)
	}
}

func (c *Client) dispatch(f frame) {
	switch f.Op {
	case "publish":
		c.mu.Lock()
		subs := make([]*Subscription, 0, len(c.topics[f.Topic]))
		for _, s := range c.topics[f.Topic] {
			subs = append(subs, s)
		}
		c.mu.Unlock()
		now := time.Now()
		for _, s := range subs {
			s.offer(f.Msg, now)
		}
	case "service_response", "action_result":
		if p := c.take(f.ID); p != nil {
			p.answer <- f
		}
	case "action_feedback":
		c.mu.Lock()
		p := c.pending[f.ID]
		c.mu.Unlock()
		if p != nil && p.feedback != nil {
			p.feedback(f.Values)
		}
	case "status":
		c.status(f)
	}
}

// status handles a `status` message: a bridge reporting on an operation
// outside that operation's own answer.
//
// The protocol no longer describes these and rosbridge 2.7.1 was not seen to
// send one — it answers a failed call with a failed response, and a failed
// publish with nothing. Older bridges do send them, so one that names an
// interaction still waiting is taken as that interaction's answer rather than
// leaving it to time out, and any other is logged.
func (c *Client) status(f frame) {
	text := statusText(f.Msg)
	if f.Level != "error" {
		c.opts.Log.Debug("rosbridge: status", "level", f.Level, "msg", text, "id", f.ID)
		return
	}
	if p := c.take(f.ID); p != nil {
		p.answer <- frame{Op: "status", ID: f.ID, Level: "error", Msg: f.Msg}
		return
	}
	c.opts.Log.Warn("rosbridge: the bridge reported an error", "msg", text, "id", f.ID)
}

// statusText reads a status message's text, which the bridge sends as a string.
func statusText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// take removes and returns a pending interaction.
func (c *Client) take(id string) *pending {
	if id == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.pending[id]
	delete(c.pending, id)
	return p
}

func (c *Client) expect(id, op string, feedback func(json.RawMessage)) *pending {
	p := &pending{op: op, answer: make(chan frame, 1), feedback: feedback}
	c.mu.Lock()
	c.pending[id] = p
	c.mu.Unlock()
	return p
}

// ── topics ───────────────────────────────────────────────────────────────────

// Subscription is one reader of one topic.
type Subscription struct {
	c        *Client
	id       string
	topic    string
	throttle time.Duration

	mu      sync.Mutex
	last    time.Time
	ch      chan json.RawMessage
	dropped uint64
	ended   bool
}

// Subscribe starts receiving a topic. typ may be empty, in which case the
// bridge infers it from the graph and refuses if the topic does not exist.
//
// throttle is the least time between two messages this reader is handed. It is
// also told to the bridge, so a slow reader of a fast topic does not have every
// message serialized and sent only to be discarded here; the bridge sends at
// the fastest rate any of this client's readers of that topic asked for, and
// each reader is held to its own on this side.
func (c *Client) Subscribe(topic, typ string, throttle time.Duration) (*Subscription, error) {
	s := &Subscription{
		c: c, id: c.nextID("sub"), topic: topic, throttle: throttle,
		ch: make(chan json.RawMessage, c.opts.Buffer),
	}
	c.mu.Lock()
	if c.topics[topic] == nil {
		c.topics[topic] = map[string]*Subscription{}
	}
	c.topics[topic][s.id] = s
	c.mu.Unlock()

	err := c.send(frame{
		Op: "subscribe", ID: s.id, Topic: topic, Type: typ,
		ThrottleRate: int(throttle / time.Millisecond),
		// With a throttle and no queue the bridge drops what arrives inside the
		// interval, which is what a reader that asked for a rate wants. One
		// slot keeps the newest instead of none.
		QueueLength: 1,
	})
	if err != nil {
		s.forget()
		s.end()
		return nil, err
	}
	return s, nil
}

// C delivers the topic's messages, each exactly as the bridge sent it. It is
// closed when the subscription ends — because Close was called, or because the
// connection went, which Client.Err tells apart.
func (s *Subscription) C() <-chan json.RawMessage { return s.ch }

// Dropped is how many messages were discarded because the reader was behind.
func (s *Subscription) Dropped() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropped
}

// Close stops the subscription.
func (s *Subscription) Close() error {
	if !s.forget() {
		return nil
	}
	s.end()
	return s.c.send(frame{Op: "unsubscribe", ID: s.id, Topic: s.topic})
}

// forget takes the subscription out of the client's table, and reports whether
// it was there.
func (s *Subscription) forget() bool {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	byID := s.c.topics[s.topic]
	if byID[s.id] == nil {
		return false
	}
	delete(byID, s.id)
	if len(byID) == 0 {
		delete(s.c.topics, s.topic)
	}
	return true
}

func (s *Subscription) end() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ended {
		s.ended = true
		close(s.ch)
	}
}

// offer hands one message to the reader without ever blocking the connection's
// read loop: a reader that is behind loses its oldest message, not everyone
// else's newest.
func (s *Subscription) offer(msg json.RawMessage, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	if s.throttle > 0 && !s.last.IsZero() && now.Sub(s.last) < s.throttle {
		return
	}
	s.last = now
	for {
		select {
		case s.ch <- msg:
			return
		default:
		}
		select {
		case <-s.ch:
			s.dropped++
		default:
		}
	}
}

// Publish sends one message to a topic.
//
// The protocol does not acknowledge a publish, so a nil error means the bridge
// was handed the message and nothing more. A message the bridge cannot fit to
// the topic's type is dropped there, and a current bridge says so only in its
// own log. Check the message against the type's Shape before calling this:
// that is the only place a caller can be told.
func (c *Client) Publish(topic, typ string, msg json.RawMessage) error {
	if len(msg) == 0 {
		msg = json.RawMessage(`{}`)
	}
	c.mu.Lock()
	known, ok := c.advertised[topic]
	if !ok || known != typ {
		c.advertised[topic] = typ
	}
	c.mu.Unlock()
	if !ok || known != typ {
		if err := c.send(frame{Op: "advertise", ID: c.nextID("adv"), Topic: topic, Type: typ}); err != nil {
			return err
		}
	}
	return c.send(frame{Op: "publish", Topic: topic, Msg: msg})
}

// ── services ─────────────────────────────────────────────────────────────────

// CallService calls a service and waits for its response.
//
// A ROS service call cannot be withdrawn. When ctx ends first this stops
// waiting and says so; the service may still run, and its answer is dropped.
func (c *Client) CallService(ctx context.Context, service, typ string, args json.RawMessage) (json.RawMessage, error) {
	id := c.nextID("call")
	p := c.expect(id, "call_service", nil)
	f := frame{Op: "call_service", ID: id, Service: service, Type: typ, Args: args}
	if dl, ok := ctx.Deadline(); ok {
		// The bridge is told how long anyone will wait, so it stops waiting too.
		if left := time.Until(dl).Seconds(); left > 0 {
			f.Timeout = left
		}
	}
	if err := c.send(f); err != nil {
		c.take(id)
		return nil, err
	}
	select {
	case a := <-p.answer:
		return c.outcome("call_service", a)
	case <-ctx.Done():
		c.take(id)
		return nil, fmt.Errorf("gave up waiting for service %s: %w", service, ctx.Err())
	case <-c.closed:
		return nil, c.gone()
	}
}

// outcome turns a terminal frame into values or the error it carries.
func (c *Client) outcome(op string, a frame) (json.RawMessage, error) {
	if a.Op == "status" {
		return nil, &RefusedError{Op: op, Reason: statusText(a.Msg)}
	}
	if a.Result != nil && !*a.Result {
		return nil, &RefusedError{Op: op, Reason: statusText(a.Values)}
	}
	return a.Values, nil
}

// ── actions ──────────────────────────────────────────────────────────────────

// Goal statuses, from action_msgs/msg/GoalStatus.
const (
	GoalUnknown   = 0
	GoalAccepted  = 1
	GoalExecuting = 2
	GoalCanceling = 3
	GoalSucceeded = 4
	GoalCanceled  = 5
	GoalAborted   = 6
)

// GoalStatusName is the status as ROS names it.
func GoalStatusName(status int) string {
	switch status {
	case GoalAccepted:
		return "accepted"
	case GoalExecuting:
		return "executing"
	case GoalCanceling:
		return "canceling"
	case GoalSucceeded:
		return "succeeded"
	case GoalCanceled:
		return "canceled"
	case GoalAborted:
		return "aborted"
	}
	return "unknown"
}

// GoalResult is how a goal ended.
type GoalResult struct {
	// Status is the action server's verdict (GoalSucceeded, GoalCanceled…).
	Status int
	// Values is the action's result message.
	Values json.RawMessage
	// Canceled is true when this client asked for the goal to be cancelled,
	// whatever the server then reported.
	Canceled bool
}

// cancelGrace is how long a cancelled goal is given to report how it ended.
const cancelGrace = 5 * time.Second

// SendGoal sends a goal to an action and waits for how it ends. feedback, when
// not nil, is called with each feedback message, from the connection's read
// loop: it must not block.
//
// The verdict is GoalResult.Status and nothing else. The bridge marks a goal
// that was cancelled `result: true` — it did produce a result message — so
// that flag says the exchange worked, not that the robot did what was asked.
// An error is returned only when there is no verdict: the bridge refused the
// goal (no server, a goal that does not fit its type), or the link went.
//
// When ctx ends before the goal does, the goal is cancelled at the action
// server — that is the difference between an action and a service — and what
// the server then reports is returned with Canceled set. A server that
// reports nothing is given cancelGrace, and then it is an error.
//
// Nothing cancels a goal whose client simply disappears: a bridge that loses
// this connection lets the goal run to its end. Whoever owns the Client has to
// end ctx before closing it.
func (c *Client) SendGoal(ctx context.Context, action, typ string, args json.RawMessage,
	feedback func(json.RawMessage)) (*GoalResult, error) {

	id := c.nextID("goal")
	p := c.expect(id, "send_action_goal", feedback)
	err := c.send(frame{
		Op: "send_action_goal", ID: id, Action: action, ActionType: typ,
		Args: args, Feedback: feedback != nil,
	})
	if err != nil {
		c.take(id)
		return nil, err
	}

	finish := func(a frame, canceled bool) (*GoalResult, error) {
		if a.Op == "status" {
			return nil, &RefusedError{Op: "send_action_goal", Reason: statusText(a.Msg)}
		}
		if a.Result != nil && !*a.Result {
			return nil, &RefusedError{Op: "send_action_goal", Reason: statusText(a.Values)}
		}
		res := &GoalResult{Values: a.Values, Canceled: canceled}
		if a.Status != nil {
			res.Status = *a.Status
		}
		return res, nil
	}

	select {
	case a := <-p.answer:
		return finish(a, false)
	case <-c.closed:
		return nil, c.gone()
	case <-ctx.Done():
	}

	// The caller is no longer interested. The robot must be told.
	if err := c.send(frame{Op: "cancel_action_goal", ID: id, Action: action}); err != nil {
		c.take(id)
		return nil, err
	}
	grace := time.NewTimer(cancelGrace)
	defer grace.Stop()
	select {
	case a := <-p.answer:
		return finish(a, true)
	case <-c.closed:
		return nil, c.gone()
	case <-grace.C:
		c.take(id)
		return nil, fmt.Errorf("asked %s to cancel the goal and it reported nothing in %s",
			action, cancelGrace)
	}
}
