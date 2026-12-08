package relay

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nnaka2992/karukan/internal/api"
	"github.com/nnaka2992/karukan/internal/certs"
	"github.com/nnaka2992/karukan/internal/config"
	"github.com/nnaka2992/karukan/internal/dbtest"
	"github.com/nnaka2992/karukan/internal/mcp"
)

// karukan is karukan's API and MCP endpoints on a new database, served
// over HTTPS as main serves them, with mutual TLS: only a client whose
// certificate clients signed is taken. The requests it was sent are kept.
type karukan struct {
	url     string // the server's, without a path
	server  *httptest.Server
	servers ca // signed the server's certificate
	clients ca // signs the clients' certificates
	seen    *recorder
}

func newKarukan(t *testing.T) *karukan {
	t.Helper()
	db := dbtest.New(t)
	cfg, err := pgxpool.ParseConfig(dbtest.Service(t, db))
	if err != nil {
		t.Fatal(err)
	}
	// As internal/api's tests: a pool of 4, so a test holds few of the
	// connections that every package's tests share.
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	k := &karukan{servers: newCA(t, "servers"), clients: newCA(t, "clients"), seen: &recorder{}}
	handler := mcp.Mount(api.New(pool, slog.New(slog.DiscardHandler), config.DefaultMaxOperations).Handler())
	k.server = serveTLS(t, k.seen.wrap(handler), k.servers.issue(t, 1, true, time.Now().Add(time.Hour)), k.clients)
	k.url = k.server.URL
	return k
}

// serveTLS serves h over HTTPS, HTTP/2 included, with p as the server's
// certificate, taking only clients whose certificate clients signed, with
// the TLS configuration of main (internal/certs).
func serveTLS(t *testing.T, h http.Handler, p pair, clients ca) *httptest.Server {
	t.Helper()
	dir := t.TempDir()
	files := certs.Files{
		Cert: writeFile(t, dir, "tls.crt", p.cert), Key: writeFile(t, dir, "tls.key", p.key),
		ClientCA: writeFile(t, dir, "clients.crt", clients.pem),
	}
	cfg, err := certs.Config(files, func(err error) { t.Errorf("the server's TLS files: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(h)
	server.TLS, server.EnableHTTP2 = cfg, true
	// The server's own log, of refused handshakes, as the test's.
	server.Config.ErrorLog = slog.NewLogLogger(slog.New(slog.NewTextHandler(io.Discard, nil)).Handler(), slog.LevelWarn)
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

// config is a relay's configuration for the endpoint at path of k, with
// a client certificate that k takes.
func (k *karukan) config(t *testing.T, path string) Config {
	t.Helper()
	f := newFiles(t, k.clients.issue(t, 2, false, time.Now().Add(time.Hour)), k.servers)
	return Config{URL: k.url + path, CertFile: f.cert, KeyFile: f.key, CAFile: f.serverCAs}
}

// recorder keeps what each request a server was sent said of itself: its
// MCP headers, and the serial of its client certificate.
type recorder struct {
	mu       sync.Mutex
	requests []seen
}

// seen is what a request said of itself.
type seen struct {
	version, method, name string
	serial                int64
}

func (r *recorder) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		s := seen{req.Header.Get("MCP-Protocol-Version"), req.Header.Get("Mcp-Method"), req.Header.Get("Mcp-Name"), 0}
		if req.TLS != nil && len(req.TLS.PeerCertificates) > 0 {
			s.serial = req.TLS.PeerCertificates[0].SerialNumber.Int64()
		}
		r.mu.Lock()
		r.requests = append(r.requests, s)
		r.mu.Unlock()
		h.ServeHTTP(w, req)
	})
}

// take is what the requests said since the last take.
func (r *recorder) take() []seen {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := slices.Clone(r.requests)
	r.requests = nil
	return s
}

// logs is a relay's log, which tests may read while it writes.
type logs struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// conn is a client's end of a relay run in process, over pipes: it
// writes the relay's stdin and reads its stdout.
type conn struct {
	stdin  *io.PipeWriter
	stdout *io.PipeReader
	lines  *bufio.Reader
	log    *logs
}

// start runs a relay with cfg until the test ends, when it must stop,
// without error, once its stdin is closed.
func start(t *testing.T, cfg Config) *conn {
	t.Helper()
	c := &conn{log: &logs{}}
	r, err := New(cfg, slog.New(slog.NewTextHandler(c.log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c.stdin, c.stdout, c.lines = inW, outR, bufio.NewReader(outR)
	stopped := make(chan error, 1)
	go func() {
		err := r.Run(context.Background(), inR, outW)
		_ = outW.Close()
		stopped <- err
	}()
	t.Cleanup(func() {
		_ = outR.Close()
		_ = inW.Close()
		select {
		case err := <-stopped:
			if err != nil {
				t.Errorf("the relay stopped with %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("the relay did not stop when its stdin closed")
		}
	})
	return c
}

// bounded is the test's context, ended after 30 seconds: a call that the
// relay never answers fails the test rather than hang it.
func bounded(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// session is an MCP client's session over c, at version, which the server
// must have agreed to.
func (c *conn) session(t *testing.T, version string) *sdk.ClientSession {
	t.Helper()
	client := sdk.NewClient(&sdk.Implementation{Name: "karukan-tests", Version: "1"}, nil)
	cs, err := client.Connect(bounded(t), &sdk.IOTransport{Reader: c.stdout, Writer: c.stdin}, &sdk.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		t.Fatalf("connect at %s: %v", version, err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	if got := cs.InitializeResult().ProtocolVersion; got != version {
		t.Fatalf("connected at %s, not %s", got, version)
	}
	return cs
}

// send writes line to the relay's stdin, which must read it within 10
// seconds.
func (c *conn) send(t *testing.T, line string) {
	t.Helper()
	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(c.stdin, line+"\n")
		written <- err
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the relay read nothing for 10 seconds")
	}
}

// read reads the next line of the relay's stdout, which must come within
// 10 seconds and be one JSON object.
func (c *conn) read(t *testing.T) map[string]any {
	t.Helper()
	got := make(chan []byte, 1)
	go func() {
		line, _ := c.lines.ReadBytes('\n')
		got <- line
	}()
	select {
	case line := <-got:
		var msg map[string]any
		if err := json.Unmarshal(line, &msg); err != nil {
			t.Fatalf("the relay wrote %q: %v", line, err)
		}
		return msg
	case <-time.After(10 * time.Second):
		t.Fatal("the relay wrote nothing for 10 seconds")
		return nil
	}
}

// ask sends line and reads the relay's answer.
func (c *conn) ask(t *testing.T, line string) map[string]any {
	t.Helper()
	c.send(t, line)
	return c.read(t)
}

// isError checks that msg is an error answer to the request id with code,
// whose message is text.
func isError(t *testing.T, msg map[string]any, id any, code float64, text string) {
	t.Helper()
	e, _ := msg["error"].(map[string]any)
	if msg["jsonrpc"] != "2.0" || msg["id"] != id || e == nil || e["code"] != code || e["message"] != text {
		t.Fatalf("got %v, want the error %v %q for %v", msg, code, text, id)
	}
}
