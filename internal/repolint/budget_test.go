package repolint

import (
	"strings"
	"testing"
)

func TestParseBudget(t *testing.T) {
	for _, c := range []struct {
		text         string
		budget, line int
		err          string
	}{
		{"421\n", 421, 1, ""},
		{"# a\n\n  # b\n 0 \n# c\n", 0, 4, ""},
		{"# a\n", 0, 0, "no number"},
		{"", 0, 0, "no number"},
		{"1\n2\n", 0, 0, "a second number on line 2"},
		{"# a\nmany\n", 0, 0, `"many" on line 2 is no number of lines`},
		{"-1\n", 0, 0, `"-1" on line 1 is no number of lines`},
	} {
		budget, line, err := ParseBudget(c.text)
		if budget != c.budget || line != c.line || (err == nil) != (c.err == "") || err != nil && err.Error() != c.err {
			t.Errorf("ParseBudget(%q) = %d, %d, %v", c.text, budget, line, err)
		}
	}
}

func TestOver(t *testing.T) {
	docs := map[string]int{"docs/b.md": 3, "README.md": 5, "CONTRIBUTING.md": 2}
	if Total(docs) != 10 || Total(nil) != 0 {
		t.Fatalf("Total = %d", Total(docs))
	}
	want(t, Over("budget", "# x\n10\n", docs))
	found := Over("budget", "# x\n9\n", docs)
	want(t, found, "2 docs-budget")
	if found[0].Problem != "the docs have 10 lines, over the budget of 9 (CONTRIBUTING.md 2, README.md 5, docs/b.md 3)" ||
		found[0].Fix != "cut the docs to 9 lines or fewer; the budget only goes down" || found[0].Path != "budget" {
		t.Fatalf("finding = %+v", found[0])
	}
	found = Over("budget", "nine\n", docs)
	want(t, found, "0 docs-budget")
	if !strings.Contains(found[0].Problem, `"nine" on line 1`) {
		t.Fatalf("finding = %+v", found[0])
	}
}

func TestRaised(t *testing.T) {
	why := RaiseLine + " 11 the API page came back"
	for _, c := range []struct {
		base     string
		total    int
		head     string
		messages []string
		raised   bool
	}{
		{"10\n", 99, "10\n", nil, false},
		{"10\n", 99, "9\n", nil, false},
		{"10\n", 0, "11\n", nil, true},
		{"10\n", 0, "# x\n11\n", []string{"Docs\n\nmore\n"}, true},
		{"10\n", 0, "11\n", []string{"a", "Docs\n\n" + why + "\n"}, false},
		{"10\n", 0, "11\n", []string{RaiseLine + "  \n"}, true},
		{"10\n", 0, "11\n", []string{RaiseLine + " 11\n"}, true},
		{"10\n", 0, "11\n", []string{RaiseLine + " the API page came back\n"}, true},
		{"10\n", 0, "11\n", []string{RaiseLine + " 12 the API page came back\n"}, true},
		{"10\n", 0, "11\n", []string{RaiseLine + " 011 the API page came back\n"}, true},
		{"10\n", 0, "11\n", []string{RaiseLine + "\t11  the API page\n"}, false},
		{"10\n", 0, "11\n", []string{" " + why}, true},
		{"10\n", 0, "many\n", nil, false},
		// The review's input: a branch whose base has no budget raised it
		// from 425 to 9999. The docs' lines there are the budget.
		{"", 425, "9999\n", []string{"raise without reason"}, true},
		{"", 425, "425\n", nil, false},
		{"", 425, "426\n", nil, true},
		{"", 425, "426\n", []string{why}, true},
		{"", 425, "426\n", []string{RaiseLine + " 426 a new page"}, false},
		// A branch stacked on one that raised the budget to 454 inherits its
		// line, which allows 454 only.
		{"", 425, "454\n", []string{RaiseLine + " 454 AGENTS.md now counts"}, false},
		{"", 425, "9999\n", []string{"raise without reason", RaiseLine + " 454 AGENTS.md now counts"}, true},
		{"broken\n", 425, "426\n", nil, true},
	} {
		found := Raised("budget", c.base, c.total, c.head, c.messages)
		if (len(found) == 1) != c.raised || len(found) > 1 {
			t.Errorf("Raised(%q, %d, %q, %q) = %+v", c.base, c.total, c.head, c.messages, found)
		}
	}
	found := Raised("budget", "10\n", 0, "# x\n11\n", nil)
	want(t, found, "2 docs-budget-raised")
	if found[0].Problem != "the budget went up from 10 to 11" || !strings.Contains(found[0].Fix, `"`+RaiseLine+` 11 <why>"`) {
		t.Fatalf("finding = %+v", found[0])
	}
	found = Raised("budget", "", 425, "9999\n", nil)
	if found[0].Problem != "the budget, 9999, is over the 425 lines of docs where the branch left main, which had no budget" {
		t.Fatalf("finding = %+v", found[0])
	}
}

func TestNoBase(t *testing.T) {
	found, note := NoBase("budget", "no merge base", true)
	if note != "" || len(found) != 1 || found[0].Rule != BudgetRaised || found[0].Problem != "no base to compare the budget with: no merge base" {
		t.Fatalf("NoBase under CI = %+v, %q", found, note)
	}
	found, note = NoBase("budget", "no merge base", false)
	if found != nil || note != "repolint: no merge base, so budget was not compared with main's" {
		t.Fatalf("NoBase = %+v, %q", found, note)
	}
}
