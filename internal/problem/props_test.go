package problem

import (
	"encoding/json"
	"flag"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"pgregory.net/rapid"
)

// TestMain fixes rapid's seed, so the properties check the same cases on
// every run (CI must not flake); -rapid.seed or RAPID_SEED picks another.
func TestMain(m *testing.M) {
	flag.Parse()
	if os.Getenv("RAPID_SEED") == "" && flag.Lookup("rapid.seed").Value.String() == "0" {
		_ = flag.Set("rapid.seed", "1")
	}
	os.Exit(m.Run())
}

var sqlstate = rapid.StringMatching(`[0-9A-Z]{3}`)

// Every connection exception (class 08) may pass; no data, integrity,
// transaction-state or syntax-and-access error (classes 22, 23, 25, 42)
// does: the client would send the same request and fail again.
func TestTheClassesOfSQLSTATEs(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		rest := sqlstate.Draw(t, "subclass")
		if got := From(&pgconn.PgError{Code: "08" + rest}); got.Status != 503 {
			t.Fatalf("From(08%s) = %d", rest, got.Status)
		}
		class := rapid.SampledFrom([]string{"22", "23", "25", "42"}).Draw(t, "class")
		if got := From(&pgconn.PgError{Code: class + rest}); got.Status != 500 {
			t.Fatalf("From(%s%s) = %d", class, rest, got.Status)
		}
	})
}

// A problem passes through From unchanged, its body carries its members,
// and only a code or an op that is set.
func TestAProblemIsItself(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		p := rapid.SampledFrom([]func(string, string) *Problem{
			func(code, detail string) *Problem { return Invalid(code, "%s", detail) },
			Key,
			func(code, detail string) *Problem { return NotFound(code, "%s", detail) },
		}).Draw(t, "kind")(rapid.StringMatching(`[A-Z_]{0,12}`).Draw(t, "code"), rapid.String().Draw(t, "detail"))
		if From(p) != p {
			t.Fatalf("From(%v) is another", p)
		}
		var m map[string]any
		if err := json.Unmarshal(p.JSON(), &m); err != nil {
			t.Fatal(err)
		}
		if m["type"] != p.Type || m["status"] != float64(p.Status) || m["detail"] != nonEmpty(p.Detail) || m["code"] != nonEmpty(p.Code) {
			t.Fatalf("body %v of %+v", m, p)
		}
	})
}

// nonEmpty is s as an omitempty member reads back: nil when empty.
func nonEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
