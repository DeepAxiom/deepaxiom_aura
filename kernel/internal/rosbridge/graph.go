package rosbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// The rosbridge protocol has no way to ask what a robot has. That is left to
// rosapi, a node the standard launch file starts beside the bridge, which
// answers ordinary service calls about the graph. Everything in this file is a
// call to one of those services.

// ErrNoRosapi is what asking about the graph fails with when nothing answers
// rosapi's services.
var ErrNoRosapi = errors.New("rosapi is not answering on this robot; it is the node that lists " +
	"topics, services and actions, and `ros2 launch rosbridge_server rosbridge_websocket_launch.xml` starts it")

// Topic is one topic and who is on each end of it.
type Topic struct {
	Name string
	Type string
	// Publishers and Subscribers are node names. A topic somebody subscribes
	// to is one the robot can be told something on.
	Publishers  []string
	Subscribers []string
}

// Service is one service.
type Service struct {
	Name string
	Type string
}

// Action is one action server. Type is empty unless it was asked for; see
// GraphOptions.AskActionTypes for why it is not asked for by default.
type Action struct {
	Name string
	Type string
}

// Graph is what a robot's rosapi says is there.
type Graph struct {
	// Distro is the ROS distribution's name ("jazzy"), or empty when the robot
	// would not say.
	Distro   string
	Topics   []Topic
	Services []Service
	Actions  []Action
}

// GraphOptions narrow what is asked.
type GraphOptions struct {
	// Keep decides which names are looked into. Nil keeps everything.
	Keep func(name string) bool
	// AskActionTypes asks rosapi for the type of each action.
	//
	// Off by default, and for a reason worth the space: on ROS 2 Jazzy with
	// rosapi 2.7.1 that request raises inside rosapi and takes the whole node
	// down — every rosapi service on the robot stops answering until someone
	// restarts it. Observed, not read about. Upstream has since changed the
	// code, and nothing on the wire says which version a robot runs, so the
	// question is only put when the operator says it is safe to.
	AskActionTypes bool
}

// rosapiTimeout bounds one question to rosapi.
const rosapiTimeout = 10 * time.Second

// ask calls one rosapi service and decodes its answer.
func (c *Client) ask(ctx context.Context, service string, args any, out any) error {
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, rosapiTimeout)
	defer cancel()
	values, err := c.CallService(ctx, service, "", raw)
	if err != nil {
		var refused *RefusedError
		if errors.As(err, &refused) && strings.Contains(refused.Reason, "does not exist") {
			return fmt.Errorf("%s: %w", service, ErrNoRosapi)
		}
		return fmt.Errorf("%s: %w", service, err)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(values, out); err != nil {
		return fmt.Errorf("%s answered something unexpected: %v", service, err)
	}
	return nil
}

