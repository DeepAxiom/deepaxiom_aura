package projection

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"aura/kernel/internal/rosbridge"
)

// A robot, projected.
//
// A ROS 2 graph already has names for everything a machine perceives and does:
// topics it reports on, topics it listens to, services, actions. This turns
// each of them into an operation of a projection, the way an OpenAPI document
// is turned into one, and with the same default: what reads is live, and what
// acts is there, named, and off until somebody turns it on.
//
//	a topic somebody publishes    SUB   sensorial   live
//	a topic somebody listens to   PUB   motor       disabled
//	a service                     CALL  motor       disabled
//	an action                     GOAL  motor       disabled
//
// Every service is `motor`, including the ones that only answer a question.
// ROS has no way for a service to say it changes nothing, and a name like
// `get_parameters` is a convention, not a promise; a node's policy is where an
// operator says which of them need no approval.
//
// The way in is rosbridge (see package rosbridge for why), so what is
// projected is what that bridge was started to expose.

// KindROS marks a projection of a ROS graph.
const KindROS = "ros"

// What a ROS operation does, kept in Op.Method.
const (
	ROSRead    = "SUB"
	ROSPublish = "PUB"
	ROSCall    = "CALL"
	ROSGoal    = "GOAL"
)

// ROSRequest is what an operator says to connect a robot.
type ROSRequest struct {
	Name string
	// URL is the bridge's address: ws://host:9090 or wss://…
	URL string
	// Headers go with the WebSocket handshake, for whatever stands in front
	// of the bridge.
	Headers map[string]string
	// Only restricts the projection to names matching one of these patterns,
	// where `*` stands for any run of characters. Empty projects everything
	// but plumbing: the bridge's own names, and the ones every ROS 2 node
	// carries for parameters, logging and type descriptions. A pattern that
	// names plumbing gets it.
	Only []string
	// ActionTypes names the type of an action, by the action's name. This is
	// how an action becomes usable on a robot whose rosapi cannot be asked.
	ActionTypes map[string]string
	// AskActionTypes asks rosapi for the types instead. See
	// rosbridge.GraphOptions for what that can do to a robot.
	AskActionTypes bool
}

// own is the bridge's and rosapi's own names: part of the graph, and not part
// of the robot.
func own(name string) bool {
	return strings.HasPrefix(name, "/rosapi/") || strings.HasPrefix(name, "/rosbridge_websocket/") ||
		name == "/client_count" || name == "/connected_clients"
}

// glob reports whether name matches pattern, where `*` is any run of
// characters — slashes included, because `/arm/*` should mean the arm.
func glob(pattern, name string) bool {
	for {
		star := strings.IndexByte(pattern, '*')
		if star < 0 {
			return pattern == name
		}
		if !strings.HasPrefix(name, pattern[:star]) {
			return false
		}
		name, pattern = name[star:], pattern[star+1:]
		if pattern == "" {
			return true
		}
		// Try every place the rest of the pattern could start.
		for i := 0; i <= len(name); i++ {
			if glob(pattern, name[i:]) {
				return true
			}
		}
		return false
	}
}

