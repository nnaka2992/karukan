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
// dropped: next fails with errTooLong, and gives the ids it found in the
// line (findIDs), so that its requests can be answered.
func (in input) next() ([]byte, []json.RawMessage, error) {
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
	ids := findIDs(io.MultiReader(bytes.NewReader(data), l))
	if _, err := io.Copy(io.Discard, l); err != nil {
		return nil, nil, err
	}
	return nil, ids, errTooLong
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

// findIDs are the ids of the message that r holds: the member "id" of an
// object, or of each object in an array (a batch), up to where r stops
// being JSON. It reads token by token, so it holds no more than the
// longest string or number of the message at once.
func findIDs(r io.Reader) []json.RawMessage {
	dec := json.NewDecoder(r)
	t, err := dec.Token()
	if err != nil {
		return nil
	}
	if t == json.Delim('{') {
		if id, _ := objectID(dec); id != nil {
			return []json.RawMessage{id}
		}
		return nil
	}
	var ids []json.RawMessage
	for t == json.Delim('[') && dec.More() {
		id, err := elementID(dec)
		if id != nil {
			ids = append(ids, id)
		}
		if err != nil {
			break
		}
	}
	return ids
}

// elementID reads the next element of an array from dec, and returns its
// member "id" when it is an object that has one.
func elementID(dec *json.Decoder) (json.RawMessage, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('{'):
		return objectID(dec)
	case json.Delim('['):
		return nil, skip(dec, 1)
	}
	return nil, nil
}

// objectID reads the rest of an object from dec, after its {, and returns
// its member "id", or nil, also when dec failed after it.
func objectID(dec *json.Decoder) (json.RawMessage, error) {
	var id json.RawMessage
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return id, err
		}
		if key == "id" && id == nil {
			err = dec.Decode(&id)
		} else {
			err = skip(dec, 0)
		}
		if err != nil {
			return id, err
		}
	}
	_, err := dec.Token() // its }
	return id, err
}

// skip reads the rest of a value from dec, token by token: depth is how
// many of its objects and arrays are open (0 before its first token).
func skip(dec *json.Decoder, depth int) error {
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
