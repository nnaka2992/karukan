package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

// mirror sets in h the Mcp-Param headers of m, a tools/call of 2026-07-28,
// as its tool's x-mcp-header annotations ask. When the server has not
// listed the tool yet, mirror first asks the server for its tools; when
// it cannot, the call goes without, and the server judges it.
func (p *pipe) mirror(ctx context.Context, h http.Header, m message) {
	bindings, known := p.bindings(m.name)
	if !known {
		if err := p.listTools(ctx, h.Get("MCP-Protocol-Version")); err != nil {
			p.log.Warn("cannot list the tools, to mirror the arguments of a call", "tool", m.name, "error", err)
		}
		bindings, _ = p.bindings(m.name)
	}
	setParams(h, bindings, m.arguments)
}

// bindings are the bindings of the tool name, and whether the server
// listed it.
func (p *pipe) bindings(name string) ([]binding, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	b, ok := p.tools[name]
	return b, ok
}

// maxPages is the most pages of tools/list that the relay reads for itself.
const maxPages = 100

// toolsListID is the id of the relay's own tools/list requests, whose
// answers do not reach the client.
const toolsListID = `"karukan-relay-tools-list"`

// listTools asks the server for its tools at protocol version, page by
// page, and learns them.
func (p *pipe) listTools(ctx context.Context, version string) error {
	cursor := ""
	for range maxPages {
		tools, next, err := p.listPage(ctx, version, cursor)
		if err != nil {
			return err
		}
		p.learn(tools)
		if next == "" {
			return nil
		}
		cursor = next
	}
	return fmt.Errorf("the server listed tools on more than %d pages", maxPages)
}

// listPage asks the server for the page of tools at cursor: its tools, and
// the cursor of the next page ("" for none).
func (p *pipe) listPage(ctx context.Context, version, cursor string) ([]json.RawMessage, string, error) {
	params := map[string]any{"_meta": map[string]any{
		"io.modelcontextprotocol/protocolVersion": version, "io.modelcontextprotocol/clientCapabilities": map[string]any{},
	}}
	if cursor != "" {
		params["cursor"] = cursor
	}
	raw, _ := json.Marshal(map[string]any{ // never fails: strings and maps
		"jsonrpc": "2.0", "id": json.RawMessage(toolsListID), "method": "tools/list", "params": params,
	})
	var page struct {
		Result struct {
			Tools      []json.RawMessage `json:"tools"`
			NextCursor string            `json:"nextCursor"`
		} `json:"result"`
		Error json.RawMessage `json:"error"`
	}
	waiting := map[string]bool{idKey(json.RawMessage(toolsListID)): true}
	err := p.exchange(ctx, raw, header(message{method: "tools/list"}, version), waiting, func(a answer) {
		if len(waiting) == 0 { // a answered it
			_ = json.Unmarshal(a.line, &page) // a member of another type stays empty
		}
	})
	if err == nil && len(waiting) > 0 {
		err = errors.New("the server did not answer tools/list")
	}
	if err == nil && page.Error != nil {
		err = fmt.Errorf("the server refused tools/list: %s", page.Error)
	}
	return page.Result.Tools, page.Result.NextCursor, err
}

// learnTools reads line, a tools/list result: it learns its tools, and
// leaves out each invalid one, as 2026-07-28 has a client do. line is
// rewritten only when a tool is left out; one that is not a result with
// tools stays as it came.
func (p *pipe) learnTools(line []byte) []byte {
	var top, result map[string]json.RawMessage
	var tools []json.RawMessage
	if json.Unmarshal(line, &top) != nil || json.Unmarshal(top["result"], &result) != nil || json.Unmarshal(result["tools"], &tools) != nil {
		return line
	}
	valid := p.learn(tools)
	if len(valid) == len(tools) {
		return line
	}
	// Never fail: raw JSON from line, in maps.
	result["tools"], _ = json.Marshal(valid)
	top["result"], _ = json.Marshal(result)
	out, _ := json.Marshal(top)
	return out
}

// learn keeps the bindings of each valid tool of tools, and returns the
// valid ones. Each invalid one is logged.
func (p *pipe) learn(tools []json.RawMessage) []json.RawMessage {
	valid := make([]json.RawMessage, 0, len(tools))
	for _, raw := range tools {
		var tool struct {
			Name        string          `json:"name"`
			InputSchema json.RawMessage `json:"inputSchema"`
		}
		_ = json.Unmarshal(raw, &tool) // a member of another type stays empty
		bindings, err := toolBindings(tool.InputSchema)
		if err != nil {
			p.log.Warn("a tool the server listed is invalid, and left out", "tool", tool.Name, "error", err)
			continue
		}
		p.mu.Lock()
		p.tools[tool.Name] = bindings
		p.mu.Unlock()
		valid = append(valid, raw)
	}
	return valid
}
