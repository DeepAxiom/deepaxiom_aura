// Package mcpwire is what the two halves of this node's MCP support have to
// agree on: which protocol revisions exist, which of them this build speaks,
// and the few wire details that are the same whether the node is the server
// (internal/mcpsrv) or the client (internal/mcpcli).
//
// MCP has two eras, and the difference is not cosmetic:
//
//   - legacy — 2025-11-25 and earlier. A connection opens with an `initialize`
//     handshake that fixes the version and the capabilities for what follows.
//     Over HTTP the server may hand out a session id.
//   - modern — 2026-07-28 and later. There is no handshake and no session.
//     Every request says, in its own `_meta`, which version it speaks and what
//     the client can do, and over HTTP the same facts are mirrored into headers
//     so a proxy can route without parsing the body.
//
// Both are in use at once and will be for a long time, so both halves here are
// dual-era: the server answers whichever way a client opens, and the client
// finds out which kind of server it has reached before it asks for anything.
package mcpwire

import (
	"encoding/base64"
	"strings"
)

// The revisions, newest first within each era.
const (
	V20260728 = "2026-07-28" // modern: per-request metadata, stateless
	V20251125 = "2025-11-25" // legacy from here down: initialize handshake
	V20250618 = "2025-06-18"
	V20250326 = "2025-03-26"
	V20241105 = "2024-11-05"
)

// Modern is the modern revisions this build speaks, preferred first.
var Modern = []string{V20260728}

// Latest is what a request is stamped with when nothing has been negotiated.
const Latest = V20260728

// LatestLegacy is what an `initialize` asks for, and what a server answers
// when a client asks for a revision it does not have.
const LatestLegacy = V20251125

// IsModern reports whether v is a modern revision this build speaks.
func IsModern(v string) bool { return contains(Modern, v) }

// Pick returns the first of ours that also appears in theirs, or "".
func Pick(ours, theirs []string) string {
	for _, v := range ours {
		if contains(theirs, v) {
			return v
		}
	}
	return ""
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// The `_meta` keys a modern request and result carry.
const (
	MetaProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	MetaClientInfo         = "io.modelcontextprotocol/clientInfo"
	MetaClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
	MetaServerInfo         = "io.modelcontextprotocol/serverInfo"
)

// The HTTP headers. Go canonicalises header names, so these are how they are
// set and read here; on the wire a header name has no case.
const (
	HeaderProtocolVersion = "MCP-Protocol-Version"
	HeaderMethod          = "Mcp-Method"
	HeaderName            = "Mcp-Name"
	HeaderSession         = "Mcp-Session-Id" // legacy only
	HeaderParamPrefix     = "Mcp-Param-"
)

// The error codes the modern revision defines. A response carrying one of
// these is how a client knows it has reached a modern server even when the
// request itself was refused — which is what stops a version mismatch from
// being mistaken for "this server is legacy".
const (
	CodeHeaderMismatch             = -32020
	CodeMissingClientCapability    = -32021
	CodeUnsupportedProtocolVersion = -32022
)

// The JSON-RPC codes both eras use.
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
)

// IsModernError reports whether code is one only a modern server sends.
func IsModernError(code int) bool {
	return code == CodeHeaderMismatch || code == CodeMissingClientCapability ||
		code == CodeUnsupportedProtocolVersion
}

// The methods this node sends or answers.
const (
	MethodDiscover    = "server/discover" // modern
	MethodInitialize  = "initialize"      // legacy
	MethodInitialized = "notifications/initialized"
	MethodCancelled   = "notifications/cancelled"
	MethodPing        = "ping" // legacy; removed from the modern revision
	MethodToolsList   = "tools/list"
	MethodToolsCall   = "tools/call"
)

// What a modern result says about itself. A result with no `resultType` is
// from a legacy server and is complete.
const (
	ResultComplete      = "complete"
	ResultInputRequired = "input_required"
)

// Who may reuse a cached result.
const (
	CacheScopePublic  = "public"
	CacheScopePrivate = "private"
)

// The markers around a base64 header value. Lowercase, exactly.
const (
	base64Prefix = "=?base64?"
	base64Suffix = "?="
)

// EncodeHeaderValue renders a body value for an `Mcp-Name` or `Mcp-Param-*`
// header.
//
// A header value can only carry visible ASCII, and it cannot start or end with
// a space. Anything else — a tool name with an accent, a URI with a newline in
// it — travels as base64 between two markers. So does a plain value that
// happens to look like the markers, or the receiving side could not tell a
// literal from an encoding.
func EncodeHeaderValue(v string) string {
	if headerSafe(v) && !looksEncoded(v) {
		return v
	}
	return base64Prefix + base64.StdEncoding.EncodeToString([]byte(v)) + base64Suffix
}

// DecodeHeaderValue is the inverse. ok is false when the value claims to be
// encoded and is not valid base64, or is not something a header may carry.
func DecodeHeaderValue(h string) (v string, ok bool) {
	if looksEncoded(h) {
		raw, err := base64.StdEncoding.DecodeString(h[len(base64Prefix) : len(h)-len(base64Suffix)])
		if err != nil {
			return "", false
		}
		return string(raw), true
	}
	if !headerSafe(h) {
		return "", false
	}
	return h, true
}

func looksEncoded(v string) bool {
	return len(v) >= len(base64Prefix)+len(base64Suffix) &&
		strings.HasPrefix(v, base64Prefix) && strings.HasSuffix(v, base64Suffix)
}

// headerSafe: visible ASCII and inner spaces or tabs, nothing at the edges that
// an HTTP stack would trim away. The empty string is not safe: a header with
// no value cannot be told apart from an absent one by every stack in between.
func headerSafe(v string) bool {
	if v == "" || v[0] == ' ' || v[0] == '\t' || v[len(v)-1] == ' ' || v[len(v)-1] == '\t' {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c == ' ' || c == '\t' {
			continue
		}
		if c < 0x21 || c > 0x7E {
			return false
		}
	}
	return true
}
