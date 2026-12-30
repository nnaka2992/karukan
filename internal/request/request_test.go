package request

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/nnaka2992/karukan/internal/contentschema"
	"github.com/nnaka2992/karukan/internal/problem"
)

// refused says whether err is a 400 of code whose detail has want.
func refused(err error, code, want string) bool {
	p, ok := errors.AsType[*problem.Problem](err)
	return ok && p.Status == 400 && p.Type == "/problems/invalid-request" && p.Code == code && strings.Contains(p.Detail, want)
}

type body struct {
	Name *string    `json:"name"`
	Docs []Document `json:"documents"`
}

func TestDecodeReadsAnObjectAndReturnsItsCanonicalForm(t *testing.T) {
	var b body
	canonical, err := Decode([]byte(` {"name": "x", "documents": [{"schema_id": "s", "ref": "d", "content": {"b": 1, "a": 2}}]} `), &b)
	if err != nil || string(canonical) != `{"documents":[{"content":{"a":2,"b":1},"ref":"d","schema_id":"s"}],"name":"x"}` {
		t.Fatalf("Decode = %s, %v", canonical, err)
	}
	if *b.Name != "x" || len(b.Docs) != 1 || b.Docs[0].Ref != "d" || string(b.Docs[0].Content) != `{"a":2,"b":1}` {
		t.Fatalf("decoded %+v", b)
	}
}

func TestDecodeRefuses(t *testing.T) {
	for raw, want := range map[string]string{
		``:                          "not one JSON value",
		`{"name": "x"`:              "not one JSON value",
		`{"name": "x"} {}`:          "not one JSON value",
		`[]`:                        "must be a JSON object",
		`null`:                      "must be a JSON object",
		`"x"`:                       "must be a JSON object",
		`{"name": "x", "other": 1}`: `the body has a member "other"; the names are documents, name`,
		`{"name": 1}`:               "name is the number 1; it must be a string",
		`{"documents": {}}`:         "documents is an object; it must be an array",
		`{"documents": [{"ref": "d", "extra": true}]}`: `documents[0] has a member "extra"`,
	} {
		var b body
		if canonical, err := Decode([]byte(raw), &b); !refused(err, "BAD_JSON", want) || canonical != nil {
			t.Errorf("Decode(%s) = %s, %v; want BAD_JSON %q", raw, canonical, err, want)
		}
	}
}

// typed has a field of each kind a request has.
type typed struct {
	Text   string          `json:"text"`
	Flag   bool            `json:"flag"`
	Count  *int64          `json:"count"`
	Lists  [][]string      `json:"lists"`
	Inner  *typed          `json:"inner"`
	Any    json.RawMessage `json:"any"`
	Things []typed         `json:"things"`
}

// A value of the wrong JSON type is refused where the body has it, named
// by its members and indexes and its JSON type, never by a Go identifier.
func TestDecodeRefusesAValueOfAnotherType(t *testing.T) {
	for raw, want := range map[string]string{
		`{"text": 1}`:                           "text is the number 1; it must be a string",
		`{"text": true}`:                        "text is true; it must be a string",
		`{"flag": "yes"}`:                       "flag is a string; it must be true or false",
		`{"count": 1.0}`:                        "count is the number 1.0; it must be a whole number from -9223372036854775808 to 9223372036854775807",
		`{"count": 9223372036854775808}`:        "count is the number 9223372036854775808; it must be a whole number",
		`{"count": 1e3}`:                        "count is the number 1e3; it must be a whole number",
		`{"count": []}`:                         "count is an array; it must be a whole number",
		`{"lists": [["a"], "b"]}`:               "lists[1] is a string; it must be an array",
		`{"lists": [["a", false]]}`:             "lists[0][1] is false; it must be a string",
		`{"inner": {"things": [{"text": {}}]}}`: "inner.things[0].text is an object; it must be a string",
		`{"things": [{}, {"inner": []}]}`:       "things[1].inner is an array; it must be an object",
	} {
		var v typed
		_, err := Decode([]byte(raw), &v)
		if !refused(err, "BAD_JSON", want) || strings.Contains(err.Error(), "typed") || strings.Contains(err.Error(), "Go ") {
			t.Errorf("Decode(%s) = %v; want BAD_JSON %q", raw, err, want)
		}
	}
	var v typed
	if _, err := Decode([]byte(`{"text": null, "flag": null, "count": -9223372036854775808, "lists": [null, []], "any": [1, {"x": true}],
		"inner": {"text": "x", "flag": true, "inner": null}, "things": null}`), &v); err != nil || *v.Count != -9223372036854775808 || !v.Inner.Flag {
		t.Fatalf("Decode = %+v, %v", v, err)
	}
}

