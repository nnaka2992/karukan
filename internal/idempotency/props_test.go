package idempotency

import (
	"bytes"
	"encoding/json"
	"flag"
	"maps"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nnaka2992/karukan/internal/id"
)

// TestMain fixes rapid's seed, so the properties check the same cases on
// every run (CI must not flake); -rapid.seed or RAPID_SEED picks another.
func TestMain(m *testing.M) {
	flag.Parse()
	if os.Getenv("RAPID_SEED") == "" && flag.Lookup("rapid.seed").Value.String() == "0" {
		_ = flag.Set("rapid.seed", "1")
	}
	os.Exit(m.Run())
}

// A key carries a time within Window of now exactly when the window says so.
func TestInWindowIsTheDistance(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		now := time.UnixMicro(rapid.Int64Range(1e15, 4e15).Draw(t, "now"))
		offset := time.Duration(rapid.Int64Range(-int64(time.Hour), int64(time.Hour)).Draw(t, "offset"))
		key := id.V7(now.Add(offset))
		d := id.Time(key).Sub(now) // the key keeps milliseconds
		if got, want := InWindow(key, now), d >= -Window && d <= Window; got != want {
			t.Fatalf("InWindow(%v from now) = %v", d, got)
		}
	})
}

// Every key a client makes is read back; another UUID never is.
func TestParseKeyTakesUUIDv7Only(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		key := id.V7(time.UnixMilli(rapid.Int64Range(0, 1<<48-1).Draw(t, "ms")))
		if got, err := ParseKey(key.String()); err != nil || got != key {
			t.Fatalf("ParseKey(%s) = %v, %v", key, got, err)
		}
		other := key
		other.Bytes[6] = rapid.SampledFrom([]byte{0x10, 0x40, 0x60, 0x80, 0xf0}).Draw(t, "version") | other.Bytes[6]&0x0f
		if _, err := ParseKey(other.String()); code(err) != "KEY_NOT_UUIDV7" {
			t.Fatalf("ParseKey(%s) = %v", other, err)
		}
	})
}

// value is a JSON value, as encoding/json decodes one with UseNumber.
func value(depth int) *rapid.Generator[any] {
	leaves := []*rapid.Generator[any]{
		rapid.Just[any](nil),
		rapid.Map(rapid.Bool(), func(b bool) any { return b }),
		rapid.Map(rapid.SampledFrom([]string{"0", "-1", "12", "2.50", "1e3", "-0.0", "123456789012345678901234567890"}), func(s string) any { return json.Number(s) }),
		rapid.Map(rapid.String(), func(s string) any { return s }),
	}
	if depth == 0 {
		return rapid.OneOf(leaves...)
	}
	return rapid.OneOf(append(leaves,
		rapid.Map(rapid.SliceOfN(value(depth-1), 0, 4), func(s []any) any { return s }),
		rapid.Map(rapid.MapOfN(rapid.String(), value(depth-1), 0, 4), func(m map[string]any) any { return m }),
	)...)
}

// write writes v as JSON with whitespace and the order of object members
// drawn.
func write(t *rapid.T, buf *bytes.Buffer, v any) {
	space := func() { buf.WriteString(rapid.SampledFrom([]string{"", " ", "\n", "\t ", "\r\n"}).Draw(t, "space")) }
	space()
	switch v := v.(type) {
	case []any:
		writeArray(t, buf, v)
	case map[string]any:
		writeObject(t, buf, v)
	default:
		b, _ := json.Marshal(v)
		buf.Write(b)
	}
	space()
}

func writeArray(t *rapid.T, buf *bytes.Buffer, v []any) {
	buf.WriteByte('[')
	for i, e := range v {
		if i > 0 {
			buf.WriteByte(',')
		}
		write(t, buf, e)
	}
	buf.WriteByte(']')
}

func writeObject(t *rapid.T, buf *bytes.Buffer, v map[string]any) {
	names := rapid.Permutation(slices.Sorted(maps.Keys(v))).Draw(t, "order")
	buf.WriteByte('{')
	for i, name := range names {
		if i > 0 {
			buf.WriteByte(',')
		}
		write(t, buf, name)
		buf.WriteByte(':')
		write(t, buf, v[name])
	}
	buf.WriteByte('}')
}

// decode reads JSON as Canonical does.
func decode(t *rapid.T, raw []byte) any {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return v
}

// One value, written any way, has one canonical form; the form holds the
// same value, is written once more as itself, and has no whitespace outside
// strings.
func TestCanonicalIsOneFormPerValue(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		v := value(3).Draw(t, "value")
		var a, b bytes.Buffer
		write(t, &a, v)
		write(t, &b, v)
		ca, cb := canonical(t, a.Bytes()), canonical(t, b.Bytes())
		if !bytes.Equal(ca, cb) {
			t.Fatalf("Canonical(%s) = %s, Canonical(%s) = %s", a.Bytes(), ca, b.Bytes(), cb)
		}
		if again := canonical(t, ca); !bytes.Equal(again, ca) {
			t.Fatalf("Canonical(%s) = %s", ca, again)
		}
		if got := decode(t, ca); !reflect.DeepEqual(got, v) {
			t.Fatalf("Canonical(%s) = %s holds %#v", a.Bytes(), ca, got)
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, ca); err != nil || !bytes.Equal(compact.Bytes(), ca) {
			t.Fatalf("Canonical = %s, compacted %s", ca, compact.Bytes())
		}
	})
}

func canonical(t *rapid.T, raw []byte) []byte {
	c, err := Canonical(raw)
	if err != nil {
		t.Fatalf("Canonical(%s): %v", raw, err)
	}
	return c
}

// Anything after the value is refused.
func TestCanonicalRefusesMoreAfterTheValue(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var buf bytes.Buffer
		write(t, &buf, value(2).Draw(t, "value"))
		buf.WriteString(rapid.SampledFrom([]string{"0", "{}", "]", "}", ",", `"x"`, "null"}).Draw(t, "more"))
		if got, err := Canonical(buf.Bytes()); err == nil {
			t.Fatalf("Canonical(%s) = %s", buf.Bytes(), got)
		}
	})
}

// Two requests have one digest only when the call and the body are the
// same.
func TestDigestTellsCallsAndBodiesApart(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		calls := rapid.StringMatching(`POST /[a-z/-]{1,20}`)
		callA, callB := calls.Draw(t, "call a"), calls.Draw(t, "call b")
		bodyA, bodyB := rapid.String().Draw(t, "body a"), rapid.String().Draw(t, "body b")
		same := bytes.Equal(Digest(callA, []byte(bodyA)), Digest(callB, []byte(bodyB)))
		if same != (callA == callB && bodyA == bodyB) {
			t.Fatalf("Digest(%q, %q) and Digest(%q, %q): same %v", callA, bodyA, callB, bodyB, same)
		}
	})
}
