package projection

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"

	"aura/kernel/internal/registry"
	"aura/kernel/internal/rosbridge"
	"aura/kernel/internal/rosbridge/rosfake"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func turtleConfig(t *testing.T, req ROSRequest) (*Config, *rosfake.Turtle) {
	t.Helper()
	tu := rosfake.NewTurtle()
	t.Cleanup(tu.Close)
	req.URL = tu.URL
	if req.Name == "" {
		req.Name = "turtle"
	}
	cfg, err := IntrospectROS(context.Background(), req, quiet())
	if err != nil {
		t.Fatalf("introspect: %v", err)
	}
	return cfg, tu
}

func TestGlobMatchesAcrossSlashes(t *testing.T) {
	for _, tc := range []struct {
		p, n string
		want bool
	}{
		{"/turtle1/*", "/turtle1/pose", true},
		{"/turtle1/*", "/turtle1/a/b", true},
		{"*/pose", "/turtle1/pose", true},
		{"/turtle1/pose", "/turtle1/pose", true},
		{"/turtle1/*", "/turtle2/pose", false},
		{"/a*b*c", "/aXbYc", true},
		{"/a*b*c", "/aXbY", false},
	} {
		if got := glob(tc.p, tc.n); got != tc.want {
			t.Errorf("glob(%q, %q) = %v", tc.p, tc.n, got)
		}
	}
}

func TestPlumbingIsLeftOutUnlessNamed(t *testing.T) {
	r := ROSRequest{}
	for _, n := range []string{"/parameter_events", "/rosout", "/turtlesim/set_parameters",
		"/turtlesim/get_type_description", "/rosapi/topics", "/client_count"} {
		if r.keep(n) {
			t.Errorf("%s kept by default", n)
		}
	}
	if !r.keep("/turtle1/pose") || !r.keep("/arm/set_speed") {
		t.Error("a robot's own name was left out")
	}
	if !(ROSRequest{Only: []string{"/turtlesim/*"}}).keep("/turtlesim/set_parameters") {
		t.Error("plumbing named by --only was still left out")
	}
}

func TestOnlyNarrowsTheProjection(t *testing.T) {
	cfg, _ := turtleConfig(t, ROSRequest{Only: []string{"/turtle1/pose"}})
	if len(cfg.Ops) != 1 || cfg.Ops[0].Path != "/turtle1/pose" || cfg.Ops[0].Method != ROSRead {
		t.Fatalf("ops = %+v", cfg.Ops)
	}
}

func TestAnAddressThatIsNotABridgeIsRefusedBeforeDialling(t *testing.T) {
	for _, u := range []string{"http://robot:9090", "robot:9090", "ws://"} {
		if _, err := IntrospectROS(context.Background(), ROSRequest{URL: u}, quiet()); err == nil {
			t.Errorf("%s was accepted", u)
		}
	}
	_, err := IntrospectROS(context.Background(), ROSRequest{URL: "ws://robot:9090",
		Headers: map[string]string{"Authorization": "${secret:robot}"}}, quiet())
	if err == nil || !strings.Contains(err.Error(), "secret") {
		t.Errorf("a stored secret in a header: err = %v", err)
	}
}

func TestEveryOperationProjectsToAValidManifestOfTheRightType(t *testing.T) {
	cfg, _ := turtleConfig(t, ROSRequest{ActionTypes: map[string]string{
		"/turtle1/rotate_absolute": "turtlesim/action/RotateAbsolute"}})
	for _, op := range cfg.Ops {
		m := rosManifest(*cfg, op)
		if err := m.Validate(); err != nil {
			t.Errorf("%s: %v", op.OpID, err)
		}
		wantMotor := op.Method != ROSRead
		if (m.Type == "motor") != wantMotor || op.Write != wantMotor {
			t.Errorf("%s registers as %s (write=%v)", op.OpID, m.Type, op.Write)
		}
		if !strings.Contains(m.Capability, ".ros.turtle."+rosVerb(op.Method)+".") {
			t.Errorf("%s capability %s does not carry its verb", op.OpID, m.Capability)
		}
		if op.Method == ROSGoal && len(m.Ports.Egress) != 2 {
			t.Errorf("a goal has no feedback port: %+v", m.Ports.Egress)
		}
	}
	twist := opByID(cfg, "publish-turtle1-cmd-vel")
	if twist == nil || !strings.Contains(rosManifest(*cfg, *twist).Description, "{linear: {x, y, z: double}") {
		t.Errorf("the description does not tell a planner what to send: %+v", twist)
	}
}

