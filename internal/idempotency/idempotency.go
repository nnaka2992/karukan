// Package idempotency is the request side of karukan's idempotency keys:
// the Idempotency-Key header (any string the client chooses, within
// ParseKey's rule), and the digest that tells a retry of a request from
// other content under the same key. internal/call runs the lookup and the
// storing.
package idempotency

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/nnaka2992/karukan/internal/problem"
)

// MaxKeyLength is the most characters a key has.
const MaxKeyLength = 255

// ParseKey reads the Idempotency-Key header's value. The key is the value
// without the spaces and tabs around it, which HTTP drops: 1 to
// MaxKeyLength characters, each from 0x20 to 0x7E. Without a key, it is a
// 400 KEY_MISSING; a key that breaks the rule is a 400 KEY_INVALID.
func ParseKey(header string) (string, error) {
	key := strings.Trim(header, " \t")
	if key == "" {
		return "", problem.Key("KEY_MISSING", "every write needs an Idempotency-Key header")
	}
	if len(key) > MaxKeyLength || strings.IndexFunc(key, unprintable) >= 0 {
		return "", problem.Key("KEY_INVALID", "the idempotency key must be 1 to 255 characters from 0x20 to 0x7E")
	}
	return key, nil
}

// unprintable says whether r is outside 0x20 to 0x7E. A byte that is not
// UTF-8 is utf8.RuneError, outside too.
func unprintable(r rune) bool {
	return r < 0x20 || r > 0x7e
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
