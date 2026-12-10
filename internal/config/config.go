// Package config reads karukan's settings from its environment.
package config

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/nnaka2992/karukan/internal/hosts"
)

// Config is what karukan runs with.
type Config struct {
	// DatabaseURL is the PostgreSQL the engine's records are in.
	DatabaseURL string
	// Port is where the HTTP API listens.
	Port int
	// MaxOperations is the most operations a project's changes may have.
	MaxOperations int
	// TLSCertFile and TLSKeyFile are the server's certificate and key: both,
	// to serve HTTPS, or neither, to serve HTTP. TLSClientCAFile is the CA
	// bundle that clients' certificates must be signed by, for mutual TLS;
	// it needs the other two.
	TLSCertFile, TLSKeyFile, TLSClientCAFile string
	// AllowedHosts are the names, besides IP addresses and localhost, that
	// a request's Host may name over HTTP. Over HTTPS, any.
	AllowedHosts hosts.Allowed
}

// DefaultMaxOperations is MaxOperations when KARUKAN_MAX_OPERATIONS is not
// set.
const DefaultMaxOperations = 100

// Load reads the settings through lookup (os.LookupEnv). A variable that is
// set but empty counts as not set.
func Load(lookup func(string) (string, bool)) (Config, error) {
	url, err := required(lookup, "KARUKAN_DATABASE_URL")
	if err != nil {
		return Config{}, err
	}
	raw, err := required(lookup, "KARUKAN_PORT")
	if err != nil {
		return Config{}, err
	}
	port, err := ParsePort(raw)
	if err != nil {
		return Config{}, fmt.Errorf("KARUKAN_PORT: %w", err)
	}
	maxOps := DefaultMaxOperations
	if raw, _ := lookup("KARUKAN_MAX_OPERATIONS"); raw != "" {
		if maxOps, err = ParseMaxOperations(raw); err != nil {
			return Config{}, fmt.Errorf("KARUKAN_MAX_OPERATIONS: %w", err)
		}
	}
	cfg := Config{DatabaseURL: url, Port: port, MaxOperations: maxOps}
	cfg.TLSCertFile, _ = lookup("KARUKAN_TLS_CERT_FILE")
	cfg.TLSKeyFile, _ = lookup("KARUKAN_TLS_KEY_FILE")
	cfg.TLSClientCAFile, _ = lookup("KARUKAN_TLS_CLIENT_CA_FILE")
	if err := checkTLS(cfg); err != nil {
		return Config{}, err
	}
	raw, _ = lookup("KARUKAN_ALLOWED_HOSTS")
	if cfg.AllowedHosts, err = hosts.Parse(raw); err != nil {
		return Config{}, fmt.Errorf("KARUKAN_ALLOWED_HOSTS: %w", err)
	}
	return cfg, nil
}

// Handler is next behind the Host check over HTTP. Over HTTPS, a name that
// DNS rebinding points at karukan fails the certificate (internal/hosts).
func (c Config) Handler(next http.Handler) http.Handler {
	if c.TLSCertFile != "" {
		return next
	}
	return c.AllowedHosts.Handler(next)
}

// checkTLS checks that the TLS files go together: the certificate and the
// key both or neither, and a client CA bundle only with them.
func checkTLS(cfg Config) error {
	if (cfg.TLSCertFile == "") != (cfg.TLSKeyFile == "") {
		return errors.New("KARUKAN_TLS_CERT_FILE and KARUKAN_TLS_KEY_FILE go together: set both or neither")
	}
	if cfg.TLSClientCAFile != "" && cfg.TLSCertFile == "" {
		return errors.New("KARUKAN_TLS_CLIENT_CA_FILE needs KARUKAN_TLS_CERT_FILE and KARUKAN_TLS_KEY_FILE")
	}
	return nil
}

// ParseMaxOperations reads an operation limit: 1 or more, in decimal.
func ParseMaxOperations(raw string) (int, error) {
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%q is not an operation limit (1 or more)", raw)
	}
	return n, nil
}

// required is the value of the variable name, or an error naming it.
func required(lookup func(string) (string, bool), name string) (string, error) {
	value, _ := lookup(name)
	if value == "" {
		return "", fmt.Errorf("%s is not set", name)
	}
	return value, nil
}

// ParsePort reads a TCP port, 1 to 65535, written in decimal.
func ParsePort(raw string) (int, error) {
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("%q is not a port (1 to 65535)", raw)
	}
	return port, nil
}
