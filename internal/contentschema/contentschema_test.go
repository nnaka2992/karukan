package contentschema

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestTheTargetsAreTheRecordsDocumentsAttachTo(t *testing.T) {
	want := []string{"workflow", "version", "project", "task", "status", "wait", "wait_close", "dependency_change"}
	for _, target := range want {
		if !IsTarget(target) {
			t.Errorf("IsTarget(%q) = false", target)
		}
	}
	got := Targets()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("Targets = %v", got)
	}
	got[0] = "changed"
	if !IsTarget("workflow") || Targets()[0] != "workflow" {
		t.Fatal("Targets hands out its own")
	}
	for _, target := range []string{"", "Task", "document", "workflows", "requests"} {
		if IsTarget(target) {
			t.Errorf("IsTarget(%q) = true", target)
		}
	}
}

const goal = `{"$schema": "https://json-schema.org/draft/2020-12/schema", "type": "object",
	"properties": {"goal": {"type": "string", "minLength": 1}}, "required": ["goal"], "additionalProperties": false}`

func compile(t *testing.T, raw string) *Schema {
	t.Helper()
	s, err := Compile([]byte(raw))
	if err != nil {
		t.Fatalf("Compile(%s): %v", raw, err)
	}
	return s
}

func TestCompileTakesJSONSchema2020_12(t *testing.T) {
	for _, raw := range []string{
		goal,
		`{"type": "object"}`, // no $schema: 2020-12
		`true`,
		`{}`,
		// Within itself, by its own $id or by a pointer.
		`{"$id": "https://example.com/s", "$defs": {"n": {"type": "integer"}}, "properties": {"a": {"$ref": "#/$defs/n"}, "b": {"$ref": "https://example.com/s#/$defs/n"}}}`,
		// 2020-12 keywords.
		`{"prefixItems": [{"type": "string"}], "items": false, "$dynamicAnchor": "x"}`,
	} {
		compile(t, raw)
	}
}

