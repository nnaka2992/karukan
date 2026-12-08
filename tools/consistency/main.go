// Command consistency checks that the tools' versions agree everywhere they
// are named (internal/consistency). Run from the repository's root; it fails
// with one line per disagreement.
package main

import (
	"fmt"
	"os"

	"github.com/nnaka2992/karukan/internal/consistency"
)

func main() {
	read := func(path string) string {
		text, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return string(text)
	}
	lines := consistency.Check(consistency.Files{
		Mise:       read("mise.toml"),
		Workflow:   read(".github/workflows/ci.yml"),
		Dockerfile: read("Dockerfile"),
		GoMod:      read("go.mod"),
		TestDB:     read("ci/postgres/Dockerfile"),
		Readme:     read("README.md"),
	})
	for _, line := range lines {
		fmt.Fprintln(os.Stderr, line)
	}
	if len(lines) > 0 {
		os.Exit(1)
	}
}
