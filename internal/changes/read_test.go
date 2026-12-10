package changes

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nnaka2992/karukan/internal/problem"
	"github.com/nnaka2992/karukan/internal/request"
	"github.com/nnaka2992/karukan/internal/rules"
)

var (
	idA, idB = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b", "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c"
	someID   = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5d"
	// fresh is an id drawRequest never draws.
	fresh = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5e"
)

// refused says whether err is the 400 code, of op (-1: none).
func refused(err error, code string, op int) bool {
	var p *problem.Problem
	return errors.As(err, &p) && p.Status == 400 && p.Code == code && ((op < 0 && p.Op == nil) || (p.Op != nil && *p.Op == op))
}

func doc(ref string) request.Document {
	return request.Document{Ref: ref, SchemaID: someID, Content: json.RawMessage(`{}`)}
}

func TestReadRefusesWhatTheRequestShows(t *testing.T) {
	create := mk("t", someID, "")
	for _, c := range []struct {
		code string
		op   int
		ops  []Operation
		docs []request.Document
	}{
		{"NO_OPERATIONS", -1, nil, nil},
		{"MISSING_FIELD", 0, []Operation{{}}, nil},
		{"UNKNOWN_OPERATION", 0, []Operation{{Op: str("delete_task")}}, nil},
		{"BAD_OPERATION", 0, []Operation{{Op: str(transition), Task: str(idA), ToState: str(someID), Parent: str(idB)}}, nil},
		{"BAD_OPERATION", 0, []Operation{{Op: str(openWait), Task: str(idA), Target: &Target{}}, {}}, nil},
		{"BAD_OPERATION", 0, []Operation{{Op: str(attachDocuments), Task: str(idA), Target: &Target{}}}, nil},
		{"MISSING_FIELD", 0, []Operation{{Op: str(createTask), Version: str(someID)}}, nil},
		{"MISSING_FIELD", 0, []Operation{{Op: str(createTask), Ref: str(""), Version: str(someID)}}, nil},
		{"BAD_REF", 0, []Operation{{Op: str(createTask), Ref: str(idA), Version: str(someID)}}, nil},
		{"DUPLICATE_REF", 1, []Operation{create, create}, nil},
		{"MISSING_FIELD", 0, []Operation{{Op: str(createTask), Ref: str("t")}}, nil},
		{"BAD_ID", 0, []Operation{{Op: str(createTask), Ref: str("t"), Version: str("v1")}}, nil},
		{"UNKNOWN_REF", 0, []Operation{mk("t", someID, "u")}, nil},
		{"UNKNOWN_REF", 0, []Operation{mk("t", someID, "t")}, nil},
		{"MISSING_FIELD", 0, []Operation{{Op: str(transition), ToState: str(someID)}}, nil},
		{"MISSING_FIELD", 0, []Operation{{Op: str(transition), Task: str(idA)}}, nil},
		{"BAD_ID", 0, []Operation{tr(idA, "ip")}, nil},
		{"UNKNOWN_REF", 1, []Operation{create, tr("u", someID)}, nil},
		{"MISSING_FIELD", 0, []Operation{{Op: str(moveVersion), Task: str(idA)}}, nil},
		{"BAD_ID", 0, []Operation{mv(idA, someID, "x")}, nil},
		{"MULTIPLE_STATE_OPS", 2, []Operation{tr(idA, someID), tr(idB, someID), mv(idA, someID, "")}, nil},
		{"MULTIPLE_STATE_OPS", 2, []Operation{create, tr("t", someID), tr("t", someID)}, nil},
		{"IF_STATUS_OF_NEW_TASK", 1, []Operation{create, {Op: str(transition), Task: str("t"), ToState: str(someID), IfStatus: str(someID)}}, nil},
		{"BAD_ID", 0, []Operation{{Op: str(moveVersion), Task: str(idA), Version: str(someID), IfStatus: str("s1")}}, nil},
		{"BAD_OPERATION", 0, []Operation{{Op: str(openWait), Task: str(idA), IfStatus: str(someID)}}, nil},
		{"MISSING_FIELD", 0, []Operation{{Op: str(openWait)}}, nil},
		{"MISSING_FIELD", 0, []Operation{{Op: str(closeWait), Task: str(idA)}}, nil},
		{"BAD_ID", 0, []Operation{{Op: str(closeWait), Task: str(idA), Wait: str("w")}}, nil},
		{"MISSING_FIELD", 0, []Operation{{Op: str(addDependency), Task: str(idA)}}, nil},
		{"UNKNOWN_REF", 0, []Operation{dep("x", idA)}, nil},
		{"MULTIPLE_DEPENDENCY_CHANGES", 1, []Operation{dep(idA, idB), undep(idA, idB)}, nil},
		{"MISSING_FIELD", 0, []Operation{{Op: str(attachDocuments), Documents: []string{"d1"}}}, []request.Document{doc("d1")}},
		{"NO_DOCUMENTS", 0, []Operation{att(Target{Kind: str("project"), ID: str(idA)})}, nil},
		{"MISSING_FIELD", 0, []Operation{att(Target{ID: str(idA)}, "d1")}, []request.Document{doc("d1")}},
		{"BAD_TARGET", 0, []Operation{att(Target{Kind: str("workflow"), ID: str(idA)}, "d1")}, []request.Document{doc("d1")}},
		{"BAD_TARGET", 0, []Operation{att(Target{Kind: str("version"), ID: str(idA)}, "d1")}, []request.Document{doc("d1")}},
		{"BAD_TARGET", 0, []Operation{att(Target{Kind: str("document"), ID: str(idA)}, "d1")}, []request.Document{doc("d1")}},
		{"MISSING_FIELD", 0, []Operation{att(Target{Kind: str("status")}, "d1")}, []request.Document{doc("d1")}},
		{"BAD_ID", 0, []Operation{att(Target{Kind: str("wait"), ID: str("t")}, "d1")}, []request.Document{doc("d1")}},
		{"BAD_ID", 0, []Operation{att(Target{Kind: str("wait_close"), ID: str("w")}, "d1")}, []request.Document{doc("d1")}},
		{"MISSING_FIELD", 0, []Operation{att(Target{Kind: str("project")}, "d1")}, []request.Document{doc("d1")}},
		{"MISSING_FIELD", 0, []Operation{att(Target{Kind: str("task")}, "d1")}, []request.Document{doc("d1")}},
		{"UNKNOWN_REF", 0, []Operation{att(Target{Kind: str("task"), ID: str("t")}, "d1")}, []request.Document{doc("d1")}},
		{"UNKNOWN_DOCUMENT_REF", 0, []Operation{withDocs(ow(idA), "d2")}, []request.Document{doc("d1")}},
		{"DUPLICATE_REF", 0, []Operation{withDocs(ow(idA), "d1", "d1")}, []request.Document{doc("d1")}},
		{"DOCUMENT_UNUSED", -1, []Operation{ow(idA)}, []request.Document{doc("d1")}},
		{"DUPLICATE_REF", -1, []Operation{withDocs(ow(idA), "d1")}, []request.Document{doc("d1"), doc("d1")}},
	} {
		if _, err := Read(rules.ID{}, Request{Operations: c.ops, Documents: c.docs}, 100); !refused(err, c.code, c.op) {
			t.Errorf("Read(%s) = %v, want %s at op %d", show(c.ops), err, c.code, c.op)
		}
	}
}

