package projection

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"aura/kernel/internal/channel"
	"aura/kernel/internal/registry"
	"aura/kernel/internal/rosbridge"
	"aura/kernel/internal/spec"
)

// The running half of a ROS projection: each enabled operation is an
// Expertise, registered over the ordinary socket with no privileges, and what
// it is delivered becomes something said to the robot's bridge.
//
// By the time a delivery arrives here the node has decided it may happen. For
// an operation that acts that means policy was consulted, a person approved if
// policy said one must, and the effect is sealed in the ledger. What is left
// is narrow: check the message against its type, say it to the bridge, and
// report honestly what the bridge said back — which for a publish is nothing.

// rosLink is the one connection a projection keeps to its robot's bridge,
// opened when first needed and opened again after it is lost.
//
// It is never reopened under an operation. A goal that was running when the
// link dropped is in a state nobody here knows; that operation fails saying
// so, and the next one gets a new connection.
type rosLink struct {
	url    string
	header http.Header
	log    *slog.Logger

	mu     sync.Mutex
	c      *rosbridge.Client
	closed bool
}

func (l *rosLink) get(ctx context.Context) (*rosbridge.Client, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, rosbridge.ErrClosed
	}
	if l.c != nil {
		select {
		case <-l.c.Done():
			l.c = nil
		default:
			return l.c, nil
		}
	}
	dial, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	c, err := rosbridge.Dial(dial, l.url, rosbridge.Options{Header: l.header, Log: l.log})
	if err != nil {
		return nil, fmt.Errorf("cannot reach the robot's bridge: %w", err)
	}
	l.c = c
	l.log.Info("projection: connected to the ROS bridge", "url", l.url)
	go func() {
		<-c.Done()
		l.mu.Lock()
		closed := l.closed
		l.mu.Unlock()
		if !closed {
			l.log.Warn("projection: the link to the ROS bridge was lost", "url", l.url, "err", c.Err())
		}
	}()
	return c, nil
}

func (l *rosLink) close() {
	l.mu.Lock()
	l.closed = true
	c := l.c
	l.c = nil
	l.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
}

// rosVerb is the word an operation's id and capability start with.
func rosVerb(method string) string {
	switch method {
	case ROSRead:
		return "read"
	case ROSPublish:
		return "publish"
	case ROSCall:
		return "call"
	}
	return "goal"
}

// rosCapability is the C1 capability a ROS operation registers under:
//
//	sensorial.ros.<robot>.read.<name>
//	motor.ros.<robot>.publish.<name>
//	motor.ros.<robot>.call.<name>
//	motor.ros.<robot>.goal.<name>
//
// The verb is its own segment so that a policy can speak about a kind of act
// on a robot — `motor.ros.arm.publish.*` allowed at a rate, `motor.ros.arm.goal.*`
// gated — and not only about one name at a time.
func rosCapability(cfg Config, op Op) string {
	typ, verb := spec.TypeSensorial, rosVerb(op.Method)
	if op.Write {
		typ = spec.TypeMotor
	}
	name := strings.ReplaceAll(strings.TrimPrefix(op.OpID, verb+"-"), "-", "_")
	if name == "" {
		name = "x"
	}
	return fmt.Sprintf("%s.ros.%s.%s.%s", typ, slug(cfg.Name), verb, name)
}

