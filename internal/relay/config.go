package relay

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"

	"github.com/nnaka2992/karukan/internal/reload"
)

// Config is what the relay runs with.
type Config struct {
	// URL is karukan's MCP endpoint (KARUKAN_MCP_URL): its /mcp, or its
	// /mcp/readonly.
	URL string
	// CertFile and KeyFile are the client certificate and its key, for
	// mutual TLS (KARUKAN_MCP_CERT_FILE, KARUKAN_MCP_KEY_FILE): both, or
	// neither for no client certificate.
	CertFile, KeyFile string
	// CAFile is the CA bundle that signed the server's certificate
	// (KARUKAN_MCP_CA_FILE); "" for the system's roots.
	CAFile string
}

// Load reads the relay's settings through lookup (os.LookupEnv). A
// variable that is set but empty counts as not set, as when a client
// passes an optional setting that the user left empty. An error never
// quotes the URL's user information, which may be a password.
func Load(lookup func(string) (string, bool)) (Config, error) {
	var cfg Config
	cfg.URL, _ = lookup("KARUKAN_MCP_URL")
	if cfg.URL == "" {
		return Config{}, errors.New("KARUKAN_MCP_URL is not set")
	}
	u, err := url.Parse(cfg.URL)
	if err != nil {
		return Config{}, errors.New("KARUKAN_MCP_URL is not a URL")
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		shown := *u
		shown.User = nil
		return Config{}, fmt.Errorf("KARUKAN_MCP_URL: %q is not an http or https URL", shown.String())
	}
	cfg.CertFile, _ = lookup("KARUKAN_MCP_CERT_FILE")
	cfg.KeyFile, _ = lookup("KARUKAN_MCP_KEY_FILE")
	cfg.CAFile, _ = lookup("KARUKAN_MCP_CA_FILE")
	if (cfg.CertFile == "") != (cfg.KeyFile == "") {
		return Config{}, errors.New("KARUKAN_MCP_CERT_FILE and KARUKAN_MCP_KEY_FILE go together: set both or neither")
	}
	if u.Scheme == "http" && cfg.CertFile+cfg.CAFile != "" {
		return Config{}, errors.New("KARUKAN_MCP_CERT_FILE, KARUKAN_MCP_KEY_FILE and KARUKAN_MCP_CA_FILE need an https KARUKAN_MCP_URL")
	}
	return cfg, nil
}

// client is the HTTP client that posts to the endpoint: TLS 1.2 at least,
// the server's certificate checked against CAFile's bundle or the system's
// roots, and, when the server asks for one, the client certificate as its
// files are at that handshake (internal/reload), so a renewed certificate
// needs no restart. It fails when it cannot load the files; later, while
// changed certificate files cannot be loaded, it sends the last one loaded,
// and failed hears why.
func client(cfg Config, failed func(error)) (*http.Client, error) {
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("KARUKAN_MCP_CA_FILE: %w", err)
		}
		config.RootCAs = x509.NewCertPool()
		if !config.RootCAs.AppendCertsFromPEM(pem) {
			return nil, errors.New("KARUKAN_MCP_CA_FILE: the file holds no PEM certificate")
		}
	}
	if cfg.CertFile != "" {
		pair, err := reload.New(loadPair, failed, cfg.CertFile, cfg.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("KARUKAN_MCP_CERT_FILE and KARUKAN_MCP_KEY_FILE: %w", err)
		}
		config.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return pair.Value(), nil
		}
	}
	// The default transport's proxy from the environment, and timeouts for
	// connecting and for the handshake; no timeout for a whole request,
	// whose answer may be a stream. HTTP/1.1 only: in TLS 1.3 the server
	// refuses a client certificate after the client's handshake ended, and
	// HTTP/2 then fails the request without the server's alert ("client
	// conn could not be established"), where HTTP/1.1 gives it.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = config
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	return &http.Client{Transport: transport, CheckRedirect: refuseRedirects}, nil
}

// refuseRedirects keeps a redirect as the answer, which is then a refusal:
// to follow it would send the message again to another URL, or, for 301
// and 302, turn the POST into a GET.
func refuseRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// loadPair is the certificate of a certificate file's and a key file's
// contents.
func loadPair(contents [][]byte) (*tls.Certificate, error) {
	cert, err := tls.X509KeyPair(contents[0], contents[1])
	return &cert, err
}