// A field of a kind no request has is a mistake in karukan, not in the
// request.
func TestDecodePanicsOnAFieldOfAnotherKind(t *testing.T) {
	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "float64") {
			t.Fatalf("recovered %v", r)
		}
	}()
	var v struct {
		F float64 `json:"f"`
	}
	_, _ = Decode([]byte(`{"f": 1}`), &v)
}

func TestMissing(t *testing.T) {
	if err := Missing("max_wip"); !refused(err, "MISSING_FIELD", "max_wip is required") {
		t.Fatalf("Missing = %v", err)
	}
}

func TestID(t *testing.T) {
	u, err := ID("project", "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b")
	if err != nil || u.String() != "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b" {
		t.Fatalf("ID = %v, %v", u, err)
	}
	if u, err := ID("project", "p1"); !refused(err, "BAD_ID", `project is not a UUID: "p1"`) || u.Valid {
		t.Fatalf("ID = %v, %v", u, err)
	}
}

const schema1 = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"

func doc(ref string) Document {
	return Document{Ref: ref, SchemaID: schema1, Content: json.RawMessage(`{"goal":"x"}`)}
}

func TestDocumentsChecksTheShape(t *testing.T) {
	got, err := Documents([]Document{doc("d1"), doc("d2")}, map[string][]string{"d1": {"workflow"}, "d2": {"task", "status"}})
	if err != nil || len(got) != 2 {
		t.Fatalf("Documents = %v, %v", got, err)
	}
	if got[0].Ref != "d1" || got[0].Schema.String() != schema1 || string(got[0].Content) != `{"goal":"x"}` || strings.Join(got[0].Kinds, ",") != "workflow" ||
		got[1].Ref != "d2" || strings.Join(got[1].Kinds, ",") != "task,status" {
		t.Fatalf("Documents = %+v", got)
	}
	if got, err := Documents(nil, nil); err != nil || len(got) != 0 {
		t.Fatalf("Documents(nil) = %v, %v", got, err)
	}
}

func TestDocumentsRefuses(t *testing.T) {
	uses := map[string][]string{"d1": {"workflow"}, "d2": {"workflow"}}
	for _, c := range []struct {
		docs       []Document
		code, want string
	}{
		{[]Document{doc("d1"), {SchemaID: schema1, Content: json.RawMessage(`{}`)}}, "MISSING_FIELD", "documents[1].ref"},
		{[]Document{{Ref: "d1", Content: json.RawMessage(`{}`)}}, "MISSING_FIELD", "documents[0].schema_id"},
		{[]Document{{Ref: "d1", SchemaID: schema1}}, "MISSING_FIELD", "documents[0].content"},
		{[]Document{{Ref: "d1", SchemaID: "s1", Content: json.RawMessage(`{}`)}}, "BAD_ID", `documents[0].schema_id is not a UUID: "s1"`},
		{[]Document{doc("d1"), doc("d2"), doc("d1")}, "DUPLICATE_REF", `"d1"`},
		{[]Document{doc("d1"), doc("d3")}, "DOCUMENT_UNUSED", `"d3"`},
	} {
		if got, err := Documents(c.docs, uses); !refused(err, c.code, c.want) || got != nil {
			t.Errorf("Documents(%v) = %v, %v; want %s %q", c.docs, got, err, c.code, c.want)
		}
	}
}

const goal = `{"type": "object", "properties": {"goal": {"type": "string"}}, "required": ["goal"]}`

func TestCheck(t *testing.T) {
	compiled, err := contentschema.Compile([]byte(goal))
	if err != nil {
		t.Fatal(err)
	}
	a := Attached{Ref: "d1", Content: json.RawMessage(`{"goal":"x"}`), Kinds: []string{"task", "status"}}
	if err := a.Check("status", compiled); err != nil || a.Target != "status" {
		t.Fatalf("Check = %v; target %q", err, a.Target)
	}
	if err := a.Check("wait", compiled); !refused(err, "DOCUMENT_TARGET_MISMATCH", `document "d1" has a schema for wait records; it is attached to a task or status`) {
		t.Fatalf("Check = %v", err)
	}
	a.Content = json.RawMessage(`{"why":"x"}`)
	if err := a.Check("task", compiled); !refused(err, "DOCUMENT_INVALID", `document "d1": `) || !strings.Contains(err.Error(), "missing property 'goal'") {
		t.Fatalf("Check = %v", err)
	}
}

