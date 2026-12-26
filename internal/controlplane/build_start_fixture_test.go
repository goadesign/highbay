// This file supplies deterministic working-copy stand-ins for build contracts.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"
)

// buildCopyFixture performs no Git or candidate execution. Hooks model the
// owner's preparation boundary, including concurrent request effects, and the
// report checker's check and record. Without a check hook, a check waits until
// its context ends, as one that never finishes would, so a report stays
// reported in tests that do not judge it.
type buildCopyFixture struct {
	folder  string
	prepare func(context.Context, []designeval.StorySummary) error
	check   func(context.Context, []designeval.StorySummary) (testwriter.Verdict, error)
	record  func(context.Context, testwriter.Verdict, string, string) (string, error)
}

// Project is the test writer's independently assigned project folder.
func (f *buildCopyFixture) Project() string { return f.folder }

// Prepare applies a generation outcome to the Story actually saved by the start.
func (f *buildCopyFixture) Prepare(
	ctx context.Context, _, _ string, stories []designeval.StorySummary,
) error {
	if f.prepare != nil {
		return f.prepare(ctx, stories)
	}
	return nil
}

// Check runs the check hook, or waits until ctx ends.
func (f *buildCopyFixture) Check(
	ctx context.Context, _, _ string, stories []designeval.StorySummary,
) (testwriter.Verdict, error) {
	if f.check != nil {
		return f.check(ctx, stories)
	}
	<-ctx.Done()
	return testwriter.Verdict{}, ctx.Err()
}

// Record runs the record hook, or returns a fixed commit.
func (f *buildCopyFixture) Record(
	ctx context.Context, v testwriter.Verdict, _, checkedTip, message string,
) (string, error) {
	if f.record != nil {
		return f.record(ctx, v, checkedTip, message)
	}
	return strings.Repeat("a", 40), nil
}

// newBuildControlPlane binds the explicitly simulated team, platform checks and
// working copy used by tests of cards/assignments rather than Git or generation.
// The real source decision still reads a starter layout from temporary files.
func newBuildControlPlane(t *testing.T, opts Options) *ControlPlane {
	t.Helper()
	opts = buildFixtureOptions(t, opts)
	cp := newControlPlane(t, opts)
	cp.buildIdentityCheck = func(context.Context, string) error { return nil }
	_, prefix, err := resolveStarterRepo(t.Context(), cp.activeWorkspaceDir)
	require.NoError(t, err)
	copy := &buildCopyFixture{folder: filepath.Join(cp.activeWorkspaceDir, testwriter.Folder, filepath.FromSlash(prefix))}
	cp.buildCopyFactory = func(context.Context, string, scaffold.Layout) (buildCopy, error) {
		return copy, nil
	}
	return cp
}

// buildFixtureOptions supplies a real temporary Git project and an idle team.
// Stored consumer and lifecycle tests retain their own constructor,
// supervision, and Close assertions.
func buildFixtureOptions(t *testing.T, opts Options) Options {
	t.Helper()
	if opts.WorkspaceDir == "" {
		opts.WorkspaceDir = t.TempDir()
	}
	if opts.Team == nil {
		opts.Team = testTeamBinding()
	}
	goMod := filepath.Join(opts.WorkspaceDir, "go.mod")
	data, err := os.ReadFile(goMod)
	if os.IsNotExist(err) {
		fixture := filepath.Join("..", "project", "testdata", "story-fixture")
		mod, readErr := os.ReadFile(filepath.Join(fixture, "go.mod"))
		require.NoError(t, readErr)
		data = []byte(strings.Replace(string(mod), "module example.com/story-design", "module example.com/shop", 1))
		require.NoError(t, os.WriteFile(goMod, data, 0o600))
		sum, readErr := os.ReadFile(filepath.Join(fixture, "go.sum"))
		require.NoError(t, readErr)
		require.NoError(t, os.WriteFile(filepath.Join(opts.WorkspaceDir, "go.sum"), sum, 0o600))
	} else {
		require.NoError(t, err)
	}
	evalMod := filepath.Join(opts.WorkspaceDir, scaffold.SuiteDir, "go.mod")
	if _, err := os.Stat(evalMod); os.IsNotExist(err) {
		require.NoError(t, os.MkdirAll(filepath.Dir(evalMod), 0o700))
		require.NoError(t, os.WriteFile(evalMod, []byte("module "+modfile.ModulePath(data)+"/eval\n\ngo 1.27.3\n"), 0o600))
	} else {
		require.NoError(t, err)
	}
	ensureBuildFixtureRepository(t, opts.WorkspaceDir)
	return opts
}

// makeBuildFixtureBuilderCopy supplies the real copy omitted by the simulated
// Build factory. Consumers call it after Build and before an actual builder
// assignment read, using the saved number and base without replacing the reader.
func makeBuildFixtureBuilderCopy(t *testing.T, cp *ControlPlane) {
	t.Helper()
	cp.mu.RLock()
	build, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found, "the fixture must start its build before making its copy")
	workspace, _, _ := cp.currentWorkspaceTarget()
	_, err = testwriter.MakeCopy(t.Context(), workspace, testwriter.BuilderSlotRole(0),
		testwriter.SliceBranch(build.Number, build.Slices[0].ServiceKey), build.CurrentBaseCommit())
	require.NoError(t, err)
}

// makeBuildFixtureTesterCopy makes the open build's real Tester copy, whose
// folders report_tests_finished holds while a report waits for its check.
func makeBuildFixtureTesterCopy(t *testing.T, cp *ControlPlane) {
	t.Helper()
	cp.mu.RLock()
	build, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found, "the fixture must start its build before making its copy")
	workspace, _, _ := cp.currentWorkspaceTarget()
	_, err = testwriter.MakeCopy(t.Context(), workspace, testwriter.TestsRole,
		testwriter.TestsRole.Branch(build.Number), build.testsBaseCommit())
	require.NoError(t, err)
}
