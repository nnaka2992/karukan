package relay

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// env is a lookup over a fixed set of variables.
func env(vars map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := vars[name]
		return value, ok
	}
}

// Load reads the endpoint's URL, http or https, and the TLS files: the
// client certificate and key together, and only for https.
func TestLoad(t *testing.T) {
	for _, c := range []struct {
		vars map[string]string
		want Config
	}{
		{map[string]string{"KARUKAN_MCP_URL": "http://localhost:8080/mcp"}, Config{URL: "http://localhost:8080/mcp"}},
		{map[string]string{"KARUKAN_MCP_URL": "https://karukan.example/mcp/readonly", "KARUKAN_MCP_CA_FILE": "ca"},
			Config{URL: "https://karukan.example/mcp/readonly", CAFile: "ca"}},
		{map[string]string{"KARUKAN_MCP_URL": "https://karukan.example:8443/mcp", "KARUKAN_MCP_CERT_FILE": "c", "KARUKAN_MCP_KEY_FILE": "k", "KARUKAN_MCP_CA_FILE": "ca"},
			Config{URL: "https://karukan.example:8443/mcp", CertFile: "c", KeyFile: "k", CAFile: "ca"}},
		// An empty variable is not set, as a client passes an optional
		// setting the user left empty.
		{map[string]string{"KARUKAN_MCP_URL": "https://karukan.example/mcp", "KARUKAN_MCP_CERT_FILE": "", "KARUKAN_MCP_KEY_FILE": "", "KARUKAN_MCP_CA_FILE": ""},
			Config{URL: "https://karukan.example/mcp"}},
		{map[string]string{"KARUKAN_MCP_URL": "http://localhost:8080/mcp", "KARUKAN_MCP_CERT_FILE": "", "KARUKAN_MCP_KEY_FILE": "", "KARUKAN_MCP_CA_FILE": ""},
			Config{URL: "http://localhost:8080/mcp"}},
		{map[string]string{"KARUKAN_MCP_URL": "https://karukan.example/mcp", "KARUKAN_MCP_CERT_FILE": "", "KARUKAN_MCP_KEY_FILE": "", "KARUKAN_MCP_CA_FILE": "ca"},
			Config{URL: "https://karukan.example/mcp", CAFile: "ca"}},
		{map[string]string{"KARUKAN_MCP_URL": "https://karukan.example/mcp", "KARUKAN_MCP_CERT_FILE": "c", "KARUKAN_MCP_KEY_FILE": "k", "KARUKAN_MCP_CA_FILE": ""},
			Config{URL: "https://karukan.example/mcp", CertFile: "c", KeyFile: "k"}},
	} {
		if got, err := Load(env(c.vars)); err != nil || got != c.want {
			t.Errorf("Load(%v) = %+v, %v; want %+v", c.vars, got, err, c.want)
		}
	}
}

