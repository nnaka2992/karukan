package consistency

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// digest is a digest of an image, and other another.
var digest, other = "sha256:" + strings.Repeat("ab", 32), "sha256:" + strings.Repeat("cd", 32)

// files names every version once, all in step.
var files = Files{
	Mise: "[tools]\ngo = \"1.27.3\"\n\"github:golangci/golangci-lint\" = \"2.15.0\"\n" +
		"\"github:amacneil/dbmate\" = \"2.38.1\"\n\"github:sqlc-dev/sqlc\" = \"1.31.1\"\n",
	Workflow: "    container: docker.io/library/golang:1.27.3-trixie@sha256:ab\n" +
		"    env:\n      GOLANGCI_LINT_VERSION: \"2.15.0\"\n      DBMATE_VERSION: \"2.38.1\"\n      SQLC_VERSION: \"1.31.1\"\n" +
		"      KARUKAN_TEST_DATABASE_URL: postgres://postgres:karukan@postgres:5432/postgres\n" +
		"    services:\n      postgres:\n        image: docker.io/library/postgres:18.7-trixie@" + digest + "\n" +
		"  example:\n    container: docker.io/library/node:26.13.1-trixie-slim@sha256:cd\n" +
		"    services:\n      postgres:\n        image: docker.io/library/postgres:18.7-trixie@" + digest + "\n",
	Dockerfile: "FROM docker.io/library/golang:1.27.3-trixie@sha256:ab AS go\n",
	GoMod:      "module example.com/m\n\ngo 1.27.3\n",
	Readme: "The PostgreSQL the records are in.\nTests use PostgreSQL 18.7.\n" +
		"docker run -d -p 127.0.0.1:5432:5432 docker.io/library/postgres:18.7-trixie@" + digest + " \\\n" +
		"The example needs Node.js 22.18 or later; Node.js runs it with type stripping.\n" +
		"CI runs the example on Node.js 26.13.1.\n",
}

func TestCheckInStep(t *testing.T) {
	if got := Check(files); len(got) != 0 {
		t.Fatalf("Check = %q, want nothing", got)
	}
}

