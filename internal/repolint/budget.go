package repolint

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// RaiseLine starts the line a commit message needs to raise the docs' line
// budget: followed by the new budget and why. It allows that budget only,
// so a branch that inherits the commit cannot raise it again.
const RaiseLine = "Docs-Budget-Raise:"

// ParseBudget reads a budget file: one number of lines, on the one line that
// is neither blank nor a # comment, which it returns too.
func ParseBudget(text string) (budget, line int, err error) {
	for i, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if line > 0 {
			return 0, 0, fmt.Errorf("a second number on line %d", i+1)
		}
		budget, err = strconv.Atoi(l)
		if err != nil || budget < 0 {
			return 0, 0, fmt.Errorf("%q on line %d is no number of lines", l, i+1)
		}
		line = i + 1
	}
	if line == 0 {
		return 0, 0, fmt.Errorf("no number")
	}
	return budget, line, nil
}

// Total is the lines of docs, by path, in all.
func Total(docs map[string]int) int {
	total := 0
	for _, n := range docs {
		total += n
	}
	return total
}

// Over checks the docs' lines, by path, against the budget in the file at p
// with text: a finding when they are more, or when the file has no budget.
func Over(p, text string, docs map[string]int) []Finding {
	budget, line, err := ParseBudget(text)
	if err != nil {
		return []Finding{{p, 0, DocsBudget, "the budget file is broken: " + err.Error(),
			"keep one number of lines in it, and # comments"}}
	}
	total := Total(docs)
	if total <= budget {
		return nil
	}
	parts := make([]string, 0, len(docs))
	for d, n := range docs {
		parts = append(parts, fmt.Sprintf("%s %d", d, n))
	}
	sort.Strings(parts)
	return []Finding{{p, line, DocsBudget,
		fmt.Sprintf("the docs have %d lines, over the budget of %d (%s)", total, budget, strings.Join(parts, ", ")),
		fmt.Sprintf("cut the docs to %d lines or fewer; the budget only goes down", budget)}}
}

// Raised checks that the budget in the file at p did not go up from where
// the branch left main to head, its text now, unless one of messages, the
// branch's commit messages, has a line of RaiseLine, the budget now and why. There, base is the file's text, or "" when it had none; the docs had
// total lines, which is the budget a base without one allows.
func Raised(p, base string, total int, head string, messages []string) []Finding {
	now, line, err := ParseBudget(head)
	if err != nil || override(messages, now) {
		return nil
	}
	was, _, err := ParseBudget(base)
	what := fmt.Sprintf("the budget went up from %d to %d", was, now)
	if err != nil {
		was = total
		what = fmt.Sprintf("the budget, %d, is over the %d lines of docs where the branch left main, which had no budget", now, total)
	}
	if now <= was {
		return nil
	}
	return []Finding{{p, line, BudgetRaised, what,
		fmt.Sprintf("cut the docs instead, or give the reason on a line %q in the commit message", fmt.Sprintf("%s %d <why>", RaiseLine, now))}}
}

// override reports whether a message has a line of RaiseLine, budget and
// why.
func override(messages []string, budget int) bool {
	for _, m := range messages {
		for _, l := range strings.Split(m, "\n") {
			r, ok := strings.CutPrefix(l, RaiseLine)
			fields := strings.Fields(r)
			if ok && len(fields) > 1 && fields[0] == strconv.Itoa(budget) {
				return true
			}
		}
	}
	return false
}

// NoBase is what happens when the budget at p cannot be compared with
// main's, for the reason why: under CI, which fetches main to compare, a
// finding; elsewhere only a note.
func NoBase(p, why string, ci bool) ([]Finding, string) {
	if ci {
		return []Finding{{p, 0, BudgetRaised, "no base to compare the budget with: " + why,
			"check out with the history and origin/main (fetch-depth: 0)"}}, ""
	}
	return nil, fmt.Sprintf("repolint: %s, so %s was not compared with main's", why, p)
}
