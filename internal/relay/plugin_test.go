package relay

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The Claude Code plugin runs karukan mcp: the repository is its
// marketplace (.claude-plugin/marketplace.json), and the plugin's directory
// holds its manifest (.claude-plugin/plugin.json) and its MCP server
// (.mcp.json). Claude Code itself is not in CI, so these tests check the
// files as its docs describe them.

// root is the repository's root, from this package's directory.
var root = filepath.Join("..", "..")

// marketplace is .claude-plugin/marketplace.json: name, owner.name and
// plugins are required, and each plugin's name and source.
type marketplace struct {
	Name  string `json:"name"`
	Owner struct {
		Name string `json:"name"`
	} `json:"owner"`
	Plugins []struct {
		Name   string `json:"name"`
		Source string `json:"source"`
	} `json:"plugins"`
}

// manifest is a plugin's .claude-plugin/plugin.json: name is required.
type manifest struct {
	Name        string                     `json:"name"`
	Description string                     `json:"description"`
	UserConfig  map[string]json.RawMessage `json:"userConfig"`
}

// option is a userConfig option: every key Claude Code takes, which fails
// to load a plugin whose option has another; type, title and description
// are required.
type option struct {
	Type        string `json:"type"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
	Default     any    `json:"default"`
	Options     any    `json:"options"`
	Multiple    bool   `json:"multiple"`
	Sensitive   bool   `json:"sensitive"`
	Min         any    `json:"min"`
	Max         any    `json:"max"`
}

// servers is a plugin's .mcp.json.
type servers struct {
	MCPServers map[string]struct {
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env"`
	} `json:"mcpServers"`
}

// optionRef is a reference to a userConfig option's value, as Claude Code
// substitutes it.
var optionRef = regexp.MustCompile(`\$\{user_config\.([^}]+)\}`)

// decode reads the JSON file at path into v.
func decode(t *testing.T, path string, v any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// The marketplace lists the plugin by a path in the repository, and the
// plugin's manifest has its name.
func TestThePluginIsInTheMarketplace(t *testing.T) {
	var m marketplace
	decode(t, filepath.Join(root, ".claude-plugin", "marketplace.json"), &m)
	if m.Name == "" || m.Owner.Name == "" || len(m.Plugins) == 0 {
		t.Fatalf("the marketplace needs name, owner.name and plugins: %+v", m)
	}
	for _, p := range m.Plugins {
		dir, ok := strings.CutPrefix(p.Source, "./")
		if p.Name == "" || !ok || slices.Contains(strings.Split(dir, "/"), "..") {
			t.Fatalf("a plugin needs a name, and a source in the repository that starts with ./: %+v", p)
		}
		var plugin manifest
		decode(t, filepath.Join(root, dir, ".claude-plugin", "plugin.json"), &plugin)
		if plugin.Name != p.Name || plugin.Description == "" {
			t.Errorf("%s's manifest has the name %q and the description %q; want %q and one", dir, plugin.Name, plugin.Description, p.Name)
		}
	}
}

// pluginOptions is the plugin's userConfig options, by key.
func pluginOptions(t *testing.T) map[string]option {
	t.Helper()
	var plugin manifest
	decode(t, filepath.Join(root, "claude-plugin", ".claude-plugin", "plugin.json"), &plugin)
	options := map[string]option{}
	for key, raw := range plugin.UserConfig {
		var o option
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if err := d.Decode(&o); err != nil {
			t.Fatalf("userConfig.%s: %v", key, err)
		}
		types := []string{"string", "number", "boolean", "directory", "file"}
		if !slices.Contains(types, o.Type) || o.Title == "" || o.Description == "" {
			t.Errorf("userConfig.%s needs a type of %v, a title and a description: %+v", key, types, o)
		}
		options[key] = o
	}
	return options
}

// relayVariables is every variable Load reads, as it reads them when each
// is set.
func relayVariables(t *testing.T) []string {
	t.Helper()
	var read []string
	if _, err := Load(func(name string) (string, bool) {
		read = append(read, name)
		return "https://karukan.example/mcp", true
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(read)
	return read
}

// The plugin's MCP server is karukan mcp. It passes every variable that
// Load reads and no other, each from an option of the plugin, and every
// option goes to one.
func TestThePluginRunsTheRelay(t *testing.T) {
	options := pluginOptions(t)
	var s servers
	decode(t, filepath.Join(root, "claude-plugin", ".mcp.json"), &s)
	server, ok := s.MCPServers["karukan"]
	if len(s.MCPServers) != 1 || !ok || server.Command != "karukan" || !slices.Equal(server.Args, []string{"mcp"}) {
		t.Fatalf("the plugin's one server, karukan, runs karukan mcp: %+v", s)
	}
	if got, want := slices.Sorted(maps.Keys(server.Env)), relayVariables(t); !slices.Equal(got, want) {
		t.Errorf("the plugin sets %v; want the variables karukan mcp reads, %v", got, want)
	}
	used := map[string]bool{}
	for _, value := range server.Env {
		for _, ref := range optionRef.FindAllStringSubmatch(value, -1) {
			used[ref[1]] = true
		}
	}
	if got, want := slices.Sorted(maps.Keys(used)), slices.Sorted(maps.Keys(options)); !slices.Equal(got, want) {
		t.Errorf("the server's env reads the options %v; want the ones the manifest declares, %v", got, want)
	}
}
