// Package relay is karukan mcp: an MCP server on stdio, for the clients
// that start a local command, that relays each message to karukan's MCP
// endpoint over Streamable HTTP, with the client certificate, and each
// answer back. It has no tool of its own, so its tools are always the
// server's.
//
// It serves the clients of both eras of the protocol, as the endpoint does
// (internal/mcp): those of 2026-07-28, whose every request carries its
// protocol version, and the earlier ones, which begin with initialize. Each
// message is a POST of its own, with the headers that the protocol
// requires (header). The endpoint keeps no sessions and sends no requests,
// so the relay opens no stream of its own.
//
// Every request gets one answer: the server's, or else an error that says
// what failed, such as the TLS handshake. Logs go to stderr; stdout carries
// nothing but messages.
package relay

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"

	"github.com/nnaka2992/karukan/internal/mcp"
)

const (
	// maxMessage is the most bytes a message from the client may have, as
	// for the endpoint: beyond, the relay answers it with an error rather
	// than send it.
	maxMessage = mcp.MaxBody
	// maxAnswer is the most bytes a message from the server may have, as
	// the SDK's client reads them (mcp.DefaultMaxEventSize of the SDK).
	maxAnswer = 16 << 20
	// maxText is the most bytes of an error answer's message, which may
	// quote the body of a refusal.
	maxText = 512
)

// The codes of the relay's error answers, JSON-RPC 2.0's own: a message
// that is not JSON (parse error), one that is too long (invalid request),
// and one the server did not answer (internal error). Not -32000 and up:
// clients give some of those a meaning, such as the TypeScript SDK's
// -32000 for a closed connection.
const (
	codeParse    = -32700
	codeTooLong  = -32600
	codeNoAnswer = -32603
)

// Relay relays messages between a client and karukan's endpoint.
type Relay struct {
	url    string
	client *http.Client
	log    *slog.Logger
}

// New is a relay to the endpoint of cfg, which logs to log. It fails when
// it cannot load the TLS files, naming their variables.
func New(cfg Config, log *slog.Logger) (*Relay, error) {
	client, err := client(cfg, func(err error) {
		log.Warn("a client certificate file changed and cannot be loaded; the last one loaded stays in use", "error", err)
	})
	if err != nil {
		return nil, err
	}
	return &Relay{url: cfg.URL, client: client, log: log}, nil
}

// Run relays the client's messages, one per line of in, and writes the
// answers to out, one per line, until in ends. Each message is sent as
// soon as it is read, so a slow call holds up no other. Once in ends, Run
// cancels the requests under way, waits for them to stop, and returns
// nil; it fails only when in cannot be read.
func (r *Relay) Run(ctx context.Context, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	p := &pipe{Relay: r, out: out, underway: map[string]context.CancelFunc{}, tools: map[string][]binding{}}
	defer p.wg.Wait()
	defer cancel()
	messages := input{bufio.NewReaderSize(in, 64<<10)}
	for {
		raw, ids, err := messages.next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if errors.Is(err, errTooLong) {
			p.tooLong(ids)
			continue
		}
		if err != nil {
			return err
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			p.dispatch(ctx, raw)
		}
	}
}

// pipe is a run of a relay: what it writes to, the protocol version of
// the conversation, the requests under way, and the tools it knows.
type pipe struct {
	*Relay
	wg sync.WaitGroup

	outMu sync.Mutex
	out   io.Writer

	mu sync.Mutex
	// version is the protocol version of the messages that carry none:
	// initialize's answer's, or the last one a message carried.
	version string
	// underway cancels each request under way, by its key (idKey).
	underway map[string]context.CancelFunc
	// tools are the bindings (x-mcp-header) of each valid tool the server
	// listed, by name.
	tools map[string][]binding
}

// dispatch sends raw, a message from the client, in a goroutine of its own.
// Its protocol version is decided here, in the order the messages came.
// notifications/cancelled, alone or in a batch, also cancels the request it
// names, so that the server ends the call (in HTTP, a request is cancelled
// by closing it).
func (p *pipe) dispatch(ctx context.Context, raw []byte) {
	m, err := parse(raw)
	if err != nil {
		p.write(errorAnswer(json.RawMessage("null"), codeParse, err.Error()))
		return
	}
	h := header(m, p.versionOf(m))
	for _, key := range m.cancels {
		p.cancel(key)
	}
	ctx, stop := p.track(ctx, m.ids)
	p.wg.Go(func() {
		defer stop()
		p.send(ctx, raw, m, h)
	})
}

