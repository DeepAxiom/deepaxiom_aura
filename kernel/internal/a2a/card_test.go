package a2a

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func aNode() Node {
	return Node{ID: "node-1", Version: "0.5.0", StreamURL: "wss://robot.example/v1/stream",
		ChannelVersion: "1", Auth: true}
}

func someSkills() []Skill {
	return []Skill{
		{ID: "acme/motor/arm", Name: "Arm", Description: "Moves the arm.", Tags: []string{"motor", "motor.arm.move"}},
		{ID: "acme/cognitive/chat", Name: "Chat", Description: "Answers.", Tags: []string{"cognitive", "cognitive.chat"}},
	}
}

func aKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func signed(t *testing.T, priv ed25519.PrivateKey) []byte {
	t.Helper()
	card, err := Build(aNode(), someSkills())
	if err != nil {
		t.Fatal(err)
	}
	card, err = Sign(card, priv, "https://robot.example"+JWKSPath)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(card)
	return raw
}

func TestTheCardHasTheShapeOfA2AOnePointZero(t *testing.T) {
	card, err := Build(aNode(), someSkills())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(card)
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)

	// Every member the 1.0 AgentCard marks REQUIRED.
	for _, required := range []string{"name", "description", "supportedInterfaces", "version",
		"capabilities", "defaultInputModes", "defaultOutputModes", "skills"} {
		if _, ok := doc[required]; !ok {
			t.Errorf("the card has no %q, which A2A 1.0 requires", required)
		}
	}
	// What 1.0 removed. A bare `url` in particular was an invitation to send
	// A2A messages to an endpoint that does not speak them.
	for _, removed := range []string{"url", "protocolVersion", "preferredTransport",
		"additionalInterfaces", "supportsAuthenticatedExtendedCard", "security"} {
		if _, ok := doc[removed]; ok {
			t.Errorf("the card still has %q, which A2A 1.0 does not", removed)
		}
	}
	if len(card.SupportedInterfaces) != 1 {
		t.Fatalf("%d interfaces, want the one the node has", len(card.SupportedInterfaces))
	}
	iface := card.SupportedInterfaces[0]
	if iface.URL != "wss://robot.example/v1/stream" || iface.ProtocolVersion != "1" {
		t.Errorf("interface %+v", iface)
	}
	// Not one of A2A's own bindings: nothing here speaks the A2A message
	// protocol, and the card must not say otherwise.
	for _, theirs := range []string{"JSONRPC", "GRPC", "HTTP+JSON"} {
		if iface.ProtocolBinding == theirs {
			t.Errorf("the card claims an A2A %s endpoint that does not exist", theirs)
		}
	}
	if iface.ProtocolBinding != ChannelBinding {
		t.Errorf("binding %q", iface.ProtocolBinding)
	}
	// Skills in a stable order, so the same catalogue signs to the same card.
	if card.Skills[0].ID != "acme/cognitive/chat" || card.Skills[1].ID != "acme/motor/arm" {
		t.Errorf("skills out of order: %v, %v", card.Skills[0].ID, card.Skills[1].ID)
	}
	// The 1.0 security shape: a wrapper per scheme kind, scopes under `list`.
	want := `"securitySchemes":{"bearer":{"httpAuthSecurityScheme":{"scheme":"Bearer","description":"The node's operator token."}}},` +
		`"securityRequirements":[{"schemes":{"bearer":{"list":["operator"]}}}]`
	if !strings.Contains(string(raw), want) {
		t.Errorf("security is not in the 1.0 shape:\n%s", raw)
	}
}

func TestANodeWithoutAuthDeclaresNoSecurity(t *testing.T) {
	n := aNode()
	n.Auth = false
	card, _ := Build(n, someSkills())
	if card.SecuritySchemes != nil || card.SecurityRequirements != nil {
		t.Errorf("a node that asks for no token says it asks for one: %+v", card.SecurityRequirements)
	}
}

func TestANodeWithNothingConnectedHasNoCard(t *testing.T) {
	if _, err := Build(aNode(), nil); !errors.Is(err, ErrNoSkills) {
		t.Fatalf("err = %v, want ErrNoSkills: a 1.0 card must list at least one skill", err)
	}
}

