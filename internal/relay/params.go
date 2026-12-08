package relay

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// binding is an argument that a tool mirrors into a header (x-mcp-header,
// 2026-07-28): the chain of properties to it, and the header's name, after
// Mcp-Param-.
type binding struct {
	path   []string
	header string
}

// toolBindings are the x-mcp-header annotations of a tool's input schema.
// It fails when one breaks the rules of 2026-07-28: an annotation outside
// a chain of properties from the root, on a property whose type is not
// integer, string or boolean, that is not a header name, or that another
// one of the schema has too, in any case. Then the tool is invalid.
func toolBindings(schema json.RawMessage) ([]binding, error) {
	w := &schemaWalk{names: map[string]bool{}}
	if err := w.schema(schema, nil, true); err != nil {
		return nil, err
	}
	return w.bindings, nil
}

// schemaWalk walks a schema for its annotations.
type schemaWalk struct {
	bindings []binding
	// names are the header names found, in lower case.
	names map[string]bool
}

// The keywords of JSON Schema whose values hold schemas: one schema, an
// array of them, or an object of them by name. An annotation in any of
// them is not reached through properties alone.
var (
	schemaKeywords = []string{
		"additionalProperties", "items", "additionalItems", "contains", "not", "if", "then", "else",
		"propertyNames", "unevaluatedItems", "unevaluatedProperties",
	}
	schemaArrayKeywords  = []string{"prefixItems", "items", "allOf", "anyOf", "oneOf"}
	schemaObjectKeywords = []string{"$defs", "definitions", "patternProperties", "dependentSchemas", "dependencies"}
)

// schema walks raw, a schema at path; static says whether a chain of
// properties alone reaches it from the root. A schema that is not an
// object, such as true, has no annotation.
func (w *schemaWalk) schema(raw json.RawMessage, path []string, static bool) error {
	var keywords map[string]json.RawMessage
	if _ = json.Unmarshal(raw, &keywords); keywords == nil {
		return nil // not an object, or none
	}
	if header, ok := keywords["x-mcp-header"]; ok {
		if err := w.annotation(header, keywords["type"], path, static && len(path) > 0); err != nil {
			return err
		}
	}
	var properties map[string]json.RawMessage
	_ = json.Unmarshal(keywords["properties"], &properties) // none, or not an object: no properties
	for _, name := range slices.Sorted(maps.Keys(properties)) {
		if err := w.schema(properties[name], append(slices.Clone(path), name), static); err != nil {
			return err
		}
	}
	return w.applicators(keywords, path)
}

// applicators walks the schemas in the keywords that hold schemas, where
// no annotation may be.
func (w *schemaWalk) applicators(keywords map[string]json.RawMessage, path []string) error {
	var schemas []json.RawMessage
	for _, k := range schemaKeywords {
		schemas = append(schemas, keywords[k])
	}
	for _, k := range schemaArrayKeywords {
		var array []json.RawMessage
		_ = json.Unmarshal(keywords[k], &array) // not an array: none
		schemas = append(schemas, array...)
	}
	for _, k := range schemaObjectKeywords {
		var object map[string]json.RawMessage
		_ = json.Unmarshal(keywords[k], &object) // not an object: none
		schemas = append(schemas, slices.Collect(maps.Values(object))...)
	}
	for _, s := range schemas {
		if err := w.schema(s, path, false); err != nil {
			return err
		}
	}
	return nil
}

// annotation reads an annotation, raw, on a property at path of type kind;
// static says whether a chain of properties alone reaches the property.
func (w *schemaWalk) annotation(raw, kind json.RawMessage, path []string, static bool) error {
	var name, typ string
	if json.Unmarshal(raw, &name) != nil || !isToken(name) {
		return fmt.Errorf("x-mcp-header %s is not a header name", raw)
	}
	if !static {
		return fmt.Errorf("x-mcp-header %q is not on a property reached through properties alone", name)
	}
	_ = json.Unmarshal(kind, &typ) // not a string: no type
	if typ != "integer" && typ != "string" && typ != "boolean" {
		return fmt.Errorf("x-mcp-header %q is on a property of type %s, not integer, string or boolean", name, cmp.Or(string(kind), "none"))
	}
	if w.names[strings.ToLower(name)] {
		return fmt.Errorf("x-mcp-header %q is on two properties", name)
	}
	w.names[strings.ToLower(name)] = true
	w.bindings = append(w.bindings, binding{path, name})
	return nil
}

// isToken says whether s is a header name (RFC 9110's token).
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(s[i])) && !isAlnum(s[i]) {
			return false
		}
	}
	return true
}

func isAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

// setParams sets in h the header of each binding of a tool called with
// arguments: Mcp-Param-{name}, with the value at the binding's path as a
// header's value. A value that is missing or null has no header, and so
// has one that is not a string, a boolean or a whole number that
// JavaScript holds exactly: the server refuses that call.
func setParams(h http.Header, bindings []binding, arguments json.RawMessage) {
	for _, b := range bindings {
		if value, ok := paramValue(valueAt(arguments, b.path)); ok {
			h.Set("Mcp-Param-"+b.header, value)
		}
	}
}

// valueAt is the value at path in raw, a JSON object, or nil.
func valueAt(raw json.RawMessage, path []string) json.RawMessage {
	for _, key := range path {
		var object map[string]json.RawMessage
		if json.Unmarshal(raw, &object) != nil {
			return nil
		}
		raw = object[key]
	}
	return raw
}

// paramValue is raw, an argument, as a header's value: a string as
// itself, a boolean as true or false, an integer in decimal (2026-07-28's
// value encoding).
func paramValue(raw json.RawMessage) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return "", false
	}
	switch v := v.(type) {
	case string:
		return headerValue(v), true
	case bool:
		return strconv.FormatBool(v), true
	case json.Number:
		return integerText(string(v))
	}
	return "", false
}
