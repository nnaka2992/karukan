// Package request reads what a write sends, before the database is
// touched: the body, strictly, and the shape of the documents it makes; and
// checks a document against its content schema once that is read. What it
// refuses is a 400 (/problems/invalid-request).
package request

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/contentschema"
	"github.com/nnaka2992/karukan/internal/id"
	"github.com/nnaka2992/karukan/internal/idempotency"
	"github.com/nnaka2992/karukan/internal/problem"
)

// Decode reads a body into v, a pointer to a struct whose fields are named
// by their json tags: one JSON object whose members are v's fields by their
// exact names (encoding/json would take a name in another case), whose
// values have their fields' JSON types, and whose values PostgreSQL's jsonb
// can hold (BAD_JSON). A refusal names the members and indexes as the body
// writes them, never a Go identifier. It returns the body's Canonical form,
// for the digest.
func Decode(raw []byte, v any) ([]byte, error) {
	tree, err := idempotency.Parse(raw)
	var canonical []byte
	if err == nil {
		canonical, err = json.Marshal(tree)
	}
	if err != nil {
		return nil, problem.Invalid("BAD_JSON", "the body is not one JSON value: %v", err)
	}
	if _, ok := tree.(map[string]any); !ok {
		return nil, problem.Invalid("BAD_JSON", "the body must be a JSON object")
	}
	if err := shape(tree, reflect.TypeOf(v), ""); err != nil {
		return nil, err
	}
	if err := storable(tree); err != nil {
		return nil, err
	}
	_ = json.Unmarshal(canonical, v) // shape checked every member and value: the body fits v
	return canonical, nil
}

// raw is a member that holds any JSON.
var raw = reflect.TypeFor[json.RawMessage]()

// shape checks tree, a JSON value, against t, the type it decodes into:
// each object's members are its struct's fields by their exact names, and
// each value has its field's JSON type; null fits any field, as
// encoding/json reads it. at is where tree is in the body ("" for the body
// itself).
func shape(tree any, t reflect.Type, at string) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if tree == nil || t == raw {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		return fields(tree, t, at)
	case reflect.Slice:
		return elements(tree, t, at)
	}
	return scalar(tree, t.Kind(), at)
}

// fields checks an object, the JSON of struct t.
func fields(tree any, t reflect.Type, at string) error {
	object, ok := tree.(map[string]any)
	if !ok {
		return mismatch(tree, "an object", at)
	}
	types := map[string]reflect.Type{}
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		types[name] = t.Field(i).Type
	}
	for _, name := range slices.Sorted(maps.Keys(object)) {
		field, ok := types[name]
		if !ok {
			return problem.Invalid("BAD_JSON", "%s has a member %q; %s", where(at), name, takes(slices.Sorted(maps.Keys(types))))
		}
		if err := shape(object[name], field, member(at, name)); err != nil {
			return err
		}
	}
	return nil
}

// takes says which members an object takes: names.
func takes(names []string) string {
	if len(names) == 0 {
		return "it takes none"
	}
	return "the names are " + strings.Join(names, ", ")
}

// elements checks an array, the JSON of slice t.
func elements(tree any, t reflect.Type, at string) error {
	array, ok := tree.([]any)
	if !ok {
		return mismatch(tree, "an array", at)
	}
	for i, e := range array {
		if err := shape(e, t.Elem(), fmt.Sprintf("%s[%d]", at, i)); err != nil {
			return err
		}
	}
	return nil
}

// scalars are the JSON values each kind of field takes, and how a refusal
// names them. The requests' numbers are int64.
var scalars = map[reflect.Kind]struct {
	want string
	fits func(any) bool
}{
	reflect.String: {"a string", func(v any) bool { _, ok := v.(string); return ok }},
	reflect.Bool:   {"true or false", func(v any) bool { _, ok := v.(bool); return ok }},
	reflect.Int64: {"a whole number from -9223372036854775808 to 9223372036854775807", func(v any) bool {
		n, ok := v.(json.Number)
		_, err := strconv.ParseInt(string(n), 10, 64)
		return ok && err == nil
	}},
}

// scalar checks a value of a field of kind.
func scalar(tree any, kind reflect.Kind, at string) error {
	s, known := scalars[kind]
	if !known {
		panic(fmt.Sprintf("request: no JSON type for a field of kind %s", kind))
	}
	if !s.fits(tree) {
		return mismatch(tree, s.want, at)
	}
	return nil
}

