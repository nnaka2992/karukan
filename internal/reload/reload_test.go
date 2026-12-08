package reload

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// files are files in a new directory, a clock, and what the tests saw: the
// failures reported and the number of parses.
type files struct {
	dir    string
	at     time.Time
	failed []string
	parsed int
}

func newTestFiles(t *testing.T) *files {
	return &files{dir: t.TempDir(), at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (f *files) path(name string) string { return filepath.Join(f.dir, name) }

func (f *files) now() time.Time { return f.at }

// tick moves the clock on by Every, so the next Value reads the files.
func (f *files) tick() { f.at = f.at.Add(Every) }

// write writes name and sets its modification time to at.
func (f *files) write(t *testing.T, name, content string, at time.Time) {
	t.Helper()
	if err := os.WriteFile(f.path(name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(f.path(name), at, at); err != nil {
		t.Fatal(err)
	}
}

func (f *files) report(err error) { f.failed = append(f.failed, err.Error()) }

// joined parses files by joining them. A file "bad" does not parse.
func (f *files) joined(contents [][]byte) (string, error) {
	f.parsed++
	var parts []string
	for _, c := range contents {
		if string(c) == "bad" {
			return "", errors.New("bad content")
		}
		parts = append(parts, string(c))
	}
	return strings.Join(parts, "+"), nil
}

// open is Files of the names, on the clock of f.
func (f *files) open(t *testing.T, names ...string) *Files[string] {
	t.Helper()
	paths := make([]string, len(names))
	for i, name := range names {
		paths[i] = f.path(name)
	}
	v, err := newFiles(f.now, f.joined, f.report, paths...)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func TestNewReadsEveryFileInOrder(t *testing.T) {
	f := newTestFiles(t)
	f.write(t, "a", "1", t0)
	f.write(t, "b", "2", t0)
	v, err := New(f.joined, f.report, f.path("a"), f.path("b"))
	if err != nil || v.Value() != "1+2" {
		t.Fatalf("New = %v, %v", v, err)
	}
}

func TestNewFailsWhenItCannotReadOrParse(t *testing.T) {
	f := newTestFiles(t)
	f.write(t, "bad", "bad", t0)
	for _, paths := range [][]string{{f.path("missing")}, {f.path("bad")}} {
		if v, err := New(f.joined, f.report, paths...); err == nil || v != nil {
			t.Errorf("New(%v) = %v, %v", paths, v, err)
		}
	}
	if len(f.failed) != 0 {
		t.Fatalf("reported %q", f.failed)
	}
}

// Files whose contents changed are parsed again, even when their size and
// modification time stayed. Files whose contents stayed are not.
func TestValueParsesChangedContents(t *testing.T) {
	f := newTestFiles(t)
	f.write(t, "a", "1", t0)
	f.write(t, "b", "2", t0)
	v := f.open(t, "a", "b")
	steps := []struct {
		name   string
		do     func()
		want   string
		parsed int
	}{
		{"nothing changed", func() {}, "1+2", 1},
		{"the same contents written again", func() { f.write(t, "b", "2", t0.Add(time.Second)) }, "1+2", 1},
		{"the same size and time, other contents", func() { f.write(t, "b", "3", t0.Add(time.Second)) }, "1+3", 2},
		{"another size", func() { f.write(t, "b", "33", t0) }, "1+33", 3},
		{"a byte moved to the next file", func() {
			f.write(t, "a", "13", t0)
			f.write(t, "b", "3", t0)
		}, "13+3", 4},
		{"another file renamed over it", func() {
			f.write(t, "c", "66", t0)
			if err := os.Rename(f.path("c"), f.path("b")); err != nil {
				t.Fatal(err)
			}
		}, "13+66", 5},
	}
	for _, s := range steps {
		s.do()
		f.tick()
		if got := v.Value(); got != s.want || f.parsed != s.parsed {
			t.Fatalf("%s: Value = %q after %d parses, want %q after %d", s.name, got, f.parsed, s.want, s.parsed)
		}
	}
	if len(f.failed) != 0 {
		t.Fatalf("reported %q", f.failed)
	}
}

// The files are read at most once every Every, however often Value is
// called.
func TestValueReadsTheFilesAtMostOnceEvery(t *testing.T) {
	f := newTestFiles(t)
	f.write(t, "a", "1", t0)
	v := f.open(t, "a")
	f.write(t, "a", "2", t0)
	f.at = f.at.Add(Every - time.Nanosecond)
	if got := v.Value(); got != "1" {
		t.Fatalf("before Every: Value = %q", got)
	}
	f.at = f.at.Add(time.Nanosecond)
	if got := v.Value(); got != "2" {
		t.Fatalf("at Every: Value = %q", got)
	}
	f.write(t, "a", "bad", t0)
	f.tick()
	for range 3 {
		if got := v.Value(); got != "2" || f.parsed != 3 || len(f.failed) != 1 {
			t.Fatalf("Value = %q after %d parses, reported %q", got, f.parsed, f.failed)
		}
	}
	f.tick()
	if got := v.Value(); got != "2" || f.parsed != 3 || len(f.failed) != 1 {
		t.Fatalf("the same bad file: Value = %q after %d parses, reported %q", got, f.parsed, f.failed)
	}
}

// While the changed files cannot be read or parsed, the last value stays,
// and each failure is reported once.
func TestValueKeepsTheLastValueWhileTheFilesFail(t *testing.T) {
	f := newTestFiles(t)
	f.write(t, "a", "1", t0)
	v := f.open(t, "a")
	f.write(t, "a", "bad", t0)
	want(t, f, v, "1", 3)
	if err := os.Remove(f.path("a")); err != nil {
		t.Fatal(err)
	}
	want(t, f, v, "1", 2)
	if len(f.failed) != 2 || f.failed[0] != "bad content" || !strings.Contains(f.failed[1], "no such file") {
		t.Fatalf("reported %q", f.failed)
	}
	f.write(t, "a", "2", t0)
	want(t, f, v, "2", 1)
	// After a success, the same failure is reported again.
	f.write(t, "a", "bad", t0)
	want(t, f, v, "2", 1)
	if len(f.failed) != 3 || f.failed[2] != "bad content" {
		t.Fatalf("reported %q", f.failed)
	}
}

// A file that is missing and comes back as it was is a success, so the
// next time it goes missing is reported again.
func TestValueReportsAFileMissingAgain(t *testing.T) {
	f := newTestFiles(t)
	f.write(t, "a", "1", t0)
	v := f.open(t, "a")
	for range 2 {
		if err := os.Remove(f.path("a")); err != nil {
			t.Fatal(err)
		}
		want(t, f, v, "1", 1)
		f.write(t, "a", "1", t0)
		want(t, f, v, "1", 1)
	}
	if len(f.failed) != 2 {
		t.Fatalf("reported %q", f.failed)
	}
}

// want fails t unless the value is value, each of times it is asked for,
// a tick apart.
func want(t *testing.T, f *files, v *Files[string], value string, times int) {
	t.Helper()
	for range times {
		f.tick()
		if got := v.Value(); got != value {
			t.Fatalf("Value = %q, want %q", got, value)
		}
	}
}

// A path that cannot be read, such as a directory, is a failure too.
func TestValueReportsAFileItCannotRead(t *testing.T) {
	f := newTestFiles(t)
	f.write(t, "a", "1", t0)
	v := f.open(t, "a")
	if err := os.Remove(f.path("a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.path("a"), 0o700); err != nil {
		t.Fatal(err)
	}
	want(t, f, v, "1", 1)
	if len(f.failed) != 1 || !strings.Contains(f.failed[0], "is a directory") {
		t.Fatalf("reported %q", f.failed)
	}
}
