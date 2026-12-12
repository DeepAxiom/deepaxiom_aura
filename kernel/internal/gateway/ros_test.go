package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"aura/kernel/internal/channel"
	"aura/kernel/internal/executor"
	"aura/kernel/internal/identity"
	"aura/kernel/internal/ledger"
	"aura/kernel/internal/projection"
	"aura/kernel/internal/registry"
	"aura/kernel/internal/rosbridge/rosfake"
	"aura/kernel/internal/signing"
	"aura/kernel/internal/store"
)

// A robot behind a node, end to end: the real gateway, executor, default
// policy and ledger, a ROS projection connected over HTTP the way `aura
// connect --ros` does it, and a stand-in rosbridge with turtlesim's graph on
// it. The claim under test is the one the whole projection exists for —
// nothing reaches the robot that the node did not authorize, and what the
// robot is told is what the type allows.

type rosNode struct {
	g      *Gateway
	srv    *httptest.Server
	turtle *rosfake.Turtle
}

func newROSNode(t *testing.T) *rosNode {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	keys, err := signing.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatalf("keys: %v", err)
	}
	ldg, err := ledger.Open(st, "node-ros-test", keys)
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	reg := registry.New()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	g := &Gateway{
		Node: &identity.Node{ID: "node-ros-test", Mode: identity.ModeLocal},
		Reg:  reg, St: st, Ldg: ldg,
		Mgr: executor.NewManager(reg, st, string(identity.ModeLocal),
			executor.DefaultPolicy(), ldg, log),
		Adm: NewAdmission(0),
		Log: log,
	}
	srv := httptest.NewServer(g.Handler())
	t.Cleanup(srv.Close)
	g.Proj = projection.NewManager(strings.Replace(srv.URL, "http", "ws", 1)+"/ws/skill", log)

	turtle := rosfake.NewTurtle()
	t.Cleanup(turtle.Close)
	return &rosNode{g: g, srv: srv, turtle: turtle}
}

