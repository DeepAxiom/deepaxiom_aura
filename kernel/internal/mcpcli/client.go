// Package mcpcli is an MCP *client*: it speaks to servers someone else runs.
//
// The node already had the other half — internal/mcpsrv projects this node's
// skills as tools for Claude Code, Cursor and friends. That direction makes
// aura a provider. This one makes it a consumer, and the consumer direction is
// what `aura guard` is built on: an agent's tool calls arrive here, pass the
// kernel's policy checkpoint, and only then reach the server that actually
// does the work.
//
// Two transports, because those are the two that exist in the wild:
//
//   - stdio — the server is a subprocess and JSON-RPC travels newline-delimited
//     over its stdin/stdout. This is how nearly every MCP server ships today.
//   - http — JSON-RPC over POST, MCP's Streamable HTTP. An `Accept` of
//     text/event-stream is offered because a compliant server may answer either
//     a single JSON body or an SSE stream to the same POST, and a client that
//     cannot read the second form breaks against servers that stream.
//
// And two eras (see internal/mcpwire), because a guard is pointed at whatever
// servers an operator already has. A server of the 2026-07-28 revision has no
// handshake and expects every request to carry its own version; one from before
// expects `initialize` first and may not survive being asked anything else. So
// before this client asks for anything it finds out which kind it has reached —
// see probe — and from then on speaks only that.
//
// What this deliberately does NOT do: interpret, filter or rewrite anything a
// server returns. Judgement about whether a call may happen belongs to the node
// policy and the executor, one layer up. A client that also decided things
// would be a second checkpoint, and the entire argument of this runtime is that
// there is exactly one.
package mcpcli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"aura/kernel/internal/mcpwire"
	"aura/kernel/internal/spec"
)

// legacyVersions are the handshake revisions this client can work with, newest
// first. It asks for the first and accepts any of them back: everything it
// sends after the handshake — tools/list, tools/call — has had the same shape
// since the oldest.
var legacyVersions = []string{mcpwire.V20251125, mcpwire.V20250618, mcpwire.V20250326, mcpwire.V20241105}

// maxBody bounds a single response. An MCP server is untrusted input: it may be
// a subprocess someone installed from a registry, and an unbounded read is a
// memory exhaustion primitive handed to whoever wrote it.
const maxBody = 8 << 20

// Tool is one tool as a server describes it.
type Tool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
	Annotations *Annotations    `json:"annotations,omitempty"`
}

// Annotations are the server's *hints* about what a tool does (MCP tool
// annotations). The naming in the spec is deliberate and worth preserving here:
// they are hints, not guarantees. A server asserts `readOnlyHint` the same way
// a skill asserts an inference attestation — the claim is useful, and it is
// still only a claim. Guard treats a missing or false `readOnlyHint` as "this
// acts on the world", which is the safe direction to be wrong in.
type Annotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
}

// ReadOnly reports whether the server claims this tool only reads.
//
// Absent annotations mean "unknown", and unknown resolves to false — a tool
// that has not said it is read-only is treated as one that writes. That default
// is the whole safety posture of `aura guard` in one line: an unannotated
// server gets its calls gated rather than waved through.
func (t Tool) ReadOnly() bool {
	if t.Annotations == nil || t.Annotations.ReadOnlyHint == nil {
		return false
	}
	if t.Annotations.DestructiveHint != nil && *t.Annotations.DestructiveHint {
		return false // contradictory hints resolve against the server
	}
	return *t.Annotations.ReadOnlyHint
}

