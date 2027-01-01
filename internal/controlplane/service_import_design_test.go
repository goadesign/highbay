// This file exercises the authority to evaluate a committed service design.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRepositoryBriefChecksUnindexedDesign uses real generation and a check
// command fixture. The first host evaluation records itself and fails. Only an
// owner retry can complete the check, and it must read the original commit.
func TestRepositoryBriefChecksUnindexedDesign(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the staged Go generator")
	}

	daemon := newFakeCheckGo(t)

	repo := realTempDir(t)
	evaluations := t.TempDir()
	first := filepath.Join(evaluations, "first")
	completed := filepath.Join(evaluations, "completed")
	const sensitive = "fixture-sensitive-inventory-output"
	files := studioTwoServiceModule(t)
	const originalModel = "diagram/model/model.go"
	files["design/architecture/model.go"] = files[originalModel]
	delete(files, originalModel)
	files["design/design.go"] = strings.ReplaceAll(
		files["design/design.go"], "example.com/studiobuild/diagram/model", "example.com/studiobuild/design/architecture",
	)
	files["design/probe.go"] = fmt.Sprintf(`package design
import "os"
func init() {
	if err := os.Mkdir(%q, 0700); err == nil { panic(%q) }
	if err := os.Mkdir(%q, 0700); err != nil { panic("the completed design ran again") }
}
`, first, sensitive, completed)
	const source = "services/legacy/handler_test.go"
	files[source] = "package legacy\n"
	// A design directory remains design source even when no service implements
	// its runtime in that folder. Only the unowned runtime file needs review.
	files["services/legacy/design/notes.go"] = "package design\n"
	writeWorkspaceFiles(t, repo, files)
	require.NoError(t, initCommittedFixtureGit(repo))
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	assert.Empty(t, adoptionTestGit(t, repo, "log", "--all", "--format=%H", "--", importguard.InventoryPath))
	team := testTeamBinding()
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: daemon.checkHelper(t), CheckTimeout: 2 * time.Minute,
	}
	cp := newControlPlane(t, opts)
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: "guide", Kind: CallerGuide})
	check, err := cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: commit})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Equal(t, "passed", view.Adoption.Baseline.State)
	// The tests authorize no dependency check, and without an inventory only
	// the design can show the imports, so the person's Start comes first. The
	// step names the design run that Start also authorizes.
	require.Equal(t, genhighbay.WorkspaceNextAction("prepare_service_imports"), view.Adoption.NextAction)
	brief, err := testchange.OpenedRequest(cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Add health reports."}))
	require.NoError(t, err)
	assert.Equal(t, "person", brief.NextAction.Actor)
	assert.ErrorContains(t, cp.SendBriefToArchitect(user, &genhighbay.SendBriefToArchitectPayload{
		ChangeID: brief.ChangeID,
	}), "finish repository setup")
	assert.NoDirExists(t, first)

	// An older server assumed the linked model was absent because diagram/
	// did not exist. Its queued request names no checkout, so it has no
	// permission to check dependencies or run the design, even after Highbay
	// checks the old commit.
	stored, found, err := cp.cards.loadBrief(brief.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	stored.Delivery = queuedRepositoryDelivery(commit, genhighbay.AdoptionService{})
	require.NoError(t, cp.cards.replaceBriefManifest(stored))
	saved, err := cp.cards.loadAdoption()
	require.NoError(t, err)
	saved.ImportScan = legacyNoServiceDesign
	operationDir := filepath.Join(cp.checkWorkDir, check.OpID)
	require.NoError(t, (serviceImportScan{Outcome: saved.ImportScan}).save(openTestEvidenceRoot(t, operationDir)))
	require.NoError(t, cp.cards.saveAdoption(saved))
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	cp.work.wait(checkWork)
	reopened, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Equal(t, genhighbay.WorkspaceNextAction("prepare_service_imports"), reopened.Adoption.NextAction)
	assert.Equal(t, view.Adoption.Baseline, reopened.Adoption.Baseline)
	scan, err := readServiceImports(operationDir)
	require.NoError(t, err)
	assert.Equal(t, needsDesignInventory, scan.Outcome)
	assert.NoDirExists(t, first)
	assert.NotContains(t, team.Service.(*teamServiceFixture).calls, "wake:"+brief.ChangeID)
	// Another module's permission at the same commit cannot start generation.
	_, target, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	other := target
	other.Inode++
	stored.Delivery.DesignTarget = &other
	require.NoError(t, cp.cards.replaceBriefManifest(stored))
	cp.advanceRepositoryBriefs(user, commit, "")
	cp.work.wait(checkWork)
	assert.NoDirExists(t, first)

	// A browser disconnect does not cancel the accepted check. An
	// uncommitted fix cannot make the existing finding disappear.
	require.NoError(t, os.Remove(filepath.Join(repo, source)))
	request := &genhighbay.StartSavedRepositoryBriefPayload{Progress: "start", ChangeID: brief.ChangeID, Commit: commit}
	browser, cancel := context.WithCancel(user)
	_, err = cp.StartSavedRepositoryBrief(browser, request)
	cancel()
	require.NoError(t, err)
	cp.work.wait(checkWork)
	require.DirExists(t, first)
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	cp.work.wait(checkWork)
	failed, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Equal(t, genhighbay.WorkspaceNextAction("retry_service_imports"), failed.Adoption.NextAction)
	require.NotNil(t, failed.Adoption.ImportCheckFailure)
	assert.Contains(t, failed.Adoption.ImportCheckFailure.Message, "evaluating the design and generating files")
	assert.Contains(t, failed.Adoption.ImportCheckFailure.Message, "Commit any fixes to the design module.")
	assert.NotContains(t, failed.Adoption.ImportCheckFailure.Message, "panic")
	assert.NotContains(t, failed.Adoption.ImportCheckFailure.Message, sensitive)
	assert.NotContains(t, failed.Adoption.ImportCheckFailure.Message, first)
	assert.Equal(t, view.Adoption.Baseline, failed.Adoption.Baseline)
	adoptionTestGit(t, repo, "switch", "-c", "other")
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "New commit")
	_, err = cp.StartSavedRepositoryBrief(user, request)
	require.ErrorContains(t, err, "The project commit changed.")
	adoptionTestGit(t, repo, "switch", "-")
	retry, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, "start", offeredActions(retry.Actions))
	action, err := cp.NextArchitectTask(guide)
	require.NoError(t, err)
	assert.Empty(t, action)

	// An older request can have a failed Architect notice independently of
	// the boundary check. Save the retry, then reopen before dispatching it.
	stored, found, err = cp.cards.loadBrief(brief.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	stored.Delivery.State = "retry"
	require.NoError(t, cp.cards.replaceBriefManifest(stored))
	delivery := queuedRepositoryDelivery(request.Commit, request.Service)
	_, started, err := cp.setSavedRepositoryScope(user, request.ChangeID, delivery, nil)
	require.NoError(t, err)
	require.Equal(t, startFirstUse, started)
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	cp.work.wait(checkWork)
	ready, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Nil(t, ready.Adoption.ImportCheckFailure)
	require.Equal(t, genhighbay.WorkspaceNextAction("review_service_imports"), ready.Adoption.NextAction)
	require.NotNil(t, ready.Adoption.ServiceImports)
	assert.Equal(t, 1, ready.Adoption.ServiceImports.Total)
	require.DirExists(t, completed)
	// Replay a stop after writing the operation's findings and before saving
	// the workspace summary. The saved findings must settle the same review.
	saved, err = cp.cards.loadAdoption()
	require.NoError(t, err)
	saved.ImportScan = needsDesignInventory
	saved.ServiceImports = nil
	require.NoError(t, cp.cards.saveAdoption(saved))
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	cp.work.wait(checkWork)
	replayed, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Equal(t, ready.Adoption, replayed.Adoption)
	out, err := cp.ReadCheckOutput(user, &genhighbay.ReadCheckOutputPayload{OpID: &check.OpID})
	require.NoError(t, err)
	assert.Contains(t, out.Text, source)
	assert.NoFileExists(t, filepath.Join(repo, importguard.InventoryPath))
	assert.Len(t, daemon.recorded(), 3)
	// The start told the Architect while the design ran, seconds before that
	// check failed; neither the failure nor the restarts told it again.
	teamCalls := team.Service.(*teamServiceFixture)
	assert.Equal(t, 1, slicesCount(teamCalls.calls, "wake:"+brief.ChangeID))
	request.Strategy = new(genhighbay.RepositoryStrategy("leave_as_is"))
	_, err = cp.StartSavedRepositoryBrief(user, request)
	require.NoError(t, err)
	cp.work.wait(checkWork)
	assert.Equal(t, 1, slicesCount(teamCalls.calls, "wake:"+brief.ChangeID), "keeping the imports does not resend an unconfirmed notice")
	kept, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, "retry", offeredActions(kept.Actions))
	require.NoError(t, cp.SendBriefToArchitect(user, &genhighbay.SendBriefToArchitectPayload{ChangeID: brief.ChangeID}))
	assert.Equal(t, 2, slicesCount(teamCalls.calls, "wake:"+brief.ChangeID), "the owner can still retry the first notice")
	approved, err := cp.approvedServiceImports(user, repo, "", string(commit))
	require.NoError(t, err, "review evidence carries into Build without a committed inventory")
	require.Len(t, approved, 1)
	assert.Equal(t, source, approved[0].File)
	assert.Equal(t, importguard.RuleUnknownService, approved[0].Rule)
}