// plumbing is what every ROS 2 node has whatever it does: a parameter
// interface, a log, a way to describe its types. Projected, a robot of five
// nodes would show forty operations that are not what the robot is for — and
// `set_parameters` is real power over a node, which is a reason to have it
// asked for by name rather than listed by default.
func plumbing(name string) bool {
	if name == "/parameter_events" || name == "/rosout" {
		return true
	}
	for _, suffix := range []string{"/describe_parameters", "/get_parameter_types", "/get_parameters",
		"/list_parameters", "/set_parameters", "/set_parameters_atomically", "/get_type_description"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

func (r ROSRequest) keep(name string) bool {
	if len(r.Only) == 0 {
		return !own(name) && !plumbing(name)
	}
	for _, p := range r.Only {
		if glob(strings.TrimSpace(p), name) {
			return true
		}
	}
	return false
}

// IntrospectROS connects to a robot's bridge, asks what the robot has, and
// returns it as a projection. Nothing on the robot is changed by it.
func IntrospectROS(ctx context.Context, req ROSRequest, log *slog.Logger) (*Config, error) {
	name := slug(req.Name)
	if name == "" {
		name = "robot"
	}
	u, err := url.Parse(req.URL)
	if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") || u.Host == "" {
		return nil, fmt.Errorf("the bridge's address must be ws://host:port or wss://host:port, and %q is not", req.URL)
	}
	if brokerNeeded(req.Headers) {
		// A stored secret is released against the receipt of one sealed effect.
		// A connection to a robot is opened once and serves many, so there is
		// no receipt to release it against.
		return nil, fmt.Errorf("a ROS projection cannot use ${secret:…} in a header: the header is " +
			"sent when the connection is opened, not per call")
	}

	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	c, err := rosbridge.Dial(ctx, req.URL, rosbridge.Options{Header: httpHeader(req.Headers), Log: log})
	if err != nil {
		return nil, fmt.Errorf("cannot reach the ROS bridge: %w", err)
	}
	defer c.Close()

	g, err := c.Graph(ctx, rosbridge.GraphOptions{Keep: req.keep, AskActionTypes: req.AskActionTypes})
	if err != nil {
		return nil, err
	}

	cfg := &Config{Kind: KindROS, Name: name, BaseURL: req.URL, Headers: req.Headers}
	seen := map[string]bool{}
	id := func(verb, rosName string) string {
		base := verb + "-" + slug(rosName)
		out := base
		for i := 2; seen[out]; i++ {
			out = fmt.Sprintf("%s-%d", base, i)
		}
		seen[out] = true
		return out
	}

	// One question per distinct type, however many names share it.
	shapes := map[string]*rosbridge.Shape{}
	shape := func(kind, typ string, ask func(context.Context, string) (*rosbridge.Shape, error)) *rosbridge.Shape {
		key := kind + " " + typ
		if s, ok := shapes[key]; ok {
			return s
		}
		s, err := ask(ctx, typ)
		if err != nil {
			// Recorded as unknown rather than failing the whole connection: an
			// operation with no shape can still be listed, and cannot be
			// turned on (see Usable).
			log.Warn("projection: the robot did not describe a type", "type", typ, "err", err)
			s = nil
		}
		shapes[key] = s
		return s
	}

	for _, t := range g.Topics {
		if t.Type == "" {
			continue
		}
		msg := shape("msg", t.Type, c.MessageShape)
		cfg.Ops = append(cfg.Ops, Op{
			OpID: id("read", t.Name), Method: ROSRead, Path: t.Name, Type: t.Type,
			Summary: "Read the topic " + t.Name, Mode: ModeLive, Shape: msg,
		})
		if listened(t) {
			cfg.Ops = append(cfg.Ops, Op{
				OpID: id("publish", t.Name), Method: ROSPublish, Path: t.Name, Type: t.Type,
				Summary: "Publish to the topic " + t.Name, Write: true, Mode: ModeDisabled, Shape: msg,
			})
		}
	}
	for _, s := range g.Services {
		if s.Type == "" {
			continue
		}
		cfg.Ops = append(cfg.Ops, Op{
			OpID: id("call", s.Name), Method: ROSCall, Path: s.Name, Type: s.Type,
			Summary: "Call the service " + s.Name, Write: true, Mode: ModeDisabled,
			Shape: shape("srv", s.Type, c.RequestShape),
		})
	}

	// Actions: the ones rosapi lists, and the ones the operator named — a
	// rosapi from before actions lists none.
	actions := map[string]string{}
	for _, a := range g.Actions {
		actions[a.Name] = a.Type
	}
	for name, typ := range req.ActionTypes {
		actions[name] = typ
	}
	names := make([]string, 0, len(actions))
	for n := range actions {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		op := Op{
			OpID: id("goal", n), Method: ROSGoal, Path: n, Type: actions[n],
			Summary: "Send a goal to the action " + n, Write: true, Mode: ModeDisabled,
		}
		if op.Type != "" {
			op.Shape = shape("action", op.Type, c.GoalShape)
		}
		cfg.Ops = append(cfg.Ops, op)
	}

	if len(cfg.Ops) == 0 {
		return nil, fmt.Errorf("the robot at %s has nothing to project (after --only, if one was given)", req.URL)
	}
	return cfg, nil
}

// listened reports whether some node other than the bridge subscribes to a
// topic: that is what makes it one the robot can be told something on.
func listened(t rosbridge.Topic) bool {
	for _, n := range t.Subscribers {
		if n != "/rosbridge_websocket" {
			return true
		}
	}
	return false
}

func httpHeader(h map[string]string) http.Header {
	if len(h) == 0 {
		return nil
	}
	out := http.Header{}
	for k, v := range h {
		out.Set(k, v)
	}
	return out
}

// Usable reports why an operation cannot be turned on, or nil.
//
// An operation that acts needs a shape to check what it is about to send
// against, because the bridge will not say when it drops a message. One whose
// type is unknown, or whose type the robot would not describe, stays off.
func (op Op) Usable(kind string) error {
	if kind != KindROS || !op.Write {
		return nil
	}
	if op.Type == "" {
		return fmt.Errorf("the type of %s is not known. Connect again naming it: "+
			"--action %s=<package/action/Type>", op.Path, op.Path)
	}
	if op.Shape == nil {
		return fmt.Errorf("the robot did not describe %s, so what is sent to %s cannot be checked "+
			"before it is sent; connect again when the robot's rosapi can describe it", op.Type, op.Path)
	}
	return nil
}

// KeepModes carries an operator's choices over a reconnect: an operation that
// is still there, doing the same thing to the same name with the same type,
// keeps the mode it had. Everything else gets its default, which for anything
// that acts is off.
func (c *Config) KeepModes(prev *Config) {
	if prev == nil || prev.Kind != c.Kind {
		return
	}
	type key struct{ method, path, typ string }
	was := map[key]string{}
	for _, op := range prev.Ops {
		was[key{op.Method, op.Path, op.Type}] = op.Mode
	}
	for i := range c.Ops {
		op := &c.Ops[i]
		mode, ok := was[key{op.Method, op.Path, op.Type}]
		if !ok {
			continue
		}
		if mode != ModeDisabled && op.Usable(c.Kind) != nil {
			continue
		}
		op.Mode = mode
	}
}
