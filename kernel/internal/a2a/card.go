// Package a2a builds, signs and verifies this node's A2A Agent Card.
//
// # What the card is, and what it is not
//
// The Agent2Agent protocol has two halves: a card other agents fetch to learn
// what an agent can do, and a message protocol they then speak to it. This
// node serves the first and does not implement the second. The card follows
// the shape of A2A 1.0 (the specification and a2a.proto at v1.0.1): the
// top-level `url` and `protocolVersion` of earlier versions are gone, the ways
// to reach an agent are a list of interfaces, and the card may be signed.
//
// 1.0 requires at least one interface, and each names a protocol binding.
// The three A2A defines (JSONRPC, GRPC, HTTP+JSON) would each be a claim that
// an A2A endpoint is listening, and none is. The card therefore names the one
// interface the node does have — its own channel protocol, C3, over a
// WebSocket — under a binding identifier that is the URL of that contract. An
// A2A client finds no binding it speaks and stops there, which is the truth.
// The card it replaced carried a bare `url`, which a client was entitled to
// read as "send A2A messages here".
//
// # The signature
//
// A card is signed as the specification's section 8.4 says: the card without
// its `signatures` member is canonicalised with JCS (RFC 8785), and that is
// the detached payload of a JWS (RFC 7515) whose protected header carries
// `alg`, `typ`, `kid` and `jku`. The key is the node's own Ed25519 identity,
// the one that signs its ledger checkpoints, so `alg` is EdDSA (RFC 8037) and
// `kid` is the key's RFC 7638 thumbprint. Somebody who already trusts that key
// — from a receipt, a witness, `aura verify` — can check the card against it
// without trusting the address they fetched the card from.
//
// The reference Python SDK canonicalises a little differently from the text
// of the specification: it drops every empty string, list and object, required
// or not. A card with any such value would have two canonical forms and one
// signature. Build never produces one, and Sign refuses a card that has one.
package a2a

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	// SpecVersion is the A2A specification the card's shape was taken from.
	SpecVersion = "1.0.1"

	// CardPath is where A2A 1.0 says a card lives. LegacyCardPath is where
	// earlier versions put it; the node answers both with the same document.
	CardPath       = "/.well-known/agent-card.json"
	LegacyCardPath = "/.well-known/agent.json"
	// JWKSPath is where the key that signs the card is published, and what
	// the signature's `jku` points at.
	JWKSPath = "/.well-known/jwks.json"

	// ChannelBinding identifies the node's own channel protocol as the
	// binding of its one interface. It is a URL so that somebody who meets it
	// in a card can read what it is.
	ChannelBinding = "https://github.com/DeepAxiom/deepaxiom_aura/blob/main/spec/c3-channel.md"

	// DocumentationURL is where the card sends a reader.
	DocumentationURL = "https://github.com/DeepAxiom/deepaxiom_aura/blob/main/GUIDE.md"

	// BearerScheme is the name the card gives the node's bearer token, and
	// OperatorScope what a token must be to read the card and open a stream.
	BearerScheme  = "bearer"
	OperatorScope = "operator"
)

// Card is an A2A 1.0 AgentCard, as far as this node fills one in.
type Card struct {
	Name                 string                    `json:"name"`
	Description          string                    `json:"description"`
	SupportedInterfaces  []Interface               `json:"supportedInterfaces"`
	Version              string                    `json:"version"`
	DocumentationURL     string                    `json:"documentationUrl,omitempty"`
	Capabilities         Capabilities              `json:"capabilities"`
	SecuritySchemes      map[string]SecurityScheme `json:"securitySchemes,omitempty"`
	SecurityRequirements []SecurityRequirement     `json:"securityRequirements,omitempty"`
	DefaultInputModes    []string                  `json:"defaultInputModes"`
	DefaultOutputModes   []string                  `json:"defaultOutputModes"`
	Skills               []Skill                   `json:"skills"`
	Signatures           []Signature               `json:"signatures,omitempty"`
}

// Interface is one way to reach the agent.
type Interface struct {
	URL             string `json:"url"`
	ProtocolBinding string `json:"protocolBinding"`
	ProtocolVersion string `json:"protocolVersion"`
}

// Capabilities says which optional behaviours the agent has. Only what is
// true is written: an absent member means no.
type Capabilities struct {
	Streaming bool `json:"streaming,omitempty"`
}

// SecurityScheme is the 1.0 wrapper: one member, named for the kind of scheme.
type SecurityScheme struct {
	HTTPAuth *HTTPAuthScheme `json:"httpAuthSecurityScheme,omitempty"`
}

// HTTPAuthScheme is HTTP authentication, here always Bearer.
type HTTPAuthScheme struct {
	Scheme      string `json:"scheme"`
	Description string `json:"description,omitempty"`
}

// SecurityRequirement names the schemes a caller must satisfy, each with the
// scopes it needs.
type SecurityRequirement struct {
	Schemes map[string]StringList `json:"schemes"`
}

// StringList is the 1.0 wrapper around a list of scope names.
type StringList struct {
	List []string `json:"list"`
}

// Skill is something the agent can do: here, one connected Expertise.
type Skill struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
}

