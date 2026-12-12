package rosbridge

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"testing"
	"time"
)

// These run against a real rosbridge in front of a real ROS 2 graph, and only
// when one is named: AURA_ROSBRIDGE_URL=ws://host:9090, with turtlesim running
// behind it. scripts/ros_bridge/Dockerfile builds exactly that. Everything
// else in this package is tested against a stand-in written from what this
// file was seen to do.

func live(t *testing.T) *Client {
	t.Helper()
	url := os.Getenv("AURA_ROSBRIDGE_URL")
	if url == "" {
		t.Skip("AURA_ROSBRIDGE_URL is not set: no real ROS bridge to test against")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, err := Dial(ctx, url, Options{})
	if err != nil {
		t.Fatalf("dial %s: %v", url, err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

type pose struct {
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	Theta float64 `json:"theta"`
}

// readPose takes the next pose the turtle reports.
func readPose(t *testing.T, c *Client) pose {
	t.Helper()
	sub, err := c.Subscribe("/turtle1/pose", "turtlesim/msg/Pose", 0)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer sub.Close()
	select {
	case raw, ok := <-sub.C():
		if !ok {
			t.Fatalf("the subscription ended: %v", c.Err())
		}
		var p pose
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatalf("pose is not what turtlesim publishes: %v (%s)", err, raw)
		}
		return p
	case <-time.After(10 * time.Second):
		t.Fatal("no pose in 10 s")
	}
	return pose{}
}

// teleport puts the turtle somewhere known and still. turtlesim keeps acting
// on the last velocity it was given for a second, so that is zeroed first:
// otherwise one test's motion is the next test's starting error.
func teleport(t *testing.T, c *Client, x, y, theta float64) {
	t.Helper()
	if err := c.Publish("/turtle1/cmd_vel", "geometry_msgs/msg/Twist", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("stop: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	args, _ := json.Marshal(map[string]float64{"x": x, "y": y, "theta": theta})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := c.CallService(ctx, "/turtle1/teleport_absolute", "turtlesim/srv/TeleportAbsolute", args); err != nil {
		t.Fatalf("teleport: %v", err)
	}
}

func TestLiveTheGraphIsTheOneTurtlesimHas(t *testing.T) {
	c := live(t)
	g, err := c.Graph(context.Background(), GraphOptions{})
	if err != nil {
		t.Fatalf("graph: %v", err)
	}
	if g.Distro == "" {
		t.Error("the robot did not say which distribution it runs")
	}
	topics := map[string]Topic{}
	for _, tp := range g.Topics {
		topics[tp.Name] = tp
	}
	if p := topics["/turtle1/pose"]; p.Type != "turtlesim/msg/Pose" || len(p.Publishers) == 0 {
		t.Errorf("/turtle1/pose = %+v, want a turtlesim/msg/Pose somebody publishes", p)
	}
	if v := topics["/turtle1/cmd_vel"]; v.Type != "geometry_msgs/msg/Twist" || len(v.Subscribers) == 0 {
		t.Errorf("/turtle1/cmd_vel = %+v, want a geometry_msgs/msg/Twist somebody subscribes to", v)
	}
	var teleportType string
	for _, s := range g.Services {
		if s.Name == "/turtle1/teleport_absolute" {
			teleportType = s.Type
		}
	}
	if teleportType != "turtlesim/srv/TeleportAbsolute" {
		t.Errorf("teleport_absolute has type %q", teleportType)
	}
	found := false
	for _, a := range g.Actions {
		if a.Name == "/turtle1/rotate_absolute" {
			found = true
			if a.Type != "" {
				t.Errorf("an action's type was filled in without being asked for: %q", a.Type)
			}
		}
	}
	if !found {
		t.Errorf("the rotate_absolute action is not listed: %+v", g.Actions)
	}
}

func TestLiveAPublishedVelocityMovesTheTurtle(t *testing.T) {
	c := live(t)
	teleport(t, c, 3, 3, 0)
	before := readPose(t, c)

	twist := json.RawMessage(`{"linear": {"x": 2.0}, "angular": {"z": 0.0}}`)
	shape, err := c.MessageShape(context.Background(), "geometry_msgs/msg/Twist")
	if err != nil {
		t.Fatalf("shape: %v", err)
	}
	if err := shape.Check(twist); err != nil {
		t.Fatalf("a correct Twist was refused: %v", err)
	}
	if err := c.Publish("/turtle1/cmd_vel", "geometry_msgs/msg/Twist", twist); err != nil {
		t.Fatalf("publish: %v", err)
	}
	// turtlesim acts on a velocity for one second.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p := readPose(t, c); p.X > before.X+0.5 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("the turtle did not move forward from x=%.2f", before.X)
}

func TestLiveWhatTheShapeRefusesIsWhatTheBridgeWouldLoseOrBend(t *testing.T) {
	c := live(t)
	shape, err := c.MessageShape(context.Background(), "geometry_msgs/msg/Twist")
	if err != nil {
		t.Fatalf("shape: %v", err)
	}
	for _, bad := range []string{
		`{"linear": {"x": "fast"}}`,
		`{"speed": 3}`,
		`{"linear": 5}`,
		`{"linear": {"x": true}}`,
		`[1, 2]`,
	} {
		if shape.Check(json.RawMessage(bad)) == nil {
			t.Errorf("%s passed the check; the bridge drops it without telling anyone", bad)
		}
	}
	pen, err := c.RequestShape(context.Background(), "turtlesim/srv/SetPen")
	if err != nil {
		t.Fatalf("request shape: %v", err)
	}
	if pen.Check(json.RawMessage(`{"r": 300}`)) == nil {
		t.Error("300 passed for a uint8; the bridge would have sent 44")
	}
	if err := pen.Check(json.RawMessage(`{"r": 255, "g": 0, "b": 0, "width": 3, "off": 0}`)); err != nil {
		t.Errorf("a correct SetPen request was refused: %v", err)
	}
	if _, err := c.MessageShape(context.Background(), "no_such/msg/Thing"); err == nil {
		t.Error("a type the robot does not have was given a shape")
	}
}

func TestLiveAServiceCallDoesWhatItSaysAndARefusalIsAnError(t *testing.T) {
	c := live(t)
	teleport(t, c, 7, 2, 0)
	if p := readPose(t, c); math.Abs(p.X-7) > 0.01 || math.Abs(p.Y-2) > 0.01 {
		t.Fatalf("after teleporting to (7, 2) the turtle is at (%.2f, %.2f)", p.X, p.Y)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var refused *RefusedError
	_, err := c.CallService(ctx, "/turtle1/teleport_absolute", "turtlesim/srv/TeleportAbsolute",
		json.RawMessage(`{"x": "left"}`))
	if !errors.As(err, &refused) {
		t.Errorf("a malformed request: err = %v, want the bridge's refusal", err)
	}
	_, err = c.CallService(ctx, "/no/such/service", "std_srvs/srv/Empty", json.RawMessage(`{}`))
	if !errors.As(err, &refused) {
		t.Errorf("a service nobody serves: err = %v, want the bridge's refusal", err)
	}
}

func TestLiveAGoalRunsToItsEndAndReportsOnTheWay(t *testing.T) {
	c := live(t)
	teleport(t, c, 5, 5, 0)

	feedback := make(chan json.RawMessage, 1024)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := c.SendGoal(ctx, "/turtle1/rotate_absolute", "turtlesim/action/RotateAbsolute",
		json.RawMessage(`{"theta": 1.0}`), func(v json.RawMessage) {
			select {
			case feedback <- v:
			default:
			}
		})
	if err != nil {
		t.Fatalf("goal: %v", err)
	}
	if res.Status != GoalSucceeded || res.Canceled {
		t.Fatalf("the goal ended %s (canceled=%v), want succeeded", GoalStatusName(res.Status), res.Canceled)
	}
	if len(feedback) == 0 {
		t.Error("no feedback arrived for a goal that asked for it")
	}
	if p := readPose(t, c); math.Abs(p.Theta-1.0) > 0.05 {
		t.Errorf("the turtle faces %.3f, want 1.0", p.Theta)
	}
}

func TestLiveAGoalItsCallerWalksAwayFromIsCancelledOnTheRobot(t *testing.T) {
	c := live(t)
	teleport(t, c, 5, 5, 0)

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(400*time.Millisecond, cancel)
	res, err := c.SendGoal(ctx, "/turtle1/rotate_absolute", "turtlesim/action/RotateAbsolute",
		json.RawMessage(`{"theta": 3.0}`), nil)
	if err != nil {
		t.Fatalf("goal: %v", err)
	}
	if !res.Canceled || res.Status != GoalCanceled {
		t.Fatalf("the goal ended %s (canceled=%v), want canceled", GoalStatusName(res.Status), res.Canceled)
	}
	// And the robot really stopped: it is nowhere near where it was sent, and
	// it is not still turning.
	first := readPose(t, c)
	time.Sleep(500 * time.Millisecond)
	second := readPose(t, c)
	if math.Abs(first.Theta-3.0) < 0.5 {
		t.Errorf("the turtle reached %.3f; the goal was not cancelled in time to matter", first.Theta)
	}
	if math.Abs(first.Theta-second.Theta) > 0.001 {
		t.Errorf("the turtle is still turning after the cancel: %.3f then %.3f", first.Theta, second.Theta)
	}
}

func TestLiveAGoalNobodyCanTakeIsRefused(t *testing.T) {
	c := live(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var refused *RefusedError
	_, err := c.SendGoal(ctx, "/turtle1/rotate_absolute", "turtlesim/action/RotateAbsolute",
		json.RawMessage(`{"theta": "north"}`), nil)
	if !errors.As(err, &refused) {
		t.Errorf("a malformed goal: err = %v, want the bridge's refusal", err)
	}
	_, err = c.SendGoal(ctx, "/no/such/action", "turtlesim/action/RotateAbsolute",
		json.RawMessage(`{"theta": 0.0}`), nil)
	if !errors.As(err, &refused) {
		t.Errorf("an action nobody serves: err = %v, want the bridge's refusal", err)
	}
}

func TestLiveAThrottledReaderIsSentLess(t *testing.T) {
	c := live(t)
	sub, err := c.Subscribe("/turtle1/pose", "turtlesim/msg/Pose", 250*time.Millisecond)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer sub.Close()
	n := 0
	stop := time.After(1300 * time.Millisecond)
	for {
		select {
		case _, ok := <-sub.C():
			if !ok {
				t.Fatalf("the subscription ended: %v", c.Err())
			}
			n++
			continue
		case <-stop:
		}
		break
	}
	// turtlesim publishes its pose about sixty times a second.
	if n < 3 || n > 8 {
		t.Errorf("%d poses in 1.3 s at one every 250 ms; want about five", n)
	}
}
