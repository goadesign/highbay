// This file exercises the Builder's dependency update through the owner view.
package controlplane

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStudioDependencyTargetCarriesIntoAgreedDesign checks that tidying a
// runtime dependency creates a target and a later design carries its manifests.
func TestStudioDependencyTargetCarriesIntoAgreedDesign(t *testing.T) {

	daemon := newFakeCheckGo(t)

	const requirement = "golang.org/x/time v0.16.0"
	const checksums = "golang.org/x/time v0.16.0 h1:vMb6ptszcQMkcwiRTAuNNU50gom6++Q/6gY2hDM6VDE=\n" +
		"golang.org/x/time v0.16.0/go.mod h1:rVKOqvZeKvrDKTQiAHJ7wmwP0RzleSphoEA9RcdLA0s=\n"
	daemon.onRun = func(container *checkGoCommand) (string, string, int) {
		if len(container.Args) < 2 || container.Args[0] != "list" || container.Args[1] != "-mod=mod" {
			return "", "", 0
		}
		for name, extra := range map[string]string{
			"go.mod": "\nrequire " + requirement + "\n", "go.sum": checksums,
		} {
			file := filepath.Join(container.Dir, name)
			before, err := os.ReadFile(file)
			if err != nil && (name != "go.sum" || !errors.Is(err, os.ErrNotExist)) {
				return "", err.Error(), 1
			}
			if !strings.Contains(string(before), strings.TrimSpace(extra)) {
				if err := os.WriteFile(file, append(before, []byte(extra)...), 0o600); err != nil {
					return "", err.Error(), 1
				}
			}
		}
		return "", "", 0
	}

	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) { opts.CheckHelper = daemon.checkHelper(t) })
	project := productionBuildGit(t, repo, "rev-parse", "HEAD")
	files, design, deps, goMod := studioTwoServiceDesign(t)
	first := confirmStudioChange(t, cp, "chg-dependency-first", project, files, goMod, deps, design)
	owner := asCaller(studioOwner, CallerUser)
	firstTarget, err := addSingleAgreement(cp, owner, &genhighbay.BuildAgreement{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision,
	})
	require.NoError(t, err)
	initialID := firstTarget.Progress.Target.ID
	initialBase := mustOpenBuildFile(t, cp).CurrentBaseCommit()
	assert.NotContains(t, productionBuildGit(t, repo, "show", initialBase+":go.mod"), requirement)
	builder := asCaller(studioOwner, CallerBuilder)
	earlier, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	require.NotNil(t, earlier.ServiceKey)
	commitSliceWork(t, earlier.WorkingFolder, *earlier.ServiceKey, "first")
	checked, err := cp.CheckProject(builder)
	require.NoError(t, err)
	require.True(t, requireCheckCompleted(t, checked).Passed)
	branch := earlier.Branch
	source := productionBuildGit(t, repo, "rev-parse", "refs/heads/"+branch)
	_, err = getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	dependencies, err := cp.UpdateDependencies(builder)
	require.NoError(t, err)
	require.Contains(t, dependencies.FilesWritten, "go.mod", dependencies.Message)
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	dependencyTarget := view.OpenBuild.TargetProgress.Target
	require.NotEqual(t, initialID, dependencyTarget.ID)
	assert.Equal(t, firstTarget.Progress.Target.Agreements, dependencyTarget.Agreements)
	dependencyBase := mustOpenBuildFile(t, cp).CurrentBaseCommit()
	assert.Contains(t, productionBuildGit(t, repo, "show", dependencyBase+":go.mod"), requirement)

	files["docs/design/alpha.md"] += "\nAlpha records the reason for each outcome.\n"
	evaluated, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{Authored: files, Manifests: map[string]string{
		"go.mod": goMod, "go.sum": studioBuildSeed.goSum,
	}})
	require.NoError(t, err)
	second := confirmStudioChange(t, cp, "chg-dependency-second", project, files, goMod, deps, evaluated)
	addition, err := cp.AddToBuild(owner, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: second.ChangeID, RequestRevision: second.RequestRevision}},
		Base: genhighbay.NewActiveBuildStateCurrentTarget(&genhighbay.ActiveBuildStateBranchCurrentTarget{
			TargetID: dependencyTarget.ID,
		}),
	})
	require.NoError(t, err)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		view, err := cp.GetWorkspace(owner)
		if !assert.NoError(c, err) || !assert.NotNil(c, view.OpenBuild) {
			return
		}
		assert.Equal(c, addition.Target, view.OpenBuild.TargetProgress.Target)
		assert.Equal(c, genhighbay.BuildSetupStateKindReady, view.OpenBuild.TargetProgress.Setup.Progress.Kind())
	}, time.Minute, 100*time.Millisecond)
	current := mustOpenBuildFile(t, cp)
	designBase := current.CurrentBaseCommit()
	assert.NotEqual(t, dependencyBase, designBase)
	assert.Contains(t, productionBuildGit(t, repo, "show", designBase+":go.mod"), requirement)
	assert.Contains(t, productionBuildGit(t, repo, "show", designBase+":go.sum"), strings.TrimSpace(checksums))
	require.Equal(t, *earlier.ServiceKey, current.Slices[0].ServiceKey)
	assert.Equal(t, "checked", current.Slices[0].State)
	require.NotNil(t, current.Slices[0].SourceBranch)
	assert.Equal(t, checkedSliceSource{Commit: source, BaseGeneration: 0}, *current.Slices[0].SourceBranch)
	assert.Equal(t, source, productionBuildGit(t, repo, "rev-parse", "refs/heads/"+branch))
}
