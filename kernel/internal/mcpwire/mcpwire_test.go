package mcpwire

import "testing"

// The table is the one in the 2026-07-28 revision, row for row: if this
// encoding and the specification's ever disagree, a server checking a header
// against a body would refuse calls this client believes are well-formed.
func TestHeaderValuesAreEncodedAsTheRevisionSays(t *testing.T) {
	for _, c := range []struct{ value, header string }{
		{"us-west1", "us-west1"},
		{"Hello, 世界", "=?base64?SGVsbG8sIOS4lueVjA==?="},
		{" padded ", "=?base64?IHBhZGRlZCA=?="},
		{"line1\nline2", "=?base64?bGluZTEKbGluZTI=?="},
		{"=?base64?literal?=", "=?base64?PT9iYXNlNjQ/bGl0ZXJhbD89?="},
	} {
		if got := EncodeHeaderValue(c.value); got != c.header {
			t.Errorf("EncodeHeaderValue(%q) = %q, want %q", c.value, got, c.header)
		}
		got, ok := DecodeHeaderValue(c.header)
		if !ok || got != c.value {
			t.Errorf("DecodeHeaderValue(%q) = %q, %v; want %q", c.header, got, ok, c.value)
		}
	}
}

func TestEveryValueSurvivesTheRoundTrip(t *testing.T) {
	for _, v := range []string{
		"", " ", "a b", "tab\there", "\ttab first", "file:///projects/my app/config.json",
		"año", "\x00", "\r\n", "?=", "=?base64??=", "=?BASE64?x?=", "ends with space ",
		"x: injected\r\nEvil: 1", "~!@#$%^&*()",
	} {
		h := EncodeHeaderValue(v)
		for i := 0; i < len(h); i++ {
			if h[i] < 0x20 && h[i] != '\t' || h[i] > 0x7E {
				t.Errorf("EncodeHeaderValue(%q) = %q carries a byte no header may", v, h)
			}
		}
		if h == "" || h[0] == ' ' || h[len(h)-1] == ' ' {
			t.Errorf("EncodeHeaderValue(%q) = %q would be trimmed on the way", v, h)
		}
		got, ok := DecodeHeaderValue(h)
		if !ok || got != v {
			t.Errorf("%q came back as %q (ok=%v) through %q", v, got, ok, h)
		}
	}
}

func TestAValueThatOnlyClaimsToBeEncodedIsRefused(t *testing.T) {
	for _, h := range []string{"=?base64?***?=", "=?base64?SGVsbG8?=", "caf\xc3\xa9", "line\nbreak"} {
		if got, ok := DecodeHeaderValue(h); ok {
			t.Errorf("DecodeHeaderValue(%q) = %q; it should have been refused", h, got)
		}
	}
}

func TestPickPrefersOursAmongTheirs(t *testing.T) {
	ours := []string{"c", "b", "a"}
	if got := Pick(ours, []string{"a", "b"}); got != "b" {
		t.Errorf("Pick = %q, want the first of ours that they have", got)
	}
	if got := Pick(ours, []string{"x"}); got != "" {
		t.Errorf("Pick = %q with nothing in common", got)
	}
	if !IsModern(V20260728) || IsModern(V20251125) {
		t.Error("IsModern has the eras wrong")
	}
	for _, code := range []int{CodeHeaderMismatch, CodeMissingClientCapability, CodeUnsupportedProtocolVersion} {
		if !IsModernError(code) {
			t.Errorf("%d is a modern error", code)
		}
	}
	for _, code := range []int{CodeMethodNotFound, CodeInvalidParams, -32000, -32002} {
		if IsModernError(code) {
			t.Errorf("%d is not a modern error: a legacy server may send it", code)
		}
	}
}
