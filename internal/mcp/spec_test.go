package mcp

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"go.yaml.in/yaml/v4"
)

// yamlValue is the JSON value of text, YAML.
func yamlValue(t *testing.T, text string) any {
	t.Helper()
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(text), &n); err != nil {
		t.Fatal(err)
	}
	v, err := fromYAML(n.Content[0])
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// The document's values are JSON's, in their order, each number as it is
// written.
func TestTheDocumentIsJSON(t *testing.T) {
	t.Parallel()
	v := yamlValue(t, "z: true\nb: null\nc: False\nd: 9007199254740993\ne: 1.0\nf: 0.1000000000000000055511151231257827\n"+
		"g: [x, -0.0, 1e3]\n'h': '1'\na: {y: [], x: {}}\n")
	want := `{"z":true,"b":null,"c":false,"d":9007199254740993,"e":1.0,"f":0.1000000000000000055511151231257827,` +
		`"g":["x",-0.0,1e3],"h":"1","a":{"y":[],"x":{}}}`
	if got := string(mustMarshal(v)); got != want {
		t.Fatalf("%s", got)
	}
}

// A document that is not one mapping of JSON values is refused.
func TestABadDocumentIsRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ doc, want string }{
		{"a: [", "api/openapi.yaml: yaml: "},
		{"", "api/openapi.yaml: not one YAML document"},
		{"- 1", "api/openapi.yaml: not a mapping"},
		{"a: &x 1\nb: *x", "api/openapi.yaml: line 2: an alias or a document, where api/openapi.yaml has a JSON value"},
		{"a: 0x10", `api/openapi.yaml: line 1: !!int "0x10" is no JSON value`},
		{"a: [1, .5]", `api/openapi.yaml: line 1: !!float ".5" is no JSON value`},
		{"a: {b: !!binary aGk=}", `api/openapi.yaml: line 1: !!binary "aGk=" is no JSON value`},
	} {
		if _, err := readSpec([]byte(c.doc)); err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%q: %v", c.doc, err)
		}
	}
}

// components are the component schemas of the resolver's tests.
const components = `
Id: {type: string, description: An id.}
Ref: {type: string, minLength: 1}
Yes: true
List: {type: array, items: {$ref: "#/components/schemas/Id"}, maxItems: 3}
Both: {allOf: [{$ref: "#/components/schemas/Ref"}, {not: {pattern: "^x$"}}]}
Self: {properties: {next: {$ref: "#/components/schemas/Self"}}}
Bad: {properties: {a: {$ref: "#/components/schemas/Nope"}}}
`

// resolved is the schema text resolved against components, as JSON.
func resolved(t *testing.T, text string) (string, error) {
	t.Helper()
	v, err := resolveSchema(yamlValue(t, components).(object), yamlValue(t, text))
	return string(mustMarshal(v)), err
}

