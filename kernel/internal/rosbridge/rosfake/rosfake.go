// Package rosfake is a rosbridge server for tests: enough of the protocol,
// and enough of rosapi, to stand where a robot would.
//
// It was written from what rosbridge 2.7.1 on ROS 2 Jazzy was seen to do, with
// turtlesim behind it, and the things worth copying were the awkward ones: a
// publish is never acknowledged and a malformed one is dropped without a word;
// a failed call comes back as a response whose `values` is a sentence; a goal
// that was cancelled is reported `result: true` with status 5; a goal whose
// client goes away keeps running; and asking rosapi for an action's type can
// take rosapi down. The live tests in the parent package are what keep this
// honest.
package rosfake

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// Goal statuses, as action_msgs/msg/GoalStatus numbers them.
const (
	Succeeded = 4
	Canceled  = 5
	Aborted   = 6
)

// Goal is one goal an action handler was given.
type Goal struct {
	// Args is the goal message.
	Args json.RawMessage
	// Feedback sends one feedback message, if the client asked for feedback.
	Feedback func(values any)
	// Canceled is closed when the client cancels the goal.
	Canceled <-chan struct{}
}

type topic struct {
	typ        string
	pubs, subs []string
}

type service struct {
	typ string
	fn  func(args json.RawMessage) (values any, ok bool)
}

type action struct {
	typ string
	fn  func(g *Goal) (status int, values any)
}

// Server is a stand-in rosbridge.
type Server struct {
	// URL is the ws:// address to dial.
	URL string

	http *httptest.Server

	mu        sync.Mutex
	topics    map[string]topic
	services  map[string]service
	actions   map[string]action
	types     map[string]string // "<rosapi service>\x00<type>" -> typedefs JSON
	frames    []map[string]any
	published map[string][]json.RawMessage
	clients   map[*client]bool
	running   map[string]chan struct{} // goal id -> closed on cancel
	finished  []string                 // how each goal ended, in order

	noRosapi        bool
	actionTypeKills bool
	deaf            bool
	distro          string
}

type client struct {
	conn *websocket.Conn
	wmu  sync.Mutex
	subs map[string]int // topic -> subscriptions
}

func (c *client) send(v any) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.conn.WriteJSON(v)
}

// New starts a server with nothing on it.
func New() *Server {
	s := &Server{
		topics: map[string]topic{}, services: map[string]service{}, actions: map[string]action{},
		types: map[string]string{}, published: map[string][]json.RawMessage{},
		clients: map[*client]bool{}, running: map[string]chan struct{}{},
		distro: "jazzy",
	}
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	s.http = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		c := &client{conn: conn, subs: map[string]int{}}
		s.mu.Lock()
		s.clients[c] = true
		if s.deaf {
			// A link that has gone quiet without closing: pings go unanswered.
			conn.SetPingHandler(func(string) error { return nil })
		}
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			delete(s.clients, c)
			s.mu.Unlock()
			_ = conn.Close()
		}()
		for {
			var f map[string]any
			if err := conn.ReadJSON(&f); err != nil {
				return
			}
			s.mu.Lock()
			s.frames = append(s.frames, f)
			s.mu.Unlock()
			s.handle(c, f)
		}
	}))
	s.URL = "ws" + strings.TrimPrefix(s.http.URL, "http")
	return s
}

// Close stops the server.
func (s *Server) Close() {
	s.Drop()
	s.http.Close()
}

// Topic declares a topic and the nodes on each end of it.
func (s *Server) Topic(name, typ string, publishers, subscribers []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.topics[name] = topic{typ: typ, pubs: publishers, subs: subscribers}
}

// Service declares a service. fn answers a call: values and true, or a
// sentence and false.
func (s *Server) Service(name, typ string, fn func(args json.RawMessage) (any, bool)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.services[name] = service{typ: typ, fn: fn}
}

// Action declares an action server. fn runs one goal and returns how it ended.
func (s *Server) Action(name, typ string, fn func(g *Goal) (int, any)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.actions[name] = action{typ: typ, fn: fn}
}

// Describe sets what a rosapi details service ("message_details",
// "service_request_details", "action_goal_details") answers for a type:
// typedefs is the JSON array, as rosapi sends it.
func (s *Server) Describe(detailsService, typ, typedefs string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.types[detailsService+"\x00"+typ] = typedefs
}

// NoRosapi makes every rosapi service stop existing, as on a bridge started
// without it.
func (s *Server) NoRosapi() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noRosapi = true
}

// ActionTypeKillsRosapi makes a call to /rosapi/action_type go unanswered and
// take every rosapi service with it, which is what it does on Jazzy.
func (s *Server) ActionTypeKillsRosapi() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.actionTypeKills = true
}

// Deaf makes connections opened from now on stop answering pings, as a robot
// whose network went away without closing anything would.
func (s *Server) Deaf() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deaf = true
}

// Emit publishes a message on a topic to every client subscribed to it, and
// reports how many that was.
func (s *Server) Emit(topicName string, msg any) int {
	s.mu.Lock()
	var to []*client
	for c := range s.clients {
		if c.subs[topicName] > 0 {
			to = append(to, c)
		}
	}
	s.mu.Unlock()
	for _, c := range to {
		c.send(map[string]any{"op": "publish", "topic": topicName, "msg": msg})
	}
	return len(to)
}

// Subscribers is how many clients are subscribed to a topic right now.
func (s *Server) Subscribers(topicName string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for c := range s.clients {
		if c.subs[topicName] > 0 {
			n++
		}
	}
	return n
}

// Published is every message clients published on a topic, in order.
func (s *Server) Published(topicName string) []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]json.RawMessage(nil), s.published[topicName]...)
}