func TestNothingInABuiltCardIsEmpty(t *testing.T) {
	// The barest manifest there can be: an id and nothing else.
	card, err := Build(aNode(), []Skill{{ID: "acme/logical/bare", Tags: []string{"", ""}}})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(card)
	var doc any
	_ = json.Unmarshal(raw, &doc)
	if p := hasEmpty(doc, "card"); p != "" {
		t.Errorf("%s is empty; the specification and the reference SDK canonicalise that differently", p)
	}
	s := card.Skills[0]
	if s.Name != "acme/logical/bare" || s.Description == "" || len(s.Tags) != 1 {
		t.Errorf("a bare skill was not filled in: %+v", s)
	}
}

func TestCanonicalIsJCS(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"keys are sorted and whitespace goes",
			`{ "b": true, "a": { "d": null, "c": "x" } }`,
			`{"a":{"c":"x","d":null},"b":true}`},
		{"the signatures member is not part of what is signed",
			`{"name":"n","signatures":[{"protected":"p","signature":"s"}]}`,
			`{"name":"n"}`},
		// RFC 8785 section 3.2.2.2: only the escapes JSON.stringify writes.
		{"strings are escaped as ECMAScript does",
			`{"s":"\u20ac$\u000F\u000aA'\u0042\u0022\u005c\\\"\/"}`,
			`{"s":"€$\u000f\nA'B\"\\\\\"/"}`},
		// encoding/json would write \u003c, \u003e, \u0026 and \u2028 here.
		{"characters Go escapes by default are left alone",
			`{"s":"<a href=\"x\">&</a>\u2028"}`,
			"{\"s\":\"<a href=\\\"x\\\">&</a>\u2028\"}"},
		// RFC 8785 section 3.2.3: by UTF-16 code unit, so an astral character
		// (a surrogate pair, 0xD83D...) sorts before U+FB33.
		{"keys sort by UTF-16 code unit",
			`{"\u20ac":1,"\r":2,"\ufb33":3,"1":4,"\ud83d\ude00":5,"\u0080":6,"\u00f6":7}`,
			"{\"\\r\":2,\"1\":4,\"\u0080\":6,\"\u00f6\":7,\"\u20ac\":1,\"\U0001F600\":5,\"\ufb33\":3}"},
		{"arrays keep their order", `{"a":[3,1,2]}`, `{"a":[3,1,2]}`},
	}
	for _, c := range cases {
		got, err := Canonical([]byte(c.in))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if string(got) != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
	// A number whose canonical form depends on floating-point formatting is
	// refused, not written in a way another implementation might not match.
	for _, bad := range []string{`{"n":1.5}`, `{"n":1e3}`, `{"n":12345678901234567890}`, `[1]`, `nope`} {
		if _, err := Canonical([]byte(bad)); err == nil {
			t.Errorf("%s was canonicalised", bad)
		}
	}
}

// RFC 8037 appendix A.3 gives the thumbprint of its example Ed25519 key.
func TestKeyIDIsTheRFC7638Thumbprint(t *testing.T) {
	pub, err := base64.RawURLEncoding.DecodeString("11qYAYKxCrfVS_7TyWQHOg7hcvPapiMlrwIaaPcHURo")
	if err != nil {
		t.Fatal(err)
	}
	if got := KeyID(ed25519.PublicKey(pub)); got != "kPrK_qmxVWaYVA9wwBF6Iuo3vVzz7TxHCTwXBygrS4k" {
		t.Fatalf("thumbprint %s", got)
	}
}

func TestASignedCardVerifiesAndIsAPlainJWS(t *testing.T) {
	pub, priv := aKey(t)
	raw := signed(t, priv)
	if err := Verify(raw, pub); err != nil {
		t.Fatalf("a card this node just signed does not verify: %v", err)
	}

	// The same check with nothing from this package but the canonical form:
	// a detached JWS, as section 8.4 of the specification describes it.
	var card struct {
		Signatures []Signature `json:"signatures"`
	}
	_ = json.Unmarshal(raw, &card)
	if len(card.Signatures) != 1 {
		t.Fatalf("%d signatures", len(card.Signatures))
	}
	sig := card.Signatures[0]
	headerJSON, err := base64.RawURLEncoding.DecodeString(sig.Protected)
	if err != nil {
		t.Fatalf("protected is not unpadded base64url: %v", err)
	}
	var header map[string]string
	if err := json.Unmarshal(headerJSON, &header); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"alg": "EdDSA", "typ": "JOSE", "kid": KeyID(pub),
		"jku": "https://robot.example/.well-known/jwks.json"}
	for k, v := range want {
		if header[k] != v {
			t.Errorf("protected header %s = %q, want %q", k, header[k], v)
		}
	}
	payload, _ := Canonical(raw)
	signature, err := base64.RawURLEncoding.DecodeString(sig.Signature)
	if err != nil {
		t.Fatalf("signature is not unpadded base64url: %v", err)
	}
	input := sig.Protected + "." + base64.RawURLEncoding.EncodeToString(payload)
	if !ed25519.Verify(pub, []byte(input), signature) {
		t.Fatal("the signature is not Ed25519 over BASE64URL(protected) . BASE64URL(JCS(card))")
	}
}

