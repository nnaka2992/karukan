package config

import (
	"flag"
	"os"
	"strconv"
	"testing"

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

// Every port reads back as itself.
func TestParsePortRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		want := rapid.IntRange(1, 65535).Draw(t, "port")
		got, err := ParsePort(strconv.Itoa(want))
		if err != nil || got != want {
			t.Fatalf("ParsePort(%d) = %d, %v", want, got, err)
		}
	})
}

// A number outside 1 to 65535 is never a port.
func TestParsePortOutOfRange(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.OneOf(rapid.IntMax(0), rapid.IntMin(65536)).Draw(t, "n")
		if _, err := ParsePort(strconv.Itoa(n)); err == nil {
			t.Fatalf("ParsePort(%d) succeeded", n)
		}
	})
}

// Every limit of 1 or more reads back as itself; 0 and less never do.
func TestParseMaxOperationsRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.Int().Draw(t, "n")
		got, err := ParseMaxOperations(strconv.Itoa(n))
		if (n >= 1) != (err == nil) || (err == nil && got != n) {
			t.Fatalf("ParseMaxOperations(%d) = %d, %v", n, got, err)
		}
	})
}
