package repolint

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestIsDoc(t *testing.T) {
	for p, doc := range map[string]bool{
		"README.md": true, "CONTRIBUTING.md": true, "docs/api.md": true, "AGENTS.md": true,
		// The review's input: Markdown outside README.md, CONTRIBUTING.md and docs/*.md.
		"ARCHITECTURE.md": true, "docs/guide/setup.md": true, "docs/extra.MD": true, "docs/extra.markdown": true,
		"x/README.Markdown": true,
		"docs/api.txt":      false, "md": false, "a.mdx": false, "README": false,
	} {
		if IsDoc(p) != doc {
			t.Errorf("IsDoc(%q) = %v", p, !doc)
		}
	}
}

// The review's input, ARCHITECTURE.md and the others above, each 300 lines
// of dashes and slop words.
func TestEveryMarkdownFileIsProse(t *testing.T) {
	text := strings.Repeat("A crucial line \u2014 that should delve.\n", 300)
	for _, p := range []string{"ARCHITECTURE.md", "docs/guide/setup.md", "docs/extra.MD", "docs/extra.markdown"} {
		if found := File(p, text, today); len(found) != 300 || found[299].Line != 300 || found[0].Rule != Slop {
			t.Fatalf("%s: %d findings", p, len(found))
		}
	}
	want(t, File("main.go", text, today))
}

func TestLines(t *testing.T) {
	for text, n := range map[string]int{"": 0, "a": 1, "a\n": 1, "a\nb": 2, "a\nb\n": 2, "\n": 1, "\n\n": 2} {
		if got := Lines(text); got != n {
			t.Errorf("Lines(%q) = %d, want %d", text, got, n)
		}
	}
}

func TestIndent(t *testing.T) {
	for line, col := range map[string]int{"": 0, "a": 0, " a": 1, "   a": 3, "\ta": 4, " \ta": 4, "    \ta": 8, "\t \ta": 8, "  ": 2} {
		if got := indent(line); got != col {
			t.Errorf("indent(%q) = %d, want %d", line, got, col)
		}
	}
}

func TestSlopInDocs(t *testing.T) {
	for line, problem := range map[string]string{
		"a \u2014 b":           "a dash (U+2014)",
		"\u2013 at the start":  "a dash (U+2013)",
		"a \u2012 b":           "a dash (U+2012)",
		"a \u2015 b":           "a dash (U+2015)",
		"\u201cquoted\u201d":   "a curly quote (U+201C)",
		"it\u2019s":            "a curly quote (U+2019)",
		"\u2018a":              "a curly quote (U+2018)",
		"a\u201d":              "a curly quote (U+201D)",
		"We Delve into it.":    "the word \"Delve\"",
		"UNDERSCORE":           "the word \"UNDERSCORE\"",
		"x, additionally, y":   "the word \"additionally\"",
		"a vibrant landscape":  "the word \"vibrant\"",
		"crucial":              "the word \"crucial\"",
		"to enhance":           "the word \"enhance\"",
		"to foster":            "the word \"foster\"",
		"pivotal":              "the word \"pivotal\"",
		"a showcase":           "the word \"showcase\"",
		"a testament":          "the word \"testament\"",
		"the landscape of it.": "the word \"landscape\"",
		// The review's input: entities.
		"Here &mdash; there":    "a dash (&mdash;)",
		"Here &ndash; there":    "a dash (&ndash;)",
		"&ldquo;q&rdquo;":       "a curly quote (&ldquo;)",
		"it&rsquo;s, &lsquo;a":  "a curly quote (&rsquo;)",
		"a `b` and a \u2014 c":  "a dash (U+2014)",
		"[landscape](/a) here.": "the word \"landscape\"",
	} {
		found := File("docs/a.md", line, today)
		if len(found) != 1 || found[0].Rule != Slop || found[0].Problem != problem || found[0].Fix == "" {
			t.Errorf("%q: found %+v, want %q", line, found, problem)
		}
	}
	// Whole words only, and only in the docs.
	for _, line := range []string{"enhanced", "an underscore_name", "delves", "fostering", "&mdash", "&MDASH;"} {
		want(t, File("README.md", line, today))
	}
	for _, p := range []string{"main.go", "docs/a.txt", "README"} {
		want(t, File(p, "a \u2014 crucial", today))
	}
}

