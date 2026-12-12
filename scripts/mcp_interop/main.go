// Command mcp_interop is the other end of AURA's two MCP borders, built on the
// official Go SDK rather than on AURA's own reading of the specification.
//
// The kernel's tests exercise its MCP client and its MCP server against fakes
// written from the same reading of the specification as the code under test.
// That proves the two halves of this repository agree with each other, which is
// the cheap half. This program is somebody else's implementation, in four
// roles:
//
//	mcp_interop serve-http      --addr 127.0.0.1:9401 --era modern|legacy|both
//	mcp_interop serve-stdio     --era modern|legacy|both
//	mcp_interop serve-protected --addr 127.0.0.1:9405 --era modern|legacy
//	mcp_interop client --url http://localhost:9080/mcp --version 2026-07-28 --calls '[…]'
//
// The servers are what `aura guard` is pointed at — the protected one asks for
// OAuth first (see protected.go for which half of that is the SDK's) — and the
// client is what talks to a node's /mcp. scripts/mcp_interop_check.py drives
// all of them against a real node and says what it saw.
//
// It has its own go.mod on purpose: the kernel does not use this SDK, and a
// test fixture is no reason for its dependency set to grow.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const modernFloor = "2026-07-28"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "serve-http":
		serveHTTP(os.Args[2:])
	case "serve-stdio":
		serveStdio(os.Args[2:])
	case "serve-protected":
		serveProtected(os.Args[2:])
	case "client":
		runClient(os.Args[2:])
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: mcp_interop serve-http|serve-stdio|serve-protected|client [flags]")
	os.Exit(2)
}

func die(err error) {
	fmt.Fprintln(os.Stderr, "mcp_interop:", err)
	os.Exit(1)
}

// ── the servers ──────────────────────────────────────────────────────

// versionsFor narrows what the SDK serves to one era. "both" is the SDK's own
// default: every revision it knows.
func versionsFor(era string) []string {
	var out []string
	for _, v := range mcp.SupportedProtocolVersions() {
		modern := v >= modernFloor
		if era == "both" || (era == "modern") == modern {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		die(fmt.Errorf("--era must be modern, legacy or both, got %q", era))
	}
	return out
}

type echoIn struct {
	Text string `json:"text" jsonschema:"the text to send back"`
}

type echoOut struct {
	Text string `json:"text"`
}

// seen is what the `where` tool reports about the request that reached it —
// the part of an exchange only the server can testify to.
type seen struct {
	Protocol     string `json:"protocol"`      // the revision this call was served under
	Transport    string `json:"transport"`     // http or stdio
	Session      bool   `json:"session"`       // the call presented an Mcp-Session-Id
	MethodHeader string `json:"method_header"` // Mcp-Method, as received
	NameHeader   string `json:"name_header"`   // Mcp-Name, as received
	RegionHeader string `json:"region_header"` // Mcp-Param-Region, as received (still encoded)
	Region       string `json:"region"`        // the argument in the body
	Client       string `json:"client"`        // who the caller said it was
}

// whereSchema marks one argument for mirroring into a header, the way a server
// behind a routing proxy would. Written out rather than inferred from a Go
// type: the annotation is the thing under test.
const whereSchema = `{
  "type": "object",
  "properties": {
    "region": {"type": "string", "x-mcp-header": "Region"},
    "note":   {"type": "string"}
  },
  "required": ["region"]
}`

// stopped counts the `slow` calls this process was told to abandon — by a
// dropped connection or by a cancellation notice, whichever its transport and
// revision use. It is the only way a server can testify to a call that never
// returned anything.
var stopped atomic.Int64

type stoppedOut struct {
	Stopped int64 `json:"stopped"`
}

func newServer(era, transport string) *mcp.Server {
	s := mcp.NewServer(
		&mcp.Implementation{Name: "interop-" + era + "-" + transport, Version: "1.0.0"},
		&mcp.ServerOptions{SupportedProtocolVersions: versionsFor(era)},
	)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "echo",
		Description: "Send the text back.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, echoOut, error) {
		return nil, echoOut{Text: in.Text}, nil
	})

	// No annotations at all, which is what most servers ship: guard has to
	// treat it as something that acts on the world.
	mcp.AddTool(s, &mcp.Tool{
		Name:        "write_note",
		Description: "Pretend to write a note somewhere.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, echoOut, error) {
		return nil, echoOut{Text: "wrote: " + in.Text}, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "slow",
		Description: "Take twenty seconds, unless told to stop.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, echoOut, error) {
		select {
		case <-ctx.Done():
			stopped.Add(1)
			return nil, echoOut{}, ctx.Err()
		case <-time.After(20 * time.Second):
			return nil, echoOut{Text: "finished"}, nil
		}
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "stopped",
		Description: "Report how many slow calls this server was told to abandon.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, stoppedOut, error) {
		return nil, stoppedOut{Stopped: stopped.Load()}, nil
	})

	s.AddTool(&mcp.Tool{
		Name:        "where",
		Description: "Report what this server saw of the request that called it.",
		InputSchema: json.RawMessage(whereSchema),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct {
			Region string `json:"region"`
		}
		_ = json.Unmarshal(req.Params.Arguments, &args)
		out := seen{Protocol: req.ProtocolVersion(), Transport: transport, Region: args.Region}
		if ci := req.ClientInfo(); ci != nil {
			out.Client = ci.Name
		}
		if req.Extra != nil && req.Extra.Header != nil {
			h := req.Extra.Header
			out.Session = h.Get("Mcp-Session-Id") != ""
			out.MethodHeader = h.Get("Mcp-Method")
			out.NameHeader = h.Get("Mcp-Name")
			out.RegionHeader = h.Get("Mcp-Param-Region")
		}
		raw, _ := json.Marshal(out)
		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: string(raw)}},
			StructuredContent: json.RawMessage(raw),
		}, nil
	})
	return s
}

