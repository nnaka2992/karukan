package relay

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
)

// answer is a message from the server, made one line, and the requests
// it answers.
type answer struct {
	line      []byte
	responses []response
}

// response is a response in an answer: the key (idKey) of the request it
// answers, and the protocol version of its result, which only
// initialize's result has.
type response struct {
	id, version string
}

// answerWire is a JSON-RPC message from the server as the relay reads it.
type answerWire struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Result  struct {
		ProtocolVersion string `json:"protocolVersion"`
	} `json:"result"`
}

// readAnswer reads a message from the server, or a batch of them. It fails
// when raw is not JSON, or is not JSON-RPC: an object of version 2.0, or
// an array of them. Nothing else reaches the client.
func readAnswer(raw []byte) (answer, error) {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return answer{}, errors.New("the server's answer is not JSON")
	}
	a := answer{line: b.Bytes()}
	var messages []answerWire
	if a.line[0] == '[' {
		_ = json.Unmarshal(a.line, &messages) // a member of another type stays empty
	} else {
		messages = make([]answerWire, 1)
		_ = json.Unmarshal(a.line, &messages[0]) // a member of another type stays empty
	}
	if !jsonRPC(messages) {
		return answer{}, errors.New("the server's answer is not a JSON-RPC message")
	}
	for _, w := range messages {
		// A request or a notification has a method; a response, none.
		if w.Method == "" && w.ID != nil {
			a.responses = append(a.responses, response{idKey(w.ID), w.Result.ProtocolVersion})
		}
	}
	return a, nil
}

// jsonRPC says whether messages are messages of JSON-RPC 2.0, one at least.
// One that was not an object is empty, without its version.
func jsonRPC(messages []answerWire) bool {
	for _, w := range messages {
		if w.JSONRPC != "2.0" {
			return false
		}
	}
	return len(messages) > 0
}

// answers says whether a answers a request in waiting.
func (a answer) answers(waiting map[string]bool) bool {
	for _, r := range a.responses {
		if waiting[r.id] {
			return true
		}
	}
	return false
}

// relayAnswer hands each message of the server's answer to deliver, and
// strikes the requests it answers from waiting. It fails, saying what
// failed, when the answer is not one. A success (2xx) holds messages as
// JSON or as an event stream; a notification's may hold none (202).
func relayAnswer(res *http.Response, waiting map[string]bool, deliver func(answer)) error {
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return relayRefusal(res, waiting, deliver)
	}
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if media == "text/event-stream" {
		return relayEvents(res.Body, waiting, deliver)
	}
	if media == "application/json" {
		return relayJSON(res.Body, waiting, deliver)
	}
	if len(waiting) > 0 {
		return fmt.Errorf("HTTP %s, with neither JSON nor an event stream", res.Status)
	}
	return nil
}

// relayRefusal relays an answer that is not a success when it answers a
// request in waiting, as the server's refusals in JSON-RPC do, and else
// fails with its status and body.
func relayRefusal(res *http.Response, waiting map[string]bool, deliver func(answer)) error {
	body, err := readBody(res.Body)
	if err != nil {
		return err
	}
	if a, err := readAnswer(body); err == nil && a.answers(waiting) {
		take(a, waiting, deliver)
		return nil
	}
	if body = bytes.TrimSpace(body); len(body) > 0 {
		return fmt.Errorf("HTTP %s: %s", res.Status, body)
	}
	return fmt.Errorf("HTTP %s", res.Status)
}

// relayJSON relays body, the server's answer in JSON.
func relayJSON(body io.Reader, waiting map[string]bool, deliver func(answer)) error {
	raw, err := readBody(body)
	if err != nil {
		return err
	}
	a, err := readAnswer(raw)
	if err != nil {
		return err
	}
	take(a, waiting, deliver)
	return nil
}

// readBody reads the body of an answer, of maxAnswer bytes at most.
func readBody(body io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(body, maxAnswer+1))
	if err != nil {
		return nil, errors.New(describe(err))
	}
	if len(raw) > maxAnswer {
		return nil, fmt.Errorf("the server's answer has more than %d bytes", maxAnswer)
	}
	return raw, nil
}

