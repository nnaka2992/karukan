package config

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

// env is a lookup over a fixed set of variables.
func env(vars map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := vars[name]
		return value, ok
	}
}

func TestLoad(t *testing.T) {
	cfg, err := Load(env(map[string]string{"KARUKAN_DATABASE_URL": "postgres://db/karukan", "KARUKAN_PORT": "8080"}))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Config{DatabaseURL: "postgres://db/karukan", Port: 8080, MaxOperations: 100}); !reflect.DeepEqual(cfg, want) {
		t.Fatalf("Load = %+v, want %+v", cfg, want)
	}
	cfg, err = Load(env(map[string]string{"KARUKAN_DATABASE_URL": "postgres://db/karukan", "KARUKAN_PORT": "8080", "KARUKAN_MAX_OPERATIONS": "7"}))
	if err != nil || cfg.MaxOperations != 7 {
		t.Fatalf("Load = %+v, %v", cfg, err)
	}
	cfg, err = Load(env(map[string]string{"KARUKAN_DATABASE_URL": "postgres://db/karukan", "KARUKAN_PORT": "8080", "KARUKAN_ALLOWED_HOSTS": "karukan.example.com"}))
	if err != nil || !cfg.AllowedHosts.Allows("karukan.example.com") || cfg.AllowedHosts.Allows("evil.example") {
		t.Fatalf("Load = %+v, %v", cfg, err)
	}
}

// withBase is vars with a database and a port.
func withBase(vars map[string]string) map[string]string {
	out := map[string]string{"KARUKAN_DATABASE_URL": "postgres://db/karukan", "KARUKAN_PORT": "8443"}
	maps.Copy(out, vars)
	return out
}

// TLS is off unless the certificate and key are set together, and a client
// CA bundle needs them.
func TestLoadReadsTheTLSFiles(t *testing.T) {
	const pairOnly = "KARUKAN_TLS_CERT_FILE and KARUKAN_TLS_KEY_FILE go together: set both or neither"
	const caNeedsPair = "KARUKAN_TLS_CLIENT_CA_FILE needs KARUKAN_TLS_CERT_FILE and KARUKAN_TLS_KEY_FILE"
	for _, c := range []struct {
		vars             map[string]string
		cert, key, ca, e string
	}{
		{map[string]string{}, "", "", "", ""},
		{map[string]string{"KARUKAN_TLS_CERT_FILE": "", "KARUKAN_TLS_KEY_FILE": "", "KARUKAN_TLS_CLIENT_CA_FILE": ""}, "", "", "", ""},
		{map[string]string{"KARUKAN_TLS_CERT_FILE": "c", "KARUKAN_TLS_KEY_FILE": "k"}, "c", "k", "", ""},
		{map[string]string{"KARUKAN_TLS_CERT_FILE": "c", "KARUKAN_TLS_KEY_FILE": "k", "KARUKAN_TLS_CLIENT_CA_FILE": "a"}, "c", "k", "a", ""},
		{map[string]string{"KARUKAN_TLS_CERT_FILE": "c"}, "", "", "", pairOnly},
		{map[string]string{"KARUKAN_TLS_KEY_FILE": "k", "KARUKAN_TLS_CLIENT_CA_FILE": "a"}, "", "", "", pairOnly},
		{map[string]string{"KARUKAN_TLS_CERT_FILE": "c", "KARUKAN_TLS_KEY_FILE": ""}, "", "", "", pairOnly},
		{map[string]string{"KARUKAN_TLS_CLIENT_CA_FILE": "a"}, "", "", "", caNeedsPair},
	} {
		want := Config{DatabaseURL: "postgres://db/karukan", Port: 8443, MaxOperations: 100, TLSCertFile: c.cert, TLSKeyFile: c.key, TLSClientCAFile: c.ca}
		if c.e != "" {
			want = Config{}
		}
		cfg, err := Load(env(withBase(c.vars)))
		if !reflect.DeepEqual(cfg, want) || (err == nil) != (c.e == "") || (err != nil && err.Error() != c.e) {
			t.Errorf("Load(%v) = %+v, %v; want %+v, %q", c.vars, cfg, err, want, c.e)
		}
	}
}

func TestParseMaxOperationsBounds(t *testing.T) {
	if n, err := ParseMaxOperations("1"); err != nil || n != 1 {
		t.Fatalf("ParseMaxOperations(1) = %d, %v", n, err)
	}
	for _, raw := range []string{"0", "-1", "x"} {
		if _, err := ParseMaxOperations(raw); err == nil {
			t.Errorf("ParseMaxOperations(%q) succeeded", raw)
		}
	}
}

func TestLoadNamesWhatIsMissing(t *testing.T) {
	for _, c := range []struct {
		vars map[string]string
		want string
	}{
		{map[string]string{"KARUKAN_PORT": "8080"}, "KARUKAN_DATABASE_URL is not set"},
		{map[string]string{"KARUKAN_DATABASE_URL": "", "KARUKAN_PORT": "8080"}, "KARUKAN_DATABASE_URL is not set"},
		{map[string]string{"KARUKAN_DATABASE_URL": "postgres://db/karukan"}, "KARUKAN_PORT is not set"},
		{map[string]string{"KARUKAN_DATABASE_URL": "postgres://db/karukan", "KARUKAN_PORT": "http"}, `KARUKAN_PORT: "http" is not a port (1 to 65535)`},
		{map[string]string{"KARUKAN_DATABASE_URL": "postgres://db/karukan", "KARUKAN_PORT": "80", "KARUKAN_MAX_OPERATIONS": "0"},
			`KARUKAN_MAX_OPERATIONS: "0" is not an operation limit (1 or more)`},
		{map[string]string{"KARUKAN_DATABASE_URL": "postgres://db/karukan", "KARUKAN_PORT": "80", "KARUKAN_ALLOWED_HOSTS": "example.com:8080"},
			`KARUKAN_ALLOWED_HOSTS: "example.com:8080" is not a host name: write a name without a scheme or a port, or .example.com for a domain and the names under it`},
	} {
		_, err := Load(env(c.vars))
		if err == nil || err.Error() != c.want {
			t.Errorf("Load(%v) = %v, want %q", c.vars, err, c.want)
		}
	}
}

func TestParsePortBounds(t *testing.T) {
	for raw, want := range map[string]int{"1": 1, "65535": 65535} {
		if port, err := ParsePort(raw); err != nil || port != want {
			t.Errorf("ParsePort(%q) = %d, %v; want %d", raw, port, err, want)
		}
	}
	for _, raw := range []string{"0", "65536", "-1", "", "80a"} {
		if _, err := ParsePort(raw); err == nil {
			t.Errorf("ParsePort(%q) succeeded", raw)
		}
	}
}

// Over HTTP, the handler refuses a Host that is not allowed; over HTTPS, it
// answers any.
func TestTheHostIsCheckedOverHTTPOnly(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	for _, c := range []struct {
		cfg  Config
		want int
	}{
		{Config{}, http.StatusForbidden},
		{Config{TLSCertFile: "c", TLSKeyFile: "k"}, http.StatusTeapot},
	} {
		r := httptest.NewRequest(http.MethodGet, "/wip", nil)
		r.Host = "evil.example:8080"
		w := httptest.NewRecorder()
		c.cfg.Handler(ok).ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%+v: %d, want %d", c.cfg, w.Code, c.want)
		}
	}
}
