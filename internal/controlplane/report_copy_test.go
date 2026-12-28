// This file tests that a Tester report is checked, carried and recorded only
// in the working copy it was made in (report_copy.go), with real Git copies
// and a stand-in for the Go check.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// TestSubmittedTesterReportKeepsReplacementUntouched verifies that a queued
// report cannot open a different folder for preparation, even when the
// current folder has the original Git link, branch, and tracked files.
func TestSubmittedTesterReportKeepsReplacementUntouched(t *testing.T) {
	t.Parallel()
	t.Run("queued report", func(t *testing.T) { verifyReplacementAfterReport(t, false) })
	t.Run("owner checks a held report", func(t *testing.T) { verifyReplacementAfterReport(t, true) })
}

// verifyReplacementAfterReport exercises an automatic wake and the owner's
// Check again action with the same real Git linkage and replacement.
func verifyReplacementAfterReport(t *testing.T, held bool) {
	t.Helper()
	tests := &standInCopy{check: accepting}
	cp, revision := newReportFixture(t, Options{}, tests)
	payload := testerConfirmationReport(t, cp, revision)
	workspace := cp.currentWorkspaceDir()
	if held {
		saved := mustOpenBuildFile(t, cp)
		saved.Targets[0].ProjectBranch = productionBuildGit(t, workspace, "branch", "--show-current")
		saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	}
	readBothAssignments(t, cp)
	folder := filepath.Join(workspace, testwriter.TestsRole.Folder)
	link, err := os.ReadFile(filepath.Join(folder, ".git"))
	require.NoError(t, err)
	head := productionBuildGit(t, folder, "rev-parse", "HEAD")
	opened := make(chan struct{}, 1)
	cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) {
		select {
		case opened <- struct{}{}:
		default:
		}
		return tests, nil
	}

	// Keep the checker before its first checkout read until the replacement is
	// in place. Git still recognizes both sides of the role path's linkage.
	var review *workingCopyReview
	reportWhileCopyTurnIsHeld(t, cp, func() {
		_, err = cp.ReportTestsFinished(asCaller("alice@example.com", CallerTestWriter), payload)
		require.NoError(t, err)
		if held {
			saved := mustOpenBuildFile(t, cp)
			recorded, err := cp.startTesterAdvanceReview(t.Context(), saved, &testwriter.IgnoredAdvanceCollision{
				Head: head, Result: saved.DesignCommit, Folder: testwriter.WorkingCopyFolder{Inode: 1}, PathCount: 1,
			})
			require.NoError(t, err)
			require.True(t, recorded)
			review = mustOpenBuildFile(t, cp).TesterCopyReview
			require.NotNil(t, review)
		}
		replaceTesterCopy(t, folder, link)
		productionBuildGit(t, folder, "checkout-index", "--all")
		require.Equal(t, head, productionBuildGit(t, folder, "rev-parse", "HEAD"))
	})
	if held {
		err = checkTesterCopyAgain(t, cp, review)
		assertRefused(t, err, "conflict")
	}

	stopped := waitForTests(t, cp, genhighbay.WrittenTestProgressKindCouldNotRun)
	verdict, ok := stopped.TestWriter.Tests.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, stepReportFromCurrentCopy, verdict.Step)
	assert.Empty(t, opened, "the checker did not open the replacement for preparation")
	assert.Zero(t, tests.checked())
	saved := mustOpenBuildFile(t, cp)
	assert.Equal(t, payload.CoverageStatements, saved.TestWriter.CoverageStatements)
	assert.Equal(t, review, saved.TesterCopyReview, "the earlier review is not cleared or resumed")
	assert.Equal(t, head, productionBuildGit(t, folder, "rev-parse", "HEAD"))
}

