package relay

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// answering is a relay to a server that answers every request with answer.
func answering(t *testing.T, answer http.HandlerFunc) *conn {
	t.Helper()
	server := httptest.NewServer(answer)
	t.Cleanup(server.Close)
	return start(t, Config{URL: server.URL + "/mcp"})
}

// with is a server's answer: status, Content-Type and body.
func with(status int, media, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if media != "" {
			w.Header().Set("Content-Type", media)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// readLine reads the relay's next line of stdout as it is.
func (c *conn) readLine(t *testing.T) string {
	t.Helper()
	got := make(chan string, 1)
	go func() {
		line, _ := c.lines.ReadString('\n')
		got <- line
	}()
	select {
	case line := <-got:
		return line
	case <-time.After(10 * time.Second):
		t.Fatal("the relay wrote nothing for 10 seconds")
		return ""
	}
}

// An answer in JSON is relayed as one line, its numbers exact; an answer as
// an event stream, each message in it, up to the answer: other events,
// comments and fields are left out, and the lines of an event's data are
// joined.
func TestAnswersAreRelayed(t *testing.T) {
	t.Parallel()
	pretty := "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 1,\n  \"result\": {\"n\": 9007199254740993, \"f\": 1.0}\n}\n"
	c := answering(t, with(http.StatusOK, "application/json; charset=utf-8", pretty))
	c.send(t, toolsList)
	if got := c.readLine(t); got != `{"jsonrpc":"2.0","id":1,"result":{"n":9007199254740993,"f":1.0}}`+"\n" {
		t.Fatalf("relayed %q", got)
	}
	stream := ": a comment\n\nevent: ping\ndata: {}\n\nid: 7\nretry: 10\ndata: {\"jsonrpc\": \"2.0\", \"method\": \"notifications/progress\"}\n\n" +
		"event: message\ndata: {\"jsonrpc\": \"2.0\",\ndata:  \"id\": \"a\",\ndata: \"result\": {}}\n\nevent: message\ndata: {\"never\": \"sent\"}\n\n"
	c = answering(t, with(299, "text/event-stream", stream))
	c.send(t, `{"jsonrpc": "2.0", "id": "a", "method": "tools/list"}`)
	for _, want := range []string{`{"jsonrpc":"2.0","method":"notifications/progress"}`, `{"jsonrpc":"2.0","id":"a","result":{}}`} {
		if got := c.readLine(t); got != want+"\n" {
			t.Fatalf("relayed %q, want %q", got, want)
		}
	}
	// Nothing after the answer: the next line answers the next message.
	isError(t, c.ask(t, "{"), nil, codeParse, "the message is not JSON")
	// An answer as long as the most is relayed.
	most := `{"jsonrpc":"2.0","id":1,"result":{"x":"` + strings.Repeat("x", maxAnswer-len(`{"jsonrpc":"2.0","id":1,"result":{"x":""}}`)) + `"}}`
	c = answering(t, with(http.StatusOK, "application/json", most))
	c.send(t, toolsList)
	if got := c.readLine(t); got != most+"\n" {
		t.Fatalf("relayed %d bytes", len(got))
	}
	// So is an event whose data, its lines together, are as long as the most.
	head := `{"jsonrpc":"2.0","id":1,"result":{"x":"` + strings.Repeat("x", maxAnswer-len(`{"jsonrpc":"2.0","id":1,"result":{"x":""`)-len("\n}}")) + `"`
	c = answering(t, with(http.StatusOK, "text/event-stream", "data: "+head+"\ndata: }}\n\n"))
	c.send(t, toolsList)
	if got := c.readLine(t); got != head+"}}\n" {
		t.Fatalf("relayed %d bytes", len(got))
	}
	c = answering(t, with(http.StatusOK, "text/event-stream", "data: {\"jsonrpc\": \"2.0\", \"id\": 2, \"result\": {}}\n\ndata: {}"))
	c.send(t, toolsList)
	if got := c.readLine(t); got != `{"jsonrpc":"2.0","id":2,"result":{}}`+"\n" {
		t.Fatalf("relayed %q", got)
	}
	isError(t, c.read(t), 1.0, codeNoAnswer, "the server's event stream ended before its answer")
}

// An answer that is not one gets the request an error that says why, and
// so does a refusal that is not an answer in JSON-RPC to the request; one
// that is, is relayed.
func TestAnswersThatAreNotOne(t *testing.T) {
	t.Parallel()
	notJSON, notRPC := "the server's answer is not JSON", "the server's answer is not a JSON-RPC message"
	for _, c := range []struct {
		answer http.HandlerFunc
		want   string
	}{
		{with(http.StatusOK, "application/json", "{"), notJSON},
		{with(http.StatusOK, "application/json", strings.Repeat(" ", maxAnswer+1)), "the server's answer has more than 16777216 bytes"},
		{with(http.StatusOK, "text/event-stream", "data: {\n\n"), notJSON},
		// Its lines are joined by \n: 1 and 2, not 12.
		{with(http.StatusOK, "text/event-stream", "data: 1\ndata: 2\n\n"), notJSON},
		{with(http.StatusMultipleChoices, "text/event-stream", "data: {\"jsonrpc\": \"2.0\", \"id\": 1, \"result\": {}}\n\n"),
			"HTTP 300 Multiple Choices: data: {\"jsonrpc\": \"2.0\", \"id\": 1, \"result\": {}}"},
		{with(http.StatusBadGateway, "text/plain", strings.Repeat(" ", maxAnswer+1)), "the server's answer has more than 16777216 bytes"},
		{with(http.StatusOK, "text/event-stream", "data: "+strings.Repeat("x", maxAnswer+1)+"\n\n"), "the server sent an event of more than 16777216 bytes"},
		{with(http.StatusOK, "text/event-stream", "data: "+strings.Repeat("x", maxAnswer+10)+"\n\n"), "the server sent an event of more than 16777216 bytes"},
		// The most is for the event's data, its lines together.
		{with(http.StatusOK, "text/event-stream", "data: "+strings.Repeat("x", maxAnswer/2)+"\ndata: "+strings.Repeat("x", maxAnswer/2)+"\n\n"),
			"the server sent an event of more than 16777216 bytes"},
		// Nothing but JSON-RPC messages reaches the client.
		{with(http.StatusOK, "application/json", `"hello"`), notRPC},
		{with(http.StatusOK, "application/json", `{"id": 1, "result": {}}`), notRPC},
		{with(http.StatusOK, "application/json", `{"jsonrpc": "1.0", "id": 1, "result": {}}`), notRPC},
		{with(http.StatusOK, "application/json", `[]`), notRPC},
		{with(http.StatusOK, "application/json", `[{"jsonrpc": "2.0", "id": 1, "result": {}}, 5]`), notRPC},
		{with(http.StatusOK, "text/event-stream", "data: 5\n\n"), notRPC},
		{with(http.StatusOK, "text/plain", "ok"), "HTTP 200 OK, with neither JSON nor an event stream"},
		{with(http.StatusAccepted, "", ""), "HTTP 202 Accepted, with neither JSON nor an event stream"},
		{with(http.StatusBadGateway, "", ""), "HTTP 502 Bad Gateway"},
		{with(http.StatusBadRequest, "application/json", `{"jsonrpc": "2.0", "id": null, "error": {"code": -32700, "message": "parse error"}}`),
			`HTTP 400 Bad Request: {"jsonrpc": "2.0", "id": null, "error": {"code": -32700, "message": "parse error"}}`},
		{with(http.StatusInternalServerError, "text/plain", "café\nclosed"), "HTTP 500 Internal Server Error: caf???closed"},
		{with(http.StatusInternalServerError, "text/plain", strings.Repeat("x", 2*maxText)), "HTTP 500 Internal Server Error: " + strings.Repeat("x", maxText-len("HTTP 500 Internal Server Error: "))},
		{broken("200 OK", "text/event-stream", ": a comment\n"), "HTTP: unexpected EOF"},
		{broken("200 OK", "application/json", "{}"), "HTTP: unexpected EOF"},
		{broken("503 Service Unavailable", "text/plain", "down"), "HTTP: unexpected EOF"},
	} {
		c1 := answering(t, c.answer)
		isError(t, c1.ask(t, toolsList), 1.0, codeNoAnswer, c.want)
	}
	refused := `{"jsonrpc":"2.0","id":1,"error":{"code":-32020,"message":"header mismatch"}}`
	c := answering(t, with(http.StatusBadRequest, "application/json", refused))
	c.send(t, toolsList)
	if got := c.readLine(t); got != refused+"\n" {
		t.Fatalf("relayed %q", got)
	}
	other := `{"jsonrpc":"2.0","id":2,"result":{}}`
	c = answering(t, with(http.StatusOK, "application/json", other))
	c.send(t, toolsList)
	if got := c.readLine(t); got != other+"\n" {
		t.Fatalf("relayed %q", got)
	}
	isError(t, c.read(t), 1.0, codeNoAnswer, "the server's answer did not answer the request")
}

// broken is an answer whose body ends before the length it claims.
func broken(status, media, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			panic(err)
		}
		defer func() { _ = conn.Close() }()
		_, _ = fmt.Fprintf(rw, "HTTP/1.1 %s\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n%s", status, media, len(body)+10, body)
		_ = rw.Flush()
	}
}