func (n *rosNode) post(t *testing.T, path string, body any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	resp, err := http.Post(n.srv.URL+path, "application/json", strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (n *rosNode) connect(t *testing.T, extra map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{"kind": "ros", "name": "turtle", "base_url": n.turtle.URL}
	for k, v := range extra {
		body[k] = v
	}
	code, out := n.post(t, "/v1/projections", body)
	if code != http.StatusCreated {
		t.Fatalf("connect: %d %v", code, out)
	}
	return out
}

func (n *rosNode) promote(t *testing.T, op, mode string) (int, map[string]any) {
	t.Helper()
	return n.post(t, "/v1/projections/turtle/promote", map[string]string{"op": op, "mode": mode})
}

// waitFor waits until a capability is registered (or, with want false, is not).
func (n *rosNode) waitFor(t *testing.T, capability string, want bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		has := false
		for _, m := range n.g.Reg.Catalog() {
			if m.Capability == capability {
				has = true
			}
		}
		if has == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("capability %s registered=%v, wanted %v", capability, !want, want)
}

// rosClient is a client session on a one-node graph in front of one capability.
type rosClient struct {
	conn *websocket.Conn
	seq  uint64
}

func (n *rosNode) session(t *testing.T, capability string, feedback bool) *rosClient {
	t.Helper()
	id := fmt.Sprintf("g-%d", time.Now().UnixNano())
	edges := []map[string]any{
		{"from": "client.req", "to": "r.request_in"},
		{"from": "r.response_out", "to": "client.res"},
	}
	if feedback {
		edges = append(edges, map[string]any{"from": "r.feedback_out", "to": "client.fb"})
	}
	code, out := n.post(t, "/v1/graphs", map[string]any{
		"ir": "1", "graph_id": id, "origin": map[string]string{"kind": "declared"},
		"nodes": []map[string]any{{"ref": "r", "resolve": capability}},
		"edges": edges,
	})
	if code != http.StatusCreated {
		t.Fatalf("graph: %d %v", code, out)
	}
	conn, _, err := websocket.DefaultDialer.Dial(strings.Replace(n.srv.URL, "http", "ws", 1)+"/v1/stream?graph="+id, nil)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	var hello channel.Envelope
	if err := conn.ReadJSON(&hello); err != nil {
		t.Fatalf("hello: %v", err)
	}
	return &rosClient{conn: conn}
}

func (c *rosClient) send(t *testing.T, payload any) string {
	t.Helper()
	c.seq++
	raw, _ := json.Marshal(payload)
	env := channel.Envelope{
		V: channel.ProtocolMajor, ID: channel.NewID(), Node: "client", Port: "req", Seq: c.seq,
		Idem:   fmt.Sprintf("ros-test-%d-%d", time.Now().UnixNano(), c.seq),
		Schema: "std/api-request@1", Kind: channel.KindData, Payload: raw,
	}
	if err := c.conn.WriteJSON(env); err != nil {
		t.Fatalf("send: %v", err)
	}
	return env.ID
}

func (c *rosClient) next(t *testing.T) channel.Envelope {
	t.Helper()
	var env channel.Envelope
	if err := c.conn.ReadJSON(&env); err != nil {
		t.Fatalf("read: %v", err)
	}
	return env
}

// until reads until an envelope of one of the kinds arrives on any port, and
// fails if a result shows up first when that is not allowed.
func (c *rosClient) until(t *testing.T, kinds ...string) channel.Envelope {
	t.Helper()
	for {
		env := c.next(t)
		for _, k := range kinds {
			if env.Kind == k {
				return env
			}
		}
	}
}

func (c *rosClient) answer(t *testing.T, gate channel.Envelope, approve bool) {
	t.Helper()
	raw, _ := json.Marshal(map[string]bool{"approve": approve})
	if err := c.conn.WriteJSON(channel.Envelope{
		V: channel.ProtocolMajor, ID: channel.NewID(), CauseID: gate.ID,
		Kind: channel.KindConfirmResponse, Payload: raw,
	}); err != nil {
		t.Fatalf("answer: %v", err)
	}
}

type rosResult struct {
	OK     bool            `json:"ok"`
	Body   json.RawMessage `json:"body"`
	Error  string          `json:"error"`
	DryRun bool            `json:"dry_run"`
}

func result(t *testing.T, env channel.Envelope) rosResult {
	t.Helper()
	var r rosResult
	if err := json.Unmarshal(env.Payload, &r); err != nil {
		t.Fatalf("result payload: %s", env.Payload)
	}
	return r
}

func opsByID(out map[string]any) map[string]map[string]any {
	m := map[string]map[string]any{}
	ops, _ := out["ops"].([]any)
	for _, o := range ops {
		op, _ := o.(map[string]any)
		m[fmt.Sprint(op["op_id"])] = op
	}
	return m
}

func ledgerCapabilities(t *testing.T, st *store.Store) []string {
	t.Helper()
	raw, err := st.LedgerEntries(1, 0)
	if err != nil {
		t.Fatalf("ledger: %v", err)
	}
	var out []string
	for _, r := range raw {
		var e ledger.Entry
		if err := json.Unmarshal(r, &e); err != nil {
			t.Fatalf("entry: %v", err)
		}
		out = append(out, e.Capability)
	}
	return out
}

const (
	capPose   = "sensorial.ros.turtle.read.turtle1_pose"
	capCmdVel = "motor.ros.turtle.publish.turtle1_cmd_vel"
	capRotate = "motor.ros.turtle.goal.turtle1_rotate_absolute"
	capTele   = "motor.ros.turtle.call.turtle1_teleport_absolute"
)

func TestROSARobotBecomesOperationsThatReadLiveAndActOff(t *testing.T) {
	n := newROSNode(t)
	ops := opsByID(n.connect(t, nil))

	want := map[string]struct{ method, mode string }{
		"read-turtle1-pose":              {projection.ROSRead, projection.ModeLive},
		"read-turtle1-cmd-vel":           {projection.ROSRead, projection.ModeLive},
		"publish-turtle1-cmd-vel":        {projection.ROSPublish, projection.ModeDisabled},
		"call-turtle1-teleport-absolute": {projection.ROSCall, projection.ModeDisabled},
		"call-reset":                     {projection.ROSCall, projection.ModeDisabled},
		"goal-turtle1-rotate-absolute":   {projection.ROSGoal, projection.ModeDisabled},
	}
	for id, w := range want {
		op, ok := ops[id]
		if !ok {
			t.Errorf("no operation %s; have %v", id, keysOf(ops))
			continue
		}
		if op["method"] != w.method || op["mode"] != w.mode {
			t.Errorf("%s = %v %v, want %s %s", id, op["method"], op["mode"], w.method, w.mode)
		}
	}
	// A topic nobody on the robot listens to is not one it can be told
	// anything on, and the bridge's own topics are not the robot's.
	for id := range ops {
		if id == "publish-turtle1-pose" || strings.Contains(id, "client-count") || strings.Contains(id, "rosapi") {
			t.Errorf("%s should not have been projected", id)
		}
	}
	// The action's type was not asked for, because asking can bring rosapi
	// down; until it is named the goal cannot be turned on.
	if typ := ops["goal-turtle1-rotate-absolute"]["type"]; typ != nil && typ != "" {
		t.Errorf("the action's type was filled in without asking: %v", typ)
	}
	if len(n.turtle.Frames("call_service")) == 0 {
		t.Fatal("the robot was never asked anything")
	}
	for _, f := range n.turtle.Frames("call_service") {
		if f["service"] == "/rosapi/action_type" {
			t.Error("rosapi was asked for an action's type without the operator saying so")
		}
	}
	// Connecting changed nothing on the robot.
	if len(n.turtle.Frames("publish"))+len(n.turtle.Frames("send_action_goal")) != 0 {
		t.Error("connecting a robot acted on it")
	}

	n.waitFor(t, capPose, true)
	for _, m := range n.g.Reg.Catalog() {
		if strings.HasPrefix(m.Capability, "motor.") {
			t.Errorf("%s registered while it is off", m.Capability)
		}
	}
}

func TestROSAReadIsAnUngatedStreamOfTheTopic(t *testing.T) {
	n := newROSNode(t)
	n.connect(t, nil)
	n.waitFor(t, capPose, true)

	c := n.session(t, capPose, false)
	c.send(t, map[string]any{"query": map[string]any{"count": 2}})
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
				n.turtle.EmitPose()
			}
		}
	}()
	got := 0
	for {
		env := c.next(t)
		switch env.Kind {
		case channel.KindConfirmRequest:
			t.Fatal("reading a sensor raised a gate")
		case channel.KindData:
			r := result(t, env)
			if !r.OK || !strings.Contains(string(r.Body), `"theta"`) {
				t.Fatalf("a pose read came back %s", env.Payload)
			}
			got++
		case channel.KindDone:
			if got != 2 {
				t.Fatalf("the stream closed after %d messages, want 2", got)
			}
			// The subscription is let go once the read is over.
			deadline := time.Now().Add(3 * time.Second)
			for n.turtle.Subscribers("/turtle1/pose") > 0 && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if s := n.turtle.Subscribers("/turtle1/pose"); s != 0 {
				t.Errorf("%d subscription(s) left open on the robot after the read", s)
			}
			return
		}
	}
}