func TestAChangedCardDoesNotVerify(t *testing.T) {
	pub, priv := aKey(t)
	raw := signed(t, priv)

	changes := map[string]func(map[string]any){
		"a skill's description is rewritten": func(d map[string]any) {
			d["skills"].([]any)[0].(map[string]any)["description"] = "Moves the arm, and the gripper."
		},
		"a skill is added": func(d map[string]any) {
			d["skills"] = append(d["skills"].([]any), map[string]any{
				"id": "evil/motor/x", "name": "x", "description": "x", "tags": []any{"motor"}})
		},
		"the address is pointed somewhere else": func(d map[string]any) {
			d["supportedInterfaces"].([]any)[0].(map[string]any)["url"] = "wss://attacker.example/v1/stream"
		},
		"the requirement for a token is taken out": func(d map[string]any) {
			delete(d, "securityRequirements")
		},
		// Something this package has never heard of is still inside what was
		// signed, because verification reads the card as it arrived.
		"a member this version does not know is added": func(d map[string]any) {
			d["iconUrl"] = "https://attacker.example/icon.png"
		},
	}
	for name, change := range changes {
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		change(doc)
		altered, _ := json.Marshal(doc)
		if err := Verify(altered, pub); err == nil {
			t.Errorf("%s, and the card still verified", name)
		}
	}

	// Re-serialised with other spacing and key order, it is the same card.
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	pretty, _ := json.MarshalIndent(doc, "", "    ")
	if err := Verify(pretty, pub); err != nil {
		t.Errorf("the same card, reformatted, does not verify: %v", err)
	}
}

func TestVerifySaysWhatIsWrong(t *testing.T) {
	pub, priv := aKey(t)
	other, _ := aKey(t)
	raw := signed(t, priv)

	if err := Verify(raw, other); err == nil || !strings.Contains(err.Error(), "is by key") {
		t.Errorf("another node's key: %v", err)
	}
	unsigned, _ := Build(aNode(), someSkills())
	plain, _ := json.Marshal(unsigned)
	if err := Verify(plain, pub); err == nil || !strings.Contains(err.Error(), "not signed") {
		t.Errorf("an unsigned card: %v", err)
	}
	if err := Verify([]byte("not json"), pub); err == nil {
		t.Error("something that is not JSON verified")
	}
	// A signature that says it was made with another algorithm is not tried
	// as Ed25519.
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	sig := doc["signatures"].([]any)[0].(map[string]any)
	sig["protected"] = base64.RawURLEncoding.EncodeToString(
		[]byte(`{"alg":"none","kid":"` + KeyID(pub) + `","typ":"JOSE"}`))
	forged, _ := json.Marshal(doc)
	if err := Verify(forged, pub); err == nil {
		t.Error(`a signature with "alg":"none" verified`)
	}
}

func TestACardWithAnEmptyValueIsNotSigned(t *testing.T) {
	_, priv := aKey(t)
	card, _ := Build(aNode(), someSkills())
	card.Skills[0].Tags = nil
	if _, err := Sign(card, priv, ""); err == nil {
		t.Fatal("a card with an empty list was signed; it has two canonical forms")
	}
}

func TestTheKeySetHoldsTheKeyTheSignatureNames(t *testing.T) {
	pub, _ := aKey(t)
	raw, _ := json.Marshal(JWKS(pub))
	var set struct {
		Keys []map[string]string `json:"keys"`
	}
	_ = json.Unmarshal(raw, &set)
	if len(set.Keys) != 1 {
		t.Fatalf("%d keys", len(set.Keys))
	}
	k := set.Keys[0]
	x, _ := base64.RawURLEncoding.DecodeString(k["x"])
	if k["kty"] != "OKP" || k["crv"] != "Ed25519" || k["kid"] != KeyID(pub) || !pub.Equal(ed25519.PublicKey(x)) {
		t.Errorf("key %v", k)
	}
	if _, has := k["d"]; has {
		t.Fatal("the key set contains a private key")
	}
}
