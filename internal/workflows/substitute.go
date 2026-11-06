package workflows

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// placeholderRE matches {name}, {name.path}, and {steps.<id>.<path>}.
// The first character must be a letter or underscore so JSON-ish or regex
// text such as "{3}" or "{ }" is left alone.
var placeholderRE = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_\-]*(?:\.[A-Za-z0-9_\-]+)*)\}`)

// scope resolves placeholder names against workflow args and step outputs.
type scope struct {
	args  map[string]any
	steps map[string]any // step id -> parsed output (JSON value or text)
}

// lookup resolves a dotted placeholder name. "steps.<id>.<path>" walks an
// earlier step's output; anything else walks the workflow args.
func (sc scope) lookup(name string) (any, bool) {
	parts := strings.Split(name, ".")
	var cur any
	if parts[0] == "steps" {
		if len(parts) < 2 {
			return nil, false
		}
		out, ok := sc.steps[parts[1]]
		if !ok {
			return nil, false
		}
		cur, parts = out, parts[2:]
	} else {
		v, ok := sc.args[parts[0]]
		if !ok {
			return nil, false
		}
		cur, parts = v, parts[1:]
	}
	for _, p := range parts {
		switch t := cur.(type) {
		case map[string]any:
			v, ok := t[p]
			if !ok {
				return nil, false
			}
			cur = v
		case []any:
			i, err := strconv.Atoi(p)
			if err != nil || i < 0 || i >= len(t) {
				return nil, false
			}
			cur = t[i]
		default:
			return nil, false
		}
	}
	return cur, true
}

// substitute walks a decoded JSON value and fills placeholders in strings.
//
//   - A string that is exactly "{x}" is replaced by the raw value of x (any
//     JSON type). If x is unresolved the value is dropped (removed from its
//     parent object/array), so tools see a missing argument rather than a
//     literal placeholder.
//   - Placeholders embedded in a longer string are string-substituted:
//     strings verbatim, null as "", other values JSON-encoded; unresolved
//     placeholders become "".
//
// The second return value is false when the value should be dropped.
func (sc scope) substitute(v any) (any, bool) {
	switch t := v.(type) {
	case string:
		if m := placeholderRE.FindStringSubmatch(t); m != nil && m[0] == t {
			val, ok := sc.lookup(m[1])
			return val, ok
		}
		if !strings.Contains(t, "{") {
			return t, true
		}
		return placeholderRE.ReplaceAllStringFunc(t, func(ph string) string {
			val, ok := sc.lookup(ph[1 : len(ph)-1])
			if !ok {
				return ""
			}
			return stringify(val)
		}), true
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if nv, keep := sc.substitute(val); keep {
				out[k] = nv
			}
		}
		return out, true
	case []any:
		out := make([]any, 0, len(t))
		for _, val := range t {
			if nv, keep := sc.substitute(val); keep {
				out = append(out, nv)
			}
		}
		return out, true
	default:
		return v, true
	}
}

// substituteArgs applies substitute to a step's argument object.
func (sc scope) substituteArgs(args map[string]any) map[string]any {
	out, _ := sc.substitute(args)
	m, _ := out.(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	return m
}

func stringify(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return ""
		}
		return string(b)
	}
}
