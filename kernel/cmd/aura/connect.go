package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

// cmdConnect — project an existing system as Expertise: an HTTP API from its
// OpenAPI document, or a robot from its ROS 2 graph.
//
//	aura connect --openapi <url|file> [--name crm] [--base-url http://...]
//	             [--header "X-Api-Key: abc"] [--port 9080]
//	aura connect --ros ws://robot:9090 [--name arm] [--only "/arm/*"]
//	             [--action /arm/move=arm_msgs/action/Move] [--ask-action-types]
func cmdConnect(args []string) {
	fs := flag.NewFlagSet("connect", flag.ExitOnError)
	spec := fs.String("openapi", "", "OpenAPI spec: URL or local file (JSON/YAML)")
	ros := fs.String("ros", "", "a robot's rosbridge: ws://host:9090")
	name := fs.String("name", "", "projection name (default: spec title, or \"robot\")")
	baseURL := fs.String("base-url", "", "API base URL (default: servers[0].url)")
	port := fs.Int("port", 9080, "kernel port")
	var headers headerFlags
	fs.Var(&headers, "header", `extra header, repeatable: --header "K: V"`)
	var only listFlag
	fs.Var(&only, "only", `ROS: project only names matching this pattern, * is any run; repeatable`)
	var actions headerFlags
	fs.Var(&actions, "action", `ROS: name an action's type, repeatable: --action /name=pkg/action/Type`)
	askTypes := fs.Bool("ask-action-types", false,
		"ROS: ask rosapi for action types (on some releases, Jazzy among them, this brings rosapi down)")
	_ = fs.Parse(args)

	var body []byte
	switch {
	case *spec != "" && *ros != "":
		fatal(fmt.Errorf("--openapi and --ros are two different things to connect; give one"))
	case *ros != "":
		body, _ = json.Marshal(map[string]any{
			"kind": "ros", "name": *name, "base_url": *ros, "headers": headers.m,
			"only": only, "action_types": actions.m, "ask_action_types": *askTypes,
		})
	case *spec != "":
		raw, err := readSpec(*spec)
		if err != nil {
			fatal(err)
		}
		body, _ = json.Marshal(map[string]any{
			"kind": "openapi", "name": *name, "base_url": *baseURL,
			"headers": headers.m, "spec": string(raw),
		})
	default:
		fatal(fmt.Errorf("give --openapi <url|file> or --ros ws://host:9090"))
	}

	code, resp := postJSON(*port, "/v1/projections", body)
	if code != 201 {
		fatal(fmt.Errorf("kernel rejected the projection (%d): %s", code, resp["error"]))
	}
	if *ros != "" {
		printROSProjection(resp)
		return
	}

	ops, _ := resp["ops"].([]any)
	reads, writes := 0, 0
	for _, o := range ops {
		if op, ok := o.(map[string]any); ok {
			if w, _ := op["write"].(bool); w {
				writes++
			} else {
				reads++
			}
		}
	}
	fmt.Printf("projection %q registered: %d operations\n", resp["name"], len(ops))
	fmt.Printf("  %d reads ACTIVE (read-only)\n", reads)
	if writes > 0 {
		fmt.Printf("  %d writes DISABLED\n", writes)
		fmt.Printf("    enable one:  aura promote %v <op> --mode dry-run\n", resp["name"])
	}
	fmt.Printf("  details:       aura projections\n")
}

// printROSProjection says what a robot turned into, one line per operation,
// so the operator sees each thing that can act and that it is off.
func printROSProjection(resp map[string]any) {
	ops, _ := resp["ops"].([]any)
	fmt.Printf("robot %q projected from %v: %d operations\n\n", resp["name"], resp["base_url"], len(ops))
	acting := 0
	for _, o := range ops {
		op, ok := o.(map[string]any)
		if !ok {
			continue
		}
		mode := fmt.Sprint(op["mode"])
		mark := map[string]string{"live": "●", "dry-run": "◐", "disabled": "○"}[mode]
		note := ""
		if w, _ := op["write"].(bool); w {
			acting++
			switch {
			case op["type"] == nil || op["type"] == "":
				note = "  type unknown: --action " + fmt.Sprint(op["path"]) + "=<pkg/action/Type>"
			case op["shape"] == nil:
				note = "  the robot did not describe this type"
			}
		}
		typ := fmt.Sprint(op["type"])
		if op["type"] == nil {
			typ = "?"
		}
		fmt.Printf("  %s %-8s %-5v %-34v %s%s\n", mark, mode, op["method"], op["path"], typ, note)
	}
	fmt.Println()
	if acting > 0 {
		fmt.Printf("  %d that act on the robot are off. Turn one on, first without sending anything:\n", acting)
		fmt.Printf("    aura promote %v <op> --mode dry-run\n", resp["name"])
	}
	fmt.Printf("  details: aura projections\n")
}