// Graph asks the robot what it has.
func (c *Client) Graph(ctx context.Context, o GraphOptions) (*Graph, error) {
	keep := o.Keep
	if keep == nil {
		keep = func(string) bool { return true }
	}
	g := &Graph{}

	var topics struct {
		Topics []string `json:"topics"`
		Types  []string `json:"types"`
	}
	if err := c.ask(ctx, "/rosapi/topics", struct{}{}, &topics); err != nil {
		return nil, err
	}
	for i, name := range topics.Topics {
		if !keep(name) {
			continue
		}
		t := Topic{Name: name}
		if i < len(topics.Types) {
			t.Type = topics.Types[i]
		}
		g.Topics = append(g.Topics, t)
	}

	var services struct {
		Services []string `json:"services"`
	}
	if err := c.ask(ctx, "/rosapi/services", struct{}{}, &services); err != nil {
		return nil, err
	}
	for _, name := range services.Services {
		if keep(name) {
			g.Services = append(g.Services, Service{Name: name})
		}
	}

	// A rosapi from before actions has no such service, and a robot without
	// actions is not an error.
	var actions struct {
		Servers []string `json:"action_servers"`
	}
	if err := c.ask(ctx, "/rosapi/action_servers", struct{}{}, &actions); err != nil &&
		!errors.Is(err, ErrNoRosapi) {
		return nil, err
	}
	for _, name := range actions.Servers {
		if keep(name) {
			g.Actions = append(g.Actions, Action{Name: name})
		}
	}

	// The rest is one question per name. A few at a time: enough that a robot
	// with hundreds of topics does not take a minute, few enough not to be the
	// busiest client the bridge has.
	var (
		mu    sync.Mutex
		first error
	)
	fail := func(err error) {
		mu.Lock()
		if first == nil {
			first = err
		}
		mu.Unlock()
	}
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	each := func(fn func()) {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			fn()
		}()
	}
	for i := range g.Topics {
		t := &g.Topics[i]
		each(func() {
			var pubs struct {
				Publishers []string `json:"publishers"`
			}
			var subs struct {
				Subscribers []string `json:"subscribers"`
			}
			arg := map[string]string{"topic": t.Name}
			if err := c.ask(ctx, "/rosapi/publishers", arg, &pubs); err != nil {
				fail(err)
				return
			}
			if err := c.ask(ctx, "/rosapi/subscribers", arg, &subs); err != nil {
				fail(err)
				return
			}
			t.Publishers, t.Subscribers = pubs.Publishers, subs.Subscribers
		})
	}
	for i := range g.Services {
		s := &g.Services[i]
		each(func() {
			var typ struct {
				Type string `json:"type"`
			}
			if err := c.ask(ctx, "/rosapi/service_type", map[string]string{"service": s.Name}, &typ); err != nil {
				fail(err)
				return
			}
			s.Type = typ.Type
		})
	}
	wg.Wait()
	if first != nil {
		return nil, first
	}

	if o.AskActionTypes {
		// One at a time and last, so that if this is the robot it brings rosapi
		// down on, everything else has already been read.
		for i := range g.Actions {
			var typ struct {
				Type string `json:"type"`
			}
			err := c.ask(ctx, "/rosapi/action_type", map[string]string{"action": g.Actions[i].Name}, &typ)
			if err != nil {
				return nil, fmt.Errorf("asking for the type of action %s failed (%w). On some ROS 2 "+
					"releases this request brings rosapi down; if rosapi has stopped answering, "+
					"restart it and name the type yourself instead", g.Actions[i].Name, err)
			}
			g.Actions[i].Type = typ.Type
		}
	}

	var distro struct {
		Distro string `json:"distro"`
	}
	if err := c.ask(ctx, "/rosapi/get_ros_version", struct{}{}, &distro); err == nil {
		g.Distro = distro.Distro
	}

	sort.Slice(g.Topics, func(i, j int) bool { return g.Topics[i].Name < g.Topics[j].Name })
	sort.Slice(g.Services, func(i, j int) bool { return g.Services[i].Name < g.Services[j].Name })
	sort.Slice(g.Actions, func(i, j int) bool { return g.Actions[i].Name < g.Actions[j].Name })
	return g, nil
}

func (c *Client) shape(ctx context.Context, service, typ string) (*Shape, error) {
	var out struct {
		Typedefs []TypeDef `json:"typedefs"`
	}
	if err := c.ask(ctx, service, map[string]string{"type": typ}, &out); err != nil {
		return nil, err
	}
	s, err := newShape(out.Typedefs)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", typ, err)
	}
	return s, nil
}

// MessageShape is the shape of a message type (`geometry_msgs/msg/Twist`).
func (c *Client) MessageShape(ctx context.Context, typ string) (*Shape, error) {
	return c.shape(ctx, "/rosapi/message_details", typ)
}

// RequestShape is the shape of a service type's request.
func (c *Client) RequestShape(ctx context.Context, typ string) (*Shape, error) {
	return c.shape(ctx, "/rosapi/service_request_details", typ)
}

// GoalShape is the shape of an action type's goal.
func (c *Client) GoalShape(ctx context.Context, typ string) (*Shape, error) {
	return c.shape(ctx, "/rosapi/action_goal_details", typ)
}
