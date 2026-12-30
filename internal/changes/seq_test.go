package changes

import (
	"flag"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nnaka2992/karukan/internal/rules"
)

// long runs the randomized tests at the prototype's size (30 seeds of 200
// calls, and longer concurrent runs) instead of CI's.
var long = flag.Bool("changes.long", false, "run the randomized tests at full size")

// accepted is an accepted call, to send again with its key.
type accepted struct {
	key  pgtype.UUID
	req  Request
	body string
}

// seqStats counts what the random calls hit.
type seqStats struct {
	calls, judged, agree, resends, reuses, limits, archives int
	classes, rules                                          map[string]int
	failures                                                []string
}

func (st *seqStats) fail(format string, args ...any) {
	if len(st.failures) < 20 {
		st.failures = append(st.failures, fmt.Sprintf(format, args...))
	}
}

// Random call sequences (the prototype's seq): several workflows, versions,
// moves, waits, cross-workflow dependencies and children. Before each call
// the oracle judges its rows written without the rules (judge), and the
// service's verdict must be the oracle's; after it, the oracle finds no
// violation in the project; a refused call writes nothing and an accepted
// one writes rows; a call sent again with its key is answered as the first
// time and writes nothing; a key with another body is refused. The WIP
// limits change between calls, and the project is archived and unarchived,
// refusing the calls in between; the projects of some sequences stay
// archived, out of the global count of the next.
func TestRandomCallsKeepTheRules(t *testing.T) {
	t.Parallel()
	seeds, n := 4, 150
	if *long {
		seeds, n = 30, 200
	}
	e := newEnv(t)
	st := &seqStats{classes: map[string]int{}, rules: map[string]int{}}
	for seed := 1; seed <= seeds; seed++ {
		e.sequence(t, uint64(seed), n, st)
	}
	t.Logf("calls %d (sent again %d, keys reused %d, limits set %d, archived %d times); the oracle judged %d and agreed on %d", st.calls, st.resends, st.reuses, st.limits, st.archives, st.judged, st.agree)
	t.Logf("answers %v", st.classes)
	t.Logf("rules %v", st.rules)
	for _, rule := range []string{"W2", "W3_OLDER", "W3_STATE", "W4_DEPENDENCY", "W4_CHILD", "W5_WAIT_NOT_BLOCKED", "W5_BLOCKED_NO_REASON",
		"CYCLE", "DEP_ALTERNATION", "SIBLING", "VERSION_UNCHANGED", "WAIT_ALREADY_CLOSED", "WIP_PROJECT", "WIP_GLOBAL"} {
		if st.rules[rule] == 0 {
			st.fail("no call broke %s", rule)
		}
	}
	for _, class := range []string{"200", "400 VERSION_NOT_IN_WORKFLOW", "400 DOCUMENT_TARGET_MISMATCH"} {
		if st.classes[class] == 0 {
			st.fail("no call was answered %s", class)
		}
	}
	if st.agree != st.judged {
		st.fail("the oracle disagreed on %d calls", st.judged-st.agree)
	}
	if len(st.failures) > 0 {
		t.Fatalf("failures:\n%s", strings.Join(st.failures, "\n"))
	}
}

// sequence runs n random calls on a new project.
func (e *env) sequence(t *testing.T, seed uint64, n int, st *seqStats) {
	project := e.newProject(t)
	g := &gen{rng: rand.New(rand.NewPCG(seed, 0)), fx: e.fx, docP: 0.2}
	var done []accepted
	for range n {
		done = append(done, e.step(t, project, g, done, st)...)
		if found := e.oracleProject(t, project); len(found) > 0 {
			st.fail("seed %d: the oracle finds %v", seed, found)
			return
		}
	}
	if seed%2 == 1 {
		e.checkArchive(t, project, true, "201") // the next sequences' global counts are without it
	}
}

