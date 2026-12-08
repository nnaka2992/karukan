// Command repolint runs internal/repolint's rules over every file git
// tracks, checks the docs (every Markdown file) against their line budget
// (docs-budget, next to this file), and checks that the branch did not raise
// the budget since it left origin/main, or above the docs' lines there when
// main had no budget. Run from the repository's root; it fails with one line
// per finding. Under CI (CI=true), a missing origin/main fails it too.
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/nnaka2992/karukan/internal/repolint"
)

// budget is the file that holds the docs' line budget.
const budget = "tools/repolint/docs-budget"

func main() {
	found, err := run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "repolint:", err)
		os.Exit(1)
	}
	for _, f := range found {
		fmt.Fprintln(os.Stderr, f)
	}
	if len(found) > 0 {
		fmt.Fprintf(os.Stderr, "repolint: %d found. AGENTS.md says how to except a line.\n", len(found))
		os.Exit(1)
	}
}

func run() ([]repolint.Finding, error) {
	root, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	g := gitIn(root)
	list, err := g("ls-files", "-z")
	if err != nil {
		return nil, err
	}
	if list == "" {
		return nil, errors.New("git ls-files lists no file")
	}
	found, docs, err := files(strings.Split(strings.TrimSuffix(list, "\x00"), "\x00"), time.Now().UTC())
	if err != nil {
		return nil, err
	}
	head, err := os.ReadFile(budget)
	if err != nil {
		return nil, err
	}
	found = append(found, repolint.Over(budget, string(head), docs)...)
	raised, err := compare(g, string(head))
	return append(found, raised...), err
}

// files checks each of paths on today, and counts the docs' lines.
func files(paths []string, today time.Time) ([]repolint.Finding, map[string]int, error) {
	var found []repolint.Finding
	docs := map[string]int{}
	for _, p := range paths {
		text, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted, and the deletion not yet staged
		}
		if err != nil {
			return nil, nil, err
		}
		found = append(found, repolint.File(p, string(text), today)...)
		if repolint.IsDoc(p) {
			docs[p] = repolint.Lines(string(text))
		}
	}
	return found, docs, nil
}

// compare checks the budget, head, against the budget where the branch left
// origin/main.
func compare(g func(...string) (string, error), head string) ([]repolint.Finding, error) {
	base, err := g("merge-base", "HEAD", "origin/main")
	if err != nil {
		found, note := repolint.NoBase(budget, "no merge base with origin/main", os.Getenv("CI") == "true")
		if note != "" {
			fmt.Println(note)
		}
		return found, nil
	}
	base = strings.TrimSpace(base)
	was := ""
	if _, err := g("cat-file", "-e", base+":"+budget); err == nil {
		if was, err = g("show", base+":"+budget); err != nil {
			return nil, err
		}
	}
	total, err := docsAt(g, base)
	if err != nil {
		return nil, err
	}
	log, err := g("log", "--format=%B%x00", base+"..HEAD")
	if err != nil {
		return nil, err
	}
	return repolint.Raised(budget, was, total, head, strings.Split(log, "\x00")), nil
}

// docsAt is the lines of the docs in commit, in all.
func docsAt(g func(...string) (string, error), commit string) (int, error) {
	list, err := g("ls-tree", "-r", "-z", "--name-only", commit)
	if err != nil {
		return 0, err
	}
	docs := map[string]int{}
	for _, p := range strings.Split(strings.TrimSuffix(list, "\x00"), "\x00") {
		if !repolint.IsDoc(p) {
			continue
		}
		text, err := g("show", commit+":"+p)
		if err != nil {
			return 0, err
		}
		docs[p] = repolint.Lines(text)
	}
	return repolint.Total(docs), nil
}

// gitIn runs git in root, which it trusts whoever owns it: CI's checkout
// belongs to another user than the job's.
func gitIn(root string) func(...string) (string, error) {
	return func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"-c", "safe.directory=" + root}, args...)...)
		cmd.Dir = root
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
		return string(out), nil
	}
}
