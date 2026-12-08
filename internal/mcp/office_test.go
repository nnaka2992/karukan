package mcp

import (
	"testing"
)

// office is a scene with a record of every kind the read tools read,
// written through the API.
//
// Workflow w (with document dw) has two versions. v1 has the states todo,
// doing and done; it counts doing as WIP and finishes in done. v2 carries
// them over, renames todo to backlog, and adds blocked; it has
// sibling-only dependencies and a document (dv).
//
// Project p (with document dp, WIP limit 5) has five tasks:
//   - a, in v1 todo, with a task document (ta) and a status document (sa);
//     ready;
//   - b, created in v1 todo, moved to v2 (still todo, there named backlog),
//     then to doing, blocked (opening wait w0, with document wd), doing
//     (closing w0, with document wcd) and blocked (opening w1): six status
//     rows;
//   - c, b's child, in v1 todo; ready;
//   - d, in v1 todo, depending on a (added, removed and added again with
//     document dcd), so not ready;
//   - e, in v2 todo (backlog); ready.
//
// So one task, b, is in a WIP state (blocked, in v2), in p and in all of
// karukan, which has no limit.
type office struct {
	schema                           map[string]string
	w, v1, v2                        string
	todo, doing, done, blocked       string
	p                                string
	a, b, c, d, e                    string
	w0, w1                           string
	dw, dv, dp, ta, sa, wd, wcd, dcd string
	bStatuses, dChanges, aStatus     []string
}

func newOffice(t *testing.T, e *env) *office {
	t.Helper()
	o := &office{schema: map[string]string{}}
	for _, target := range []string{"workflow", "version", "project", "task", "status", "wait", "wait_close", "dependency_change"} {
		o.schema[target] = e.write(t, "/content-schemas", map[string]any{"target": target, "schema": map[string]any{"type": "object"}})["id"].(string)
	}
	o.definitions(t, e)
	o.tasks(t, e)
	return o
}

// doc is a document of a request, of target's schema.
func (o *office) doc(ref, target string, content any) map[string]any {
	return map[string]any{"ref": ref, "schema_id": o.schema[target], "content": content}
}

func (o *office) definitions(t *testing.T, e *env) {
	t.Helper()
	w := e.write(t, "/workflows", map[string]any{"documents": []any{o.doc("dw", "workflow", map[string]any{"goal": "ship"})}})
	o.w, o.dw = w["id"].(string), w["documents"].(map[string]any)["dw"].(string)
	v1 := e.write(t, "/workflows/"+o.w+"/versions", map[string]any{
		"states":        []any{state0("todo"), state0("doing"), state0("done")},
		"initial_state": "todo", "transitions": [][2]string{{"todo", "doing"}, {"doing", "done"}},
		"finished_states": []string{"done"}, "wip_states": []string{"doing"},
	})
	o.v1 = v1["id"].(string)
	states := v1["states"].(map[string]any)
	o.todo, o.doing, o.done = states["todo"].(string), states["doing"].(string), states["done"].(string)
	v2 := e.write(t, "/workflows/"+o.w+"/versions", map[string]any{
		"states": []any{
			map[string]any{"id": o.todo, "name": "backlog"}, map[string]any{"id": o.doing, "name": "doing"},
			state0("blocked"), map[string]any{"id": o.done, "name": "done"},
		},
		"initial_state":  o.todo,
		"transitions":    [][2]string{{o.todo, o.doing}, {o.doing, "blocked"}, {"blocked", o.doing}, {o.doing, o.done}},
		"conditions":     []any{map[string]any{"state": o.done, "relation": "child"}},
		"blocked_states": []string{"blocked"}, "finished_states": []string{o.done}, "wip_states": []string{o.doing, "blocked"},
		"max_depth": 3, "sibling_only_dependencies": true,
		"documents": []any{o.doc("dv", "version", map[string]any{"why": "blocked work"})},
	})
	o.v2, o.blocked = v2["id"].(string), v2["states"].(map[string]any)["blocked"].(string)
	o.dv = v2["documents"].(map[string]any)["dv"].(string)
}

// state0 is a new state of a version, whose ref is its name.
func state0(name string) map[string]any {
	return map[string]any{"ref": name, "name": name}
}