// TestRepositoryBriefReusesConfirmedAbsenceOfBoundaries checks the result
// of evaluating a modular design whose linked Model binds no services. If
// Highbay reopens after saving the operation but before the workspace summary,
// it finishes the request using that result without running the design again.
func TestRepositoryBriefReusesConfirmedAbsenceOfBoundaries(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the staged Go generator")
	}
	daemon := newFakeCheckGo(t)
	repo := realTempDir(t)
	evaluated := filepath.Join(t.TempDir(), "evaluated")
	files := studioTwoServiceModule(t)
	files["diagram/model/model.go"] = "package model\nimport _ \"goa.design/model/dsl\"\n"
	files["design/probe.go"] = fmt.Sprintf(`package design
import "os"
func init() {
	if err := os.Mkdir(%q, 0700); err != nil { panic("the design ran again") }
}
`, evaluated)
	writeWorkspaceFiles(t, repo, files)
	require.NoError(t, initCommittedFixtureGit(repo))
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	team := testTeamBinding()
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: daemon.checkHelper(t), CheckTimeout: 2 * time.Minute,
	}
	cp := newControlPlane(t, opts)
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: "guide", Kind: CallerGuide})
	check, err := cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: commit})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	brief, err := testchange.OpenedRequest(cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Add health reports."}))
	require.NoError(t, err)
	assert.NoDirExists(t, evaluated)

	_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
		ChangeID: brief.ChangeID, Commit: commit,
	})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	require.DirExists(t, evaluated)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.EqualValues(t, "send_request", view.Adoption.NextAction)
	assert.Nil(t, view.Adoption.ServiceImports)
	saved, err := cp.cards.loadAdoption()
	require.NoError(t, err)
	require.Equal(t, noServiceBoundaries, saved.ImportScan)
	operationDir := filepath.Join(cp.checkWorkDir, check.OpID)
	completed, err := readServiceImports(operationDir)
	require.NoError(t, err)
	require.Equal(t, noServiceBoundaries, completed.Outcome)

	saved.ImportScan = needsDesignInventory
	require.NoError(t, cp.cards.saveAdoption(saved))
	require.NoError(t, cp.Close())
	reopened := newControlPlane(t, opts)
	reopened.work.wait(checkWork)
	view, err = reopened.GetWorkspace(user)
	require.NoError(t, err)
	require.EqualValues(t, "send_request", view.Adoption.NextAction)
	assert.Nil(t, view.Adoption.ServiceImports)
	settled, err := reopened.cards.loadAdoption()
	require.NoError(t, err)
	assert.Equal(t, noServiceBoundaries, settled.ImportScan)
}

