// This file checks the repair evidence in a Builder's assignment as working
// tree checks fail and pass before Highbay has sealed the slice commit.
package controlplane

import (
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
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
	payload := &genhighbay.GetBuilderAssignmentPayload{ChangeID: card.ChangeID}
	assigned, err := cp.GetBuilderAssignment(builder, payload)
	require.NoError(t, err)
	assert.Equal(t, []string{carried}, assigned.Findings)

	const first = "The first check found missing Go requirements."
	require.NoError(t, cp.saveFailedSliceCheck(saved.AttemptID, 0, "shop", 1, first))
	assigned, err = cp.GetBuilderAssignment(builder, payload)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{carried, first}, assigned.Findings)

	const retry = "The next check found two invalid imports."
	require.NoError(t, cp.saveFailedSliceCheck(saved.AttemptID, 0, "shop", 2, retry))
	assigned, err = cp.GetBuilderAssignment(builder, payload)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{carried, retry}, assigned.Findings)
	progress := studioSliceProgressItems(mustOpenBuildFile(t, cp))
	require.Len(t, progress, 1)
	assert.Equal(t, 3, progress[0].FindingCount)

	require.NoError(t, cp.recordUnsealedPassingSliceCheck(saved.AttemptID, 0, "shop"))
	assigned, err = cp.GetBuilderAssignment(builder, payload)
	require.NoError(t, err)
	assert.Equal(t, []string{carried}, assigned.Findings)
}