// versionOf is the protocol version m is sent at: none for initialize, which
// chooses it; the one m carries, which messages after it without one get
// too; or else the conversation's.
func (p *pipe) versionOf(m message) string {
	if m.method == "initialize" {
		return ""
	}
	if m.version != "" {
		p.setVersion(m.version)
		return m.version
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.version
}

func (p *pipe) setVersion(version string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.version = version
}

// track is ctx, ended also when the client cancels one of the requests
// ids; stop releases it.
func (p *pipe) track(ctx context.Context, ids []json.RawMessage) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range ids {
		p.underway[idKey(id)] = cancel
	}
	return ctx, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, id := range ids {
			delete(p.underway, idKey(id))
		}
		cancel()
	}
}

// cancel cancels the request of key (idKey), when it is under way.
func (p *pipe) cancel(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cancel, ok := p.underway[key]; ok {
		cancel()
	}
}

// send posts raw, the message m, with header h, and relays the server's
// answer. A request that the answer does not answer gets an error that
// says why; a notification that the server did not take is logged. Once
// ctx ended, as when the client cancelled the request or went away, it
// writes nothing.
func (p *pipe) send(ctx context.Context, raw []byte, m message, h http.Header) {
	if m.method == "tools/call" && h.Get("MCP-Protocol-Version") >= modern {
		p.mirror(ctx, h, m)
	}
	waiting := map[string]bool{}
	for _, id := range m.ids {
		waiting[idKey(id)] = true
	}
	err := p.exchange(ctx, raw, h, waiting, p.toClient(m, h))
	if ctx.Err() != nil {
		return
	}
	if err == nil && len(waiting) > 0 {
		err = errors.New("the server's answer did not answer the request")
	}
	if err == nil {
		return
	}
	p.log.Warn("karukan did not answer a message", "method", m.method, "error", err)
	for _, id := range m.ids {
		if waiting[idKey(id)] {
			p.write(errorAnswer(id, codeNoAnswer, err.Error()))
		}
	}
}

// toClient is where the answer to m, sent with h, goes: to the client. The
// answer to initialize sets the protocol version of the messages after it,
// before the client can read it and send them. A tools/list result of
// 2026-07-28 teaches the relay the tools' bindings, and loses its invalid
// tools.
func (p *pipe) toClient(m message, h http.Header) func(answer) {
	modernList := m.method == "tools/list" && h.Get("MCP-Protocol-Version") >= modern
	return func(a answer) {
		if m.method == "initialize" {
			p.learnVersion(a)
		}
		if modernList {
			a.line = p.learnTools(a.line)
		}
		p.write(a.line)
	}
}

// learnVersion sets the protocol version that a, initialize's answer, chose.
func (p *pipe) learnVersion(a answer) {
	for _, r := range a.responses {
		if r.version != "" {
			p.setVersion(r.version)
		}
	}
}

// exchange posts raw, with header h, and hands each message of the answer
// to deliver.
func (p *pipe) exchange(ctx context.Context, raw []byte, h http.Header, waiting map[string]bool, deliver func(answer)) error {
	// Never fails: the URL was checked by Load.
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, p.url, bytes.NewReader(raw))
	req.Header = h
	res, err := p.client.Do(req)
	if err != nil {
		return errors.New(describe(err))
	}
	defer func() { _ = res.Body.Close() }()
	return relayAnswer(res, waiting, deliver)
}

// tooLong answers a message longer than maxMessage, which is not sent: each
// request whose id it found, or else, with the id null, the message.
func (p *pipe) tooLong(ids []json.RawMessage) {
	p.log.Warn("a message from the client is too long to send", "most", maxMessage)
	if len(ids) == 0 {
		ids = []json.RawMessage{json.RawMessage("null")}
	}
	for _, id := range ids {
		p.write(errorAnswer(id, codeTooLong, fmt.Sprintf("%v: it has more than %d bytes, the most karukan takes", errTooLong, maxMessage)))
	}
}

// write writes msg, one line of JSON, to the client.
func (p *pipe) write(msg []byte) {
	p.outMu.Lock()
	defer p.outMu.Unlock()
	if _, err := p.out.Write(append(msg, '\n')); err != nil {
		p.log.Warn("cannot write to the client", "error", err)
	}
}