// TestReplacedReportCopyVerdict answers Check again of a report whose copy
// was replaced. A durable could_not_run verdict answers with its reason as a
// conflict, which the page reads the build after. A verdict whose save
// published but did not flush answers a fault with the same reason, never
// that refusal.
func TestReplacedReportCopyVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, refusal string
		// flushFails makes the flush after the verdict publishes fail.
		flushFails bool
	}{
		{name: "durable verdict", refusal: "conflict"},
		{name: "verdict whose flush failed", refusal: "fault", flushFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cp := newBuildControlPlane(t, Options{})
			user := asCaller("alice@example.com", CallerUser)
			a := orderedAgreementFixture(t, cp, "a-refunds")
			card, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: a.ChangeID})
			require.NoError(t, err)
			saved := numberedTargetFixture(t, cp, card, 1)
			saved.TestWriter.State, saved.ReportNumber = testsReported, 1
			saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
			if tc.flushFails {
				failNextBuildFlush(cp)
			}

			cp.reportMu.Lock()
			err = cp.refuseGoneReportCopy(t.Context(), reportIdentityOf(saved), selectedCopyReview{}, "Check again",
				testwriter.ErrCopyReplaced)
			cp.reportMu.Unlock()
			assertRefusalSays(t, err, tc.refusal, "is no longer the folder this report was made in")
			if tc.flushFails {
				assert.ErrorContains(t, err, "a disk error means restarting this computer can undo it")
			}
			assert.Equal(t, testsCouldNotRun, mustOpenBuildFile(t, cp).TestWriter.State)
		})
	}
}

// TestReturningAMissingTesterCopyAllowsAFreshReport checks that a report with
// no owner review settles while its original folder is away. Returning that
// folder gives a new report the normal path without replaying the earlier one.
func TestReturningAMissingTesterCopyAllowsAFreshReport(t *testing.T) {
	t.Parallel()
	tests := &standInCopy{check: func(context.Context, int) (testwriter.Verdict, error) {
		return testwriter.Verdict{DeclaredScenarios: []string{"refund_over_limit"}}, nil
	}}
	cp, revision := newReportFixture(t, Options{}, tests)
	payload := testerConfirmationReport(t, cp, revision)
	readBothAssignments(t, cp)
	tester := asCaller("alice@example.com", CallerTestWriter)
	folder := filepath.Join(cp.currentWorkspaceDir(), testwriter.TestsRole.Folder)
	moved := filepath.Join(t.TempDir(), "original-tester")
	reportWhileCopyTurnIsHeld(t, cp, func() {
		_, err := cp.ReportTestsFinished(tester, payload)
		require.NoError(t, err)
		require.NoError(t, os.Rename(folder, moved))
	})

	stopped := waitForTests(t, cp, genhighbay.WrittenTestProgressKindCouldNotRun)
	verdict, ok := stopped.TestWriter.Tests.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, stepReturnReportCopy, verdict.Step)
	assert.Equal(t, payload.CoverageStatements, mustOpenBuildFile(t, cp).TestWriter.CoverageStatements)
	assert.NoDirExists(t, folder, "the checker does not recreate the missing copy")
	assert.Zero(t, tests.checked())

	require.NoError(t, os.Rename(moved, folder))
	_, err := cp.ReportTestsFinished(tester, payload)
	require.NoError(t, err)
	accepted := waitForTests(t, cp, genhighbay.WrittenTestProgressKindAccepted)
	assert.Equal(t, stopped.TestWriter.Report+1, accepted.TestWriter.Report)
	assert.Equal(t, payload.CoverageStatements, accepted.CoverageStatements)
	assert.Equal(t, 1, tests.checked(), "only the new report was checked")
}

