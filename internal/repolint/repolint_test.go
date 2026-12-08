package repolint

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// today is the day the tests check markers on.
var today = time.Date(2026, 12, 8, 15, 4, 5, 0, time.UTC)

// artifactURL is a link to a Claude Artifact, split so that this file does
// not match the rule it tests.
const artifactURL = "https://claude.ai/" + "artifact/abc"

// rules is each finding's line and rule.
func rules(found []Finding) []string {
	out := make([]string, 0, len(found))
	for _, f := range found {
		out = append(out, strconv.Itoa(f.Line)+" "+f.Rule)
	}
	return out
}

func want(t *testing.T, found []Finding, lines ...string) {
	t.Helper()
	if got := rules(found); !reflect.DeepEqual(got, lines) && (len(got) != 0 || len(lines) != 0) {
		t.Fatalf("found %q, want %q", got, lines)
	}
}

func TestFindingString(t *testing.T) {
	f := Finding{"README.md", 3, Slop, "the word \"delve\"", "say it plainly, or cut it"}
	if got := f.String(); got != `README.md:3: slop: the word "delve"; say it plainly, or cut it` {
		t.Fatalf("String = %q", got)
	}
	f.Line = 0
	if got := f.String(); got != `README.md: slop: the word "delve"; say it plainly, or cut it` {
		t.Fatalf("String = %q", got)
	}
}

func TestCJKOutsideTests(t *testing.T) {
	text := "package x\n// 日本語\nvar s = \"ｘ\"\n"
	want(t, File("internal/x/x.go", text, today), "2 cjk", "3 cjk")
	want(t, File("internal/x/x_test.go", text, today))
	want(t, File("internal/x/testdata/a.txt", text, today))
	want(t, File("testdata/a.txt", text, today))
	want(t, File("internal/x/testdata.go", text, today), "2 cjk", "3 cjk")
	// At the start of a line too.
	want(t, File("a.txt", "見", today), "1 cjk")
	if got := File("a.txt", "a見", today)[0]; got.Problem != "CJK text ('見')" || !strings.Contains(got.Fix, "English") {
		t.Fatalf("finding = %+v", got)
	}
}

// The review's input: CJK in file names passed.
func TestCJKInPaths(t *testing.T) {
	found := File("docs/設計.md", "Plain English.\n", today)
	want(t, found, "0 cjk")
	if found[0].Problem != "the file's path has CJK text ('設')" || found[0].Path != "docs/設計.md" {
		t.Fatalf("finding = %+v", found[0])
	}
	want(t, File("internal/名前/x.go", "package x\n", today), "0 cjk")
	want(t, File("internal/名前/x_test.go", "package x\n", today))
	want(t, File("img/名前.png", "\x00", today), "0 cjk")
}

func TestIsCJK(t *testing.T) {
	for r, cjk := range map[rune]bool{
		'a': false, 'é': false, '\u2014': false, 0x2e7f: false, 0x2fe0: false, 0xa000: false, 0xfeff: false, 0xfff0: false,
		0x1f1ff: false, 0x40000: false,
		0x3000: true, 0x3001: true, 0x303f: true, 0xff00: true, 0xff01: true, 0xffef: true,
		'あ': true, 'ア': true, 'ｱ': true, '漢': true, '한': true, 'ㄅ': true, 0x20000: true, 0x2ea: true,
		// The review's input: marks of the Common script.
		'ー': true, '・': true, '㈱': true, '㍻': true, 0x2e80: true, 0x2ff0: true, 0x1f200: true, 0x1b000: true,
	} {
		if IsCJK(r) != cjk {
			t.Errorf("IsCJK(%U) = %v", r, !cjk)
		}
	}
}

// The review's input: one NUL byte made README.md and a .sql file binary,
// and skipped every rule.
func TestANULDoesNotHideText(t *testing.T) {
	readme := "- One read lists the tasks that are ready \u2014 crucial, see " + artifactURL + " and 見 <!-- \x00 -->"
	want(t, File("README.md", readme, today), "1 cjk", "1 artifact-link", "1 slop")
	want(t, File("db/x.sql", "-- 見つかりません \x00\nSELECT 1;\n", today), "1 cjk")
	want(t, File("a.png", "\x00見 "+artifactURL, today))
	want(t, File("a.png", "見", today), "1 cjk")
	want(t, File("a.txt", "\x01見", today), "1 cjk")
}

