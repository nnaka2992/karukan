package api

import (
	"slices"
	"testing"
)

// limits are a table's limits, oldest first.
func (e *env) limits(t *testing.T, sql string, args ...any) []int {
	t.Helper()
	rows, err := e.pool.Query(t.Context(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	var limits []int
	for rows.Next() {
		var limit int
		if err := rows.Scan(&limit); err != nil {
			t.Fatal(err)
		}
		limits = append(limits, limit)
	}
	return limits
}

func TestWIPLimitsAreSet(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	project := e.created(t, "/projects", `{}`)["id"].(string)
	var ids []string
	// Lowering a limit, to 0 too, is never refused; the largest id is the
	// limit now.
	for _, limit := range []string{"3", "0", "2147483647", "1"} {
		got := e.created(t, "/projects/"+project+"/wip-limits", `{"max_wip": `+limit+`}`)
		if len(got) != 1 {
			t.Fatalf("answered %v", got)
		}
		ids = append(ids, got["id"].(string))
	}
	if got := e.limits(t, "SELECT max_wip FROM project_wip_limits WHERE project_id = $1 ORDER BY id", project); len(got) != 4 || got[0] != 3 || got[1] != 0 || got[2] != 2147483647 || got[3] != 1 {
		t.Fatalf("limits %v", got)
	}
	if !slices.IsSorted(ids) || len(slices.Compact(slices.Clone(ids))) != 4 {
		t.Fatalf("ids %v", ids)
	}
	for _, limit := range []string{"10", "0"} {
		e.created(t, "/wip-limits", `{"max_wip": `+limit+`}`)
	}
	if got := e.limits(t, "SELECT max_wip FROM global_wip_limits ORDER BY id"); len(got) != 2 || got[0] != 10 || got[1] != 0 {
		t.Fatalf("global limits %v", got)
	}
}

func TestWIPLimitsAreChecked(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	project := e.created(t, "/projects", `{}`)["id"].(string)
	before := e.written(t)
	for _, path := range []string{"/projects/" + project + "/wip-limits", "/wip-limits"} {
		for body, code := range map[string]string{
			`{"max_wip": -1}`:              "BAD_MAX_WIP",
			`{"max_wip": 2147483648}`:      "BAD_MAX_WIP",
			`{}`:                           "MISSING_FIELD",
			`{"max_wip": null}`:            "MISSING_FIELD",
			`{"max_wip": 1.5}`:             "BAD_JSON",
			`{"max_wip": "3"}`:             "BAD_JSON",
			`{"max_wip": 3, "project": 1}`: "BAD_JSON",
		} {
			e.post(t, path, newKey(), body).refused(t, 400, "invalid-request", code)
		}
	}
	e.post(t, "/projects/p1/wip-limits", newKey(), `{"max_wip": 3}`).refused(t, 400, "invalid-request", "BAD_ID")
	e.post(t, "/projects/"+newKey()+"/wip-limits", newKey(), `{"max_wip": 3}`).refused(t, 404, "not-found", "PROJECT_NOT_FOUND")
	e.unchanged(t, before)
}
