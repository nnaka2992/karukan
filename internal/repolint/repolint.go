// Package repolint finds the mistakes this repository's text kept having:
// CJK text outside the tests, links to Claude Artifacts, words that name one
// environment, slop in the documentation, long feature bullets, and
// documentation over its line budget. Each check is a pure function of paths
// and texts; tools/repolint gives it the tracked files.
//
// A line may be excepted from a rule until a date, at most MaxException
// days ahead, by a marker on that line: repolint:allow <rule>
// until=<YYYY-MM-DD> reason=<why>. The marker is read only on a line the
// rule finds something on, and stops working the day after its date.
package repolint

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// The rules, as findings and markers name them.
const (
	CJK           = "cjk"
	ArtifactLink  = "artifact-link"
	Environment   = "environment"
	Slop          = "slop"
	FeatureLength = "feature-length"
	DocsBudget    = "docs-budget"
	BudgetRaised  = "docs-budget-raised"
)

// EnvironmentTerms is the deny-list of the environment rule: names of one
// cluster, one machine's paths and tools, and one account's registry. Each
// is split with + so that this file does not match it; the tests split them
// the same way.
func EnvironmentTerms() []string {
	return []string{
		"my" + "kube",
		"systemd" + "-run",
		"Memory" + "Max",
		"/ho" + "me/",
		"/tmp/" + "claude",
		"scratch" + "pad",
		"app-" + "karukan",
		"ghcr.io/" + "nnaka2992",
	}
}

// artifactLink is a link to a Claude Artifact or a published one, in any of
// their forms. The escaped dots keep this line from matching it.
var artifactLink = regexp.MustCompile(`(?i)claude\.(?:ai|site)/(?:(?:code|public)/)?artifacts?\b`)

// Finding is one thing a rule found: in a file, on a line (0 when it is about
// the whole file), what is wrong and what to do instead.
type Finding struct {
	Path    string
	Line    int
	Rule    string
	Problem string
	Fix     string
}

// String is the finding as tools/repolint prints it:
// path:line: rule: problem; fix.
func (f Finding) String() string {
	where := f.Path
	if f.Line > 0 {
		where = fmt.Sprintf("%s:%d", f.Path, f.Line)
	}
	return fmt.Sprintf("%s: %s: %s; %s", where, f.Rule, f.Problem, f.Fix)
}

// A check finds what is wrong with one line, and what to do instead; "" when
// nothing is.
type check func(line string) (problem, fix string)

// File returns what the rules find in a file's path and content, less what
// its markers except on today. A binary file (Binary) has only its path
// checked.
func File(p, content string, today time.Time) []Finding {
	var found []Finding
	if !Tests(p) {
		if problem, fix := cjk(p); problem != "" {
			found = append(found, Finding{p, 0, CJK, "the file's path has " + problem, fix})
		}
	}
	if Binary(p, content) {
		return found
	}
	lines := strings.Split(content, "\n")
	return append(found, allow(lineFindings(p, lines), lines, today)...)
}

// lineFindings is what the line rules find in a text file's lines.
func lineFindings(p string, lines []string) []Finding {
	var found []Finding
	if !Tests(p) {
		found = scan(found, p, CJK, lines, cjk)
	}
	found = scan(found, p, ArtifactLink, lines, artifact)
	found = scan(found, p, Environment, lines, environment)
	if IsDoc(p) {
		found = scan(found, p, Slop, prose(lines), slop)
		found = append(found, Features(p, lines)...)
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].Line < found[j].Line })
	return found
}

// scan appends to found one finding of rule for each line that c finds
// something on.
func scan(found []Finding, p, rule string, lines []string, c check) []Finding {
	for i, line := range lines {
		if problem, fix := c(line); problem != "" {
			found = append(found, Finding{p, i + 1, rule, problem, fix})
		}
	}
	return found
}

// Tests reports whether p is test code, where CJK text may stand: a Go test
// file, or a file under a testdata directory.
func Tests(p string) bool {
	return strings.HasSuffix(p, "_test.go") || strings.HasPrefix(p, "testdata/") ||
		strings.Contains(p, "/testdata/")
}

// Binary reports whether a file is binary, and so has no lines to check: a
// NUL byte in a file whose name is not a known kind of text (Text).
func Binary(p, content string) bool {
	return !Text(p) && strings.ContainsRune(content, 0)
}

// Text reports whether p's name is a known kind of text, which is checked
// whatever bytes it holds.
func Text(p string) bool {
	base := path.Base(p)
	for _, name := range []string{"Dockerfile", "LICENSE", "Makefile", "docs-budget", ".gitignore", ".dockerignore"} {
		if base == name {
			return true
		}
	}
	ext := strings.ToLower(path.Ext(base))
	for _, e := range []string{".go", ".mod", ".sum", ".sql", ".md", ".markdown", ".txt", ".yml", ".yaml",
		".toml", ".json", ".sh", ".ts", ".mts", ".js", ".mjs", ".html", ".css", ".csv", ".xml"} {
		if ext == e {
			return true
		}
	}
	return false
}

