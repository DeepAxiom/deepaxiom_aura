package rosfake

import (
	"encoding/json"
	"math"
	"sync"
	"time"
)

// Turtle is a Server with turtlesim's graph on it: the topic that reports a
// pose, the topic that takes a velocity, three services and the one action.
// The type descriptions are the ones a real rosapi gave for those types,
// copied as they came.
type Turtle struct {
	*Server

	mu           sync.Mutex
	x, y, theta  float64
	rotationStep time.Duration
}

// NewTurtle starts a turtle at the middle of its world, facing east.
func NewTurtle() *Turtle {
	t := &Turtle{Server: New(), x: 5.5, y: 5.5, rotationStep: 5 * time.Millisecond}
	s := t.Server

	s.Topic("/turtle1/pose", "turtlesim/msg/Pose", []string{"/turtlesim"}, nil)
	s.Topic("/turtle1/color_sensor", "turtlesim/msg/Color", []string{"/turtlesim"}, nil)
	s.Topic("/turtle1/cmd_vel", "geometry_msgs/msg/Twist", nil, []string{"/turtlesim"})
	// The bridge's own, which a projection of the robot leaves out.
	s.Topic("/client_count", "std_msgs/msg/Int32", []string{"/rosbridge_websocket"}, nil)

	s.Service("/turtle1/teleport_absolute", "turtlesim/srv/TeleportAbsolute",
		func(args json.RawMessage) (any, bool) {
			var a struct{ X, Y, Theta *float64 }
			if err := json.Unmarshal(args, &a); err != nil {
				return "turtlesim/TeleportAbsolute_Request message requires a float for field x", false
			}
			t.mu.Lock()
			if a.X != nil {
				t.x = *a.X
			}
			if a.Y != nil {
				t.y = *a.Y
			}
			if a.Theta != nil {
				t.theta = *a.Theta
			}
			t.mu.Unlock()
			return map[string]any{}, true
		})
	s.Service("/turtle1/set_pen", "turtlesim/srv/SetPen",
		func(json.RawMessage) (any, bool) { return map[string]any{}, true })
	s.Service("/reset", "std_srvs/srv/Empty",
		func(json.RawMessage) (any, bool) { return map[string]any{}, true })

	s.Action("/turtle1/rotate_absolute", "turtlesim/action/RotateAbsolute", t.rotate)

	s.Describe("action_goal_details", "turtlesim/action/RotateAbsolute",
		`[{"type":"turtlesim/RotateAbsolute_Goal","fieldnames":["theta"],"fieldtypes":["float"],"fieldarraylen":[-1]}]`)
	s.Describe("message_details", "geometry_msgs/msg/Twist",
		`[{"type":"geometry_msgs/Twist","fieldnames":["linear","angular"],"fieldtypes":["geometry_msgs/Vector3","geometry_msgs/Vector3"],"fieldarraylen":[-1,-1]},{"type":"geometry_msgs/Vector3","fieldnames":["x","y","z"],"fieldtypes":["double","double","double"],"fieldarraylen":[-1,-1,-1]}]`)
	s.Describe("message_details", "turtlesim/msg/Color",
		`[{"type":"turtlesim/Color","fieldnames":["r","g","b"],"fieldtypes":["uint8","uint8","uint8"],"fieldarraylen":[-1,-1,-1]}]`)
	s.Describe("message_details", "turtlesim/msg/Pose",
		`[{"type":"turtlesim/Pose","fieldnames":["x","y","theta","linear_velocity","angular_velocity"],"fieldtypes":["float","float","float","float","float"],"fieldarraylen":[-1,-1,-1,-1,-1]}]`)
	s.Describe("service_request_details", "std_srvs/srv/Empty",
		`[{"type":"std_srvs/Empty_Request","fieldnames":[],"fieldtypes":[],"fieldarraylen":[]}]`)
	s.Describe("service_request_details", "turtlesim/srv/SetPen",
		`[{"type":"turtlesim/SetPen_Request","fieldnames":["r","g","b","width","off"],"fieldtypes":["uint8","uint8","uint8","uint8","uint8"],"fieldarraylen":[-1,-1,-1,-1,-1]}]`)
	s.Describe("service_request_details", "turtlesim/srv/TeleportAbsolute",
		`[{"type":"turtlesim/TeleportAbsolute_Request","fieldnames":["x","y","theta"],"fieldtypes":["float","float","float"],"fieldarraylen":[-1,-1,-1]}]`)
	return t
}

// Pose is where the turtle is.
func (t *Turtle) Pose() (x, y, theta float64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.x, t.y, t.theta
}

// EmitPose publishes the turtle's pose to whoever is subscribed, and reports
// how many clients that was.
func (t *Turtle) EmitPose() int {
	x, y, theta := t.Pose()
	return t.Emit("/turtle1/pose", map[string]any{
		"x": x, "y": y, "theta": theta, "linear_velocity": 0.0, "angular_velocity": 0.0})
}

// SlowRotation makes a rotation take long enough to be cancelled part-way.
func (t *Turtle) SlowRotation(step time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rotationStep = step
}

// rotate turns the turtle toward the goal a little at a time, reporting what
// is left, and stops where it is when cancelled — as turtlesim does.
func (t *Turtle) rotate(g *Goal) (int, any) {
	var goal struct{ Theta float64 }
	_ = json.Unmarshal(g.Args, &goal)
	t.mu.Lock()
	start, step := t.theta, t.rotationStep
	t.mu.Unlock()
	const perStep = 0.05
	for {
		t.mu.Lock()
		remaining := goal.Theta - t.theta
		if math.Abs(remaining) <= perStep {
			t.theta = goal.Theta
			delta := start - t.theta
			t.mu.Unlock()
			return Succeeded, map[string]any{"delta": delta}
		}
		t.theta += math.Copysign(perStep, remaining)
		delta := start - t.theta
		t.mu.Unlock()
		g.Feedback(map[string]any{"remaining": remaining})
		select {
		case <-g.Canceled:
			return Canceled, map[string]any{"delta": delta}
		case <-time.After(step):
		}
	}
}