// Frames is every frame received with a given op, in order.
func (s *Server) Frames(op string) []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, f := range s.frames {
		if f["op"] == op {
			out = append(out, f)
		}
	}
	return out
}

// Finished is how each goal ended, in the order they ended: "succeeded",
// "canceled", "aborted".
func (s *Server) Finished() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.finished...)
}

// Clients is how many connections are open.
func (s *Server) Clients() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.clients)
}

// Drop closes every connection, as a network that went away would.
func (s *Server) Drop() {
	s.mu.Lock()
	cs := make([]*client, 0, len(s.clients))
	for c := range s.clients {
		cs = append(cs, c)
	}
	s.mu.Unlock()
	for _, c := range cs {
		_ = c.conn.Close()
	}
}

func str(f map[string]any, k string) string {
	v, _ := f[k].(string)
	return v
}

func raw(v any) json.RawMessage {
	if v == nil {
		return json.RawMessage(`{}`)
	}
	b, _ := json.Marshal(v)
	return b
}

func (s *Server) handle(c *client, f map[string]any) {
	switch f["op"] {
	case "subscribe":
		s.mu.Lock()
		c.subs[str(f, "topic")]++
		s.mu.Unlock()
	case "unsubscribe":
		s.mu.Lock()
		if c.subs[str(f, "topic")] > 0 {
			c.subs[str(f, "topic")]--
		}
		s.mu.Unlock()
	case "publish":
		// Nothing is sent back, whatever the message was.
		s.mu.Lock()
		s.published[str(f, "topic")] = append(s.published[str(f, "topic")], raw(f["msg"]))
		s.mu.Unlock()
	case "call_service":
		go s.call(c, f)
	case "send_action_goal":
		go s.goal(c, f)
	case "cancel_action_goal":
		s.mu.Lock()
		ch := s.running[str(f, "id")]
		delete(s.running, str(f, "id"))
		s.mu.Unlock()
		if ch != nil {
			close(ch)
		}
	}
}

func (s *Server) call(c *client, f map[string]any) {
	name := str(f, "service")
	respond := func(values any, ok bool) {
		c.send(map[string]any{"op": "service_response", "service": name,
			"values": values, "result": ok, "id": f["id"]})
	}
	if strings.HasPrefix(name, "/rosapi/") {
		s.rosapi(name, raw(f["args"]), respond)
		return
	}
	s.mu.Lock()
	svc, ok := s.services[name]
	s.mu.Unlock()
	if !ok {
		respond("Service "+name+" does not exist", false)
		return
	}
	respond(svc.fn(raw(f["args"])))
}

func (s *Server) rosapi(name string, args json.RawMessage, respond func(any, bool)) {
	var a struct {
		Topic, Service, Action, Type string
	}
	_ = json.Unmarshal(args, &a)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noRosapi {
		respond("Service "+name+" does not exist", false)
		return
	}
	switch strings.TrimPrefix(name, "/rosapi/") {
	case "topics":
		names, types := []string{}, []string{}
		for n, t := range s.topics {
			names, types = append(names, n), append(types, t.typ)
		}
		respond(map[string]any{"topics": names, "types": types}, true)
	case "publishers":
		respond(map[string]any{"publishers": orEmpty(s.topics[a.Topic].pubs)}, true)
	case "subscribers":
		respond(map[string]any{"subscribers": orEmpty(s.topics[a.Topic].subs)}, true)
	case "services":
		names := []string{"/rosapi/topics", "/rosapi/services"}
		for n := range s.services {
			names = append(names, n)
		}
		respond(map[string]any{"services": names}, true)
	case "service_type":
		respond(map[string]any{"type": s.services[a.Service].typ}, true)
	case "action_servers":
		names := []string{}
		for n := range s.actions {
			names = append(names, n)
		}
		respond(map[string]any{"action_servers": names}, true)
	case "action_type":
		if s.actionTypeKills {
			// rosapi raises and exits: this call is never answered, and from
			// here on none of its services exist.
			s.noRosapi = true
			return
		}
		respond(map[string]any{"type": s.actions[a.Action].typ}, true)
	case "get_ros_version":
		respond(map[string]any{"version": 2, "distro": s.distro}, true)
	case "message_details", "service_request_details", "action_goal_details":
		defs := s.types[strings.TrimPrefix(name, "/rosapi/")+"\x00"+a.Type]
		if defs == "" {
			defs = "[]"
		}
		respond(map[string]any{"typedefs": json.RawMessage(defs)}, true)
	default:
		respond("Service "+name+" does not exist", false)
	}
}

func orEmpty(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func (s *Server) goal(c *client, f map[string]any) {
	name, id := str(f, "action"), str(f, "id")
	result := func(values any, status int, ok bool) {
		c.send(map[string]any{"op": "action_result", "action": name,
			"values": values, "status": status, "result": ok, "id": id})
	}
	s.mu.Lock()
	act, ok := s.actions[name]
	cancel := make(chan struct{})
	if ok {
		s.running[id] = cancel
	}
	s.mu.Unlock()
	if !ok {
		// The real bridge waits a second for a server before saying this.
		time.Sleep(50 * time.Millisecond)
		result("No action server available", 0, false)
		return
	}
	wants, _ := f["feedback"].(bool)
	g := &Goal{Args: raw(f["args"]), Canceled: cancel, Feedback: func(values any) {
		if wants {
			c.send(map[string]any{"op": "action_feedback", "action": name, "values": values, "id": id})
		}
	}}
	status, values := act.fn(g)
	s.mu.Lock()
	delete(s.running, id)
	s.finished = append(s.finished, map[int]string{
		Succeeded: "succeeded", Canceled: "canceled", Aborted: "aborted"}[status])
	s.mu.Unlock()
	// A cancelled goal is `result: true` too: it has a result message.
	result(values, status, true)
}