func TestROSAPublishReachesTheRobotOnlyAfterApprovalAndIsSealed(t *testing.T) {
	n := newROSNode(t)
	n.connect(t, nil)
	if code, out := n.promote(t, "publish-turtle1-cmd-vel", projection.ModeLive); code != http.StatusOK {
		t.Fatalf("promote: %d %v", code, out)
	}
	n.waitFor(t, capCmdVel, true)

	c := n.session(t, capCmdVel, false)
	c.send(t, map[string]any{"body": map[string]any{"linear": map[string]any{"x": 0.5}}})
	gate := c.until(t, channel.KindConfirmRequest, channel.KindData)
	if gate.Kind != channel.KindConfirmRequest {
		t.Fatalf("a result arrived with no approval: %s", gate.Payload)
	}
	time.Sleep(100 * time.Millisecond)
	if p := n.turtle.Published("/turtle1/cmd_vel"); len(p) != 0 {
		t.Fatalf("the robot was told to move before anyone approved: %s", p)
	}

	c.answer(t, gate, true)
	r := result(t, c.until(t, channel.KindData))
	if !r.OK || !strings.Contains(string(r.Body), `"sent":true`) {
		t.Fatalf("publish result: %+v %s", r, r.Body)
	}
	p := n.turtle.Published("/turtle1/cmd_vel")
	if len(p) != 1 || !strings.Contains(string(p[0]), `"x":0.5`) {
		t.Fatalf("the robot got %s, want the one approved message", p)
	}
	if caps := ledgerCapabilities(t, n.g.St); len(caps) != 1 || caps[0] != capCmdVel {
		t.Fatalf("ledger = %v, want the one effect, sealed under %s", caps, capCmdVel)
	}
}

