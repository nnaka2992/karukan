package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"pgregory.net/rapid"
)

// decodeName is the value of an Mcp-Name header, decoded as a server must.
func decodeName(value string) (string, bool) {
	inner, prefixed := strings.CutPrefix(value, base64Prefix)
	inner, suffixed := strings.CutSuffix(inner, base64Suffix)
	if !prefixed || !suffixed {
		return value, true
	}
	raw, err := base64.StdEncoding.DecodeString(inner)
	return string(raw), err == nil
}

// A name's header value is printable ASCII with no space or tab at either
// end, decodes back to the name, and is the name itself when the name is
// such and does not look encoded.
func TestEncodeNameRoundTrips(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		name := rapid.OneOf(rapid.String(), rapid.StringMatching(`[ -~]{0,20}`), rapid.StringMatching(`=\?base64\?[A-Za-z0-9+/=]*\?=`)).Draw(t, "name")
		value := headerValue(name)
		got, ok := decodeName(value)
		if !headerSafe.MatchString(value) || !ok || got != name || asItself(name) != (value == name) {
			t.Fatalf("headerValue(%q) = %q, which decodes to %q", name, value, got)
		}
	})
}

// headerSafe is a value a header holds as it is: printable ASCII, without
// a space or a tab at either end.
var headerSafe = regexp.MustCompile(`^(|[!-~]|[!-~][ -~]*[!-~])$`)

// asItself says whether a header carries name as it is: it is safe there,
// and does not look encoded.
func asItself(name string) bool {
	return headerSafe.MatchString(name) && (!strings.HasPrefix(name, base64Prefix) || !strings.HasSuffix(name, base64Suffix))
}

// The edges of what a header holds as it is.
func TestEncodeNameAtTheEdges(t *testing.T) {
	for name, want := range map[string]string{
		"a b": "a b", "~": "~", "!": "!", "": "", "=?base64?": "=?base64?",
		" a": "=?base64?IGE=?=", "a\t": "=?base64?YQk=?=", "\x1f": "=?base64?Hw==?=", "\x7f": "=?base64?fw==?=", "=?base64??=": "=?base64?PT9iYXNlNjQ/Pz0=?=",
	} {
		if got := headerValue(name); got != want {
			t.Errorf("headerValue(%q) = %q, want %q", name, got, want)
		}
	}
}

// methods are methods a client sends, the ones that name what they act on
// among them.
var methods = []string{
	"initialize", "server/discover", "tools/list", "tools/call", "prompts/get", "prompts/list",
	"resources/read", "resources/list", "ping", "notifications/initialized", "notifications/cancelled", "",
}

// A message's header has the media types always, MCP-Protocol-Version with
// a version, and from 2026-07-28 Mcp-Method with a method, and Mcp-Name
// for the three methods that act on a name.
func TestHeader(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		m := message{method: rapid.SampledFrom(methods).Draw(t, "method"), name: rapid.String().Draw(t, "name")}
		version := rapid.SampledFrom([]string{"", "2024-11-05", "2025-06-18", "2025-11-25", "2026-07-28", "2027-01-01"}).Draw(t, "version")
		if h, want := header(m, version), wantHeader(m, version); !headersEqual(h, want) {
			t.Fatalf("header(%+v, %q) = %v, want %v", m, version, h, want)
		}
	})
}

// wantHeader is the header that sends m at version.
func wantHeader(m message, version string) http.Header {
	want := http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json, text/event-stream"}}
	if version != "" {
		want.Set("MCP-Protocol-Version", version)
	}
	if version < modern || m.method == "" {
		return want
	}
	want.Set("Mcp-Method", m.method)
	if m.method == "tools/call" || m.method == "prompts/get" || m.method == "resources/read" {
		want.Set("Mcp-Name", headerValue(m.name))
	}
	return want
}

func headersEqual(a, b http.Header) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// drawMessage draws a message as a client may write it: a request, a
// notification or a response, its members in any order, with spaces or
// not, and what parse must read of it.
func drawMessage(t *rapid.T) ([]byte, message) {
	kind := rapid.SampledFrom([]string{"request", "notification", "response"}).Draw(t, "kind")
	members := map[string]any{"jsonrpc": "2.0", "result": map[string]any{"id": "inner"}}
	var want message
	if kind != "response" {
		delete(members, "result")
		want.method = rapid.SampledFrom(methods[:len(methods)-1]).Draw(t, "method")
		members["method"] = want.method
		members["params"] = drawParams(t, &want)
	}
	if kind != "notification" {
		id := drawID(t, "id")
		members["id"] = id
		if kind == "request" {
			want.ids = []json.RawMessage{must(json.Marshal(id))}
		}
	}
	return encode(t, members), want
}

