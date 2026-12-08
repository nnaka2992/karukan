package dbtest

import (
	"flag"
	"os"
	"testing"
)

// TestMain bounds how many tests run at once (Parallel), since they share
// the server with the other packages' tests, as every package that uses New
// does.
func TestMain(m *testing.M) {
	flag.Parse()
	LimitParallel(flag.CommandLine)
	os.Exit(m.Run())
}
