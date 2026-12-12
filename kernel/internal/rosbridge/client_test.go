package rosbridge_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"aura/kernel/internal/rosbridge"
	"aura/kernel/internal/rosbridge/rosfake"
)

func dial(t *testing.T, url string, o rosbridge.Options) *rosbridge.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := rosbridge.Dial(ctx, url, o)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestTheGraphIsReadAndActionTypesAreNotAskedFor(t *testing.T) {
	tu := rosfake.NewTurtle()
	defer tu.Close()
	c := dial(t, tu.URL, rosbridge.Options{})
	g, err := c.Graph(context.Background(), rosbridge.GraphOptions{})
	if err != nil {
		t.Fatalf("graph: %v", err)
	}
	if g.Distro != "jazzy" || len(g.Topics) != 4 || len(g.Services) < 3 || len(g.Actions) != 1 {
		t.Fatalf("graph = %+v", g)
	}
	for _, f := range tu.Frames("call_service") {
		if f["service"] == "/rosapi/action_type" {
			t.Fatal("an action's type was asked for by default")
		}
	}
}

func TestAskingForActionTypesOnARobotWhereThatKillsRosapiSaysSo(t *testing.T) {
	tu := rosfake.NewTurtle()
	defer tu.Close()
	tu.ActionTypeKillsRosapi()
	c := dial(t, tu.URL, rosbridge.Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := c.Graph(ctx, rosbridge.GraphOptions{AskActionTypes: true})
	if err == nil || !strings.Contains(err.Error(), "restart it") {
		t.Fatalf("err = %v, want one telling the operator rosapi may need a restart", err)
	}
}

func TestKeepNarrowsWhatIsLookedInto(t *testing.T) {
	tu := rosfake.NewTurtle()
	defer tu.Close()
	c := dial(t, tu.URL, rosbridge.Options{})
	g, err := c.Graph(context.Background(), rosbridge.GraphOptions{
		Keep: func(n string) bool { return strings.HasPrefix(n, "/turtle1/") }})
	if err != nil {
		t.Fatalf("graph: %v", err)
	}
	for _, tp := range g.Topics {
		if !strings.HasPrefix(tp.Name, "/turtle1/") {
			t.Errorf("topic %s was kept", tp.Name)
		}
	}
	for _, f := range tu.Frames("call_service") {
		if args, _ := f["args"].(map[string]any); args != nil && args["topic"] == "/client_count" {
			t.Error("a topic that was left out was still asked about")
		}
	}
}

func TestAServiceRefusalIsARefusedErrorWithTheBridgesWords(t *testing.T) {
	tu := rosfake.NewTurtle()
	defer tu.Close()
	c := dial(t, tu.URL, rosbridge.Options{})
	_, err := c.CallService(context.Background(), "/no/such", "std_srvs/srv/Empty", nil)
	var r *rosbridge.RefusedError
	if !errors.As(err, &r) || !strings.Contains(r.Reason, "does not exist") {
		t.Fatalf("err = %v", err)
	}
}

func TestAServiceCallTellsTheBridgeHowLongAnyoneWillWait(t *testing.T) {
	tu := rosfake.NewTurtle()
	defer tu.Close()
	c := dial(t, tu.URL, rosbridge.Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := c.CallService(ctx, "/reset", "std_srvs/srv/Empty", nil); err != nil {
		t.Fatalf("call: %v", err)
	}
	f := tu.Frames("call_service")
	if to, _ := f[len(f)-1]["timeout"].(float64); to <= 0 || to > 3 {
		t.Errorf("timeout sent = %v, want the seconds left on the context", f[len(f)-1]["timeout"])
	}
}

func TestPublishAdvertisesOnceThenPublishes(t *testing.T) {
	tu := rosfake.NewTurtle()
	defer tu.Close()
	c := dial(t, tu.URL, rosbridge.Options{})
	for i := 0; i < 3; i++ {
		if err := c.Publish("/turtle1/cmd_vel", "geometry_msgs/msg/Twist", json.RawMessage(`{"linear":{"x":1}}`)); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(tu.Published("/turtle1/cmd_vel")) < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := len(tu.Frames("advertise")); n != 1 {
		t.Errorf("advertised %d times, want once", n)
	}
	if n := len(tu.Published("/turtle1/cmd_vel")); n != 3 {
		t.Errorf("published %d, want 3", n)
	}
}

func TestASlowReaderLosesItsOldestMessagesAndNothingElseWaits(t *testing.T) {
	tu := rosfake.NewTurtle()
	defer tu.Close()
	c := dial(t, tu.URL, rosbridge.Options{Buffer: 2})
	sub, err := c.Subscribe("/turtle1/pose", "turtlesim/msg/Pose", 0)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for tu.Subscribers("/turtle1/pose") == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	for i := 0; i < 10; i++ {
		tu.Emit("/turtle1/pose", map[string]any{"x": i})
	}
	// A service call still gets through while the reader reads nothing.
	if _, err := c.CallService(context.Background(), "/reset", "std_srvs/srv/Empty", nil); err != nil {
		t.Fatalf("a slow reader held up the connection: %v", err)
	}
	var last struct{ X int }
	got := 0
	for got < 2 {
		select {
		case raw := <-sub.C():
			_ = json.Unmarshal(raw, &last)
			got++
		case <-time.After(2 * time.Second):
			t.Fatalf("only %d messages", got)
		}
	}
	if last.X != 9 || sub.Dropped() != 8 {
		t.Errorf("newest = %d, dropped = %d; want the newest kept and eight dropped", last.X, sub.Dropped())
	}
}

func TestALostLinkFailsWhatIsWaitingAndEndsSubscriptions(t *testing.T) {
	tu := rosfake.NewTurtle()
	defer tu.Close()
	tu.SlowRotation(time.Second)
	c := dial(t, tu.URL, rosbridge.Options{})
	sub, _ := c.Subscribe("/turtle1/pose", "turtlesim/msg/Pose", 0)
	errc := make(chan error, 1)
	go func() {
		_, err := c.SendGoal(context.Background(), "/turtle1/rotate_absolute",
			"turtlesim/action/RotateAbsolute", json.RawMessage(`{"theta":3}`), nil)
		errc <- err
	}()
	time.Sleep(100 * time.Millisecond)
	tu.Drop()
	select {
	case err := <-errc:
		if !errors.Is(err, rosbridge.ErrClosed) {
			t.Errorf("goal err = %v, want ErrClosed", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a goal kept waiting on a link that was gone")
	}
	select {
	case _, ok := <-sub.C():
		if ok {
			t.Error("the subscription delivered after the link was gone")
		}
	case <-time.After(time.Second):
		t.Error("the subscription was not ended")
	}
}

func TestALinkThatAnswersItsPingsIsKeptAndASilentOneIsGivenUp(t *testing.T) {
	tu := rosfake.NewTurtle()
	defer tu.Close()
	c := dial(t, tu.URL, rosbridge.Options{Heartbeat: 30 * time.Millisecond})
	time.Sleep(200 * time.Millisecond)
	select {
	case <-c.Done():
		t.Fatalf("a link that answered its pings was given up: %v", c.Err())
	default:
	}

	tu.Deaf()
	// A bridge that answers no pings and keeps sending is alive: what arrives
	// counts as much as a pong.
	e := dial(t, tu.URL, rosbridge.Options{Heartbeat: 30 * time.Millisecond})
	if _, err := e.Subscribe("/turtle1/pose", "turtlesim/msg/Pose", 0); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end); {
		tu.EmitPose()
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case <-e.Done():
		t.Fatalf("a link that was delivering messages was given up: %v", e.Err())
	default:
	}

	d := dial(t, tu.URL, rosbridge.Options{Heartbeat: 30 * time.Millisecond})
	select {
	case <-d.Done():
		if !errors.Is(d.Err(), rosbridge.ErrClosed) {
			t.Errorf("err = %v", d.Err())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a link that answered nothing for many heartbeats was kept")
	}
}

func TestAGoalThatIsCancelledHasThatVerdictAndNoError(t *testing.T) {
	tu := rosfake.NewTurtle()
	defer tu.Close()
	tu.SlowRotation(20 * time.Millisecond)
	c := dial(t, tu.URL, rosbridge.Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	res, err := c.SendGoal(ctx, "/turtle1/rotate_absolute", "turtlesim/action/RotateAbsolute",
		json.RawMessage(`{"theta":3}`), nil)
	if err != nil {
		t.Fatalf("err = %v; a cancelled goal is a verdict, not a failure", err)
	}
	if !res.Canceled || res.Status != rosbridge.GoalCanceled {
		t.Fatalf("res = %+v", res)
	}
	if n := len(tu.Frames("cancel_action_goal")); n != 1 {
		t.Errorf("%d cancel(s) sent to the robot, want 1", n)
	}
}

func TestAGoalNobodyServesIsRefused(t *testing.T) {
	tu := rosfake.NewTurtle()
	defer tu.Close()
	c := dial(t, tu.URL, rosbridge.Options{})
	_, err := c.SendGoal(context.Background(), "/nobody", "x/action/Y", json.RawMessage(`{}`), nil)
	var r *rosbridge.RefusedError
	if !errors.As(err, &r) || !strings.Contains(r.Reason, "No action server") {
		t.Fatalf("err = %v", err)
	}
}

func TestOperationsOnAClosedClientFailWithErrClosed(t *testing.T) {
	tu := rosfake.NewTurtle()
	defer tu.Close()
	c := dial(t, tu.URL, rosbridge.Options{})
	_ = c.Close()
	if err := c.Publish("/x", "std_msgs/msg/Empty", nil); !errors.Is(err, rosbridge.ErrClosed) {
		t.Errorf("publish: %v", err)
	}
	if _, err := c.CallService(context.Background(), "/reset", "", nil); !errors.Is(err, rosbridge.ErrClosed) {
		t.Errorf("call: %v", err)
	}
	if _, err := c.Subscribe("/x", "", 0); !errors.Is(err, rosbridge.ErrClosed) {
		t.Errorf("subscribe: %v", err)
	}
}
