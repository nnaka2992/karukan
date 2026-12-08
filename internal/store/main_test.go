package store

import (
	"flag"
	"os"
	"testing"

	"github.com/nnaka2992/karukan/internal/dbtest"
)

// TestMain bounds how many tests run at once (dbtest.Parallel), since they
// share the server with the other packages' tests.
func TestMain(m *testing.M) {
	flag.Parse()
	dbtest.LimitParallel(flag.CommandLine)
	os.Exit(m.Run())
}
