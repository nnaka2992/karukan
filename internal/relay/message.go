package relay

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// message is what the relay needs of a message from the client to send
// it: the requests in it, each waiting for an answer; its method, and the
// name that the method acts on; the protocol version it carries; and, for
// notifications/cancelled, the request it cancels. A batch, of protocol
// versions before 2025-06-18, has only its requests.
type message struct {
	// ids are the ids of its requests, as the client wrote them.
	ids     []json.RawMessage
	method  string
	name    string
	version string
	// cancels is the key (idKey) of the request that
	// notifications/cancelled cancels; "" for any other message.
	cancels string
}

// wire is a JSON-RPC message as the relay reads it.
type wire struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Name      string          `json:"name"`
		URI       string          `json:"uri"`
		RequestID json.RawMessage `json:"requestId"`
		Meta      struct {
			Version string `json:"io.modelcontextprotocol/protocolVersion"`
		} `json:"_meta"`
	} `json:"params"`
}

// errNotJSON is a message from the client that is not JSON.
var errNotJSON = errors.New("the message is not JSON")

// parse reads a message from the client, a JSON value. A member of another
// type than the protocol's is left out: the server refuses the message.
func parse(raw []byte) (message, error) {
	if !json.Valid(raw) {
		return message{}, errNotJSON
	}
	if bytes.TrimSpace(raw)[0] == '[' {
		var batch []wire
		_ = json.Unmarshal(raw, &batch) // a member of another type stays empty
		var m message
		for _, w := range batch {
			m.ids = append(m.ids, w.requestIDs()...)
		}
		return m, nil
	}
	var w wire
	_ = json.Unmarshal(raw, &w) // a member of another type stays empty
	m := message{ids: w.requestIDs(), method: w.Method, version: w.Params.Meta.Version}
	switch w.Method {
	case "tools/call", "prompts/get":
		m.name = w.Params.Name
	case "resources/read":
		m.name = w.Params.URI
	case "notifications/cancelled":
		m.cancels = idKey(w.Params.RequestID)
	}
	return m, nil
}

// requestIDs is the id of w when w is a request: it has a method and an
// id. A notification has no id, and a response no method.
func (w wire) requestIDs() []json.RawMessage {
	if w.Method == "" || w.ID == nil {
		return nil
	}
	return []json.RawMessage{w.ID}
}

// idKey is raw, an id from a valid JSON value, spelled one way, to match
// a request with its response: the server may spell the id otherwise than
// the client did, such as a letter the client escaped (\u00e9) as itself,
// or 1.0 as 1. "" for none.
func idKey(raw json.RawMessage) string {
	if raw == nil {
		return ""
	}
	var v any
	_ = json.Unmarshal(raw, &v) // raw is valid JSON
	key, _ := json.Marshal(v)   // never fails: v was read from JSON
	return string(key)
}

// modern is the first protocol version whose requests name their method
// and what it acts on in headers (Mcp-Method, Mcp-Name).
const modern = "2026-07-28"

// header is the header of the POST that sends m at protocol version
// ("" when the message has none, as initialize has not): the media types,
// MCP-Protocol-Version, and from 2026-07-28 Mcp-Method and, for the three
// methods that act on a name, Mcp-Name. A batch has no method.
func header(m message, version string) http.Header {
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "application/json, text/event-stream")
	if version == "" {
		return h
	}
	h.Set("MCP-Protocol-Version", version)
	if version < modern || m.method == "" {
		return h
	}
	h.Set("Mcp-Method", m.method)
	switch m.method {
	case "tools/call", "prompts/get", "resources/read":
		h.Set("Mcp-Name", encodeName(m.name))
	}
	return h
}

// The sentinel around a header value encoded in Base64.
const (
	base64Prefix = "=?base64?"
	base64Suffix = "?="
)

// encodeName is name as a header's value: itself when it is safe there,
// else its bytes in Base64 inside the sentinel. Safe is printable ASCII,
// without a space or a tab at either end, and not already looking encoded.
func encodeName(name string) string {
	if safeInHeader(name) {
		return name
	}
	return base64Prefix + base64.StdEncoding.EncodeToString([]byte(name)) + base64Suffix
}

// safeInHeader says whether s can be a header's value as it is.
func safeInHeader(s string) bool {
	if strings.HasPrefix(s, base64Prefix) && strings.HasSuffix(s, base64Suffix) {
		return false
	}
	if strings.Trim(s, " \t") != s {
		return false
	}
	for i := range len(s) {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}
