package mcpcli

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// A modern server may mark a tool parameter with `x-mcp-header` in the tool's
// input schema, and a client over HTTP must then repeat that argument's value
// in an `Mcp-Param-<name>` header on every call — so that something in front
// of the server can route or meter by, say, region or tenant without parsing a
// body. The server checks the header against the body and refuses a call where
// they differ.
//
// The protocol is strict about where such a mark may sit, and a client must
// drop a tool whose marks break the rules rather than guess. The rules all
// serve one end: for any call there must be exactly one answer to "what goes
// in this header", readable from the arguments alone.

// mirror is one parameter a tool wants repeated in a header.
type mirror struct {
	header string   // what follows "Mcp-Param-"
	path   []string // the property names leading to it, from the arguments' root
}

// mirrored is a mirror with the value one call gives it.
type mirrored struct {
	header string
	value  string
}

// mirrorsOf reads a tool's `x-mcp-header` marks. An error means the tool
// definition is invalid and the tool must not be offered.
func mirrorsOf(schema json.RawMessage) ([]mirror, error) {
	if len(schema) == 0 {
		return nil, nil
	}
	var root any
	if err := json.Unmarshal(schema, &root); err != nil {
		return nil, nil // a schema that is not JSON is not this function's rule to enforce
	}
	w := &mirrorWalk{seen: map[string]bool{}}
	if err := w.schema(root, atRoot, nil); err != nil {
		return nil, err
	}
	sort.Slice(w.found, func(i, j int) bool { return w.found[i].header < w.found[j].header })
	return w.found, nil
}

// place is where in a schema the walk is standing.
type place int

const (
	atRoot    place = iota // the tool's input schema itself
	inChain                // a property reached from the root through `properties` alone
	elsewhere              // anything else
)

type mirrorWalk struct {
	found []mirror
	seen  map[string]bool // header names, lowercased: a header name has no case
}

// The keywords whose value maps a name to a schema: the keys are names someone
// chose, not keywords, so a property called "x-mcp-header" is a property and
// not a mark.
var schemaMaps = map[string]bool{
	"patternProperties": true, "$defs": true, "definitions": true, "dependentSchemas": true,
}

// The keywords whose value is data, not schema. A default or an example may
// contain anything, including the mark's name, and means nothing by it.
var schemaData = map[string]bool{
	"const": true, "enum": true, "default": true, "examples": true,
}

// schema walks one schema node.
//
// A mark is allowed in exactly one kind of place: on a property reached from
// the root through `properties` and nothing else, because that is the only
// place where the path to the value in a call's arguments is fixed. Under
// `items` there are many values; under `oneOf` or `if` there may be none;
// behind `$ref` the path is not written down at all.
func (w *mirrorWalk) schema(node any, at place, path []string) error {
	switch n := node.(type) {
	case []any:
		for _, item := range n {
			if err := w.schema(item, elsewhere, nil); err != nil {
				return err
			}
		}
	case map[string]any:
		if mark, marked := n["x-mcp-header"]; marked {
			if err := w.mark(n, mark, at, path); err != nil {
				return err
			}
		}
		for key, value := range n {
			switch {
			case key == "x-mcp-header" || schemaData[key]:
			case key == "properties":
				props, _ := value.(map[string]any)
				for name, prop := range props {
					if at == elsewhere {
						if err := w.schema(prop, elsewhere, nil); err != nil {
							return err
						}
						continue
					}
					next := append(append([]string(nil), path...), name)
					if err := w.schema(prop, inChain, next); err != nil {
						return err
					}
				}
			case schemaMaps[key]:
				named, _ := value.(map[string]any)
				for _, sub := range named {
					if err := w.schema(sub, elsewhere, nil); err != nil {
						return err
					}
				}
			default:
				if err := w.schema(value, elsewhere, nil); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (w *mirrorWalk) mark(n map[string]any, mark any, at place, path []string) error {
	if at != inChain {
		return fmt.Errorf("x-mcp-header is only allowed on a parameter reached through `properties` alone")
	}
	where := strings.Join(path, ".")
	name, ok := mark.(string)
	if !ok || name == "" {
		return fmt.Errorf("x-mcp-header on %q must be a non-empty string", where)
	}
	if !isToken(name) {
		return fmt.Errorf("x-mcp-header %q on %q is not a valid header name", name, where)
	}
	switch n["type"] {
	case "string", "integer", "boolean":
	default:
		return fmt.Errorf("x-mcp-header %q is on %q, which is not a string, an integer or a boolean", name, where)
	}
	key := strings.ToLower(name)
	if w.seen[key] {
		return fmt.Errorf("x-mcp-header %q is used by more than one parameter", name)
	}
	w.seen[key] = true
	w.found = append(w.found, mirror{header: name, path: path})
	return nil
}

// isToken reports whether s can be part of an HTTP header name (RFC 9110).
func isToken(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return s != ""
}

// maxSafeInteger is the largest integer a JSON number carries exactly.
const maxSafeInteger = 1<<53 - 1

// mirrorValues reads, from one call's arguments, the value for each header the
// tool asked for. A parameter the call does not give, or gives as null, gets no
// header: the server must not expect one.
func mirrorValues(wanted []mirror, args map[string]any) []mirrored {
	var out []mirrored
	for _, m := range wanted {
		var cur any = args
		for _, key := range m.path {
			obj, ok := cur.(map[string]any)
			if !ok {
				cur = nil
				break
			}
			cur = obj[key]
		}
		var value string
		switch v := cur.(type) {
		case string:
			value = v
		case bool:
			value = strconv.FormatBool(v)
		case float64:
			// Arguments arrive as decoded JSON, where every number is a float.
			// An integer is written the way an integer is written: 42, not
			// 42.0 and not 4.2e+01.
			if v == math.Trunc(v) && math.Abs(v) <= maxSafeInteger {
				value = strconv.FormatInt(int64(v), 10)
			} else {
				value = strconv.FormatFloat(v, 'f', -1, 64)
			}
		case json.Number:
			value = v.String()
		case int:
			value = strconv.Itoa(v)
		case int64:
			value = strconv.FormatInt(v, 10)
		default:
			continue
		}
		out = append(out, mirrored{header: m.header, value: value})
	}
	return out
}
