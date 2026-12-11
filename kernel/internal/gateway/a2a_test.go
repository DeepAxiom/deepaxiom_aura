package gateway

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"aura/kernel/internal/a2a"
	"aura/kernel/internal/signing"
)

// getRaw returns the status and the body exactly as it was served: a signature
// is checked over the bytes that arrived.
func getRaw(t *testing.T, h http.Handler, target string) (int, []byte) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec.Code, rec.Body.Bytes()
}

func withIdentity(t *testing.T, g *Gateway) ed25519.PublicKey {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	g.Node.Keys = &signing.Keypair{Public: pub, Private: priv}
	return pub
}

func TestTheAgentCardIsServedSignedByTheNodesIdentity(t *testing.T) {
	g, h := testGateway(t)
	pub := withIdentity(t, g)
	g.Auth = &Auth{Token: "s3cret"} // read by the card; this handler was built without it
	registerLive(g, "acme/logical/test", nil)

	code, raw := getRaw(t, h, "https://robot.example"+a2a.CardPath)
	if code != 200 {
		t.Fatalf("status %d: %s", code, raw)
	}
	if err := a2a.Verify(raw, pub); err != nil {
		t.Fatalf("the served card does not verify against the node's key: %v", err)
	}
	var card a2a.Card
	if err := json.Unmarshal(raw, &card); err != nil {
		t.Fatal(err)
	}
	if len(card.Skills) != 1 || card.Skills[0].ID != "acme/logical/test" {
		t.Errorf("skills %+v, want the live catalogue", card.Skills)
	}
	// Asked for over TLS, the addresses it gives are TLS addresses.
	if got := card.SupportedInterfaces[0].URL; got != "wss://robot.example/v1/stream" {
		t.Errorf("interface url %q", got)
	}
	if len(card.SecurityRequirements) != 1 {
		t.Errorf("a node with a token does not say it needs one: %s", raw)
	}

	// The key set the signature points at holds that same key.
	code, set := getRaw(t, h, "https://robot.example"+a2a.JWKSPath)
	if code != 200 {
		t.Fatalf("key set: status %d", code)
	}
	var jwks struct {
		Keys []map[string]string `json:"keys"`
	}
	_ = json.Unmarshal(set, &jwks)
	if len(jwks.Keys) != 1 || jwks.Keys[0]["kid"] != a2a.KeyID(pub) {
		t.Errorf("key set %s does not hold the key that signed the card", set)
	}
}

func TestTheCardIsTheSameAtThePathA2AUsedBefore(t *testing.T) {
	g, h := testGateway(t)
	pub := withIdentity(t, g)
	registerLive(g, "acme/logical/test", nil)

	_, now := getRaw(t, h, a2a.CardPath)
	code, before := getRaw(t, h, a2a.LegacyCardPath)
	if code != 200 {
		t.Fatalf("the old path answered %d", code)
	}
	if err := a2a.Verify(before, pub); err != nil {
		t.Fatalf("the card at the old path does not verify: %v", err)
	}
	a, _ := a2a.Canonical(now)
	b, _ := a2a.Canonical(before)
	if string(a) != string(b) {
		t.Errorf("the two paths serve different cards:\n%s\n%s", a, b)
	}
	// Plain HTTP, and no token configured: the card says so too.
	var card a2a.Card
	_ = json.Unmarshal(now, &card)
	if got := card.SupportedInterfaces[0].URL; got != "ws://example.com/v1/stream" {
		t.Errorf("interface url %q", got)
	}
	if card.SecuritySchemes != nil {
		t.Errorf("a node with no token declares one: %s", now)
	}
}

func TestANodeWithNothingConnectedServesNoCard(t *testing.T) {
	g, h := testGateway(t)
	withIdentity(t, g)
	for _, path := range []string{a2a.CardPath, a2a.LegacyCardPath} {
		code, raw := getRaw(t, h, path)
		if code != 404 {
			t.Errorf("%s answered %d with an empty catalogue: %s", path, code, raw)
		}
	}
}

func TestANodeWithoutAnIdentityServesAnUnsignedCardAndNoKeys(t *testing.T) {
	g, h := testGateway(t) // built with no keypair
	registerLive(g, "acme/logical/test", nil)

	code, raw := getRaw(t, h, a2a.CardPath)
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	var card a2a.Card
	_ = json.Unmarshal(raw, &card)
	if len(card.Signatures) != 0 {
		t.Errorf("a node with no key signed its card: %s", raw)
	}
	if code, _ := getRaw(t, h, a2a.JWKSPath); code != 404 {
		t.Errorf("a node with no key served a key set: status %d", code)
	}
}
