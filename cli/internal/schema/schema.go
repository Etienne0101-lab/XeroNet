// Package schema validates decoded YAML/JSON config against the NGP-FI JSON
// Schema (config/schema/ngpfi.schema.json). It implements the subset of JSON
// Schema the schema file actually uses (ADR-002): type, required,
// properties, additionalProperties:false, enum, pattern, minimum, maximum,
// minItems, items. A test asserts the schema uses no keyword outside this
// subset, so schema/validator drift fails loudly instead of silently.
package schema

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"

	schemafs "ngpfi/config/schema"
)

// schemaJSON is the embedded NGP-FI schema (single source of truth).
var schemaJSON = schemafs.SchemaJSON

// SupportedKeywords is the JSON-Schema subset this validator implements.
var SupportedKeywords = map[string]bool{
	"$id": true, "$schema": true, "title": true, "description": true,
	"type": true, "required": true, "properties": true,
	"additionalProperties": true, "enum": true, "pattern": true,
	"minimum": true, "maximum": true, "minItems": true, "items": true,
}

// Schema is a parsed JSON Schema document (subset).
type Schema struct {
	raw map[string]interface{}
}

// Load returns the embedded NGP-FI schema.
func Load() (*Schema, error) {
	var raw map[string]interface{}
	if err := json.Unmarshal(schemaJSON, &raw); err != nil {
		return nil, fmt.Errorf("embedded schema is not valid JSON: %w", err)
	}
	return &Schema{raw: raw}, nil
}

// UnsupportedKeywords walks the schema and returns any keyword outside the
// implemented subset (excluding annotation keywords handled above).
func (s *Schema) UnsupportedKeywords() []string {
	var bad []string
	var walk func(node interface{}, path string)
	walk = func(node interface{}, path string) {
		m, ok := node.(map[string]interface{})
		if !ok {
			return
		}
		for k, v := range m {
			if !SupportedKeywords[k] {
				bad = append(bad, path+"/"+k)
				continue
			}
			switch k {
			case "properties":
				if pm, ok := v.(map[string]interface{}); ok {
					for name, sub := range pm {
						walk(sub, path+"/properties/"+name)
					}
				}
			case "items":
				walk(v, path+"/items")
			}
		}
	}
	walk(s.raw, "")
	sort.Strings(bad)
	return bad
}

// Validate checks data against the schema and returns every violation found.
// data must be JSON-decoded (map[string]interface{} / []interface{} / scalar).
func (s *Schema) Validate(data interface{}) []string {
	var errs []string
	validateValue(data, s.raw, "$", &errs)
	return errs
}

func validateValue(data interface{}, sch map[string]interface{}, path string, errs *[]string) {
	// type
	if t, ok := sch["type"].(string); ok {
		if !typeMatches(data, t) {
			*errs = append(*errs, fmt.Sprintf("%s: expected type %s, got %s", path, t, jsonType(data)))
			return
		}
	}
	// enum
	if enum, ok := sch["enum"].([]interface{}); ok {
		found := false
		for _, e := range enum {
			if fmt.Sprintf("%v", e) == fmt.Sprintf("%v", data) {
				found = true
				break
			}
		}
		if !found {
			*errs = append(*errs, fmt.Sprintf("%s: value %v is not one of %v", path, data, enum))
		}
	}
	// pattern (strings)
	if pat, ok := sch["pattern"].(string); ok {
		if str, isStr := data.(string); isStr {
			re, err := regexp.Compile(pat)
			if err != nil {
				*errs = append(*errs, fmt.Sprintf("%s: schema pattern %q does not compile: %v", path, pat, err))
			} else if !re.MatchString(str) {
				*errs = append(*errs, fmt.Sprintf("%s: %q does not match pattern %q", path, str, pat))
			}
		}
	}
	// numeric bounds
	if num, ok := toFloat(data); ok {
		if min, ok := sch["minimum"].(float64); ok && num < min {
			*errs = append(*errs, fmt.Sprintf("%s: %v is below minimum %v", path, data, min))
		}
		if max, ok := sch["maximum"].(float64); ok && num > max {
			*errs = append(*errs, fmt.Sprintf("%s: %v is above maximum %v", path, data, max))
		}
	}
	switch v := data.(type) {
	case map[string]interface{}:
		if req, ok := sch["required"].([]interface{}); ok {
			for _, r := range req {
				key, _ := r.(string)
				if _, present := v[key]; !present {
					*errs = append(*errs, fmt.Sprintf("%s: missing required key %q", path, key))
				}
			}
		}
		props, _ := sch["properties"].(map[string]interface{})
		if ap, ok := sch["additionalProperties"]; ok {
			if b, isBool := ap.(bool); isBool && !b {
				for k := range v {
					if _, known := props[k]; !known {
						*errs = append(*errs, fmt.Sprintf("%s: unknown key %q (not in schema)", path, k))
					}
				}
			}
		}
		for k, val := range v {
			if ps, ok := props[k].(map[string]interface{}); ok {
				validateValue(val, ps, path+"."+k, errs)
			}
		}
	case []interface{}:
		if min, ok := sch["minItems"].(float64); ok && float64(len(v)) < min {
			*errs = append(*errs, fmt.Sprintf("%s: array has %d items, minimum is %d", path, len(v), int(min)))
		}
		if items, ok := sch["items"].(map[string]interface{}); ok {
			for i, item := range v {
				validateValue(item, items, fmt.Sprintf("%s[%d]", path, i), errs)
			}
		}
	}
}

func typeMatches(data interface{}, t string) bool {
	switch t {
	case "object":
		_, ok := data.(map[string]interface{})
		return ok
	case "array":
		_, ok := data.([]interface{})
		return ok
	case "string":
		_, ok := data.(string)
		return ok
	case "boolean":
		_, ok := data.(bool)
		return ok
	case "integer":
		switch n := data.(type) {
		case int:
			return true
		case int64:
			return true
		case float64:
			return n == float64(int64(n))
		case json.Number:
			_, err := n.Int64()
			return err == nil
		}
		return false
	case "number":
		_, ok := toFloat(data)
		return ok
	}
	return false
}

func toFloat(data interface{}) (float64, bool) {
	switch n := data.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

func jsonType(data interface{}) string {
	switch data.(type) {
	case map[string]interface{}:
		return "object"
	case []interface{}:
		return "array"
	case string:
		return "string"
	case bool:
		return "boolean"
	case float64, int, int64:
		return "number"
	case nil:
		return "null"
	}
	return fmt.Sprintf("%T", data)
}
