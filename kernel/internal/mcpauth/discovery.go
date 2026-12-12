package mcpauth

// Discovery: from an MCP server's URL to the endpoints of the authorization
// server that vouches for it.
//
// Every document fetched here was named by the party it describes, so every one
// is checked against the name it was reached by before a field of it is used.
// That is the whole of the defence: a protected resource that could describe
// some *other* resource would get this client to fetch a token for that other
// server and hand it over, and an authorization server that could describe some
// other issuer would be handed that issuer's codes.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// maxDocument bounds a metadata document or a token response. They are a few
// hundred bytes in practice, and the party sending them is not yet trusted.
const maxDocument = 1 << 20

// Resource is a protected resource's metadata (RFC 9728), reduced to what the
// flow uses.
type Resource struct {
	// Resource is the name a token for this server is asked for.
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

// Server is an authorization server's metadata (RFC 8414, or the OpenID
// Connect discovery document, which carries the same fields).
type Server struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	RegistrationEndpoint  string   `json:"registration_endpoint"`
	ScopesSupported       []string `json:"scopes_supported"`
	// CodeChallengeMethods is how a server says it supports PKCE. There is no
	// other way to find out, which is why its absence stops the flow.
	CodeChallengeMethods []string `json:"code_challenge_methods_supported"`
	TokenAuthMethods     []string `json:"token_endpoint_auth_methods_supported"`
	// ClientIDMetadata says the server will fetch a client's description from
	// the URL the client uses as its id.
	ClientIDMetadata bool `json:"client_id_metadata_document_supported"`
	// IssParameter says authorization responses carry `iss` (RFC 9207), and so
	// that one arriving without it is not from this server.
	IssParameter bool `json:"authorization_response_iss_parameter_supported"`
}

// Canonical is the name a token is asked for when the server's own metadata
// does not give a narrower one: its URL with the scheme and host in lower case,
// and without the parts that do not identify a resource — query, fragment, user
// information, and the bare trailing slash of a URL with no path.
func Canonical(serverURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(serverURL))
	if err != nil {
		return "", fmt.Errorf("not a URL: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("%q is not an absolute URL", serverURL)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", fmt.Errorf("%q is neither https nor http", serverURL)
	}
	path := u.EscapedPath()
	if path == "/" {
		path = ""
	}
	return scheme + "://" + strings.ToLower(u.Host) + path, nil
}

// loopback reports whether a host is this machine.
func loopback(host string) bool {
	h := strings.ToLower(host)
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return ip != nil && ip.IsLoopback()
}

// SafeForToken reports whether a bearer token may travel to this URL: over
// TLS, or without it only to this machine, where there is no network for it to
// be read from.
func SafeForToken(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if loopback(u.Hostname()) {
			return nil
		}
		return fmt.Errorf("%s is plain http to another machine: a token sent there can be read on the way", rawURL)
	}
	return fmt.Errorf("%s is neither https nor http", rawURL)
}

// discoverer fetches metadata for one MCP server.
type discoverer struct {
	hc *http.Client
	// localHTTP allows an authorization server over plain http on this machine.
	// It is true only when the MCP server is itself on this machine: a server
	// somewhere else has no business pointing this client at a local port.
	localHTTP bool
}

func newDiscoverer(hc *http.Client, serverURL *url.URL) *discoverer {
	return &discoverer{hc: hc, localHTTP: loopback(serverURL.Hostname())}
}

// allowed says whether a URL named by a not-yet-trusted document may be
// fetched or posted to.
func (d *discoverer) allowed(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("not a URL: %w", err)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if d.localHTTP && loopback(u.Hostname()) {
			return nil
		}
		return fmt.Errorf("%s is plain http: authorization endpoints must be served over https", raw)
	}
	return fmt.Errorf("%s is neither https nor http", raw)
}

// getJSON fetches one JSON document. A redirect is not followed: the address a
// document is served from is what it is checked against, and a redirect would
// quietly change it.
func (d *discoverer) getJSON(ctx context.Context, target string, into any) error {
	if err := d.allowed(target); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := d.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDocument))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %d", target, resp.StatusCode)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("%s is not a JSON document: %w", target, err)
	}
	return nil
}

// errNoResourceMetadata is a server that asked for a token and published
// nothing about where to get one.
var errNoResourceMetadata = errors.New("the server publishes no protected resource metadata")

// resource finds the protected resource metadata of the MCP server at
// serverURL: where the challenge says, and otherwise at the two well-known
// addresses, the one for the server's own path first.
func (d *discoverer) resource(ctx context.Context, serverURL *url.URL, ch Challenge) (*Resource, error) {
	var candidates []string
	if ch.ResourceMetadata != "" {
		candidates = []string{ch.ResourceMetadata}
	} else {
		origin := serverURL.Scheme + "://" + serverURL.Host
		if p := strings.TrimSuffix(serverURL.EscapedPath(), "/"); p != "" {
			candidates = append(candidates, origin+"/.well-known/oauth-protected-resource"+p)
		}
		candidates = append(candidates, origin+"/.well-known/oauth-protected-resource")
	}

	var firstErr error
	for _, c := range candidates {
		var r Resource
		if err := d.getJSON(ctx, c, &r); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := covers(r.Resource, serverURL); err != nil {
			// A document that is there and describes something else is not a
			// reason to look further: it is the answer, and the answer is no.
			return nil, fmt.Errorf("the metadata at %s does not describe this server: %w", c, err)
		}
		if len(r.AuthorizationServers) == 0 {
			return nil, fmt.Errorf("the metadata at %s names no authorization server", c)
		}
		return &r, nil
	}
	return nil, fmt.Errorf("%w (%v)", errNoResourceMetadata, firstErr)
}

