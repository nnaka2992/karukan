package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// The write tools describe their arguments and results with the API's own
// schemas, which they take from api/openapi.yaml as the server runs: the
// document is the one source, so a tool cannot drift from the API.
//
// A schema of the document is JSON Schema 2020-12, which MCP's clients read,
// with $ref to the document's components, which a tool's schema cannot
// have: each $ref is replaced by the schema it names (resolver), but a
// component that refers to itself (a search's condition), which goes in
// the tool's $defs once, referred to there. The one
// keyword of OpenAPI that a schema of a request or a result has is
// discriminator: it is dropped, as each operation's schema names its op
// with const, which says the same to a validator.

// object is a JSON object that keeps its members in the order the document
// writes them: a tool's arguments are listed in that order.
type object []member

type member struct {
	name  string
	value any
}

// get is the value of o's member name, and whether o has one.
func (o object) get(name string) (any, bool) {
	for _, m := range o {
		if m.name == name {
			return m.value, true
		}
	}
	return nil, false
}

// without is o without its member name.
func (o object) without(name string) object {
	return slices.DeleteFunc(slices.Clone(o), func(m member) bool { return m.name == name })
}

// with is o with v the value of its member name.
func (o object) with(name string, v any) object {
	o = slices.Clone(o)
	for i := range o {
		if o[i].name == name {
			o[i].value = v
		}
	}
	return o
}