// rosManifest is the C1 manifest that makes one ROS operation an Expertise.
func rosManifest(cfg Config, op Op) registry.Manifest {
	typ := spec.TypeSensorial
	if op.Write {
		typ = spec.TypeMotor
	}
	outline := op.Shape.Outline(600)
	var desc string
	switch op.Method {
	case ROSRead:
		desc = fmt.Sprintf("Read the ROS topic %s (%s) on %q. Each message comes back as `body`",
			op.Path, op.Type, cfg.Name)
		if outline != "" {
			desc += ": " + outline
		}
		desc += ". Options go in `query`: count (default 1; 0 reads until the chain is cancelled), " +
			"throttle_ms (least time between messages), timeout_ms (longest silence)."
	case ROSPublish:
		desc = fmt.Sprintf("Publish one message to the ROS topic %s (%s) on %q. `body` is the message",
			op.Path, op.Type, cfg.Name)
		if outline != "" {
			desc += ": " + outline
		}
		desc += ". It is checked against the type before it is sent. The bridge acknowledges nothing: " +
			"ok means it was handed over, not that the robot did anything."
	case ROSCall:
		desc = fmt.Sprintf("Call the ROS service %s (%s) on %q. `body` is the request",
			op.Path, op.Type, cfg.Name)
		if outline != "" {
			desc += ": " + outline
		}
		desc += ". The service's response comes back as `body`."
	default:
		desc = fmt.Sprintf("Send a goal to the ROS action %s (%s) on %q and wait for how it ends. `body` is the goal",
			op.Path, op.Type, cfg.Name)
		if outline != "" {
			desc += ": " + outline
		}
		desc += ". `query` feedback_ms asks for feedback at most that often. " +
			"Cancelling the chain cancels the goal on the robot."
	}
	if op.Write {
		desc += " [acts on the robot]"
	}
	if op.Mode == ModeDryRun {
		desc += " [DRY-RUN: nothing is sent, the answer is what would be]"
	}

	host := ""
	if u, err := url.Parse(cfg.BaseURL); err == nil {
		host = u.Host
	}
	m := registry.Manifest{
		ID:          fmt.Sprintf("projection/%s/%s", cfg.Name, op.OpID),
		Version:     "1.0.0",
		Protocol:    channel.ProtocolMajor,
		Name:        fmt.Sprintf("%s · %s", cfg.Name, op.OpID),
		Description: desc,
		Capability:  rosCapability(cfg, op),
		Type:        typ,
		Format:      "projection",
		Permissions: map[string]any{
			"egress_http": []string{host},
			"filesystem":  "none",
			"channels":    "declared-only",
		},
	}
	m.Ports.Ingress = []registry.Port{{Name: "request_in", Schema: "std/api-request@1"}}
	m.Ports.Egress = []registry.Port{{Name: "response_out", Schema: "std/api-response@1"}}
	if op.Method == ROSGoal {
		m.Ports.Egress = append(m.Ports.Egress, registry.Port{Name: "feedback_out", Schema: "std/api-response@1"})
	}
	return m
}

// rosOut is the way back into the node for one registration. One writer at a
// time: a socket takes exactly one, and replies come from a goroutine per
// delivery.
type rosOut struct {
	mu   sync.Mutex
	conn *websocket.Conn
	seq  uint64
}

func (o *rosOut) emit(in channel.Envelope, port, kind string, payload any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.seq++
	env := channel.Envelope{
		V: channel.ProtocolMajor, ID: channel.NewID(), CauseID: in.ID,
		Session: in.Session, Node: in.Node, Port: port, Seq: o.seq, Kind: kind,
	}
	if kind == channel.KindData {
		env.Idem = fmt.Sprintf("%s:%s:%s:%d", in.Idem, in.Node, port, o.seq)
		env.Schema = "std/api-response@1"
		env.Payload, _ = json.Marshal(payload)
	}
	// A failed write is the connection going, which the read loop reports.
	_ = o.conn.WriteJSON(env)
}

func (o *rosOut) reply(in channel.Envelope, payload map[string]any) {
	o.emit(in, "response_out", channel.KindData, payload)
}

func (o *rosOut) done(in channel.Envelope) {
	o.emit(in, "response_out", channel.KindDone, nil)
}

func rosFail(format string, a ...any) map[string]any {
	return map[string]any{"ok": false, "error": fmt.Sprintf(format, a...)}
}

// rosFlights is the deliveries one registration is working on, filed under
// what the node will call each when it asks for one to stop: the session and
// the `cause_id` the delivery arrived with (C3, "Cancel").
type rosFlights struct {
	mu sync.Mutex
	n  uint64
	by map[string]map[uint64]context.CancelFunc
}

func (f *rosFlights) add(in channel.Envelope, cancel context.CancelFunc) uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	if in.CauseID == "" {
		return f.n // nothing a cancel could name
	}
	k := in.Session + "\x00" + in.CauseID
	if f.by[k] == nil {
		f.by[k] = map[uint64]context.CancelFunc{}
	}
	f.by[k][f.n] = cancel
	return f.n
}

func (f *rosFlights) done(in channel.Envelope, n uint64) {
	k := in.Session + "\x00" + in.CauseID
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.by[k], n)
	if len(f.by[k]) == 0 {
		delete(f.by, k)
	}
}

