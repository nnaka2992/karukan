package hosts

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseReadsNamesAndDomains(t *testing.T) {
	a, err := Parse(" Karukan.Example.com , .svc.cluster.local,api_1")
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{
		"karukan.example.com":              true,
		"KARUKAN.example.COM:8080":         true,
		"karukan.example.com.":             true,
		"karukan.example.com.:8080":        true,
		"api_1":                            true,
		"svc.cluster.local":                true,
		"karukan.app.svc.cluster.local:80": true,
		"example.com":                      false,
		"other.example.com":                false,
		"evilsvc.cluster.local":            false,
		"karukan.example.com.evil.example": false,
		":8080":                            false,
	} {
		if got := a.Allows(host); got != want {
			t.Errorf("Allows(%q) = %v, want %v", host, got, want)
		}
	}
	for _, raw := range []string{"", "  "} {
		if a, err := Parse(raw); err != nil || a.Allows("example.com") {
			t.Errorf("Parse(%q) = %+v, %v; want no name", raw, a, err)
		}
	}
}

func TestParseRefusesWhatIsNotAName(t *testing.T) {
	for _, raw := range []string{"a,", ",a", "a,,b", ".", "..a", "a..b", "a.", "example.com:8080", "http://example.com", "*.example.com", "[::1]", "ex ample.com", "é.example"} {
		if _, err := Parse(raw); err == nil || !strings.Contains(err.Error(), "is not a host name") {
			t.Errorf("Parse(%q): %v", raw, err)
		}
	}
}

func TestAnAddressAndLocalhostAreAlwaysAllowed(t *testing.T) {
	var none Allowed
	for _, host := range []string{"", "127.0.0.1", "10.1.2.3:8080", "[::1]", "[::1]:8080", "::1", "[fe80::1%25eth0]:80", "localhost", "LOCALHOST:8080", "localhost.", "app.localhost:3000"} {
		if !none.Allows(host) {
			t.Errorf("Allows(%q) = false", host)
		}
	}
	for _, host := range []string{"localhost.example", "notlocalhost", "127.0.0.1.nip.io:8080"} {
		if none.Allows(host) {
			t.Errorf("Allows(%q) = true", host)
		}
	}
}

func TestTheHandlerRefusesAHostItDoesNotAllow(t *testing.T) {
	a, _ := Parse("karukan.example.com")
	reached := false
	h := a.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusTeapot)
	}))
	for host, want := range map[string]int{"karukan.example.com": http.StatusTeapot, "127.0.0.1:8080": http.StatusTeapot, "evil.example:8080": http.StatusForbidden} {
		r := httptest.NewRequest(http.MethodGet, "/wip", nil)
		r.Host = host
		w := httptest.NewRecorder()
		reached = false
		h.ServeHTTP(w, r)
		// A refused request never reaches the API.
		if w.Code != want || reached != (want != http.StatusForbidden) {
			t.Errorf("Host %s: %d, reached %v; want %d", host, w.Code, reached, want)
		}
		if want == http.StatusForbidden && !strings.Contains(w.Body.String(), "KARUKAN_ALLOWED_HOSTS") {
			t.Errorf("Host %s: %q", host, w.Body.String())
		}
	}
}
