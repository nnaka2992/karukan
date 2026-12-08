package repolint

import (
	"flag"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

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

// plain is text no rule finds anything in: its letters spell no listed
// word, and it opens no fenced block.
var plain = rapid.StringOfN(rapid.RuneFrom([]rune("xyz 0123456789.,:;()'\"-_#")), 0, 40, -1)

// doc is lines of plain text.
var doc = rapid.SliceOfN(plain, 1, 12)

// insert puts s into line i of lines, at a rune boundary, and returns the
// lines joined.
func insert(t *rapid.T, lines []string, s string) (string, int) {
	i := rapid.IntRange(0, len(lines)-1).Draw(t, "line")
	at := rapid.IntRange(0, len(lines[i])).Draw(t, "at")
	changed := append([]string(nil), lines...)
	changed[i] = lines[i][:at] + s + lines[i][at:]
	return strings.Join(changed, "\n"), i + 1
}

// one fails t unless found is exactly one finding of rule on line.
func one(t *rapid.T, found []Finding, rule string, line int) {
	t.Helper()
	if len(found) != 1 || found[0].Rule != rule || found[0].Line != line {
		t.Fatalf("found %+v, want %s on line %d", found, rule, line)
	}
}

// Plain text is found clean in any file.
func TestPlainTextIsClean(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		p := rapid.SampledFrom([]string{"main.go", "README.md", "docs/a.md", "x_test.go"}).Draw(t, "path")
		if found := File(p, strings.Join(doc.Draw(t, "lines"), "\n"), today); len(found) != 0 {
			t.Fatalf("found %+v", found)
		}
	})
}

// One CJK character anywhere outside the tests is found on its line, and
// only there; in the tests it is not.
func TestOneCJKCharacterIsFound(t *testing.T) {
	cjk := rapid.RuneFrom(nil, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
	rapid.Check(t, func(t *rapid.T) {
		text, line := insert(t, doc.Draw(t, "lines"), string(cjk.Draw(t, "cjk")))
		one(t, File("internal/x/x.go", text, today), CJK, line)
		if found := File("internal/x/x_test.go", text, today); len(found) != 0 {
			t.Fatalf("in a test, found %+v", found)
		}
	})
}

// A listed term, in any case, is found on its line in any file.
func TestATermIsFound(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		term := []rune(rapid.SampledFrom(EnvironmentTerms()).Draw(t, "term"))
		for i, r := range term {
			if rapid.Bool().Draw(t, "upper") {
				term[i] = unicode.ToUpper(r)
			}
		}
		text, line := insert(t, doc.Draw(t, "lines"), " "+string(term)+" ")
		p := rapid.SampledFrom([]string{"main.go", "README.md", "x_test.go", ".github/workflows/ci.yml"}).Draw(t, "path")
		one(t, File(p, text, today), Environment, line)
	})
}

// A listed word, in any case, is slop in the docs' prose, and not inside a
// fenced block or another word.
func TestASlopWordIsFoundInProse(t *testing.T) {
	words := strings.Split("additionally crucial delve enhance foster landscape pivotal showcase testament underscore vibrant", " ")
	rapid.Check(t, func(t *rapid.T) {
		word := rapid.SampledFrom(words).Draw(t, "word")
		if rapid.Bool().Draw(t, "title") {
			word = strings.ToUpper(word[:1]) + word[1:]
		}
		lines := doc.Draw(t, "lines")
		text, line := insert(t, lines, " "+word+" ")
		one(t, File("docs/a.md", text, today), Slop, line)
		if found := File("docs/a.md", "~~~\n"+text, today); len(found) != 0 {
			t.Fatalf("in a block, found %+v", found)
		}
		inside, _ := insert(t, lines, " x"+word+" ")
		if found := File("docs/a.md", inside, today); len(found) != 0 {
			t.Fatalf("inside a word, found %+v", found)
		}
	})
}

// A feature is too long when it has more than MaxFeature characters, however
// its lines are wrapped.
func TestAFeatureIsTooLongPastTheLimit(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		words := rapid.SliceOfN(rapid.StringOfN(rapid.RuneFrom([]rune("ab見")), 1, 12, -1), 1, 20).Draw(t, "words")
		lines := []string{"## Features", "- " + words[0]}
		for _, w := range words[1:] {
			if rapid.Bool().Draw(t, "wrap") {
				lines = append(lines, "  "+w)
			} else {
				lines[len(lines)-1] += " " + w
			}
		}
		n := len([]rune(strings.Join(words, " ")))
		found := Features("README.md", lines)
		if (len(found) == 1) != (n > MaxFeature) || len(found) > 1 {
			t.Fatalf("%d characters: found %+v", n, found)
		}
	})
}

// The docs are over the budget exactly when their lines are more than it.
func TestOverExactlyPastTheBudget(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		counts := rapid.SliceOfN(rapid.IntRange(0, 500), 0, 6).Draw(t, "lines")
		docs, total := map[string]int{}, 0
		for i, n := range counts {
			docs["docs/"+strconv.Itoa(i)+".md"] = n
			total += n
		}
		budget := rapid.IntRange(0, 3000).Draw(t, "budget")
		found := Over("budget", "# x\n"+strconv.Itoa(budget)+"\n", docs)
		if (len(found) == 1) != (total > budget) || len(found) > 1 {
			t.Fatalf("%d lines, budget %d: found %+v", total, budget, found)
		}
	})
}

// A branch raises the budget, or past the docs' lines where main had none,
// only with a reason in a commit message.
func TestRaisedOnlyWithoutAReason(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		was, now := rapid.IntRange(0, 2000).Draw(t, "was"), rapid.IntRange(0, 2000).Draw(t, "now")
		messages := rapid.SliceOfN(plain, 0, 3).Draw(t, "messages")
		reason := rapid.Bool().Draw(t, "reason")
		if reason {
			messages = append(messages, "Docs\n\n"+RaiseLine+" "+strconv.Itoa(now)+" a new page\n")
		}
		base := strconv.Itoa(was) + "\n"
		if rapid.Bool().Draw(t, "no budget") {
			base = ""
		}
		found := Raised("budget", base, was, strconv.Itoa(now)+"\n", messages)
		if (len(found) == 1) != (now > was && !reason) || len(found) > 1 {
			t.Fatalf("%d to %d, reason %v: found %+v", was, now, reason, found)
		}
	})
}

// A marker excepts its rule's finding through its last day, not after, and
// only when that day is at most MaxException days ahead.
func TestAMarkerEndsAfterItsDay(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		days := rapid.IntRange(-800, 800).Draw(t, "days")
		until := today.AddDate(0, 0, days).Format(time.DateOnly)
		line := "見 // repolint:allow cjk until=" + until + " reason=a test"
		found := File("main.go", line, today)
		if (len(found) == 0) != (days >= 0 && days <= MaxException) || len(found) > 1 {
			t.Fatalf("until %s: found %+v", until, found)
		}
	})
}

// Lines counts the lines a text was joined from, ended by a newline or not;
// without one, an empty last line cannot be told from no line.
func TestLinesCountsTheLines(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		lines := doc.Draw(t, "lines")
		text, want := strings.Join(lines, "\n"), len(lines)
		if rapid.Bool().Draw(t, "newline") {
			text += "\n"
		} else if lines[len(lines)-1] == "" {
			want--
		}
		if got := Lines(text); got != want {
			t.Fatalf("Lines(%q) = %d, want %d", text, got, want)
		}
	})
}
