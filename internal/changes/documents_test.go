package changes

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// The prototype's known answers about documents and attach_documents
// (exp.go, cmdKnown), and the refusals before the rules. A document's
// content is internal/api's to check against its schema (its tests); here
// a document goes by its schema's target.
func TestDocumentsAndRecords(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := &answers{scene: e.newScene(t)}
	a.check("setup: A pending with a wait, B depends on A", "200", mk("A", "v1", ""), mk("B", "v1", ""), dep("$B", "$A"), tr("$A", "ip"))
	a.check("  ..", "200", tr("A", "pd"), ow("A"))
	closed := a.check("  ..", "200", cw("A", 0), tr("A", "ip")).answer.Results[0].WaitClose.String()
	a.check("setup: W pending with an open wait", "200", mk("W", "v1", ""), tr("$W", "ip"))
	a.check("  ..", "200", tr("W", "pd"), ow("W"))
	routed(t, a)
	var change string
	if err := e.admin.QueryRow(t.Context(), `SELECT id::text FROM dependency_changes WHERE task_id = $1`, a.ids["B"]).Scan(&change); err != nil {
		t.Fatal(err)
	}
	attached(t, a, change, closed)
	notAttached(t, a)
	if len(a.failed) > 0 || len(a.mismatches) > 0 || a.oracle() != "clean" {
		t.Fatalf("failed %q; the oracle and the rows: %q; the oracle: %s", a.failed, a.mismatches, a.oracle())
	}
	var linked int
	if err := e.admin.QueryRow(t.Context(), `SELECT count(*) FROM task_documents WHERE task_id = $1`, a.ids["A"]).Scan(&linked); err != nil || linked != 3 {
		t.Fatalf("A has %d documents, %v", linked, err)
	}
}

