package changes

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nnaka2992/karukan/internal/call"
)

// queryCounter counts the statements a pool sends, by the name sqlc gives each
// one in its first line ("-- name: Neighbours :one").
type queryCounter struct {
	mu    sync.Mutex
	names map[string]int
}

func (q *queryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if rest, ok := strings.CutPrefix(data.SQL, "-- name: "); ok {
		name, _, _ := strings.Cut(rest, " ")
		q.mu.Lock()
		q.names[name]++
		q.mu.Unlock()
	}
	return ctx
}

func (q *queryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// total is how many named statements the pool sent.
func (q *queryCounter) total() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := 0
	for _, c := range q.names {
		n += c
	}
	return n
}

// count is how many statements named name the pool sent.
func (q *queryCounter) count(name string) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.names[name]
}

// A call that changes no task's state and names no parent sends no statement
// for neighbours or ancestors (toLoad).
func TestLoadReadsNothingThatIsNotNeeded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	cfg, err := pgxpool.ParseConfig(e.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 4
	counted := &queryCounter{names: map[string]int{}}
	cfg.ConnConfig.Tracer = counted
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	sc := e.newScene(t)
	sc.runner = &call.Runner{DB: pool, Log: slog.New(slog.NewTextHandler(e.logged, nil))}
	if o := sc.do(mk("A", "v1", "")); o.status != 200 {
		t.Fatalf("a task of its own: %d %s", o.status, o.body)
	}
	if counted.total() == 0 {
		t.Fatal("the call sent no named statement: the counter sees nothing")
	}
	if n, a := counted.count("Neighbours"), counted.count("Ancestors"); n != 0 || a != 0 {
		t.Errorf("a task of its own sent %d Neighbours and %d Ancestors, want none", n, a)
	}
}
