package guard

// Authorizing with a server that asks for it.
//
// This is the one part of guard that needs a person, so it is a separate step
// from running: `aura guard login` is done once, at a terminal, and what it
// leaves behind is what a guard started afterwards — by hand or by a service
// manager, with nobody watching — presents and keeps renewed.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"aura/kernel/internal/mcpauth"
	"aura/kernel/internal/mcpcli"
)

// ErrNotProtected is a server that answered without asking for anything.
var ErrNotProtected = errors.New("the server answers without asking for authorization")

// LoginOptions configure one authorization.
type LoginOptions struct {
	// Tokens is where the grant is kept.
	Tokens *mcpauth.Store
	// ClientSecret goes with a configured client id that has one. It comes from
	// the environment and never from the configuration file.
	ClientSecret string
	// Show is handed the address to open in a browser; Pasted delivers redirect
	// addresses entered by hand; Notes takes the lines worth saying meanwhile.
	Show   func(authorizationURL string)
	Pasted <-chan string
	Notes  io.Writer
	// Wait bounds the browser step. Zero is the flow's default.
	Wait time.Duration
}

// LoginResult is a completed authorization.
type LoginResult struct {
	mcpauth.Result
	// Tools is how many tools the server listed once it was shown the token —
	// the evidence that the token is one it accepts.
	Tools int
}

// Login authorizes this guard with one configured server.
//
// It first asks the server something without a token, because what the server
// says in refusing — where its metadata is, which scopes the request needed —
// is where the flow starts. Then it runs the flow, and then it asks again with
// the token: a login that ends with a token the server does not take has not
// worked, and that is found out here rather than the next time a guard starts.
func Login(ctx context.Context, up Upstream, o LoginOptions) (*LoginResult, error) {
	if up.transport() != "http" {
		return nil, fmt.Errorf("%q is a stdio server: it takes its credentials from its environment "+
			"(the \"env\" of its entry), and there is nothing to log in to", up.Name)
	}
	if o.Tokens == nil {
		return nil, errors.New("no token store to keep the grant in")
	}
	h := http.Header{}
	for k, v := range up.Headers {
		h.Set(k, v)
	}

	askCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	c, err := mcpcli.DialHTTP(askCtx, up.URL, h)
	cancel()
	if err == nil {
		_ = c.Close()
		return nil, ErrNotProtected
	}
	var refused *mcpcli.HTTPError
	if !errors.As(err, &refused) || refused.Status != http.StatusUnauthorized {
		return nil, fmt.Errorf("the server could not be asked what it wants: %w", err)
	}
	// A 401 with no usable challenge is not the end: the specification has a
	// client look in the well-known places next, and the flow does.
	challenge, _ := mcpauth.ParseChallenge(refused.Challenge)

	var settings mcpauth.Settings
	if up.OAuth != nil {
		settings = *up.OAuth
	}
	res, err := mcpauth.Login{
		ServerURL: up.URL, Challenge: challenge, Settings: settings,
		ClientSecret: o.ClientSecret, Store: o.Tokens,
		Show: o.Show, Pasted: o.Pasted, Notes: o.Notes, Wait: o.Wait,
	}.Run(ctx)
	if err != nil {
		return nil, err
	}

	src, err := mcpauth.NewSource(o.Tokens, up.URL, nil)
	if err != nil {
		return nil, err
	}
	checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c, err = mcpcli.DialHTTPAuth(checkCtx, up.URL, h, src)
	if err != nil {
		return nil, fmt.Errorf("the authorization server issued a token and the MCP server does not accept it: %w", err)
	}
	defer c.Close()
	tools, err := c.ListTools(checkCtx)
	if err != nil {
		return nil, fmt.Errorf("the MCP server accepted the token and then would not list its tools: %w", err)
	}
	return &LoginResult{Result: *res, Tools: len(tools)}, nil
}