// CallResult is a tool's answer.
type CallResult struct {
	Content           []Content       `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
}

// Text flattens the content blocks a human or a model will read.
func (r CallResult) Text() string {
	var b strings.Builder
	for _, c := range r.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

type Content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// ── JSON-RPC ────────────────────────────────────────────────────────

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int64           `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError is a server-side refusal. It is surfaced rather than flattened into
// a generic failure because "the server said no, and here is its reason" and
// "the transport broke" call for different responses from the operator.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
	// HTTPStatus is the status the error arrived under, over HTTP. The modern
	// revision sends several refusals as a 400 or a 404 with the JSON-RPC error
	// in the body, and the body is the part that says what happened.
	HTTPStatus int `json:"-"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("mcp error %d: %s", e.Code, e.Message) }

// HTTPError is an HTTP refusal with no JSON-RPC error in it: a proxy's 502, a
// 401 from something in front of the server, a legacy server's bare 400.
type HTTPError struct {
	Status int
	Body   string
	// Challenge is the WWW-Authenticate header of a 401 or 403, which is where
	// a protected server says how to get authorized.
	Challenge []string
}

func (e *HTTPError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("mcp server returned %d", e.Status)
	}
	return fmt.Sprintf("mcp server returned %d: %s", e.Status, e.Body)
}

// Authorizer supplies the bearer token a protected server asks for.
//
// It is an interface, and lives here rather than with the OAuth code that
// implements it, because this client's part in authorization is small and
// fixed: present what it is given, on every request, and say so when the
// server will not take it. Where a token comes from is not its business.
type Authorizer interface {
	// Token is the token to present now. Empty means there is none, and the
	// request goes without.
	Token(ctx context.Context) (string, error)
	// Refused is told that the server answered 401 or 403 to a request made
	// with the token used (empty if none was sent), and what its challenge
	// said. retry reports that a different token is now in hand, so the request
	// is worth sending once more. An error replaces the server's refusal as
	// what the caller is told.
	Refused(ctx context.Context, status int, challenge []string, used string) (retry bool, err error)
}

// errServerGone is a stdio server that is no longer there to answer.
var errServerGone = errors.New("mcp server has exited")

// errNotDiscovery is a reply to `server/discover` that is a result and is not
// a discovery result. A server that answers every method it does not know with
// an empty success exists, and it is a legacy one.
var errNotDiscovery = errors.New("the reply to server/discover is not a discovery result")

// frame is one message on its way out, with what each transport needs to send
// it: stdio writes the body and nothing else; HTTP also mirrors parts of it
// into headers.
type frame struct {
	id     int64 // 0 for a notification
	method string
	body   []byte

	// version is the MCP-Protocol-Version header. Empty sends none, which is
	// right for the one message that precedes any agreement: `initialize`.
	version string
	// modern adds the headers the 2026-07-28 revision requires on a request:
	// the method, the name of what is called, and any tool parameter the server
	// asked to have mirrored.
	modern  bool
	name    string
	mirrors []mirrored
	// abandon says whether a request the caller gave up on should be cancelled
	// at the server. Not for the handshake and not for the probe before it.
	abandon bool
}

// reply is what came back, and over HTTP the status it came back under.
type reply struct {
	body   []byte
	status int
}

// transport is the wire underneath. Both implementations are request/response
// at this level; SSE framing, when a server chooses it, is unwrapped in the
// http transport so the caller never sees the difference.
type transport interface {
	roundTrip(ctx context.Context, f frame) (reply, error)
	notify(ctx context.Context, f frame) error
	Close() error
}

// Client is a connection to one MCP server.
type Client struct {
	tr   transport
	mu   sync.Mutex
	next int64

	// Version is the protocol revision in use with this server, and Modern
	// whether it is one of those with no handshake. Both are settled once, when
	// the connection opens: which era a server belongs to is a fact about the
	// server, not about a request.
	Version string
	Modern  bool

	// ServerName and ServerVersion are what the server called itself. Recorded
	// because guard puts them in the skill manifest, which is what an operator
	// reads when deciding whether to trust a capability. They are the server's
	// own words and nothing here acts on them.
	ServerName    string
	ServerVersion string

	// mirrors holds, per tool, the parameters a modern HTTP server wants copied
	// into headers, as read from the tool's own schema by ListTools.
	mirrors  map[string][]mirror
	rejected []RejectedTool
}

// probeTimeout is how long a stdio server gets to answer the question "are you
// modern?". Silence is an answer — a legacy server may ignore anything that
// arrives before `initialize` — so this is the cost of meeting one that does.
// A var so tests need not wait it out.
var probeTimeout = 5 * time.Second

// DialStdio starts `command args...` and speaks JSON-RPC over its pipes.
//
// env is appended to the current environment rather than replacing it. That is
// the wrong default for a security boundary and the right one here: this
// package is a client, and the isolation decision belongs to --sandbox, which
// is the thing that actually makes the environment an allowlist. Two mechanisms
// that both half-scrub the environment produce a gap between them.
func DialStdio(ctx context.Context, command string, args []string, env []string) (*Client, error) {
	start := func() (*Client, error) {
		cmd := exec.Command(command, args...)
		if len(env) > 0 {
			cmd.Env = append(cmd.Environ(), env...)
		}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return nil, fmt.Errorf("stdin pipe: %w", err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, fmt.Errorf("stdout pipe: %w", err)
		}
		// stderr is drained to nowhere rather than left unread: a full pipe
		// blocks the child forever, and an MCP server that logs to stderr is
		// normal.
		stderr, err := cmd.StderrPipe()
		if err != nil {
			return nil, fmt.Errorf("stderr pipe: %w", err)
		}
		if err := cmd.Start(); err != nil {
			return nil, fmt.Errorf("start %s: %w", command, err)
		}
		go func() { _, _ = io.Copy(io.Discard, stderr) }()

		t := &stdioTransport{
			cmd: cmd, in: stdin,
			out:     bufio.NewReaderSize(stdout, 1<<16),
			pending: map[int64]chan rpcResponse{},
		}
		go t.read()
		return &Client{tr: t}, nil
	}

	c, err := start()
	if err != nil {
		return nil, err
	}

	// The question first, and not for long. What the answer means is the same
	// as over HTTP (see probe); what differs is that here a server can also say
	// nothing at all, or die of being asked.
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	settled, probeErr := c.probe(probeCtx)
	cancel()
	if settled {
		if probeErr != nil {
			_ = c.Close()
			return nil, probeErr
		}
		return c, nil
	}
	if ctx.Err() != nil {
		_ = c.Close()
		return nil, ctx.Err()
	}

	// Legacy, or not answering. A server that replied — with an ordinary error,
	// or with something that is not a discovery result — has shown it can take
	// a question it does not know, and the handshake goes to the same process.
	// One that went silent or exited gets a clean start: a legacy server is
	// entitled to treat a request before `initialize` as fatal, and some do, so
	// the handshake must not be the second thing such a process ever hears.
	var rpcErr *RPCError
	answered := errors.As(probeErr, &rpcErr) || errors.Is(probeErr, errNotDiscovery)
	if !answered {
		_ = c.Close()
		if c, err = start(); err != nil {
			return nil, err
		}
	}
	initErr := c.initialize(ctx)
	if initErr == nil {
		return c, nil
	}
	// The one case left: a modern server that was too slow to answer the probe
	// and has no `initialize` to fall back on. Asked again, without the short
	// deadline, it answers.
	if !answered && errors.As(initErr, &rpcErr) {
		if settled, err := c.probe(ctx); settled && err == nil {
			return c, nil
		}
	}
	_ = c.Close()
	return nil, initErr
}

// DialHTTP connects to an MCP server over Streamable HTTP.
func DialHTTP(ctx context.Context, url string, header http.Header) (*Client, error) {
	return DialHTTPAuth(ctx, url, header, nil)
}

// DialHTTPAuth is DialHTTP for a server that may want a bearer token. auth may
// be nil.
func DialHTTPAuth(ctx context.Context, url string, header http.Header, auth Authorizer) (*Client, error) {
	t := &httpTransport{url: url, header: header.Clone(), auth: auth,
		hc: &http.Client{Timeout: 120 * time.Second, CheckRedirect: checkRedirect}}
	c := &Client{tr: t}
	if err := c.open(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// open settles which era an HTTP server belongs to, then leaves the client
// ready to use.
func (c *Client) open(ctx context.Context) error {
	// The probe gets the same short patience as over stdio, for the same
	// reason: a legacy server may sit on a request it did not expect, and the
	// handshake it is waiting for should not have to wait out a full timeout.
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	settled, probeErr := c.probe(probeCtx)
	cancel()
	if settled {
		return probeErr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(probeErr, context.DeadlineExceeded) {
		if err := c.initialize(ctx); err != nil {
			return fmt.Errorf("%w (and it did not answer when asked as an MCP %s server)", err, mcpwire.Latest)
		}
		return nil
	}
	// A server that wants credentials has not said anything about its era, and
	// asking again with a handshake would get the same answer.
	var httpErr *HTTPError
	if errors.As(probeErr, &httpErr) &&
		(httpErr.Status == http.StatusUnauthorized || httpErr.Status == http.StatusForbidden) {
		return probeErr
	}
	// Neither a JSON-RPC answer nor an HTTP one: nothing is listening, or the
	// caller ran out of time. A handshake would meet the same wall.
	var rpcErr *RPCError
	if !errors.As(probeErr, &httpErr) && !errors.As(probeErr, &rpcErr) && !errors.Is(probeErr, errNotDiscovery) {
		return probeErr
	}
	if err := c.initialize(ctx); err != nil {
		return fmt.Errorf("%w (asked first as an MCP %s server: %v)", err, mcpwire.Latest, probeErr)
	}
	return nil
}

// probe asks `server/discover`, which every modern server must answer, and
// reports whether the reply settled the era.
//
// A modern server answers it, or refuses it in a way that can be told apart:
// the modern revision defines its own error codes, and a refusal that carries
// one came from a server that understood the request — so a version mismatch
// is retried with a version the server names, and is never mistaken for "this
// server is legacy". Anything else — a bare 400, "method not found", an empty
// success — is a server that wants its handshake. Which error a legacy server
// picks is its own business, and nothing here depends on it.
//
// settled with a nil error: the client is ready, and modern. settled with an
// error: the server is modern and cannot be used. Not settled: the handshake is
// next, and err says why the probe did not take.
func (c *Client) probe(ctx context.Context) (settled bool, err error) {
	try := mcpwire.Modern[0]
	for attempt := 0; attempt < 2; attempt++ {
		var disc struct {
			SupportedVersions []string `json:"supportedVersions"`
			Meta              struct {
				ServerInfo serverInfo `json:"io.modelcontextprotocol/serverInfo"`
			} `json:"_meta"`
		}
		raw, err := c.send(ctx, mcpwire.MethodDiscover, map[string]any{}, sendOpts{modern: true, version: try})
		if err == nil {
			_ = json.Unmarshal(raw, &disc)
			if len(disc.SupportedVersions) == 0 {
				return false, errNotDiscovery
			}
			if v := mcpwire.Pick(mcpwire.Modern, disc.SupportedVersions); v != "" {
				c.Modern, c.Version = true, v
				c.ServerName, c.ServerVersion = disc.Meta.ServerInfo.Name, disc.Meta.ServerInfo.Version
				return true, nil
			}
			// A modern server with no modern revision in common. If it also
			// keeps a handshake this client knows, that is the way in.
			if mcpwire.Pick(legacyVersions, disc.SupportedVersions) != "" {
				return false, &RPCError{Code: mcpwire.CodeUnsupportedProtocolVersion,
					Message: fmt.Sprintf("no modern revision in common (the server has %v)", disc.SupportedVersions)}
			}
			return true, noCommonVersion(disc.SupportedVersions)
		}
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) || !mcpwire.IsModernError(rpcErr.Code) {
			return false, err
		}
		if rpcErr.Code != mcpwire.CodeUnsupportedProtocolVersion {
			// A modern server that understood the probe and refused it for
			// something other than its version. Falling back to a handshake
			// it does not have would only hide what it said.
			return true, fmt.Errorf("the server speaks the modern protocol and refused the probe: %w", err)
		}
		var data struct {
			Supported []string `json:"supported"`
		}
		_ = json.Unmarshal(rpcErr.Data, &data)
		if v := mcpwire.Pick(mcpwire.Modern, data.Supported); v != "" && v != try {
			try = v
			continue
		}
		if mcpwire.Pick(legacyVersions, data.Supported) != "" {
			return false, err
		}
		return true, noCommonVersion(data.Supported)
	}
	return true, fmt.Errorf("the server refused every protocol version it advertised")
}

func noCommonVersion(theirs []string) error {
	return fmt.Errorf("no MCP protocol version in common: this client speaks %v and %v, the server %v",
		mcpwire.Modern, legacyVersions, theirs)
}

type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

func (c *Client) Close() error { return c.tr.Close() }

func (c *Client) id() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next++
	return c.next
}

// sendOpts is how one request is stamped. call fills it from what the
// connection settled on; the probe and the handshake, which happen before
// anything is settled, say it themselves.
type sendOpts struct {
	modern  bool
	version string
	name    string
	mirrors []mirrored
	abandon bool
}

// call sends a request in the era this connection settled on.
func (c *Client) call(ctx context.Context, method string, params map[string]any, name string, mirrors []mirrored) (json.RawMessage, error) {
	return c.send(ctx, method, params, sendOpts{
		modern: c.Modern, version: c.Version, name: name, mirrors: mirrors, abandon: true,
	})
}

// send writes one request and returns its result.
func (c *Client) send(ctx context.Context, method string, params map[string]any, o sendOpts) (json.RawMessage, error) {
	if o.modern {
		// A modern request introduces itself every time: there was no
		// handshake in which it could have. No capabilities are declared
		// because this client has none to offer a server — it cannot ask a
		// person a question or run a model on the server's behalf — and a
		// server may not ask for what was not declared.
		meta, _ := params["_meta"].(map[string]any)
		if meta == nil {
			meta = map[string]any{}
		}
		meta[mcpwire.MetaProtocolVersion] = o.version
		meta[mcpwire.MetaClientCapabilities] = map[string]any{}
		meta[mcpwire.MetaClientInfo] = clientInfo()
		params["_meta"] = meta
	}
	id := c.id()
	body, err := json.Marshal(rpcRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	rep, err := c.tr.roundTrip(ctx, frame{
		id: id, method: method, body: body, version: o.version,
		modern: o.modern, name: o.name, mirrors: o.mirrors, abandon: o.abandon,
	})
	if err != nil {
		return nil, err
	}
	var resp rpcResponse
	if err := json.Unmarshal(rep.body, &resp); err != nil {
		return nil, fmt.Errorf("%s: malformed response: %w", method, err)
	}
	if resp.Error != nil {
		resp.Error.HTTPStatus = rep.status
		return nil, resp.Error
	}
	return resp.Result, nil
}

func clientInfo() map[string]any {
	return map[string]any{"name": "aura", "version": spec.Version}
}

// initialize is the legacy handshake.
func (c *Client) initialize(ctx context.Context) error {
	var res struct {
		ProtocolVersion string     `json:"protocolVersion"`
		ServerInfo      serverInfo `json:"serverInfo"`
	}
	raw, err := c.send(ctx, mcpwire.MethodInitialize, map[string]any{
		"protocolVersion": mcpwire.LatestLegacy,
		"capabilities":    map[string]any{},
		"clientInfo":      clientInfo(),
	}, sendOpts{})
	if err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	if len(raw) == 0 || json.Unmarshal(raw, &res) != nil {
		return fmt.Errorf("initialize: empty or malformed result")
	}
	// The server answers with the revision it will speak, which need not be the
	// one asked for. One this client does not know is a reason to stop: the
	// handshake's own rule is to disconnect rather than guess.
	version := res.ProtocolVersion
	if version == "" {
		version = mcpwire.V20241105 // from before a server had to say
	}
	known := false
	for _, v := range legacyVersions {
		known = known || v == version
	}
	if !known {
		return fmt.Errorf("initialize: the server speaks MCP %s, and this client speaks %v", version, legacyVersions)
	}
	c.Modern, c.Version = false, version
	c.ServerName, c.ServerVersion = res.ServerInfo.Name, res.ServerInfo.Version

	// The spec requires this notification after a successful initialize. A
	// server that gates tools/list on it answers an empty catalog without it,
	// which reads as "this server has no tools" — a confusing way to fail.
	n, _ := json.Marshal(rpcRequest{JSONRPC: "2.0", Method: mcpwire.MethodInitialized})
	_ = c.tr.notify(ctx, frame{method: mcpwire.MethodInitialized, body: n, version: version})
	return nil
}

// ListTools returns the server's catalog, following pagination to the end.
//
// Against a modern server over HTTP, a tool whose schema asks for a parameter
// to be mirrored into a header in a way the protocol does not allow is left
// out, and Rejected says which and why. That is the protocol's rule, and the
// reason for it is the same as for every other header check: a header that
// could mean two things is a way to show a gateway one request and send the
// server another.
func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	var all []Tool
	cursor := ""
	for {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var res struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		raw, err := c.call(ctx, mcpwire.MethodToolsList, params, "", nil)
		if err != nil {
			return nil, err
		}
		if len(raw) == 0 {
			return nil, fmt.Errorf("tools/list: empty result")
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, fmt.Errorf("tools/list: malformed result: %w", err)
		}
		all = append(all, res.Tools...)
		if res.NextCursor == "" || len(res.Tools) == 0 {
			break
		}
		cursor = res.NextCursor
		if len(all) > 4096 {
			break // a server paginating forever does not get to spin us
		}
	}
	if !c.mirrorsHeaders() {
		return all, nil
	}
	kept := make([]Tool, 0, len(all))
	mirrors := map[string][]mirror{}
	var rejected []RejectedTool
	for _, t := range all {
		m, err := mirrorsOf(t.InputSchema)
		if err != nil {
			rejected = append(rejected, RejectedTool{Name: t.Name, Reason: err.Error()})
			continue
		}
		if len(m) > 0 {
			mirrors[t.Name] = m
		}
		kept = append(kept, t)
	}
	c.mu.Lock()
	c.mirrors, c.rejected = mirrors, rejected
	c.mu.Unlock()
	return kept, nil
}

// mirrorsHeaders reports whether this connection is one where tool parameters
// are mirrored into headers: a modern server, over HTTP. Over stdio there are
// no headers, and before 2026-07-28 there was no such rule.
func (c *Client) mirrorsHeaders() bool {
	_, overHTTP := c.tr.(*httpTransport)
	return overHTTP && c.Modern
}

// RejectedTool is a tool ListTools left out, and why.
type RejectedTool struct {
	Name   string
	Reason string
}

// Rejected returns the tools the last ListTools left out.
func (c *Client) Rejected() []RejectedTool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]RejectedTool(nil), c.rejected...)
}

// maxStateRetries bounds how often a server may answer a call with "not yet,
// ask again" before this client stops asking.
const maxStateRetries = 8

// InputRequiredError is a tool that stopped to ask the client for something —
// a question for a person, a completion from a model — that this client did not
// offer and cannot give.
type InputRequiredError struct {
	Tool  string
	Asked []string // the methods the server wanted answered
}

func (e *InputRequiredError) Error() string {
	return fmt.Sprintf("tool %q needs input from its caller (%s), which a guarded call has no way to give",
		e.Tool, strings.Join(e.Asked, ", "))
}

// CallTool invokes one tool. A tool that fails *within* MCP semantics comes
// back as a CallResult with IsError set, not as a Go error: the distinction is
// between "the tool ran and reported a problem" (the model should see it) and
// "the call never happened" (the operator should).
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (*CallResult, error) {
	if args == nil {
		args = map[string]any{}
	}
	var mirrors []mirrored
	if c.mirrorsHeaders() {
		c.mu.Lock()
		wanted := c.mirrors[name]
		c.mu.Unlock()
		mirrors = mirrorValues(wanted, args)
	}
	params := map[string]any{"name": name, "arguments": args}
	for attempt := 0; ; attempt++ {
		raw, err := c.call(ctx, mcpwire.MethodToolsCall, params, name, mirrors)
		if err != nil {
			return nil, err
		}
		if len(raw) == 0 {
			return nil, fmt.Errorf("tools/call: empty result")
		}
		var kind struct {
			ResultType    string `json:"resultType"`
			InputRequests map[string]struct {
				Method string `json:"method"`
			} `json:"inputRequests"`
			RequestState *string `json:"requestState"`
		}
		if err := json.Unmarshal(raw, &kind); err != nil {
			return nil, fmt.Errorf("tools/call: malformed result: %w", err)
		}
		switch kind.ResultType {
		case "", mcpwire.ResultComplete: // absent is a legacy server, and complete
			var res CallResult
			if err := json.Unmarshal(raw, &res); err != nil {
				return nil, fmt.Errorf("tools/call: malformed result: %w", err)
			}
			return &res, nil
		case mcpwire.ResultInputRequired:
			if len(kind.InputRequests) > 0 {
				e := &InputRequiredError{Tool: name}
				for _, r := range kind.InputRequests {
					e.Asked = append(e.Asked, r.Method)
				}
				return nil, e
			}
			// Nothing asked of the client: the server only wants the request
			// again, with the state it handed back. The state is the server's;
			// it is returned exactly as it came and never looked at.
			if attempt >= maxStateRetries {
				return nil, fmt.Errorf("tools/call: the server asked for %q again %d times and never finished", name, attempt)
			}
			if kind.RequestState != nil {
				params["requestState"] = *kind.RequestState
			} else {
				delete(params, "requestState")
			}
		default:
			return nil, fmt.Errorf("tools/call: the server sent a result of a type this client does not know (%q)", kind.ResultType)
		}
	}
}

// ── stdio transport ─────────────────────────────────────────────────

type stdioTransport struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader

	mu      sync.Mutex
	pending map[int64]chan rpcResponse
	closed  bool
}

// read demultiplexes the server's output. One goroutine owns the reader, so
// concurrent callers never interleave reads of a half-written line.
func (t *stdioTransport) read() {
	for {
		line, err := t.out.ReadBytes('\n')
		if len(line) > 0 {
			var resp rpcResponse
			if json.Unmarshal(bytes.TrimSpace(line), &resp) == nil && resp.ID != 0 {
				t.mu.Lock()
				ch, ok := t.pending[resp.ID]
				delete(t.pending, resp.ID)
				t.mu.Unlock()
				if ok {
					ch <- resp
				}
			}
		}
		if err != nil {
			t.fail()
			return
		}
	}
}

// fail releases every caller blocked on a server that has stopped answering,
// rather than leaving them on a context deadline apiece.
func (t *stdioTransport) fail() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	for id, ch := range t.pending {
		close(ch)
		delete(t.pending, id)
	}
}

func (t *stdioTransport) roundTrip(ctx context.Context, f frame) (reply, error) {
	ch := make(chan rpcResponse, 1)
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return reply{}, errServerGone
	}
	t.pending[f.id] = ch
	t.mu.Unlock()

	if err := t.write(f.body); err != nil {
		t.mu.Lock()
		delete(t.pending, f.id)
		t.mu.Unlock()
		return reply{}, err
	}
	select {
	case <-ctx.Done():
		t.mu.Lock()
		delete(t.pending, f.id)
		t.mu.Unlock()
		// Over HTTP, hanging up is the cancellation. Here there is nothing to
		// hang up, so the server is told — or it goes on doing work nobody is
		// waiting for.
		if f.abandon {
			n, _ := json.Marshal(rpcRequest{JSONRPC: "2.0", Method: mcpwire.MethodCancelled,
				Params: map[string]any{"requestId": f.id, "reason": "the caller stopped waiting"}})
			_ = t.write(n)
		}
		return reply{}, ctx.Err()
	case resp, ok := <-ch:
		if !ok {
			return reply{}, fmt.Errorf("%w: it closed the connection", errServerGone)
		}
		raw, err := json.Marshal(resp)
		return reply{body: raw}, err
	}
}

func (t *stdioTransport) notify(_ context.Context, f frame) error { return t.write(f.body) }

func (t *stdioTransport) write(body []byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return errServerGone
	}
	if _, err := t.in.Write(append(body, '\n')); err != nil {
		return fmt.Errorf("write to mcp server: %w", err)
	}
	return nil
}

func (t *stdioTransport) Close() error {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	_ = t.in.Close()
	if t.cmd != nil && t.cmd.Process != nil {
		_ = t.cmd.Process.Kill()
		_, _ = t.cmd.Process.Wait()
	}
	return nil
}

// ── http transport ──────────────────────────────────────────────────

type httpTransport struct {
	url    string
	header http.Header
	hc     *http.Client
	// auth supplies a bearer token, when the server is one that wants it.
	auth Authorizer

	// session is the id a legacy server handed out with its handshake, to be
	// presented on everything after it. The modern revision has no such thing.
	mu      sync.Mutex
	session string
}

// carriesToken marks a request that presents a token from the Authorizer.
type carriesToken struct{}

// checkRedirect follows a redirect as any client would — unless the request
// carries a token. A token was issued for one address; a redirect is the server
// at that address, or something answering in its place, naming another. The
// response is handed back as it is, and reported.
func checkRedirect(_ *http.Request, via []*http.Request) error {
	if via[0].Context().Value(carriesToken{}) != nil {
		return http.ErrUseLastResponse
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

// authorize puts the Authorizer's token on a request and returns the request
// to send, with the token it carries.
func (t *httpTransport) authorize(req *http.Request) (*http.Request, string, error) {
	if t.auth == nil {
		return req, "", nil
	}
	token, err := t.auth.Token(req.Context())
	if err != nil {
		return nil, "", fmt.Errorf("no token to present to the mcp server: %w", err)
	}
	if token == "" {
		return req, "", nil
	}
	// In the header, on every request, and never in the address.
	req.Header.Set("Authorization", "Bearer "+token)
	return req.WithContext(context.WithValue(req.Context(), carriesToken{}, true)), token, nil
}

// request builds the POST for a frame. The second result is the token it
// carries, if any.
func (t *httpTransport) request(ctx context.Context, f frame) (*http.Request, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(f.body))
	if err != nil {
		return nil, "", err
	}
	for k, v := range t.header {
		req.Header[k] = v
	}
	req, token, err := t.authorize(req)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	// Both forms are accepted because Streamable HTTP lets the server pick.
	req.Header.Set("Accept", "application/json, text/event-stream")
	if f.version != "" {
		req.Header.Set(mcpwire.HeaderProtocolVersion, f.version)
	}
	if f.modern {
		// What the body says, said again where a proxy can read it. The server
		// refuses a request whose headers and body disagree, so these are
		// derived from the body's own values and from nothing else.
		req.Header.Set(mcpwire.HeaderMethod, f.method)
		if f.name != "" {
			req.Header.Set(mcpwire.HeaderName, mcpwire.EncodeHeaderValue(f.name))
		}
		for _, m := range f.mirrors {
			req.Header.Set(mcpwire.HeaderParamPrefix+m.header, mcpwire.EncodeHeaderValue(m.value))
		}
		return req, token, nil
	}
	t.mu.Lock()
	session := t.session
	t.mu.Unlock()
	if session != "" {
		req.Header.Set(mcpwire.HeaderSession, session)
	}
	return req, token, nil
}

// roundTrip sends a request, and sends it once more if the server refused the
// token and the Authorizer has since got another. Once: a server that refuses
// a token it was just issued is not going to be argued round.
func (t *httpTransport) roundTrip(ctx context.Context, f frame) (reply, error) {
	rep, used, err := t.once(ctx, f)
	var refused *HTTPError
	if t.auth == nil || !errors.As(err, &refused) ||
		(refused.Status != http.StatusUnauthorized && refused.Status != http.StatusForbidden) {
		return rep, err
	}
	retry, authErr := t.auth.Refused(ctx, refused.Status, refused.Challenge, used)
	if authErr != nil {
		return reply{}, fmt.Errorf("%w (the server answered %d)", authErr, refused.Status)
	}
	if !retry {
		return rep, err
	}
	rep, _, err = t.once(ctx, f)
	return rep, err
}

func (t *httpTransport) once(ctx context.Context, f frame) (reply, string, error) {
	req, used, err := t.request(ctx, f)
	if err != nil {
		return reply{}, "", err
	}
	rep, err := t.exchange(ctx, f, req)
	return rep, used, err
}

func (t *httpTransport) exchange(ctx context.Context, f frame, req *http.Request) (reply, error) {
	resp, err := t.hc.Do(req)
	if err != nil {
		t.abandoned(ctx, f)
		return reply{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		t.abandoned(ctx, f)
		return reply{}, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return reply{}, &HTTPError{Status: resp.StatusCode,
			Body: "a redirect to " + resp.Header.Get("Location") +
				", not followed: a token is presented to the address it was issued for and to no other"}
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		unwrapped, err := sseData(raw)
		if err != nil && resp.StatusCode < 400 {
			return reply{}, err
		}
		if err == nil {
			raw = unwrapped
		}
	}
	if resp.StatusCode >= 400 {
		// A refusal with a JSON-RPC error in it is the server speaking, and
		// the error is passed on as one. Without it, the status is all there
		// is. The exception is a refusal about credentials — a 401, or a 403
		// that carries a challenge: that is said in HTTP whatever the body
		// holds, and the challenge is the part that matters.
		challenge := resp.Header.Values("WWW-Authenticate")
		aboutCredentials := resp.StatusCode == http.StatusUnauthorized ||
			(resp.StatusCode == http.StatusForbidden && len(challenge) > 0)
		var probe rpcResponse
		if !aboutCredentials && json.Unmarshal(raw, &probe) == nil && probe.Error != nil {
			return reply{body: raw, status: resp.StatusCode}, nil
		}
		body := strings.TrimSpace(string(raw))
		if len(body) > 512 {
			body = body[:512] + "…"
		}
		return reply{}, &HTTPError{Status: resp.StatusCode, Body: body, Challenge: challenge}
	}
	if f.method == mcpwire.MethodInitialize {
		if id := resp.Header.Get(mcpwire.HeaderSession); id != "" {
			t.mu.Lock()
			t.session = id
			t.mu.Unlock()
		}
	}
	return reply{body: raw, status: resp.StatusCode}, nil
}

// abandoned tells a legacy server that nobody is waiting for a request any
// more.
//
// The two eras mean opposite things by a dropped connection. In the modern
// revision it is the cancellation, and by the time this runs it has already
// been said. The revisions before it tell a server not to read anything into a
// drop — connections drop — and ask the client to send the notification. It is
// sent off the caller's time: the caller has stopped waiting, and should not
// start again for a courtesy.
func (t *httpTransport) abandoned(ctx context.Context, f frame) {
	if ctx.Err() == nil || !f.abandon || f.modern {
		return
	}
	body, err := json.Marshal(rpcRequest{JSONRPC: "2.0", Method: mcpwire.MethodCancelled,
		Params: map[string]any{"requestId": f.id, "reason": "the caller stopped waiting"}})
	if err != nil {
		return
	}
	go func() {
		_ = t.notify(context.Background(), frame{method: mcpwire.MethodCancelled, body: body, version: f.version})
	}()
}

// notifyTimeout bounds a fire-and-forget message. A notification has no reply
// to wait for — the spec has the server answer 202 and move on — so a server
// that holds the connection open instead must not be able to stall the client
// for its full request timeout. Without this bound, one badly-behaved server
// turned `initialize` into a two-minute hang.
// A var rather than a const so the test for this can run in milliseconds
// instead of waiting the real bound out.
var notifyTimeout = 10 * time.Second

func (t *httpTransport) notify(ctx context.Context, f frame) error {
	ctx, cancel := context.WithTimeout(ctx, notifyTimeout)
	defer cancel()
	req, _, err := t.request(ctx, f)
	if err != nil {
		return err
	}
	resp, err := t.hc.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	return resp.Body.Close()
}

// Close ends a legacy session the server handed out, as that revision asks a
// client to. A modern connection holds nothing to end.
func (t *httpTransport) Close() error {
	t.mu.Lock()
	session := t.session
	t.session = ""
	t.mu.Unlock()
	if session == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, t.url, nil)
	if err != nil {
		return nil
	}
	for k, v := range t.header {
		req.Header[k] = v
	}
	if authorized, _, err := t.authorize(req); err == nil {
		req = authorized
	}
	req.Header.Set(mcpwire.HeaderSession, session)
	if resp, err := t.hc.Do(req); err == nil {
		_ = resp.Body.Close() // a 405 is a server that does not end sessions this way
	}
	return nil
}

// sseData pulls the last JSON-RPC message out of an SSE body.
//
// The last one, not the first: a server may emit progress notifications ahead
// of the result, and those carry no id. Taking the final data frame that parses
// as a response with an id is what survives that.
func sseData(raw []byte) ([]byte, error) {
	var last []byte
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64<<10), maxBody)
	var cur bytes.Buffer
	flush := func() {
		if cur.Len() == 0 {
			return
		}
		b := append([]byte(nil), cur.Bytes()...)
		var probe rpcResponse
		if json.Unmarshal(b, &probe) == nil && probe.ID != 0 {
			last = b
		}
		cur.Reset()
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "data:"):
			cur.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	flush()
	if last == nil {
		return nil, fmt.Errorf("no JSON-RPC response in the event stream")
	}
	return last, nil
}
