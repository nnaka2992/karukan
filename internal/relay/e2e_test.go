package relay

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nnaka2992/karukan/internal/id"
)

// The tools, in the order a client is given them: /mcp has them all,
// /mcp/readonly the reads.
var (
	toolNames = []string{
		"apply_changes", "archive_project", "attach_workflow_documents", "create_project", "create_workflow",
		"get_content_schema", "get_documents", "get_global_wip", "get_project", "get_task", "get_workflow", "list_task_records",
		"register_content_schema", "register_workflow_version", "search", "set_wip_limit", "unarchive_project",
	}
	readNames = []string{
		"get_content_schema", "get_documents", "get_global_wip", "get_project", "get_task", "get_workflow", "list_task_records", "search",
	}
)

// The clients of each era: of 2026-07-28, of 2025-11-25, and of 2025-06-18,
// the version some clients still begin with.
var versions = []string{"2026-07-28", "2025-11-25", "2025-06-18"}

// names is the names of the tools cs lists.
func names(t *testing.T, cs *sdk.ClientSession) []string {
	t.Helper()
	list, err := cs.ListTools(bounded(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// call calls the tool name with args, which must succeed, and returns its
// structured content.
func call(t *testing.T, cs *sdk.ClientSession, name string, args map[string]any) map[string]any {
	t.Helper()
	res, err := cs.CallTool(bounded(t), &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil || res.IsError {
		t.Fatalf("%s %v: %v %+v", name, args, err, res)
	}
	var out map[string]any
	raw, err := json.Marshal(res.StructuredContent)
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A client of each era uses karukan's /mcp through the relay, with mutual
// TLS: it lists the tools, writes a WIP limit, and reads it back. Every
// request carried the client's certificate, and the headers of its
// version: none before initialize chose it; MCP-Protocol-Version on the
// others; from 2026-07-28, Mcp-Method too, and Mcp-Name on a call.
func TestTheRelayServesEachEra(t *testing.T) {
	t.Parallel()
	k := newKarukan(t)
	for i, version := range versions {
		cs := start(t, k.config(t, "/mcp")).session(t, version)
		if got := names(t, cs); !slices.Equal(got, toolNames) {
			t.Fatalf("%s lists %v", version, got)
		}
		limit := float64(i + 3)
		call(t, cs, "set_wip_limit", map[string]any{"idempotency_key": id.V7(time.Now()).String(), "max_wip": limit})
		if got := call(t, cs, "get_global_wip", map[string]any{}); got["limit"] != limit || got["count"] != 0.0 {
			t.Fatalf("%s reads %v", version, got)
		}
		want := sawOfEra(version, 2, []seen{{"", "tools/list", "", 0}, {"", "tools/call", "set_wip_limit", 0}, {"", "tools/call", "get_global_wip", 0}})
		if got := k.seen.take(); !slices.Equal(got, want) {
			t.Fatalf("%s: the server saw %+v, want %+v", version, got, want)
		}
	}
}

// Through the relay, /mcp/readonly lists the read tools alone, to a client
// of each era.
func TestTheRelayServesTheReadOnlyEndpoint(t *testing.T) {
	t.Parallel()
	k := newKarukan(t)
	for _, version := range versions {
		cs := start(t, k.config(t, "/mcp/readonly")).session(t, version)
		if got := names(t, cs); !slices.Equal(got, readNames) {
			t.Fatalf("%s lists %v", version, got)
		}
	}
}
