package relay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"

	"pgregory.net/rapid"
)

// drawID draws a JSON-RPC id: a string, or a whole number, as large as
// 30 digits, so beyond what a float64 holds exactly.
func drawID(t *rapid.T, label string) any {
	number := rapid.Custom(func(t *rapid.T) any {
		digits := rapid.StringMatching(`-?(0|[1-9][0-9]{0,29})`).Draw(t, "digits")
		return json.Number(strings.Replace(digits, "-0", "0", 1))
	})
	return rapid.OneOf(number, rapid.String().AsAny()).Draw(t, label)
}

// spellings are ways to write id in JSON: as encoding/json does, without
// escaping HTML, with every character escaped; a number also with a
// fraction, with an exponent, and with a point moved.
func spellings(id any) []string {
	if n, ok := id.(json.Number); ok && n == "0" {
		return []string{"0", "-0", "0.0", "0e7", "-0.000E-3"}
	} else if ok {
		return []string{string(n), string(n) + ".0", string(n) + "E+0", string(n) + "0e-1", string(n) + ".000e00"}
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

// sameID says whether a and b, drawn by drawID, are the same id: the same
// string, or the same number, exactly.
func sameID(a, b any) bool {
	x, xok := a.(json.Number)
	y, yok := b.(json.Number)
	if xok && yok {
		m, _ := new(big.Int).SetString(string(x), 10)
		n, _ := new(big.Int).SetString(string(y), 10)
		return m.Cmp(n) == 0
	}
	return a == b
}

// An id's key is the same however the id is spelled, and differs between
// ids that differ, however large: 2^53+1 and 2^53 are two ids.
func TestIDKey(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a, b := drawID(t, "a"), drawID(t, "b")
		key := idKey(must(json.Marshal(a)))
		for _, s := range spellings(a) {
			if idKey(json.RawMessage(s)) != key {
				t.Fatalf("idKey(%s) = %s, idKey of %v = %s", s, idKey(json.RawMessage(s)), a, key)
			}
		}
		if (key == idKey(must(json.Marshal(b)))) != sameID(a, b) {
			t.Fatalf("idKey of %#v = %s, of %#v = %s", a, key, b, idKey(must(json.Marshal(b))))
		}
	})
	if idKey(json.RawMessage("9007199254740993")) == idKey(json.RawMessage("9007199254740992")) {
		t.Fatal("2^53+1 and 2^53 have one key")
	}
}

// drawNumber draws a JSON number: digits, a point among them or not, and an
// exponent or not, as large or small as 10^40 and 10^-40.
func drawNumber(t *rapid.T, label string) string {
	sign := rapid.SampledFrom([]string{"", "-"}).Draw(t, label+" sign")
	digits := rapid.StringMatching(`[0-9]{1,12}`).Draw(t, label+" digits")
	point := rapid.IntRange(1, len(digits)).Draw(t, label+" point")
	whole := strings.TrimLeft(digits[:point], "0")
	if whole == "" {
		whole = "0"
	}
	s := sign + whole
	if point < len(digits) {
		s += "." + digits[point:]
	}
	if rapid.Bool().Draw(t, label+" exponent") {
		s += rapid.SampledFrom([]string{"e", "E", "e+", "E-"}).Draw(t, label+" e") + strconv.Itoa(rapid.IntRange(0, 40).Draw(t, label+" power"))
	}
	return s
}

// A number's key is the same for two numbers just when they are equal,
// exactly; its integer text is its value, in decimal, when it is a whole
// number within 2^53-1 of zero, and else there is none.
func TestNumberKey(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a, b := drawNumber(t, "a"), drawNumber(t, "b")
		x, _ := new(big.Rat).SetString(a)
		y, _ := new(big.Rat).SetString(b)
		if (numberKey(a) == numberKey(b)) != (x.Cmp(y) == 0) {
			t.Fatalf("numberKey(%s) = %s, numberKey(%s) = %s", a, numberKey(a), b, numberKey(b))
		}
		safe := x.IsInt() && new(big.Int).Abs(x.Num()).Cmp(big.NewInt(maxSafeInteger)) <= 0
		text, ok := integerText(a)
		if ok != safe || (ok && text != x.Num().String()) {
			t.Fatalf("integerText(%s) = %s, %v", a, text, ok)
		}
	})
}

// The edges of the integers a header can carry: 2^53-1 and 9*10^15 are
// two, 2^53 and 10^16 are not, nor is a fraction.
func TestIntegerTextAtTheEdges(t *testing.T) {
	for s, want := range map[string]string{
		"9007199254740991": "9007199254740991", "-9007199254740991": "-9007199254740991", "9e15": "9000000000000000",
		"42": "42", "4.2e1": "42", "-0": "0", "0.0e5": "0", "9007199254740992": "", "1e16": "", "0.5": "", "-1e-1": "",
	} {
		if got, ok := integerText(s); got != want || ok != (want != "") {
			t.Errorf("integerText(%s) = %q, %v; want %q", s, got, ok, want)
		}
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