// Signature is one JWS over the card, payload detached.
type Signature struct {
	Protected string `json:"protected"`
	Signature string `json:"signature"`
}

// Node is what Build needs to know about the node the card describes.
type Node struct {
	ID      string
	Version string
	// StreamURL is the address of the node's client stream (ws:// or wss://).
	StreamURL string
	// ChannelVersion is the major version of the channel protocol it speaks.
	ChannelVersion string
	// Auth is whether the node asks for its bearer token.
	Auth bool
}

// ErrNoSkills is returned by Build for a node with nothing connected. A2A 1.0
// requires a card to list at least one skill, and a node with no Expertise has
// none to list.
var ErrNoSkills = errors.New("no Expertise is connected to this node, so it has no skills to describe")

// Build makes the card for a node and the Expertise connected to it.
func Build(n Node, skills []Skill) (Card, error) {
	if len(skills) == 0 {
		return Card{}, ErrNoSkills
	}
	out := make([]Skill, 0, len(skills))
	for _, s := range skills {
		if s.ID == "" {
			continue
		}
		if s.Name == "" {
			s.Name = s.ID
		}
		tags := make([]string, 0, len(s.Tags))
		for _, t := range s.Tags {
			if t != "" {
				tags = append(tags, t)
			}
		}
		if len(tags) == 0 {
			tags = []string{"expertise"}
		}
		s.Tags = tags
		if s.Description == "" {
			s.Description = "An Expertise connected to this node (" + strings.Join(tags, ", ") + ")."
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return Card{}, ErrNoSkills
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })

	card := Card{
		Name: "aura node " + n.ID,
		Description: "An AURA node. Its skills are the Expertise connected to it right now. " +
			"It speaks its own channel protocol and not the A2A message protocol: " +
			"this card is for discovery.",
		SupportedInterfaces: []Interface{{
			URL: n.StreamURL, ProtocolBinding: ChannelBinding, ProtocolVersion: n.ChannelVersion,
		}},
		Version:            n.Version,
		DocumentationURL:   DocumentationURL,
		Capabilities:       Capabilities{Streaming: true},
		DefaultInputModes:  []string{"text/plain", "application/json"},
		DefaultOutputModes: []string{"text/plain", "application/json"},
		Skills:             out,
	}
	if n.Auth {
		card.SecuritySchemes = map[string]SecurityScheme{
			BearerScheme: {HTTPAuth: &HTTPAuthScheme{
				Scheme:      "Bearer",
				Description: "The node's operator token.",
			}},
		}
		card.SecurityRequirements = []SecurityRequirement{{
			Schemes: map[string]StringList{BearerScheme: {List: []string{OperatorScope}}},
		}}
	}
	return card, nil
}

// --- canonical form ----------------------------------------------------------

// Canonical is the JCS (RFC 8785) form of a JSON document with its top-level
// `signatures` member removed: the bytes an A2A card signature is over.
func Canonical(card []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(card))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("the card is not JSON: %w", err)
	}
	obj, ok := doc.(map[string]any)
	if !ok {
		return nil, errors.New("the card is not a JSON object")
	}
	delete(obj, "signatures")
	var b bytes.Buffer
	if err := writeJCS(&b, obj); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func writeJCS(b *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		writeJCSString(b, x)
	case json.Number:
		// JCS serialises numbers as ECMAScript does. For an integer that a
		// double holds exactly, that is its decimal digits, which is all an
		// Agent Card has cause to contain; anything else is refused rather
		// than serialised in a way another implementation might not match.
		s := x.String()
		digits := strings.TrimPrefix(s, "-")
		if digits == "" || len(digits) > 15 || strings.Trim(digits, "0123456789") != "" ||
			(len(digits) > 1 && digits[0] == '0') || s == "-0" {
			return fmt.Errorf("the card contains the number %s, which this implementation does not canonicalise", s)
		}
		b.WriteString(s)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := writeJCS(b, e); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		// By UTF-16 code unit, as RFC 8785 section 3.2.3 says; for the ASCII
		// names a card has, that is byte order.
		sort.Slice(keys, func(i, j int) bool { return lessUTF16(keys[i], keys[j]) })
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJCSString(b, k)
			b.WriteByte(':')
			if err := writeJCS(b, x[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("unexpected value of type %T in a card", v)
	}
	return nil
}

func lessUTF16(a, c string) bool {
	x, y := utf16.Encode([]rune(a)), utf16.Encode([]rune(c))
	for i := 0; i < len(x) && i < len(y); i++ {
		if x[i] != y[i] {
			return x[i] < y[i]
		}
	}
	return len(x) < len(y)
}

// writeJCSString writes a string as ECMAScript's JSON.stringify does: the
// short escapes, \u00xx for the other control characters, and everything else
// as it is. encoding/json does not do this: it also escapes <, > and &.
func writeJCSString(b *bytes.Buffer, s string) {
	const hex = "0123456789abcdef"
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(`\u00`)
				b.WriteByte(hex[r>>4])
				b.WriteByte(hex[r&0xf])
				continue
			}
			var buf [utf8.UTFMax]byte
			b.Write(buf[:utf8.EncodeRune(buf[:], r)])
		}
	}
	b.WriteByte('"')
}

