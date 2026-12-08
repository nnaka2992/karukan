// Package certs serves TLS with a certificate and key read from files, and,
// for mutual TLS, takes only clients whose certificate a CA bundle from a
// file signed. Each file is read again when it changes, so a renewed
// certificate or bundle is used without a restart.
package certs

import (
	"crypto/tls"
	"crypto/x509"
	"errors"

	"github.com/nnaka2992/karukan/internal/reload"
)

// Files are the PEM files TLS is served with: the server's certificate and
// key (KARUKAN_TLS_CERT_FILE, KARUKAN_TLS_KEY_FILE), and the CA bundle that
// clients' certificates must be signed by (KARUKAN_TLS_CLIENT_CA_FILE; ""
// for none, and then clients need no certificate).
type Files struct {
	Cert, Key, ClientCA string
}

// Config is a server's TLS configuration, TLS 1.2 at least, with the files
// as they are at each handshake. With a client CA bundle, a client without
// a valid certificate that the bundle signed fails the handshake. Config
// fails when it cannot load the files. Later, while a changed file cannot be
// loaded, such as between a new certificate and its new key being written,
// it uses what it loaded last, and failed hears why.
func Config(f Files, failed func(error)) (*tls.Config, error) {
	pair, err := reload.New(loadPair, failed, f.Cert, f.Key)
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return pair.Value(), nil
		},
		// Set here, not only by net/http on its own copy, so that the copy
		// each handshake of mutual TLS gets offers HTTP/2 and HTTP/1.1 too.
		NextProtos: []string{"h2", "http/1.1"},
	}
	if f.ClientCA == "" {
		return cfg, nil
	}
	cas, err := reload.New(loadPool, failed, f.ClientCA)
	if err != nil {
		return nil, err
	}
	cfg.ClientAuth = tls.RequireAndVerifyClientCert
	// Each handshake gets the bundle as it is now.
	cfg.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		c := cfg.Clone()
		c.ClientCAs = cas.Value()
		return c, nil
	}
	return cfg, nil
}

// loadPair is the certificate of a certificate file's and a key file's
// contents.
func loadPair(contents [][]byte) (*tls.Certificate, error) {
	cert, err := tls.X509KeyPair(contents[0], contents[1])
	return &cert, err
}

// loadPool is the CA bundle of a file's contents: at least one certificate.
func loadPool(contents [][]byte) (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(contents[0]) {
		return nil, errors.New("the client CA file holds no PEM certificate")
	}
	return pool, nil
}