// A $ref is the schema it names, resolved. Beside keywords of its own that
// stand alone and that the schema has not, they join it; beside others,
// the schema goes first in allOf. discriminator is dropped, and only where
// a schema is: a property may have its name, or $ref's, and data that
// looks like a schema is data.
func TestRefsAreResolved(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ schema, want string }{
		{`{$ref: "#/components/schemas/List"}`, `{"type":"array","items":{"type":"string","description":"An id."},"maxItems":3}`},
		{`{$ref: "#/components/schemas/List", minItems: 1, description: Some.}`,
			`{"type":"array","items":{"type":"string","description":"An id."},"maxItems":3,"minItems":1,"description":"Some."}`},
		{`{$ref: "#/components/schemas/Id", description: The task.}`,
			`{"description":"The task.","allOf":[{"type":"string","description":"An id."}]}`},
		{`{$ref: "#/components/schemas/Id", properties: {}}`, `{"properties":{},"allOf":[{"type":"string","description":"An id."}]}`},
		{`{$ref: "#/components/schemas/Ref", allOf: [{maxLength: 2}]}`, `{"allOf":[{"type":"string","minLength":1},{"maxLength":2}]}`},
		{`{$ref: "#/components/schemas/Yes", title: Any}`, `{"title":"Any","allOf":[true]}`},
		{`{$ref: "#/components/schemas/Both"}`, `{"allOf":[{"type":"string","minLength":1},{"not":{"pattern":"^x$"}}]}`},
		{`{oneOf: [{$ref: "#/components/schemas/Ref"}, false], discriminator: {propertyName: op}}`, `{"oneOf":[{"type":"string","minLength":1},false]}`},
		{`{properties: {discriminator: {$ref: "#/components/schemas/Ref"}, $ref: {const: {$ref: x}}}, enum: [{$ref: x}]}`,
			`{"properties":{"discriminator":{"type":"string","minLength":1},"$ref":{"const":{"$ref":"x"}}},"enum":[{"$ref":"x"}]}`},
		{`{if: {$ref: "#/components/schemas/Yes"}, then: {not: {$ref: "#/components/schemas/Ref"}}}`,
			`{"if":true,"then":{"not":{"type":"string","minLength":1}}}`},
		// A component that refers to itself goes in $defs once.
		{`{$ref: "#/components/schemas/Self"}`, `{"$ref":"#/$defs/Self","$defs":{"Self":{"properties":{"next":{"$ref":"#/$defs/Self"}}}}}`},
		{`{properties: {a: {$ref: "#/components/schemas/Self"}, b: {$ref: "#/components/schemas/Self", title: B}}}`,
			`{"properties":{"a":{"$ref":"#/$defs/Self"},"b":{"$ref":"#/$defs/Self","title":"B"}},"$defs":{"Self":{"properties":{"next":{"$ref":"#/$defs/Self"}}}}}`},
	} {
		got, err := resolved(t, c.schema)
		if err != nil || got != c.want {
			t.Errorf("%s:\n%s\n%v", c.schema, got, err)
		}
	}
}

// A $ref that names no component schema, and an applicator without its
// schemas, are errors, wherever they are.
func TestBadRefsAreErrors(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ schema, want string }{
		{`{$ref: 1}`, "api/openapi.yaml: $ref 1 names no component schema"},
		{`{$ref: Id}`, "api/openapi.yaml: $ref Id names no component schema"},
		{`{$ref: "#/components/schemas/Nope"}`, "api/openapi.yaml: $ref #/components/schemas/Nope names no component schema"},
		{`{$ref: "#/components/parameters/Id"}`, "api/openapi.yaml: $ref #/components/parameters/Id names no component schema"},
		{`{$ref: "#/components/schemas/Bad"}`, "api/openapi.yaml: $ref #/components/schemas/Nope names no component schema"},
		{`{$ref: "#/components/schemas/Id", not: {$ref: Nope}}`, "api/openapi.yaml: $ref Nope names no component schema"},
		{`{anyOf: {type: string}}`, "api/openapi.yaml: anyOf is not a list of schemas"},
		{`{anyOf: [{type: string}, {$ref: Nope}]}`, "api/openapi.yaml: $ref Nope names no component schema"},
		{`{properties: [a]}`, "api/openapi.yaml: properties is not an object of schemas"},
		{`{items: {$ref: Nope}}`, "api/openapi.yaml: $ref Nope names no component schema"},
	} {
		if got, err := resolved(t, c.schema); err == nil || err.Error() != c.want {
			t.Errorf("%s: %s %v", c.schema, got, err)
		}
	}
}

