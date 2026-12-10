// Command karukan is a kanban engine: a state machine that enforces the
// workflows its users define, served over HTTP or HTTPS (internal/api,
// internal/certs) from PostgreSQL, with tools for AI agents beside the API
// (internal/mcp).
//
// karukan mcp is the same tools for an MCP client that starts a local
// command: it relays the client's messages on stdio to a karukan's MCP
// endpoint (internal/relay).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nnaka2992/karukan/internal/api"
	"github.com/nnaka2992/karukan/internal/certs"
	"github.com/nnaka2992/karukan/internal/config"
	"github.com/nnaka2992/karukan/internal/mcp"
	"github.com/nnaka2992/karukan/internal/relay"
)

// shutdownTimeout is how long requests under way may take once SIGTERM came.
const shutdownTimeout = 30 * time.Second

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	name, start := "karukan", run
	switch args := os.Args[1:]; {
	case len(args) == 1 && args[0] == "mcp":
		name, start = "karukan mcp", relayMCP
	case len(args) > 0:
		start = func(*slog.Logger) error {
			return fmt.Errorf("unknown arguments %q: run karukan, or karukan mcp", args)
		}
	}
	if err := start(log); err != nil {
		log.Error(name+" stopped", "error", err)
		os.Exit(1)
	}
}

// relayMCP relays an MCP client on stdio to the endpoint that
// KARUKAN_MCP_URL names, until the client closes stdin.
func relayMCP(log *slog.Logger) error {
	cfg, err := relay.Load(os.LookupEnv)
	if err != nil {
		return err
	}
	r, err := relay.New(cfg, log)
	if err != nil {
		return err
	}
	// A client that went away closed stdout: writing to it fails, and does
	// not kill the relay.
	signal.Ignore(syscall.SIGPIPE)
	return r.Run(context.Background(), os.Stdin, os.Stdout)
}

func run(log *slog.Logger) error {
	cfg, err := config.Load(os.LookupEnv)
	if err != nil {
		return err
	}
	pool, err := connect(cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	// Kubernetes stops a Pod with SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	handler := mcp.Mount(api.New(pool, log, cfg.MaxOperations).Handler())
	if cfg.TLSCertFile == "" {
		// Over HTTP, a web page that DNS rebinding pointed at karukan could
		// call it; over HTTPS, its name fails the certificate.
		handler = cfg.AllowedHosts.Handler(handler)
	}
	server := &http.Server{
		Addr:              ":" + strconv.Itoa(cfg.Port),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		// The whole request, its body (at most api.MaxBody, a little more
		// for an MCP request) included.
		ReadTimeout: time.Minute,
		// The answer, the call's transaction included.
		WriteTimeout: time.Minute,
		// net/http's own errors, such as a failed TLS handshake, as JSON too.
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	if cfg.TLSCertFile != "" {
		files := certs.Files{Cert: cfg.TLSCertFile, Key: cfg.TLSKeyFile, ClientCA: cfg.TLSClientCAFile}
		server.TLSConfig, err = certs.Config(files, func(err error) {
			log.Error("a TLS file changed and cannot be loaded; the last one loaded stays in use", "error", err)
		})
		if err != nil {
			return err
		}
	}
	served := make(chan error, 1)
	go func() { served <- serve(server) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdown); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// serve serves HTTPS when the server has a TLS configuration, else HTTP.
func serve(server *http.Server) error {
	if server.TLSConfig != nil {
		// The certificate comes from TLSConfig.GetCertificate.
		return server.ListenAndServeTLS("", "")
	}
	return server.ListenAndServe()
}

// sessionTimeout bounds each statement and each wait inside a transaction:
// a transaction that holds its locks longer frees them and its
// connection, and the call fails. The slowest statement measured, the WIP
// recount at 1,000,000 status rows, took about 268 ms.
const sessionTimeout = "30s"

// connect is a pool on url; connections are made when requests need them.
func connect(url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = sessionTimeout
	cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = sessionTimeout
	return pgxpool.NewWithConfig(context.Background(), cfg)
}