func TestCheckFindsEachPlace(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*Files)
		want []string
	}{
		{"go.mod", func(f *Files) { f.GoMod = "go 1.27.2\n" }, []string{"go: go.mod has 1.27.2, mise.toml has 1.27.3"}},
		{"ci image", func(f *Files) { f.Workflow = strings.Replace(f.Workflow, "golang:1.27.3", "golang:1.26.0", 1) },
			[]string{"go: ci.yml has 1.26.0, mise.toml has 1.27.3"}},
		{"no ci image", func(f *Files) { f.Workflow = strings.Replace(f.Workflow, "golang:", "debian:", 1) },
			[]string{"go: ci.yml names no version"}},
		{"dockerfile", func(f *Files) { f.Dockerfile = "FROM golang:1.27.4-trixie AS go\n" },
			[]string{"go: Dockerfile has 1.27.4, mise.toml has 1.27.3"}},
		{"lint", func(f *Files) { f.Mise = strings.Replace(f.Mise, "\"2.15.0\"", "\"2.14.0\"", 1) },
			[]string{"golangci-lint: ci.yml has 2.15.0, mise.toml has 2.14.0"}},
		{"no mise go", func(f *Files) { f.Mise = strings.Replace(f.Mise, "go = \"1.27.3\"\n", "", 1) },
			[]string{"go: mise.toml names no version"}},
		{"dbmate", func(f *Files) { f.Workflow = strings.Replace(f.Workflow, "\"2.38.1\"", "\"2.38.0\"", 1) },
			[]string{"dbmate: ci.yml has 2.38.0, mise.toml has 2.38.1"}},
		{"no ci dbmate", func(f *Files) { f.Workflow = strings.Replace(f.Workflow, "DBMATE_VERSION", "DBMATE", 1) },
			[]string{"dbmate: ci.yml names no version"}},
		{"sqlc", func(f *Files) { f.Mise = strings.Replace(f.Mise, "\"1.31.1\"", "\"1.30.0\"", 1) },
			[]string{"sqlc: ci.yml has 1.31.1, mise.toml has 1.30.0"}},
		{"postgres", func(f *Files) { f.Readme = strings.Replace(f.Readme, "PostgreSQL 18.7", "PostgreSQL 18.6", 1) },
			[]string{"postgres: README.md has 18.6, ci.yml has 18.7"}},
		{"stale readme postgres", func(f *Files) { f.Readme += "It was PostgreSQL 18.6.\n" },
			[]string{"postgres: README.md has 18.6, ci.yml has 18.7"}},
		{"no readme postgres", func(f *Files) { f.Readme = strings.Replace(f.Readme, "PostgreSQL 18.7", "PostgreSQL", 1) },
			[]string{"postgres: README.md names no version"}},
		{"ci image", func(f *Files) { f.Workflow = strings.Replace(f.Workflow, "postgres:18.7", "postgres:18.8", 1) }, []string{
			"postgres image: ci.yml has 18.7-trixie@" + digest + ", ci.yml has 18.8-trixie@" + digest,
			"postgres image: README.md has 18.7-trixie@" + digest + ", ci.yml has 18.8-trixie@" + digest,
			"postgres: README.md has 18.7, ci.yml has 18.8"}},
		{"readme digest", func(f *Files) { f.Readme = strings.Replace(f.Readme, digest, other, 1) },
			[]string{"postgres image: README.md has 18.7-trixie@" + other + ", ci.yml has 18.7-trixie@" + digest}},
		{"ci image without a digest", func(f *Files) { f.Workflow = strings.Replace(f.Workflow, "@"+digest, "", 1) },
			[]string{"postgres image: ci.yml (postgres:18.7-trixie) names no version"}},
		{"no ci image", func(f *Files) { f.Workflow = strings.ReplaceAll(f.Workflow, "library/postgres:", "library/pg:") },
			[]string{"postgres image: ci.yml names no version", "postgres: ci.yml names no version"}},
		{"no readme image", func(f *Files) { f.Readme = strings.Replace(f.Readme, "library/postgres:", "postgres:", 1) },
			[]string{"postgres image: README.md names no version"}},
		{"node", func(f *Files) { f.Readme = strings.Replace(f.Readme, "on Node.js 26.13.1", "on Node.js 26.13.0", 1) },
			[]string{"node: README.md has 26.13.0, ci.yml has 26.13.1"}},
		{"node image", func(f *Files) { f.Workflow = strings.Replace(f.Workflow, "node:26.13.1", "node:24.11.1", 1) },
			[]string{"node: README.md has 26.13.1, ci.yml has 24.11.1"}},
		{"node image patch", func(f *Files) { f.Workflow = strings.Replace(f.Workflow, "node:26.13.1", "node:26.13.2", 1) },
			[]string{"node: README.md has 26.13.1, ci.yml has 26.13.2"}},
		{"the oldest Node.js, which no image checks", func(f *Files) {
			f.Readme = strings.Replace(f.Readme, "Node.js 22.18 or later", "Node.js 20.6 or later", 1)
		}, nil},
		{"node image without a full version", func(f *Files) { f.Workflow = strings.Replace(f.Workflow, "node:26.13.1", "node:26", 1) },
			[]string{"node: ci.yml (node:26-trixie-slim@sha256:cd) names no version"}},
		{"no node image", func(f *Files) { f.Workflow = strings.Replace(f.Workflow, "library/node:", "library/nodejs:", 1) },
			[]string{"node: ci.yml names no version"}},
		{"no readme node", func(f *Files) {
			f.Readme = strings.Replace(f.Readme, "CI runs the example on Node.js 26.13.1", "CI runs the example", 1)
		},
			[]string{"node: README.md names no version"}},
		{"stale readme node", func(f *Files) { f.Readme += "CI runs the example on Node.js 24.11.1 too.\n" },
			[]string{"node: README.md has 24.11.1, ci.yml has 26.13.1"}},
	} {
		f := files
		c.edit(&f)
		if got := Check(f); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: Check = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestTestDBVersion(t *testing.T) {
	if pg := TestDBVersion(files.Workflow); pg != "18.7" {
		t.Errorf("TestDBVersion = %q", pg)
	}
	for _, workflow := range []string{"url: postgres://postgres:5432/postgres\n", "image: postgres:18.7\n", "library/postgres:latest\n"} {
		if pg := TestDBVersion(workflow); pg != "" {
			t.Errorf("TestDBVersion(%q) = %q", workflow, pg)
		}
	}
}

// The tests run on go.mod's Go. CI's job image is pinned by a digest, which
// is what is pulled; Check reads only the tag next to it.
func TestTheTestsRunOnGoModsGo(t *testing.T) {
	goMod, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := runtime.Version(), "go"+GoModVersion(string(goMod)); got != want {
		t.Fatalf("the tests run on %s; go.mod asks for %s", got, want)
	}
}

func TestImagesEvery(t *testing.T) {
	got := Images("x", "golang:1.1.1-a golang:2.2.2-b golang:3.3.3@sha256:ab\ngolang:4.4.4 golang:latest \"golang:1.26-alpine\" golang:")
	want := []Source{
		{"x", "1.1.1"}, {"x", "2.2.2"}, {"x", "3.3.3"}, {"x", "4.4.4"},
		{"x (golang:latest)", ""}, {"x (golang:1.26-alpine)", ""}, {"x (golang:)", ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Images = %v, want %v", got, want)
	}
	if got := Images("x", "FROM debian"); !reflect.DeepEqual(got, []Source{{"x", ""}}) {
		t.Fatalf("Images(no Go image) = %v", got)
	}
}

func TestNodeImagesEvery(t *testing.T) {
	got := NodeImages("x", "node:26.13.1-trixie-slim docker.io/library/node:24.11.1@sha256:ab\n'node:22.18.0' node:26-slim nodes:1.2.3 inode:1.2.3")
	want := []Source{{"x", "26.13.1"}, {"x", "24.11.1"}, {"x", "22.18.0"}, {"x (node:26-slim)", ""}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("NodeImages = %v, want %v", got, want)
	}
	if got := NodeImages("x", "container: docker.io/library/golang:1.27.3"); !reflect.DeepEqual(got, []Source{{"x", ""}}) {
		t.Fatalf("NodeImages(no Node image) = %v", got)
	}
}

func TestCheckFindsAnUnreadableImage(t *testing.T) {
	f := files
	f.Dockerfile += "FROM golang:1.27-alpine AS tools\n"
	want := []string{"go: Dockerfile (golang:1.27-alpine) names no version"}
	if got := Check(f); !reflect.DeepEqual(got, want) {
		t.Fatalf("Check = %q, want %q", got, want)
	}
	f = files
	f.Dockerfile += "FROM golang:1.26.0@sha256:ab AS tools\n"
	want = []string{"go: Dockerfile has 1.26.0, mise.toml has 1.27.3"}
	if got := Check(f); !reflect.DeepEqual(got, want) {
		t.Fatalf("Check = %q, want %q", got, want)
	}
}

func TestMiseVersionQuotedOrNot(t *testing.T) {
	toml := "go = \"1.0.0\"\n\"github:a/b\" = \"2.0.0\"\n# go = \"9.9.9\"\n"
	if got := MiseVersion(toml, "go"); got != "1.0.0" {
		t.Errorf("go = %q", got)
	}
	if got := MiseVersion(toml, "github:a/b"); got != "2.0.0" {
		t.Errorf("github:a/b = %q", got)
	}
	if got := MiseVersion(toml, "github:a/c"); got != "" {
		t.Errorf("github:a/c = %q", got)
	}
}
