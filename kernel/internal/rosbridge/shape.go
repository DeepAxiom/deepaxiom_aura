package rosbridge

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// A Shape is what a message of one ROS type may contain, and Check is the
// reason it exists.
//
// A bridge does not tell a client that a publish was refused. A message with a
// field the type does not have, or a string where a number goes, is dropped
// and the only trace is a line in the bridge's own log on the robot; the
// client is told nothing, and the protocol has no message to tell it with. A
// number that does not fit its field is worse: it is published, wrapped — 300
// into a uint8 arrives as 44. Both were observed against rosbridge 2.7.1 on
// ROS 2 Jazzy.
//
// So what is about to be sent is checked here first, against the type as the
// robot's own rosapi describes it, and refused with a reason when it does not
// fit. Check is deliberately at least as strict as the bridge: whatever passes
// it is something the bridge was seen to accept and publish as written.
type Shape struct {
	// Root is the type a message must be, as rosapi spells it: the package and
	// the name, without the `msg`, `srv` or `action` in between.
	Root string `json:"root"`
	// Defs is Root and every type it is made of.
	Defs map[string]TypeDef `json:"defs"`
}

// TypeDef is one type's fields, in rosapi's own spelling so that what was
// read from the robot is stored as it was read.
type TypeDef struct {
	Type   string   `json:"type"`
	Names  []string `json:"fieldnames"`
	Types  []string `json:"fieldtypes"`
	Arrays []int    `json:"fieldarraylen"` // -1 one value, 0 any number, n exactly n
}

// newShape builds a Shape from the `typedefs` rosapi answers with, the first
// of which is the type that was asked about.
func newShape(defs []TypeDef) (*Shape, error) {
	if len(defs) == 0 {
		return nil, fmt.Errorf("the robot does not know that type")
	}
	s := &Shape{Root: defs[0].Type, Defs: map[string]TypeDef{}}
	for _, d := range defs {
		if len(d.Names) != len(d.Types) || len(d.Names) != len(d.Arrays) {
			return nil, fmt.Errorf("type %s is described inconsistently", d.Type)
		}
		s.Defs[d.Type] = d
	}
	return s, nil
}

// integer ranges, by ROS type. `octet`, `byte` and `char` are one unsigned
// byte in ROS 2.
var intRange = map[string][2]string{
	"int8": {"-128", "127"}, "uint8": {"0", "255"},
	"octet": {"0", "255"}, "byte": {"0", "255"}, "char": {"0", "255"},
	"int16": {"-32768", "32767"}, "uint16": {"0", "65535"},
	"int32": {"-2147483648", "2147483647"}, "uint32": {"0", "4294967295"},
	"int64":  {"-9223372036854775808", "9223372036854775807"},
	"uint64": {"0", "18446744073709551615"},
}

func isFloat(t string) bool {
	return t == "float" || t == "double" || t == "float32" || t == "float64"
}

func isString(t string) bool {
	return strings.HasPrefix(t, "string") || strings.HasPrefix(t, "wstring")
}

func isBool(t string) bool { return t == "boolean" || t == "bool" }

// elementType undoes what rosapi does to a bounded sequence, which it reports
// as its element type, a comma and the bound.
func elementType(t string) string {
	if i := strings.IndexByte(t, ','); i >= 0 {
		t = t[:i]
	}
	return strings.TrimSpace(t)
}

// Check reports why a message does not fit, or nil when it does.
//
// A field left out is fine — the bridge fills it with the type's default — and
// a field the type does not have is not, because it is nearly always a
// misspelling of one it does have, and the default would then be sent in its
// place.
func (s *Shape) Check(raw json.RawMessage) error {
	if s == nil {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return fmt.Errorf("the message is not JSON: %v", err)
	}
	if dec.More() {
		return fmt.Errorf("the message is more than one JSON value")
	}
	return s.object(s.Root, v, "")
}

func (s *Shape) object(typ string, v any, path string) error {
	obj, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("%s must be an object with the fields of %s, and it is %s",
			where(path), typ, kind(v))
	}
	def, known := s.Defs[typ]
	if !known {
		// rosapi described the outer type and not this one. Nothing to check
		// against; an object is as much as can be asked.
		return nil
	}
	for name, val := range obj {
		i := indexOf(def.Names, name)
		if i < 0 {
			return fmt.Errorf("%s has no field %q; it has %s",
				describe(path, typ), name, strings.Join(def.Names, ", "))
		}
		at := name
		if path != "" {
			at = path + "." + name
		}
		if err := s.field(elementType(def.Types[i]), def.Arrays[i], val, at); err != nil {
			return err
		}
	}
	return nil
}

func (s *Shape) field(typ string, array int, v any, path string) error {
	if v == nil {
		return fmt.Errorf("%s is null; leave a field out to get its default", path)
	}
	if array < 0 {
		return s.value(typ, v, path)
	}
	// A byte array may come as base64, which is how the bridge sends one. Only
	// for uint8 and char: an `octet` array given as a string is refused by the
	// bridge.
	if str, ok := v.(string); ok && (typ == "uint8" || typ == "char") {
		data, err := base64.StdEncoding.DecodeString(str)
		if err != nil {
			return fmt.Errorf("%s is a string and not base64: %v", path, err)
		}
		if array > 0 && len(data) != array {
			return fmt.Errorf("%s must be exactly %d bytes, and it is %d", path, array, len(data))
		}
		return nil
	}
	list, ok := v.([]any)
	if !ok {
		return fmt.Errorf("%s must be a list of %s, and it is %s", path, typ, kind(v))
	}
	if array > 0 && len(list) != array {
		return fmt.Errorf("%s must have exactly %d elements, and it has %d", path, array, len(list))
	}
	for i, el := range list {
		if el == nil {
			return fmt.Errorf("%s[%d] is null", path, i)
		}
		if err := s.value(typ, el, path+"["+strconv.Itoa(i)+"]"); err != nil {
			return err
		}
	}
	return nil
}