// covers checks that a metadata document's `resource` is this server, or a
// parent of it on the same origin.
//
// Exactly-equal is what RFC 9728 asks for, and servers in the field also name
// their origin for an endpoint that lives under it. A parent on the same origin
// is accepted because the token then asked for is still one for the host being
// talked to; anything else would be a token for somebody else.
func covers(resource string, serverURL *url.URL) error {
	if resource == "" {
		return errors.New("it has no \"resource\"")
	}
	r, err := url.Parse(resource)
	if err != nil || r.Scheme == "" || r.Host == "" {
		return fmt.Errorf("its \"resource\" %q is not an absolute URL", resource)
	}
	if r.Fragment != "" {
		return fmt.Errorf("its \"resource\" %q has a fragment", resource)
	}
	if !strings.EqualFold(r.Scheme, serverURL.Scheme) || !strings.EqualFold(r.Host, serverURL.Host) {
		return fmt.Errorf("it describes %s", resource)
	}
	// Compared with a trailing slash on both, so that /api covers /api/mcp and
	// does not cover /api-other.
	want := strings.TrimSuffix(r.EscapedPath(), "/") + "/"
	have := strings.TrimSuffix(serverURL.EscapedPath(), "/") + "/"
	if !strings.HasPrefix(have, want) {
		return fmt.Errorf("it describes %s", resource)
	}
	return nil
}

// server finds and validates the metadata of the authorization server called
// issuer, trying the well-known addresses in the order the specification gives.
func (d *discoverer) server(ctx context.Context, issuer string) (*Server, error) {
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("the authorization server %q is not an absolute URL", issuer)
	}
	if err := d.allowed(issuer); err != nil {
		return nil, err
	}
	origin := u.Scheme + "://" + u.Host
	path := strings.TrimSuffix(u.EscapedPath(), "/")
	var candidates []string
	if path != "" {
		candidates = []string{
			origin + "/.well-known/oauth-authorization-server" + path,
			origin + "/.well-known/openid-configuration" + path,
			origin + path + "/.well-known/openid-configuration",
		}
	} else {
		candidates = []string{
			origin + "/.well-known/oauth-authorization-server",
			origin + "/.well-known/openid-configuration",
		}
	}

	var firstErr error
	for _, c := range candidates {
		var s Server
		if err := d.getJSON(ctx, c, &s); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		// The check that stops one authorization server speaking for another:
		// the document must call itself by the name it was looked up under,
		// character for character.
		if s.Issuer != issuer {
			return nil, fmt.Errorf("the metadata at %s is for issuer %q, not %q", c, s.Issuer, issuer)
		}
		if err := d.usable(&s); err != nil {
			return nil, err
		}
		return &s, nil
	}
	return nil, fmt.Errorf("no authorization server metadata found for %s (%v)", issuer, firstErr)
}

// serverAt reads authorization server metadata from an address the operator
// gave. The issuer is then whatever the document says: the operator, not a
// server, chose where to look.
func (d *discoverer) serverAt(ctx context.Context, metadataURL string) (*Server, error) {
	var s Server
	if err := d.getJSON(ctx, metadataURL, &s); err != nil {
		return nil, err
	}
	if s.Issuer == "" {
		return nil, fmt.Errorf("the metadata at %s names no issuer", metadataURL)
	}
	if err := d.usable(&s); err != nil {
		return nil, err
	}
	return &s, nil
}

// usable checks an authorization server's metadata has what the flow needs and
// promises what the flow depends on.
func (d *discoverer) usable(s *Server) error {
	if s.AuthorizationEndpoint == "" || s.TokenEndpoint == "" {
		return fmt.Errorf("the authorization server %s does not give both an authorization and a token endpoint", s.Issuer)
	}
	for _, e := range []string{s.AuthorizationEndpoint, s.TokenEndpoint, s.RegistrationEndpoint} {
		if e == "" {
			continue
		}
		if err := d.allowed(e); err != nil {
			return fmt.Errorf("the authorization server %s: %w", s.Issuer, err)
		}
	}
	if !slices.Contains(s.CodeChallengeMethods, "S256") {
		return fmt.Errorf("the authorization server %s does not say it supports PKCE with S256, "+
			"and an authorization code is not sent for without it", s.Issuer)
	}
	return nil
}

// authClient is the HTTP client for everything that is not the MCP server
// itself: metadata, registration, the token endpoint.
func authClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