// listFlag is a repeatable flag whose values may also be comma-separated.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error {
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*l = append(*l, p)
		}
	}
	return nil
}

// cmdProjections — list projections and per-operation modes.
func cmdProjections(args []string) {
	fs := flag.NewFlagSet("projections", flag.ExitOnError)
	port := fs.Int("port", 9080, "kernel port")
	_ = fs.Parse(args)

	code, resp := getJSON(*port, "/v1/projections")
	if code != 200 {
		fatal(fmt.Errorf("kernel error (%d): %s", code, resp["error"]))
	}
	list, _ := resp["projections"].([]any)
	if len(list) == 0 {
		fmt.Println("no projections — connect one: aura connect --openapi <url>")
		return
	}
	for _, p := range list {
		proj, ok := p.(map[string]any)
		if !ok {
			continue
		}
		fmt.Printf("\n%s  →  %s\n", proj["name"], proj["base_url"])
		ops, _ := proj["ops"].([]any)
		width := 28
		for _, o := range ops {
			if op, ok := o.(map[string]any); ok && len(fmt.Sprint(op["op_id"])) > width {
				width = len(fmt.Sprint(op["op_id"]))
			}
		}
		for _, o := range ops {
			op, ok := o.(map[string]any)
			if !ok {
				continue
			}
			mode := fmt.Sprint(op["mode"])
			mark := map[string]string{"live": "●", "dry-run": "◐", "disabled": "○"}[mode]
			line := fmt.Sprintf("  %s %-9s %-*v %-6v %v", mark, mode, width, op["op_id"], op["method"], op["path"])
			if typ, _ := op["type"].(string); typ != "" {
				line += "  " + typ // a ROS operation's interface type
			}
			fmt.Println(line)
		}
	}
	fmt.Println()
}

// cmdPromote — change one operation's mode (disabled → dry-run → live).
//
//	aura promote <projection> <op> --mode dry-run|live|disabled
func cmdPromote(args []string) {
	fs := flag.NewFlagSet("promote", flag.ExitOnError)
	mode := fs.String("mode", "dry-run", "live | dry-run | disabled")
	port := fs.Int("port", 9080, "kernel port")
	_ = fs.Parse(args)
	rest := fs.Args()
	// Go's flag stops at the first positional: re-parse what follows them
	// so `aura promote <proj> <op> --mode live` works naturally.
	if len(rest) > 2 {
		_ = fs.Parse(rest[2:])
		rest = rest[:2]
	}
	if len(rest) != 2 {
		fatal(fmt.Errorf("usage: aura promote <projection> <op> --mode dry-run|live|disabled"))
	}
	body, _ := json.Marshal(map[string]string{"op": rest[1], "mode": *mode})
	code, resp := postJSON(*port, "/v1/projections/"+rest[0]+"/promote", body)
	if code != 200 {
		fatal(fmt.Errorf("promote failed (%d): %s", code, resp["error"]))
	}
	fmt.Printf("%s/%s → %s\n", rest[0], rest[1], *mode)
	if *mode == "live" {
		fmt.Println("  this operation will perform REAL WRITES on the target system")
	}
}

// ── helpers ──────────────────────────────────────────────────────

type headerFlags struct{ m map[string]string }

func (h *headerFlags) String() string { return "" }
func (h *headerFlags) Set(v string) error {
	sep := ":"
	if strings.HasPrefix(v, "/") {
		// --action /name=pkg/action/Type: a ROS name contains no "=" and
		// starts with a slash; a header name does neither.
		sep = "="
	}
	k, val, ok := strings.Cut(v, sep)
	if !ok {
		return fmt.Errorf("expected \"Key: Value\" (a header) or \"/name=pkg/action/Type\" (an action)")
	}
	if h.m == nil {
		h.m = map[string]string{}
	}
	h.m[strings.TrimSpace(k)] = strings.TrimSpace(val)
	return nil
}

func readSpec(src string) ([]byte, error) {
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		resp, err := http.Get(src)
		if err != nil {
			return nil, fmt.Errorf("fetch spec: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("fetch spec: HTTP %d", resp.StatusCode)
		}
		return io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	}
	return os.ReadFile(src)
}

func postJSON(port int, path string, body []byte) (int, map[string]any) {
	code, data := newNodeClient(port).raw(http.MethodPost, path, body)
	var out map[string]any
	_ = json.Unmarshal(data, &out)
	return code, out
}

func getJSON(port int, path string) (int, map[string]any) {
	code, data := newNodeClient(port).raw(http.MethodGet, path, nil)
	var out map[string]any
	_ = json.Unmarshal(data, &out)
	return code, out
}
