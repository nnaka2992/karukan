package api

import (
	"encoding/json"
	"strings"
	"testing"
)

// Every statement a write runs, failing, fails the write: 500, nothing
// written, the error logged. Each fails here because karukan_service, whose
// grants the service's role has (db/migrations/0003), loses the privilege
// the statement needs in the test's database.
func TestAFailedStatementWritesNothing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		revoke string
		// setup makes what the write needs, before the privilege is
		// revoked, and returns the write's path and body.
		setup func(t *testing.T, e *env) (string, string)
	}{
		{"the key's lookup", "REVOKE SELECT ON requests FROM %s", project},
		{"the key's insert", "REVOKE INSERT ON requests FROM %s", project},
		{"a content schema", "REVOKE INSERT ON content_schemas FROM %s", func(*testing.T, *env) (string, string) {
			return "/content-schemas", `{"target": "task", "schema": {}}`
		}},
		{"a document's schema", "REVOKE SELECT ON content_schemas FROM %s", projectDocument},
		{"a workflow", "REVOKE INSERT ON workflows FROM %s", func(*testing.T, *env) (string, string) { return "/workflows", `{}` }},
		{"a project", "REVOKE INSERT ON projects FROM %s", project},
		{"a document", "REVOKE INSERT ON documents FROM %s", projectDocument},
		{"a project's document", "REVOKE INSERT ON project_documents FROM %s", projectDocument},
		{"a workflow's document", "REVOKE INSERT ON workflow_documents FROM %s", workflowDocument},
		{"whether a workflow is there", "REVOKE SELECT ON workflows FROM %s", workflowDocument},
		{"whether a workflow is there for a version", "REVOKE SELECT ON workflows FROM %s", registration},
		{"the carried-over states", "REVOKE SELECT ON version_states FROM %s", registration},
		{"a version's ids", "REVOKE EXECUTE ON FUNCTION uuidv7() FROM PUBLIC", registration},
		{"a version", "REVOKE INSERT ON versions FROM %s", registration},
		{"a version's document", "REVOKE INSERT ON version_documents FROM %s", registration},
		{"whether a version is there", "REVOKE SELECT ON versions FROM %s", versionDocument},
		{"a project's change", "REVOKE INSERT ON task_status FROM %s", change},
		{"a version a change names", "REVOKE SELECT ON versions FROM %s", change},
		{"the WIP lock", "REVOKE EXECUTE ON FUNCTION pg_advisory_xact_lock(integer, integer) FROM PUBLIC", globalLimit},
		{"a global WIP limit", "REVOKE INSERT ON global_wip_limits FROM %s", globalLimit},
		{"a project's WIP limit", "REVOKE INSERT ON project_wip_limits FROM %s", func(t *testing.T, e *env) (string, string) {
			return "/projects/" + e.created(t, "/projects", `{}`)["id"].(string) + "/wip-limits", `{"max_wip": 1}`
		}},
		{"whether a limit's project is archived", "REVOKE SELECT ON project_archive_changes FROM %s", func(t *testing.T, e *env) (string, string) {
			return "/projects/" + e.created(t, "/projects", `{}`)["id"].(string) + "/wip-limits", `{"max_wip": 1}`
		}},
		{"a project's archive", "REVOKE INSERT ON project_archive_changes FROM %s", func(t *testing.T, e *env) (string, string) {
			return "/projects/" + e.created(t, "/projects", `{}`)["id"].(string) + "/archive", `{}`
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			path, body := c.setup(t, e)
			e.exec(t, strings.ReplaceAll(c.revoke, "%s", "karukan_service"))
			before := e.written(t)
			e.post(t, path, newKey(), body).refused(t, 500, "internal", "")
			e.unchanged(t, before)
			if !strings.Contains(e.logged.String(), "permission denied") {
				t.Fatalf("logged %s", e.logged)
			}
		})
	}
}

func project(*testing.T, *env) (string, string) { return "/projects", `{}` }

func projectDocument(t *testing.T, e *env) (string, string) {
	return "/projects", documents(e.schema(t, "project", goal), `{"goal": "a"}`)
}

func workflowDocument(t *testing.T, e *env) (string, string) {
	return "/workflows/" + e.created(t, "/workflows", `{}`)["id"].(string) + "/documents", documents(e.schema(t, "workflow", goal), `{"goal": "a"}`)
}

func globalLimit(*testing.T, *env) (string, string) { return "/wip-limits", `{"max_wip": 1}` }

// registration is a registration with a document and a carried-over state.
func registration(t *testing.T, e *env) (string, string) {
	workflow := e.created(t, "/workflows", `{}`)["id"].(string)
	states := e.stateIDs(t, e.registered(t, workflow, v1)["id"].(string))
	d := vdef{states: []string{"a", "b"}, carried: map[string]string{"b": states["done"]}, initial: "a", trans: []string{"a>b"},
		finished: []string{"b"}, documents: json.RawMessage(`[{"ref": "d1", "schema_id": "` + e.schema(t, "version", goal) + `", "content": {"goal": "a"}}]`)}
	return "/workflows/" + workflow + "/versions", d.body()
}

func versionDocument(t *testing.T, e *env) (string, string) {
	workflow := e.created(t, "/workflows", `{}`)["id"].(string)
	version := e.registered(t, workflow, v1)["id"].(string)
	return "/workflows/" + workflow + "/versions/" + version + "/documents", documents(e.schema(t, "version", goal), `{"goal": "a"}`)
}

// change is a project's change.
func change(t *testing.T, e *env) (string, string) {
	f := e.changeFixture(t)
	return f.path(), `{"operations": [{"op": "create_task", "ref": "t1", "version": "` + f.version + `"}]}`
}