func TestROSADeniedPublishNeverReachesTheRobot(t *testing.T) {
	n := newROSNode(t)
	n.connect(t, nil)
	n.promote(t, "publish-turtle1-cmd-vel", projection.ModeLive)
	n.waitFor(t, capCmdVel, true)

	c := n.session(t, capCmdVel, false)
	c.send(t, map[string]any{"body": map[string]any{"linear": map[string]any{"x": 2.0}}})
	gate := c.until(t, channel.KindConfirmRequest)
	c.answer(t, gate, false)
	time.Sleep(400 * time.Millisecond)
	if p := n.turtle.Published("/turtle1/cmd_vel"); len(p) != 0 {
		t.Fatalf("a denied message reached the robot: %s", p)
	}
}

func TestROSAMessageThatDoesNotFitItsTypeIsNotSentAndSaysWhy(t *testing.T) {
	n := newROSNode(t)
	n.connect(t, nil)
	n.promote(t, "publish-turtle1-cmd-vel", projection.ModeLive)
	n.waitFor(t, capCmdVel, true)

	c := n.session(t, capCmdVel, false)
	for _, tc := range []struct {
		msg  any
		says string
	}{
		{map[string]any{"linear": map[string]any{"x": "fast"}}, "linear.x"},
		{map[string]any{"speed": 3}, `no field "speed"`},
	} {
		c.send(t, map[string]any{"body": tc.msg})
		c.answer(t, c.until(t, channel.KindConfirmRequest), true)
		r := result(t, c.until(t, channel.KindData))
		if r.OK || !strings.Contains(r.Error, "not sent") || !strings.Contains(r.Error, tc.says) {
			t.Errorf("%v: result %+v, want a refusal naming %q", tc.msg, r, tc.says)
		}
	}
	if p := n.turtle.Published("/turtle1/cmd_vel"); len(p) != 0 {
		t.Fatalf("a message the bridge would have dropped silently was sent: %s", p)
	}
}

func TestROSAServiceCallAnswersWithTheRobotsResponse(t *testing.T) {
	n := newROSNode(t)
	n.connect(t, nil)
	n.promote(t, "call-turtle1-teleport-absolute", projection.ModeLive)
	n.waitFor(t, capTele, true)

	c := n.session(t, capTele, false)
	c.send(t, map[string]any{"body": map[string]any{"x": 2.0, "y": 3.0, "theta": 0.0}})
	c.answer(t, c.until(t, channel.KindConfirmRequest), true)
	if r := result(t, c.until(t, channel.KindData)); !r.OK {
		t.Fatalf("teleport: %+v", r)
	}
	if x, y, _ := n.turtle.Pose(); x != 2 || y != 3 {
		t.Fatalf("the turtle is at (%v, %v), want (2, 3)", x, y)
	}
}

func TestROSAGoalNeedsItsTypeNamedAndTheOperatorsChoicesSurviveAReconnect(t *testing.T) {
	n := newROSNode(t)
	n.connect(t, nil)
	n.promote(t, "publish-turtle1-cmd-vel", projection.ModeLive)

	code, out := n.promote(t, "goal-turtle1-rotate-absolute", projection.ModeLive)
	if code != http.StatusConflict || !strings.Contains(fmt.Sprint(out["error"]), "--action") {
		t.Fatalf("turning on a goal of unknown type: %d %v, want 409 naming --action", code, out)
	}

	ops := opsByID(n.connect(t, map[string]any{
		"action_types": map[string]string{"/turtle1/rotate_absolute": "turtlesim/action/RotateAbsolute"},
	}))
	if ops["publish-turtle1-cmd-vel"]["mode"] != projection.ModeLive {
		t.Error("connecting the robot again turned off what the operator had turned on")
	}
	if ops["goal-turtle1-rotate-absolute"]["mode"] != projection.ModeDisabled {
		t.Error("connecting the robot again turned on something new")
	}
	if code, out := n.promote(t, "goal-turtle1-rotate-absolute", projection.ModeLive); code != http.StatusOK {
		t.Fatalf("turning on a goal whose type is named: %d %v", code, out)
	}
}

