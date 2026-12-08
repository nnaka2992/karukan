package relay

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// errTooLong is a line from the client longer than maxMessage.
var errTooLong = errors.New("the message is too long")

// input reads the client's messages: one per line.
type input struct{ r *bufio.Reader }

// next is the next line, without its end (\n or \r\n), or io.EOF once the
// input ended. A line longer than maxMessage is read to its end and
// dropped: next fails with errTooLong, and gives the id of the line's
// top-level object when it has one, so that the request can be answered.
func (in input) next() ([]byte, json.RawMessage, error) {
	l := &line{r: in.r}
	// The most, and a \r: a line within it was read to its end.
	data, err := io.ReadAll(io.LimitReader(l, maxMessage+2))
	if err != nil {
		return nil, nil, err
	}
	if len(data) == 0 && !l.ended {
		return nil, nil, io.EOF
	}
	if content := bytes.TrimSuffix(data, []byte("\r")); len(content) <= maxMessage {
		return content, nil, nil
	}
	id := findID(io.MultiReader(bytes.NewReader(data), l))
	if _, err := io.Copy(io.Discard, l); err != nil {
		return nil, nil, err
	}
	return nil, id, errTooLong
}

// line reads r up to the end of a line: it consumes the \n, but does not
// give it.
type line struct {
	r *bufio.Reader
	// ended is set once the \n was read.
	ended bool
}

func (l *line) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) && !l.ended {
		c, err := l.r.ReadByte()
		if err != nil {
			return n, err
		}
		if c == '\n' {
			l.ended = true
		} else {
			p[n] = c
			n++
		}
	}
	if n == 0 && l.ended {
		return 0, io.EOF
	}
	return n, nil
}

// findID is the value of the member "id" of the JSON object that r holds,
// at its top level, or nil. It reads token by token, so it holds no more
// than the longest string or number of the object at once.
func findID(r io.Reader) json.RawMessage {
	dec := json.NewDecoder(r)
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	for dec.More() {
		if id, done := member(dec); done {
			return id
		}
	}
	return nil
}

// member reads the next member of an object from dec: done, with its
// value, when it is "id"; done, with none, when dec failed; else not done.
func member(dec *json.Decoder) (json.RawMessage, bool) {
	key, err := dec.Token()
	if err != nil {
		return nil, true
	}
	if key != "id" {
		return nil, skip(dec) != nil
	}
	var id json.RawMessage
	if dec.Decode(&id) != nil {
		return nil, true
	}
	return id, true
}

// skip reads the next value of dec, token by token.
func skip(dec *json.Decoder) error {
	depth := 0
	for {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		switch t {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth == 0 {
			return nil
		}
	}
}
