// Package reload keeps a value read from files up to date without a
// restart. At most once every Every, it reads the files again, and parses
// them when their contents changed. While the changed files cannot be read
// or parsed, it keeps the last value. The TLS files use it (internal/certs).
package reload

import (
	"crypto/sha256"
	"encoding/binary"
	"os"
	"sync"
	"time"
)

// Every is the shortest time between two reads of the files. It bounds the
// work that clients can cause by connecting, and how long a change takes to
// apply.
const Every = time.Second

// Files is a value read from files.
type Files[T any] struct {
	paths  []string
	parse  func(contents [][]byte) (T, error)
	failed func(error)
	now    func() time.Time

	mu sync.Mutex
	// checked is when the files were last read.
	checked time.Time
	// digest is the digest of the contents last read, parsed or not, or
	// zero after a failure to read.
	digest [sha256.Size]byte
	value  T
	// lastErr is the last failure reported, so that one is reported once.
	lastErr string
}

// New reads paths and parses their contents, in their order, with parse.
// It fails when it cannot. Later failures to read the files again go to
// failed.
func New[T any](parse func(contents [][]byte) (T, error), failed func(error), paths ...string) (*Files[T], error) {
	return newFiles(time.Now, parse, failed, paths...)
}

// newFiles is New with the clock now.
func newFiles[T any](now func() time.Time, parse func(contents [][]byte) (T, error), failed func(error), paths ...string) (*Files[T], error) {
	f := &Files[T]{paths: paths, parse: parse, failed: failed, now: now}
	contents, err := f.read()
	if err != nil {
		return nil, err
	}
	value, err := parse(contents)
	if err != nil {
		return nil, err
	}
	f.checked, f.digest, f.value = now(), digest(contents), value
	return f, nil
}

// Value is the files' value. When Every has passed since the files were
// last read, it reads them again, and parses them when their contents
// differ from the contents read last. When the files cannot be read or
// parsed, Value is the last value parsed, and failed hears why, once until
// the failure changes.
func (f *Files[T]) Value() T {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	if now.Sub(f.checked) < Every {
		return f.value
	}
	f.checked = now
	if err := f.reread(); err != nil && err.Error() != f.lastErr {
		f.lastErr = err.Error()
		f.failed(err)
	}
	return f.value
}

// reread reads the files, and parses them when their digest changed. Files
// that fail to parse keep their digest, so they are parsed again only once
// they change.
func (f *Files[T]) reread() error {
	contents, err := f.read()
	if err != nil {
		f.digest = [sha256.Size]byte{}
		return err
	}
	sum := digest(contents)
	if sum == f.digest {
		return nil
	}
	f.digest = sum
	value, err := f.parse(contents)
	if err != nil {
		return err
	}
	f.value, f.lastErr = value, ""
	return nil
}

// read is the contents of the files, in their order.
func (f *Files[T]) read() ([][]byte, error) {
	contents := make([][]byte, len(f.paths))
	for i, path := range f.paths {
		content, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		contents[i] = content
	}
	return contents, nil
}

// digest is the SHA-256 of the contents, each after its length, so that
// moving bytes from one file to the next changes it.
func digest(contents [][]byte) [sha256.Size]byte {
	h := sha256.New()
	for _, c := range contents {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(c))))
		h.Write(c)
	}
	return [sha256.Size]byte(h.Sum(nil))
}