// TestCheckAgainWaitsForAMovedTesterCopy checks that the owner's Check again
// refuses while the folder a held report was made in is away from its path,
// keeping the report, its review and the copy it waits with, and that the
// same folder brought back is checked.
func TestCheckAgainWaitsForAMovedTesterCopy(t *testing.T) {
	t.Parallel()
	tests := &standInCopy{check: func(context.Context, int) (testwriter.Verdict, error) {
		return testwriter.Verdict{DeclaredScenarios: []string{"refund_over_limit"}}, nil
	}}
	cp, revision := newReportFixture(t, Options{}, tests)
	payload := testerConfirmationReport(t, cp, revision)
	workspace := cp.currentWorkspaceDir()
	saved := mustOpenBuildFile(t, cp)
	saved.Targets[0].ProjectBranch = productionBuildGit(t, workspace, "branch", "--show-current")
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	readBothAssignments(t, cp)
	folder := filepath.Join(workspace, testwriter.TestsRole.Folder)
	moved := filepath.Join(t.TempDir(), "original-tester")
	head := productionBuildGit(t, folder, "rev-parse", "HEAD")
	var review *workingCopyReview
	pin := reportWhileCopyTurnIsHeld(t, cp, func() {
		_, err := cp.ReportTestsFinished(asCaller("alice@example.com", CallerTestWriter), payload)
		require.NoError(t, err)
		saved := mustOpenBuildFile(t, cp)
		recorded, err := cp.startTesterAdvanceReview(t.Context(), saved, &testwriter.IgnoredAdvanceCollision{
			Head: head, Result: saved.DesignCommit, Folder: testwriter.WorkingCopyFolder{Inode: 1}, PathCount: 1,
		})
		require.NoError(t, err)
		require.True(t, recorded)
		review = mustOpenBuildFile(t, cp).TesterCopyReview
		require.NotNil(t, review)
		require.NoError(t, os.Rename(folder, moved))
	})
	require.NotNil(t, pin)

	err := checkTesterCopyAgain(t, cp, review)
	assertRefused(t, err, "unavailable")
	saved = mustOpenBuildFile(t, cp)
	assert.Equal(t, testsReported, saved.TestWriter.State)
	assert.Equal(t, review, saved.TesterCopyReview)
	assert.Same(t, pin, waitingReportPin(cp), "the report still waits with the copy it was made in")
	assert.NoDirExists(t, folder)

	// The review's recorded obstruction is a stand-in for an ignored folder,
	// so Check again of the returned copy finds it changed, clears the review
	// and hands the report to its check.
	require.NoError(t, os.Rename(moved, folder))
	err = checkTesterCopyAgain(t, cp, review)
	assertRefused(t, err, "conflict")
	waitForTests(t, cp, genhighbay.WrittenTestProgressKindAccepted)
	assert.Equal(t, 1, tests.checked())
}

// TestAReplacementBeforeRecordIsNotRecorded replaces the reported copy while
// its check runs. The checker records nothing in the folder now at the path
// and saves the report's could_not_run verdict.
func TestAReplacementBeforeRecordIsNotRecorded(t *testing.T) {
	t.Parallel()
	var folder string
	var link []byte
	original := filepath.Join(t.TempDir(), "original-tester")
	tests := &standInCopy{check: func(context.Context, int) (testwriter.Verdict, error) {
		// The check runs on the stand-in; the folder at the copy's path
		// changes before the tests are recorded.
		if err := os.Rename(folder, original); err != nil {
			return testwriter.Verdict{}, err
		}
		if err := os.Mkdir(folder, 0o755); err != nil {
			return testwriter.Verdict{}, err
		}
		return testwriter.Verdict{DeclaredScenarios: []string{"refund_over_limit"}},
			os.WriteFile(filepath.Join(folder, ".git"), link, 0o644)
	}}
	cp, revision := newReportFixture(t, Options{}, tests)
	payload := testerConfirmationReport(t, cp, revision)
	readBothAssignments(t, cp)
	folder = filepath.Join(cp.currentWorkspaceDir(), testwriter.TestsRole.Folder)
	var err error
	link, err = os.ReadFile(filepath.Join(folder, ".git"))
	require.NoError(t, err)
	_, err = cp.ReportTestsFinished(asCaller("alice@example.com", CallerTestWriter), payload)
	require.NoError(t, err)

	stopped := waitForTests(t, cp, genhighbay.WrittenTestProgressKindCouldNotRun)
	verdict, ok := stopped.TestWriter.Tests.AsCouldNotRun()
	require.True(t, ok)
	assert.Equal(t, stepReportFromCurrentCopy, verdict.Step)
	assert.Equal(t, 1, tests.checked())
	assert.Zero(t, tests.recordCalls(), "nothing is recorded in the folder now at the path")
	entries, err := os.ReadDir(folder)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, ".git", entries[0].Name(), "the replacement keeps only what the test put there")
	assert.FileExists(t, filepath.Join(original, ".git"), "the original copy keeps its files")
}