// relayEvents relays the messages of body, the server's answer as an event
// stream, until every request in waiting has its answer.
func relayEvents(body io.Reader, waiting map[string]bool, deliver func(answer)) error {
	events := newEvents(body)
	for len(waiting) > 0 {
		data, err := events.next()
		if err != nil {
			return streamError(err)
		}
		a, err := readAnswer(data)
		if err != nil {
			return err
		}
		take(a, waiting, deliver)
	}
	return nil
}

// streamError says what ended an event stream before its answer.
func streamError(err error) error {
	if errors.Is(err, io.EOF) {
		return errors.New("the server's event stream ended before its answer")
	}
	if errors.Is(err, bufio.ErrTooLong) {
		return fmt.Errorf("the server sent an event of more than %d bytes", maxAnswer)
	}
	return errors.New(describe(err))
}

// take strikes the requests that a answers from waiting, and hands a to
// deliver.
func take(a answer, waiting map[string]bool, deliver func(answer)) {
	for _, r := range a.responses {
		delete(waiting, r.id)
	}
	deliver(a)
}

// events reads the messages of an event stream.
type events struct{ s *bufio.Scanner }

func newEvents(r io.Reader) events {
	s := bufio.NewScanner(r)
	// A line of data as long as the most, with its field and its end.
	s.Buffer(make([]byte, 0, 64<<10), maxAnswer+len("data: \r\n"))
	return events{s}
}

// next is the data of the next event that holds a message: an event named
// message, or not named, with data. The data of its lines are joined by
// \n. It is io.EOF at the end of the stream, where an event not ended by
// an empty line is dropped.
func (e events) next() ([]byte, error) {
	var ev event
	for e.s.Scan() {
		if line := e.s.Bytes(); len(line) > 0 {
			// The event's data, its lines together, at most maxAnswer.
			if ev.add(line); len(ev.data) > maxAnswer {
				return nil, bufio.ErrTooLong
			}
			continue
		}
		if ev.isMessage() {
			return ev.data, nil
		}
		ev = event{}
	}
	if err := e.s.Err(); err != nil {
		return nil, err
	}
	return nil, io.EOF
}

// event is an event of a stream, as its lines are read.
type event struct {
	name    string
	data    []byte
	hasData bool
}

// add reads a line of the event: its name or a line of its data. Other
// fields, and comments, are left out.
func (ev *event) add(line []byte) {
	field, value, _ := bytes.Cut(line, []byte(":"))
	value = bytes.TrimPrefix(value, []byte(" "))
	switch string(field) {
	case "event":
		ev.name = string(value)
	case "data":
		if ev.hasData {
			ev.data = append(ev.data, '\n')
		}
		ev.data, ev.hasData = append(ev.data, value...), true
	}
}

// isMessage says whether the event holds a message.
func (ev event) isMessage() bool {
	return ev.hasData && (ev.name == "" || ev.name == "message")
}

// describe says what failed in an exchange that err ended: the server's
// certificate failed its check, the server refused the TLS handshake, the
// server could not be reached, or else the error, without the request's
// method and URL.
func describe(err error) string {
	var verification *tls.CertificateVerificationError
	if errors.As(err, &verification) {
		return "TLS: " + verification.Err.Error()
	}
	var op *net.OpError
	if errors.As(err, &op) {
		if op.Op == "remote error" {
			return "TLS: " + op.Error()
		}
		if op.Op == "dial" {
			return "cannot connect: " + op.Error()
		}
	}
	var u *url.Error
	if errors.As(err, &u) {
		return "HTTP: " + u.Err.Error()
	}
	return "HTTP: " + err.Error()
}

// ascii is s with each byte outside printable ASCII replaced by ?, cut to
// maxText bytes: the text of an error answer, from the server's or Go's
// errors, which may hold anything.
func ascii(s string) string {
	b := []byte(s[:min(len(s), maxText)])
	for i, c := range b {
		if c < 0x20 || c > 0x7e {
			b[i] = '?'
		}
	}
	return string(b)
}

// errorAnswer is a JSON-RPC error answer to the request id with code, and
// message made ASCII.
func errorAnswer(id json.RawMessage, code int, message string) []byte {
	type jsonError struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	raw, _ := json.Marshal(struct { // never fails: id is valid JSON
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   jsonError       `json:"error"`
	}{"2.0", id, jsonError{code, ascii(message)}})
	return raw
}
