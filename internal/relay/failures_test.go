package relay

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nnaka2992/karukan/internal/reload"
)

const toolsList = `{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}`

// tlsKarukan is a server with karukan's TLS, mutual TLS included, that
// answers every request it takes with an empty tools/list result: the TLS
// failures happen before any request reaches it.
type tlsKarukan struct {
	url              string
	servers, clients ca
	seen             *recorder
}

func newTLSKarukan(t *testing.T) tlsKarukan {
	t.Helper()
	k := tlsKarukan{servers: newCA(t, "servers"), clients: newCA(t, "clients"), seen: &recorder{}}
	answer := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc": "2.0", "id": 1, "result": {"tools": []}}`))
	})
	k.url = serveTLS(t, k.seen.wrap(answer), k.servers.issue(t, 1, true, time.Now().Add(time.Hour)), k.clients).URL + "/mcp"
	return k
}

// A request that fails to reach the server, or that the server does not
// answer, gets an error at once that says what failed: the server refused
// the client for its certificate, none or another CA's; the client did not
// trust the server's; the server was down, or not TLS; or it answered 5xx.
func TestAFailedRequestIsAnswered(t *testing.T) {
	t.Parallel()
	k := newTLSKarukan(t)
	later := time.Now().Add(time.Hour)
	ours := newFiles(t, k.clients.issue(t, 2, false, later), k.servers)
	others := newCA(t, "others")
	theirs := newFiles(t, others.issue(t, 3, false, later), others)
	down := closedPort(t)
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "the upstream is down\n", http.StatusServiceUnavailable)
	}))
	t.Cleanup(failing.Close)
	for _, c := range []struct {
		name string
		cfg  Config
		want string
	}{
		{"no client certificate", Config{URL: k.url, CAFile: ours.serverCAs}, "TLS: remote error: tls: certificate required"},
		{"another CA's client certificate", Config{URL: k.url, CertFile: theirs.cert, KeyFile: theirs.key, CAFile: ours.serverCAs},
			"TLS: remote error: tls: unknown certificate authority"},
		{"another CA's server certificate", Config{URL: k.url, CertFile: ours.cert, KeyFile: ours.key, CAFile: theirs.serverCAs},
			"TLS: x509: certificate signed by unknown authority"},
		{"no server", Config{URL: "https://" + down + "/mcp", CertFile: ours.cert, KeyFile: ours.key, CAFile: ours.serverCAs},
			"cannot connect: dial tcp " + down + ": connect: connection refused"},
		{"a server without TLS", Config{URL: strings.Replace(failing.URL, "http:", "https:", 1) + "/mcp"},
			"HTTP: http: server gave HTTP response to HTTPS client"},
		{"a 5xx", Config{URL: failing.URL + "/mcp"}, "HTTP 503 Service Unavailable: the upstream is down"},
	} {
		c1 := start(t, c.cfg)
		isError(t, c1.ask(t, toolsList), 1.0, codeNoAnswer, c.want)
	}
	if seen := k.seen.take(); len(seen) != 0 {
		t.Fatalf("the server took %+v", seen)
	}
}

// A redirect is not followed: the message is not sent again elsewhere, and
// the request gets the redirect as a refusal.
func TestARedirectIsARefusal(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		elsewhere := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/elsewhere" {
				elsewhere++
			}
			http.Redirect(w, r, "/elsewhere", status)
		}))
		c := start(t, Config{URL: server.URL + "/mcp"})
		isError(t, c.ask(t, toolsList), 1.0, codeNoAnswer, "HTTP "+strconv.Itoa(status)+" "+http.StatusText(status))
		server.Close()
		if elsewhere != 0 {
			t.Fatalf("%d: followed to /elsewhere", status)
		}
	}
}

// closedPort is the address of a port on 127.0.0.1 where nothing listens.
func closedPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// An SDK client, of either era, that the server refuses learns why from its
// connect, which does not hang.
func TestAClientLearnsWhyItWasRefused(t *testing.T) {
	t.Parallel()
	k := newTLSKarukan(t)
	ours := newFiles(t, k.clients.issue(t, 2, false, time.Now().Add(time.Hour)), k.servers)
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		c := start(t, Config{URL: k.url, CAFile: ours.serverCAs})
		client := sdk.NewClient(&sdk.Implementation{Name: "karukan-tests", Version: "1"}, nil)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		_, err := client.Connect(ctx, &sdk.IOTransport{Reader: c.stdout, Writer: c.stdin}, &sdk.ClientSessionOptions{ProtocolVersion: version})
		cancel()
		if err == nil || !strings.Contains(err.Error(), "TLS: remote error: tls: certificate required") {
			t.Fatalf("%s: %v", version, err)
		}
	}
}

// A renewed client certificate is sent from the first handshake after its
// files changed, without a restart: an expired one is refused, its renewal
// taken. Files that hold no certificate meanwhile leave the last one in
// use, and are logged.
func TestARenewedCertificateIsSent(t *testing.T) {
	t.Parallel()
	k := newTLSKarukan(t)
	f := newFiles(t, k.clients.issue(t, 2, false, time.Now().Add(-time.Hour)), k.servers)
	c := start(t, Config{URL: k.url, CertFile: f.cert, KeyFile: f.key, CAFile: f.serverCAs})
	isError(t, c.ask(t, toolsList), 1.0, codeNoAnswer, "TLS: remote error: tls: expired certificate")
	writeFile(t, f.dir, "tls.crt", []byte("renewing"))
	time.Sleep(reload.Every)
	isError(t, c.ask(t, toolsList), 1.0, codeNoAnswer, "TLS: remote error: tls: expired certificate")
	if !strings.Contains(c.log.String(), "a client certificate file changed and cannot be loaded") {
		t.Fatalf("logged %s", c.log)
	}
	f.write(t, k.clients.issue(t, 3, false, time.Now().Add(time.Hour)))
	time.Sleep(reload.Every)
	if got := c.ask(t, toolsList); got["result"] == nil {
		t.Fatalf("renewed: %v", got)
	}
	if seen := k.seen.take(); len(seen) != 1 || seen[0].serial != 3 {
		t.Fatalf("the server took %+v", seen)
	}
}
