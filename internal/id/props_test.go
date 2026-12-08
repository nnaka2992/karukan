package id

import (
	"flag"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"pgregory.net/rapid"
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

var uuids = rapid.Custom(func(t *rapid.T) pgtype.UUID {
	u := pgtype.UUID{Valid: true}
	copy(u.Bytes[:], rapid.SliceOfN(rapid.Byte(), 16, 16).Draw(t, "bytes"))
	return u
})

// Every UUID reads back from its text, in either case.
func TestParseRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		want := uuids.Draw(t, "uuid")
		for _, s := range []string{want.String(), strings.ToUpper(want.String())} {
			if got, ok := Parse(s); !ok || got != want {
				t.Fatalf("Parse(%q) = %v, %v", s, got, ok)
			}
		}
	})
}

// A UUID is version 7 exactly when its version is 7 and its variant 10.
func TestIsV7IsTheVersionAndTheVariant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		u := uuids.Draw(t, "uuid")
		want := u.String()[14] == '7' && strings.ContainsRune("89ab", rune(u.String()[19]))
		if IsV7(u) != want {
			t.Fatalf("IsV7(%s) = %v", u, !want)
		}
	})
}

// A made key is version 7 and carries its time, to the millisecond, and its
// other bits differ from key to key.
func TestV7CarriesItsTime(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		at := time.UnixMilli(rapid.Int64Range(0, 1<<48-1).Draw(t, "ms")).Add(time.Duration(rapid.IntRange(0, 999_999).Draw(t, "ns")))
		u := V7(at)
		if !u.Valid || !IsV7(u) || !Time(u).Equal(at.Truncate(time.Millisecond)) {
			t.Fatalf("V7(%v) = %s, at %v", at, u, Time(u))
		}
		if other := V7(at); other == u {
			t.Fatalf("V7(%v) made %s twice", at, u)
		}
	})
}
