package mutation

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
)

// Run is how gremlins is run: the command, the module's root it runs in, its
// environment (Env), how many mutants it tests at once (Workers), and where
// its output goes.
type Run struct {
	Gremlins       string
	Dir            string
	Env            []string
	Workers        int
	Stdout, Stderr io.Writer
}

// Mutate runs gremlins on packages, with every other one of the module's
// sources excluded, and judges its report. gremlins' exit status does not say
// whether a mutant lived, so its report is read. An error when gremlins
// fails or does not run, when its report cannot be read, or when a position
// cannot be placed.
func Mutate(r Run, sources, packages []string) (Verdict, error) {
	dir, err := os.MkdirTemp("", "karukan-mutation-")
	if err != nil {
		return Verdict{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	output := filepath.Join(dir, "report.json")
	var printed bytes.Buffer
	cmd := exec.Command(r.Gremlins, Args(Excludes(sources, packages), output, r.Workers)...)
	cmd.Dir, cmd.Env = r.Dir, r.Env
	cmd.Stdout, cmd.Stderr = io.MultiWriter(r.Stdout, &printed), r.Stderr
	// A gremlins that failed (or was killed) may have written no report.
	if err := cmd.Run(); err != nil {
		return Verdict{}, fmt.Errorf("gremlins: %w", err)
	}
	mutants, err := ReadReport(os.ReadFile, output, printed.String())
	if err != nil {
		return Verdict{}, err
	}
	module := os.DirFS(r.Dir)
	consts, err := Consts(func(name string) ([]byte, error) { return fs.ReadFile(module, name) }, ConstCandidates(mutants))
	if err != nil {
		return Verdict{}, err
	}
	return Judge(mutants, consts), nil
}
