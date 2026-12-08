package repolint

import (
	"strings"
	"testing"
)

// The mistakes the rules were written for, as they were made in this
// repository, with where they were. The words the artifact-link and
// environment rules look for are split with +, as in EnvironmentTerms, so
// this file does not match them; the Artifact's id is left out.
var history = []struct {
	where, path, line, rule string
}{
	// Problem titles in Japanese, written for internal/problem on 2026-12-07
	// and corrected before they were committed.
	{"internal/problem, 2026-12-07", "internal/problem/problem.go",
		"\ttitleInvalid          = \"リクエストが正しくありません\"", CJK},
	{"internal/problem, 2026-12-07", "internal/problem/problem.go",
		"\ttitleNotFound         = \"見つかりません\"", CJK},
	// The specification's page, linked from the README and a migration.
	{"95d7d5b README.md:9", "README.md",
		"https://claude.ai/" + "artifact/<id>", ArtifactLink},
	{"95d7d5b db/migrations/0001_schema.sql:3", "db/migrations/0001_schema.sql",
		"-- (https://claude.ai/" + "artifact/<id>); this file is its DDL", ArtifactLink},
	// One cluster, and one account's registry.
	{"d0d7ea5 .github/workflows/ci.yml:26", ".github/workflows/ci.yml",
		"    # The ARC runner scale set for this repository (my" + "kube: platform/arc),", Environment},
	{"2b09dd2 README.md:11", "README.md",
		"It runs in my" + "kube, inside the cluster only, at `karukan.app-" + "karukan.svc`. The production database has every migration in `db/migrations`.", Environment},
	{"d0d7ea5 README.md:66", "README.md",
		"  passed and pushes it to `ghcr.io/" + "nnaka2992/karukan:<commit SHA>`.", Environment},
	// An em dash in the description of PR #1, cut after the dash.
	{"PR #1's description", "README.md",
		"- **Toolchain** (`mise.toml`): Go 1.27.3, golangci-lint 2.15.0, dbmate 2.38.1, sqlc 1.31.1, gremlins 0.6.0, crane —", Slop},
}

func TestThePastMistakesAreFound(t *testing.T) {
	for _, h := range history {
		found := File(h.path, h.line, today)
		if len(found) != 1 || found[0].Rule != h.rule {
			t.Errorf("%s: found %+v, want %s", h.where, found, h.rule)
		}
	}
}

// A feature of the README of ca0a421 (#22), before #23 cut each to a line.
func TestThePastLongFeatureIsFound(t *testing.T) {
	readme := "## Features\n\n" +
		"- Records are append-only. The status history of every task, its waits and its dependency changes stay in the database and can be read back.\n"
	found := Features("README.md", strings.Split(readme, "\n"))
	if len(found) != 1 || found[0].Line != 3 || found[0].Problem != "a feature of 138 characters" {
		t.Fatalf("found %+v", found)
	}
}

// The docs of ca0a421 (#22), the line counts of wc -l, against the budget
// after #25 halved them; and that total as a budget a branch raised to.
func TestThePastDocsAreOverTheBudget(t *testing.T) {
	docs := map[string]int{"README.md": 197, "CONTRIBUTING.md": 159, "docs/api.md": 262,
		"docs/concepts.md": 251, "docs/configuration.md": 69, "docs/deployment.md": 151}
	found := Over("tools/repolint/docs-budget", "421\n", docs)
	if len(found) != 1 || !strings.HasPrefix(found[0].Problem, "the docs have 1089 lines, over the budget of 421") {
		t.Fatalf("found %+v", found)
	}
	if found := Raised("tools/repolint/docs-budget", "421\n", 0, "1089\n", []string{"Docs: more examples\n"}); len(found) != 1 {
		t.Fatalf("raised: found %+v", found)
	}
}
