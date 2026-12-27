// This file tests that a Tester read or report never answers for a build
// target published while it ran, even one that shares the earlier base.
package controlplane

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testwriter"
)

// TestTesterReadOfAReplacedTargetIsNeverRecorded publishes targets on the
// build's base while a Tester read is under way. A read derived for the
// earlier target is not recorded as read, and a preparation that failed for
// the earlier target is not saved as the new target's outcome: the read
// prepares the new target and returns its assignment.
func TestTesterReadOfAReplacedTargetIsNeverRecorded(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	saveMarkingReadBuild(t, cp, buildableChange(t, cp, "chg"))
	makeBuildFixtureTesterCopy(t, cp)
	writer := asCaller("alice@example.com", CallerTestWriter)
	principal, ok := PrincipalFromContext(writer)
	require.True(t, ok)
	base := mustOpenBuildFile(t, cp).testsBaseCommit()

	// A delivery derived before a same-base target was published refuses.
	derived, err := cp.deriveTestWriterWork(writer, principal)
	require.NoError(t, err)
	publishTesterTarget(t, cp, base)
	marked, err := cp.markTestWriterCycleRead(writer, derived, principal)
	require.NoError(t, err)
	assert.False(t, marked, "a read derived for the earlier target is not the new target's read")
	assert.False(t, mustOpenBuildFile(t, cp).TestWriter.Read)

	// A target published while the read prepares tests discards that
	// preparation's failure, and the read prepares the new target.
	copy := &buildCopyFixture{folder: fixtureTestWriterFolder(t, cp)}
	prepares := 0
	copy.prepare = func(context.Context, []designeval.StorySummary) error {
		prepares++
		if prepares > 1 {
			return nil
		}
		publishTesterTarget(t, cp, base)
		return errors.New("generation for the earlier target stopped")
	}
	cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) {
		return copy, nil
	}
	assignment, err := getTestWriterMaterial(cp, writer)
	require.NoError(t, err, "the read returns the new target's assignment")
	assert.Equal(t, "chg", assignment.ChangeID)
	assert.Equal(t, 2, prepares, "the read prepared the new target again")
	read := mustOpenBuildFile(t, cp)
	assert.Equal(t, testsAssigned, read.TestWriter.State)
	assert.True(t, read.TestWriter.Read)
	assert.Len(t, read.Targets, 3)
}

// TestTesterTargetMovesDuringAReadOrAReport publishes a target on a new base
// while a Tester read is moving the working copy, and while a report checks
// the tests branch. The read never records an assignment whose copy it did
// not move: it moves the copy onto the new base first. The report, whose
// check used the earlier base, is refused after a concurrent read of the new
// target, saves nothing, and can be made again on the new assignment.
func TestTesterTargetMovesDuringAReadOrAReport(t *testing.T) {
	cp := newBuildControlPlane(t, Options{})
	card := saveMarkingReadBuild(t, cp, buildableChange(t, cp, "chg"))
	makeBuildFixtureTesterCopy(t, cp)
	writer := asCaller("alice@example.com", CallerTestWriter)
	workspace := cp.currentWorkspaceDir()
	branch := "refs/heads/" + testwriter.TestsRole.Branch(mustOpenBuildFile(t, cp).Number)
	nextBase := func(parent string) string {
		return productionBuildGit(t, workspace, "commit-tree", parent+"^{tree}", "-p", parent, "-m", "Next target")
	}
	includes := func(base string) bool {
		included, err := buildCommitInHistory(t.Context(), workspace, base, branch)
		require.NoError(t, err)
		return included
	}

	// Phase 1: the read holds its copy's join while a target on a new base
	// is published.
	base1 := nextBase(mustOpenBuildFile(t, cp).testsBaseCommit())
	resumeRead := startPausedInGit(t, "--end-of-options refs/heads/highbay/tests-", "the read reached its copy's join",
		func() error {
			_, err := getTestWriterMaterial(cp, writer)
			return err
		})
	publishTesterTarget(t, cp, base1)
	require.NoError(t, resumeRead())
	read := mustOpenBuildFile(t, cp)
	assert.True(t, read.TestWriter.Read)
	assert.True(t, includes(base1), "the recorded read moved the tests branch onto the new base")

	// Phase 2: a report checks the branch against base1. Meanwhile a target
	// on base2 is published and a concurrent read moves the copy and reads it.
	payload := &genhighbay.ReportTestsFinishedPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		CoverageStatements: []*genhighbay.TestCoverageStatement{},
	}
	resumeReport := startTesterReportPausedInGit(t, cp, writer, payload)
	base2 := nextBase(base1)
	publishTesterTarget(t, cp, base2)
	_, err := getTestWriterMaterial(cp, writer)
	require.NoError(t, err)
	before := readBuildFile(t, cp, card.ChangeID)
	err = resumeReport()
	assertServiceError(t, err, "assignment_unread")
	assert.ErrorContains(t, err, "moved to a new target while Highbay was checking your report")
	assert.Equal(t, before, readBuildFile(t, cp, card.ChangeID), "the refused report saved nothing")
	refused := mustOpenBuildFile(t, cp)
	assert.Zero(t, refused.ReportNumber)
	assert.Equal(t, testsAssigned, refused.TestWriter.State)
	assert.True(t, includes(base2))

	// The report made again on the read assignment is accepted.
	reported, err := cp.ReportTestsFinished(writer, payload)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindReported, reported.Work.Kind())
	assert.Equal(t, 1, mustOpenBuildFile(t, cp).ReportNumber)
}

// publishTesterTarget appends a published target on base to the open build
// and reissues the Tester's assignment as target publishers do: the Tester's
// work answers to the new target from report 0, unread.
func publishTesterTarget(t *testing.T, cp *ControlPlane, base string) {
	t.Helper()
	id, err := newStudioAttemptID()
	require.NoError(t, err)
	cp.mu.Lock()
	defer cp.mu.Unlock()
	state, err := cp.cards.loadProjectBuilds()
	require.NoError(t, err)
	require.NotNil(t, state.Current)
	next := state.Current.Targets[len(state.Current.Targets)-1]
	next.ID, next.BaseCommit = id, base
	state.Current.Targets = append(state.Current.Targets, next)
	state.Current.TestWriter, state.Current.ReportNumber = testWriterAssignment{State: testsAssigned}, 0
	require.NoError(t, cp.cards.saveProjectBuilds(state))
}