// hasEmpty reports the path of the first null, empty string, empty array or
// empty object in a document, or "". Such a value has two canonical forms in
// the field: the specification keeps a required one, and the reference Python
// SDK drops it.
func hasEmpty(v any, path string) string {
	switch x := v.(type) {
	case nil:
		return path
	case string:
		if x == "" {
			return path
		}
	case []any:
		if len(x) == 0 {
			return path
		}
		for i, e := range x {
			if p := hasEmpty(e, fmt.Sprintf("%s[%d]", path, i)); p != "" {
				return p
			}
		}
	case map[string]any:
		if len(x) == 0 {
			return path
		}
		for k, e := range x {
			if p := hasEmpty(e, path+"."+k); p != "" {
				return p
			}
		}
	}
	return ""
}

// --- signing -----------------------------------------------------------------

var b64 = base64.RawURLEncoding

type jwk struct {
	KTY string `json:"kty"`
	CRV string `json:"crv"`
	X   string `json:"x"`
	KID string `json:"kid,omitempty"`
	Use string `json:"use,omitempty"`
	Alg string `json:"alg,omitempty"`
}

// KeyID is the RFC 7638 thumbprint of an Ed25519 public key: what the card's
// signature carries as `kid`, and the same for a key wherever it is met.
func KeyID(pub ed25519.PublicKey) string {
	// The required members of an OKP key, in lexicographic order, no spaces.
	sum := sha256.Sum256([]byte(`{"crv":"Ed25519","kty":"OKP","x":"` + b64.EncodeToString(pub) + `"}`))
	return b64.EncodeToString(sum[:])
}

// JWKS is the JSON Web Key Set holding a node's public key.
func JWKS(pub ed25519.PublicKey) map[string]any {
	return map[string]any{"keys": []jwk{{
		KTY: "OKP", CRV: "Ed25519", X: b64.EncodeToString(pub),
		KID: KeyID(pub), Use: "sig", Alg: "EdDSA",
	}}}
}

type protectedHeader struct {
	Alg string `json:"alg"`
	JKU string `json:"jku,omitempty"`
	KID string `json:"kid"`
	Typ string `json:"typ"`
}

// Sign returns the card with one signature by key added, replacing any it
// had. jku is the URL the key can be fetched from, or "".
func Sign(card Card, key ed25519.PrivateKey, jku string) (Card, error) {
	card.Signatures = nil
	raw, err := json.Marshal(card)
	if err != nil {
		return Card{}, err
	}
	var doc any
	_ = json.Unmarshal(raw, &doc)
	if p := hasEmpty(doc, "card"); p != "" {
		return Card{}, fmt.Errorf("%s is empty: a card with an empty value has two canonical forms, and is not signed", p)
	}
	payload, err := Canonical(raw)
	if err != nil {
		return Card{}, err
	}
	header, err := json.Marshal(protectedHeader{
		Alg: "EdDSA", JKU: jku, KID: KeyID(key.Public().(ed25519.PublicKey)), Typ: "JOSE",
	})
	if err != nil {
		return Card{}, err
	}
	protected := b64.EncodeToString(header)
	sig := ed25519.Sign(key, []byte(protected+"."+b64.EncodeToString(payload)))
	card.Signatures = []Signature{{Protected: protected, Signature: b64.EncodeToString(sig)}}
	return card, nil
}

// Verify checks that a card, as it was received, carries a signature by pub
// over exactly what it says. It reads the received bytes and not a decoded
// Card, so a member this package does not know about is still covered.
func Verify(card []byte, pub ed25519.PublicKey) error {
	var wrapper struct {
		Signatures []Signature `json:"signatures"`
	}
	if err := json.Unmarshal(card, &wrapper); err != nil {
		return fmt.Errorf("the card is not JSON: %w", err)
	}
	if len(wrapper.Signatures) == 0 {
		return errors.New("the card is not signed")
	}
	payload, err := Canonical(card)
	if err != nil {
		return err
	}
	want := KeyID(pub)
	var last error
	for _, s := range wrapper.Signatures {
		raw, err := b64.DecodeString(s.Protected)
		if err != nil {
			last = errors.New("a signature's protected header is not base64url")
			continue
		}
		var h protectedHeader
		if err := json.Unmarshal(raw, &h); err != nil {
			last = errors.New("a signature's protected header is not JSON")
			continue
		}
		if h.Alg != "EdDSA" {
			last = fmt.Errorf("a signature uses %q, and this key is Ed25519", h.Alg)
			continue
		}
		if h.KID != want {
			last = fmt.Errorf("a signature is by key %s, not %s", h.KID, want)
			continue
		}
		sig, err := b64.DecodeString(s.Signature)
		if err != nil {
			last = errors.New("a signature is not base64url")
			continue
		}
		if ed25519.Verify(pub, []byte(s.Protected+"."+b64.EncodeToString(payload)), sig) {
			return nil
		}
		last = errors.New("the signature does not match the card: it was changed after it was signed")
	}
	return last
}
