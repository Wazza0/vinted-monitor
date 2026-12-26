package mcp

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// schema is a JSON Schema object. Only features that every MCP client understands are used.
type schema = map[string]any

func text(desc string) schema    { return schema{"type": "string", "description": desc} }
func number(desc string) schema  { return schema{"type": "number", "description": desc} }
func integer(desc string) schema { return schema{"type": "integer", "description": desc} }
func boolean(desc string) schema { return schema{"type": "boolean", "description": desc} }

func oneOf(desc string, values ...string) schema {
	return schema{"type": "string", "description": desc, "enum": values}
}

func listOf(kind, desc string) schema {
	return schema{"type": "array", "description": desc, "items": schema{"type": kind}}
}

func withDefault(s schema, value any) schema {
	s["default"] = value
	return s
}

// object describes a tool's arguments. Unknown ones are refused, so that a misspelt filter is
// reported rather than ignored.
func object(props schema, required ...string) schema {
	s := schema{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func merge(parts ...schema) schema {
	out := schema{}
	for _, part := range parts {
		maps.Copy(out, part)
	}
	return out
}

// validate checks arguments against the subset of JSON Schema used above.
func validate(s schema, args map[string]any) error {
	props, _ := s["properties"].(schema)
	if required, ok := s["required"].([]string); ok {
		for _, name := range required {
			if v, ok := args[name]; !ok || v == nil || v == "" {
				return fmt.Errorf("%s is required", name)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(args)) {
		prop, ok := props[name].(schema)
		if !ok {
			return fmt.Errorf("unknown argument %q; this tool takes %s", name, strings.Join(slices.Sorted(maps.Keys(props)), ", "))
		}
		if err := checkType(name, prop, args[name]); err != nil {
			return err
		}
	}
	return nil
}

func checkType(name string, prop schema, value any) error {
	if value == nil {
		return nil // The same as leaving it out.
	}
	want, _ := prop["type"].(string)
	ok := false
	switch want {
	case "string":
		_, ok = value.(string)
	case "boolean":
		_, ok = value.(bool)
	case "number":
		_, ok = value.(json.Number)
	case "integer":
		if n, isNumber := value.(json.Number); isNumber {
			_, err := n.Int64()
			ok = err == nil
		}
	case "object":
		_, ok = value.(map[string]any)
	case "array":
		var list []any
		if list, ok = value.([]any); ok {
			item, _ := prop["items"].(schema)
			for i, v := range list {
				if err := checkType(fmt.Sprintf("%s[%d]", name, i), item, v); err != nil {
					return err
				}
			}
		}
	}
	if !ok {
		return fmt.Errorf("%s must be of type %s", name, want)
	}
	if allowed, isEnum := prop["enum"].([]string); isEnum && !slices.Contains(allowed, value.(string)) {
		return fmt.Errorf("%s must be one of %s", name, strings.Join(allowed, ", "))
	}
	return nil
}