// MarshalJSON writes o's members in their order.
func (o object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		name, _ := json.Marshal(m.name)
		value, _ := json.Marshal(m.value) // JSON values (fromYAML): never fails
		b.Write(name)
		b.WriteByte(':')
		b.Write(value)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// fromYAML is the JSON value of a node of the document: a mapping is an
// object, a sequence a list, and a number a json.Number, as it is written.
func fromYAML(n *yaml.Node) (any, error) {
	switch n.Kind {
	case yaml.MappingNode:
		return mapping(n)
	case yaml.SequenceNode:
		return sequence(n)
	case yaml.ScalarNode:
		return scalar(n)
	}
	return nil, fmt.Errorf("line %d: an alias or a document, where api/openapi.yaml has a JSON value", n.Line)
}

// mapping is the object of a mapping node, its keys and values in turn.
func mapping(n *yaml.Node) (object, error) {
	o := make(object, len(n.Content)/2)
	for i := range o {
		value, err := fromYAML(n.Content[2*i+1])
		if err != nil {
			return nil, err
		}
		o[i] = member{n.Content[2*i].Value, value}
	}
	return o, nil
}

// sequence is the list of a sequence node.
func sequence(n *yaml.Node) ([]any, error) {
	items := make([]any, len(n.Content))
	for i, item := range n.Content {
		value, err := fromYAML(item)
		if err != nil {
			return nil, err
		}
		items[i] = value
	}
	return items, nil
}

// scalar is the JSON value of a scalar node: a number only as JSON writes
// one (0x10 is a YAML number, not JSON's).
func scalar(n *yaml.Node) (any, error) {
	switch n.ShortTag() {
	case "!!str":
		return n.Value, nil
	case "!!int", "!!float":
		if json.Valid([]byte(n.Value)) {
			return json.Number(n.Value), nil
		}
	case "!!bool":
		var b bool
		_ = n.Decode(&b) // a !!bool: never fails
		return b, nil
	case "!!null":
		return nil, nil
	}
	return nil, fmt.Errorf("line %d: %s %q is no JSON value", n.Line, n.ShortTag(), n.Value)
}

// spec is api/openapi.yaml as JSON values.
type spec struct{ doc object }

// readSpec reads the document raw.
func readSpec(raw []byte) (spec, error) {
	var n yaml.Node
	err := yaml.Unmarshal(raw, &n)
	if err == nil && len(n.Content) != 1 {
		err = errors.New("not one YAML document")
	}
	var v any
	if err == nil {
		v, err = fromYAML(n.Content[0])
	}
	doc, isObject := v.(object)
	if err == nil && !isObject {
		err = errors.New("not a mapping")
	}
	if err != nil {
		return spec{}, fmt.Errorf("api/openapi.yaml: %w", err)
	}
	return spec{doc}, nil
}

// at is the value at path in v, each step the name of a member.
func at(v any, path ...string) (any, error) {
	for _, name := range path {
		o, _ := v.(object)
		next, ok := o.get(name)
		if !ok {
			return nil, fmt.Errorf("api/openapi.yaml has no %s", strings.Join(path, " > "))
		}
		v = next
	}
	return v, nil
}

// requestBody is the schema of the body of POST path, resolved.
func (s spec) requestBody(path string) (object, error) {
	return s.resolve(at(s.doc, "paths", path, "post", "requestBody", "content", "application/json", "schema"))
}

// success is the schema of the body of the success (2xx) of POST path,
// resolved: a write has one.
func (s spec) success(path string) (object, error) {
	responses, err := at(s.doc, "paths", path, "post", "responses")
	if err != nil {
		return nil, err
	}
	o, _ := responses.(object)
	for _, m := range o {
		if strings.HasPrefix(m.name, "2") {
			return s.resolve(at(m.value, "content", "application/json", "schema"))
		}
	}
	return nil, fmt.Errorf("api/openapi.yaml has no success for POST %s", path)
}

// parameter is the schema of the parameter name, resolved.
func (s spec) parameter(name string) (object, error) {
	return s.resolve(at(s.doc, "components", "parameters", name, "schema"))
}

// resolve is the schema v (with err, at's) without $ref: an object, as each
// schema a tool takes from the document is.
func (s spec) resolve(v any, err error) (object, error) {
	var schemas any
	if err == nil {
		schemas, err = at(s.doc, "components", "schemas")
	}
	if err == nil {
		named, _ := schemas.(object)
		v, err = resolveSchema(named, v)
	}
	o, isObject := v.(object)
	if err == nil && !isObject {
		err = fmt.Errorf("api/openapi.yaml: %v is not a schema of an object", v)
	}
	return o, err
}

// resolveSchema is the schema v resolved against the component schemas,
// with the $defs of those that refer to themselves.
func resolveSchema(schemas object, v any) (any, error) {
	d := &defs{recursive: map[string]bool{}}
	v, err := resolver{schemas: schemas, defs: d}.schema(v)
	if o, isObject := v.(object); isObject && len(d.members) > 0 {
		v = append(o, member{"$defs", d.members})
	}
	return v, err
}

// defs are the components that refer to themselves, each resolved once:
// the root schema's $defs.
type defs struct {
	recursive map[string]bool
	members   object
}

// resolver replaces each $ref of a schema with the component schema it
// names, which it resolves too.
type resolver struct {
	schemas object
	// within are the components being resolved, outermost first: a
	// component that refers to itself has no end, so it goes in defs.
	within []string
	defs   *defs
}

// The keywords whose values are schemas: one schema, a list of them, or an
// object of them by name. The others hold data, which may look like a
// schema (an enum's values, a default) and is copied as it is.
var (
	oneSchema = []string{
		"items", "additionalProperties", "unevaluatedProperties", "unevaluatedItems", "contains", "propertyNames",
		"not", "if", "then", "else", "contentSchema",
	}
	schemaList  = []string{"allOf", "anyOf", "oneOf", "prefixItems"}
	schemaNamed = []string{"properties", "patternProperties", "dependentSchemas", "$defs"}
)

// schema is v, a schema, resolved: a boolean schema as it is, and an
// object's members each resolved, but discriminator, which is OpenAPI's.
func (r resolver) schema(v any) (any, error) {
	o, isObject := v.(object)
	if !isObject {
		return v, nil
	}
	if ref, ok := o.get("$ref"); ok {
		return r.ref(ref, o.without("$ref"))
	}
	resolved := make(object, 0, len(o))
	for _, m := range o.without("discriminator") {
		value, err := r.keyword(m.name, m.value)
		if err != nil {
			return nil, err
		}
		resolved = append(resolved, member{m.name, value})
	}
	return resolved, nil
}

// keyword is the value of the keyword name, resolved.
func (r resolver) keyword(name string, v any) (any, error) {
	if slices.Contains(oneSchema, name) {
		return r.schema(v)
	}
	if slices.Contains(schemaList, name) {
		list, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("api/openapi.yaml: %s is not a list of schemas", name)
		}
		return r.list(list)
	}
	if slices.Contains(schemaNamed, name) {
		named, ok := v.(object)
		if !ok {
			return nil, fmt.Errorf("api/openapi.yaml: %s is not an object of schemas", name)
		}
		return r.named(named)
	}
	return v, nil
}