// step runs one random step of a sequence on the project, done being the
// calls accepted so far, and returns the call it adds to them, if one.
func (e *env) step(t *testing.T, project rules.ID, g *gen, done []accepted, st *seqStats) []accepted {
	rng := g.rng
	st.calls++
	switch x := rng.Float64(); {
	case x < 0.06 && len(done) > 0:
		st.resends++
		e.sendAgain(t, project, done[rng.IntN(len(done))], st)
	case x < 0.12:
		st.limits++
		e.randomLimit(t, rng, project)
	case x < 0.14 && len(done) > 0:
		st.reuses++
		e.reuse(t, project, done[rng.IntN(len(done))].key, g.call(e.readState(t, project)), st)
	case x < 0.16 && len(done) > 0:
		st.archives++
		e.archivedCalls(t, project, done[rng.IntN(len(done))], g.call(e.readState(t, project)), st)
	default:
		if a, ok := e.randomCall(t, project, g.call(e.readState(t, project)), st); ok {
			return []accepted{a}
		}
	}
	return nil
}

// archivedCalls archives the project, sends it a new call, which is refused
// (409, or a 400 or a 404 before the project is read), and an accepted one
// again, which gets its stored answer; then it unarchives the project.
func (e *env) archivedCalls(t *testing.T, project rules.ID, a accepted, req Request, st *seqStats) {
	e.checkArchive(t, project, true, "201")
	before := e.counts(t)
	o := read(t, e.run(t, e.runner, e.service, project, newKey(), req))
	early := o.status == 400 || (o.status == 404 && o.problem.Code == "VERSION_NOT_FOUND")
	if (o.problem.Code != "PROJECT_ARCHIVED" && !early) || e.counts(t) != before {
		st.fail("archived: %d %s", o.status, o.body)
	}
	e.sendAgain(t, project, a, st)
	e.checkArchive(t, project, false, "201")
}

// randomCall judges a call with the oracle, then runs it.
func (e *env) randomCall(t *testing.T, project rules.ID, req Request, st *seqStats) (accepted, bool) {
	named := func(s string) string { return s }
	before := e.counts(t)
	judged := e.judge(t, e.service, project, req, named)
	key := newKey()
	r := e.run(t, e.runner, e.service, project, key, req)
	o := read(t, r)
	sc := &scene{names: map[string]string{}}
	got := sc.verdict(o)
	class := got
	if o.status == 422 {
		class = "422"
		for _, v := range o.violations {
			st.rules[v.Rule]++
		}
	}
	st.classes[class]++
	if comparable(o) {
		st.judged++
		if got == judged {
			st.agree++
		} else {
			st.fail("the service says [%s], the oracle [%s]: %s", got, judged, show(req))
		}
	}
	if o.status >= 500 {
		st.fail("%s: %s", got, o.body)
	}
	if changed := e.counts(t) != before; changed != (o.status == 200) {
		st.fail("%s, and the rows changed: %v", got, changed)
	}
	return accepted{key, req, string(r.Body)}, o.status == 200
}

// sendAgain sends an accepted call again with its key: the same answer,
// nothing written.
func (e *env) sendAgain(t *testing.T, project rules.ID, a accepted, st *seqStats) {
	before := e.counts(t)
	r := e.run(t, e.runner, e.service, project, a.key, a.req)
	if r.Status != 200 || string(r.Body) != a.body || e.counts(t) != before {
		st.fail("sent again: %d %s, first %s", r.Status, r.Body, a.body)
	}
}

// reuse sends another body with an accepted call's key: 422 (or a 400 or
// 404 the new body gets before the key is looked up), nothing written.
func (e *env) reuse(t *testing.T, project rules.ID, key pgtype.UUID, req Request, st *seqStats) {
	before := e.counts(t)
	o := read(t, e.run(t, e.runner, e.service, project, key, req))
	reused := o.status == 422 && o.problem.Type == "/problems/idempotency-key-reused"
	early := (o.status == 400 || o.status == 404) && o.problem.Code != ""
	if !reused && !early || e.counts(t) != before {
		st.fail("a key reused: %d %s", o.status, o.body)
	}
}

// randomLimit sets the project's limit or all of karukan's near the count
// now: raised, kept, lowered, 0.
func (e *env) randomLimit(t *testing.T, rng *rand.Rand, project rules.ID) {
	var p, g int
	if err := e.admin.QueryRow(t.Context(), `SELECT wip_count_project($1), wip_count_global()`, uuid(project)).Scan(&p, &g); err != nil {
		t.Fatal(err)
	}
	scope, count := &project, p
	if rng.Float64() < 0.3 {
		scope, count = nil, g
	}
	e.limit(t, scope, max(0, []int{0, count - 1, count, count, count + 1, count + 2, count + 4}[rng.IntN(7)]))
}