// cjkBlocks is the Unicode blocks of CJK scripts and their symbols, with
// the marks in the Common script such as the prolonged sound mark and the
// enclosed and squared forms.
var cjkBlocks = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x1100, Hi: 0x11ff, Stride: 1}, // Hangul Jamo
		{Lo: 0x2e80, Hi: 0x2fdf, Stride: 1}, // radicals
		{Lo: 0x2ff0, Hi: 0x9fff, Stride: 1}, // description characters to the unified ideographs
		{Lo: 0xa960, Hi: 0xa97f, Stride: 1}, // Hangul Jamo Extended-A
		{Lo: 0xac00, Hi: 0xd7ff, Stride: 1}, // Hangul syllables and Jamo Extended-B
		{Lo: 0xf900, Hi: 0xfaff, Stride: 1}, // compatibility ideographs
		{Lo: 0xfe30, Hi: 0xfe4f, Stride: 1}, // compatibility forms
		{Lo: 0xff00, Hi: 0xffef, Stride: 1}, // halfwidth and fullwidth forms
	},
	R32: []unicode.Range32{
		{Lo: 0x16fe0, Hi: 0x16fff, Stride: 1}, // ideographic symbols
		{Lo: 0x1aff0, Hi: 0x1b16f, Stride: 1}, // kana extensions and supplement
		{Lo: 0x1f200, Hi: 0x1f2ff, Stride: 1}, // enclosed ideographic supplement
		{Lo: 0x20000, Hi: 0x3ffff, Stride: 1}, // ideograph extensions
	},
}

// IsCJK reports whether r is CJK: in a CJK block (cjkBlocks), or of the Han,
// Hiragana, Katakana, Hangul or Bopomofo script.
func IsCJK(r rune) bool {
	return unicode.In(r, cjkBlocks, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Bopomofo)
}

func cjk(line string) (string, string) {
	i := strings.IndexFunc(line, IsCJK)
	if i < 0 {
		return "", ""
	}
	return fmt.Sprintf("CJK text (%q)", []rune(line[i:])[0]),
		"write it in English; CJK text belongs only in *_test.go and testdata"
}

// percent is a percent-encoded byte.
var percent = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)

// decode is line with its percent-encoded bytes decoded, twice over.
func decode(line string) string {
	for range 2 {
		line = percent.ReplaceAllStringFunc(line, func(m string) string {
			b, _ := strconv.ParseUint(m[1:], 16, 8)
			return string(rune(b))
		})
	}
	return line
}

func artifact(line string) (string, string) {
	if !artifactLink.MatchString(decode(line)) {
		return "", ""
	}
	return "a link to a Claude Artifact",
		"Artifacts are private: put what it says in the repository, or link to a public page"
}

func environment(line string) (string, string) {
	lower := strings.ToLower(line)
	for _, term := range EnvironmentTerms() {
		if strings.Contains(lower, strings.ToLower(term)) {
			return fmt.Sprintf("%q names one environment", term),
				"write what any reader can use: ghcr.io/<owner>, a path in the repository, a generic command"
		}
	}
	return "", ""
}

// marker is an exception on a line: the rule, the last day and the reason.
var marker = regexp.MustCompile(`repolint:allow ([a-z-]+) until=(\S+) reason=\S`)

// day is the layout of a marker's date.
const day = "2006-01-02"

// MaxException is the most days after today a marker's last day may be.
const MaxException = 90

// allow returns found less the findings a marker on their line excepts on
// today. A finding whose marker expired, ends too late or has no date says
// so.
func allow(found []Finding, lines []string, today time.Time) []Finding {
	var kept []Finding
	now, latest := today.Format(day), today.AddDate(0, 0, MaxException).Format(day)
	for _, f := range found {
		until, ok := exception(lines[f.Line-1], f.Rule)
		excepted, note := verdict(until, ok, now, latest)
		if !excepted {
			f.Problem += note
			kept = append(kept, f)
		}
	}
	return kept
}

// verdict is whether a marker's last day, until (a date when ok), excepts a
// finding on today when it may be no later than latest; and when it does
// not, what the finding says about it.
func verdict(until string, ok bool, today, latest string) (bool, string) {
	if !ok && until != "" {
		return false, fmt.Sprintf(" (its marker's until=%s is no YYYY-MM-DD date)", until)
	}
	if !ok {
		return false, ""
	}
	if until < today {
		return false, fmt.Sprintf(" (its exception ended on %s)", until)
	}
	if until > latest {
		return false, fmt.Sprintf(" (its exception ends on %s, more than %d days ahead; end it by %s)", until, MaxException, latest)
	}
	return true, ""
}

// exception is the last day of the marker on line for rule, and whether
// there is one with a date; a marker for rule without a date gives what it
// has instead, and false.
func exception(line, rule string) (string, bool) {
	bad := ""
	for _, m := range marker.FindAllStringSubmatch(line, -1) {
		if m[1] != rule {
			continue
		}
		if _, err := time.Parse(day, m[2]); err != nil {
			bad = m[2]
			continue
		}
		return m[2], true
	}
	return bad, false
}