// Load fails on a configuration that cannot work, naming the variable.
func TestLoadNamesWhatIsWrong(t *testing.T) {
	const pair = "KARUKAN_MCP_CERT_FILE and KARUKAN_MCP_KEY_FILE go together: set both or neither"
	const https = "KARUKAN_MCP_CERT_FILE, KARUKAN_MCP_KEY_FILE and KARUKAN_MCP_CA_FILE need an https KARUKAN_MCP_URL"
	for _, c := range []struct {
		vars map[string]string
		want string
	}{
		{map[string]string{}, "KARUKAN_MCP_URL is not set"},
		{map[string]string{"KARUKAN_MCP_URL": ""}, "KARUKAN_MCP_URL is not set"},
		{map[string]string{"KARUKAN_MCP_URL": "karukan.example/mcp"}, `KARUKAN_MCP_URL: "karukan.example/mcp" is not an http or https URL`},
		{map[string]string{"KARUKAN_MCP_URL": "ftp://karukan.example/mcp"}, `KARUKAN_MCP_URL: "ftp://karukan.example/mcp" is not an http or https URL`},
		{map[string]string{"KARUKAN_MCP_URL": "https:///mcp"}, `KARUKAN_MCP_URL: "https:///mcp" is not an http or https URL`},
		{map[string]string{"KARUKAN_MCP_URL": "https://karukan.example/%zz"}, "KARUKAN_MCP_URL is not a URL"},
		// The user information, which may be a password, is never shown.
		{map[string]string{"KARUKAN_MCP_URL": "https://user:secret@karukan.example/%zz"}, "KARUKAN_MCP_URL is not a URL"},
		{map[string]string{"KARUKAN_MCP_URL": "ftp://user:secret@karukan.example/mcp"}, `KARUKAN_MCP_URL: "ftp://karukan.example/mcp" is not an http or https URL`},
		{map[string]string{"KARUKAN_MCP_URL": "https://secret@/mcp"}, `KARUKAN_MCP_URL: "https:///mcp" is not an http or https URL`},
		{map[string]string{"KARUKAN_MCP_URL": "https://k/mcp", "KARUKAN_MCP_CERT_FILE": "c"}, pair},
		{map[string]string{"KARUKAN_MCP_URL": "https://k/mcp", "KARUKAN_MCP_CERT_FILE": "c", "KARUKAN_MCP_KEY_FILE": ""}, pair},
		{map[string]string{"KARUKAN_MCP_URL": "http://k/mcp", "KARUKAN_MCP_CERT_FILE": "", "KARUKAN_MCP_KEY_FILE": "", "KARUKAN_MCP_CA_FILE": "ca"}, https},
		{map[string]string{"KARUKAN_MCP_URL": "https://k/mcp", "KARUKAN_MCP_KEY_FILE": "k", "KARUKAN_MCP_CA_FILE": "ca"}, pair},
		{map[string]string{"KARUKAN_MCP_URL": "http://k/mcp", "KARUKAN_MCP_CERT_FILE": "c", "KARUKAN_MCP_KEY_FILE": "k"}, https},
		{map[string]string{"KARUKAN_MCP_URL": "http://k/mcp", "KARUKAN_MCP_CA_FILE": "ca"}, https},
	} {
		if got, err := Load(env(c.vars)); err == nil || err.Error() != c.want || got != (Config{}) || strings.Contains(err.Error(), "secret") {
			t.Errorf("Load(%v) = %+v, %v; want %q", c.vars, got, err, c.want)
		}
	}
}

// New fails when it cannot load the TLS files, naming their variables.
func TestNewNamesTheFilesItCannotLoad(t *testing.T) {
	clients := newCA(t, "clients")
	f := newFiles(t, clients.issue(t, 1, false, time.Now().Add(time.Hour)), clients)
	other := clients.issue(t, 2, false, time.Now().Add(time.Hour))
	missing := filepath.Join(f.dir, "missing")
	notPEM := writeFile(t, f.dir, "not.pem", []byte("not PEM"))
	otherKey := writeFile(t, f.dir, "other.key", other.key)
	for _, c := range []struct {
		cfg  Config
		want string
	}{
		{Config{CAFile: missing}, "KARUKAN_MCP_CA_FILE: open " + missing + ": no such file or directory"},
		{Config{CAFile: notPEM}, "KARUKAN_MCP_CA_FILE: the file holds no PEM certificate"},
		{Config{CertFile: missing, KeyFile: f.key}, "KARUKAN_MCP_CERT_FILE and KARUKAN_MCP_KEY_FILE: open " + missing + ": no such file or directory"},
		{Config{CertFile: f.cert, KeyFile: otherKey}, "KARUKAN_MCP_CERT_FILE and KARUKAN_MCP_KEY_FILE: tls: private key does not match public key"},
	} {
		c.cfg.URL = "https://karukan.example/mcp"
		if r, err := New(c.cfg, slog.New(slog.DiscardHandler)); err == nil || err.Error() != c.want || r != nil {
			t.Errorf("New(%+v) = %v, %v; want %q", c.cfg, r, err, c.want)
		}
	}
	if _, err := os.Stat(missing); !strings.Contains(err.Error(), "no such file") {
		t.Fatal(err)
	}
}