// The review's input: slop in inline code, a URL, an indented code block
// and a fence in a list item was found.
func TestSlopLeavesCodeAndURLsAlone(t *testing.T) {
	for _, line := range []string{
		"Use `a \u2014 b` as the separator.",
		"Use ``a ` \u2014 delve`` or ```crucial```.",
		"See [the guide](https://example.com/landscape/enhance).",
		"See [the guide](/docs/landscape.md \"a \u2014 title\").",
		"See https://example.com/landscape, www.example.com/delve or ftp://x/crucial.",
		"See <https://example.com/landscape> or <crucial@example.com>.",
		"[guide]: https://example.com/landscape",
		"   [guide]: /landscape \"a crucial \u2014 title\"",
	} {
		want(t, File("docs/api.md", line, today))
	}
	doc := strings.Join([]string{
		"Run it:",                     // 1
		"",                            // 2
		"    curl -H 'X: a \u2014 b'", // 3: indented code
		"",                            // 4
		"\tcrucial",                   // 5: indented code, after a blank line
		"1. Run:",                     // 6
		"",                            // 7
		"    ```sh",                   // 8: a fence in the item
		"    echo \u201chi\u201d \u2014 delve",
		"    ```",
		"   continued, crucial",    // 11: the item's paragraph
		"",                         // 12
		"       vibrant code",      // 13: code, four past the item's text
		"",                         // 14
		"Back out: pivotal",        // 15
		"text",                     // 16
		"    a lazy line, crucial", // 17: continues the paragraph
	}, "\n")
	want(t, File("docs/api.md", doc, today), "11 slop", "15 slop", "17 slop")
}

// The review's lines for docs/api.md, as they were. Line 4 follows a
// paragraph, so it continues the paragraph rather than starting an indented
// code block, and its dash counts; "underscore" is on the list.
func TestTheReviewsAPIPage(t *testing.T) {
	doc := strings.Join([]string{
		"Use `a \u2014 b` as the separator.",
		"See [the guide](https://example.com/landscape/enhance).",
		"Environment variables join words with an underscore.",
		"    curl -H 'X: a \u2014 b'",
		"1. Run:",
		"",
		"    ```sh",
		"    echo \u201chi\u201d \u2014 delve",
		"    ```",
		"It is enhanced, fosters, showcases, delves, underscores.",
		"Here &mdash; there &ldquo;q&rdquo; and -- also \u2015 bar \u2012.",
		"This enhancement is fine; github.com/nnaka2992/karukan is fine.",
	}, "\n")
	want(t, File("docs/api.md", doc, today), "3 slop", "4 slop", "11 slop")
}

func TestFencedCodeIsNotProse(t *testing.T) {
	doc := strings.Join([]string{
		"crucial",         // 1
		"```sh",           // 2
		"delve \u2014",    // 3
		"```` not closed", // 4
		"```",             // 5
		"vibrant",         // 6
		"  ~~~~",          // 7
		"delve",           // 8
		"```",             // 9: another character
		"~~~",             // 10: fewer
		"~~~~ x",          // 11: text after it
		"crucial",         // 12
		"   ~~~~",         // 13
		"foster",          // 14
		"```a`b",          // 15: a backtick in a backtick fence's info: no fence
		"pivotal",         // 16
		"~~~a`b",          // 17: a tilde fence may have one
		"delve",           // 18: never closed
	}, "\n")
	want(t, File("README.md", doc, today), "1 slop", "6 slop", "14 slop", "16 slop")
}

func TestListColumns(t *testing.T) {
	// A paragraph at the item's column stays in the item: four columns from
	// the margin is not code there.
	want(t, File("README.md", "- foo\n\n  bar\n\n    crucial", today), "5 slop")
	// A list item four columns past a paragraph continues the paragraph,
	// and starts no list.
	want(t, File("README.md", "text\n    - x\n\n      crucial", today))
}

func TestListItemsAndIndentedCode(t *testing.T) {
	doc := strings.Join([]string{
		"- a",             // 1
		"  - b",           // 2: nested, its text at 4
		"",                // 3
		"        crucial", // 4: code, four past b's text
		"",                // 5
		"      delve",     // 6: b's paragraph, two past
		"- c",             // 7
		"",                // 8
		"  foster",        // 9: c's paragraph
		"",                // 10
		"pivotal",         // 11: out of the list
		"",                // 12
		"    vibrant",     // 13: code
		"",                // 14
		"    showcase",    // 15: still code
		"testament",       // 16
		"    landscape",   // 17: continues the paragraph
		"-     enhance",   // 18: five spaces: no list item
		"",                // 19
		"      crucial",   // 20: code
		"    1. delve",    // 21: no list item at four columns: code? continues the paragraph after code
	}, "\n")
	want(t, File("README.md", doc, today), "6 slop", "9 slop", "11 slop", "16 slop", "17 slop", "18 slop")
}

func TestCodeSpans(t *testing.T) {
	for text, spans := range map[string][]span{
		"":                 nil,
		"a":                nil,
		"`a`":              {{0, 3, 1}},
		"x `a` b":          {{2, 5, 1}},
		"``a`b``":          {{0, 7, 2}},
		"`a` b `c`":        {{0, 3, 1}, {6, 9, 1}},
		"`a ``b`":          {{0, 7, 1}},
		"``a` `b``":        {{0, 9, 2}},
		"`a` `":            {{0, 3, 1}},
		"` `` `":           {{0, 6, 1}},
		"```a``` ``b`` `c": {{0, 7, 3}, {8, 13, 2}},
	} {
		if got := codeSpans(text); !reflect.DeepEqual(got, spans) {
			t.Errorf("codeSpans(%q) = %v, want %v", text, got, spans)
		}
	}
}

