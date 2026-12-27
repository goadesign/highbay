// This file checks the repair evidence in a Builder's assignment as working
// tree checks fail or pass and when Highbay seals the slice commit.
package controlplane

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStudioSliceFindingsSurviveFailedAndUnsealedChecks proves that the
// Builder's latest check cannot resolve a carried finding before sealing.
func TestStudioSliceFindingsSurviveFailedAndUnsealedChecks(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	card := buildableChange(t, cp, "refunds")
	saved := numberedTargetFixture(t, cp, card, 1)
	base := writeAssignmentInventoryFixture(t, cp, saved.Base,
		`{"shop":{"service_package":"gen/shop","generated":[],"clients":[],"composition":"highbay","implementation_dir":"services/shop","command_dir":"services/shop/cmd/shop"}}`)
	saved.BaseCommits[0], saved.Targets[0].BaseCommit = base, base
	saved.DesignDeps = map[string]string{
		"./services/shop/rules": "package used by design",
		"./shared/constants":    "package outside the slice",
	}
	const carried = "The earlier slice did not pass on the new build base."
	saved.Slices[0].State = "needs_changes"
	saved.Slices[0].FindingCount = 1
	saved.Slices[0].Findings = []string{carried}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})

	builder := asCaller("alice@example.com", CallerBuilder)

	assigned, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	assert.Equal(t, []string{carried}, assigned.Findings)
	assert.Equal(t, []string{"services/shop/rules"}, assigned.ReadOnlyPackages)

	const first = "The first check found missing Go requirements."
	require.NoError(t, cp.saveFailedSliceCheck(saved.AttemptID, 0, "shop", 1, first))
	assigned, err = getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{carried, first}, assigned.Findings)

	const retry = "The next check found two invalid imports."
	require.NoError(t, cp.saveFailedSliceCheck(saved.AttemptID, 0, "shop", 2, retry))
	assigned, err = getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{carried, retry}, assigned.Findings)
	progress := studioSliceProgressItems(mustOpenBuildFile(t, cp))
	require.Len(t, progress, 1)
	assert.Equal(t, 3, progress[0].FindingCount)

	require.NoError(t, cp.recordUnsealedPassingSliceCheck(saved.AttemptID, 0, "shop"))
	assigned, err = getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	assert.Equal(t, []string{carried}, assigned.Findings)

	// A subsequent failure can leave both kinds of findings open until the
	// next clean check records proof for the exact slice commit.
	invalidPaths := strings.Repeat("invalid path \xff\n", maxSliceFailureMessageBytes)
	require.NoError(t, cp.saveFailedSliceCheck(saved.AttemptID, 0, "shop", 2, invalidPaths))
	assigned, err = getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	require.Len(t, assigned.Findings, 2)
	assert.Equal(t, carried, assigned.Findings[0])
	assert.True(t, utf8.ValidString(assigned.Findings[1]))
	assert.LessOrEqual(t, len(assigned.Findings[1]), maxSliceFailureMessageBytes)
	workspace := cp.currentWorkspaceDir()
	copy, err := testwriter.MakeCopy(t.Context(), workspace, testwriter.BuilderSlotRole(0),
		testwriter.SliceBranch(saved.Number, "shop"), base)
	require.NoError(t, err)
	serviceDir := filepath.Join(copy.Project(), "services", "shop")
	require.NoError(t, os.MkdirAll(serviceDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(serviceDir, "repair.go"), []byte("package shop\n"), 0o600))
	commit := commitAllForLayoutTest(t, copy.Project())
	ready, err := cp.builderCopyReadyForSlot(builder, workspace, "check_project", 0)
	require.NoError(t, err)
	snapshot := &studioSliceCheckSnapshot{
		clean: true, commit: commit, baseCommit: base,
		location: importguard.HighbayServiceLocation("shop"),
	}
	check := &genhighbay.ProjectCheckCompleted{Passed: true, Message: "All checks passed."}
	require.NoError(t, cp.recordStudioSliceCheck(builder, ready, snapshot, "seal-repair", check))
	require.True(t, check.Passed, "%s", check.Message)
	progress = studioSliceProgressItems(mustOpenBuildFile(t, cp))
	require.Len(t, progress, 1)
	assert.Equal(t, "checked", progress[0].State)
	assert.Zero(t, progress[0].FindingCount)
	sealed := mustOpenBuildFile(t, cp).Slices[0]
	assert.Empty(t, sealed.Findings)
	assert.Nil(t, sealed.LatestCheckFailure)
	work, err := builderStateForTest(cp, builder)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuilderWorkKindWaiting, work.kind)
	assert.Equal(t, "accepted_tests", work.reason)
}

// TestStudioSliceRefusesAgreedPackageEdits covers both a working-tree check
// and the commit check that could otherwise seal the slice.
func TestStudioSliceRefusesAgreedPackageEdits(t *testing.T) {
	t.Parallel()
	const rules = "services/shop/rules"
	const source = rules + "/rules.go"
	const prior = "package rules\n\nconst Limit = 12\n"
	repo := t.TempDir()
	productionBuildGit(t, repo, "init", "--initial-branch=main")
	writeWorkspaceFiles(t, repo, map[string]string{
		source:                    prior,
		"shared/limits/limits.go": "package limits\n",
	})
	productionBuildGit(t, repo, "add", source, "shared/limits/limits.go")
	productionBuildGit(t, repo, "commit", "-m", "Save the agreed package inputs")
	base := productionBuildGit(t, repo, "rev-parse", "HEAD")

	cp := newBuildControlPlane(t, Options{})
	ready := builderReadyCopy{
		build: heldBuild{file: buildFile{DesignDeps: map[string]string{
			"./" + rules: designeval.SnapshotDigest(map[string]string{
				source: fmt.Sprintf("%x", sha256.Sum256([]byte(prior))),
			}),
			"./shared/limits": "outside the assigned service",
		}}},
		repo: repo, folder: repo, sliceServiceKey: "shop",
	}
	writeWorkspaceFiles(t, repo, map[string]string{source: "package rules\n\nconst Limit = 13\n"})
	refusal, err := cp.designPackageSliceRefusal(t.Context(), ready, "", base, base, "services/shop", true, []string{source})
	require.NoError(t, err)
	assert.Contains(t, refusal, source+": "+rules+" is read-only because the agreed design imports it.")
	assert.Contains(t, refusal, "Report this to the Architect as a Design update.")

	productionBuildGit(t, repo, "add", source)
	productionBuildGit(t, repo, "commit", "-m", "Change the agreed package")
	head := productionBuildGit(t, repo, "rev-parse", "HEAD")
	committed, err := cp.designPackageSliceRefusal(t.Context(), ready, "", base, head, "services/shop", false, []string{source})
	require.NoError(t, err)
	assert.Equal(t, refusal, committed)

	writeWorkspaceFiles(t, repo, map[string]string{"shared/limits/limits.go": "package limits\n\nconst New = true\n"})
	productionBuildGit(t, repo, "add", "shared/limits/limits.go")
	productionBuildGit(t, repo, "commit", "-m", "Change a shared package")
	shared := productionBuildGit(t, repo, "rev-parse", "HEAD")
	_, disallowed, _, err := testwriter.CheckSliceOwnedPaths(t.Context(), repo, "", head, shared, "design", importguard.HighbayServiceLocation("shop"))
	require.NoError(t, err)
	assert.Equal(t, []string{"shared/limits/limits.go"}, disallowed)
}
