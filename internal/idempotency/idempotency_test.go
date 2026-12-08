package idempotency

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/nnaka2992/karukan/internal/id"
	"github.com/nnaka2992/karukan/internal/problem"
)

func code(err error) string {
	if p, ok := errors.AsType[*problem.Problem](err); ok && p.Status == 400 && p.Type == "/problems/idempotency-key" {
		return p.Code
	}
	return ""
}

func TestParseKey(t *testing.T) {
	key, err := ParseKey("0193A1B2-C3D4-7E5F-8A9B-0C1D2E3F4A5B")
	if err != nil || key.String() != "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b" {
		t.Fatalf("ParseKey = %v, %v", key, err)
	}
	for header, want := range map[string]string{
		"":                                     "KEY_MISSING",
		"0193a1b2-c3d4-4e5f-8a9b-0c1d2e3f4a5b": "KEY_NOT_UUIDV7", // version 4
		"0193a1b2-c3d4-7e5f-ca9b-0c1d2e3f4a5b": "KEY_NOT_UUIDV7", // variant 110
		"not a key":                            "KEY_NOT_UUIDV7",
	} {
		if key, err := ParseKey(header); code(err) != want || key.Valid {
			t.Errorf("ParseKey(%q) = %v, %v; want %s", header, key, err, want)
		}
	}
}

func TestTheWindowIsFiveMinutesEitherWayInclusive(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for offset, want := range map[time.Duration]bool{
		0:                                 true,
		5 * time.Minute:                   true,
		-5 * time.Minute:                  true,
		5*time.Minute + time.Millisecond:  false,
		-5*time.Minute - time.Millisecond: false,
		time.Hour:                         false,
		-24 * time.Hour:                   false,
	} {
		if got := InWindow(id.V7(now.Add(offset)), now); got != want {
			t.Errorf("InWindow(now%+v) = %v", offset, got)
		}
	}
	if code(OutOfWindow()) != "KEY_OUT_OF_WINDOW" {
		t.Fatalf("OutOfWindow = %v", OutOfWindow())
	}
}

func TestCanonical(t *testing.T) {
	for raw, want := range map[string]string{
		` { "b" : [ 1 , 2.50 , {"z":null,"a":true} ] , "a" : "x" } `: `{"a":"x","b":[1,2.50,{"a":true,"z":null}]}`,
		`1e3`:           `1e3`,
		`"é"`:           `"é"`,
		"[]\n":          `[]`,
		`{"a":1,"a":2}`: `{"a":2}`,
	} {
		if got, err := Canonical([]byte(raw)); err != nil || string(got) != want {
			t.Errorf("Canonical(%s) = %s, %v; want %s", raw, got, err, want)
		}
	}
	for _, raw := range []string{``, ` `, `{`, `{"a":}`, `{} {}`, `{}]`, `1 2`, `nul`} {
		if got, err := Canonical([]byte(raw)); err == nil {
			t.Errorf("Canonical(%q) = %s", raw, got)
		}
	}
}

func TestDigestCoversTheCallAndTheBody(t *testing.T) {
	a := Digest("POST /workflows", []byte(`{}`))
	if len(a) != 32 || !bytes.Equal(a, Digest("POST /workflows", []byte(`{}`))) {
		t.Fatalf("Digest = %x", a)
	}
	for _, other := range [][]byte{
		Digest("POST /projects", []byte(`{}`)),
		Digest("POST /workflows", []byte(`{"documents":[]}`)),
		// The separator: the call and the body are not just joined.
		Digest("POST /workflows{", []byte(`}`)),
	} {
		if bytes.Equal(a, other) {
			t.Errorf("Digest collides: %x", other)
		}
	}
}