// TestServiceCheckFailureKeepsTheStep explains an ordinary service check failure.
func TestServiceCheckFailureKeepsTheStep(t *testing.T) {
	expired, cancel := context.WithDeadlineCause(t.Context(), time.Now().Add(-time.Second), errCheckTimeLimit)
	t.Cleanup(cancel)
	const step = "Code generation failed while compiling the design. Commit any fixes to the design module."
	assert.Equal(t, "The service boundary check timed out.", serviceCheckFailure(expired, step))
	assert.Equal(t, step, serviceCheckFailure(t.Context(), step))
}

// TestServiceImportSettlementReleasesTheOperation checks the boundary a
// queued request reaches after a finished service check unlocks the cards.
// It must find the slot and the operation directory free together.
func TestServiceImportSettlementReleasesTheOperation(t *testing.T) {
	cp := newControlPlane(t, Options{})
	dir := realTempDir(t)
	lock, held, err := lockCheckOperation(dir)
	require.NoError(t, err)
	require.False(t, held)
	require.NotNil(t, lock)
	t.Cleanup(func() {
		if lock != nil {
			assert.NoError(t, releaseCheckLock(lock))
		}
	})
	scan := serviceImportScan{
		Outcome: needsDesignInventory, Generation: &serviceImportGeneration{ID: newOperationID(), StartedAt: time.Now().UTC()},
	}
	require.NoError(t, scan.saveLocked(lock))
	opID := newOperationID()
	cp.mu.Lock()
	cp.activeAdoptionBaseline = opID
	cp.mu.Unlock()
	settling := lock
	lock = nil
	// No request owns the old checkout now. Its stopped commands make it
	// safe to release both locks even though no result can be saved.
	require.Error(t, cp.settleDesignImports(t.Context(), adoptionTarget{}, opID, settling,
		serviceImportScan{}, "", context.Canceled))

	cp.mu.Lock()
	defer cp.mu.Unlock()
	require.Empty(t, cp.activeAdoptionBaseline)
	next, held, err := lockCheckOperation(dir)
	require.NoError(t, err)
	require.False(t, held, "the next admission cannot be left waiting on a completed check")
	require.NotNil(t, next)
	require.NoError(t, releaseCheckLock(next))
}