func (f *rosFlights) cancel(c channel.Envelope) int {
	if c.CauseID == "" {
		return 0
	}
	k := c.Session + "\x00" + c.CauseID
	f.mu.Lock()
	stop := f.by[k]
	delete(f.by, k)
	f.mu.Unlock()
	for _, cancel := range stop {
		cancel()
	}
	return len(stop)
}

// rosSession keeps one ROS operation registered for as long as its connection
// to the node lasts.
func (h *Host) rosSession(ctx context.Context, op Op) error {
	var headers http.Header
	if h.token != "" {
		headers = http.Header{"Authorization": []string{"Bearer " + h.token}}
	}
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, h.kernelWS, headers)
	if err != nil {
		return err
	}
	defer conn.Close()
	gone := make(chan struct{})
	defer close(gone)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-gone:
		}
	}()

	manifest, err := json.Marshal(rosManifest(h.cfg, op))
	if err != nil {
		return err
	}
	if err := conn.WriteJSON(channel.Envelope{
		V: channel.ProtocolMajor, ID: channel.NewID(), Kind: channel.KindRegister, Payload: manifest,
	}); err != nil {
		return err
	}
	var ack channel.Envelope
	if err := conn.ReadJSON(&ack); err != nil {
		return err
	}
	if ack.Kind == channel.KindError {
		return fmt.Errorf("kernel rejected projection manifest: %s", ack.Payload)
	}

	out := &rosOut{conn: conn}
	calls := rosFlights{by: map[string]map[uint64]context.CancelFunc{}}
	for {
		var env channel.Envelope
		if err := conn.ReadJSON(&env); err != nil {
			return err
		}
		switch env.Kind {
		case channel.KindData:
			// Under the host's context, not this connection's: a goal that is
			// running when the socket to the node drops must still be
			// cancelled on the robot when the host stops, and must not be
			// cancelled merely because a socket blinked.
			callCtx, cancel := context.WithCancel(ctx)
			n := calls.add(env, cancel)
			h.wg.Add(1)
			go func(in channel.Envelope) {
				defer h.wg.Done()
				defer func() {
					calls.done(in, n)
					cancel()
				}()
				h.rosServe(callCtx, op, in, out)
			}(env)
		case channel.KindCancel:
			// The node already drops whatever this chain would have produced.
			// What is left is the robot: a subscription to end, a goal to
			// cancel.
			stopped := calls.cancel(env)
			h.log.Debug("projection: cancel received", "op", op.OpID, "stopped", stopped)
		}
	}
}

// rosRequest is a std/api-request@1 payload, read the way a ROS operation
// needs it.
type rosRequest struct {
	body  json.RawMessage
	query map[string]any
}

// parseROSRequest takes `body` as the message and `query` as the options. A
// payload with no `body` is taken whole as the message, so a hand-written
// graph that sends `{"linear": {"x": 0.2}}` works without its author learning
// the envelope first.
func parseROSRequest(payload json.RawMessage) (rosRequest, error) {
	r := rosRequest{body: json.RawMessage(`{}`)}
	if len(payload) == 0 || string(payload) == "null" {
		return r, nil
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(payload, &doc); err != nil {
		return r, fmt.Errorf("the request is not a JSON object")
	}
	if q, ok := doc["query"]; ok {
		if err := json.Unmarshal(q, &r.query); err != nil {
			return r, fmt.Errorf("`query` must be an object of options")
		}
	}
	if b, ok := doc["body"]; ok {
		r.body = b
		return r, nil
	}
	delete(doc, "query")
	delete(doc, "params")
	delete(doc, "headers")
	r.body, _ = json.Marshal(doc)
	return r, nil
}

// option reads a whole, non-negative number of milliseconds or messages.
func (r rosRequest) option(name string, def int) (int, error) {
	v, ok := r.query[name]
	if !ok || v == nil {
		return def, nil
	}
	var n float64
	switch t := v.(type) {
	case float64:
		n = t
	case string:
		f, err := strconv.ParseFloat(t, 64)
		if err != nil {
			return 0, fmt.Errorf("`%s` must be a number, and it is %q", name, t)
		}
		n = f
	default:
		return 0, fmt.Errorf("`%s` must be a number", name)
	}
	if n < 0 || n != float64(int(n)) || n > 1e9 {
		return 0, fmt.Errorf("`%s` must be a whole number, zero or more, and it is %v", name, v)
	}
	return int(n), nil
}

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

// rosServe answers one delivery.
func (h *Host) rosServe(ctx context.Context, op Op, in channel.Envelope, out *rosOut) {
	if in.Deadline > 0 {
		// The edge's deadline ends the work, not only the waiting: a goal
		// nobody will hear the result of is a robot moving for no one.
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, time.UnixMilli(in.Deadline))
		defer cancel()
	}
	req, err := parseROSRequest(in.Payload)
	if err != nil {
		out.reply(in, rosFail("%v", err))
		return
	}
	switch op.Method {
	case ROSRead:
		h.rosRead(ctx, op, in, req, out)
	case ROSPublish:
		out.reply(in, h.rosPublish(ctx, op, req))
	case ROSCall:
		out.reply(in, h.rosCall(ctx, op, req))
	case ROSGoal:
		h.rosGoal(ctx, op, in, req, out)
	default:
		out.reply(in, rosFail("operation %s does something this node does not know how to do: %s", op.OpID, op.Method))
	}
}