func (o *office) tasks(t *testing.T, e *env) {
	t.Helper()
	p := e.write(t, "/projects", map[string]any{"documents": []any{o.doc("dp", "project", map[string]any{"n": 1})}})
	o.p, o.dp = p["id"].(string), p["documents"].(map[string]any)["dp"].(string)
	e.write(t, "/projects/"+o.p+"/wip-limits", map[string]any{"max_wip": 5})
	first := o.changes(t, e, []any{
		o.doc("ta", "task", map[string]any{"title": "write"}), o.doc("sa", "status", map[string]any{"why": "new"}),
	}, []any{
		map[string]any{"op": "create_task", "ref": "a", "version": o.v1, "documents": []string{"ta", "sa"}},
		map[string]any{"op": "create_task", "ref": "b", "version": o.v1},
		map[string]any{"op": "create_task", "ref": "c", "version": o.v1, "parent": "b"},
		map[string]any{"op": "create_task", "ref": "d", "version": o.v1},
		map[string]any{"op": "add_dependency", "task": "d", "depends_on": "a"},
		map[string]any{"op": "create_task", "ref": "e", "version": o.v2},
	})
	o.a, o.b, o.c, o.d, o.e = first.task(0), first.task(1), first.task(2), first.task(3), first.task(5)
	o.aStatus, o.bStatuses, o.dChanges = []string{first.of(0, "status")}, []string{first.of(1, "status")}, []string{first.of(4, "dependency_change")}
	o.ta, o.sa = first.docs["ta"].(string), first.docs["sa"].(string)
	o.bStatuses = append(o.bStatuses, o.changes(t, e, nil, []any{map[string]any{"op": "move_version", "task": o.b, "version": o.v2}}).of(0, "status"))
	o.bStatuses = append(o.bStatuses, o.changes(t, e, nil, []any{map[string]any{"op": "transition", "task": o.b, "to_state": o.doing}}).of(0, "status"))
	// A task waits only in a blocked state (W5).
	waited := o.changes(t, e, []any{o.doc("wd", "wait", map[string]any{"for": "review"})}, []any{
		map[string]any{"op": "transition", "task": o.b, "to_state": o.blocked},
		map[string]any{"op": "open_wait", "task": o.b, "documents": []string{"wd"}},
	})
	o.bStatuses, o.w0, o.wd = append(o.bStatuses, waited.of(0, "status")), waited.of(1, "wait"), waited.docs["wd"].(string)
	closed := o.changes(t, e, []any{o.doc("wcd", "wait_close", map[string]any{"done": true})}, []any{
		map[string]any{"op": "close_wait", "task": o.b, "wait": o.w0, "documents": []string{"wcd"}},
		map[string]any{"op": "transition", "task": o.b, "to_state": o.doing},
		map[string]any{"op": "remove_dependency", "task": o.d, "depends_on": o.a},
	})
	o.bStatuses, o.dChanges = append(o.bStatuses, closed.of(1, "status")), append(o.dChanges, closed.of(2, "dependency_change"))
	o.wcd = closed.docs["wcd"].(string)
	again := o.changes(t, e, []any{o.doc("dcd", "dependency_change", map[string]any{"why": "again"})}, []any{
		map[string]any{"op": "transition", "task": o.b, "to_state": o.blocked},
		map[string]any{"op": "open_wait", "task": o.b},
		map[string]any{"op": "add_dependency", "task": o.d, "depends_on": o.a, "documents": []string{"dcd"}},
	})
	o.bStatuses, o.w1, o.dChanges = append(o.bStatuses, again.of(0, "status")), again.of(1, "wait"), append(o.dChanges, again.of(2, "dependency_change"))
	o.dcd = again.docs["dcd"].(string)
}

// changed is the answer of a project's changes.
type changed struct {
	t       *testing.T
	results []any
	docs    map[string]any
}

func (o *office) changes(t *testing.T, e *env, documents, operations []any) changed {
	t.Helper()
	body := map[string]any{"operations": operations}
	if documents != nil {
		body["documents"] = documents
	}
	answer := e.write(t, "/projects/"+o.p+"/changes", body)
	docs, _ := answer["documents"].(map[string]any)
	return changed{t, answer["results"].([]any), docs}
}

// of is the id of the record of kind that operation op wrote.
func (c changed) of(op int, kind string) string {
	c.t.Helper()
	id, ok := c.results[op].(map[string]any)[kind].(string)
	if !ok {
		c.t.Fatalf("operation %d wrote no %s: %v", op, kind, c.results[op])
	}
	return id
}

// task is the task operation op created.
func (c changed) task(op int) string { return c.of(op, "task") }