func TestDocumentsAreAtMostAHundred(t *testing.T) {
	docs := make([]Document, MaxDocuments+1)
	uses := map[string][]string{}
	for i := range docs {
		docs[i] = doc(strconv.Itoa(i))
		uses[docs[i].Ref] = []string{"task"}
	}
	if got, err := Documents(docs[:MaxDocuments], uses); err != nil || len(got) != MaxDocuments {
		t.Fatalf("Documents of %d = %d, %v", MaxDocuments, len(got), err)
	}
	if got, err := Documents(docs, uses); !refused(err, "TOO_MANY_DOCUMENTS", "101 documents; a request makes at most 100") || got != nil {
		t.Fatalf("Documents of %d = %v, %v", len(docs), got, err)
	}
}

// encoding/json matches a member to a field in any case; Decode takes the
// exact names only, in nested objects too.
func TestDecodeTakesTheExactNames(t *testing.T) {
	for raw, want := range map[string]string{
		`{"Name": "x"}`:                                   `the body has a member "Name"; the names are documents, name`,
		`{"name": "x", "NAME": "y"}`:                      `the body has a member "NAME"`,
		`{"documents": [{"ref": "d"}, {"Ref": "d"}]}`:     `documents[1] has a member "Ref"; the names are content, ref, schema_id`,
		`{"documents": [{"ref": "d", "schema_ID": "s"}]}`: `documents[0] has a member "schema_ID"`,
	} {
		var b body
		if canonical, err := Decode([]byte(raw), &b); !refused(err, "BAD_JSON", want) || canonical != nil {
			t.Errorf("Decode(%s) = %s, %v; want BAD_JSON %q", raw, canonical, err, want)
		}
	}
	// Content is any JSON; null is no object nor array.
	var b body
	if _, err := Decode([]byte(`{"name": null, "documents": [{"ref": "d", "content": {"Ref": [{"A": [[1]]}]}}, null]}`), &b); err != nil {
		t.Fatal(err)
	}
	var n struct {
		Inner *struct {
			A string `json:"a"`
		} `json:"inner"`
	}
	if _, err := Decode([]byte(`{"inner": null}`), &n); err != nil {
		t.Fatal(err)
	}
	if _, err := Decode([]byte(`{"inner": {"A": "x"}}`), &n); !refused(err, "BAD_JSON", `inner has a member "A"; the names are a`) {
		t.Fatalf("Decode = %v", err)
	}
	// A request without members takes {} alone.
	if _, err := Decode([]byte(`{"a": 1}`), &struct{}{}); !refused(err, "BAD_JSON", `the body has a member "a"; it takes none`) {
		t.Fatalf("Decode = %v", err)
	}
	if canonical, err := Decode([]byte(` { } `), &struct{}{}); err != nil || string(canonical) != "{}" {
		t.Fatalf("Decode = %s, %v", canonical, err)
	}
}

// jsonb takes no U+0000 in a string or a name. A number has at most 100
// digits, an exponent within 400 either way, and a value float64 holds.
func TestDecodeTakesWhatJsonbHolds(t *testing.T) {
	hundred := "1" + strings.Repeat("0", 99)
	for _, number := range []string{"0", "-1.50", "1e308", "1.7976931348623157e308", "-1.5E+300", "4.9e-324", "1e-400", "0e400",
		"0.000e3", "1E-1", hundred, "0." + strings.Repeat("0", 99), hundred[:50] + "." + hundred[50:]} {
		var b body
		if _, err := Decode([]byte(`{"documents": [{"ref": "d", "content": [`+number+`]}]}`), &b); err != nil {
			t.Errorf("Decode(%s) = %v", number, err)
		}
	}
	for _, number := range []string{"2e308", "1.8e308", "-1e309", "1e401", "0e401", "0e-401", "1e-401", "0e1073741823",
		"1e99999999999999999999", hundred + "0", "0." + strings.Repeat("0", 100), "1e131071"} {
		var b body
		if _, err := Decode([]byte(`{"documents": [{"ref": "d", "content": {"n": `+number+`}}]}`), &b); !refused(err, "BAD_JSON", "is out of range") {
			t.Errorf("Decode(%s) = %v", number, err)
		}
	}
	for _, raw := range []string{`{"name": "a\u0000"}`, `{"documents": [{"ref": "d", "content": {"\u0000": 1}}]}`, `{"documents": [{"ref": "d", "content": ["\u0000"]}]}`} {
		var b body
		if _, err := Decode([]byte(raw), &b); !refused(err, "BAD_JSON", "U+0000") {
			t.Errorf("Decode(%s) = %v", raw, err)
		}
	}
}