// rosRead turns a topic into a stream: one message by default, `count` of
// them, or all of them until the chain is cancelled.
//
// A read that can produce more than one envelope ends with `done`, so whoever
// is consuming it knows the stream closed and why — the count was reached, the
// topic went silent, the link to the robot was lost — instead of waiting on a
// sensor that stopped.
func (h *Host) rosRead(ctx context.Context, op Op, in channel.Envelope, req rosRequest, out *rosOut) {
	count, err1 := req.option("count", 1)
	throttle, err2 := req.option("throttle_ms", 0)
	defSilence := 0
	if count == 1 {
		defSilence = 5000
	}
	silence, err3 := req.option("timeout_ms", defSilence)
	stream := count != 1
	end := func(payload map[string]any) {
		if payload != nil {
			out.reply(in, payload)
		}
		if stream {
			out.done(in)
		}
	}
	for _, err := range []error{err1, err2, err3} {
		if err != nil {
			end(rosFail("%v", err))
			return
		}
	}
	if op.Mode == ModeDryRun {
		end(map[string]any{"ok": true, "dry_run": true, "request": map[string]any{
			"op": "subscribe", "topic": op.Path, "type": op.Type, "throttle_rate": throttle}})
		return
	}

	c, err := h.ros.get(ctx)
	if err != nil {
		end(rosFail("%v", err))
		return
	}
	sub, err := c.Subscribe(op.Path, op.Type, ms(throttle))
	if err != nil {
		end(rosFail("%v", err))
		return
	}
	defer sub.Close()

	var quiet <-chan time.Time
	var timer *time.Timer
	if silence > 0 {
		timer = time.NewTimer(ms(silence))
		defer timer.Stop()
		quiet = timer.C
	}
	n := 0
	for {
		select {
		case msg, ok := <-sub.C():
			if !ok {
				end(rosFail("the link to the robot's bridge was lost after %d message(s): %v", n, c.Err()))
				return
			}
			n++
			out.reply(in, map[string]any{"ok": true, "body": msg})
			if count > 0 && n >= count {
				end(nil)
				return
			}
			if timer != nil {
				timer.Reset(ms(silence))
			}
		case <-quiet:
			end(rosFail("nothing was published on %s in %s", op.Path, ms(silence)))
			return
		case <-ctx.Done():
			end(nil)
			return
		}
	}
}

// rosCheck is everything that has to hold before an operation that acts says
// anything to the robot.
func rosCheck(op Op, req rosRequest) error {
	if err := op.Usable(KindROS); err != nil {
		return err
	}
	if err := op.Shape.Check(req.body); err != nil {
		return fmt.Errorf("not sent: %v", err)
	}
	return nil
}

func rosDry(frame map[string]any) map[string]any {
	return map[string]any{"ok": true, "dry_run": true, "request": frame}
}

func (h *Host) rosPublish(ctx context.Context, op Op, req rosRequest) map[string]any {
	if err := rosCheck(op, req); err != nil {
		return rosFail("%v", err)
	}
	if op.Mode == ModeDryRun {
		return rosDry(map[string]any{"op": "publish", "topic": op.Path, "type": op.Type, "msg": req.body})
	}
	c, err := h.ros.get(ctx)
	if err != nil {
		return rosFail("%v", err)
	}
	if err := c.Publish(op.Path, op.Type, req.body); err != nil {
		return rosFail("%v", err)
	}
	// `sent`, not `delivered`: that is all a bridge lets anyone know.
	return map[string]any{"ok": true, "body": map[string]any{"sent": true, "topic": op.Path, "type": op.Type}}
}

