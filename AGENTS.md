# Rules for agents

A tool checks each rule below. `scripts/check.sh` runs all of them but the mutation gate, as CI does. CI skips a push that changes only Markdown or `docs/`, so run `go run ./tools/repolint` before you push one.

| Rule | Checked by |
| --- | --- |
| No CJK text, Japanese included, in a file's path or content outside `*_test.go` and `testdata/`. | `tools/repolint`, rule `cjk` |
| No links to Claude Artifacts. They are private. | `tools/repolint`, rule `artifact-link` |
| Nothing specific to one environment: no cluster, local path, local tool or personal registry. Write `ghcr.io/<owner>`. The list is `EnvironmentTerms` in `internal/repolint`. | `tools/repolint`, rule `environment` |
| The Markdown files (`.md`, `.markdown`, anywhere) together fit the line budget in `tools/repolint/docs-budget`. | `tools/repolint`, rule `docs-budget` |
| The budget only goes down; where main has none, it is main's Markdown lines. A branch that raises it needs a line `Docs-Budget-Raise: <new budget> <why>` in a commit message. | `tools/repolint`, rule `docs-budget-raised`, against origin/main |
| Each list item under a Features heading in Markdown has at most 100 characters as rendered. | `tools/repolint`, rule `feature-length` |
| No slop in Markdown outside code and URLs: no en or em dashes, no curly quotes, as characters or entities, none of the words in `slopWord` (`internal/repolint`). | `tools/repolint`, rule `slop` |
| The tests of `internal/` cover every statement. | `scripts/check.sh`, from the coverage profile |
| Each function has a cognitive complexity of at most 10. | golangci-lint, `gocognit` in `.golangci.yml` |
| Every mutant in the packages whose tests changed is killed. CI does not run it, so run it before you push. | `go run ./tools/mutation` |
| Problem titles and fixed details are ASCII: responses hold no text but English and what the client sent. | `TestTheTextIsASCII` in `internal/problem`, and every refused request in the tests of `internal/api` |
| The server and `api/openapi.yaml` agree on every request, response and route. | the contract tests of `internal/api` (`contract_test.go`) |
| The Claude Code plugin's files have their required fields, and pass `karukan mcp` the variables it reads, from the options they declare. | `plugin_test.go` in `internal/relay` |
| CI runs only for the repository owner's pushes and runs. | the `if:` of every job in `.github/workflows/ci.yml` |

## Exceptions

A line may break a `tools/repolint` rule until a date at most 90 days ahead, with a marker on the same line, in a comment:

```text
repolint:allow <rule> until=YYYY-MM-DD reason=<why>
```

The rule applies again the day after `until`. The line budget takes no marker: change `tools/repolint/docs-budget` as above.