func TestAnActingOperationWithoutAShapeCannotBeTurnedOn(t *testing.T) {
	cfg, _ := turtleConfig(t, ROSRequest{})
	goal := opByID(cfg, "goal-turtle1-rotate-absolute")
	if err := goal.Usable(KindROS); err == nil || !strings.Contains(err.Error(), "--action") {
		t.Errorf("a goal with no type: %v", err)
	}
	pub := *opByID(cfg, "publish-turtle1-cmd-vel")
	if err := pub.Usable(KindROS); err != nil {
		t.Errorf("a described publish: %v", err)
	}
	pub.Shape = nil
	if err := pub.Usable(KindROS); err == nil {
		t.Error("a publish whose type the robot would not describe was usable")
	}
	if err := (Op{Write: true}).Usable(""); err != nil {
		t.Errorf("an OpenAPI write is not this rule's business: %v", err)
	}
}

func TestKeepModesCarriesChoicesOnlyForTheSameThing(t *testing.T) {
	prev, _ := turtleConfig(t, ROSRequest{})
	opByID(prev, "publish-turtle1-cmd-vel").Mode = ModeLive
	opByID(prev, "call-reset").Mode = ModeDryRun
	opByID(prev, "read-turtle1-pose").Mode = ModeDisabled

	next, _ := turtleConfig(t, ROSRequest{})
	opByID(next, "call-reset").Type = "std_srvs/srv/Other" // the robot changed it
	next.KeepModes(prev)
	if opByID(next, "publish-turtle1-cmd-vel").Mode != ModeLive {
		t.Error("a choice for an unchanged operation was lost")
	}
	if opByID(next, "read-turtle1-pose").Mode != ModeDisabled {
		t.Error("turning a read off did not survive")
	}
	if opByID(next, "call-reset").Mode != ModeDisabled {
		t.Error("a service whose type changed kept its old mode")
	}
}

func TestParseROSRequestTakesBodyOrTheWholePayload(t *testing.T) {
	r, err := parseROSRequest(json.RawMessage(`{"body": {"x": 1}, "query": {"count": 3}}`))
	if err != nil || string(r.body) != `{"x": 1}` {
		t.Fatalf("body: %s %v", r.body, err)
	}
	if n, _ := r.option("count", 1); n != 3 {
		t.Errorf("count = %d", n)
	}
	r, _ = parseROSRequest(json.RawMessage(`{"linear": {"x": 0.2}}`))
	if !strings.Contains(string(r.body), "linear") {
		t.Errorf("a bare message was not taken whole: %s", r.body)
	}
	for _, bad := range []string{`{"query": {"count": -1}}`, `{"query": {"count": 1.5}}`, `{"query": {"count": "x"}}`} {
		r, _ := parseROSRequest(json.RawMessage(bad))
		if _, err := r.option("count", 1); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	if _, err := parseROSRequest(json.RawMessage(`[1]`)); err == nil {
		t.Error("a list was accepted as a request")
	}
}

func TestAManifestsDryRunIsVisible(t *testing.T) {
	cfg, _ := turtleConfig(t, ROSRequest{})
	op := *opByID(cfg, "publish-turtle1-cmd-vel")
	op.Mode = ModeDryRun
	var m registry.Manifest = rosManifest(*cfg, op)
	if !strings.Contains(m.Description, "DRY-RUN") {
		t.Errorf("description: %s", m.Description)
	}
}

// The bridge marks a cancelled goal `result: true`. Taken at its word, a goal
// the robot gave up on would be reported as done.
func TestOnlyASucceededGoalIsOK(t *testing.T) {
	for _, tc := range []struct {
		status   int
		canceled bool
		ok       bool
		says     string
	}{
		{rosbridge.GoalSucceeded, false, true, ""},
		{rosbridge.GoalCanceled, true, false, "cancelled on the robot"},
		{rosbridge.GoalCanceled, false, false, "ended canceled"},
		{rosbridge.GoalAborted, false, false, "ended aborted"},
	} {
		v := goalVerdict(&rosbridge.GoalResult{Status: tc.status, Canceled: tc.canceled})
		if v["ok"] != tc.ok {
			t.Errorf("status %d: ok = %v", tc.status, v["ok"])
		}
		if msg, _ := v["error"].(string); !strings.Contains(msg, tc.says) {
			t.Errorf("status %d: error %q, want %q", tc.status, msg, tc.says)
		}
	}
}