// specOf is a document of a write route, /w, whose operation is op, with
// the components of the resolver's tests.
func specOf(t *testing.T, op string) spec {
	t.Helper()
	doc := "paths:\n  /w:\n    post: " + op + "\ncomponents:\n  parameters: {Key: {schema: {type: string}}}\n  schemas:" +
		strings.ReplaceAll(components, "\n", "\n    ")
	s, err := readSpec([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A write's schemas are found where the document has them, or are errors.
func TestTheSchemasOfAWrite(t *testing.T) {
	t.Parallel()
	content := func(schema string) string { return `{content: {application/json: {schema: ` + schema + `}}}` }
	s := specOf(t, `{requestBody: `+content(`{type: object, properties: {a: {$ref: "#/components/schemas/Ref"}}}`)+`, responses: {"400": {}, "201": `+content(`{$ref: "#/components/schemas/List"}`)+`}}`)
	if body, err := s.requestBody("/w"); err != nil || string(mustMarshal(body)) != `{"type":"object","properties":{"a":{"type":"string","minLength":1}}}` {
		t.Fatalf("%s %v", mustMarshal(body), err)
	}
	if success, err := s.success("/w"); err != nil || string(mustMarshal(success)) != `{"type":"array","items":{"type":"string","description":"An id."},"maxItems":3}` {
		t.Fatalf("%s %v", mustMarshal(success), err)
	}
	if key, err := s.parameter("Key"); err != nil || string(mustMarshal(key)) != `{"type":"string"}` {
		t.Fatalf("%s %v", mustMarshal(key), err)
	}
	for _, c := range []struct {
		s    spec
		find func(spec) (object, error)
		want string
	}{
		{s, func(s spec) (object, error) { return s.requestBody("/x") }, "api/openapi.yaml has no paths > /x > post > requestBody > content > application/json > schema"},
		{s, func(s spec) (object, error) { return s.parameter("Nope") }, "api/openapi.yaml has no components > parameters > Nope > schema"},
		{specOf(t, `{responses: {"400": {}}}`), func(s spec) (object, error) { return s.success("/w") }, "api/openapi.yaml has no success for POST /w"},
		{specOf(t, `{}`), func(s spec) (object, error) { return s.success("/w") }, "api/openapi.yaml has no paths > /w > post > responses"},
		{specOf(t, `{requestBody: `+content(`{$ref: Nope}`)+`}`), func(s spec) (object, error) { return s.requestBody("/w") },
			"api/openapi.yaml: $ref Nope names no component schema"},
		{specOf(t, `{requestBody: `+content(`{$ref: "#/components/schemas/Yes"}`)+`}`), func(s spec) (object, error) { return s.requestBody("/w") },
			"api/openapi.yaml: true is not a schema of an object"},
		{spec{yamlValue(t, `{paths: {/w: {post: {requestBody: `+content(`{type: object}`)+`}}}}`).(object)},
			func(s spec) (object, error) { return s.requestBody("/w") }, "api/openapi.yaml has no components > schemas"},
	} {
		if got, err := c.find(c.s); err == nil || err.Error() != c.want {
			t.Errorf("%s %v, want %s", mustMarshal(got), err, c.want)
		}
	}
}

// A write tool's input schema is its body's, with its own arguments first;
// a body that is not an object of named members, or that has a member of
// the name of one of its arguments, has none.
func TestTheInputSchemaOfAWrite(t *testing.T) {
	t.Parallel()
	own := write{ids: []pathID{{name: "project_id", description: "P."}, {name: "version_id", description: "V.", optional: true}}}.own(object{{"type", "string"}})
	for _, c := range []struct{ body, want string }{
		{`{description: B., type: object, properties: {a: {}}, required: [a], additionalProperties: false}`,
			`{"description":"B.","type":"object","properties":{"idempotency_key":{"type":"string"},"project_id":{"type":"string","minLength":1,"description":"P."},` +
				`"version_id":{"type":"string","minLength":1,"description":"V."},"a":{}},"required":["idempotency_key","project_id","a"],"additionalProperties":false}`},
		{`{type: object, properties: {}}`,
			`{"type":"object","properties":{"idempotency_key":{"type":"string"},"project_id":{"type":"string","minLength":1,"description":"P."},` +
				`"version_id":{"type":"string","minLength":1,"description":"V."}},"required":["idempotency_key","project_id"]}`},
	} {
		if got, err := inputSchema(yamlValue(t, c.body).(object), own); err != nil || string(got) != c.want {
			t.Errorf("%s:\n%s\n%v", c.body, got, err)
		}
	}
	for _, c := range []struct{ body, want string }{
		{`{type: array, properties: {}}`, `the body is not an object with properties: {"type":"array","properties":{}}`},
		{`{type: object}`, `the body is not an object with properties: {"type":"object"}`},
		{`{type: object, properties: []}`, `the body is not an object with properties: {"type":"object","properties":[]}`},
		{`{type: object, properties: {a: {}, version_id: {}}}`, "the body has a member version_id, the name of an argument of the tool"},
	} {
		if got, err := inputSchema(yamlValue(t, c.body).(object), own); err == nil || err.Error() != c.want {
			t.Errorf("%s: %s %v", c.body, got, err)
		}
	}
	if _, err := (write{name: "w", routes: []string{"/x"}}).tool(specOf(t, `{}`)); err == nil ||
		err.Error() != "w: api/openapi.yaml has no paths > /x > post > requestBody > content > application/json > schema" {
		t.Fatalf("%v", err)
	}
}

// must is its value, or a panic with its error.
func TestMust(t *testing.T) {
	t.Parallel()
	if got := must(7, nil); got != 7 {
		t.Fatalf("%d", got)
	}
	failed := errors.New("failed")
	defer func() {
		if r, _ := recover().(error); !errors.Is(r, failed) {
			t.Fatalf("%v", r)
		}
	}()
	must(0, failed)
	t.Fatal("no panic")
}

// A write's arguments are its key, its ids and its body: the other
// members, each as the client wrote it, ordered by name. Without
// arguments, the key is missing.
func TestAWritesArguments(t *testing.T) {
	t.Parallel()
	w := write{ids: []pathID{{name: "project_id", param: "project"}, {name: "version_id", param: "version", optional: true}},
		routes: []string{"/projects/{project}", "/projects/{project}/versions/{version}"}}
	own, err := decode[*jsonschema.Schema](t, json.RawMessage(mustMarshal(object{{"type", "object"}, {"properties", w.own(object{{"type", "string"}}).properties()},
		{"required", w.own(nil).required()}}))).Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := w.arguments(json.RawMessage(`{"z": [1.0, 9007199254740993], "project_id": "p", "a<": {"b" : "<"}, "idempotency_key": "k"}`), own)
	if err != nil || got.key != "k" || len(got.ids) != 1 || got.ids["project_id"] != "p" || string(got.body) != `{"a\u003c":{"b" : "<"},"z":[1.0, 9007199254740993]}` {
		t.Fatalf("%+v %s %v", got, got.body, err)
	}
	if got.key, got.ids["version_id"] = "", "v"; w.path(got.ids) != "/projects/p/versions/v" {
		t.Fatalf("%s", w.path(got.ids))
	}
	for _, raw := range []string{"", "null", "{}"} {
		if _, err := w.arguments(json.RawMessage(raw), own); err == nil || !strings.HasPrefix(err.Error(), `validating "arguments": `) {
			t.Fatalf("%q: %v", raw, err)
		}
	}
}

// search needs the task search's body in the document; and a call without
// arguments has no kind.
func TestSearchNeedsItsSchemaAndItsKind(t *testing.T) {
	t.Parallel()
	if _, err := searchToolOf(specOf(t, `{}`)); err == nil || !strings.HasPrefix(err.Error(), "search: api/openapi.yaml has no paths > /projects/{project}/tasks/search") {
		t.Fatalf("a document without the search: %v", err)
	}
	noDefault := `{requestBody: {content: {application/json: {schema: {type: object, properties: {page_size: {type: integer}}}}}}}`
	s, err := readSpec([]byte("paths:\n  /projects/{project}/tasks/search:\n    post: " + noDefault + "\ncomponents: {schemas: {}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := searchToolOf(s); err == nil || err.Error() != "search: the body has no member page_size with a default" {
		t.Fatalf("a page_size without a default: %v", err)
	}
	if _, err := (caller{}).search(t.Context(), nil, searchOwn.resolved()); err == nil || !strings.Contains(err.Error(), `validating "arguments"`) {
		t.Fatalf("no arguments: %v", err)
	}
}