func (r resolver) list(schemas []any) ([]any, error) {
	resolved := make([]any, len(schemas))
	for i, s := range schemas {
		var err error
		if resolved[i], err = r.schema(s); err != nil {
			return nil, err
		}
	}
	return resolved, nil
}

func (r resolver) named(schemas object) (object, error) {
	resolved := make(object, len(schemas))
	for i, m := range schemas {
		value, err := r.schema(m.value)
		if err != nil {
			return nil, err
		}
		resolved[i] = member{m.name, value}
	}
	return resolved, nil
}

// ref is the component schema that ref names, resolved, with the keywords
// beside the $ref (siblings).
func (r resolver) ref(ref any, siblings object) (any, error) {
	s, _ := ref.(string)
	name, local := strings.CutPrefix(s, "#/components/schemas/")
	target, found := r.schemas.get(name)
	if !local || !found {
		return nil, fmt.Errorf("api/openapi.yaml: $ref %v names no component schema", ref)
	}
	resolved, err := r.component(name, target)
	if err != nil || len(siblings) == 0 {
		return resolved, err
	}
	beside, err := r.schema(siblings)
	if err != nil {
		return nil, err
	}
	return besideRef(resolved, beside.(object)), nil
}

// component is the component schema target, of name, resolved: or a $ref
// to it in the root's $defs, where it goes when it refers to itself.
func (r resolver) component(name string, target any) (any, error) {
	in := object{{"$ref", "#/$defs/" + name}}
	if slices.Contains(r.within, name) {
		r.defs.recursive[name] = true
		return in, nil
	}
	if _, done := r.defs.members.get(name); done {
		return in, nil
	}
	resolved, err := resolver{r.schemas, append(slices.Clip(r.within), name), r.defs}.schema(target)
	if err != nil || !r.defs.recursive[name] {
		return resolved, err
	}
	r.defs.members = append(r.defs.members, member{name, resolved})
	return in, nil
}

// standalone are the keywords whose meaning does not depend on the other
// keywords of their schema: annotations, and assertions about the instance
// alone.
var standalone = []string{
	"title", "description", "default", "examples", "deprecated", "readOnly", "writeOnly", "$comment",
	"type", "enum", "const", "format", "pattern", "minLength", "maxLength",
	"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf",
	"minItems", "maxItems", "uniqueItems", "minProperties", "maxProperties", "required",
}

// besideRef is the schema of a $ref to target with the keywords siblings
// beside it. In JSON Schema 2020-12, both apply. When each sibling is
// standalone and target has none of them, they join target's keywords;
// otherwise target goes in allOf beside them, and keeps its own (two
// descriptions, the field's and its type's).
func besideRef(target any, siblings object) object {
	t, isObject := target.(object)
	if isObject && joins(t, siblings) {
		return append(slices.Clone(t), siblings...)
	}
	all := []any{target}
	if more, ok := siblings.get("allOf"); ok {
		all = append(all, more.([]any)...)
	}
	return append(siblings.without("allOf"), member{"allOf", all})
}

// joins says whether siblings can join target's keywords.
func joins(target, siblings object) bool {
	for _, m := range siblings {
		if _, both := target.get(m.name); both || !slices.Contains(standalone, m.name) {
			return false
		}
	}
	return true
}