// mismatch is the BAD_JSON of a value at that is not what its field takes.
func mismatch(tree any, want, at string) error {
	return problem.Invalid("BAD_JSON", "%s is %s; it must be %s", where(at), describe(tree), want)
}

// describe names a JSON value's type, and a number's text.
func describe(v any) string {
	switch v := v.(type) {
	case string:
		return "a string"
	case json.Number:
		return fmt.Sprintf("the number %.40s", v)
	case bool:
		return fmt.Sprintf("%t", v)
	case []any:
		return "an array"
	}
	return "an object"
}

// where names a place in the body for a refusal.
func where(at string) string {
	if at == "" {
		return "the body"
	}
	return at
}

// member is the place of a member of the object at.
func member(at, name string) string {
	if at == "" {
		return name
	}
	return at + "." + name
}

// Missing is the 400 for a member the request must have.
func Missing(name string) error {
	return problem.Invalid("MISSING_FIELD", "%s is required", name)
}

// ID reads the id of a record the request names (name says where): a UUID
// (BAD_ID).
func ID(name, s string) (pgtype.UUID, error) {
	u, ok := id.Parse(s)
	if !ok {
		return pgtype.UUID{}, problem.Invalid("BAD_ID", "%s is not a UUID: %q", name, s)
	}
	return u, nil
}

// Document is a document as a write makes it: ref names it within the
// request, and its content is valid against the content schema schema_id.
type Document struct {
	Ref      string          `json:"ref"`
	SchemaID string          `json:"schema_id"`
	Content  json.RawMessage `json:"content"`
}

// Attached is a Document whose shape was checked, with the kinds of record
// it attaches to.
type Attached struct {
	Ref     string
	Schema  pgtype.UUID
	Content json.RawMessage
	// Kinds are the kinds of record the request attaches the document to:
	// its schema's target must be one of them.
	Kinds []string
	// Target is its schema's target, once Check passed.
	Target string
}

// MaxDocuments is the most documents a request may make.
const MaxDocuments = 100

// Documents checks the shape of a request's documents. There are at most
// MaxDocuments (TOO_MANY_DOCUMENTS). Each has a ref, unique in the request,
// a schema_id that is a UUID, and content. uses says, for each ref, the
// kinds of record the request attaches that document to. A document the
// request does not use is refused (DOCUMENT_UNUSED): it would attach to
// nothing, and rows are never deleted.
func Documents(docs []Document, uses map[string][]string) ([]Attached, error) {
	if len(docs) > MaxDocuments {
		return nil, problem.Invalid("TOO_MANY_DOCUMENTS", "%d documents; a request makes at most %d", len(docs), MaxDocuments)
	}
	attached := make([]Attached, 0, len(docs))
	refs := map[string]bool{}
	for i, d := range docs {
		a, err := document(fmt.Sprintf("documents[%d]", i), d)
		if err != nil {
			return nil, err
		}
		if refs[d.Ref] {
			return nil, problem.Invalid("DUPLICATE_REF", "document ref %q is used twice", d.Ref)
		}
		refs[d.Ref] = true
		if a.Kinds = uses[d.Ref]; len(a.Kinds) == 0 {
			return nil, problem.Invalid("DOCUMENT_UNUSED", "document %q is attached to nothing", d.Ref)
		}
		attached = append(attached, a)
	}
	return attached, nil
}

// document checks one document's members; at says where it is.
func document(at string, d Document) (Attached, error) {
	if d.Ref == "" {
		return Attached{}, Missing(at + ".ref")
	}
	if d.SchemaID == "" {
		return Attached{}, Missing(at + ".schema_id")
	}
	if d.Content == nil {
		return Attached{}, Missing(at + ".content")
	}
	schema, err := ID(at+".schema_id", d.SchemaID)
	return Attached{Ref: d.Ref, Schema: schema, Content: d.Content}, err
}

// Check checks a document against its content schema, of target, and keeps
// the target: the target is one of the kinds the document attaches to
// (DOCUMENT_TARGET_MISMATCH), and the content is valid against the schema
// (DOCUMENT_INVALID).
func (a *Attached) Check(target string, schema *contentschema.Schema) error {
	a.Target = target
	if !slices.Contains(a.Kinds, target) {
		return problem.Invalid("DOCUMENT_TARGET_MISMATCH", "document %q has a schema for %s records; it is attached to a %s",
			a.Ref, target, strings.Join(a.Kinds, " or "))
	}
	if err := schema.Validate(a.Content); err != nil {
		return problem.Invalid("DOCUMENT_INVALID", "document %q: %v", a.Ref, err)
	}
	return nil
}
