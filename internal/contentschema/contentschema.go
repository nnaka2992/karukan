// Package contentschema is the JSON Schemas of the users' documents: a
// content schema is JSON Schema 2020-12, checked against the 2020-12
// meta-schema when it is registered, and every document is validated against
// its schema. The engine never reads inside a document.
package contentschema

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Dialect is the one JSON Schema dialect karukan takes: a schema's $schema
// is this or absent.
const Dialect = "https://json-schema.org/draft/2020-12/schema"

// targets are the records a schema's documents attach to (the
// content_target type of the migrations).
var targets = []string{"workflow", "version", "project", "task", "status", "wait", "wait_close", "dependency_change"}

// Targets are the kinds of record a document attaches to.
func Targets() []string {
	return slices.Clone(targets)
}

// IsTarget says whether target names a record a document attaches to.
func IsTarget(target string) bool {
	return slices.Contains(targets, target)
}

// location is where a schema is, for the compiler: it is read from nowhere.
const location = "urn:karukan:content-schema"

// Schema is a compiled content schema.
type Schema struct {
	compiled *jsonschema.Schema
}

// Compile reads a content schema. It is JSON Schema 2020-12: its $schema,
// and every embedded resource's, is Dialect or absent. It is valid against
// the 2020-12 meta-schema. It refers to nothing outside itself: a $ref to
// another resource is an error, because the library's default loader reads
// local files. Unfolded, it has at most MaxSize subschemas
// (ErrTooComplex). format is an assertion, not the annotation 2020-12 has by
// default: a string that breaks a format the validator knows, such as
// date-time (RFC 3339) or email, is invalid; an unknown format is not checked.
func Compile(raw []byte) (*Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if err := dialects(doc); err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.AssertFormat()
	c.UseLoader(only{doc})
	compiled, err := c.Compile(location)
	if err != nil {
		return nil, err
	}
	if n := unfold(compiled); n > MaxSize {
		return nil, fmt.Errorf("%w: it unfolds to more than %d subschemas", ErrTooComplex, MaxSize)
	}
	return &Schema{compiled}, nil
}

// Validate checks a document's content, one JSON value, against s.
func (s *Schema) Validate(content []byte) error {
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(content))
	if err != nil {
		return err
	}
	return s.compiled.Validate(v)
}

// only loads the schema being compiled, and nothing else.
type only struct {
	doc any
}

func (o only) Load(url string) (any, error) {
	if url != location {
		return nil, fmt.Errorf("a content schema refers to nothing outside itself")
	}
	return o.doc, nil
}

// The places a 2020-12 schema holds subschemas, as the library reads them
// (its Draft2020): a member holding one, an array of them, or an object of
// them by name.
var (
	single  = []string{"not", "additionalProperties", "items", "additionalItems", "propertyNames", "contains", "if", "then", "else", "unevaluatedProperties", "unevaluatedItems", "contentSchema"}
	arrays  = []string{"allOf", "anyOf", "oneOf", "items", "prefixItems"}
	objects = []string{"$defs", "definitions", "properties", "patternProperties", "dependencies", "dependentSchemas"}
)

// dialects checks that no schema in doc, the root or an embedded resource,
// names a $schema other than Dialect.
func dialects(doc any) error {
	object, ok := doc.(map[string]any)
	if !ok {
		return nil
	}
	if dialect, ok := object["$schema"]; ok && dialect != Dialect {
		return fmt.Errorf("a $schema is %v: karukan takes JSON Schema 2020-12 (%s) only", dialect, Dialect)
	}
	var subschemas []any
	for _, name := range single {
		subschemas = append(subschemas, object[name])
	}
	for _, name := range arrays {
		array, _ := object[name].([]any)
		subschemas = append(subschemas, array...)
	}
	for _, name := range objects {
		members, _ := object[name].(map[string]any)
		subschemas = append(subschemas, slices.Collect(maps.Values(members))...)
	}
	for _, sub := range subschemas {
		if err := dialects(sub); err != nil {
			return err
		}
	}
	return nil
}

// MaxSize is the most subschemas a content schema may unfold to. Validating
// a document takes time in proportion to it: a 1.5 KB schema of 21 $defs,
// each referring twice to the next, unfolds to 2^21 subschemas and took 2.6
// seconds per document.
const MaxSize = 5000

// ErrTooComplex says a schema unfolds to more than MaxSize subschemas.
var ErrTooComplex = errors.New("the schema is too complex")

// unfold is the number of subschemas s unfolds to, each $ref followed, up to
// MaxSize+1. A schema on the path to itself (recursion) counts as 1.
func unfold(s *jsonschema.Schema) int {
	u := unfolding{sizes: map[*jsonschema.Schema]int{}, path: map[*jsonschema.Schema]bool{}}
	return u.size(s)
}

type unfolding struct {
	sizes map[*jsonschema.Schema]int
	path  map[*jsonschema.Schema]bool
}

func (u *unfolding) size(s *jsonschema.Schema) int {
	if u.path[s] {
		return 1
	}
	if n, ok := u.sizes[s]; ok {
		return n
	}
	u.path[s] = true
	n := 1
	for _, sub := range subschemas(s) {
		if sub != nil {
			n = min(n+u.size(sub), MaxSize+1)
		}
	}
	delete(u.path, s)
	u.sizes[s] = n
	return n
}

// subschemas are the schemas s applies, its references' among them; some are
// nil. contentSchema is not among them: the library compiles it only when it
// asserts content, which karukan does not ask for.
func subschemas(s *jsonschema.Schema) []*jsonschema.Schema {
	additional, _ := s.AdditionalProperties.(*jsonschema.Schema) // or a bool
	subs := []*jsonschema.Schema{s.Ref, s.Not, s.If, s.Then, s.Else, s.PropertyNames, s.UnevaluatedProperties, s.Contains,
		s.Items2020, s.UnevaluatedItems, additional}
	if s.DynamicRef != nil {
		subs = append(subs, s.DynamicRef.Ref)
	}
	for _, v := range s.Dependencies {
		dependency, _ := v.(*jsonschema.Schema)
		subs = append(subs, dependency)
	}
	subs = append(subs, s.AllOf...)
	subs = append(subs, s.AnyOf...)
	subs = append(subs, s.OneOf...)
	subs = append(subs, s.PrefixItems...)
	subs = append(subs, slices.Collect(maps.Values(s.Properties))...)
	subs = append(subs, slices.Collect(maps.Values(s.PatternProperties))...)
	return append(subs, slices.Collect(maps.Values(s.DependentSchemas))...)
}