// drawParams draws the params of a message of want.method, and sets in
// want what parse must read of them: the version in their _meta, the name
// the method acts on, a call's arguments, the request
// notifications/cancelled cancels.
func drawParams(t *rapid.T, want *message) map[string]any {
	arguments := map[string]any{"id": drawID(t, "inner"), "x": rapid.String().Draw(t, "x")}
	params := map[string]any{"arguments": arguments}
	if rapid.Bool().Draw(t, "meta") {
		want.version = rapid.StringMatching(`20[0-9]{2}-[0-9]{2}-[0-9]{2}`).Draw(t, "version")
		params["_meta"] = map[string]any{"io.modelcontextprotocol/protocolVersion": want.version}
	}
	name := rapid.String().Draw(t, "name")
	switch want.method {
	case "tools/call":
		want.name, params["name"], want.arguments = name, name, must(json.Marshal(arguments))
	case "prompts/get":
		want.name, params["name"] = name, name
	case "resources/read":
		want.name, params["uri"] = name, name
	case "notifications/cancelled":
		if rapid.Bool().Draw(t, "names one") {
			id := drawID(t, "cancelled")
			want.cancels, params["requestId"] = []string{idKey(must(json.Marshal(id)))}, id
		}
	}
	return params
}

// encode writes members as one JSON object, in an order rapid draws, with
// spaces or newlines between its tokens, or not.
func encode(t *rapid.T, members map[string]any) []byte {
	keys := rapid.Permutation(sortedKeys(members)).Draw(t, "order")
	sep := rapid.SampledFrom([]string{"", " ", "\t ", "\n  "}).Draw(t, "space")
	var b bytes.Buffer
	b.WriteString("{" + sep)
	for i, k := range keys {
		if i > 0 {
			b.WriteString(sep + "," + sep)
		}
		b.Write(must(json.Marshal(k)))
		b.WriteString(sep + ":" + sep)
		b.Write(must(json.Marshal(members[k])))
	}
	b.WriteString(sep + "}")
	return b.Bytes()
}

func sortedKeys(m map[string]any) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	return sortStrings(keys)
}

func sortStrings(s []string) []string {
	for i := range s {
		for j := i + 1; j < len(s); j++ {
			if s[j] < s[i] {
				s[i], s[j] = s[j], s[i]
			}
		}
	}
	return s
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// parse reads what the relay needs of any message, wherever its members
// are; a batch is its requests and its cancellations; anything not JSON is
// refused.
func TestParse(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		raw, want := drawMessage(t)
		got, err := parse(raw)
		if err != nil || !messagesEqual(got, want) {
			t.Fatalf("parse(%s) = %+v, %v; want %+v", raw, got, err, want)
		}
		raw2, want2 := drawMessage(t)
		batch := []byte("[" + string(raw) + ", " + string(raw2) + "]")
		got, err = parse(batch)
		if err != nil || !messagesEqual(got, message{ids: append(want.ids, want2.ids...), cancels: append(want.cancels, want2.cancels...)}) {
			t.Fatalf("parse(%s) = %+v, %v", batch, got, err)
		}
		if _, err := parse(raw[:len(raw)-1]); !errors.Is(err, errNotJSON) {
			t.Fatalf("parse(%s) = %v", raw[:len(raw)-1], err)
		}
	})
}

func messagesEqual(a, b message) bool {
	return string(must(json.Marshal(a.ids))) == string(must(json.Marshal(b.ids))) && a.method == b.method && a.name == b.name &&
		a.version == b.version && slices.Equal(a.cancels, b.cancels) && (a.arguments == nil) == (b.arguments == nil) &&
		(a.arguments == nil || jsonSame(a.arguments, b.arguments))
}

