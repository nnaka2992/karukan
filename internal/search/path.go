package search

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// A field is named by its dot path from the document's root: title,
// checks.state. A segment that holds any of . [ ] " is a JSON string in
// brackets: a["b.c"].d. An array on the path is crossed, each element's
// member read. A plain segment of digits (0, or 1 to 9 digits without a
// leading zero) also names an array's position, as in MongoDB:
// checks.1.state reads element 1's state, and a member "1"'s.
//
// A path is read with PostgreSQL's jsonpath in lax mode, which crosses
// arrays. Lax mode also takes a value that is not an array as an array of
// itself, so checks.0.state reads the state of checks when checks is an
// object.

// The limits of a path.
const (
	maxSegments  = 32
	maxPositions = 4
)

// segment is a step of a path: a member's name, which may also be a
// position.
type segment struct {
	name     string
	position bool
}

type path []segment

var (
	errField = errors.New(`a field is a dot path, such as title or checks.state, with a segment that holds . [ ] or " written as a JSON string in brackets: a["b.c"]`)
	errLong  = fmt.Errorf("a field has at most %d segments, %d of them positions", maxSegments, maxPositions)
	position = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})$`)
)

// parsePath reads a field's path. It stops at the first segment past a
// limit, so a long field costs no more than a field at the limits.
func parsePath(s string) (path, error) {
	var p path
	positions := 0
	for i := 0; i < len(s) || len(p) == 0; {
		if len(p) == maxSegments {
			return nil, errLong
		}
		seg, next, err := segmentAt(s, i, len(p) == 0)
		if err != nil {
			return nil, err
		}
		if seg.position {
			positions++
		}
		if positions > maxPositions {
			return nil, errLong
		}
		p = append(p, seg)
		i = next
	}
	return p, nil
}

// segmentAt reads the segment at s[i:], and where the next one begins: a
// JSON string in brackets, or a plain name after a dot (none at the start).
func segmentAt(s string, i int, first bool) (segment, int, error) {
	if strings.HasPrefix(s[i:], "[") {
		return bracketed(s, i)
	}
	if !first {
		if s[i] != '.' {
			return segment{}, 0, errField
		}
		i++
	}
	end := len(s)
	if j := strings.IndexAny(s[i:], `.[]"`); j >= 0 {
		end = i + j
	}
	name := s[i:end]
	if name == "" {
		return segment{}, 0, errField
	}
	return segment{name: name, position: position.MatchString(name)}, end, nil
}

// bracketed reads ["..."] at s[i:].
func bracketed(s string, i int) (segment, int, error) {
	if !strings.HasPrefix(s[i:], `["`) {
		return segment{}, 0, errField
	}
	end := i + 2
	for end < len(s) && s[end] != '"' {
		if s[end] == '\\' {
			end++
		}
		end++
	}
	var name string
	if end >= len(s) || json.Unmarshal([]byte(s[i+1:end+1]), &name) != nil || !strings.HasPrefix(s[end+1:], "]") {
		return segment{}, 0, errField
	}
	if strings.ContainsRune(name, 0) {
		return segment{}, 0, errors.New("a field's name holds no U+0000")
	}
	return segment{name: name}, end + 2, nil
}

// jsonpaths are the jsonpaths that read p: one, or two for each segment
// that is also a position. elements reads an array's elements in place of
// the array, and a value that is not an array as itself.
func (p path) jsonpaths(elements bool) []string {
	paths := []string{"lax $"}
	for _, seg := range p {
		next := make([]string, 0, 2*len(paths))
		for _, prefix := range paths {
			next = append(next, prefix+"."+quote(seg.name))
			if seg.position {
				next = append(next, prefix+"["+seg.name+"]")
			}
		}
		paths = next
	}
	if elements {
		for i := range paths {
			paths[i] += "[*]"
		}
	}
	return paths
}

// quote is name as a jsonpath string.
func quote(name string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range name {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