// routed checks that documents go to the records their ops make, by their
// schemas' targets.
func routed(t *testing.T, a *answers) {
	o := a.check("a task with a task document and a status document", "200", withDocs(mk("Dc", "v1", ""), a.doc("a", "task"), a.doc("b", "status")))
	var task, status int
	if err := a.e.admin.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM task_documents WHERE task_id = $1 AND document_id = $2),
		(SELECT count(*) FROM task_status_documents x JOIN task_status s ON s.id = x.status_id
		  WHERE s.task_id = $1 AND s.prev_id IS NULL AND x.document_id = $3)`, o.answer.Results[0].Task, o.answer.Documents["a"], o.answer.Documents["b"]).Scan(&task, &status); err != nil || task != 1 || status != 1 {
		t.Fatalf("task_documents %d, task_status_documents on the first row %d, %v", task, status, err)
	}
	a.check("a schema of another target (wait) on a transition", "400 DOCUMENT_TARGET_MISMATCH", withDocs(tr("Dc", "ip"), a.doc("a", "wait")))
	a.check("a schema of another target on create_task", "400 DOCUMENT_TARGET_MISMATCH", withDocs(mk("Dx", "v1", ""), a.doc("a", "wait")))
	a.doc("a", "status")
	a.check("a document no op uses", "400 DOCUMENT_UNUSED", tr("Dc", "ip"))
	a.check("an op names a document that is not the call's", "400 UNKNOWN_DOCUMENT_REF", withDocs(tr("Dc", "ip"), "zz"))
	a.doc("a", "status")
	o = a.check("one document on the new status rows of two tasks", "200", withDocs(tr("Dc", "ip"), "a"), mk("Dd", "v1", ""), withDocs(tr("$Dd", "ip"), "a"))
	var links, docs int
	if err := a.e.admin.QueryRow(t.Context(), `SELECT count(*), count(DISTINCT document_id) FROM task_status_documents WHERE document_id = $1`,
		o.answer.Documents["a"]).Scan(&links, &docs); err != nil || links != 2 || docs != 1 {
		t.Fatalf("links %d, documents %d, %v", links, docs, err)
	}
}

// attached checks attach_documents on every kind of record: it takes only
// the project's lock.
func attached(t *testing.T, a *answers, change, closed string) {
	for _, c := range []struct {
		label string
		tg    Target
	}{
		{"the project", Target{Kind: str("project"), ID: str("project")}},
		{"a task", Target{Kind: str("task"), ID: str("A")}},
		{"A's latest status row", Target{Kind: str("status"), ID: str(a.status("A"))}},
		{"A's closed wait", Target{Kind: str("wait"), ID: str("w:A:0")}},
		{"the wait's close, by its own id", Target{Kind: str("wait_close"), ID: &closed}},
		{"B's dependency on A", Target{Kind: str("dependency_change"), ID: &change}},
	} {
		a.doc("a", *c.tg.Kind)
		if o, held := a.locksHeld(att(c.tg, "a")); a.verdict(o) != "200" || held != 1 {
			t.Errorf("attach to %s: %s, holding %d locks (only the project's)", c.label, a.verdict(o), held)
		}
	}
	var byWait int
	if err := a.e.admin.QueryRow(t.Context(), `SELECT count(*) FROM wait_close_documents WHERE wait_id = $1`, a.ids["w:A:0"]).Scan(&byWait); err != nil || byWait != 1 {
		t.Fatalf("the close's documents by its wait: %d, %v", byWait, err)
	}
	a.doc("a", "task")
	a.doc("b", "task")
	a.check("one document attached twice to one task, and another", "200", att(Target{Kind: str("task"), ID: str("A")}, "a", "b"),
		att(Target{Kind: str("task"), ID: str("A")}, "a"))
	a.doc("a", "task")
	a.check("attach to a task the call creates", "200", mk("Da", "v1", ""), att(Target{Kind: str("task"), ID: str("$Da")}, "a"))
}

// notAttached checks the targets that are not the project's records (404)
// or that a project's call does not attach to (400): nothing is written.
func notAttached(t *testing.T, a *answers) {
	before := a.e.counts(t)
	a.doc("a", "workflow")
	a.check("attach to a workflow", "400 BAD_TARGET", att(Target{Kind: str("workflow"), ID: str(newKey().String())}, "a"))
	a.doc("a", "version")
	a.check("attach to a version", "400 BAD_TARGET", att(Target{Kind: str("version"), ID: str("v2")}, "a"))
	if after := a.e.counts(t); after != before {
		t.Fatalf("rows %s, before %s", after, before)
	}
	other := a.e.newScene(t)
	other.do(mk("O", "v1", ""), mk("P", "v1", ""), dep("$O", "$P"), tr("$P", "ip"))
	other.do(tr("P", "pd"), ow("P"))
	closed := other.do(cw("P", 0), tr("P", "ip"))
	var change string
	if err := a.e.admin.QueryRow(t.Context(), `SELECT id::text FROM dependency_changes WHERE task_id = $1`, other.ids["O"]).Scan(&change); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		label string
		tg    Target
	}{
		{"another project", Target{Kind: str("project"), ID: str(idText(other.project))}},
		{"another project's task", Target{Kind: str("task"), ID: str(other.ids["O"])}},
		{"a status row of another project's task", Target{Kind: str("status"), ID: str(other.status("O"))}},
		{"a wait of another project's task", Target{Kind: str("wait"), ID: str(other.ids["w:P:0"])}},
		{"a wait's close of another project's task", Target{Kind: str("wait_close"), ID: str(closed.answer.Results[0].WaitClose.String())}},
		{"a dependency change of another project", Target{Kind: str("dependency_change"), ID: &change}},
		{"a task that is not there", Target{Kind: str("task"), ID: str(newKey().String())}},
		{"a wait that is not there", Target{Kind: str("wait"), ID: str(newKey().String())}},
		{"an open wait as a close", Target{Kind: str("wait_close"), ID: str("w:W:0")}},
		{"a status row as a wait", Target{Kind: str("wait"), ID: str(a.status("A"))}},
	} {
		a.doc("a", *c.tg.Kind)
		o := a.check("attach to "+c.label, "404 RECORD_NOT_FOUND", att(c.tg, "a"))
		// The detail names the target's id as the call gave it.
		if id := *a.name(c.tg.ID); !strings.Contains(o.problem.Detail, id) {
			t.Errorf("attach to %s: the detail %q does not name the target %s", c.label, o.problem.Detail, id)
		}
	}
}

// A call that makes no documents answers without "documents" (omitempty
// leaves the empty map out).
func TestAnAnswerWithoutDocumentsHasNoDocuments(t *testing.T) {
	t.Parallel()
	sc := newEnv(t).newScene(t)
	o := sc.do(mk("A", "v1", ""))
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(o.body), &members); err != nil || o.status != 200 {
		t.Fatalf("%d %s: %v", o.status, o.body, err)
	}
	if _, ok := members["documents"]; ok {
		t.Fatalf("the answer has documents: %s", o.body)
	}
	if _, ok := members["results"]; !ok {
		t.Fatalf("the answer has no results: %s", o.body)
	}
}

// What the ops name and is not there: 404, of the op, after the key.
func TestWhatIsNotThere(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := &answers{scene: e.newScene(t)}
	a.check("setup", "200", mk("A", "v1", ""), mk("B", "b1", ""), tr("$A", "ip"))
	a.check("  ..", "200", tr("A", "pd"), ow("A"))
	other := e.newScene(t)
	other.do(mk("O", "v1", ""))
	nobody := newKey().String()
	for _, c := range []struct {
		want string
		ops  []sop
	}{
		{"404 TASK_NOT_FOUND 0", []sop{tr(nobody, "ip")}},
		{"404 TASK_NOT_FOUND 1", []sop{tr("A", "ip"), tr(other.ids["O"], "ip")}},
		{"404 TASK_NOT_FOUND 0", []sop{mk("C", "v1", other.ids["O"])}},
		{"404 TASK_NOT_FOUND 0", []sop{dep("A", nobody)}},
		{"404 TASK_NOT_FOUND 0", []sop{undep(nobody, "A")}},
		{"404 TASK_NOT_FOUND 0", []sop{ow(other.ids["O"])}},
		{"404 TASK_NOT_FOUND 0", []sop{mv(nobody, "v2", "")}},
		{"404 WAIT_NOT_FOUND 0", []sop{{Op: str(closeWait), Task: str("A"), Wait: str(nobody)}}},
		{"404 TASK_NOT_FOUND 0", []sop{{Op: str(closeWait), Task: str(nobody), Wait: str("w:A:0")}}},
		{"404 WAIT_NOT_FOUND 0", []sop{{Op: str(closeWait), Task: str("B"), Wait: str("w:A:0")}}},
		{"404 WAIT_NOT_FOUND 1", []sop{mk("C", "v1", ""), {Op: str(closeWait), Task: str("$C"), Wait: str("w:A:0")}}},
		{"404 VERSION_NOT_FOUND 0", []sop{mk("C", nobody, "")}},
		{"404 VERSION_NOT_FOUND 1", []sop{tr("B", "dg"), mv("A", nobody, "")}},
		{"400 VERSION_NOT_IN_WORKFLOW 0", []sop{mv("B", "v2", "")}},
		// A 400 or a 404 wins over a 422 of an earlier op.
		{"404 TASK_NOT_FOUND 1", []sop{tr("A", "cp"), tr(nobody, "ip")}},
	} {
		o := a.do(c.ops...)
		if got := fmt.Sprintf("%s %d", a.verdict(o), opOf(o)); got != c.want {
			a.failed = append(a.failed, fmt.Sprintf("%s: %s, want %s", show(a.request(c.ops).Operations), got, c.want))
		}
	}
	if o := read(t, e.run(t, e.runner, e.service, newKey().Bytes, newKey(), a.request([]sop{mk("C", "v1", "")}))); a.verdict(o) != "404 PROJECT_NOT_FOUND" || o.problem.Op != nil {
		a.failed = append(a.failed, "a project that is not there: "+o.body)
	}
	if len(a.failed) > 0 || len(a.mismatches) > 0 {
		t.Fatalf("failed:\n%s\nthe oracle and the rows: %q", strings.Join(a.failed, "\n"), a.mismatches)
	}
}

func opOf(o outcome) int {
	if o.problem.Op == nil {
		return -1
	}
	return *o.problem.Op
}