func TestText(t *testing.T) {
	for p, text := range map[string]bool{
		"main.go": true, "go.mod": true, "go.sum": true, "a/b.SQL": true, "README.md": true, "x.markdown": true,
		"a.yml": true, "a.yaml": true, "mise.toml": true, "a.json": true, "a.sh": true, "a.ts": true, "a.mts": true,
		"a.js": true, "a.mjs": true, "a.txt": true, "a.html": true, "a.css": true, "a.csv": true, "a.xml": true,
		"Dockerfile": true, "ci/postgres/Dockerfile": true, "LICENSE": true, "Makefile": true,
		"tools/repolint/docs-budget": true, ".gitignore": true, ".dockerignore": true,
		"a.png": false, "a": false, "LICENSE.bin": false, "x/Dockerfile.gz": false,
	} {
		if Text(p) != text {
			t.Errorf("Text(%q) = %v", p, !text)
		}
	}
}

func TestArtifactLinks(t *testing.T) {
	for _, line := range []string{
		artifactURL,
		"see HTTPS://CLAUDE.AI/" + "ARTIFACT/abc",
		"https://claude.ai/code/" + "artifact/0b5c",
		// The review's input: public pages, and percent-encoded links.
		"https://claude.ai/public/" + "artifacts/0b5c",
		"https://claude.site/" + "artifacts/0b5c",
		"https%3A%2F%2Fclaude.ai%2F" + "artifact%2Fabc",
		"claude%2Eai%2F" + "artifacts",
		"claude.ai%252F" + "artifact",
	} {
		want(t, File("main.go", line, today), "1 artifact-link")
	}
	for _, line := range []string{"https://claude.ai/code/session_01", "claude.ai/" + "artifactx", "%zz claude.ai"} {
		want(t, File("main.go", line, today))
	}
}

func TestEnvironmentTerms(t *testing.T) {
	for _, term := range EnvironmentTerms() {
		found := File("docs/x.md", "a\nsee "+strings.ToUpper(term)+" here\n", today)
		want(t, found, "2 environment")
		if !strings.Contains(found[0].Problem, term) || !strings.Contains(found[0].Fix, "<owner>") {
			t.Fatalf("finding = %+v", found[0])
		}
	}
	want(t, File("README.md", "ghcr.io/<owner>/karukan and github.com/someone/karukan\n", today))
}

func TestFindingsAreInLineOrder(t *testing.T) {
	readme := "## Features\n- " + strings.Repeat("a", MaxFeature+1) + "\n" + artifactURL + " " + EnvironmentTerms()[0] + "\n"
	want(t, File("README.md", readme, today), "2 feature-length", "3 artifact-link", "3 environment")
}

func TestMarkers(t *testing.T) {
	line := func(rule, until string) string {
		return "a \u2014 b <!-- repolint:allow " + rule + " until=" + until + " reason=a quoted title -->"
	}
	want(t, File("README.md", line("slop", "2026-12-08"), today))
	want(t, File("README.md", line("slop", "2027-01-01"), today))
	want(t, File("README.md", line("cjk", "2027-01-01"), today), "1 slop")
	found := File("README.md", line("slop", "2026-12-07"), today)
	want(t, found, "1 slop")
	if found[0].Problem != "a dash (U+2014) (its exception ended on 2026-12-07)" {
		t.Fatalf("problem = %q", found[0].Problem)
	}
	found = File("README.md", line("slop", "2026-1-9"), today)
	if len(found) != 1 || found[0].Problem != "a dash (U+2014) (its marker's until=2026-1-9 is no YYYY-MM-DD date)" {
		t.Fatalf("found %+v", found)
	}
	// No reason, no exception.
	want(t, File("README.md", "a \u2014 b repolint:allow slop until=2027-01-01 reason=", today), "1 slop")
	// One marker for each rule on a line; a bad one does not hide a good one.
	two := "見 " + artifactURL + " repolint:allow cjk until=2026-99-01 reason=x repolint:allow cjk until=2026-12-31 reason=y" +
		" repolint:allow artifact-link until=2026-12-08 reason=z"
	want(t, File("main.go", two, today))
	// The marker counts on its own line only.
	want(t, File("main.go", "// repolint:allow cjk until=2027-01-01 reason=x\n見\n", today), "2 cjk")
	want(t, File("main.go", "見\n// repolint:allow cjk until=2027-01-01 reason=x\n", today), "1 cjk")
}

// The review's input: an exception until 9999 worked. It may end at most
// MaxException days ahead.
func TestAMarkerEndsWithin90Days(t *testing.T) {
	text := "package y\n\nconst t = \"見つかりません\" // repolint:allow cjk until=9999-12-31 reason=x\n"
	found := File("internal/y.go", text, today)
	want(t, found, "3 cjk")
	if found[0].Problem != "CJK text ('見') (its exception ends on 9999-12-31, more than 90 days ahead; end it by 2027-03-08)" {
		t.Fatalf("problem = %q", found[0].Problem)
	}
	want(t, File("main.go", "見 repolint:allow cjk until=2027-03-08 reason=x", today))
	want(t, File("main.go", "見 repolint:allow cjk until=2027-03-09 reason=x", today), "1 cjk")
}