// if_status is read as the status row's id, on a transition and on a
// move_version, the nil UUID too; an op without it has none.
func TestReadReadsIfStatus(t *testing.T) {
	const nilUUID = "00000000-0000-0000-0000-000000000000"
	ops := []Operation{tr(idA, someID), mv(idB, someID, ""), tr(fresh, someID)}
	ops[0].IfStatus, ops[1].IfStatus = str(fresh), str(nilUUID)
	c, err := Read(rules.ID{}, Request{Operations: ops}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if c.ops[0].ifStatus == nil || idText(*c.ops[0].ifStatus) != fresh || c.ops[1].ifStatus == nil || idText(*c.ops[1].ifStatus) != nilUUID ||
		c.ops[2].ifStatus != nil {
		t.Fatalf("if_status read as %v, %v and %v", c.ops[0].ifStatus, c.ops[1].ifStatus, c.ops[2].ifStatus)
	}
}

func show(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// The limit on the operations: as many as it is pass, one more is refused.
func TestReadTakesAtMostMaxOperations(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		limit := rapid.IntRange(1, 120).Draw(t, "limit")
		n := rapid.IntRange(1, 121).Draw(t, "operations")
		ops := make([]Operation, n)
		for i := range ops {
			ops[i] = ow(idA)
		}
		_, err := Read(rules.ID{}, Request{Operations: ops}, limit)
		if (n <= limit) != (err == nil) || (err != nil && !refused(err, "TOO_MANY_OPERATIONS", -1)) {
			t.Fatalf("%d operations, limit %d: %v", n, limit, err)
		}
	})
}

// drawn is a request drawn with what Read should make of it.
type drawn struct {
	req       Request
	ops       []op
	exclusive bool
}

// drawRequest draws a request that keeps every rule of Read: ops of every
// kind on tasks by id and by the refs of earlier create_tasks, one state op
// per task, one change per pair, documents each used once.
func drawRequest(t *rapid.T) drawn {
	ids := []string{idA, idB, someID}
	var d drawn
	var refs []string
	stated, pairs := map[string]bool{}, map[[2]string]bool{}
	for i := range rapid.IntRange(1, 12).Draw(t, "ops") {
		task := func(label string) string {
			return rapid.SampledFrom(append(append([]string{}, ids...), refs...)).Draw(t, label)
		}
		o, read := drawOp(t, i, task, &refs, stated, pairs)
		if *o.Op == attachDocuments || rapid.Bool().Draw(t, "document") {
			ref := fmt.Sprintf("d%d", i)
			o.Documents = []string{ref}
			read.docs = []string{ref}
			d.req.Documents = append(d.req.Documents, doc(ref))
		}
		d.req.Operations = append(d.req.Operations, o)
		d.ops = append(d.ops, read)
		d.exclusive = d.exclusive || read.kind == addDependency || read.kind == removeDependency
	}
	return d
}

