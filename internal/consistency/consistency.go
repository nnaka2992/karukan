// Package consistency finds where the tools' versions disagree: mise.toml
// (what a checkout installs), the CI workflow, the image's Dockerfile,
// go.mod, the tests' PostgreSQL image (ci/postgres/Dockerfile) and the README
// that names its versions and the Node.js version CI runs the example on.
// Each tool's versions are named in more than one place, and nothing else
// keeps them in step.
package consistency

import (
	"fmt"
	"regexp"
)

// Files are the texts the versions are read from.
type Files struct {
	Mise, Workflow, Dockerfile, GoMod, TestDB, Readme string
}

// Source is one place a tool's version is named; an empty Version means the
// place names none.
type Source struct {
	Where, Version string
}

// Check returns one line for each place whose version is missing or differs
// from the first place's: mise.toml's for the tools, ci/postgres/Dockerfile's
// for the tests' PostgreSQL.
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
	lines = append(lines, Disagreements("postgres", append([]Source{
		{"ci/postgres/Dockerfile", first(postgresImage, f.TestDB)},
	}, All("README.md", readmePostgres, f.Readme)...))...)
	lines = append(lines, Disagreements("postgres major", []Source{
		{"ci/postgres/Dockerfile's FROM", first(postgresMajor, f.TestDB)},
		{"ci/postgres/Dockerfile's pg_partman package", first(partmanMajor, f.TestDB)},
	})...)
	lines = append(lines, Disagreements("pg_partman", append([]Source{
		{"ci/postgres/Dockerfile", first(partmanPackage, f.TestDB)},
	}, All("README.md", readmePartman, f.Readme)...))...)
	// CI runs the example on the Node.js the README says it does.
	return append(lines, Disagreements("node", append(NodeImages("ci.yml", f.Workflow),
		All("README.md", readmeNode, f.Readme)...))...)
}

// TestDBVersions are the PostgreSQL and pg_partman versions the tests'
// PostgreSQL image is built with (ci/postgres/Dockerfile), or "". They are
// what the tag of FROM and the package name say: the digest next to the tag
// is what is pulled, and only a test on the running server can tell that it
// holds the same versions (internal/dbtest).
func TestDBVersions(dockerfile string) (postgres, partman string) {
	return first(postgresImage, dockerfile), first(partmanPackage, dockerfile)
}

// The tests' PostgreSQL: the version of the official image it is built FROM
// (`postgres:18.7-...`) and its major, pg_partman's package
// (`postgresql-18-partman=5.5.1-...`, on a line that is no comment) and the
// major it is built for, and every version the README names (`PostgreSQL
// 18.7`, `pg_partman 5.5.1`).
var (
	postgresImage  = regexp.MustCompile(`(?m)^FROM \S*postgres:(\d+\.\d+)(?:[-@\s]|$)`)
	postgresMajor  = regexp.MustCompile(`(?m)^FROM \S*postgres:(\d+)\.`)
	partmanPackage = regexp.MustCompile(`(?m)^[^#\n]*postgresql-\d+-partman=(\d+\.\d+\.\d+)-`)
	partmanMajor   = regexp.MustCompile(`(?m)^[^#\n]*postgresql-(\d+)-partman=`)
	readmePostgres = regexp.MustCompile(`PostgreSQL (\d+\.\d+)\b`)
	readmePartman  = regexp.MustCompile(`pg_partman (\d+\.\d+\.\d+)\b`)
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
