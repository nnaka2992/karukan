package relay

import (
	"encoding/json"
	"fmt"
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
// files as Claude Code 2.1.333 reads them (its docs, and the manifest
// schema in its binary).
//
// Keys are compared exactly: encoding/json would match a struct's field in
// any case, and Claude Code does not, so the files are read as objects of
// raw members (members), never into structs.

// root is the repository's root, from this package's directory.
var root = filepath.Join("..", "..")

// pluginOptions are the plugin's userConfig options: each one's type,
// whether it is required, a value for it, and the field of Config that the
// variable it is passed in sets.
var pluginOptions = map[string]struct {
	kind     string
	required bool
	value    string
	field    func(Config) string
}{
	"url":       {"string", true, "https://karukan.example/mcp", func(c Config) string { return c.URL }},
	"cert_file": {"file", false, "/client.crt", func(c Config) string { return c.CertFile }},
	"key_file":  {"file", false, "/client.key", func(c Config) string { return c.KeyFile }},
	"ca_file":   {"file", false, "/server-ca.crt", func(c Config) string { return c.CAFile }},
}

// optionKey is a userConfig option's key, as the manifest schema takes it.
var optionKey = regexp.MustCompile(`^[A-Za-z_]\w*$`)

// optionFields are the members a userConfig option may have: Claude Code
// fails to load a plugin whose option has another.
var optionFields = []string{"type", "title", "description", "required", "default", "options", "multiple", "sensitive", "min", "max"}

// optionRef is a reference to an option's value, as Claude Code substitutes
// it.
var optionRef = regexp.MustCompile(`\$\{user_config\.([^}]+)\}`)

// file is the contents of the file at parts, under root.
func file(t *testing.T, parts ...string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(append([]string{root}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// members is the JSON object raw's members, by their exact keys. It fails
// the test unless every key of required is there.
func members(t *testing.T, where string, raw []byte, required ...string) map[string]json.RawMessage {
	t.Helper()
	m := value[map[string]json.RawMessage](t, where, raw)
	for _, key := range required {
		if _, ok := m[key]; !ok {
			t.Fatalf("%s has no %q (keys are compared exactly): %s", where, key, raw)
		}
	}
	return m
}

// value is raw decoded as a T, which is no struct.
func value[T any](t *testing.T, where string, raw []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%s: %v", where, err)
	}
	return v
}

// The marketplace lists the plugin by a path in the repository, and the
// plugin's manifest has its name.
func TestThePluginIsInTheMarketplace(t *testing.T) {
	m := members(t, "marketplace.json", file(t, ".claude-plugin", "marketplace.json"), "name", "owner", "plugins")
	owner := members(t, "marketplace.json's owner", m["owner"], "name")
	plugins := value[[]json.RawMessage](t, "marketplace.json's plugins", m["plugins"])
	if value[string](t, "name", m["name"]) == "" || value[string](t, "owner.name", owner["name"]) == "" || len(plugins) == 0 {
		t.Fatalf("the marketplace needs a name, an owner's name and plugins")
	}
	for i, raw := range plugins {
		p := members(t, fmt.Sprintf("plugins[%d]", i), raw, "name", "source")
		name, source := value[string](t, "name", p["name"]), value[string](t, "source", p["source"])
		dir, ok := strings.CutPrefix(source, "./")
		if name == "" || !ok || slices.Contains(strings.Split(dir, "/"), "..") {
			t.Fatalf("a plugin needs a name, and a source in the repository that starts with ./: %s", raw)
		}
		plugin := members(t, dir+"'s plugin.json", file(t, dir, ".claude-plugin", "plugin.json"), "name", "description")
		if value[string](t, "name", plugin["name"]) != name || value[string](t, "description", plugin["description"]) == "" {
			t.Errorf("%s's manifest needs the name %q and a description", dir, name)
		}
	}
}

// The plugin asks for the URL, which it needs, and for the TLS files,
// which it does not.
func TestThePluginsOptions(t *testing.T) {
	plugin := members(t, "plugin.json", file(t, "claude-plugin", ".claude-plugin", "plugin.json"), "userConfig")
	options := members(t, "userConfig", plugin["userConfig"])
	if got, want := slices.Sorted(maps.Keys(options)), slices.Sorted(maps.Keys(pluginOptions)); !slices.Equal(got, want) {
		t.Errorf("the plugin's options are %v; want %v", got, want)
	}
	for key, raw := range options {
		checkOption(t, key, raw)
	}
}

// checkOption checks the option key, raw: a key Claude Code takes, the
// members it takes, and its type and whether it is required as
// pluginOptions says.
func checkOption(t *testing.T, key string, raw []byte) {
	t.Helper()
	where := "userConfig." + key
	o := members(t, where, raw, "type", "title", "description")
	for field := range o {
		if !slices.Contains(optionFields, field) {
			t.Errorf("%s has %q; an option takes only %v", where, field, optionFields)
		}
	}
	required := false
	if r, ok := o["required"]; ok {
		required = value[bool](t, where+".required", r)
	}
	want := pluginOptions[key]
	if !optionKey.MatchString(key) || value[string](t, where, o["type"]) != want.kind || required != want.required ||
		value[string](t, where, o["title"]) == "" || value[string](t, where, o["description"]) == "" {
		t.Errorf("%s needs a key that matches %s, the type %q, required %v, a title and a description: %s",
			where, optionKey, want.kind, want.required, raw)
	}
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

// expand is the plugin's env, vars, with each option's reference replaced
// by its value in values. A reference to an option that the plugin does
// not have fails the test.
func expand(t *testing.T, vars map[string]string, values map[string]string) map[string]string {
	t.Helper()
	expanded := map[string]string{}
	for name, v := range vars {
		expanded[name] = optionRef.ReplaceAllStringFunc(v, func(ref string) string {
			key := optionRef.FindStringSubmatch(ref)[1]
			if _, ok := pluginOptions[key]; !ok {
				t.Errorf("%s reads %s, which is not an option of the plugin", name, ref)
			}
			return values[key]
		})
	}
	return expanded
}

// The plugin's MCP server is karukan mcp. It passes every variable that
// Load reads and no other, and each option sets its field of Config. An
// optional option left unset expands to "" (measured on Claude Code
// 2.1.333), which Load takes as unset.
func TestThePluginRunsTheRelay(t *testing.T) {
	s := members(t, ".mcp.json", file(t, "claude-plugin", ".mcp.json"), "mcpServers")
	servers := members(t, "mcpServers", s["mcpServers"], "karukan")
	server := members(t, "mcpServers.karukan", servers["karukan"], "command", "args", "env")
	command, args := value[string](t, "command", server["command"]), value[[]string](t, "args", server["args"])
	if len(servers) != 1 || command != "karukan" || !slices.Equal(args, []string{"mcp"}) {
		t.Fatalf("the plugin's one server, karukan, runs karukan mcp: %s", s["mcpServers"])
	}
	vars := value[map[string]string](t, "env", server["env"])
	if got, want := slices.Sorted(maps.Keys(vars)), relayVariables(t); !slices.Equal(got, want) {
		t.Errorf("the plugin sets %v; want the variables karukan mcp reads, %v", got, want)
	}
	checkFields(t, vars)
}

// checkFields checks that each option, through vars, the plugin's env,
// sets its field of Config, and that Load takes vars with only the required
// options set.
func checkFields(t *testing.T, vars map[string]string) {
	t.Helper()
	all, needed := map[string]string{}, map[string]string{}
	for key, o := range pluginOptions {
		all[key] = o.value
		if o.required {
			needed[key] = o.value
		}
	}
	cfg, err := Load(env(expand(t, vars, all)))
	for key, o := range pluginOptions {
		if got := o.field(cfg); err != nil || got != o.value {
			t.Errorf("the option %s sets %q (%v); want %q", key, got, err, o.value)
		}
	}
	if cfg, err := Load(env(expand(t, vars, needed))); err != nil || cfg != (Config{URL: pluginOptions["url"].value}) {
		t.Errorf("with only the required options set, Load gives %+v, %v", cfg, err)
	}
}
