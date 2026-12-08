package consistency

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestMain fixes rapid's seed, so the properties check the same cases on
// every run (CI must not flake); -rapid.seed or RAPID_SEED picks another.
func TestMain(m *testing.M) {
	flag.Parse()
	if os.Getenv("RAPID_SEED") == "" && flag.Lookup("rapid.seed").Value.String() == "0" {
		_ = flag.Set("rapid.seed", "1")
	}
	os.Exit(m.Run())
}

var version = rapid.Custom(func(t *rapid.T) string {
	return fmt.Sprintf("%d.%d.%d", rapid.IntRange(0, 99).Draw(t, "major"),
		rapid.IntRange(0, 99).Draw(t, "minor"), rapid.IntRange(0, 99).Draw(t, "patch"))
})

// Files that name one version everywhere are in step; changing any one place
// is found, and only that place.
func TestCheckFindsOnlyTheChangedPlace(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		gov, lint, node := version.Draw(t, "go"), version.Draw(t, "lint"), version.Draw(t, "node")
		dbmate, sqlc := version.Draw(t, "dbmate"), version.Draw(t, "sqlc")
		pgVersion := rapid.Custom(func(t *rapid.T) string {
			return fmt.Sprintf("%d.%d", rapid.IntRange(10, 99).Draw(t, "major"), rapid.IntRange(0, 99).Draw(t, "minor"))
		})
		pg, digest := pgVersion.Draw(t, "pg"), rapid.Uint64().Draw(t, "digest")
		ref := func(digest uint64) string { return fmt.Sprintf("%s-trixie@sha256:%064x", pg, digest) }
		image := "docker.io/library/postgres:" + ref(digest)
		readme := func(pg, image, node string) string {
			return fmt.Sprintf("PostgreSQL %s\ndocker run %s \\\nCI runs the example on Node.js %s.\n", pg, image, node)
		}
		f := Files{
			Mise: fmt.Sprintf("go = %q\n\"github:golangci/golangci-lint\" = %q\n\"github:amacneil/dbmate\" = %q\n\"github:sqlc-dev/sqlc\" = %q\n",
				gov, lint, dbmate, sqlc),
			Workflow: fmt.Sprintf("golang:%s-trixie\n  GOLANGCI_LINT_VERSION: %q\n  DBMATE_VERSION: %q\n  SQLC_VERSION: %q\n  container: node:%s-slim\n  image: %s\n",
				gov, lint, dbmate, sqlc, node, image),
			Dockerfile: fmt.Sprintf("FROM golang:%s-trixie\n", gov),
			GoMod:      fmt.Sprintf("go %s\n", gov),
			Readme:     readme(pg, image, node),
		}
		if got := Check(f); len(got) != 0 {
			t.Fatalf("in step, Check = %q", got)
		}
		other := version.Filter(func(v string) bool { return v != gov }).Draw(t, "other")
		f.Dockerfile = fmt.Sprintf("FROM golang:%s-trixie\n", other)
		want := fmt.Sprintf("go: Dockerfile has %s, mise.toml has %s", other, gov)
		one(t, f, want)
		f.Dockerfile = fmt.Sprintf("FROM golang:%s-trixie\n", gov)
		otherPG := pgVersion.Filter(func(v string) bool { return v != pg }).Draw(t, "other pg")
		f.Readme = readme(otherPG, image, node)
		want = fmt.Sprintf("postgres: README.md has %s, ci.yml has %s", otherPG, pg)
		one(t, f, want)
		// A later, stale mention is found as well as the first.
		f.Readme = readme(pg, image, node) + fmt.Sprintf("Once PostgreSQL %s.\n", otherPG)
		one(t, f, want)
		otherDigest := rapid.Uint64().Filter(func(d uint64) bool { return d != digest }).Draw(t, "other digest")
		f.Readme = readme(pg, "docker.io/library/postgres:"+ref(otherDigest), node)
		one(t, f, fmt.Sprintf("postgres image: README.md has %s, ci.yml has %s", ref(otherDigest), ref(digest)))
		otherNode := version.Filter(func(v string) bool { return v != node }).Draw(t, "other node")
		f.Readme = readme(pg, image, otherNode)
		one(t, f, fmt.Sprintf("node: README.md has %s, ci.yml has %s", otherNode, node))
	})
}

// one fails t unless Check finds exactly want.
func one(t *rapid.T, f Files, want string) {
	t.Helper()
	if got := Check(f); len(got) != 1 || got[0] != want {
		t.Fatalf("Check = %q, want [%q]", got, want)
	}
}

// Disagreements names exactly the sources that differ from the first.
func TestDisagreementsCount(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		versions := rapid.SliceOfN(rapid.SampledFrom([]string{"1.0.0", "2.0.0", ""}), 1, 8).Draw(t, "versions")
		sources := make([]Source, len(versions))
		want := 0
		for i, v := range versions {
			sources[i] = Source{fmt.Sprint(i), v}
			if v == "" || (versions[0] != "" && v != versions[0]) {
				want++
			}
		}
		if got := Disagreements("t", sources); len(got) != want {
			t.Fatalf("Disagreements(%v) = %q, want %d lines", versions, got, want)
		}
	})
}

// goRef is a Go image tag and the version Images should read from it: a full
// version with a variant, a digest or nothing, or a tag that has none.
type goRef struct{ tag, version string }

var goRefGen = rapid.Custom(func(t *rapid.T) goRef {
	v := version.Draw(t, "v")
	forms := []goRef{
		{v + "-trixie", v},
		{v + "@sha256:ab", v},
		{v, v},
		{strings.Join(strings.Split(v, ".")[:2], ".") + "-alpine", ""},
		{"latest", ""},
	}
	return forms[rapid.IntRange(0, len(forms)-1).Draw(t, "form")]
})

// Every Go image reference is a source: its version when the tag starts with
// a full version, else none, so it is reported.
func TestImagesEveryReference(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		refs := rapid.SliceOfN(goRefGen, 1, 6).Draw(t, "refs")
		var text string
		for _, r := range refs {
			text += "FROM docker.io/library/golang:" + r.tag + " AS x\n"
		}
		got := Images("D", text)
		if len(got) != len(refs) {
			t.Fatalf("Images(%q) = %v, want %d sources", text, got, len(refs))
		}
		for i, r := range refs {
			if got[i].Version != r.version {
				t.Fatalf("golang:%s: version %q, want %q", r.tag, got[i].Version, r.version)
			}
		}
	})
}
