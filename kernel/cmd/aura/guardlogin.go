package main

// `aura guard login` and `aura guard logout` — the part of guarding a server
// that needs a person.
//
// A server that asks for OAuth wants somebody to sign in at its authorization
// server and say this client may act. That cannot be done by a process a
// service manager started, so it is its own command: run once at a terminal,
// it leaves a grant in the data directory, and `aura guard` presents and renews
// that grant from then on with nobody there.

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"aura/kernel/internal/guard"
	"aura/kernel/internal/mcpauth"
)

// guardConfig reads the mcpServers document a guard command was pointed at.
func guardConfig(path string, usage string) *guard.Config {
	if path == "" {
		fatal(errors.New(usage))
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		fatal(fmt.Errorf("read %s: %w", path, err))
	}
	cfg, err := guard.ParseConfig(raw)
	if err != nil {
		fatal(err)
	}
	return cfg
}

// guardTargets is the servers a login or logout applies to: the one named, or
// every HTTP server in the configuration that is not turned off.
func guardTargets(cfg *guard.Config, only string) []guard.Upstream {
	if only != "" {
		up, ok := cfg.Servers[only]
		if !ok {
			names := make([]string, 0, len(cfg.Servers))
			for n := range cfg.Servers {
				names = append(names, n)
			}
			sort.Strings(names)
			fatal(fmt.Errorf("no server %q in the configuration (it has: %s)", only, strings.Join(names, ", ")))
		}
		return []guard.Upstream{up}
	}
	var out []guard.Upstream
	for _, up := range cfg.Servers {
		if up.URL != "" && !up.Disabled {
			out = append(out, up)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func cmdGuardLogin(args []string) {
	fs := flag.NewFlagSet("guard login", flag.ExitOnError)
	cfgPath := fs.String("config", "", "path to an mcpServers JSON document (required)")
	only := fs.String("server", "", "authorize with this server only (default: every HTTP server that asks)")
	data := fs.String("data", defaultDataDir(), "data directory the grant is kept in")
	noBrowser := fs.Bool("no-browser", false, "print the address and do not try to open it")
	wait := fs.Duration("wait", 5*time.Minute, "how long to wait for the browser step")
	ops := parseWithOperands(fs, args, 1)

	path := *cfgPath
	if path == "" && len(ops) > 0 {
		path = ops[0]
	}
	cfg := guardConfig(path, "usage: aura guard login --config <mcp-servers.json> [--server <name>] [--data <dir>]\n\n"+
		"Authorizes this node with the HTTP servers in the configuration that ask for\n"+
		"OAuth. It opens the authorization server's page in a browser; what comes back\n"+
		"is kept in the data directory, and `aura guard` presents and renews it from\n"+
		"then on. A client secret, for a server whose entry gives a clientId that\n"+
		"needs one, is read from MCP_CLIENT_SECRET and never from the file.")
	targets := guardTargets(cfg, *only)
	if len(targets) == 0 {
		fmt.Println("  no HTTP server in the configuration: there is nothing to log in to.")
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// One reader for the whole run: a redirect address typed in belongs to
	// whichever server is waiting when it arrives.
	pasted := make(chan string)
	go func() {
		defer close(pasted)
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 0, 1<<16), 1<<16)
		for sc.Scan() {
			if line := strings.TrimSpace(sc.Text()); line != "" {
				select {
				case pasted <- line:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	store := mcpauth.Open(*data)
	secret := os.Getenv("MCP_CLIENT_SECRET")
	failed := 0
	for _, up := range targets {
		fmt.Printf("\n  %s  %s\n", up.Name, up.URL)
		opts := guard.LoginOptions{
			Tokens: store, Pasted: pasted, Notes: os.Stdout, Wait: *wait,
			Show: func(address string) {
				fmt.Println("\n  Open this address in a browser and authorize:")
				fmt.Printf("\n    %s\n\n", address)
				if !*noBrowser && openBrowser(address) == nil {
					fmt.Println("  (a browser was asked to open it)")
				}
				fmt.Println("  Waiting for the answer. If the browser is on another machine, paste the")
				fmt.Println("  address it ends up at — it starts with http://localhost — here.")
			},
		}
		// The secret goes only to the server whose entry names a client id: it
		// belongs to that client, and is nobody else's to be shown.
		if up.OAuth != nil && up.OAuth.ClientID != "" {
			opts.ClientSecret = secret
		}
		res, err := guard.Login(ctx, up, opts)
		switch {
		case errors.Is(err, guard.ErrNotProtected):
			fmt.Println("  answers without asking for authorization — nothing to do.")
		case err != nil:
			failed++
			fmt.Fprintf(os.Stderr, "  not authorized: %v\n", err)
		default:
			printGrant(res, store)
		}
		if ctx.Err() != nil {
			break
		}
	}
	if failed > 0 {
		os.Exit(1)
	}
}

func printGrant(res *guard.LoginResult, store *mcpauth.Store) {
	g := res.Grant
	fmt.Printf("  authorized — the server accepted the token and listed %d tool(s)\n", res.Tools)
	fmt.Printf("    issued by   %s\n", g.Issuer)
	fmt.Printf("    client      %s (%s)\n", g.ClientID, res.Client)
	fmt.Printf("    token for   %s\n", g.Resource)
	if len(g.Granted) > 0 {
		fmt.Printf("    scopes      %s\n", strings.Join(g.Granted, " "))
	} else if len(g.Requested) > 0 {
		fmt.Printf("    scopes      asked for %s; the server did not say what it granted\n", strings.Join(g.Requested, " "))
	}
	switch {
	case g.Expiry.IsZero():
		fmt.Println("    expires     the server did not say")
	case g.RefreshToken != "":
		fmt.Printf("    expires     %s — renewed without asking again\n", g.Expiry.Local().Format("2006-01-02 15:04"))
	default:
		fmt.Printf("    expires     %s — no refresh token was issued, so log in again after that\n",
			g.Expiry.Local().Format("2006-01-02 15:04"))
	}
	fmt.Printf("    kept in     %s\n", store.Path())
}

func cmdGuardLogout(args []string) {
	fs := flag.NewFlagSet("guard logout", flag.ExitOnError)
	cfgPath := fs.String("config", "", "path to an mcpServers JSON document (required)")
	only := fs.String("server", "", "forget the grant for this server only")
	data := fs.String("data", defaultDataDir(), "data directory the grants are kept in")
	ops := parseWithOperands(fs, args, 1)

	path := *cfgPath
	if path == "" && len(ops) > 0 {
		path = ops[0]
	}
	cfg := guardConfig(path, "usage: aura guard logout --config <mcp-servers.json> [--server <name>] [--data <dir>]\n\n"+
		"Forgets the grants `aura guard login` left for the servers in the configuration.\n"+
		"The tokens are deleted here; they are not revoked at the authorization server.")
	store := mcpauth.Open(*data)
	for _, up := range guardTargets(cfg, *only) {
		if up.URL == "" {
			continue
		}
		key, err := mcpauth.Canonical(up.URL)
		if err != nil {
			fatal(fmt.Errorf("%s: %w", up.Name, err))
		}
		had, err := store.DeleteGrant(key)
		switch {
		case err != nil:
			fatal(err)
		case had:
			fmt.Printf("  %s  grant forgotten (not revoked at its authorization server)\n", up.Name)
		default:
			fmt.Printf("  %s  no grant\n", up.Name)
		}
	}
}

// openBrowser asks the desktop to open an address. It is a convenience: the
// address has already been printed, and a machine with no browser to ask is an
// ordinary case, not an error.
func openBrowser(address string) error {
	// Only ever a web address. The one handed in was validated as such before
	// it got here; this is the same check where it matters, at the point of
	// giving a string from a server to the desktop's "open".
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("not a web address")
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", address)
	case "darwin":
		cmd = exec.Command("open", address)
	default:
		cmd = exec.Command("xdg-open", address)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