// key is a task's key as Read makes it.
func key(s string) rules.TaskKey {
	for _, id := range []string{idA, idB, someID} {
		if s == id {
			return rules.TaskKey{ID: mustID(id)}
		}
	}
	return rules.TaskKey{Ref: s}
}

func mustID(s string) rules.ID {
	id, err := idOf(0, "id", &s)
	if err != nil {
		panic(err)
	}
	return id
}

// drawOp draws op i and what Read makes of it.
func drawOp(t *rapid.T, i int, task func(string) string, refs *[]string, stated map[string]bool, pairs map[[2]string]bool) (Operation, op) {
	switch kind := rapid.SampledFrom([]string{createTask, transition, moveVersion, openWait, closeWait, addDependency, attachDocuments}).Draw(t, "kind"); kind {
	case createTask:
		ref := fmt.Sprintf("t%d", i)
		parent := ""
		if rapid.Bool().Draw(t, "parent") {
			parent = task("parent")
		}
		*refs = append(*refs, ref)
		return mk(ref, someID, parent), op{kind: kind, ref: ref, version: mustID(someID), parent: key(parent)}
	case transition, moveVersion:
		on := task("task")
		if stated[on] {
			return ow(on), op{kind: openWait, task: key(on)}
		}
		stated[on] = true
		if kind == transition {
			return tr(on, idB), op{kind: kind, task: key(on), toState: mustID(idB)}
		}
		return mv(on, someID, ""), op{kind: kind, task: key(on), version: mustID(someID)}
	case closeWait:
		on := task("task")
		return Operation{Op: str(closeWait), Task: &on, Wait: str(idA)}, op{kind: kind, task: key(on), wait: mustID(idA)}
	case addDependency:
		on, of := task("task"), task("depends_on")
		if pairs[[2]string{on, of}] {
			return ow(on), op{kind: openWait, task: key(on)}
		}
		pairs[[2]string{on, of}] = true
		return dep(on, of), op{kind: kind, task: key(on), dependsOn: key(of)}
	case attachDocuments:
		return att(Target{Kind: str("project"), ID: str(idA)}), op{kind: kind, target: "project", record: mustID(idA)}
	}
	on := task("task")
	return ow(on), op{kind: openWait, task: key(on)}
}

// A request that keeps Read's rules is read as drawn.
func TestReadReadsWhatKeepsItsRules(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		d := drawRequest(t)
		c, err := Read(rules.ID{1}, d.req, 100)
		if err != nil {
			t.Fatalf("Read(%s) = %v", show(d.req), err)
		}
		if show(c.ops) != show(d.ops) || fmt.Sprint(c.ops) != fmt.Sprint(d.ops) || c.exclusive != d.exclusive || len(c.Documents()) != len(d.req.Documents) {
			t.Fatalf("Read(%s) = %+v, want %+v", show(d.req), c.ops, d.ops)
		}
	})
}

// A request that keeps Read's rules but one is refused for that one, at
// its op.
func TestReadRefusesTheOneBrokenRule(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		d := drawRequest(t)
		n := len(d.req.Operations)
		at := rapid.IntRange(0, n).Draw(t, "at")
		var bad Operation
		code := rapid.SampledFrom([]string{"UNKNOWN_REF", "MULTIPLE_STATE_OPS", "MULTIPLE_DEPENDENCY_CHANGES", "BAD_ID", "UNKNOWN_DOCUMENT_REF"}).Draw(t, "code")
		ops := append([]Operation{}, d.req.Operations[:at]...)
		switch code {
		case "UNKNOWN_REF":
			bad = ow("nobody")
		case "MULTIPLE_STATE_OPS":
			ops = append(ops, tr(fresh, idB))
			bad = mv(fresh, someID, "")
		case "MULTIPLE_DEPENDENCY_CHANGES":
			ops = append(ops, dep(fresh, someID))
			bad = undep(fresh, someID)
		case "BAD_ID":
			bad = tr(idB, "x")
		default:
			bad = withDocs(ow(idA), "nothing")
		}
		ops = append(ops, bad)
		_, err := Read(rules.ID{}, Request{Operations: ops, Documents: d.req.Documents}, 100)
		if !refused(err, code, len(ops)-1) {
			t.Fatalf("Read(%s) = %v, want %s at op %d", show(ops), err, code, len(ops)-1)
		}
	})
}

// Route names every kind of record an op attaches documents to.
func TestRouteNamesEveryKind(t *testing.T) {
	c, err := Read(rules.ID{}, Request{Operations: []Operation{withDocs(mk("t", someID, ""), "d1")}, Documents: []request.Document{doc("d1")}}, 100)
	if err != nil {
		t.Fatal(err)
	}
	docs := c.Documents()
	docs[0].Target = "wait"
	err = c.Route(docs)
	if !refused(err, "DOCUMENT_TARGET_MISMATCH", 0) || !strings.Contains(err.Error(), `document "d1" has a schema for wait records; the op attaches it to a task or status`) {
		t.Fatalf("Route = %v", err)
	}
}
