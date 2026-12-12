// Package mcpauth is the OAuth client an MCP server may ask for.
//
// An MCP server reached over HTTP can be a protected resource: it answers 401,
// says where its authorization server is, and expects a bearer token that
// server issued for it. `aura guard` sits in front of servers an operator
// already has, and a guard that can only front the unprotected ones is not in
// front of the tools that matter.
//
// The flow is the one the MCP authorization specification (2026-07-28)
// describes, which is OAuth 2.1 with the pieces that make it safe between two
// parties with no prior relationship:
//
//	401 + WWW-Authenticate ─▶ protected resource metadata ─▶ authorization
//	server metadata ─▶ a client id ─▶ authorization code + PKCE ─▶ token
//
// Three rules decide most of what is here, and each exists because of a
// specific way of being fooled:
//
//   - A token is asked for *one* server, by name (`resource`), and is only ever
//     presented to that server. A token that travels is a token some other
//     server can replay.
//   - What an authorization server says about itself is believed only if it is
//     said at the address derived from its own name (the `issuer` check), and
//     the code that comes back is believed only if it comes from that issuer
//     (the `iss` check). Otherwise one authorization server can collect codes
//     meant for another.
//   - PKCE is not optional and not negotiable downward: a server that does not
//     say it supports S256 is not used.
//
// Nothing here knows about MCP's JSON-RPC. It is handed a URL and a challenge,
// and hands back tokens.
package mcpauth

import (
	"strings"
)

// Challenge is what a `Bearer` challenge in WWW-Authenticate says.
type Challenge struct {
	// ResourceMetadata is where the server says its protected resource
	// metadata is. Empty when it does not say, and the well-known locations
	// are tried instead.
	ResourceMetadata string
	// Scope is what the server says this request needs. It is authoritative
	// for the request that was refused, and says nothing about any other.
	Scope []string
	// Error is the reason, when a token was presented and refused:
	// `invalid_token`, `insufficient_scope`.
	Error            string
	ErrorDescription string
}

// InsufficientScope reports whether the server refused a token for lacking
// scope, as opposed to being missing, expired or simply wrong.
func (c Challenge) InsufficientScope() bool { return c.Error == "insufficient_scope" }

// ParseChallenge reads the Bearer challenge out of a response's
// WWW-Authenticate values. found is false when there is none: a server asking
// for Basic, or for nothing it names, has not asked for this flow.
//
// A header may carry several challenges and a response several headers, and a
// comma separates both challenges and the parameters inside one — which is why
// this is a small parser and not a split.
func ParseChallenge(values []string) (c Challenge, found bool) {
	for _, v := range values {
		scheme := ""
		for _, part := range splitOutsideQuotes(v) {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			key, val, isParam := param(part)
			if !isParam {
				// `Scheme` or `Scheme key=value`: a new challenge begins.
				name, rest, _ := strings.Cut(part, " ")
				scheme = strings.ToLower(name)
				if scheme == "bearer" {
					found = true
				}
				key, val, isParam = param(strings.TrimSpace(rest))
				if !isParam {
					continue
				}
			}
			if scheme != "bearer" {
				continue
			}
			switch strings.ToLower(key) {
			case "resource_metadata":
				c.ResourceMetadata = val
			case "scope":
				c.Scope = strings.Fields(val)
			case "error":
				c.Error = val
			case "error_description":
				c.ErrorDescription = val
			}
		}
	}
	return c, found
}

// splitOutsideQuotes splits on the commas that are not inside a quoted string.
func splitOutsideQuotes(s string) []string {
	var out []string
	var b strings.Builder
	quoted, escaped := false, false
	for _, r := range s {
		switch {
		case escaped:
			escaped = false
		case quoted && r == '\\':
			escaped = true
		case r == '"':
			quoted = !quoted
		case r == ',' && !quoted:
			out = append(out, b.String())
			b.Reset()
			continue
		}
		b.WriteRune(r)
	}
	return append(out, b.String())
}

// param reads `key=value` or `key="value"`. A part that begins with a scheme
// name (`Bearer realm="x"`) is not one: its `=` comes after a space.
func param(part string) (key, val string, ok bool) {
	eq := strings.IndexByte(part, '=')
	if eq <= 0 || strings.ContainsAny(part[:eq], " \t") {
		return "", "", false
	}
	key, val = strings.TrimSpace(part[:eq]), strings.TrimSpace(part[eq+1:])
	if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
		val = unescape(val[1 : len(val)-1])
	}
	return key, val, true
}

func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	escaped := false
	for _, r := range s {
		if !escaped && r == '\\' {
			escaped = true
			continue
		}
		escaped = false
		b.WriteRune(r)
	}
	return b.String()
}
