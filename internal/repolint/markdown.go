package repolint

import (
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

// IsDoc reports whether p is documentation, which the slop and feature-length
// rules and the line budget cover: a Markdown file anywhere, .md or
// .markdown in any case.
func IsDoc(p string) bool {
	ext := strings.ToLower(path.Ext(p))
	return ext == ".md" || ext == ".markdown"
}

// Lines is the number of lines in text, a last line without a newline
// included.
func Lines(text string) int {
	n := strings.Count(text, "\n")
	if text != "" && !strings.HasSuffix(text, "\n") {
		n++
	}
	return n
}

// indent is the column a line's text starts at, a tab taking it to the next
// multiple of 4.
func indent(line string) int {
	col := 0
	for _, r := range line {
		switch r {
		case '\t':
			col += 4 - col%4
		case ' ':
			col++
		default:
			return col
		}
	}
	return col
}

// fence opens or closes a fenced code block, its indentation cut: three or
// more backticks or tildes, and what follows them.
var fence = regexp.MustCompile("^(`{3,}|~{3,})(.*)$")

// listItem starts a list item, its indentation cut: its marker, the spaces
// after it, and its text.
var listItem = regexp.MustCompile(`^([-*+]|\d{1,9}[.)])( {1,4})(\S.*)$`)

// block follows which lines of a Markdown document are code.
type block struct {
	fence    string // the marker of the open fenced block, or ""
	list     int    // the column the text of the list item the lines are in starts at
	blank    bool   // the line before is blank, or the document starts
	indented bool   // the line before is in an indented code block
}

// code reports whether line is code: in a fenced block, fences included,
// at any indentation so that one in a list item counts; or in an indented
// code block, four columns past the list item's text.
func (b *block) code(line string) bool {
	if b.fence != "" {
		if closes(b.fence, line) {
			b.fence = ""
		}
		return true
	}
	if strings.TrimSpace(line) == "" {
		b.blank = true
		return false
	}
	col, after := indent(line), b.blank
	if after && col < b.list {
		b.list = 0
	}
	b.blank = false
	b.indented = col-b.list >= 4 && (after || b.indented)
	return b.indented || b.opens(strings.TrimLeft(line, " \t"), col)
}

// opens reports whether text, at col, opens a fenced block, and follows the
// list item it starts.
func (b *block) opens(text string, col int) bool {
	if m := fence.FindStringSubmatch(text); m != nil && (m[1][0] == '~' || !strings.Contains(m[2], "`")) {
		b.fence = m[1]
		return true
	}
	if m := listItem.FindStringSubmatch(text); m != nil && col-b.list < 4 {
		b.list = col + len(m[1]) + len(m[2])
	}
	return false
}

// closes reports whether line closes the block open opened: the same
// character, at least as many, and nothing after them.
func closes(open, line string) bool {
	m := fence.FindStringSubmatch(strings.TrimLeft(line, " \t"))
	return m != nil && m[1][0] == open[0] && len(m[1]) >= len(open) && strings.TrimSpace(m[2]) == ""
}

// prose is lines with the lines of code blocks emptied.
func prose(lines []string) []string {
	out := make([]string, len(lines))
	b := block{blank: true}
	for i, line := range lines {
		if !b.code(line) {
			out[i] = line
		}
	}
	return out
}

// Inline Markdown: links and images with their text, link targets,
// autolinks, URLs, link reference definitions, tags, entities, emphasis
// marks, emphasis with underscores, and backslash escapes.
var (
	link       = regexp.MustCompile(`!?\[([^\]]*)\](?:\([^)]*\)|\[[^\]]*\])`)
	target     = regexp.MustCompile(`\]\([^)]*\)`)
	autolink   = regexp.MustCompile(`<([a-zA-Z][a-zA-Z0-9+.-]*:[^<>\s]*|[^<>\s@]+@[^<>\s]+)>`)
	url        = regexp.MustCompile(`(?i)\b(?:https?|ftp)://[^\s<>()]+|\bwww\.[^\s<>()]+`)
	definition = regexp.MustCompile(`^ {0,3}\[[^\]]+\]:.*$`)
	tag        = regexp.MustCompile(`</?[a-zA-Z][^<>]*>`)
	entity     = regexp.MustCompile(`&(?:[a-zA-Z][a-zA-Z0-9]*|#[0-9]+|#[xX][0-9a-fA-F]+);`)
	emphasis   = regexp.MustCompile(`\*+|~~`)
	underscore = regexp.MustCompile(`(^|\W)__?([^_]+)__?(\W|$)`)
	escape     = regexp.MustCompile("\\\\([!-/:-@\\[-`{-~])")
)

// The escapes of the characters the other inline patterns read, as private
// characters while they run, and back.
var (
	escaped   = strings.NewReplacer(`\*`, "\ue001", `\_`, "\ue002", `\~`, "\ue003", `\[`, "\ue004", `\]`, "\ue005", `\<`, "\ue006", `\&`, "\ue007", `\\`, "\ue008")
	unescaped = strings.NewReplacer("\ue001", "*", "\ue002", "_", "\ue003", "~", "\ue004", "[", "\ue005", "]", "\ue006", "<", "\ue007", "&", "\ue008", `\`)
)

// span is a code span: where it starts and ends in a text, and its
// backticks on each side.
type span struct{ start, end, ticks int }

// backticks is a run of backticks.
var backticks = regexp.MustCompile("`+")

// codeSpans is the code spans of text: a run of backticks to the next run
// of as many.
func codeSpans(text string) []span {
	runs := backticks.FindAllStringIndex(text, -1)
	var spans []span
	next := 0
	for j, r := range runs {
		if j < next {
			continue
		}
		if k, ok := closing(runs, j); ok {
			spans = append(spans, span{r[0], runs[k][1], r[1] - r[0]})
			next = k + 1
		}
	}
	return spans
}

// closing is the first run after runs[j] as long as it, and whether there
// is one.
func closing(runs [][]int, j int) (int, bool) {
	n := runs[j][1] - runs[j][0]
	for k, r := range runs[j+1:] {
		if r[1]-r[0] == n {
			return j + 1 + k, true
		}
	}
	return 0, false
}

// words is a line of prose without what the slop rule leaves alone: code
// spans, link targets, autolinks, URLs and link reference definitions.
func words(line string) string {
	var b strings.Builder
	last := 0
	for _, s := range codeSpans(line) {
		b.WriteString(line[last:s.start] + " ")
		last = s.end
	}
	line = b.String() + line[last:]
	line = definition.ReplaceAllString(line, " ")
	line = target.ReplaceAllString(line, "]")
	line = autolink.ReplaceAllString(line, " ")
	return url.ReplaceAllString(line, " ")
}

// slopWord is a word that marks generated prose, as a whole word in any case.
var slopWord = regexp.MustCompile(`(?i)\b(additionally|crucial|delve|enhance|foster|landscape|pivotal|showcase|testament|underscore|vibrant)\b`)

// dash is a dash of the slop rule: figure, en and em dashes, the horizontal
// bar, and their entities; curly is a curly quote or its entity.
var (
	dash  = regexp.MustCompile(`[\x{2012}-\x{2015}]|&(?:ndash|mdash);`)
	curly = regexp.MustCompile(`[\x{2018}\x{2019}\x{201c}\x{201d}]|&(?:lsquo|rsquo|ldquo|rdquo);`)
)

func slop(line string) (string, string) {
	line = words(line)
	if m := dash.FindString(line); m != "" {
		return "a dash (" + named(m) + ")", "use a comma, a colon, parentheses or a period"
	}
	if m := curly.FindString(line); m != "" {
		return "a curly quote (" + named(m) + ")", "use a straight quote: ' or \""
	}
	if w := slopWord.FindString(line); w != "" {
		return fmt.Sprintf("the word %q", w), "say it plainly, or cut it"
	}
	return "", ""
}

// named is a character as U+XXXX, or an entity as it is.
func named(m string) string {
	if strings.HasPrefix(m, "&") {
		return m
	}
	r, _ := utf8.DecodeRuneInString(m)
	return fmt.Sprintf("%U", r)
}

// Rendered is a list item's Markdown as it reads once rendered: links and
// images as their text, code without its backticks, autolinks as their
// address, no tags, emphasis marks or escapes, an entity as one character.
func Rendered(text string) string {
	var b strings.Builder
	last := 0
	for _, s := range codeSpans(text) {
		b.WriteString(inline(text[last:s.start]))
		b.WriteString(text[s.start+s.ticks : s.end-s.ticks])
		last = s.end
	}
	b.WriteString(inline(text[last:]))
	return b.String()
}

// inline renders text that has no code span.
func inline(text string) string {
	text = escaped.Replace(text)
	text = link.ReplaceAllString(text, "$1")
	text = autolink.ReplaceAllString(text, "$1")
	text = tag.ReplaceAllString(text, "")
	text = entity.ReplaceAllString(text, "&")
	text = emphasis.ReplaceAllString(text, "")
	// A match takes the character after it, so the next emphasis waits for
	// a second pass.
	text = underscore.ReplaceAllString(underscore.ReplaceAllString(text, "$1$2$3"), "$1$2$3")
	return unescaped.Replace(escape.ReplaceAllString(text, "$1"))
}

// MaxFeature is the most characters a feature may have.
const MaxFeature = 100

// Features returns a finding for each list item of a Features section (a
// heading of any level and either style whose text has the word, in any
// case) with more than MaxFeature characters once rendered. An item takes
// its lines up to the next item or heading, and its indented paragraphs.
func Features(p string, lines []string) []Finding {
	var found []Finding
	for _, b := range features(prose(lines)) {
		if n := utf8.RuneCountInString(Rendered(b.text)); n > MaxFeature {
			found = append(found, Finding{p, b.line, FeatureLength,
				fmt.Sprintf("a feature of %d characters", n),
				fmt.Sprintf("say it in at most %d characters, on one line", MaxFeature)})
		}
	}
	return found
}

// featuresTitle is the text of a Features section's heading.
var featuresTitle = regexp.MustCompile(`(?i)\bfeatures\b`)

// atx is an ATX heading: its #s, and its text without the closing #s.
var atx = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]+(.*?))??(?:[ \t]+#+)?[ \t]*$`)

// underline is the line under a setext heading.
var underline = regexp.MustCompile(`^ {0,3}(=+|-+)[ \t]*$`)

// underlined is the level a heading has in the line under it.
const underlined = -1

// headings is each line's heading level, 0 for none and underlined for a
// setext heading's underline, and its text.
func headings(lines []string) ([]int, []string) {
	levels, titles := make([]int, len(lines)), make([]string, len(lines))
	for i, line := range lines {
		if m := atx.FindStringSubmatch(line); m != nil {
			levels[i], titles[i] = len(m[1]), m[2]
		} else if levels[i] == 0 && i+1 < len(lines) && setext(line, lines[i+1]) {
			levels[i], titles[i], levels[i+1] = 1, strings.TrimSpace(line), underlined
			if strings.Contains(lines[i+1], "-") {
				levels[i] = 2
			}
		}
	}
	return levels, titles
}

// setext reports whether line is a setext heading's text, with next under it.
func setext(line, next string) bool {
	text := strings.TrimLeft(line, " \t")
	return text != "" && listItem.FindString(text) == "" && underline.MatchString(next)
}

// none is the bullet a line continues when it continues none.
const none = -1

// bullet is an item of a list: its first line and its text, its marker cut
// and its lines joined.
type bullet struct {
	line int
	text string
}

// section follows the list items of the Features sections.
type section struct {
	level   int // the Features heading's level, or 0 outside its section
	bullets []bullet
	current int  // the bullet the next line may continue, or none
	col     int  // the column its text starts at
	blank   bool // the line before is blank
}

// features is the list items of the Features sections of lines.
func features(lines []string) []bullet {
	levels, titles := headings(lines)
	s := section{current: none}
	for i, line := range lines {
		s.line(i, line, levels[i], titles[i])
	}
	return s.bullets
}

// line follows the i-th line, which is a heading of level with title when
// level is not 0.
func (s *section) line(i int, line string, level int, title string) {
	if level != 0 {
		s.heading(level, title)
		return
	}
	if s.level == 0 {
		return
	}
	if strings.TrimSpace(line) == "" {
		s.blank = true
		return
	}
	s.item(i, line)
}

// heading ends the item, and enters or leaves a Features section.
func (s *section) heading(level int, title string) {
	s.current = none
	if level == underlined || s.level != 0 && level > s.level {
		return
	}
	s.level = 0
	if featuresTitle.MatchString(title) {
		s.level = level
	}
}

// item follows the i-th line, which is not blank: a new item, a line of the
// current one, or text of none.
func (s *section) item(i int, line string) {
	col, after := indent(line), s.blank
	s.blank = false
	text := strings.TrimLeft(line, " \t")
	m := listItem.FindStringSubmatch(text)
	if m != nil && (s.current == none || col < s.col) {
		s.bullets = append(s.bullets, bullet{i + 1, m[3]})
		s.current, s.col = len(s.bullets)-1, col+len(m[1])+len(m[2])
		return
	}
	if s.current == none || after && col < s.col {
		s.current = none
		return
	}
	if m != nil {
		text = m[3]
	}
	s.bullets[s.current].text += " " + strings.TrimSpace(text)
}
