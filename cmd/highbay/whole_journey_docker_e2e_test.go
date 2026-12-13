//go:build e2e && docker

// This journey checks, verifies, and merges a worked starter through the real project server.
package main

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestWholeJourneyThroughTheProjectServer walks the worked Studio starter
// through two Test Writer reports, verification and approval, then queues,
// drops and replaces a build while preserving its uncommitted work.
func TestWholeJourneyThroughTheProjectServer(t *testing.T) {
	j := newWholeJourney(t)
	for _, step := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"the starter project is committed", j.commitStarter},
		{"the project server runs its team and opens the user's session", j.serveProject},
		{"the user passes Discover's baseline check on the committed starter", j.completeBaselineCheck},
		{"the guide adds a flow, proposes the change and the user confirms it", j.proposeAndConfirm},
		{"agreeing starts the build and each worker reads its assignment", j.startBuild},
		{"a report for an earlier revision is refused", j.refuseEarlierReport},
		{"the checked Studio slice assembles the candidate", j.checkWholeJourneySlice},
		{"verification before accepted tests is refused with the test writer's step",
			j.refuseUnacceptedVerification},
		{"a change outside the test module is sent back to the test writer", j.sendBackOutsideChange},
		{"tests without the required hook are sent back with the compiler's finding", j.sendBackMissingHook},
		{"the fixed tests are accepted and recorded on the tests branch", j.acceptTests},
		{"the server verifies the checked candidate and the accepted tests", j.verifyAcceptedTests},
		{"the user approves the passing run on the page", j.approvePassedRun},
		{"a later acceptance leaves the run passed but not current and its approval not shown",
			j.acceptLaterTests},
		{"the server verifies with the later tests and the user approves that run",
			j.verifyLaterTests},
		{"a second change agreed while the build is open is refused its build", j.refuseSecondBuild},
		{"the user merges the passed run's commits and the build reads merged", j.mergePassedRun},
		{"the second change is built from the merged branch and each copy joins at its worker's read",
			j.buildSecondChange},
		{"the user drops the second build and the builder's copy keeps its uncommitted work",
			j.dropSecondBuild},
		{"a third change is built and the leftovers stay on the dropped build's branch",
			j.buildThirdChange},
	} {
		if !t.Run(step.name, step.run) {
			return
		}
	}
}

// checkWholeJourneySlice implements the price and checks its clean commit
// through Docker. The resulting assembly is the candidate Highbay verifies.
func (j *wholeJourney) checkWholeJourneySlice(t *testing.T) {
	replaceOnce(t, filepath.Join(j.builderFolder, journeyServicePath),
		journeyCookiePrice, journeyCookiePrice+journeySconePrice)
	runTestGit(t, j.builderFolder, "add", "--", journeyServicePath)
	runTestGit(t, j.builderFolder, "commit", "-qm", "Price scones at $2.75")
	checked := journeyCheck(t, j.builder)
	require.True(t, checked.Passed, "%s", checked.Message)
	read, err := j.user.GetBuild(stepContext(t, journeyQuickWait), &genhighbay.GetBuildPayload{ChangeID: j.changeID})
	require.NoError(t, err)
	build, ok := read.Build.AsStarted()
	require.True(t, ok)
	require.NotNil(t, build.TargetProgress)
	require.NotNil(t, build.TargetProgress.AssembledCommit)
	j.assembled = *build.TargetProgress.AssembledCommit
	assert.Equal(t, j.assembled, journeyBranchTip(t, j.dir, "highbay/build-1"))
}
