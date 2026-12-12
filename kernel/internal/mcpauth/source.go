package mcpauth

// The source: the token an MCP connection presents, kept current.
//
// A login happens once, with a person present. Everything after it happens
// with nobody there — a guard runs for days — so what can be done without a
// person is done here (a token that is about to expire is renewed, and one the
// server stops accepting is renewed once and tried again), and what cannot is
// said in a form the operator can act on: a NeedsLoginError names the server
// and the reason.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// NeedsLoginError is a server that will not be reached until somebody
// authorizes this client again.
type NeedsLoginError struct {
	// Server is the canonical address of the MCP server.
	Server string
	Reason string
	// Scopes is what the server said the refused call needs, when it said.
	Scopes []string
}

func (e *NeedsLoginError) Error() string {
	return fmt.Sprintf("%s needs authorization: %s", e.Server, e.Reason)
}

// early is how long before its expiry a token is renewed. A token that expires
// between being read here and being checked there is a failed call, and a
// renewal a few seconds sooner costs nothing.
const early = 30 * time.Second

// Source supplies the bearer token for one MCP server. It satisfies the
// client's Authorizer interface.
type Source struct {
	store  *Store
	server string // canonical address: the only key this source ever reads
	tc     *tokenClient
	now    func() time.Time

	// mu makes a renewal one request however many calls notice the expiry at
	// once. A refresh token is often good for a single use.
	mu sync.Mutex
}

// NewSource returns the token source for the MCP server at serverURL, reading
// grants from store. It fails for an address a token must not travel to.
func NewSource(store *Store, serverURL string, hc *http.Client) (*Source, error) {
	key, err := Canonical(serverURL)
	if err != nil {
		return nil, err
	}
	if err := SafeForToken(serverURL); err != nil {
		return nil, err
	}
	if hc == nil {
		hc = authClient()
	}
	u, _ := url.Parse(serverURL)
	return &Source{store: store, server: key, now: time.Now,
		tc: &tokenClient{hc: hc, allowed: newDiscoverer(hc, u).allowed}}, nil
}

// Server is the canonical address this source answers for.
func (s *Source) Server() string { return s.server }

// Token is the token to present now. Empty, with no error, means there is no
// grant: the request goes without one, and the server's refusal says what it
// wants.
func (s *Source) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, err := s.store.Grant(s.server)
	if err != nil || g == nil {
		return "", err
	}
	if g.Expiry.IsZero() || s.now().Before(g.Expiry.Add(-early)) || g.RefreshToken == "" {
		return g.AccessToken, nil
	}
	renewed, err := s.renew(ctx, g)
	if err != nil {
		// The old token may have a few seconds left, or the server may be more
		// lenient than its own expiry. Presenting it costs one refused request,
		// and the refusal is where the real answer comes from.
		return g.AccessToken, nil
	}
	return renewed.AccessToken, nil
}

// Refused is told that the server answered status to a request made with the
// token used (empty if none was sent), and what its challenge said. It reports
// whether a different token is now in hand, so that the request is worth
// sending once more.
func (s *Source) Refused(ctx context.Context, status int, challenge []string, used string) (bool, error) {
	ch, bearer := ParseChallenge(challenge)
	if status == http.StatusForbidden {
		if !ch.InsufficientScope() {
			return false, nil // an ordinary refusal: not about the token
		}
		// More scope is something only a person can grant. What is missing is
		// written down, so the next login asks for it along with the rest.
		_ = s.store.Want(s.server, ch.Scope)
		reason := "the token it holds does not cover this call"
		if len(ch.Scope) > 0 {
			reason += " (it needs " + strings.Join(ch.Scope, " ") + ")"
		}
		return false, &NeedsLoginError{Server: s.server, Reason: reason, Scopes: ch.Scope}
	}
	if status != http.StatusUnauthorized {
		return false, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	g, err := s.store.Grant(s.server)
	if err != nil {
		return false, err
	}
	if g == nil {
		if !bearer && used == "" {
			// Not asking for a bearer token: some other scheme, or a proxy in
			// front. Nothing here can answer that.
			return false, nil
		}
		return false, &NeedsLoginError{Server: s.server, Reason: "it asks for a token and nobody has authorized this client yet"}
	}
	if g.AccessToken != used {
		// Somebody logged in again, or another call renewed it, while this
		// request was on its way.
		return true, nil
	}
	if g.RefreshToken == "" {
		return false, &NeedsLoginError{Server: s.server,
			Reason: "it no longer accepts the token, and the authorization server gave no way to renew it"}
	}
	if _, err := s.renew(ctx, g); err != nil {
		var te *TokenError
		if errors.As(err, &te) {
			return false, &NeedsLoginError{Server: s.server,
				Reason: "it no longer accepts the token, and renewing it failed: " + te.Error()}
		}
		// Not a refusal — the authorization server could not be reached. The
		// grant may be perfectly good, so this is not a reason to log in.
		return false, fmt.Errorf("the token for %s was refused and could not be renewed: %w", s.server, err)
	}
	return true, nil
}

// renew trades the refresh token for a new access token and files it. The
// caller holds mu.
func (s *Source) renew(ctx context.Context, g *Grant) (*Grant, error) {
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", g.RefreshToken)
	// Asked for by name again: a renewal that left the resource out could come
	// back as a token for nothing in particular.
	form.Set("resource", g.Resource)
	tok, err := s.tc.token(ctx, g.TokenEndpoint,
		client{id: g.ClientID, secret: g.ClientSecret, method: g.AuthMethod}, form)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	next := *g
	next.AccessToken, next.ObtainedAt = tok.AccessToken, now
	next.Expiry = time.Time{}
	if tok.ExpiresIn > 0 {
		next.Expiry = now.Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	// A server that rotates refresh tokens sends the next one; one that does
	// not sends none, and the one in hand stays good.
	if tok.RefreshToken != "" {
		next.RefreshToken = tok.RefreshToken
	}
	if tok.Scope != "" {
		next.Granted = strings.Fields(tok.Scope)
	}
	if err := s.store.PutGrant(s.server, next); err != nil {
		return nil, err
	}
	return &next, nil
}
