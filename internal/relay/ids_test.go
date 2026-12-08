package relay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"

	"pgregory.net/rapid"
)

// drawID draws a JSON-RPC id: a string, or a whole number that a float64
// holds exactly.
func drawID(t *rapid.T, label string) any {
	return rapid.OneOf(rapid.Int64Range(-(1<<53), 1<<53).AsAny(), rapid.String().AsAny()).Draw(t, label)
}

// spellings are ways to write id in JSON: as encoding/json does, without
// escaping HTML, with every character escaped; a number also with a
// fraction and with an exponent.
func spellings(id any) []string {
	if n, ok := id.(int64); ok {
		s := strconv.FormatInt(n, 10)
		return []string{s, s + ".0", s + "e0"}
	}
	s := id.(string)
	var plain bytes.Buffer
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	var escaped strings.Builder
	escaped.WriteString(`"`)
	for _, unit := range utf16.Encode([]rune(s)) {
		fmt.Fprintf(&escaped, `\u%04x`, unit)
	}
	escaped.WriteString(`"`)
	return []string{string(must(json.Marshal(s))), strings.TrimSuffix(plain.String(), "\n"), escaped.String()}
}

// An id's key is the same however the id is spelled, and differs between
// ids that differ; no id has the key "".
func TestIDKey(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a, b := drawID(t, "a"), drawID(t, "b")
		key := idKey(must(json.Marshal(a)))
		for _, s := range spellings(a) {
			if idKey(json.RawMessage(s)) != key {
				t.Fatalf("idKey(%s) = %s, idKey of %v = %s", s, idKey(json.RawMessage(s)), a, key)
			}
		}
		if (key == idKey(must(json.Marshal(b)))) != reflect.DeepEqual(a, b) || key == "" {
			t.Fatalf("idKey of %#v = %s, of %#v = %s", a, key, b, idKey(must(json.Marshal(b))))
		}
	})
	if idKey(nil) != "" {
		t.Fatalf("idKey(nil) = %q", idKey(nil))
	}
}

// An error answer is one line of JSON, to the id as the client spelled it,
// with the code, and the message made ASCII.
func TestErrorAnswer(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		id := json.RawMessage(rapid.SampledFrom(spellings(drawID(t, "id"))).Draw(t, "spelling"))
		code, text := rapid.Int().Draw(t, "code"), rapid.String().Draw(t, "text")
		got := errorAnswer(id, code, text)
		var msg struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Error   struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if bytes.ContainsAny(got, "\r\n") || json.Unmarshal(got, &msg) != nil || msg.JSONRPC != "2.0" ||
			!jsonSame(msg.ID, id) || msg.Error.Code != code || msg.Error.Message != ascii(text) {
			t.Fatalf("errorAnswer(%s, %d, %q) = %s", id, code, text, got)
		}
	})
}

// readAnswer makes a message of the server, or a batch of them, one line of
// the same JSON, and finds the responses in it, each with the protocol
// version of its result.
func TestReadAnswer(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var parts []string
		var want []response
		for i := range rapid.IntRange(1, 3).Draw(t, "messages") {
			raw, r := drawAnswer(t, i)
			parts, want = append(parts, raw), append(want, r...)
		}
		raw := parts[0]
		if len(parts) > 1 || rapid.Bool().Draw(t, "as a batch") {
			raw = "[\n" + strings.Join(parts, ",\n ") + "\n]"
		}
		a, err := readAnswer([]byte(raw))
		if err != nil || bytes.ContainsAny(a.line, "\r\n") || !jsonSame(a.line, []byte(raw)) || !slices.Equal(a.responses, want) {
			t.Fatalf("readAnswer(%s) = %s %+v, %v; want %+v", raw, a.line, a.responses, err, want)
		}
	})
}

// drawAnswer draws a message from the server, the i-th: a result, with a
// protocol version or not, an error, or a notification; and the response
// that readAnswer must find in it.
func drawAnswer(t *rapid.T, i int) (string, []response) {
	members := map[string]any{"jsonrpc": "2.0"}
	label := strconv.Itoa(i)
	kind := rapid.SampledFrom([]string{"result", "error", "notification"}).Draw(t, "kind "+label)
	if kind == "notification" {
		members["method"], members["params"] = "notifications/progress", map[string]any{"id": 1}
		return string(encode(t, members)), nil
	}
	id := drawID(t, "id "+label)
	members["id"] = id
	r := response{idKey(must(json.Marshal(id))), ""}
	if kind == "error" {
		members["error"] = map[string]any{"code": -32601, "message": "no", "data": map[string]any{"protocolVersion": "x"}}
		return string(encode(t, members)), []response{r}
	}
	result := map[string]any{"tools": []any{}}
	if rapid.Bool().Draw(t, "initialize "+label) {
		r.version = rapid.StringMatching(`20[0-9]{2}-[0-9]{2}-[0-9]{2}`).Draw(t, "version "+label)
		result["protocolVersion"] = r.version
	}
	members["result"] = result
	return string(encode(t, members)), []response{r}
}

// jsonSame says whether a and b are the same JSON value.
func jsonSame(a, b []byte) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}
