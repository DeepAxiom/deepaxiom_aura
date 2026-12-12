package rosbridge

import (
	"encoding/json"
	"strings"
	"testing"
)

// Shapes as a real rosapi on Jazzy described them.
var (
	twistDefs = []TypeDef{
		{Type: "geometry_msgs/Twist", Names: []string{"linear", "angular"},
			Types: []string{"geometry_msgs/Vector3", "geometry_msgs/Vector3"}, Arrays: []int{-1, -1}},
		{Type: "geometry_msgs/Vector3", Names: []string{"x", "y", "z"},
			Types: []string{"double", "double", "double"}, Arrays: []int{-1, -1, -1}},
	}
	penDefs = []TypeDef{{Type: "turtlesim/SetPen_Request", Names: []string{"r", "g", "b", "width", "off"},
		Types: []string{"uint8", "uint8", "uint8", "uint8", "uint8"}, Arrays: []int{-1, -1, -1, -1, -1}}}
	mixedDefs = []TypeDef{
		{Type: "test/Mixed", Names: []string{"cov", "bytes", "octets", "name", "flag", "big", "f32", "stamp", "points", "tags"},
			Types:  []string{"double", "uint8", "octet", "string", "boolean", "int64", "float", "builtin_interfaces/Time", "geometry_msgs/Vector3", "string, 4"},
			Arrays: []int{36, 0, 0, -1, -1, -1, -1, -1, 0, 0}},
		{Type: "builtin_interfaces/Time", Names: []string{"sec", "nanosec"},
			Types: []string{"int32", "uint32"}, Arrays: []int{-1, -1}},
		twistDefs[1],
	}
)

func must(t *testing.T, defs []TypeDef) *Shape {
	t.Helper()
	s, err := newShape(defs)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAMessageThatFitsItsTypePasses(t *testing.T) {
	cov := "[" + strings.TrimSuffix(strings.Repeat("0.5,", 36), ",") + "]"
	for _, tc := range []struct {
		defs []TypeDef
		msg  string
	}{
		{twistDefs, `{"linear": {"x": 0.2}, "angular": {"z": -1}}`},
		{twistDefs, `{}`},
		{penDefs, `{"r": 255, "g": 0, "b": 0, "width": 3, "off": 0}`},
		{mixedDefs, `{"cov": ` + cov + `}`},
		{mixedDefs, `{"bytes": "AAEC", "octets": [0, 255], "name": "x", "flag": true, "big": 9223372036854775807}`},
		{mixedDefs, `{"bytes": [1, 2, 3]}`},
		{mixedDefs, `{"stamp": "now"}`},
		{mixedDefs, `{"stamp": {"sec": 1, "nanosec": 2}}`},
		{mixedDefs, `{"points": [{"x": 1}, {"y": 2}], "tags": ["a", "b"]}`},
		{mixedDefs, `{"f32": 3.4e38}`},
	} {
		if err := must(t, tc.defs).Check(json.RawMessage(tc.msg)); err != nil {
			t.Errorf("%s was refused: %v", tc.msg, err)
		}
	}
}

// Every case here is one the real bridge was seen to drop without a word, or
// to publish bent.
func TestWhatTheBridgeWouldLoseOrBendIsRefusedWithAReason(t *testing.T) {
	for _, tc := range []struct {
		defs []TypeDef
		msg  string
		says string
	}{
		{twistDefs, `{"linear": {"x": "fast"}}`, "linear.x must be a number"},
		{twistDefs, `{"speed": 3}`, `no field "speed"`},
		{twistDefs, `{"linear": 5}`, "linear must be an object"},
		{twistDefs, `{"linear": [1, 2]}`, "linear must be an object"},
		{twistDefs, `{"linear": {"x": true}}`, "must be a number"},
		{twistDefs, `{"linear": {"x": null}}`, "null"},
		{twistDefs, `[7]`, "the message must be an object"},
		{twistDefs, `"7"`, "the message must be an object"},
		{penDefs, `{"r": 300}`, "does not fit a uint8"},
		{penDefs, `{"r": -1}`, "does not fit a uint8"},
		{penDefs, `{"r": 1.0}`, "without a fraction"},
		{penDefs, `{"r": 1.5}`, "without a fraction"},
		{penDefs, `{"r": "7"}`, "whole number"},
		{mixedDefs, `{"big": 99999999999999999999}`, "does not fit a int64"},
		{mixedDefs, `{"cov": [1.0, 2.0]}`, "exactly 36"},
		{mixedDefs, `{"octets": "AAEC"}`, "must be a list"},
		{mixedDefs, `{"bytes": "!!!"}`, "not base64"},
		{mixedDefs, `{"stamp": "yesterday"}`, "the word \"now\""},
		{mixedDefs, `{"flag": 1}`, "true or false"},
		{mixedDefs, `{"name": 5}`, "must be a string"},
		{mixedDefs, `{"tags": "x"}`, "must be a list"},
		{mixedDefs, `{"points": [{"x": "a"}]}`, "points[0].x"},
		{mixedDefs, `{"f32": 1e39}`, "32-bit float"},
		{mixedDefs, `{} {}`, "more than one"},
	} {
		err := must(t, tc.defs).Check(json.RawMessage(tc.msg))
		if err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: err = %v, want one saying %q", tc.msg, err, tc.says)
		}
	}
}

func TestDecimalComparisonHandlesSignsAndLength(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"0", "-0", 0}, {"-1", "0", -1}, {"10", "9", 1}, {"-10", "-9", -1},
		{"18446744073709551615", "18446744073709551616", -1}, {"007", "7", 0},
	} {
		if got := cmpDecimal(tc.a, tc.b); got != tc.want {
			t.Errorf("cmp(%s, %s) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestTheOutlineIsWhatAReaderNeedsToComposeAMessage(t *testing.T) {
	got := must(t, twistDefs).Outline(0)
	want := "{linear: {x, y, z: double}, angular: {x, y, z: double}}"
	if got != want {
		t.Errorf("outline = %s, want %s", got, want)
	}
	if o := must(t, mixedDefs).Outline(0); !strings.Contains(o, "cov: double[36]") || !strings.Contains(o, "bytes: uint8[]") {
		t.Errorf("arrays are not shown: %s", o)
	}
	if o := must(t, twistDefs).Outline(10); len(o) > 14 {
		t.Errorf("not cut: %s", o)
	}
}

func TestAnInconsistentDescriptionIsNotTrusted(t *testing.T) {
	if _, err := newShape([]TypeDef{{Type: "x/Y", Names: []string{"a"}, Types: nil, Arrays: []int{-1}}}); err == nil {
		t.Error("a description whose lists disagree was accepted")
	}
	if _, err := newShape(nil); err == nil {
		t.Error("an empty description was accepted")
	}
}