func serveHTTP(args []string) {
	fs := flag.NewFlagSet("serve-http", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:9401", "listen address")
	era := fs.String("era", "modern", "modern, legacy or both")
	_ = fs.Parse(args)

	s := newServer(*era, "http")
	// The modern revision is served by the SDK only in stateless mode, and a
	// legacy server of the kind most deployments still run keeps sessions.
	//
	// PropagateRequestCancellation is the SDK's opt-in for the modern
	// revision's rule that a dropped connection cancels the call: without it
	// the SDK notices the client leaving and lets the tool run on regardless.
	// It is set here because the question this fixture answers is whether
	// AURA drops the connection — which only a server that is listening for
	// that can say. A server left at the SDK's default is not stopped by any
	// client, AURA included.
	h := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: *era != "legacy", PropagateRequestCancellation: true},
	)
	mux := http.NewServeMux()
	mux.Handle("/mcp", h)
	mux.HandleFunc("/ready", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		die(err)
	}
}

func serveStdio(args []string) {
	fs := flag.NewFlagSet("serve-stdio", flag.ExitOnError)
	era := fs.String("era", "modern", "modern, legacy or both")
	_ = fs.Parse(args)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Run returns when the client closes the pipe, which is how a stdio server
	// is told to go away.
	_ = newServer(*era, "stdio").Run(ctx, &mcp.StdioTransport{})
}

// ── the client ───────────────────────────────────────────────────────

type call struct {
	Tool string         `json:"tool"`
	Args map[string]any `json:"args"`
	// AbandonAfterMS, when set, walks away from the call that long after
	// making it — the way an agent does when its user presses stop.
	AbandonAfterMS int `json:"abandon_after_ms,omitempty"`
}

type callOut struct {
	Tool    string `json:"tool"`
	Text    string `json:"text,omitempty"`
	IsError bool   `json:"is_error,omitempty"`
	Error   string `json:"error,omitempty"`
}

// report is everything the driver asserts on, printed as one JSON document.
type report struct {
	Asked      string    `json:"asked"`
	Negotiated string    `json:"negotiated,omitempty"`
	Server     string    `json:"server,omitempty"`
	Methods    []string  `json:"methods"` // every JSON-RPC method put on the wire, in order
	HTTP       []string  `json:"http"`    // every HTTP exchange: "POST 200"
	Tools      []string  `json:"tools,omitempty"`
	Calls      []callOut `json:"calls,omitempty"`
	Error      string    `json:"error,omitempty"`
}

