package certs

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nnaka2992/karukan/internal/reload"
)

// ca is a certificate authority that issues certificates.
type ca struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func newCA(t *testing.T, name string) ca {
	t.Helper()
	key := newKey(t)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return ca{cert, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// pair is a certificate and its key, in PEM.
type pair struct{ cert, key []byte }

// issue issues a certificate with serial for a server (karukan.test) or a
// client, valid until notAfter.
func (c ca) issue(t *testing.T, serial int64, server bool, notAfter time.Time) pair {
	t.Helper()
	key := newKey(t)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "client"},
		NotBefore: time.Now().Add(-2 * time.Hour), NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	if server {
		template.Subject.CommonName, template.DNSNames = "karukan.test", []string{"karukan.test"}
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, c.cert, &key.PublicKey, c.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pair{pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})}
}

func (p pair) tls(t *testing.T) *tls.Certificate {
	t.Helper()
	c, err := tls.X509KeyPair(p.cert, p.key)
	if err != nil {
		t.Fatal(err)
	}
	return &c
}

// files are the server's files in a new directory.
type files struct {
	Files
	at time.Time
}

func newFiles(t *testing.T) *files {
	dir := t.TempDir()
	return &files{Files{filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"), filepath.Join(dir, "clients.crt")},
		time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

// write writes content to path, always with the same modification time,
// as a rewrite within one clock tick leaves it.
func (f *files) write(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, f.at, f.at); err != nil {
		t.Fatal(err)
	}
}

// wait waits until a handshake reads the files again.
func wait() { time.Sleep(reload.Every) }

func (f *files) writePair(t *testing.T, p pair) {
	t.Helper()
	f.write(t, f.Cert, p.cert)
	f.write(t, f.Key, p.key)
}

// client is how a test client connects: the CA it trusts for the server,
// its own certificate (nil for none), the newest TLS version it offers, and
// the application protocols it offers (none when empty).
type client struct {
	root      ca
	cert      *tls.Certificate
	version   uint16
	protocols []string
}

// connect has the client connect to a server with cfg over loopback, and
// says the serial of the server's certificate, or why the connection failed
// on either side. The server answers one byte once its handshake is done,
// so a client the server refuses fails too.
func connect(t *testing.T, cfg *tls.Config, c client) (int64, error) {
	t.Helper()
	serial, _, err := connectFor(t, cfg, c)
	return serial, err
}

// connectFor is connect, and the application protocol negotiated.
func connectFor(t *testing.T, cfg *tls.Config, c client) (int64, string, error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	served := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			served <- err
			return
		}
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		s := tls.Server(conn, cfg)
		err = s.Handshake()
		if err == nil {
			_, err = s.Write([]byte("k"))
		}
		_ = s.Close()
		served <- err
	}()
	roots := x509.NewCertPool()
	roots.AddCert(c.root.cert)
	config := &tls.Config{RootCAs: roots, ServerName: "karukan.test", MaxVersion: c.version, NextProtos: c.protocols}
	if c.cert != nil {
		config.Certificates = []tls.Certificate{*c.cert}
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", ln.Addr().String(), config)
	var serial int64
	var protocol string
	if err == nil {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		state := conn.ConnectionState()
		serial, protocol = state.PeerCertificates[0].SerialNumber.Int64(), state.NegotiatedProtocol
		_, err = io.ReadFull(conn, make([]byte, 1))
		_ = conn.Close()
	}
	if serr := <-served; serr != nil {
		return 0, "", serr
	}
	return serial, protocol, err
}

func TestConfigServesThePairWithAtLeastTLS12(t *testing.T) {
	servers := newCA(t, "servers")
	f := newFiles(t)
	f.writePair(t, servers.issue(t, 10, true, time.Now().Add(time.Hour)))
	cfg, err := Config(Files{Cert: f.Cert, Key: f.Key}, func(err error) { t.Errorf("reported %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []uint16{tls.VersionTLS13, tls.VersionTLS12} {
		if serial, err := connect(t, cfg, client{servers, nil, version, nil}); err != nil || serial != 10 {
			t.Fatalf("TLS %x: %d, %v", version, serial, err)
		}
	}
	for _, version := range []uint16{tls.VersionTLS11, tls.VersionTLS10} {
		if _, err := connect(t, cfg, client{servers, nil, version, nil}); err == nil {
			t.Fatalf("a client of TLS %x connected", version)
		}
	}
}

// A renewed pair is used from the first handshake a second later, without
// a restart, even when the files kept their size and time. While the files
// hold no pair, such as a new certificate with the old key, the
// last pair is used and the failure is reported once.
func TestConfigReadsARenewedPair(t *testing.T) {
	t.Parallel()
	servers := newCA(t, "servers")
	later := time.Now().Add(time.Hour)
	f := newFiles(t)
	f.writePair(t, servers.issue(t, 1, true, later))
	var failed []string
	cfg, err := Config(Files{Cert: f.Cert, Key: f.Key}, func(err error) { failed = append(failed, err.Error()) })
	if err != nil {
		t.Fatal(err)
	}
	serial := func(name string, want int64) {
		t.Helper()
		if s, err := connect(t, cfg, client{servers, nil, tls.VersionTLS13, nil}); err != nil || s != want {
			t.Fatalf("%s: %d, %v; want %d", name, s, err, want)
		}
	}
	serial("first", 1)
	f.writePair(t, servers.issue(t, 2, true, later))
	serial("before a second passed", 1)
	wait()
	serial("renewed", 2)
	three := servers.issue(t, 3, true, later)
	f.write(t, f.Cert, three.cert)
	wait()
	serial("a new certificate with the old key", 2)
	wait()
	serial("again", 2)
	if len(failed) != 1 || !strings.Contains(failed[0], "private key does not match public key") {
		t.Fatalf("reported %q", failed)
	}
	f.write(t, f.Key, three.key)
	wait()
	serial("with its key", 3)
}

// With a client CA bundle, only a client with a valid certificate the
// bundle signed connects: none, another CA's or an expired one fails the
// handshake.
func TestConfigTakesOnlyClientsTheBundleSigned(t *testing.T) {
	servers, clients, others := newCA(t, "servers"), newCA(t, "clients"), newCA(t, "others")
	later := time.Now().Add(time.Hour)
	f := newFiles(t)
	f.writePair(t, servers.issue(t, 1, true, later))
	f.write(t, f.ClientCA, clients.pem)
	cfg, err := Config(f.Files, func(err error) { t.Errorf("reported %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		cert *tls.Certificate
		ok   bool
	}{
		{"a certificate the bundle signed", clients.issue(t, 2, false, later).tls(t), true},
		{"no certificate", nil, false},
		{"another CA's certificate", others.issue(t, 3, false, later).tls(t), false},
		{"an expired certificate", clients.issue(t, 4, false, time.Now().Add(-time.Hour)).tls(t), false},
		{"a server's certificate", clients.issue(t, 5, true, later).tls(t), false},
	} {
		for _, version := range []uint16{tls.VersionTLS13, tls.VersionTLS12} {
			if _, err := connect(t, cfg, client{servers, c.cert, version, nil}); (err == nil) != c.ok {
				t.Errorf("%s over TLS %x: %v", c.name, version, err)
			}
		}
	}
}

// A changed bundle is used from the first handshake a second later, even
// when the file kept its time. While the file holds no certificate, the last bundle is used and the failure is reported once.
func TestConfigReadsAChangedBundle(t *testing.T) {
	t.Parallel()
	servers, first, second := newCA(t, "servers"), newCA(t, "first"), newCA(t, "second")
	later := time.Now().Add(time.Hour)
	f := newFiles(t)
	f.writePair(t, servers.issue(t, 1, true, later))
	f.write(t, f.ClientCA, first.pem)
	var failed []string
	cfg, err := Config(f.Files, func(err error) { failed = append(failed, err.Error()) })
	if err != nil {
		t.Fatal(err)
	}
	ofFirst, ofSecond := first.issue(t, 2, false, later).tls(t), second.issue(t, 3, false, later).tls(t)
	connects := func(cert *tls.Certificate) bool {
		_, err := connect(t, cfg, client{servers, cert, tls.VersionTLS13, nil})
		return err == nil
	}
	steps := []struct {
		name          string
		bundle        []byte
		first, second bool
	}{
		{"as started", nil, true, false},
		{"another CA", second.pem, false, true},
		{"both CAs", append(append([]byte{}, first.pem...), second.pem...), true, true},
		{"no certificate", []byte("# rotating\n"), true, true},
		{"the first CA again", first.pem, true, false},
	}
	for i, s := range steps {
		if i > 0 {
			f.write(t, f.ClientCA, s.bundle)
			wait()
		}
		if connects(ofFirst) != s.first || connects(ofSecond) != s.second {
			t.Fatalf("%s: first %v, second %v", s.name, connects(ofFirst), connects(ofSecond))
		}
	}
	if len(failed) != 1 || failed[0] != "the client CA file holds no PEM certificate" {
		t.Fatalf("reported %q", failed)
	}
}

// HTTP/2 and HTTP/1.1 are offered with mutual TLS as without it, so a
// client that offers only HTTP/1.1 connects.
func TestConfigOffersHTTP2AndHTTP11(t *testing.T) {
	servers, clients := newCA(t, "servers"), newCA(t, "clients")
	later := time.Now().Add(time.Hour)
	f := newFiles(t)
	f.writePair(t, servers.issue(t, 1, true, later))
	f.write(t, f.ClientCA, clients.pem)
	cert := clients.issue(t, 2, false, later).tls(t)
	for _, files := range []Files{{Cert: f.Cert, Key: f.Key}, f.Files} {
		cfg, err := Config(files, func(err error) { t.Errorf("reported %v", err) })
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			offered []string
			want    string
		}{
			{[]string{"h2", "http/1.1"}, "h2"}, {[]string{"http/1.1"}, "http/1.1"}, {nil, ""},
		} {
			if _, got, err := connectFor(t, cfg, client{servers, cert, tls.VersionTLS13, c.offered}); err != nil || got != c.want {
				t.Errorf("%+v, offering %q: %q, %v; want %q", files, c.offered, got, err, c.want)
			}
		}
	}
}

func TestConfigFailsOnFilesItCannotLoad(t *testing.T) {
	servers, other := newCA(t, "servers"), newCA(t, "other")
	later := time.Now().Add(time.Hour)
	one := servers.issue(t, 1, true, later)
	f := newFiles(t)
	f.write(t, f.Cert, one.cert)
	if cfg, err := Config(Files{Cert: f.Cert, Key: f.Key}, func(error) {}); err == nil || cfg != nil {
		t.Fatalf("no key file: %v, %v", cfg, err)
	}
	f.write(t, f.Key, other.issue(t, 2, true, later).key)
	if cfg, err := Config(Files{Cert: f.Cert, Key: f.Key}, func(error) {}); err == nil || cfg != nil {
		t.Fatalf("another certificate's key: %v, %v", cfg, err)
	}
	f.write(t, f.Key, one.key)
	if cfg, err := Config(f.Files, func(error) {}); err == nil || cfg != nil {
		t.Fatalf("no client CA file: %v, %v", cfg, err)
	}
	f.write(t, f.ClientCA, one.key)
	if cfg, err := Config(f.Files, func(error) {}); err == nil || cfg != nil {
		t.Fatalf("a key as the client CA file: %v, %v", cfg, err)
	}
}
