// Package consistency finds where the tools' versions disagree: mise.toml
// (what a checkout installs), the CI workflow, which also names the tests'
// PostgreSQL image, the image's Dockerfile, go.mod, and the README that
// names PostgreSQL's image and version and the Node.js version CI runs the
// example on. Each tool's versions are named in more than one place, and
// nothing else keeps them in step.
package consistency

import (
	"fmt"
	"regexp"
)

// Files are the texts the versions are read from.
type Files struct {
	Mise, Workflow, Dockerfile, GoMod, Readme string
}

// Source is one place a tool's version is named; an empty Version means the
// place names none.
type Source struct {
	Where, Version string
}

// Check returns one line for each place whose version is missing or differs
// from the first place's: mise.toml's for the tools, ci.yml's for
// PostgreSQL.
func Check(f Files) []string {
	goSources := append([]Source{
		{"mise.toml", MiseVersion(f.Mise, "go")},
		{"go.mod", GoModVersion(f.GoMod)},
	}, Images("ci.yml", f.Workflow)...)
	goSources = append(goSources, Images("Dockerfile", f.Dockerfile)...)
	lines := Disagreements("go", goSources)
	for _, tool := range []struct{ name, mise, env string }{
		{"golangci-lint", "github:golangci/golangci-lint", "GOLANGCI_LINT_VERSION"},
		{"dbmate", "github:amacneil/dbmate", "DBMATE_VERSION"},
		{"sqlc", "github:sqlc-dev/sqlc", "SQLC_VERSION"},
	} {
		lines = append(lines, Disagreements(tool.name, []Source{
			{"mise.toml", MiseVersion(f.Mise, tool.mise)},
			{"ci.yml", WorkflowEnv(f.Workflow, tool.env)},
		})...)
	}
	// The tests and the README's quick start run one image, pinned: the
	// whole reference must agree, its tag and digest.
	lines = append(lines, Disagreements("postgres image", append(postgresImage.sources("ci.yml", f.Workflow),
		postgresImage.sources("README.md", f.Readme)...))...)
	lines = append(lines, Disagreements("postgres", append([]Source{{"ci.yml", TestDBVersion(f.Workflow)}},
		All("README.md", readmePostgres, f.Readme)...))...)
	// CI runs the example on the Node.js the README says it does.
	return append(lines, Disagreements("node", append(NodeImages("ci.yml", f.Workflow),
		All("README.md", readmeNode, f.Readme)...))...)
}

// TestDBVersion is the PostgreSQL version the tests run on: the tag of the
// first official PostgreSQL image the CI workflow names, or "". The digest
// next to the tag is what is pulled, and only a test on the running server
// can tell that it holds the same version (internal/dbtest).
func TestDBVersion(workflow string) string {
	return first(postgresVersion, workflow)
}

// The tests' PostgreSQL: the official image (`library/postgres:<tag>`),
// whose reference is its tag and digest (`18.7-trixie@sha256:...`), and
// the version its tag starts with; and every version the README names
// (`PostgreSQL 18.7`).
var (
	postgresImage = image{"postgres", regexp.MustCompile(`library/postgres:([^\s"']*)`),
		regexp.MustCompile(`^(\d+\.\d+\S*@sha256:[0-9a-f]{64})$`)}
	postgresVersion = regexp.MustCompile(`library/postgres:(\d+\.\d+)[-@]`)
	readmePostgres  = regexp.MustCompile(`PostgreSQL (\d+\.\d+)\b`)
)

// readmeNode is every Node.js version the README says CI runs the example
// on (`CI runs the example on Node.js 26.13.1`). The oldest version the
// example needs is the README's own claim, which no image here checks.
var readmeNode = regexp.MustCompile(`CI runs the example on Node\.js (\d+\.\d+\.\d+)\b`)

// All is a source at where for every version pattern finds in text, so a
// stale mention after the first is found too; one with no version when it
// finds none.
func All(where string, pattern *regexp.Regexp, text string) []Source {
	matches := pattern.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return []Source{{where, ""}}
	}
	sources := make([]Source, len(matches))
	for i, m := range matches {
		sources[i] = Source{where, m[1]}
	}
	return sources
}

// Disagreements returns one line for each source with no version or with
// another version than the first source's. When the first names none, only
// the sources with none are reported: there is nothing to compare with.
func Disagreements(tool string, sources []Source) []string {
	var lines []string
	for _, s := range sources {
		if s.Version == "" {
			lines = append(lines, fmt.Sprintf("%s: %s names no version", tool, s.Where))
			continue
		}
		if sources[0].Version != "" && s.Version != sources[0].Version {
			lines = append(lines, fmt.Sprintf("%s: %s has %s, %s has %s", tool, s.Where, s.Version, sources[0].Where, sources[0].Version))
		}
	}
	return lines
}

// MiseVersion is the version mise.toml gives the tool name: `name = "x.y.z"`,
// the name quoted or not.
func MiseVersion(miseToml, name string) string {
	return first(regexp.MustCompile(`(?m)^"?`+regexp.QuoteMeta(name)+`"?\s*=\s*"([^"]+)"\s*$`), miseToml)
}

// WorkflowEnv is the value of the variable name set in a workflow's env:
// `NAME: "x.y.z"`.
func WorkflowEnv(workflow, name string) string {
	return first(regexp.MustCompile(`(?m)^\s+`+regexp.QuoteMeta(name)+`:\s*"([^"]+)"\s*$`), workflow)
}

// GoModVersion is the Go version a module asks for: its `go x.y.z` directive.
func GoModVersion(goMod string) string {
	return first(regexp.MustCompile(`(?m)^go (\d+\.\d+\.\d+)\s*$`), goMod)
}

// image is an official image: ref finds the tag of every reference to it, and
// version reads the version from a tag that starts with a full version.
type image struct {
	name         string
	ref, version *regexp.Regexp
}

// The Go image (`golang:<tag>`) and the Node image (`node:<tag>`): a tag's
// version is the full version it starts with (`1.27.3-trixie`,
// `26.13.1@sha256:...`, `1.27.3`).
var (
	fullVersion = regexp.MustCompile(`^(\d+\.\d+\.\d+)(?:[-@]|$)`)
	goImage     = image{"golang", regexp.MustCompile(`golang:([^\s"']*)`), fullVersion}
	nodeImage   = image{"node", regexp.MustCompile(`(?:^|[\s/"'])node:([^\s"']*)`), fullVersion}
)

// Images is a source at where for every reference to the official Go image
// text names, with its version. A reference whose tag does not start with a
// full version (golang:1.27-alpine, golang:latest) names none, and so is
// reported; so is a text that names no Go image.
func Images(where, text string) []Source {
	return goImage.sources(where, text)
}

// NodeImages is a source at where for every reference to the official Node
// image text names, with its version, as Images reads the Go image's:
// node:26-slim names none.
func NodeImages(where, text string) []Source {
	return nodeImage.sources(where, text)
}

// sources is a source at where for every reference to im in text.
func (im image) sources(where, text string) []Source {
	matches := im.ref.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return []Source{{where, ""}}
	}
	sources := make([]Source, len(matches))
	for i, m := range matches {
		sources[i] = Source{where, first(im.version, m[1])}
		if sources[i].Version == "" {
			sources[i].Where = fmt.Sprintf("%s (%s:%s)", where, im.name, m[1])
		}
	}
	return sources
}

// first is pattern's first group in text, or "" when it does not match.
func first(pattern *regexp.Regexp, text string) string {
	m := pattern.FindStringSubmatch(text)
	if m == nil {
		return ""
	}
	return m[1]
}