func (h *Host) rosCall(ctx context.Context, op Op, req rosRequest) map[string]any {
	if err := rosCheck(op, req); err != nil {
		return rosFail("%v", err)
	}
	if op.Mode == ModeDryRun {
		return rosDry(map[string]any{"op": "call_service", "service": op.Path, "type": op.Type, "args": req.body})
	}
	c, err := h.ros.get(ctx)
	if err != nil {
		return rosFail("%v", err)
	}
	values, err := c.CallService(ctx, op.Path, op.Type, req.body)
	if err != nil {
		return rosFail("%v", err)
	}
	if len(values) == 0 {
		values = json.RawMessage(`{}`)
	}
	return map[string]any{"ok": true, "body": values}
}

// rosGoal sends a goal and stays with it until the robot says how it ended.
//
// `ok` is whether the goal succeeded, and only that. A goal that was cancelled
// or aborted is a completed exchange with the robot and still not what was
// asked for, so it is ok:false with the status the action server gave.
func (h *Host) rosGoal(ctx context.Context, op Op, in channel.Envelope, req rosRequest, out *rosOut) {
	every, err := req.option("feedback_ms", 0)
	stream := err == nil && every > 0
	end := func(payload map[string]any) {
		out.reply(in, payload)
		if stream {
			out.done(in)
		}
	}
	if err != nil {
		end(rosFail("%v", err))
		return
	}
	if err := rosCheck(op, req); err != nil {
		end(rosFail("%v", err))
		return
	}
	if op.Mode == ModeDryRun {
		end(rosDry(map[string]any{"op": "send_action_goal", "action": op.Path,
			"action_type": op.Type, "args": req.body, "feedback": stream}))
		return
	}
	c, err := h.ros.get(ctx)
	if err != nil {
		end(rosFail("%v", err))
		return
	}

	// Feedback arrives on the bridge connection's read loop, as fast as the
	// action server sends it — sixty times a second from turtlesim. It is
	// never allowed to hold that loop up: the newest is kept, and a goroutine
	// passes it on no more often than was asked.
	var feedback func(json.RawMessage)
	stop := make(chan struct{})
	var relay sync.WaitGroup
	if stream {
		latest := make(chan json.RawMessage, 1)
		feedback = func(v json.RawMessage) {
			for {
				select {
				case latest <- v:
					return
				default:
				}
				select {
				case <-latest:
				default:
				}
			}
		}
		relay.Add(1)
		go func() {
			defer relay.Done()
			var last time.Time
			for {
				select {
				case <-stop:
					return
				case v := <-latest:
					if wait := ms(every) - time.Since(last); !last.IsZero() && wait > 0 {
						select {
						case <-stop:
							return
						case <-time.After(wait):
						}
						select {
						case v = <-latest:
						default:
						}
					}
					last = time.Now()
					out.emit(in, "feedback_out", channel.KindData, map[string]any{
						"ok": true, "body": map[string]any{"status": "executing", "feedback": v}})
				}
			}
		}()
	}

	res, err := c.SendGoal(ctx, op.Path, op.Type, req.body, feedback)
	close(stop)
	relay.Wait() // nothing is reported as feedback after the result
	if err != nil {
		end(rosFail("%v", err))
		return
	}
	end(goalVerdict(res))
}

// goalVerdict is what a goal's ending becomes as a std/api-response@1.
func goalVerdict(res *rosbridge.GoalResult) map[string]any {
	status := rosbridge.GoalStatusName(res.Status)
	values := res.Values
	if len(values) == 0 {
		values = json.RawMessage(`{}`)
	}
	payload := map[string]any{
		"ok":   res.Status == rosbridge.GoalSucceeded,
		"body": map[string]any{"status": status, "result": values},
	}
	if res.Status != rosbridge.GoalSucceeded {
		payload["error"] = "the goal ended " + status
		if res.Canceled {
			payload["error"] = "the goal was cancelled on the robot, and ended " + status
		}
	}
	return payload
}