// findIDs finds the id of a message, or of each object of a batch,
// wherever it is among the object's members, whatever the others hold; up
// to where the message is cut short, the ids before it.
func TestFindIDs(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		raw, want := drawLine(t)
		if got := keys(findIDs(bytes.NewReader(raw))); !slices.Equal(got, want) {
			t.Fatalf("findIDs(%s) = %q, want %q", raw, got, want)
		}
		cut := rapid.IntRange(0, len(raw)).Draw(t, "cut")
		if got := keys(findIDs(bytes.NewReader(raw[:cut]))); len(got) > len(want) || !slices.Equal(got, want[:len(got)]) {
			t.Fatalf("findIDs(%s) = %q, want a start of %q", raw[:cut], got, want)
		}
	})
}

// drawLine draws a line from a client: a message, or a batch of messages
// and other values, and the keys of the ids findIDs must find in it.
func drawLine(t *rapid.T) ([]byte, []string) {
	idOf := func(raw []byte) []string {
		var w struct{ ID json.RawMessage }
		if _ = json.Unmarshal(raw, &w); w.ID == nil {
			return nil
		}
		return []string{idKey(w.ID)}
	}
	raw, _ := drawMessage(t)
	if !rapid.Bool().Draw(t, "batch") {
		return raw, idOf(raw)
	}
	var elements []string
	var want []string
	for range rapid.IntRange(0, 3).Draw(t, "elements") {
		if rapid.Bool().Draw(t, "a message") {
			raw, _ := drawMessage(t)
			elements, want = append(elements, string(raw)), append(want, idOf(raw)...)
			continue
		}
		elements = append(elements, rapid.SampledFrom([]string{`5`, `"id"`, `[{"id": 1}, [2]]`, `null`}).Draw(t, "other"))
	}
	return []byte("[" + strings.Join(elements, ", ") + "]"), want
}

// keys are the keys (idKey) of ids.
func keys(ids []json.RawMessage) []string {
	var k []string
	for _, id := range ids {
		k = append(k, idKey(id))
	}
	return k
}

// ascii makes any text printable ASCII, of maxText bytes at most, and
// keeps printable ASCII as it is.
func TestASCII(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := rapid.OneOf(rapid.String(), rapid.StringN(maxText-2, maxText+2, -1)).Draw(t, "s")
		if got := ascii(s); got != wantASCII(s) {
			t.Fatalf("ascii(%q) = %q", s, got)
		}
	})
}

// wantASCII is the first maxText bytes of s, each byte outside ' ' to '~'
// replaced by ?.
func wantASCII(s string) string {
	var b strings.Builder
	for i := 0; i < len(s) && i < maxText; i++ {
		if s[i] >= ' ' && s[i] <= '~' {
			b.WriteByte(s[i])
		} else {
			b.WriteByte('?')
		}
	}
	return b.String()
}

// The real server, the SDK's stateless handler as karukan's endpoint is,
// never finds the headers of a message of 2026-07-28 at odds with its body
// (-32020), for any method, and any name its client keeps to the header-safe
// characters.
func TestTheServerTakesTheHeaders(t *testing.T) {
	server := sdk.NewServer(&sdk.Implementation{Name: "stub", Version: "1"}, nil)
	sdk.AddTool(server, &sdk.Tool{Name: "echo"}, func(context.Context, *sdk.CallToolRequest, struct{}) (*sdk.CallToolResult, any, error) {
		return &sdk.CallToolResult{}, nil, nil
	})
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{Stateless: true})
	rapid.Check(t, func(t *rapid.T) {
		method := rapid.SampledFrom(methods[1:len(methods)-1]).Draw(t, "method")
		name := rapid.OneOf(rapid.Just("echo"), rapid.StringMatching(`[A-Za-z0-9_./:-]{1,30}`)).Draw(t, "name")
		members := map[string]any{"jsonrpc": "2.0", "method": method, "params": map[string]any{
			"name": name, "uri": name, "arguments": map[string]any{},
			"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": modern, "io.modelcontextprotocol/clientCapabilities": map[string]any{}},
		}}
		if !strings.HasPrefix(method, "notifications/") {
			members["id"] = 1
		}
		raw := encode(t, members)
		m, err := parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(raw))
		r.Header = header(m, modern)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if strings.Contains(w.Body.String(), "-32020") {
			t.Fatalf("%s: %d %s", raw, w.Code, w.Body)
		}
	})
}
