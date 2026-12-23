// This file exercises the authority to evaluate a committed service design.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/procgroup"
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
	require.Equal(t, genhighbay.WorkspaceNextAction("prepare_service_imports"), view.Adoption.NextAction)
	brief, err := cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Add health reports."})
	require.NoError(t, err)
	assert.Equal(t, "person", brief.NextAction.Actor)
	assert.ErrorContains(t, cp.SendBriefToArchitect(user, &genhighbay.SendBriefToArchitectPayload{
		ChangeID: brief.ChangeID,
	}), "finish repository setup")
	assert.NoDirExists(t, first)

	// An older server stored a pass without distinguishing an unindexed
	// design from a project with no design. Its queued request has no
	// permission to run the design, even after Highbay checks the old commit.
	stored, found, err := cp.cards.loadBrief(brief.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	stored.Delivery = queuedRepositoryDelivery(commit, genhighbay.AdoptionService{})
	require.NoError(t, cp.cards.replaceBriefManifest(stored))
	saved, err := cp.cards.loadAdoption()
	require.NoError(t, err)
	saved.ImportScan = "no_inventory"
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
	request := &genhighbay.StartSavedRepositoryBriefPayload{ChangeID: brief.ChangeID, Commit: commit}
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
	assert.Contains(t, failed.Adoption.ImportCheckFailure.Message, "retry")
	assert.NotContains(t, failed.Adoption.ImportCheckFailure.Message, "panic")
	assert.NotContains(t, failed.Adoption.ImportCheckFailure.Message, sensitive)
	assert.NotContains(t, failed.Adoption.ImportCheckFailure.Message, first)
	assert.Equal(t, view.Adoption.Baseline, failed.Adoption.Baseline)
	adoptionTestGit(t, repo, "switch", "-c", "other")
	adoptionTestGit(t, repo, "commit", "--allow-empty", "-m", "New commit")
	_, err = cp.StartSavedRepositoryBrief(user, request)
	require.ErrorContains(t, err, "workspace commit changed")
	adoptionTestGit(t, repo, "switch", "-")
	retry, err := cp.ReadSubmittedBrief(user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BriefAction("start"), retry.Action)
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
	_, changed, err := cp.setSavedRepositoryScope(user, request.ChangeID, delivery, nil)
	require.NoError(t, err)
	require.True(t, changed)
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
	assert.EqualValues(t, "retry", kept.Action)
	require.NoError(t, cp.SendBriefToArchitect(user, &genhighbay.SendBriefToArchitectPayload{ChangeID: brief.ChangeID}))
	assert.Equal(t, 2, slicesCount(teamCalls.calls, "wake:"+brief.ChangeID), "the owner can still retry the first notice")
	approved, err := cp.approvedServiceImports(user, repo, "", string(commit))
	require.NoError(t, err, "review evidence carries into Build without a committed inventory")
	require.Len(t, approved, 1)
	assert.Equal(t, source, approved[0].File)
	assert.Equal(t, importguard.RuleUnknownService, approved[0].Rule)
}

// TestServiceCheckFailureNamesGoCommandsThatMayStillRun checks that a service
// check whose Go commands were not confirmed stopped says so, even when its
// time limit ended it, instead of offering an ordinary retry.
func TestServiceCheckFailureNamesGoCommandsThatMayStillRun(t *testing.T) {
	expired, cancel := context.WithDeadlineCause(t.Context(), time.Now().Add(-time.Second), errCheckTimeLimit)
	t.Cleanup(cancel)
	stuck := fmt.Errorf("reading the module's Go packages: %w", &procgroup.StopError{PGID: 4242, Err: errors.New("the group did not empty")})
	generated := "Code generation failed while compiling the design.\nCommit any fixes, then retry."
	cases := []struct {
		name    string
		ctx     context.Context
		failure error
		want    string
	}{
		{
			name: "commands that may still run after the time limit", ctx: expired, failure: stuck,
			want: "Highbay could not confirm that the service check's Go commands stopped, so it kept their files. " +
				"Make sure none of them is still running, then retry the service check.",
		},
		{
			name: "the time limit", ctx: expired, failure: context.DeadlineExceeded,
			want: "The service check timed out. Retry the check on this commit.",
		},
		{name: "the step's own explanation", ctx: t.Context(), failure: errors.New("design compile failed"), want: generated},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, serviceCheckFailure(tc.ctx, tc.failure, generated))
		})
	}
}

// TestServiceCheckKeepsItsStopAcrossShutdown settles a service check while
// the server stops, as the check's own work does after shutdown cancels it.
// Only a check whose Go commands may still run saves its failure then, and
// the next server keeps that failure instead of starting the check again.
// A report, an ordinary stop, or a replaced check's result saves nothing.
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
	guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: "guide", Kind: CallerGuide})
	check, err := cp.RunBaselineCheck(user, &genhighbay.RunBaselineCheckPayload{Commit: commit})
	require.NoError(t, err)
	cp.work.wait(checkWork)
	brief, err := cp.BeginChange(guide, &genhighbay.BeginChangePayload{Brief: "Add health reports."})
	require.NoError(t, err)
	_, target, err := cp.inspectAdoption(user)
	require.NoError(t, err)
	// The owner's saved request names this checkout, so its design may run.
	cp.mu.Lock()
	stored, found, err := cp.cards.loadBrief(brief.ChangeID)
	require.NoError(t, err)
	require.True(t, found)
	stored.Delivery = queuedRepositoryDelivery(commit, genhighbay.AdoptionService{})
	stored.Delivery.DesignTarget = &target
	require.NoError(t, cp.cards.replaceBriefManifest(stored))
	before, err := cp.cards.loadAdoption()
	cp.mu.Unlock()
	require.NoError(t, err)
	require.True(t, before.needsDesignCheck())
	require.Nil(t, before.ImportCheckFailure)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)

	cp.cancelServer()
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	dir := filepath.Join(cp.checkWorkDir, check.OpID)
	stuck := fmt.Errorf("evaluating the design: %w", &procgroup.StopError{PGID: 4242, Err: errors.New("the group did not empty")})
	for _, tc := range []struct {
		name    string
		opID    string
		scan    serviceImportScan
		failure error
	}{
		{name: "a replaced check's stop", opID: newOperationID(), failure: stuck},
		{name: "a report", opID: check.OpID, scan: serviceImportScan{Outcome: importsChecked}},
		{name: "an ordinary stop", opID: check.OpID, failure: context.Canceled},
	} {
		assert.Error(t, cp.settleDesignImports(stopped, target, tc.opID, dir, tc.scan, "", tc.failure), tc.name)
		cp.mu.RLock()
		after, err := cp.cards.loadAdoption()
		cp.mu.RUnlock()
		require.NoError(t, err)
		assert.Equal(t, before, after, "%s saves nothing while the server stops", tc.name)
	}

	err = cp.settleDesignImports(stopped, target, check.OpID, dir, serviceImportScan{}, "", stuck)
	assert.ErrorIs(t, err, stuck)
	const kept = "Highbay could not confirm that the service check's Go commands stopped, so it kept their files. " +
		"Make sure none of them is still running, then retry the service check."
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	cp.work.wait(checkWork)
	reopened, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.WorkspaceNextAction("retry_service_imports"), reopened.Adoption.NextAction)
	require.NotNil(t, reopened.Adoption.ImportCheckFailure)
	assert.Equal(t, kept, reopened.Adoption.ImportCheckFailure.Message, "the next server did not run the check again")
	assert.Equal(t, view.Adoption.Baseline, reopened.Adoption.Baseline)
}
