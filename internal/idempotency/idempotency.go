// Package idempotency is the request side of karukan's idempotency keys:
// the Idempotency-Key header (a UUID version 7 the client makes), the window
// a new key's time must fall in, and the digest that tells a retry of a
// request from other content under the same key. internal/call runs the
// lookup and the storing.
package idempotency

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nnaka2992/karukan/internal/id"
	"github.com/nnaka2992/karukan/internal/problem"
)

// Window is how far a new key's time may be from the database's now(),
// either way.
const Window = 5 * time.Minute

// ParseKey reads the Idempotency-Key header's value: a 400 (KEY_MISSING,
// KEY_NOT_UUIDV7) when it is not a UUID version 7.
func ParseKey(header string) (pgtype.UUID, error) {
	if header == "" {
		return pgtype.UUID{}, problem.Key("KEY_MISSING", "every write needs an Idempotency-Key header")
	}
	key, ok := id.Parse(header)
	if !ok || !id.IsV7(key) {
		return pgtype.UUID{}, problem.Key("KEY_NOT_UUIDV7", "the idempotency key must be a UUID version 7")
	}
	return key, nil
}

// InWindow says whether key's time is within Window of now, either way.
func InWindow(key pgtype.UUID, now time.Time) bool {
	d := id.Time(key).Sub(now)
	return -Window <= d && d <= Window
}

// OutOfWindow is the 400 for a new key whose time is not InWindow.
func OutOfWindow() *problem.Problem {
	return problem.Key("KEY_OUT_OF_WINDOW", "a new idempotency key's time must be within 5 minutes of the server's")
}

// Parse reads the one JSON value raw holds, with nothing after it: objects
// as map[string]any, arrays as []any, numbers as json.Number (as they were
// written).
func Parse(raw []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("more after the JSON value")
	}
	return v, nil
}

// Canonical is the JSON value raw holds (Parse), written one way: object
// members sorted by name, no insignificant whitespace, numbers as they were
// written.
func Canonical(raw []byte) ([]byte, error) {
	v, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(v) // numbers, strings, and maps and slices of them: never fails
}

// Digest is what a key stores of its request: call names the endpoint and
// the records its path names (two requests to other records are other
// content), and body is the request's Canonical body.
func Digest(call string, body []byte) []byte {
	h := sha256.New()
	h.Write([]byte(call))
	h.Write([]byte{'\n'})
	h.Write(body)
	return h.Sum(nil)
}