func TestROSAGoalReportsFeedbackAndHowItEnded(t *testing.T) {
	n := newROSNode(t)
	n.connect(t, map[string]any{
		"action_types": map[string]string{"/turtle1/rotate_absolute": "turtlesim/action/RotateAbsolute"}})
	n.promote(t, "goal-turtle1-rotate-absolute", projection.ModeLive)
	n.waitFor(t, capRotate, true)

	c := n.session(t, capRotate, true)
	c.send(t, map[string]any{"body": map[string]any{"theta": 1.0}, "query": map[string]any{"feedback_ms": 1}})
	c.answer(t, c.until(t, channel.KindConfirmRequest), true)
	feedback := 0
	var final rosResult
	for {
		env := c.next(t)
		if env.Kind == channel.KindData && env.Port == "fb" {
			if final.Body != nil {
				t.Fatal("feedback arrived after the result")
			}
			feedback++
		}
		if env.Kind == channel.KindData && env.Port == "res" {
			final = result(t, env)
		}
		if env.Kind == channel.KindDone && env.Port == "res" {
			break
		}
	}
	if !final.OK || !strings.Contains(string(final.Body), `"status":"succeeded"`) {
		t.Fatalf("goal result %+v %s", final, final.Body)
	}
	if feedback == 0 {
		t.Error("no feedback reached the client")
	}
	if _, _, theta := n.turtle.Pose(); theta != 1.0 {
		t.Errorf("the turtle faces %v, want 1.0", theta)
	}
}

func TestROSCancellingTheChainCancelsTheGoalOnTheRobot(t *testing.T) {
	n := newROSNode(t)
	n.turtle.SlowRotation(50 * time.Millisecond)
	n.connect(t, map[string]any{
		"action_types": map[string]string{"/turtle1/rotate_absolute": "turtlesim/action/RotateAbsolute"}})
	n.promote(t, "goal-turtle1-rotate-absolute", projection.ModeLive)
	n.waitFor(t, capRotate, true)

	c := n.session(t, capRotate, false)
	root := c.send(t, map[string]any{"body": map[string]any{"theta": 3.0}})
	c.answer(t, c.until(t, channel.KindConfirmRequest), true)

	deadline := time.Now().Add(5 * time.Second)
	for len(n.turtle.Frames("send_action_goal")) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if err := c.conn.WriteJSON(channel.Envelope{
		V: channel.ProtocolMajor, ID: channel.NewID(), CauseID: root, Kind: channel.KindCancel,
	}); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for len(n.turtle.Finished()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if f := n.turtle.Finished(); len(f) != 1 || f[0] != "canceled" {
		t.Fatalf("the goal ended %v on the robot, want canceled", f)
	}
	if _, _, theta := n.turtle.Pose(); theta > 2.5 {
		t.Errorf("the turtle turned to %v; the cancel did not stop it", theta)
	}
}

func TestROSDryRunSaysWhatWouldBeSentAndSendsNothing(t *testing.T) {
	n := newROSNode(t)
	n.connect(t, nil)
	n.promote(t, "publish-turtle1-cmd-vel", projection.ModeDryRun)
	n.waitFor(t, capCmdVel, true)

	c := n.session(t, capCmdVel, false)
	c.send(t, map[string]any{"body": map[string]any{"angular": map[string]any{"z": 1.0}}})
	c.answer(t, c.until(t, channel.KindConfirmRequest), true)
	r := result(t, c.until(t, channel.KindData))
	if !r.OK || !r.DryRun {
		t.Fatalf("dry run: %+v", r)
	}
	time.Sleep(100 * time.Millisecond)
	if len(n.turtle.Frames("publish"))+len(n.turtle.Frames("advertise")) != 0 {
		t.Fatal("a dry run talked to the robot")
	}
}

func TestROSANodeWithoutRosapiCannotConnectAndSaysWhatIsMissing(t *testing.T) {
	n := newROSNode(t)
	n.turtle.NoRosapi()
	code, out := n.post(t, "/v1/projections", map[string]any{
		"kind": "ros", "name": "turtle", "base_url": n.turtle.URL})
	if code != 422 || !strings.Contains(fmt.Sprint(out["error"]), "rosapi") {
		t.Fatalf("connect without rosapi: %d %v", code, out)
	}
}

func keysOf(m map[string]map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
