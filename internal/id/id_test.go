package id

import (
	"testing"
	"time"
)

func TestParseReadsTheTextForm(t *testing.T) {
	u, ok := Parse("0193A1B2-c3d4-7e5f-8a9b-0c1d2e3f4a5b")
	if !ok || !u.Valid || u.String() != "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b" {
		t.Fatalf("Parse = %v, %v", u, ok)
	}
}

func TestParseRefusesWhatIsNoUUID(t *testing.T) {
	for _, s := range []string{
		"",
		"0193a1b2c3d47e5f8a9b0c1d2e3f4a5b",       // no hyphens
		"0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5",    // too short
		"0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5bb",  // too long
		"0193a1b2c-3d4-7e5f-8a9b-0c1d2e3f4a5b",   // hyphen moved
		"0193a1b2-c3d47-e5f-8a9b-0c1d2e3f4a5b",   // hyphen moved
		"0193a1b2-c3d4-7e5f8-a9b-0c1d2e3f4a5b",   // hyphen moved
		"0193a1b2-c3d4-7e5f-8a9b0-c1d2e3f4a5b",   // hyphen moved
		"0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5g",   // not hexadecimal
		"{193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b",   // not hexadecimal
		"urn:uuid:0193a1b2-c3d4-7e5f-8a9b-0c1d2", // another form
	} {
		if u, ok := Parse(s); ok || u.Valid {
			t.Errorf("Parse(%q) = %v", s, u)
		}
	}
}

func TestIsV7ReadsTheVersionAndTheVariant(t *testing.T) {
	for s, want := range map[string]bool{
		"0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b": true,
		"0193a1b2-c3d4-7e5f-bfff-0c1d2e3f4a5b": true,
		"0193a1b2-c3d4-4e5f-8a9b-0c1d2e3f4a5b": false, // version 4
		"0193a1b2-c3d4-8e5f-8a9b-0c1d2e3f4a5b": false, // version 8
		"0193a1b2-c3d4-6e5f-8a9b-0c1d2e3f4a5b": false, // version 6
		"0193a1b2-c3d4-7e5f-7a9b-0c1d2e3f4a5b": false, // variant 0
		"0193a1b2-c3d4-7e5f-ca9b-0c1d2e3f4a5b": false, // variant 110
	} {
		u, _ := Parse(s)
		if IsV7(u) != want {
			t.Errorf("IsV7(%s) = %v", s, !want)
		}
	}
}

func TestTimeIsTheFirst48Bits(t *testing.T) {
	u, _ := Parse("0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b")
	if got, want := Time(u), time.UnixMilli(0x0193a1b2c3d4); !got.Equal(want) {
		t.Fatalf("Time = %v, want %v", got, want)
	}
	u, _ = Parse("ffffffff-ffff-7e5f-8a9b-0c1d2e3f4a5b")
	if got, want := Time(u), time.UnixMilli(1<<48-1); !got.Equal(want) {
		t.Fatalf("Time = %v, want %v", got, want)
	}
}
