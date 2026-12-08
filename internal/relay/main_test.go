package relay

import (
	"flag"
	"os"
	"testing"

	"github.com/nnaka2992/karukan/internal/dbtest"
)

// TestMain fixes rapid's seed, so the properties check the same cases on
// every run (CI must not flake); -rapid.seed or RAPID_SEED picks another.
// It also bounds how many tests run at once (dbtest.Parallel), since they
// share the server with the other packages' tests.
func TestMain(m *testing.M) {
	flag.Parse()
	if os.Getenv("RAPID_SEED") == "" && flag.Lookup("rapid.seed").Value.String() == "0" {
		_ = flag.Set("rapid.seed", "1")
	}
	dbtest.LimitParallel(flag.CommandLine)
	os.Exit(m.Run())
}