func (s *Shape) value(typ string, v any, path string) error {
	switch {
	case isBool(typ):
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("%s must be true or false, and it is %s", path, kind(v))
		}
	case isString(typ):
		if _, ok := v.(string); !ok {
			return fmt.Errorf("%s must be a string, and it is %s", path, kind(v))
		}
	case isFloat(typ):
		n, ok := v.(json.Number)
		if !ok {
			return fmt.Errorf("%s must be a number, and it is %s", path, kind(v))
		}
		f, err := n.Float64()
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			return fmt.Errorf("%s is not a number a %s can hold: %s", path, typ, n)
		}
		if typ == "float" || typ == "float32" {
			if a := math.Abs(f); a > math.MaxFloat32 {
				return fmt.Errorf("%s does not fit a 32-bit float: %s", path, n)
			}
		}
	case intRange[typ] != [2]string{}:
		n, ok := v.(json.Number)
		if !ok {
			return fmt.Errorf("%s must be a whole number, and it is %s", path, kind(v))
		}
		if strings.ContainsAny(string(n), ".eE") {
			// The bridge refuses 1.0 for an integer field as readily as 1.5.
			return fmt.Errorf("%s must be a whole number written without a fraction, and it is %s", path, n)
		}
		if !inRange(string(n), intRange[typ]) {
			return fmt.Errorf("%s does not fit a %s (%s to %s): %s",
				path, typ, intRange[typ][0], intRange[typ][1], n)
		}
	default:
		// A message inside a message. A time may also be the word "now", which
		// the bridge replaces with the robot's clock.
		if str, ok := v.(string); ok && (typ == "builtin_interfaces/Time" || typ == "builtin_interfaces/msg/Time") {
			if str == "now" {
				return nil
			}
			return fmt.Errorf("%s is a time: an object with sec and nanosec, or the word \"now\"", path)
		}
		return s.object(typ, v, path)
	}
	return nil
}

// inRange compares decimal integers as text, so that a number too large for
// any machine word is still judged rather than failing to parse.
func inRange(n string, r [2]string) bool {
	return cmpDecimal(n, r[0]) >= 0 && cmpDecimal(n, r[1]) <= 0
}

func cmpDecimal(a, b string) int {
	na, nb := strings.HasPrefix(a, "-"), strings.HasPrefix(b, "-")
	a, b = strings.TrimLeft(strings.TrimPrefix(a, "-"), "0"), strings.TrimLeft(strings.TrimPrefix(b, "-"), "0")
	if a == "" {
		na = false // -0 is 0
	}
	if b == "" {
		nb = false
	}
	switch {
	case na && !nb:
		return -1
	case !na && nb:
		return 1
	}
	c := 0
	switch {
	case len(a) != len(b):
		c = 1
		if len(a) < len(b) {
			c = -1
		}
	default:
		c = strings.Compare(a, b)
	}
	if na {
		return -c
	}
	return c
}

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

func where(path string) string {
	if path == "" {
		return "the message"
	}
	return path
}

func describe(path, typ string) string {
	if path == "" {
		return typ
	}
	return path + " (" + typ + ")"
}

func kind(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case bool:
		return "true or false"
	case string:
		if len(t) > 24 {
			t = t[:24] + "…"
		}
		return fmt.Sprintf("the string %q", t)
	case json.Number:
		return "the number " + string(t)
	case []any:
		return "a list"
	case map[string]any:
		return "an object"
	}
	return "something else"
}

// Outline is the shape written for a reader — a planner, a model, a person at
// a terminal — who has to compose a message and has no other way to learn
// what goes in it: `{linear: {x, y, z: double}, angular: {x, y, z: double}}`.
// It is cut at limit characters.
func (s *Shape) Outline(limit int) string {
	if s == nil {
		return ""
	}
	var b strings.Builder
	s.outline(&b, s.Root, 0)
	out := b.String()
	if limit > 0 && len(out) > limit {
		out = out[:limit] + "…"
	}
	return out
}

func (s *Shape) outline(b *strings.Builder, typ string, depth int) {
	def, ok := s.Defs[typ]
	if !ok || depth > 6 {
		b.WriteString(typ)
		return
	}
	b.WriteByte('{')
	// Neighbouring fields of one plain type are written together, which is
	// what keeps a pose from taking four lines.
	for i := 0; i < len(def.Names); {
		if i > 0 {
			b.WriteString(", ")
		}
		t, arr := elementType(def.Types[i]), def.Arrays[i]
		j := i + 1
		_, nested := s.Defs[t]
		for !nested && j < len(def.Names) && elementType(def.Types[j]) == t && def.Arrays[j] == arr {
			j++
		}
		b.WriteString(strings.Join(def.Names[i:j], ", "))
		b.WriteString(": ")
		if nested {
			s.outline(b, t, depth+1)
		} else {
			b.WriteString(t)
		}
		switch {
		case arr == 0:
			b.WriteString("[]")
		case arr > 0:
			b.WriteString("[" + strconv.Itoa(arr) + "]")
		}
		i = j
	}
	b.WriteByte('}')
}

// Types is every type name the shape mentions, sorted; for a test and for a
// log line.
func (s *Shape) Types() []string {
	out := make([]string, 0, len(s.Defs))
	for t := range s.Defs {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}