// TestAReplacementDuringSubmitSavesNothing replaces the copy after
// report_tests_finished has read it, while the report waits for the card
// lock. The report is refused and nothing is saved.
func TestAReplacementDuringSubmitSavesNothing(t *testing.T) {
	t.Parallel()
	tests := &standInCopy{check: accepting}
	cp, revision := newReportFixture(t, Options{}, tests)
	payload := testerConfirmationReport(t, cp, revision)
	readBothAssignments(t, cp)
	folder := filepath.Join(cp.currentWorkspaceDir(), testwriter.TestsRole.Folder)
	link, err := os.ReadFile(filepath.Join(folder, ".git"))
	require.NoError(t, err)
	before := readBuildFile(t, cp, "chg")

	// A shared hold on the card lock lets the report read its copy and then
	// wait to take the lock exclusively, which a failed TryRLock shows.
	cp.mu.RLock()
	unlocked := false
	defer func() {
		if !unlocked {
			cp.mu.RUnlock()
		}
	}()
	done := make(chan error, 1)
	go func() {
		_, err := cp.ReportTestsFinished(asCaller("alice@example.com", CallerTestWriter), payload)
		done <- err
	}()
	require.Eventually(t, func() bool {
		if cp.mu.TryRLock() {
			cp.mu.RUnlock()
			return false
		}
		return true
	}, 10*time.Second, time.Millisecond)
	replaceTesterCopy(t, folder, link)
	unlocked = true
	cp.mu.RUnlock()

	err = receive(t, done)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, "replaced while Highbay read this report")
	assert.Equal(t, before, readBuildFile(t, cp, "chg"), "nothing is saved")
	assert.Nil(t, waitingReportPin(cp))
	assert.Zero(t, tests.checked())
}

// TestTesterSetupDoesNotRecreateTheCopyOfAQueuedReport checks that setup
// does not make a new Tester copy at the path of a report that waits for its
// check: it wakes the checker, which saves could_not_run, and refuses. With
// the copy's registration pruned, Git would let setup add a new folder there.
// While the owner's review of the Tester's copy holds the report, the checker
// does not judge it, so setup names the review's Check again instead.
func TestTesterSetupDoesNotRecreateTheCopyOfAQueuedReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		prune   bool
		review  bool
		refusal string
		step    string
	}{
		{name: "folder moved away", refusal: "could not check the earlier report", step: stepReturnReportCopy},
		{
			name: "folder moved away and its registration pruned", prune: true,
			refusal: "could not check the earlier report", step: stepReportFromCurrentCopy,
		},
		{name: "folder moved away during the owner's review", review: true, refusal: "Select Check again there"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tests := &standInCopy{check: accepting}
			cp, revision := newReportFixture(t, Options{}, tests)
			readBothAssignments(t, cp)
			saved := mustOpenBuildFile(t, cp)
			workspace := cp.currentWorkspaceDir()
			folder := filepath.Join(workspace, testwriter.TestsRole.Folder)
			reportWhileCopyTurnIsHeld(t, cp, func() {
				reportTests(t, cp, revision)
				if tc.review {
					reported := mustOpenBuildFile(t, cp)
					recorded, err := cp.startTesterAdvanceReview(t.Context(), reported, &testwriter.IgnoredAdvanceCollision{
						Head: productionBuildGit(t, folder, "rev-parse", "HEAD"), Result: reported.DesignCommit,
						Folder: testwriter.WorkingCopyFolder{Inode: 1}, PathCount: 1,
					})
					require.NoError(t, err)
					require.True(t, recorded)
				}
				require.NoError(t, os.Rename(folder, filepath.Join(t.TempDir(), "earlier-tests")))
				if tc.prune {
					productionBuildGit(t, workspace, "worktree", "prune")
				}
				// Setup holds the same turn the test holds here.
				_, err := cp.makeTesterCopy(t.Context(), workspace, saved.Number, saved.testsBaseCommit())
				require.ErrorContains(t, err, tc.refusal)
				require.NoDirExists(t, folder)
			})
			if tc.review {
				waiting := mustOpenBuildFile(t, cp)
				assert.Equal(t, testsReported, waiting.TestWriter.State, "the review keeps the report waiting")
				assert.NotNil(t, waiting.TesterCopyReview)
				return
			}

			stopped := waitForTests(t, cp, genhighbay.WrittenTestProgressKindCouldNotRun)
			verdict, ok := stopped.TestWriter.Tests.AsCouldNotRun()
			require.True(t, ok)
			assert.Equal(t, tc.step, verdict.Step)
			assert.NoDirExists(t, folder, "the old report settles before any replacement folder exists")
			assert.Zero(t, tests.checked())
		})
	}
}

