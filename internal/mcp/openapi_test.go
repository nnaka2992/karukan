package mcp

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.yaml.in/yaml/v4"

	apispec "github.com/nnaka2992/karukan/api"
	"github.com/nnaka2992/karukan/internal/contentschema"
)

// The document, read for the tests apart from the server: yaml decodes it
// into maps, without their order, and expand resolves its schemas.
type openAPI struct{ paths, schemas, parameters map[string]any }

func readDocument(t *testing.T) openAPI {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal(apispec.OpenAPI, &doc); err != nil {
		t.Fatal(err)
	}
	components := doc["components"].(map[string]any)
	return openAPI{doc["paths"].(map[string]any), components["schemas"].(map[string]any), components["parameters"].(map[string]any)}
}

// post is the operation POST path.
func (d openAPI) post(path string) map[string]any {
	return d.paths[path].(map[string]any)["post"].(map[string]any)
}

// schemaOfContent is the JSON schema of a request body or a response.
func schemaOfContent(v any) any {
	return v.(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"]
}

// requestSchema and successSchema are the expanded schemas of POST path's
// body and of its success.
func (d openAPI) requestSchema(path string) any {
	return d.expand(schemaOfContent(d.post(path)["requestBody"]))
}

func (d openAPI) successSchema(path string) any {
	for status, response := range d.post(path)["responses"].(map[string]any) {
		if strings.HasPrefix(status, "2") {
			return d.expand(schemaOfContent(response))
		}
	}
	return nil
}

// The keywords of JSON Schema 2020-12 whose values are schemas, and those
// that can sit beside the schema of a $ref.
var (
	subschemaKeywords = map[string]string{
		"properties": "named", "patternProperties": "named", "$defs": "named", "dependentSchemas": "named",
		"allOf": "list", "anyOf": "list", "oneOf": "list", "prefixItems": "list",
		"items": "one", "additionalProperties": "one", "unevaluatedProperties": "one", "unevaluatedItems": "one", "contains": "one",
		"propertyNames": "one", "not": "one", "if": "one", "then": "one", "else": "one", "contentSchema": "one",
	}
	assertionKeywords = []string{"description", "title", "minItems", "maxItems", "minLength", "maxLength", "type", "default"}
)

// expand is the schema v with each $ref replaced by its schema, expanded:
// alone, the $ref is its schema; beside assertions and annotations that
// its schema lacks, they join it; beside others, its schema goes in allOf.
// discriminator, OpenAPI's, is dropped.
func (d openAPI) expand(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := map[string]any{}
	for k, x := range m {
		out[k] = mapSubschemas(k, x, d.expand)
	}
	delete(out, "discriminator")
	ref, ok := out["$ref"].(string)
	if !ok {
		return out
	}
	delete(out, "$ref")
	return expandedBeside(d.expand(d.schemas[strings.TrimPrefix(ref, "#/components/schemas/")]), out)
}

// expandedBeside is target, the schema of a $ref, with the keywords
// siblings beside the $ref.
func expandedBeside(target any, siblings map[string]any) any {
	if len(siblings) == 0 {
		return target
	}
	joined := maps.Clone(target.(map[string]any))
	for k, x := range siblings {
		if _, both := joined[k]; both || !slices.Contains(assertionKeywords, k) {
			all, _ := siblings["allOf"].([]any)
			siblings["allOf"] = append([]any{target}, all...)
			return siblings
		}
		joined[k] = x
	}
	return joined
}

// mapSubschemas is x, the value of the keyword k, with f applied to each
// schema it holds: a keyword that holds data is as it is.
func mapSubschemas(k string, x any, f func(any) any) any {
	switch subschemaKeywords[k] {
	case "named":
		named := map[string]any{}
		for name, s := range x.(map[string]any) {
			named[name] = f(s)
		}
		return named
	case "list":
		var list []any
		for _, s := range x.([]any) {
			list = append(list, f(s))
		}
		return list
	case "one":
		return f(x)
	}
	return x
}

// asJSON is v as JSON values decode: numbers as float64.
func asJSON(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	var out any
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	if err != nil {
		t.Fatalf("%v: %v", v, err)
	}
	return out
}

// listTools are the tools cs is given, by name.
func listTools(t *testing.T, cs *sdk.ClientSession) map[string]*sdk.Tool {
	t.Helper()
	list, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tools := map[string]*sdk.Tool{}
	for _, tool := range list.Tools {
		tools[tool.Name] = tool
	}
	return tools
}

// The schema of a write tool's body is api/openapi.yaml's schema of its
// request's body, for each of its routes, its $refs replaced by their
// schemas; its output schema is that of the route's success. Its own
// arguments come first: the key, whose schema is the Idempotency-Key
// header's, and its ids.
func TestTheWriteSchemasAreTheDocuments(t *testing.T) {
	t.Parallel()
	d := readDocument(t)
	tools := listTools(t, connect(t, newStubServer(t), nil))
	key := asJSON(t, d.expand(d.parameters["IdempotencyKey"].(map[string]any)["schema"])).(map[string]any)
	key["description"] = keyText
	for _, w := range writes() {
		tool := tools[w.name]
		input := asJSON(t, tool.InputSchema).(map[string]any)
		body := withoutOwn(t, w, input, ownArguments(t, w, input["properties"].(map[string]any), key))
		output := asJSON(t, tool.OutputSchema)
		for _, route := range w.routes {
			if want := asJSON(t, d.requestSchema(route)); !reflect.DeepEqual(body, want) {
				t.Errorf("%s, POST %s: the body's schema is\n%s\nthe document's\n%s", w.name, route, mustMarshal(body), mustMarshal(want))
			}
			if want := asJSON(t, d.successSchema(route)); !reflect.DeepEqual(output, want) {
				t.Errorf("%s, POST %s: the output schema is\n%s\nthe document's\n%s", w.name, route, mustMarshal(output), mustMarshal(want))
			}
		}
	}
}

// ownArguments are the names of w's own arguments, whose schemas, among
// properties, must be key's and the ids'.
func ownArguments(t *testing.T, w write, properties map[string]any, key map[string]any) []string {
	t.Helper()
	if !reflect.DeepEqual(properties[keyArgument], key) {
		t.Errorf("%s: the key's schema is %v, want %v", w.name, properties[keyArgument], key)
	}
	own := []string{keyArgument}
	for _, id := range w.ids {
		want := map[string]any{"type": "string", "minLength": 1.0, "description": id.description}
		if !reflect.DeepEqual(properties[id.name], want) {
			t.Errorf("%s: %s's schema is %v", w.name, id.name, properties[id.name])
		}
		own = append(own, id.name)
	}
	return own
}

// withoutOwn is a write tool's input schema without its own arguments,
// which must come first among the required: the key, then the required
// ids.
func withoutOwn(t *testing.T, w write, input map[string]any, own []string) map[string]any {
	t.Helper()
	body := maps.Clone(input)
	properties := maps.Clone(input["properties"].(map[string]any))
	for _, name := range own {
		delete(properties, name)
	}
	body["properties"] = properties
	required := []any{keyArgument}
	for _, id := range w.ids {
		if !id.optional {
			required = append(required, id.name)
		}
	}
	got, _ := input["required"].([]any)
	if len(got) < len(required) || !slices.Equal(got[:len(required)], required) {
		t.Fatalf("%s: required %v", w.name, got)
	}
	if rest := got[len(required):]; len(rest) > 0 {
		body["required"] = rest
	} else {
		delete(body, "required")
	}
	return body
}

// newStubServer is the MCP endpoint /mcp before an API that answers every
// request with a 503: for the tests that only list the tools.
func newStubServer(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(Mount(stub{}))
	t.Cleanup(server.Close)
	return server.URL + fullPath
}

// keywords2020 are the keywords of JSON Schema 2020-12's vocabularies.
var keywords2020 = []string{
	"$id", "$schema", "$ref", "$anchor", "$dynamicRef", "$dynamicAnchor", "$vocabulary", "$comment", "$defs",
	"allOf", "anyOf", "oneOf", "not", "if", "then", "else", "dependentSchemas", "prefixItems", "items", "contains",
	"properties", "patternProperties", "additionalProperties", "propertyNames", "unevaluatedItems", "unevaluatedProperties",
	"type", "enum", "const", "multipleOf", "maximum", "exclusiveMaximum", "minimum", "exclusiveMinimum", "maxLength", "minLength",
	"pattern", "maxItems", "minItems", "uniqueItems", "maxContains", "minContains", "maxProperties", "minProperties", "required",
	"dependentRequired", "title", "description", "default", "deprecated", "readOnly", "writeOnly", "examples", "format",
	"contentEncoding", "contentMediaType", "contentSchema",
}

// keywordsOf are the keywords of the schema v and of its subschemas.
func keywordsOf(v any, into map[string]bool) {
	m, _ := v.(map[string]any)
	for k, x := range m {
		into[k] = true
		mapSubschemas(k, x, func(s any) any {
			keywordsOf(s, into)
			return s
		})
	}
}

// Every array that a tool's schemas describe, in its input or its output,
// has a schema object for its items: a client may refuse a tool whose
// array has none (VS Code: "tool parameters array type must have items"),
// even one whose items prefixItems all give.
func TestEveryArrayHasItems(t *testing.T) {
	t.Parallel()
	tools := listTools(t, connect(t, newStubServer(t), nil))
	var arrays int
	for name, tool := range tools {
		arrays += checkItems(t, name, asJSON(t, tool.InputSchema)) + checkItems(t, name, asJSON(t, tool.OutputSchema))
	}
	if len(tools) != len(toolNames) || arrays < 50 {
		t.Fatalf("%d tools, %d arrays", len(tools), arrays)
	}
}

// checkItems checks that each array of the schema v, and of its
// subschemas, has a schema object for its items, and counts them.
func checkItems(t *testing.T, tool string, v any) int {
	t.Helper()
	m, _ := v.(map[string]any)
	var arrays int
	if types, _ := m["type"].([]any); m["type"] == "array" || slices.Contains(types, "array") {
		arrays++
		if _, ok := m["items"].(map[string]any); !ok {
			t.Errorf("%s: an array without items: %s", tool, mustMarshal(m))
		}
	}
	for k, x := range m {
		mapSubschemas(k, x, func(s any) any {
			arrays += checkItems(t, tool, s)
			return s
		})
	}
	return arrays
}

// Every schema a write tool gives is JSON Schema 2020-12, valid against its
// meta-schema, with no keyword but 2020-12's and no $ref: the one keyword
// of OpenAPI in the document's schemas of requests and successes,
// discriminator, is dropped.
func TestTheWriteSchemasAreJSONSchema(t *testing.T) {
	t.Parallel()
	tools := listTools(t, connect(t, newStubServer(t), nil))
	used := map[string]bool{}
	var schemas []any
	for _, w := range writes() {
		schemas = append(schemas, tools[w.name].InputSchema, tools[w.name].OutputSchema)
	}
	for _, schema := range schemas {
		keywordsOf(asJSON(t, schema), used)
		if _, err := contentschema.Compile(mustMarshal(schema)); err != nil {
			t.Errorf("%s: %v", mustMarshal(schema), err)
		}
	}
	for k := range used {
		if !slices.Contains(keywords2020, k) || k == "$ref" {
			t.Errorf("the keyword %s", k)
		}
	}
	if d := readDocument(t); d.schemas["Operation"].(map[string]any)["discriminator"] == nil {
		t.Fatal("the document has no discriminator to drop")
	}
}

// Every example of a write's request in api/openapi.yaml, with a key and
// its route's ids, is valid against its tool's input schema, as a client
// that checks its arguments would find.
func TestTheExamplesAreValidArguments(t *testing.T) {
	t.Parallel()
	d := readDocument(t)
	tools := listTools(t, connect(t, newStubServer(t), nil))
	var checked int
	for _, w := range writes() {
		input := resolvedSchema(t, tools[w.name].InputSchema)
		for name, arguments := range d.examples(t, w) {
			if err := input.Validate(arguments); err != nil {
				t.Errorf("%s, %s: %v", w.name, name, err)
			}
			checked++
		}
	}
	if checked != 11 {
		t.Fatalf("%d examples", checked)
	}
}

// examples are the examples of the bodies of w's routes, each as w's
// arguments with a key and the route's ids, by route and name.
func (d openAPI) examples(t *testing.T, w write) map[string]map[string]any {
	t.Helper()
	examples := map[string]map[string]any{}
	for _, route := range w.routes {
		ids := map[string]any{keyArgument: "0193a8b2-7c4d-4e5f-8a6b-1c2d3e4f5a6b"}
		for _, id := range w.ids {
			if strings.Contains(route, "{"+id.param+"}") {
				ids[id.name] = "0193a8b2-7c4d-7e5f-8a6b-1c2d3e4f5a6b"
			}
		}
		content := d.post(route)["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)
		for name, example := range content["examples"].(map[string]any) {
			arguments := asJSON(t, example.(map[string]any)["value"]).(map[string]any)
			maps.Copy(arguments, ids)
			examples["POST "+route+", example "+name] = arguments
		}
	}
	return examples
}

// resolvedSchema is a tool's schema as a client resolves it.
func resolvedSchema(t *testing.T, schema any) *jsonschema.Resolved {
	t.Helper()
	s := decode[*jsonschema.Schema](t, schema)
	resolved, err := s.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// A tool's schema lists its arguments in order: the key, the ids, then the
// body's members as api/openapi.yaml lists them.
func TestTheWriteArguments(t *testing.T) {
	t.Parallel()
	want := map[string][]string{
		"register_content_schema": {"idempotency_key", "target", "schema"},
		"create_workflow":         {"idempotency_key", "documents"},
		"register_workflow_version": {"idempotency_key", "workflow_id", "states", "initial_state", "transitions", "conditions",
			"blocked_states", "finished_states", "wip_states", "max_depth", "sibling_only_dependencies", "documents"},
		"attach_workflow_documents": {"idempotency_key", "workflow_id", "version_id", "documents"},
		"create_project":            {"idempotency_key", "documents"},
		"apply_changes":             {"idempotency_key", "project_id", "documents", "operations"},
		"archive_project":           {"idempotency_key", "project_id"},
		"unarchive_project":         {"idempotency_key", "project_id"},
		"set_wip_limit":             {"idempotency_key", "project_id", "max_wip"},
	}
	s := must(readSpec(apispec.OpenAPI))
	key := must(s.parameter("IdempotencyKey"))
	for _, w := range writes() {
		input, err := inputSchema(must(s.requestBody(w.routes[0])), w.own(key))
		if err != nil {
			t.Fatal(err)
		}
		if got := propertyOrder(t, input); !slices.Equal(got, want[w.name]) {
			t.Errorf("%s: %v", w.name, got)
		}
	}
}

// propertyOrder are the names of the properties of the schema raw, in the
// order it has them.
func propertyOrder(t *testing.T, raw []byte) []string {
	t.Helper()
	var schema struct{ Properties json.RawMessage }
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(schema.Properties))
	_, _ = dec.Token() // {
	var names []string
	for dec.More() {
		name, _ := dec.Token()
		names = append(names, name.(string))
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	return names
}

// The search tool's page_size is the API's SearchPageSize but its default,
// which is searchPageSize.
func TestTheSearchPagesTwentyByDefault(t *testing.T) {
	t.Parallel()
	d := readDocument(t)
	input := asJSON(t, listTools(t, connect(t, newStubServer(t), nil))["search"].InputSchema).(map[string]any)
	got := input["properties"].(map[string]any)["page_size"].(map[string]any)
	want := asJSON(t, d.expand(d.schemas["SearchPageSize"])).(map[string]any)
	if got["default"] != float64(searchPageSize) || want["default"] == float64(searchPageSize) {
		t.Fatalf("page_size's default is %v, the API's %v", got["default"], want["default"])
	}
	want["default"] = got["default"]
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("page_size is %v, want %v", got, want)
	}
	if !strings.Contains(searchText, " at most "+strconv.Itoa(searchPageSize)+" records ") {
		t.Fatalf("the tool's text does not give the page size %d", searchPageSize)
	}
}
