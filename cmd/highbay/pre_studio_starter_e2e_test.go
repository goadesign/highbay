//go:build e2e

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/testmodule"
)

// initPreStudioStarter creates the published single-service layout for tests
// that exercise existing repositories. The installed starter is now Studio,
// so it cannot produce the older Go workspace and builder paths. The fixture
// runs the released initializer once per test journey, with scratch outside
// the project and the job's compiler cache.
func initPreStudioStarter(t *testing.T, dir string, example bool) string {
	t.Helper()
	fixture := t.TempDir()
	module := "module github.com/goadesign/highbay/starterfixture\n\ngo 1.26\n\nrequire github.com/goadesign/highbay " +
		testmodule.PublishedHighbayVersion + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(fixture, "go.mod"), []byte(module), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(fixture, "main.go"), []byte(preStudioStarterProgram), 0o600))
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	cache := testmodule.CompilerCache(t)
	cmd := exec.CommandContext(ctx, "go", "run", "-mod=mod", ".", dir, t.TempDir(),
		cache, testmodule.PublishedHighbayVersion, strconv.FormatBool(example))
	cmd.Dir = fixture
	cmd.Env = append(cmd.Environ(), "GOWORK=off", "GOCACHE="+cache)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)

	runTestGit(t, dir, "init", "--quiet")
	files := []string{".gitignore", "README.md", "go.mod", "go.sum", "design", "gen", "cmd", "eval"}
	if example {
		files = append(files, "AGENTS_QUICKSTART.md", "internal")
	}
	runTestGit(t, dir, append([]string{"add", "--"}, files...)...)
	runTestGit(t, dir, "commit", "--quiet", "-m", "Start from the published single-service starter")
	return strings.TrimSpace(runTestGit(t, dir, "rev-parse", "HEAD"))
}

// preStudioStarterProgram stays inside Highbay's import prefix to call the
// released scaffold package with an explicit temporary workspace.
const preStudioStarterProgram = `package main

import (
	"context"
	"fmt"
	"os"
	"strconv"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/scaffold"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	example, err := strconv.ParseBool(os.Args[5])
	if err != nil {
		return err
	}
	evaluator, err := designeval.NewEvaluatorWithCache(os.Args[2], os.Args[3])
	if err != nil {
		return err
	}
	_, err = scaffold.Init(context.Background(), scaffold.Options{
		Dir: os.Args[1], WorkDir: os.Args[2], Module: "example.com/shop",
		HighbayVersion: os.Args[4], Example: example,
	}, scaffold.RunCommand, evaluator)
	return err
}
`