func TestCompileRefusesWhatIsNot2020_12OrNotValid(t *testing.T) {
	for raw, want := range map[string]string{
		`{"$schema": "http://json-schema.org/draft-07/schema#", "type": "object"}`:      "karukan takes JSON Schema 2020-12",
		`{"$schema": "https://json-schema.org/draft/2019-09/schema", "type": "object"}`: "karukan takes JSON Schema 2020-12",
		`{"$schema": "https://json-schema.org/draft/2020-12/schema#"}`:                  "karukan takes JSON Schema 2020-12",
		`{"$schema": 7}`:                   "karukan takes JSON Schema 2020-12",
		`{"type": "strng"}`:                "metaschema",
		`{"type": 5}`:                      "metaschema",
		`{"minLength": -1}`:                "metaschema",
		`{"multipleOf": 0}`:                "metaschema",
		`{"required": "goal"}`:             "metaschema",
		`{"properties": []}`:               "metaschema",
		`{"pattern": "("}`:                 "metaschema",
		`null`:                             "metaschema",
		`"object"`:                         "metaschema",
		`[]`:                               "metaschema",
		`{"$ref": "file:///etc/hostname"}`: "refers to nothing outside itself",
		`{"$ref": "https://json-schema.org/x.json"}`:    "refers to nothing outside itself",
		`{"$id": "https://example.com/s", "$ref": "t"}`: "refers to nothing outside itself",
		`{"a": 1} x`: "after top-level value",
		`{`:          "EOF",
	} {
		if s, err := Compile([]byte(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Compile(%s) = %v, %v; want %q", raw, s, err, want)
		}
	}
}

func TestValidate(t *testing.T) {
	s := compile(t, goal)
	if err := s.Validate([]byte(`{"goal": "write the API"}`)); err != nil {
		t.Fatal(err)
	}
	for content, want := range map[string]string{
		`{}`:                        "missing property 'goal'",
		`{"goal": ""}`:              "minLength",
		`{"goal": "x", "why": "y"}`: "additional properties 'why'",
		`[]`:                        "want object",
		`{"goal": "x"} {}`:          "after top-level value",
		`{"goal": `:                 "EOF",
	} {
		if err := s.Validate([]byte(content)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Validate(%s) = %v; want %q", content, err, want)
		}
	}
}

// format is an assertion: a string that breaks a known format is invalid; an
// unknown format, and a value that is not a string, are not checked.
func TestFormatIsAsserted(t *testing.T) {
	for _, c := range []struct {
		format, value string
		valid         bool
	}{
		{"email", `"a@example.com"`, true},
		{"email", `"not an address"`, false},
		{"date-time", `"2026-06-10T09:00:00+09:00"`, true},
		{"date-time", `"2026-06-10T09:00:00"`, false}, // no offset
		{"date-time", `"2026-06-10"`, false},
		{"date", `"2026-06-10"`, true},
		{"date", `"2026-02-30"`, false},
		{"uri", `"https://example.com/pr/1"`, true},
		{"uri", `"pr/1"`, false},
		{"no-such-format", `"anything"`, true},
		{"date-time", `20260610`, true},
	} {
		schema := fmt.Sprintf(`{"format": %q}`, c.format)
		err := compile(t, schema).Validate([]byte(c.value))
		if (err == nil) != c.valid {
			t.Errorf("Validate(%s) against %s = %v; want valid %v", c.value, schema, err, c.valid)
		}
		if err != nil && !strings.Contains(err.Error(), c.format) {
			t.Errorf("Validate(%s) against %s = %v; want the format named", c.value, schema, err)
		}
	}
}

// An embedded resource of another dialect is refused, referred to or not;
// "$schema" as a property's name or inside a value is no dialect.
func TestEveryResourceIs2020_12(t *testing.T) {
	const draft7 = `{"$id": "urn:x", "$schema": "http://json-schema.org/draft-07/schema#", "type": "string"}`
	for _, raw := range []string{
		`{"$defs": {"x": ` + draft7 + `}}`,
		`{"properties": {"a": {"$ref": "urn:x"}}, "$defs": {"x": ` + draft7 + `}}`,
		`{"items": ` + draft7 + `}`,
		`{"allOf": [true, ` + draft7 + `]}`,
		`{"not": {"properties": {"a": ` + draft7 + `}}}`,
	} {
		if s, err := Compile([]byte(raw)); err == nil || !strings.Contains(err.Error(), "a $schema is http://json-schema.org/draft-07/schema#") {
			t.Errorf("Compile(%s) = %v, %v", raw, s, err)
		}
	}
	for _, raw := range []string{
		`{"properties": {"$schema": {"type": "string"}, "$id": {"type": "string"}}}`,
		`{"const": {"$id": "urn:y", "$schema": "http://json-schema.org/draft-07/schema#"}}`,
		`{"$defs": {"x": {"$id": "urn:x", "$schema": "https://json-schema.org/draft/2020-12/schema"}}}`,
	} {
		compile(t, raw)
	}
}

// chain is n $defs, each referring twice to the next: it unfolds to about
// 2^n subschemas.
func chain(n int) string {
	var defs []string
	for i := range n {
		defs = append(defs, fmt.Sprintf(`"d%d": {"allOf": [{"$ref": "#/$defs/d%d"}, {"$ref": "#/$defs/d%d"}]}`, i, i+1, i+1))
	}
	defs = append(defs, fmt.Sprintf(`"d%d": {"type": "string"}`, n))
	return `{"$ref": "#/$defs/d0", "$defs": {` + strings.Join(defs, ", ") + `}}`
}

func TestASchemaThatUnfoldsTooFarIsRefused(t *testing.T) {
	for _, raw := range []string{chain(21), chain(60), `{"allOf": [` + strings.Repeat("true, ", MaxSize-1) + `true]}`} {
		if s, err := Compile([]byte(raw)); !errors.Is(err, ErrTooComplex) || !strings.Contains(err.Error(), "more than 5000 subschemas") {
			t.Errorf("Compile(%.60s) = %v, %v", raw, s, err)
		}
	}
	// Up to the bound, it is taken; recursion counts once.
	for _, raw := range []string{chain(8), `{"allOf": [` + strings.Repeat("true, ", MaxSize-2) + `true]}`,
		`{"$defs": {"tree": {"properties": {"children": {"items": {"$ref": "#/$defs/tree"}}}}}, "$ref": "#/$defs/tree"}`,
		`{"$defs": {"a": {"anyOf": [{"$ref": "#/$defs/b"}, true]}, "b": {"anyOf": [{"$ref": "#/$defs/a"}, true]}}, "$ref": "#/$defs/a"}`} {
		compile(t, raw)
	}
}

// unfold counts the root, and each subschema of every applicator once.
func TestUnfoldCountsEveryApplicator(t *testing.T) {
	s := compile(t, `{
		"$defs": {"t": true, "d": {"$dynamicAnchor": "x"}},
		"$ref": "#/$defs/t", "$dynamicRef": "#x",
		"not": true, "if": {"type": "string"}, "then": true, "else": true, "propertyNames": true, "unevaluatedProperties": true,
		"contains": true, "items": true, "unevaluatedItems": true, "contentMediaType": "application/json", "contentSchema": true,
		"additionalProperties": {"type": "string"}, "dependencies": {"a": true, "b": ["c"]},
		"allOf": [true], "anyOf": [true], "oneOf": [true], "prefixItems": [true],
		"properties": {"p": true}, "patternProperties": {"^q": true}, "dependentSchemas": {"r": true}}`)
	// The root, $ref, $dynamicRef, ten single subschemas, a dependency, the
	// four arrays' and the three objects' one each; not contentSchema.
	if n := unfold(s.compiled); n != 21 {
		t.Fatalf("unfold = %d, want 21", n)
	}
	// d3 is 1; d(i) is itself, and twice an allOf item and d(i+1); the root
	// is itself and d0.
	d3 := 1
	d2 := 1 + 2*(1+d3)
	d1 := 1 + 2*(1+d2)
	d0 := 1 + 2*(1+d1)
	if n := unfold(compile(t, chain(3)).compiled); n != 1+d0 {
		t.Fatalf("unfold(chain(3)) = %d", n)
	}
}
