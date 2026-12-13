// This file checks the repair evidence in a Builder's assignment as working
// tree checks fail or pass and when Highbay seals the slice commit.
package controlplane

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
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
	const carried = "The earlier slice did not pass on the new build base."
	saved.Slices[0].State = "needs_changes"
	saved.Slices[0].FindingCount = 1
	saved.Slices[0].Findings = []string{carried}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})

	builder := asCaller("alice@example.com", CallerBuilder)

	assigned, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	assert.Equal(t, []string{carried}, assigned.Findings)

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
		testwriter.SliceBranch(saved.Number, "shop"), saved.Base)
	require.NoError(t, err)
	serviceDir := filepath.Join(copy.Project(), "services", "shop")
	require.NoError(t, os.MkdirAll(serviceDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(serviceDir, "repair.go"), []byte("package shop\n"), 0o600))
	commit := commitAllForLayoutTest(t, copy.Project())
	ready, err := cp.builderCopyReadyForSlot(builder, workspace, "check_project", 0)
	require.NoError(t, err)
	snapshot := &studioSliceCheckSnapshot{clean: true, commit: commit, baseCommit: saved.Base}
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