func TestRendered(t *testing.T) {
	for md, text := range map[string]string{
		"One read lists [ready tasks](https://github.com/nnaka2992/karukan/blob/main/docs/concepts.md#ready-tasks).": "One read lists ready tasks.",
		"An ![image](a.png \"t\") and [a ref][r] link":                                                               "An image and a ref link",
		"Code `a [b](c) *d*` and ``e`f``":                                                                            "Code a [b](c) *d* and e`f",
		"**Bold**, *em*, ~~gone~~ and _under_ __more__":                                                              "Bold, em, gone and under more",
		"_a_ _b_ _c_ _d_":                                 "a b c d",
		"KARUKAN_TLS_CERT_FILE and snake_case":            "KARUKAN_TLS_CERT_FILE and snake_case",
		"<https://example.com> and <a@b.c>":               "https://example.com and a@b.c",
		"<b>tag</b> &amp; &#169; &#x2014;":                "tag & & &",
		`\*not em\* \[x\] \_a\_ \~~ \<b> \&amp; \\ \# \a`: `*not em* [x] _a_ ~~ <b> &amp; \ # \a`,
	} {
		if got := Rendered(md); got != text {
			t.Errorf("Rendered(%q) = %q, want %q", md, got, text)
		}
	}
}

// features is lines of a README with heading over items.
func featureDoc(heading string, items ...string) []string {
	return append(strings.Split(heading, "\n"), append([]string{""}, items...)...)
}

func TestFeatures(t *testing.T) {
	long := strings.Repeat("a", MaxFeature)
	// The review's input: other headings, a long item split by a blank line
	// and an indented paragraph, a numbered item, and a link.
	for _, heading := range []string{"## features", "### Features", "## Features ##", "##  Features", "## Key Features",
		"Features\n--------", "Features\n===", "# FEATURES", "   ###### Features"} {
		line := strings.Count(heading, "\n") + 3
		want(t, Features("README.md", featureDoc(heading, "- "+long+"x")), strconv.Itoa(line)+" feature-length")
	}
	for _, heading := range []string{"## Featured", "## Other", "Features", "#Features", "- Features\n---"} {
		want(t, Features("README.md", featureDoc(heading, "- "+long+"x")))
	}
	split := featureDoc("## Features", "- One read lists the tasks.", "", "  "+long, "", "1. "+long+"x", "2) "+long)
	found := Features("README.md", split)
	want(t, found, "3 feature-length", "7 feature-length")
	if found[0].Problem != "a feature of 126 characters" || found[0].Fix != "say it in at most 100 characters, on one line" {
		t.Fatalf("finding = %+v", found[0])
	}
	link := "- One read lists [ready tasks](https://github.com/nnaka2992/karukan/blob/main/docs/concepts.md#ready-tasks)."
	want(t, Features("README.md", featureDoc("## Features", link)))
	want(t, Features("README.md", featureDoc("## Features", "- "+long)))
	want(t, Features("README.md", featureDoc("## Features", "+ "+strings.Repeat("見", MaxFeature+1))), "3 feature-length")
}

func TestFeatureItems(t *testing.T) {
	long := strings.Repeat("a", MaxFeature)
	doc := []string{
		"# karukan",           // 1
		"- " + long + "b",     // 2: not in Features
		"## Features",         // 3
		"",                    // 4
		"Some intro, " + long, // 5
		"- " + long,           // 6
		"- " + long[1:],       // 7
		"b",                   // 8: a lazy line, 101 with the space
		"* " + long[2:],       // 9
		"  - nested",          // 10: 98 + 7
		"",                    // 11
		"more",                // 12: after a blank line, out of the item
		"",                    // 13
		"- " + long,           // 14
		"   ```",              // 15
		"   " + long,          // 16: code
		"   ```",              // 17
		"### Limits",          // 18: still in Features
		"- " + long + "c",     // 19
		"## Other",            // 20: out
		"- " + long + "d",     // 21
		"## Features",         // 22
		"- " + long,           // 23
		"## Features",         // 24: a heading ends the item
		"more",                // 25
	}
	want(t, Features("README.md", doc), "7 feature-length", "9 feature-length", "19 feature-length")
	want(t, File("docs/a.md", strings.Join(doc, "\n"), today), "7 feature-length", "9 feature-length", "19 feature-length")
	want(t, Features("README.md", []string{"## Features", "- " + long, "x"}), "2 feature-length")
}
