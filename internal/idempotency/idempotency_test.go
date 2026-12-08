package idempotency

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/nnaka2992/karukan/internal/problem"
)

func code(err error) string {
	if p, ok := errors.AsType[*problem.Problem](err); ok && p.Status == 400 && p.Type == "/problems/idempotency-key" {
		return p.Code
	}
	return ""
}

func TestParseKeyTakesAnyPrintableASCII(t *testing.T) {
	for header, want := range map[string]string{
		"0193A1B2-C3D4-7E5F-8A9B-0C1D2E3F4A5B": "0193A1B2-C3D4-7E5F-8A9B-0C1D2E3F4A5B", // kept as sent
		"0193a1b2-c3d4-4e5f-8a9b-0c1d2e3f4a5b": "0193a1b2-c3d4-4e5f-8a9b-0c1d2e3f4a5b", // a UUIDv4
		"k":                                    "k",
		"order 42: retry ~1":                   "order 42: retry ~1",
		" \t k1 \t ":                           "k1",
		"!" + strings.Repeat(" ", 253) + "~":   "!" + strings.Repeat(" ", 253) + "~",
		strings.Repeat("x", 255):               strings.Repeat("x", 255),
	} {
		if key, err := ParseKey(header); err != nil || key != want {
			t.Errorf("ParseKey(%q) = %q, %v; want %q", header, key, err, want)
		}
	}
}

func TestParseKeyRefuses(t *testing.T) {
	for header, want := range map[string]string{
		"":                       "KEY_MISSING",
		" \t ":                   "KEY_MISSING",
		strings.Repeat("x", 256): "KEY_INVALID",
		"a\x1fb":                 "KEY_INVALID",
		"a\x7fb":                 "KEY_INVALID",
		"a\x80b":                 "KEY_INVALID",
		"a\tb":                   "KEY_INVALID",
		"café":                   "KEY_INVALID",
		"a\x00":                  "KEY_INVALID",
		"\x7fk":                  "KEY_INVALID", // first
		"\x01":                   "KEY_INVALID",
		"\u00a0k":                "KEY_INVALID", // Unicode's space, not HTTP's
		"k\u00a0":                "KEY_INVALID",
		"\vk\r":                  "KEY_INVALID",
	} {
		if key, err := ParseKey(header); code(err) != want || key != "" {
			t.Errorf("ParseKey(%q) = %q, %v; want %s", header, key, err, want)
		}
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
