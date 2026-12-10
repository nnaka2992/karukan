package hosts

import (
	"flag"
	"net/netip"
	"os"
	"slices"
	"strings"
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

// label draws a label of a host name: a few letters, so that draws meet.
func label() *rapid.Generator[string] {
	return rapid.StringOfN(rapid.RuneFrom([]rune("abc-_1")), 1, 3, -1)
}

// name draws a host name of one to three labels, none of them localhost.
func name() *rapid.Generator[string] {
	return rapid.Custom(func(t *rapid.T) string {
		return strings.Join(rapid.SliceOfN(label(), 1, 3).Draw(t, "labels"), ".")
	})
}

// asSent is name as a Host header may carry it: in any case, with a port
// or a final dot or neither.
func asSent(t *rapid.T, name string) string {
	if rapid.Bool().Draw(t, "upper") {
		name = strings.ToUpper(name)
	}
	switch rapid.IntRange(0, 2).Draw(t, "suffix") {
	case 1:
		name += "."
	case 2:
		name += ":8080"
	}
	return name
}

// A name is allowed when it is listed, or is a listed domain or under one,
// in any case, with a port or a final dot; any other name is refused.
func TestANameIsAllowedWhenListed(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		names := rapid.SliceOfN(name(), 0, 3).Draw(t, "names")
		domains := rapid.SliceOfN(name(), 0, 2).Draw(t, "domains")
		entries := append([]string{}, names...)
		for _, d := range domains {
			entries = append(entries, "."+d)
		}
		a, err := Parse(strings.Join(entries, ","))
		if err != nil {
			t.Fatal(err)
		}
		host := name().Draw(t, "host")
		want := listed(host, names, domains)
		if got := a.Allows(asSent(t, host)); got != want {
			t.Fatalf("Allows(%q) with %v = %v, want %v", host, entries, got, want)
		}
	})
}

// listed says whether host is one of names, or one of domains or a name
// under one.
func listed(host string, names, domains []string) bool {
	for _, d := range domains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return slices.Contains(names, host)
}

// An IP address is allowed whatever the list, with a port or without.
func TestAnyAddressIsAllowed(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a, _ := Parse(strings.Join(rapid.SliceOfN(name(), 0, 3).Draw(t, "names"), ","))
		raw := rapid.SliceOfN(rapid.Byte(), 4, 4).Draw(t, "v4")
		if rapid.Bool().Draw(t, "v6") {
			raw = rapid.SliceOfN(rapid.Byte(), 16, 16).Draw(t, "v6 bytes")
		}
		addr, _ := netip.AddrFromSlice(raw)
		host := addr.String()
		if addr.Is6() {
			host = "[" + host + "]"
		}
		if rapid.Bool().Draw(t, "port") {
			host += ":8080"
		}
		if !a.Allows(host) {
			t.Fatalf("Allows(%q) = false", host)
		}
	})
}
