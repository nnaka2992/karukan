package mutation

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
)

// Consts are those of positions (file:line:column, the file relative to the
// module's root) that lie inside a const declaration, at a package's level or
// in a function; read reads a file of the module. Go's coverage has no block
// for a constant, so gremlins reports every mutant there NOT COVERED and no
// test can run it. An error when a position is malformed or names a place its
// file does not have, or when a file cannot be read or parsed.
func Consts(read func(string) ([]byte, error), positions []string) (map[string]bool, error) {
	files := map[string]*source{}
	consts := map[string]bool{}
	for _, p := range positions {
		in, err := inConst(read, files, p)
		if err != nil {
			return nil, err
		}
		if in {
			consts[p] = true
		}
	}
	return consts, nil
}

// inConst reports whether the position p lies inside a const declaration;
// files keeps each file parsed once.
func inConst(read func(string) ([]byte, error), files map[string]*source, p string) (bool, error) {
	name, line, column, err := parsePosition(p)
	if err != nil {
		return false, err
	}
	f, ok := files[name]
	if !ok {
		data, err := read(name)
		if err != nil {
			return false, err
		}
		if f, err = parseSource(data); err != nil {
			return false, fmt.Errorf("%s: %w", name, err)
		}
		files[name] = f
	}
	in, err := f.inConst(line, column)
	if err != nil {
		return false, fmt.Errorf("%s: %w", p, err)
	}
	return in, nil
}

// parsePosition reads a position written file:line:column.
func parsePosition(p string) (string, int, int, error) {
	head, column, err := lastNumber(p)
	if err != nil {
		return "", 0, 0, fmt.Errorf("position %q: %w", p, err)
	}
	file, line, err := lastNumber(head)
	if err != nil || file == "" {
		return "", 0, 0, fmt.Errorf("position %q: not file:line:column", p)
	}
	return file, line, column, nil
}

// lastNumber splits s at its last colon: what is before it, and the number
// after it, which must be 1 or more.
func lastNumber(s string) (string, int, error) {
	i := strings.LastIndex(s, ":")
	if i < 0 {
		return "", 0, errors.New("not file:line:column")
	}
	n, err := strconv.Atoi(s[i+1:])
	if err != nil || n < 1 {
		return "", 0, fmt.Errorf("%q is not a line or column", s[i+1:])
	}
	return s[:i], n, nil
}

// source is one parsed Go file and its const declarations.
type source struct {
	file   *token.File
	consts []ast.Node
}

// parseSource parses a Go file.
func parseSource(data []byte) (*source, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", data, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var consts []ast.Node
	ast.Inspect(f, func(n ast.Node) bool {
		if d, ok := n.(*ast.GenDecl); ok && d.Tok == token.CONST {
			consts = append(consts, d)
		}
		return true
	})
	return &source{fset.File(f.Pos()), consts}, nil
}

// inConst reports whether the place at line and column (both from 1, the
// column in bytes, as gremlins reports them) lies inside a const declaration;
// an error when the file has no such place.
func (s *source) inConst(line, column int) (bool, error) {
	pos, err := s.pos(line, column)
	if err != nil {
		return false, err
	}
	for _, d := range s.consts {
		if d.Pos() <= pos && pos < d.End() {
			return true, nil
		}
	}
	return false, nil
}

// pos is the place at line and column: a column runs to the line's end, its
// newline included.
func (s *source) pos(line, column int) (token.Pos, error) {
	if line < 1 || line > s.file.LineCount() || column < 1 {
		return token.NoPos, fmt.Errorf("no line %d, column %d", line, column)
	}
	start := s.file.Offset(s.file.LineStart(line))
	end := s.file.Size()
	if line < s.file.LineCount() {
		end = s.file.Offset(s.file.LineStart(line + 1))
	}
	if start+column > end {
		return token.NoPos, fmt.Errorf("line %d has no column %d", line, column)
	}
	return s.file.Pos(start + column - 1), nil
}