// A notification the server takes (202) gets no answer, and one it does
// not is logged; nothing the client sends goes unanswered: a line that is
// not JSON gets an error, an empty one is skipped.
func TestNotificationsAndLines(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()
		switch {
		case bytes.Contains(body, []byte(`"refused"`)):
			http.Error(w, "no", http.StatusBadRequest)
		case bytes.Contains(body, []byte(`"id"`)):
			with(http.StatusOK, "application/json", `{"jsonrpc": "2.0", "id": 1, "result": {}}`)(w, r)
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	t.Cleanup(server.Close)
	c := start(t, Config{URL: server.URL + "/mcp"})
	c.send(t, `{"jsonrpc": "2.0", "method": "notifications/initialized"}`)
	c.send(t, `{"jsonrpc": "2.0", "method": "refused"}`)
	c.send(t, " \t\r")
	isError(t, c.ask(t, `{"jsonrpc": "2.0", "id": 1,`), nil, codeParse, "the message is not JSON")
	if got := c.ask(t, toolsList+"\r"); got["result"] == nil {
		t.Fatalf("%v", got)
	}
	waitFor(t, func() bool { return len(bodies) == 3 }, &mu)
	waitFor(t, func() bool {
		return strings.Contains(c.log.String(), `msg="karukan did not answer a message" method=refused error="HTTP 400 Bad Request: no"`)
	}, &sync.Mutex{})
	if slices.Sort(bodies); bodies[0] != toolsList {
		t.Fatalf("sent %q", bodies)
	}
}

// A message longer than the endpoint takes is not sent: it gets an error
// when its id can be found, wherever it is; else it is logged.
func TestATooLongMessage(t *testing.T) {
	t.Parallel()
	var sent atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { sent.Store(true) }))
	t.Cleanup(server.Close)
	c := start(t, Config{URL: server.URL + "/mcp"})
	long := strings.Repeat("x", maxMessage)
	want := "the message is too long: it has more than 1114112 bytes, the most karukan takes"
	isError(t, c.ask(t, `{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": {"name": "x", "arguments": {"x": "`+long+`"}}}`), 7.0, codeTooLong, want)
	isError(t, c.ask(t, `{"method": "tools/call", "params": {"arguments": {"id": 1, "x": ["`+long+`", {}]}}, "jsonrpc": "2.0", "id": "last"}`), "last", codeTooLong, want)
	// A batch: each request it holds; one that holds none, or a message
	// without an id, with the id null.
	c.send(t, `[{"jsonrpc": "2.0", "id": 10, "method": "ping"}, {"jsonrpc": "2.0", "method": "notifications/x"}, 5, [{"id": 0}], `+
		`{"jsonrpc": "2.0", "method": "tools/call", "params": {"x": "`+long+`"}, "id": "eleven"}]`)
	isError(t, c.read(t), 10.0, codeTooLong, want)
	isError(t, c.read(t), "eleven", codeTooLong, want)
	isError(t, c.ask(t, `{"jsonrpc": "2.0", "method": "notifications/x", "params": {"x": "`+long+`"}}`), nil, codeTooLong, want)
	isError(t, c.ask(t, `["`+long+`"]`), nil, codeTooLong, want)
	// One byte more than the most is too long; the most is sent.
	most := func(id string, more int) string {
		prefix, suffix := `{"jsonrpc": "2.0", "id": `+id+`, "method": "tools/list", "params": {"x": "`, `"}}`
		return prefix + long[:maxMessage-len(prefix)-len(suffix)+more] + suffix + "\r"
	}
	isError(t, c.ask(t, most("8", 1)), 8.0, codeTooLong, want)
	if sent.Load() {
		t.Fatal("a message too long was sent")
	}
	isError(t, c.ask(t, most("9", 0)), 9.0, codeNoAnswer, "HTTP 200 OK, with neither JSON nor an event stream")
	if !sent.Load() || strings.Count(c.log.String(), "a message from the client is too long to send") != 6 {
		t.Fatalf("sent %v, logged %s", sent.Load(), c.log)
	}
}

