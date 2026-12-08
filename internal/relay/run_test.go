package relay

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// hanging is a server that holds every request with an id until the
// request ends, and counts the requests that ended so; it takes any other
// message (202). When the test ends, it lets go of the requests it holds.
type hanging struct {
	*httptest.Server
	release        chan struct{}
	mu             sync.Mutex
	started, ended int
}

func newHanging(t *testing.T) *hanging {
	t.Helper()
	h := &hanging{release: make(chan struct{})}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !bytes.Contains(body, []byte(`"id"`)) {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		h.mu.Lock()
		h.started++
		h.mu.Unlock()
		select {
		case <-r.Context().Done():
			h.mu.Lock()
			h.ended++
			h.mu.Unlock()
		case <-h.release:
		}
	}))
	t.Cleanup(h.Close)
	t.Cleanup(func() { close(h.release) })
	return h
}

// A request the client cancels (notifications/cancelled) is ended on the
// server, and gets no answer; the relay goes on.
func TestACancelledRequestEnds(t *testing.T) {
	t.Parallel()
	h := newHanging(t)
	c := start(t, Config{URL: h.URL + "/mcp"})
	c.send(t, `{"jsonrpc": "2.0", "id": "slow", "method": "tools/call", "params": {"name": "x"}}`)
	waitFor(t, func() bool { return h.started == 1 }, &h.mu)
	c.send(t, `{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": {"requestId": 1}}`)
	c.send(t, `{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": {"requestId": "slow"}}`)
	waitFor(t, func() bool { return h.ended == 1 }, &h.mu)
	// The first line written since is the answer to this one.
	isError(t, c.ask(t, "{"), nil, codeParse, "the message is not JSON")
}

// When the client closes stdin, the relay ends the requests under way and
// stops, without answering them.
func TestTheEndOfStdinEndsTheRequests(t *testing.T) {
	t.Parallel()
	h := newHanging(t)
	r, err := New(Config{URL: h.URL + "/mcp"}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	in := strings.NewReader(`{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}` + "\n" + `[{"jsonrpc": "2.0", "id": 2, "method": "tools/list"}]` + "\n")
	var out bytes.Buffer
	started := func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.started == 2
	}
	if err := runWithin(t, r, &endsOnce{in, started}, &out); err != nil || out.Len() != 0 {
		t.Fatalf("Run = %v, wrote %q", err, out.String())
	}
	waitFor(t, func() bool { return h.ended == 2 }, &h.mu)
}

// runWithin is r.Run(in, out), which must return within 10 seconds.
func runWithin(t *testing.T, r *Relay, in io.Reader, out io.Writer) error {
	t.Helper()
	stopped := make(chan error, 1)
	go func() { stopped <- r.Run(context.Background(), in, out) }()
	select {
	case err := <-stopped:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the relay did not stop")
		return nil
	}
}

// endsOnce is r, which ends only once ready holds, up to 10 seconds.
type endsOnce struct {
	r     io.Reader
	ready func() bool
}

func (e *endsOnce) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	for i := 0; err == io.EOF && i < 1000 && !e.ready(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	return n, err
}

// Run fails when stdin cannot be read, in a line or past a too long one.
func TestRunFailsWhenStdinFails(t *testing.T) {
	r, err := New(Config{URL: "http://127.0.0.1:1/mcp"}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	broken := errors.New("broken")
	for _, prefix := range []string{"", `{"id": 1, "x": "` + strings.Repeat("x", maxMessage) + `", `} {
		in := io.MultiReader(strings.NewReader(prefix), &failing{broken})
		if err := runWithin(t, r, in, io.Discard); !errors.Is(err, broken) {
			t.Fatalf("Run = %v", err)
		}
	}
}

type failing struct{ err error }

func (f *failing) Read([]byte) (int, error) { return 0, f.err }

func (f *failing) Write([]byte) (int, error) { return 0, f.err }

// An answer that cannot be written to stdout is logged.
func TestAFailedWriteIsLogged(t *testing.T) {
	var log logs
	r, err := New(Config{URL: "http://127.0.0.1:1/mcp"}, slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := runWithin(t, r, strings.NewReader("{\n"), &failing{errors.New("closed")}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), `msg="cannot write to the client" error=closed`) {
		t.Fatalf("logged %s", log.String())
	}
}

// A batch, of the protocol before 2025-06-18, is sent as one message: each
// answer in the server's is relayed, and each request it did not answer
// gets an error.
func TestABatch(t *testing.T) {
	t.Parallel()
	answer := `[{"jsonrpc":"2.0","id":1,"result":{}},{"jsonrpc":"2.0","method":"notifications/x"},5]`
	c := answering(t, with(http.StatusOK, "application/json", answer))
	c.send(t, `[{"jsonrpc": "2.0", "id": 1, "method": "ping"}, {"jsonrpc": "2.0", "method": "notifications/x"}, {"jsonrpc": "2.0", "id": 2, "method": "ping"}]`)
	if got := c.readLine(t); got != answer+"\n" {
		t.Fatalf("relayed %q", got)
	}
	isError(t, c.read(t), 2.0, codeNoAnswer, "the server's answer did not answer the request")
	c = answering(t, with(http.StatusServiceUnavailable, "", ""))
	c.send(t, `[{"jsonrpc": "2.0", "id": 1, "method": "ping"}, {"jsonrpc": "2.0", "id": 2, "method": "ping"}]`)
	lines := bufio.NewScanner(strings.NewReader(c.readLine(t) + c.readLine(t)))
	var got []string
	for lines.Scan() {
		got = append(got, lines.Text())
	}
	want := []string{
		`{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"HTTP 503 Service Unavailable"}}`,
		`{"jsonrpc":"2.0","id":2,"error":{"code":-32603,"message":"HTTP 503 Service Unavailable"}}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("answered %q", got)
	}
}