// TestServiceCheckKeepsItsStopAcrossShutdown proves the operation's own scan
// prevents a saved request, a different commit, or reopening from losing an
// unconfirmed service check even when the adoption record cannot be saved.
func TestServiceCheckKeepsItsStopAcrossShutdown(t *testing.T) {
	t.Parallel()
	checkGo := newFakeCheckGo(t)
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, studioTwoServiceModule(t))
	require.NoError(t, initCommittedFixtureGit(repo))
	commit := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	team := testTeamBinding()
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: checkGo.checkHelper(t), CheckTimeout: 2 * time.Minute,
	}
	cp := newControlPlane(t, opts)
	user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	check, err := cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: commit})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	accepted, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Equal(t, "passed", accepted.Adoption.Baseline.State)
	_, target, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	// The person's Start passes the dependency check before the boundary
	// check starts.
	checks, err := cp.cards.loadAdoption()
	require.NoError(t, err)
	checks.Dependencies = &adoptionDependencies{
		Target: target, Policy: cp.moduleFloorPolicy, OpID: newOperationID(), State: "passed",
	}
	require.NoError(t, cp.cards.saveAdoption(checks))
	dir := filepath.Join(cp.checkWorkDir, check.OpID)
	lock, held, err := lockCheckOperation(dir)
	require.NoError(t, err)
	require.False(t, held)
	require.NotNil(t, lock)
	t.Cleanup(func() {
		if lock != nil {
			assert.NoError(t, releaseCheckLock(lock))
		}
	})
	started := time.Now().UTC()
	firstID := newOperationID()
	scan := serviceImportScan{Outcome: needsDesignInventory, Generation: &serviceImportGeneration{ID: firstID, StartedAt: started}}
	require.NoError(t, scan.saveLocked(lock))
	cp.mu.Lock()
	cp.activeAdoptionBaseline = check.OpID
	cp.mu.Unlock()
	scratch := filepath.Join(dir, "committed-design-test")
	require.NoError(t, os.Mkdir(scratch, 0o700))

	running, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.EqualValues(t, "checking_service_imports", running.Adoption.NextAction)
	assert.Nil(t, running.Adoption.UnconfirmedCheck)
	runningVersion, slot, err := cp.adoptionVersion(user)
	require.NoError(t, err)
	require.NotNil(t, slot, "the boundary check holds the slot")
	_, importing := slot.State.AsServiceImports()
	require.True(t, importing, "the boundary check holds the slot, without the baseline's progress")
	confirm := &genhighbay.ConfirmCheckStoppedPayload{OpID: firstID}
	require.ErrorContains(t, cp.ConfirmCheckStopped(user, confirm), "still holds its files")

	adoptionTestGit(t, repo, "switch", "-c", "another-commit")
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "Select another commit")
	other := genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD"))
	waiting, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.EqualValues(t, "wait_for_repository_check", waiting.Adoption.NextAction)
	require.NotNil(t, waiting.Adoption.RepositoryCheckWait)
	earlier, found := waiting.Adoption.RepositoryCheckWait.Reason.AsEarlierCheck()
	require.True(t, found)
	assert.Equal(t, &genhighbay.EarlierRepositoryCheck{
		Check: "service_imports", Commit: commit, ModulePath: check.ModulePath,
	}, earlier)
	assert.Nil(t, waiting.Adoption.UnconfirmedCheck)
	adoptionTestGit(t, repo, "switch", "-")

	staging := filepath.Join(cp.cards.dir, adoptionStaging)
	adoption := filepath.Join(cp.cards.dir, adoptionFile)
	before, err := os.ReadFile(adoption)
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(staging, 0o700))

	stuck := fmt.Errorf("evaluating the design: %w", &procgroup.StopError{
		PGID: 4242, Err: errors.New("the group did not empty"),
	})
	settling := lock
	lock = nil
	require.ErrorIs(t, cp.settleDesignImports(user, target, check.OpID, settling, serviceImportScan{}, "", stuck), stuck)
	after, err := os.ReadFile(adoption)
	require.NoError(t, err)
	assert.Equal(t, before, after, "the operation record keeps the stop without the adoption save")
	heldVersion, slot, err := cp.adoptionVersion(user)
	require.NoError(t, err)
	assert.Nil(t, slot, "the retained slot is waiting for the owner, so no check is named")
	assert.NotEqual(t, runningVersion, heldVersion, "the workspace refreshes when the operation stops")
	recovered, err := RecoverCheckOperations(cp.cards.dir)
	require.NoError(t, err)
	assert.True(t, recovered.InUse)
	assert.DirExists(t, scratch)

	brief, err := cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
		Progress:      "start",
		SubmissionKey: "ffb57bdd-8918-4041-8e15-8831c563671f",
		Brief:         "Add health reports.",
		Commit:        commit,
	})
	require.NoError(t, err)
	assert.Equal(t, "none", offeredActions(brief.Actions))
	cp.work.wait(checkWork)
	fixture := team.Service.(*teamServiceFixture)
	fixture.mu.Lock()
	wakes := slicesCount(fixture.calls, "wake:"+brief.ChangeID)
	fixture.mu.Unlock()
	require.Zero(t, wakes, "a request saved while confirmation is pending has no live check to announce")
	adoptionTestGit(t, repo, "switch", "another-commit")
	_, err = cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: other})
	require.Error(t, err, "a new baseline cannot hide the earlier generation")

	reopen := func() {
		t.Helper()
		require.NoError(t, cp.Close())
		cp = newControlPlane(t, opts)
		cp.work.wait(checkWork)
	}
	requireHeld := func() {
		t.Helper()
		view, err := cp.GetWorkspace(user)
		require.NoError(t, err)
		require.EqualValues(t, "confirm_check_stopped", view.Adoption.NextAction)
		require.NotNil(t, view.Adoption.UnconfirmedCheck)
		assert.Equal(t, firstID, view.Adoption.UnconfirmedCheck.OpID)
		assert.Equal(t, commit, view.Adoption.UnconfirmedCheck.Commit)
		assert.Equal(t, "service_imports", view.Adoption.UnconfirmedCheck.Check)
		assert.Equal(t, started.Format(time.RFC3339Nano), view.Adoption.UnconfirmedCheck.StartedAt)
	}
	reopen()
	requireHeld()
	assertRefused(t, cp.ConfirmCheckStopped(user, &genhighbay.ConfirmCheckStoppedPayload{OpID: check.OpID}), "conflict")
	require.Error(t, cp.ConfirmCheckStopped(user, confirm), "save refused before adoption rename")
	requireHeld()
	require.DirExists(t, scratch)
	require.NoError(t, os.Remove(staging))

	reopen()
	requireHeld()
	flushFailed := errors.New("simulated adoption directory flush failure")
	cp.mu.Lock()
	syncAdoptionDir := cp.cards.syncAdoptionDir
	cp.cards.syncAdoptionDir = func(_ string) error { return flushFailed }
	cp.mu.Unlock()
	require.ErrorIs(t, cp.ConfirmCheckStopped(user, confirm), flushFailed)
	cp.mu.Lock()
	cp.cards.syncAdoptionDir = syncAdoptionDir
	cp.mu.Unlock()
	requireHeld()
	require.DirExists(t, scratch)

	// A refused cleanup leaves the confirmed operation discoverable as well.
	receipt := filepath.Join(dir, checkScratchFile)
	require.NoError(t, os.WriteFile(receipt, []byte("damaged receipt"), 0o600))
	require.Error(t, cp.ConfirmCheckStopped(user, confirm))
	requireHeld()
	require.DirExists(t, scratch)
	require.NoError(t, os.Remove(receipt))
	require.NoError(t, cp.ConfirmCheckStopped(user, confirm))
	require.NoDirExists(t, scratch)

	adoptionTestGit(t, repo, "switch", "-")
	cp.advanceRepositoryBriefs(user, commit, "")
	cp.work.wait(checkWork)
	reopen()
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.EqualValues(t, "retry_service_imports", view.Adoption.NextAction)
	assert.Nil(t, view.Adoption.UnconfirmedCheck)
	require.NotNil(t, view.Adoption.ImportCheckFailure)
	assert.Equal(t, "The service boundary check did not finish on this commit.", view.Adoption.ImportCheckFailure.Message)
	require.Equal(t, accepted.Adoption.Baseline, view.Adoption.Baseline)
	saved, err := readServiceImports(dir)
	require.NoError(t, err)
	assert.Equal(t, needsDesignInventory, saved.Outcome)
	assert.Nil(t, saved.Generation, "confirmation and reopening start no new generation")

	// Retain a second interrupted attempt after the owner retries on the
	// same baseline. Both attempts use the same directory and start time.
	cp.mu.Lock()
	retryErr := cp.acceptDesignCheckRetry(&briefDelivery{DesignTarget: &target})
	cp.mu.Unlock()
	require.NoError(t, retryErr)
	lock, held, err = lockCheckOperation(dir)
	require.NoError(t, err)
	require.False(t, held)
	require.NotNil(t, lock)
	secondID := newOperationID()
	retryScan := serviceImportScan{Outcome: needsDesignInventory, Generation: &serviceImportGeneration{ID: secondID, StartedAt: started}}
	require.NoError(t, retryScan.saveLocked(lock))
	require.NoError(t, os.Mkdir(scratch, 0o700))
	settling = lock
	lock = nil
	require.ErrorIs(t, cp.settleDesignImports(user, target, check.OpID, settling, serviceImportScan{}, "", stuck), stuck)
	reopen()
	view, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption.UnconfirmedCheck)
	require.Equal(t, secondID, view.Adoption.UnconfirmedCheck.OpID)
	assert.NotEqual(t, firstID, secondID)
	assert.Equal(t, started.Format(time.RFC3339Nano), view.Adoption.UnconfirmedCheck.StartedAt)
	second := &genhighbay.ConfirmCheckStoppedPayload{OpID: view.Adoption.UnconfirmedCheck.OpID}
	secondAdoption, err := os.ReadFile(adoption)
	require.NoError(t, err)
	assertRefused(t, cp.ConfirmCheckStopped(user, confirm), "conflict")
	assert.DirExists(t, scratch)
	stillSaved, err := readServiceImports(dir)
	require.NoError(t, err)
	assert.Equal(t, retryScan, stillSaved)
	stillAdoption, err := os.ReadFile(adoption)
	require.NoError(t, err)
	assert.Equal(t, secondAdoption, stillAdoption)
	view, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.Adoption.UnconfirmedCheck)
	assert.Equal(t, secondID, view.Adoption.UnconfirmedCheck.OpID)
	require.NoError(t, cp.ConfirmCheckStopped(user, second))
	assert.NoDirExists(t, scratch)
	view, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.EqualValues(t, "retry_service_imports", view.Adoption.NextAction)
	assert.Nil(t, view.Adoption.UnconfirmedCheck)
	assert.Equal(t, accepted.Adoption.Baseline, view.Adoption.Baseline)
}