// tap carries the node's token and writes down what the SDK actually sent. The
// SDK reports which revision it ended up on; this is the independent witness of
// how it got there — whether an `initialize` ever crossed the wire.
type tap struct {
	token string
	mu    sync.Mutex
	rep   *report
}

func (t *tap) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.token != "" {
		r.Header.Set("Authorization", "Bearer "+t.token)
	}
	var method string
	if r.Body != nil {
		raw, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			return nil, err
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var msg struct {
			Method string `json:"method"`
		}
		if json.Unmarshal(raw, &msg) == nil {
			method = msg.Method
		}
	}
	resp, err := http.DefaultTransport.RoundTrip(r)
	t.mu.Lock()
	defer t.mu.Unlock()
	if method != "" {
		t.rep.Methods = append(t.rep.Methods, method)
	}
	if err != nil {
		t.rep.HTTP = append(t.rep.HTTP, r.Method+" failed")
		return nil, err
	}
	t.rep.HTTP = append(t.rep.HTTP, fmt.Sprintf("%s %d", r.Method, resp.StatusCode))
	return resp, nil
}

func runClient(args []string) {
	fs := flag.NewFlagSet("client", flag.ExitOnError)
	url := fs.String("url", "http://localhost:9080/mcp", "the MCP endpoint")
	version := fs.String("version", "", "protocol revision to ask for (default: the SDK's newest)")
	callsJSON := fs.String("calls", "[]", `tool calls to make, as JSON: [{"tool": "...", "args": {...}}]`)
	timeout := fs.Duration("timeout", 60*time.Second, "how long the whole exchange may take")
	_ = fs.Parse(args)

	var calls []call
	if err := json.Unmarshal([]byte(*callsJSON), &calls); err != nil {
		die(fmt.Errorf("--calls: %w", err))
	}

	rep := &report{Asked: *version, Methods: []string{}, HTTP: []string{}}
	t := &tap{token: strings.TrimSpace(os.Getenv("AURA_TOKEN")), rep: rep}
	finish := func(err error) {
		t.mu.Lock()
		defer t.mu.Unlock()
		if err != nil {
			rep.Error = err.Error()
		}
		out, _ := json.Marshal(rep)
		fmt.Println(string(out))
		if err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	c := mcp.NewClient(&mcp.Implementation{Name: "interop-client", Version: "1.0.0"}, nil)
	cs, err := c.Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: *url, HTTPClient: &http.Client{Transport: t}},
		&mcp.ClientSessionOptions{ProtocolVersion: *version})
	if err != nil {
		finish(fmt.Errorf("connect: %w", err))
	}
	if init := cs.InitializeResult(); init != nil {
		rep.Negotiated = init.ProtocolVersion
		if init.ServerInfo != nil {
			rep.Server = init.ServerInfo.Name
		}
	}

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		finish(fmt.Errorf("tools/list: %w", err))
	}
	for _, tool := range tools.Tools {
		rep.Tools = append(rep.Tools, tool.Name)
	}

	for _, want := range calls {
		out := callOut{Tool: want.Tool}
		callCtx, stop := ctx, context.CancelFunc(func() {})
		if want.AbandonAfterMS > 0 {
			callCtx, stop = context.WithTimeout(ctx, time.Duration(want.AbandonAfterMS)*time.Millisecond)
		}
		res, err := cs.CallTool(callCtx, &mcp.CallToolParams{Name: want.Tool, Arguments: want.Args})
		stop()
		if err != nil {
			out.Error = err.Error()
		} else {
			out.IsError = res.IsError
			var parts []string
			for _, part := range res.Content {
				if txt, ok := part.(*mcp.TextContent); ok {
					parts = append(parts, txt.Text)
				}
			}
			out.Text = strings.Join(parts, "\n")
		}
		t.mu.Lock()
		rep.Calls = append(rep.Calls, out)
		t.mu.Unlock()
	}

	_ = cs.Close()
	finish(nil)
}