// input reads lines ended by \n or \r\n, the last one ended or not.
func TestInputLines(t *testing.T) {
	in := input{bufio.NewReader(strings.NewReader("a\r\nb\n\n\rc\r\r\nd"))}
	var got []string
	var end error
	within(t, func() {
		for range 10 {
			line, id, err := in.next()
			if err != nil || id != nil {
				end = err
				return
			}
			got = append(got, string(line))
		}
	})
	if !slices.Equal(got, []string{"a", "b", "", "\rc\r", "d"}) || !errors.Is(end, io.EOF) {
		t.Fatalf("read %q, then %v", got, end)
	}
}

// within runs f, which must return within 10 seconds.
func within(t *testing.T, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("it did not return within 10 seconds")
	}
}

// An answer that spells the request's id otherwise answers it all the
// same: the request gets no second answer. The client escapes each
// character of the id, the server none.
func TestAnIDSpelledOtherwise(t *testing.T) {
	t.Parallel()
	answer := `{"jsonrpc":"2.0","id":"<é>","result":{}}`
	c := answering(t, with(http.StatusOK, "application/json", answer))
	escaped := strings.ReplaceAll(`"Ux003cUx00e9Ux003e"`, "Ux", `\`+"u")
	c.send(t, `{"jsonrpc": "2.0", "id": `+escaped+`, "method": "tools/list"}`)
	if got := c.readLine(t); got != answer+"\n" {
		t.Fatalf("relayed %q", got)
	}
	isError(t, c.ask(t, "{"), nil, codeParse, "the message is not JSON")
}