// TestSettingAsideTheLastRequestReleasesTheWaitingReportCopy ends a build
// before its reported tests get the copy turn. The saved end releases the
// waiting copy without asking the report checker to use it.
func TestSettingAsideTheLastRequestReleasesTheWaitingReportCopy(t *testing.T) {
	t.Parallel()
	tests := &standInCopy{check: accepting}
	cp, revision := newReportFixture(t, Options{}, tests)
	saved := mustOpenBuildFile(t, cp)
	saved.Targets[0].ProjectBranch = productionBuildGit(t, cp.currentWorkspaceDir(), "branch", "--show-current")
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	readBothAssignments(t, cp)
	owner := asCaller("alice@example.com", CallerUser)
	reportWhileCopyTurnIsHeld(t, cp, func() {
		reportTests(t, cp, revision)
		pin := waitingReportPin(cp)
		require.NotNil(t, pin)
		setAside := &genhighbay.SetAsideChangePayload{
			Agreement: saved.Targets[0].Agreements[0].reference(),
			From: genhighbay.NewAgreementPlacementCurrentTarget(&genhighbay.AgreementPlacementBranchCurrentTarget{
				TargetID: genhighbay.BuildTargetID(saved.Targets[0].ID),
			}),
		}
		staging := filepath.Join(cp.cards.dir, openBuildStagingFile)
		require.NoError(t, os.Mkdir(staging, 0o700))
		_, err := cp.SetAsideChange(owner, setAside)
		require.Error(t, err)
		assert.Equal(t, testsReported, mustOpenBuildFile(t, cp).TestWriter.State)
		assert.NoError(t, pin.Check(), "a failed placement keeps the waiting copy")
		require.NoError(t, os.Remove(staging))
		effect, err := cp.SetAsideChange(owner, setAside)
		require.NoError(t, err)
		assert.Equal(t, "ended", effect.Build)
		assert.Error(t, pin.Check(), "the ended report no longer holds the folder")
		assert.Nil(t, waitingReportPin(cp))
	})
	assert.Zero(t, tests.checked())
}

// reportWhileCopyTurnIsHeld runs submit while the test holds the Tester's
// working-copy turn, so the checker cannot take the report's copy before
// submit returns, and returns the copy the report then waits with.
func reportWhileCopyTurnIsHeld(t *testing.T, cp *ControlPlane, submit func()) *testwriter.CopyPin {
	t.Helper()
	select {
	case cp.workingCopyTurn <- struct{}{}:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the report fixture did not get the working copy turn")
	}
	defer func() { <-cp.workingCopyTurn }()
	submit()
	return waitingReportPin(cp)
}

// waitingReportPin returns the copy the waiting report holds, or nil.
func waitingReportPin(cp *ControlPlane) *testwriter.CopyPin {
	cp.reports.copies.mu.Lock()
	defer cp.reports.copies.mu.Unlock()
	return cp.reports.copies.pin
}

// replaceTesterCopy moves the Tester's folder away and puts a new folder at
// its path holding the same .git link, which Git reads as the same copy.
func replaceTesterCopy(t *testing.T, folder string, link []byte) {
	t.Helper()
	require.NoError(t, os.Rename(folder, filepath.Join(t.TempDir(), "original")))
	require.NoError(t, os.Mkdir(folder, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(folder, ".git"), link, 0o644))
}

// checkTesterCopyAgain is the owner's Check again on review, retried while
// the report checker briefly holds the copy.
func checkTesterCopyAgain(t *testing.T, cp *ControlPlane, review *workingCopyReview) error {
	t.Helper()
	user := asCaller("alice@example.com", CallerUser)
	check := &genhighbay.CheckBuildWorkingCopyPayload{
		TargetID: genhighbay.BuildTargetID(review.TargetID), ReviewID: review.Evidence.ID,
	}
	var err error
	require.Eventually(t, func() bool {
		_, err = cp.CheckBuildWorkingCopy(user, check)
		return err == nil || !strings.Contains(err.Error(), "copy is in use")
	}, 10*time.Second, 20*time.Millisecond)
	return err
}
