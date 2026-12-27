// This file tests the person's three choices for a repository request before
// its first-use checks let design start, whether the baseline tests of the
// checked-out commit have not run, fail or wait on the service import review:
// Save keeps the request without telling anyone, Plan change lets the
// Architect record the scope and outcomes without authorizing design, and
// Start authorizes design.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/repoclass"
)

type (
	// failedTestsProject is a project server on a plain Go service whose
	// baseline tests failed on the checked-out commit, with a team that
	// records each wake.
	failedTestsProject struct {
		*heldBaselineProject
		// goCommands answers the Go commands of the check helpers.
		goCommands *fakeCheckGo
	}
)

// TestSaveTellsNobodyUntilThePersonPlansOrStarts covers a Save chosen on a
// page that showed stopped checks, arriving after the tests failed. Highbay
// keeps the words and choices, runs nothing and tells no agent: on replay,
// after a restart and after the tests pass. Another choice under the same
// submission key is refused, and the Architect cannot record outcomes.
func TestSaveTellsNobodyUntilThePersonPlansOrStarts(t *testing.T) {
	p := newFailedTestsProject(t)
	save := p.request("5d0f3a51-8b5e-4c1e-9a3b-2f6f0c1d7e42", "save", "adopt_with_request")
	saved, err := p.cp.StartRepositoryBrief(p.user, save)
	require.NoError(t, err)
	id := saved.ChangeID
	want := &genhighbay.BriefDelivery{Commit: p.commit, Service: save.Service, Strategy: save.Strategy, State: "saved"}
	assert.Equal(t, want, saved.Delivery)
	assert.Equal(t, "plan", offeredActions(saved.Actions))
	assert.EqualValues(t, "brief_saved", saved.State)
	checks := len(p.goCommands.recorded())
	waits := func(when string) {
		t.Helper()
		p.cp.work.wait(checkWork)
		assert.Empty(t, p.told(id), when)
		assert.Equal(t, want, p.read(t, id).Delivery, when)
	}
	waits("after the save")

	replayed, err := p.cp.StartRepositoryBrief(p.user, save)
	require.NoError(t, err)
	assert.Equal(t, id, replayed.ChangeID)
	assert.Equal(t, want, replayed.Delivery)
	waits("after a replay")
	started := *save
	started.Progress = "start"
	_, err = p.cp.StartRepositoryBrief(p.user, &started)
	assertRefusalSays(t, err, "conflict", "already saved different input")
	waits("after a start under the same key")

	_, err = p.cp.RecordBriefOutcomes(p.guide, healthOutcomes(id))
	assertRefusalSays(t, err, "conflict", "saved this request without starting it")
	opened, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BriefNextActionKindStartRequest, opened.NextAction.Action.Kind())

	p.reopen(t)
	waits("after a restart")
	assert.Len(t, p.goCommands.recorded(), checks, "a saved request runs no check")

	p.passTests(t)
	waits("after the tests pass")
	assert.Equal(t, "start+plan", offeredActions(p.read(t, id).Actions))
}

// TestPlanLetsTheArchitectPlanButNotDesign covers Plan change on a saved
// request while the tests fail. The Architect is told once, records the
// scope and outcomes on this commit and waits; passing tests start nothing.
// The person's Start keeps what the Architect recorded and tells it to
// continue.
func TestPlanLetsTheArchitectPlanButNotDesign(t *testing.T) {
	p := newFailedTestsProject(t)
	save := p.request("9c4e2b17-3d6a-4f08-b1e5-7a2c9d0f6b83", "save", "adopt_with_request")
	saved, err := p.cp.StartRepositoryBrief(p.user, save)
	require.NoError(t, err)
	id := saved.ChangeID
	plan := &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "plan", ChangeID: id, Commit: p.commit, Service: save.Service, Strategy: save.Strategy,
	}
	planned, err := p.cp.StartSavedRepositoryBrief(p.user, plan)
	require.NoError(t, err)
	assert.True(t, planned.Delivery.Planning)
	assert.Equal(t, "none", offeredActions(planned.Actions))
	p.cp.work.wait(checkWork)
	checks := len(p.goCommands.recorded())
	assert.Equal(t, []string{"wake:" + id}, p.told(id))
	assert.Equal(t, &genhighbay.BriefDelivery{
		Commit: p.commit, Service: save.Service, Strategy: save.Strategy, State: "sent", Planning: true,
	}, p.read(t, id).Delivery)

	_, err = p.cp.StartSavedRepositoryBrief(p.user, plan)
	require.NoError(t, err)
	p.cp.work.wait(checkWork)
	assert.Equal(t, []string{"wake:" + id}, p.told(id), "a repeated plan sends no second notice")

	opened, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
	require.NoError(t, err)
	assert.EqualValues(t, 1, opened.Revision, "the plan replaced the saved scope")
	assert.Equal(t, genhighbay.BriefNextActionKindRecordOutcomes, opened.NextAction.Action.Kind())
	if checks, ok := opened.NextAction.Action.AsRecordOutcomes(); assert.True(t, ok) {
		failed, ok := checks.State.AsTestsFailed()
		if assert.True(t, ok, "the Architect plans around the failed tests") && assert.Len(t, failed.Failures, 1) {
			assert.Equal(t, [3]any{p.commit, "TestService", 1},
				[3]any{checks.Commit, failed.Failures[0].Test, failed.FailureCount})
		}
	}
	outcomes := healthOutcomes(id)
	outcomes.PreviousRevision = opened.Revision
	recorded, err := p.cp.RecordBriefOutcomes(p.guide, outcomes)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BriefNextActionKindWaitForChecks, recorded.NextAction.Action.Kind())
	assert.Len(t, p.goCommands.recorded(), checks, "a plan runs no check")

	p.passTests(t)
	assert.Equal(t, []string{"wake:" + id}, p.told(id), "passing tests authorize no design")
	assert.Equal(t, "start", offeredActions(p.read(t, id).Actions))
	waiting, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BriefNextActionKindStartRequest, waiting.NextAction.Action.Kind())
	assertRefusalSays(t, p.continueDesign(id, p.commit), "conflict", "sent no new message")
	p.cp.work.wait(checkWork)
	assert.Equal(t, []string{"wake:" + id}, p.told(id), "a Continue from an older page authorizes no design")
	_, err = p.cp.ProposeChange(p.guide, &genhighbay.ProposeChangePayload{
		ChangeID: id, Analysis: refundAnalysis("Add a health page."), OutcomesRevision: recorded.Revision,
	})
	assertRefusalSays(t, err, "conflict", "wait until they start it")

	start := *plan
	start.Progress = "start"
	_, err = p.cp.StartSavedRepositoryBrief(p.user, &start)
	require.NoError(t, err)
	p.cp.work.wait(checkWork)
	assert.Equal(t, []string{"wake:" + id, "wake-brief-ready:" + id}, p.told(id))
	assert.False(t, p.read(t, id).Delivery.Planning)
	resumed, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BriefNextActionKindContinueDesign, resumed.NextAction.Action.Kind())
}

// TestAPlanIsOutlinedAfterItsTestsPass covers a plan whose commit's tests pass
// before the Architect opens it, so nothing recorded the scope and outcomes
// the plan promised for that commit: none at all, or only for the commit an
// earlier plan named. The Architect, or one launched later, is told to record
// them for the planned commit, and design still waits for the person's Start.
func TestAPlanIsOutlinedAfterItsTestsPass(t *testing.T) {
	for _, test := range []struct {
		name string
		plan func(t *testing.T, p *failedTestsProject) (string, genhighbay.RepositoryCommit)
	}{
		{
			name: "no outcomes yet",
			plan: func(t *testing.T, p *failedTestsProject) (string, genhighbay.RepositoryCommit) {
				planned, err := p.cp.StartRepositoryBrief(p.user,
					p.request("6e2a9d14-7c3b-4f85-a0d2-9b1e5f7c3a60", "plan", "adopt_with_request"))
				require.NoError(t, err)
				return planned.ChangeID, p.commit
			},
		},
		{
			name: "outcomes for an earlier planned commit",
			plan: func(t *testing.T, p *failedTestsProject) (string, genhighbay.RepositoryCommit) {
				plan := p.request("0b7d3e95-2a6c-4f18-9d4e-c1a8f6b2e073", "plan", "adopt_with_request")
				planned, err := p.cp.StartRepositoryBrief(p.user, plan)
				require.NoError(t, err)
				p.cp.work.wait(checkWork)
				_, err = p.cp.RecordBriefOutcomes(p.guide, healthOutcomes(planned.ChangeID))
				require.NoError(t, err)
				adoptionTestGit(t, p.opts.WorkspaceDir, "commit", "--allow-empty", "-m", "Try a fix")
				next := genhighbay.RepositoryCommit(adoptionTestGit(t, p.opts.WorkspaceDir, "rev-parse", "HEAD"))
				_, err = p.cp.RunBaselineCheck(p.user, &genhighbay.RunBaselineCheckPayload{Commit: next})
				require.NoError(t, err)
				p.cp.work.wait(checkWork)
				_, err = p.cp.StartSavedRepositoryBrief(p.user, &genhighbay.StartSavedRepositoryBriefPayload{
					Progress: "plan", ChangeID: planned.ChangeID, Commit: next, Service: plan.Service, Strategy: plan.Strategy,
				})
				require.NoError(t, err)
				return planned.ChangeID, next
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newFailedTestsProject(t)
			id, commit := test.plan(t, p)
			p.cp.work.wait(checkWork)
			p.passTests(t)
			checks := len(p.goCommands.recorded())

			task, err := p.cp.NextArchitectTask(p.guide)
			require.NoError(t, err)
			assert.Equal(t, ArchitectTask{Kind: ArchitectBrief, ChangeID: id}, task, "a newly launched Architect gets the plan")
			opened, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
			require.NoError(t, err)
			assert.Equal(t, "architect", opened.NextAction.Actor)
			if plan, ok := opened.NextAction.Action.AsPlanRequest(); assert.True(t, ok, "the Architect records what the plan promised") {
				assert.Equal(t, commit, plan.Commit)
			}
			outcomes := healthOutcomes(id)
			outcomes.PreviousRevision = opened.Revision
			recorded, err := p.cp.RecordBriefOutcomes(p.guide, outcomes)
			require.NoError(t, err)
			assert.Equal(t, genhighbay.BriefNextActionKindStartRequest, recorded.NextAction.Action.Kind())
			assert.Len(t, p.goCommands.recorded(), checks, "outlining a plan runs no check")
		})
	}
}

// TestPlanKeepsAnEarlierStart covers Plan change on a request the person
// already started on this commit, which waits for the tests to pass. The
// Architect is told now, and the start stays authorized: once the tests
// pass, the request continues without another choice.
func TestPlanKeepsAnEarlierStart(t *testing.T) {
	p := newFailedTestsProject(t)
	start := p.request("1e7b9f40-6c2d-4a85-8f13-d4b0a6e5c297", "start", "adopt_with_request")
	started, err := p.cp.StartRepositoryBrief(p.user, start)
	require.NoError(t, err)
	id := started.ChangeID
	p.cp.work.wait(checkWork)
	assert.Empty(t, p.told(id), "a start waits for passing tests")
	assert.Equal(t, "plan", offeredActions(p.read(t, id).Actions))

	_, err = p.cp.StartSavedRepositoryBrief(p.user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "plan", ChangeID: id, Commit: p.commit, Service: start.Service, Strategy: start.Strategy,
	})
	require.NoError(t, err)
	p.cp.work.wait(checkWork)
	assert.Equal(t, []string{"wake:" + id}, p.told(id))
	assert.Equal(t, &genhighbay.BriefDelivery{
		Commit: p.commit, Service: start.Service, Strategy: start.Strategy, State: "sent",
	}, p.read(t, id).Delivery, "the start stays authorized")
	_, err = p.cp.RecordBriefOutcomes(p.guide, healthOutcomes(id))
	require.NoError(t, err)

	p.passTests(t)
	assert.Equal(t, []string{"wake:" + id, "wake-brief-ready:" + id}, p.told(id))
}

// TestPlanIsRefusedWhenItNoLongerHolds covers the refusals of Plan change: a
// request that migrates first plans only after the tests pass, and a plan
// while the owner must first run a fresh check, or for a commit the checkout
// has since left, is refused for a new and for a saved request. A refusal
// saves and tells nothing; Save keeps migrate_first.
func TestPlanIsRefusedWhenItNoLongerHolds(t *testing.T) {
	p := newFailedTestsProject(t)
	migrate := p.request("3a8d5c62-0f4b-4e97-a2c1-6b9e7f0d4a15", "plan", "migrate_first")
	_, err := p.cp.StartRepositoryBrief(p.user, migrate)
	assertRefusalSays(t, err, "unprocessable", "migrates first")
	migrate.Progress = "save"
	migrating, err := p.cp.StartRepositoryBrief(p.user, migrate)
	require.NoError(t, err)
	assert.Equal(t, migrate.Strategy, p.read(t, migrating.ChangeID).Delivery.Strategy)
	assert.Equal(t, "none", offeredActions(migrating.Actions))
	save := p.request("7f2c0e98-4b1a-4d63-9e5f-0a8b3c6d2e71", "save", "adopt_with_request")
	saved, err := p.cp.StartRepositoryBrief(p.user, save)
	require.NoError(t, err)

	// Before anything else runs on this commit, the owner must run a fresh
	// check: neither a new request nor the saved one can plan.
	checks, err := p.cp.cards.loadAdoption()
	require.NoError(t, err)
	checks.Baseline.State, checks.Baseline.Verdict = "cleanup_unverified", new(genhighbay.BaselineVerdict("tests_failed"))
	require.NoError(t, p.cp.cards.saveAdoption(checks))
	unchecked := p.request("9b4e2d71-6a3c-4f85-8e10-2c7d5a9f3b64", "plan", "adopt_with_request")
	_, err = p.cp.StartRepositoryBrief(p.user, unchecked)
	assertRefusalSays(t, err, "conflict", "the checks of this commit changed")
	_, err = p.cp.StartSavedRepositoryBrief(p.user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "plan", ChangeID: saved.ChangeID, Commit: p.commit, Service: save.Service, Strategy: save.Strategy,
	})
	assertRefusalSays(t, err, "conflict", "the checks of this commit changed")
	_, err = p.cp.ReadSubmittedBrief(p.user, &genhighbay.ReadSubmittedBriefPayload{
		ChangeID: briefIdentity(p.cp.team.Owner, "browser", unchecked.SubmissionKey, 0),
	})
	assertRefusalSays(t, err, "not_found", "")

	adoptionTestGit(t, p.opts.WorkspaceDir, "commit", "--allow-empty", "-m", "Try a fix")
	_, err = p.cp.StartSavedRepositoryBrief(p.user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "plan", ChangeID: saved.ChangeID, Commit: p.commit, Service: save.Service, Strategy: save.Strategy,
	})
	assertRefusalSays(t, err, "conflict", "The project commit changed")
	assert.EqualValues(t, "saved", p.read(t, saved.ChangeID).Delivery.State)
	stale := p.request("c5e1a7d3-2f90-4b68-8d4e-1b7a0f3c9e26", "plan", "adopt_with_request")
	_, err = p.cp.StartRepositoryBrief(p.user, stale)
	assertRefusalSays(t, err, "conflict", "The project commit changed")
	stale.Commit = genhighbay.RepositoryCommit(adoptionTestGit(t, p.opts.WorkspaceDir, "rev-parse", "HEAD"))
	stale.Progress = "save"
	_, err = p.cp.StartRepositoryBrief(p.user, stale)
	require.NoError(t, err, "the refused plan saved nothing under its key")
	p.cp.work.wait(checkWork)
	assert.Empty(t, p.told(migrating.ChangeID))
	assert.Empty(t, p.told(saved.ChangeID))
}

// TestAFailedPlanNoticeIsRetriedWhileTheTestsFail covers a plan whose notice
// Highbay could not confirm. While the tests still fail, the request offers a
// retry, and the person's retry tells the Architect without authorizing
// design.
func TestAFailedPlanNoticeIsRetriedWhileTheTestsFail(t *testing.T) {
	p := newFailedTestsProject(t)
	p.setWakeErr(errors.New("the Architect was offline"))
	plan := p.request("2c7e9f14-6a3b-4d58-b1e0-8f4a2d6c9e37", "plan", "adopt_with_request")
	planned, err := p.cp.StartRepositoryBrief(p.user, plan)
	require.NoError(t, err)
	id := planned.ChangeID
	p.cp.work.wait(checkWork)
	unconfirmed := p.read(t, id)
	assert.Equal(t, [3]any{"retry", "retry", true},
		[3]any{offeredActions(unconfirmed.Actions), unconfirmed.Delivery.State, unconfirmed.Delivery.Planning})

	p.setWakeErr(nil)
	require.NoError(t, p.cp.SendBriefToArchitect(p.user, &genhighbay.SendBriefToArchitectPayload{ChangeID: id}))
	assert.Equal(t, []string{"wake:" + id, "wake:" + id}, p.told(id))
	sent := p.read(t, id)
	assert.Equal(t, [3]any{"none", "sent", true},
		[3]any{offeredActions(sent.Actions), sent.Delivery.State, sent.Delivery.Planning})
}

// TestStartAfterAPlanSendsOnlyAMissingNotice covers the person's choice, once
// the tests pass, on a plan the Architect has not read yet. A plan notice
// Highbay sent needs no second one. A plan whose notice Highbay could not
// confirm offers its Retry beside Start: the retry sends that notice and
// starts nothing, and a Start sends it with the start.
func TestStartAfterAPlanSendsOnlyAMissingNotice(t *testing.T) {
	cases := []struct {
		name string
		// wakeErr fails the plan's notice.
		wakeErr error
		// offered is what the request offers once the tests pass.
		offered string
		// retry has the person retry the plan's notice instead of starting.
		retry bool
		// notices is how many notices the Architect was sent once the start
		// or retry is handled.
		notices int
	}{
		{name: "a sent notice", offered: "start", notices: 1},
		{name: "a notice Highbay could not confirm", wakeErr: errors.New("the Architect was offline"), offered: "start+retry", notices: 2},
		{
			name: "a retried notice Highbay could not confirm", wakeErr: errors.New("the Architect was offline"),
			offered: "start+retry", retry: true, notices: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newFailedTestsProject(t)
			p.setWakeErr(tc.wakeErr)
			plan := p.request("4d9a1c73-8e2f-4b06-a5d1-6c3e0f7b2a94", "plan", "adopt_with_request")
			planned, err := p.cp.StartRepositoryBrief(p.user, plan)
			require.NoError(t, err)
			id := planned.ChangeID
			p.cp.work.wait(checkWork)
			p.setWakeErr(nil)

			p.passTests(t)
			assert.Equal(t, tc.offered, offeredActions(p.read(t, id).Actions))
			if tc.retry {
				require.NoError(t, p.cp.SendBriefToArchitect(p.user, &genhighbay.SendBriefToArchitectPayload{ChangeID: id}))
				p.cp.work.wait(checkWork)
				assert.Equal(t, slices.Repeat([]string{"wake:" + id}, tc.notices), p.told(id))
				retried := p.read(t, id)
				assert.Equal(t, [3]any{"start", "sent", true},
					[3]any{offeredActions(retried.Actions), retried.Delivery.State, retried.Delivery.Planning})
				return
			}
			_, err = p.cp.StartSavedRepositoryBrief(p.user, &genhighbay.StartSavedRepositoryBriefPayload{
				Progress: "start", ChangeID: id, Commit: p.commit, Service: plan.Service, Strategy: plan.Strategy,
			})
			require.NoError(t, err)
			p.cp.work.wait(checkWork)
			assert.Equal(t, slices.Repeat([]string{"wake:" + id}, tc.notices), p.told(id))
			started := p.read(t, id)
			assert.Equal(t, [3]any{"none", "sent", false},
				[3]any{offeredActions(started.Actions), started.Delivery.State, started.Delivery.Planning})
		})
	}
}

// TestStartAfterAPlanRunsTheFirstTests covers a plain Go service whose tests
// have not run yet: the person plans a request, then starts it on the same
// commit. The start runs the baseline, which the plan did not, and the
// Architect hears of the request once: its unread plan notice covers a start
// to design. A start that migrates first also tells the Architect once about
// the separate migration and holds the request. A record an earlier server
// saved as told before its migration was waits for the person's Continue,
// which tells the Architect once about the migration and keeps the hold.
func TestStartAfterAPlanRunsTheFirstTests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		strategy genhighbay.RepositoryStrategy
		// earlier rewrites the started request while its baseline runs, as an
		// earlier server saved it: told, while its migration's notice waits.
		earlier bool
	}{
		{name: "a start to design", strategy: "adopt_with_request"},
		{name: "a start that migrates first", strategy: "migrate_first"},
		{name: "a migration an earlier server saved as told", strategy: "migrate_first", earlier: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newHeldBaselineProject(t)
			service := genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."})
			planned, err := p.cp.StartRepositoryBrief(p.user, &genhighbay.StartRepositoryBriefPayload{
				Progress: "plan", SubmissionKey: "2c7a9e41-6b3d-4f18-8e05-9d1b4a6c3f27", Brief: "Add a health page.",
				Attachments: []*genhighbay.TeamMessageAttachment{}, Commit: p.commit, Service: service,
				Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
			})
			require.NoError(t, err)
			id := planned.ChangeID
			p.cp.work.wait(checkWork)
			require.Equal(t, 1, p.wakes("wake:"+id))

			_, err = p.cp.StartSavedRepositoryBrief(p.user, &genhighbay.StartSavedRepositoryBriefPayload{
				Progress: "start", ChangeID: id, Commit: p.commit, Service: service, Strategy: new(tc.strategy),
			})
			require.NoError(t, err)
			p.awaitStart(t)
			if tc.earlier {
				// An earlier server copied the plan's told state onto the start.
				func() {
					p.cp.mu.Lock()
					defer p.cp.mu.Unlock()
					earlier, found, err := p.cp.cards.loadBrief(id)
					require.NoError(t, err)
					require.True(t, found)
					earlier.Delivery.State = "sent"
					require.NoError(t, p.cp.cards.replaceBriefManifest(earlier))
				}()
			}
			p.pass()
			assert.Equal(t, 1, p.wakes("wake:"+id), "the plan's notice covers the start")
			assert.Zero(t, p.wakes("wake-brief-ready:"+id))
			started, found, err := p.cp.cards.loadBrief(id)
			require.NoError(t, err)
			require.True(t, found)
			if tc.strategy != "migrate_first" {
				assert.Zero(t, p.wakes("wake-migration"))
				assert.Equal(t, "sent", started.Delivery.State)
				assert.Equal(t, "none", offeredActions(p.read(t, id).Actions))
				return
			}
			if tc.earlier {
				assert.Zero(t, p.wakes("wake-migration"), "the earlier record waits for the person")
				assertMigrationBriefAction(t, p.cp, p.user, id, "continue")
				require.NoError(t, p.cp.ContinueRepositoryDesign(p.user, &genhighbay.ContinueRepositoryDesignPayload{
					ChangeID: id, Commit: p.commit,
				}))
			} else {
				assert.Equal(t, "queued", started.Delivery.State, "the request waits for its migration")
			}
			assert.Equal(t, 1, p.wakes("wake-migration"))
			_, err = p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
			assertRefusalSays(t, err, "unprocessable", "waiting for its repository migration")
		})
	}
}

// TestADamagedSavedRequestIsRefusedOnRead covers saved choices that Highbay
// never writes: a button the person chose without the repository scope it was
// chosen for, and a negative scope revision. Reading the request refuses
// either, so no step acts on choices that are not there.
func TestADamagedSavedRequestIsRefusedOnRead(t *testing.T) {
	t.Parallel()
	team := testTeamBinding()
	cp := newControlPlane(t, Options{Team: team})
	cases := []struct {
		name string
		// damage changes an intact saved request before it is written.
		damage func(*briefRecord)
		// refusal is the read's error, or "" when the request reads.
		refusal string
	}{
		{name: "an intact saved request", damage: func(*briefRecord) {}},
		{name: "a button without its scope", damage: func(brief *briefRecord) { brief.OriginalSubmission.Scope = nil },
			refusal: "decode original request progress: no repository scope"},
		{name: "a negative scope revision", damage: func(brief *briefRecord) { brief.ScopeRevision = -1 },
			refusal: "decode brief: negative scope revision"},
	}
	for i, tc := range cases {
		id := fmt.Sprintf("saved-request-%d", i)
		brief := briefRecord{
			ChangeID: id, Owner: team.Owner, SubmissionKey: id, Brief: "Add a health page.",
			SubmittedAt: time.Now().UTC(), Attachments: []briefAttachment{},
			OriginalSubmission: &briefSubmissionScope{
				Scope: &briefRepositoryScope{Commit: "1111111111111111111111111111111111111111"}, Progress: "save",
			},
		}
		tc.damage(&brief)
		require.NoError(t, cp.cards.saveBrief(brief, nil), tc.name)
		_, found, err := cp.cards.loadBrief(id)
		if tc.refusal == "" {
			assert.NoError(t, err, tc.name)
			assert.True(t, found, tc.name)
			continue
		}
		assert.EqualError(t, err, tc.refusal, tc.name)
	}
}

// TestStartOnTheRepairedCommitRechecksThePlan covers the commit that fixes the
// tests. The person starts the planned request there, which replaces its
// scope: a report prepared on the earlier scope is refused, even with the same
// words, and the Architect records the scope and outcomes on the repaired
// commit before it may propose. A lost reply to that report replays.
func TestStartOnTheRepairedCommitRechecksThePlan(t *testing.T) {
	p := newFailedTestsProject(t)
	plan := p.request("8b3f6d20-5e1c-4a79-b0d4-3c9e2a7f1b58", "plan", "adopt_with_request")
	planned, err := p.cp.StartRepositoryBrief(p.user, plan)
	require.NoError(t, err)
	id := planned.ChangeID
	p.cp.work.wait(checkWork)
	first, err := p.cp.RecordBriefOutcomes(p.guide, healthOutcomes(id))
	require.NoError(t, err)

	adoptionTestGit(t, p.opts.WorkspaceDir, "commit", "--allow-empty", "-m", "Fix the tests")
	repaired := genhighbay.RepositoryCommit(adoptionTestGit(t, p.opts.WorkspaceDir, "rev-parse", "HEAD"))
	p.goCommands.setOnRun(nil)
	_, err = p.cp.RunBaselineCheck(p.user, &genhighbay.RunBaselineCheckPayload{Commit: repaired})
	require.NoError(t, err)
	p.cp.work.wait(checkWork)
	assert.Equal(t, "start+plan", offeredActions(p.read(t, id).Actions), "the repaired commit can be planned again")
	_, err = p.cp.StartSavedRepositoryBrief(p.user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "start", ChangeID: id, Commit: repaired, Service: plan.Service, Strategy: plan.Strategy,
	})
	require.NoError(t, err)
	p.cp.work.wait(checkWork)

	stale := healthOutcomes(id)
	stale.PreviousRevision = first.Revision
	_, err = p.cp.RecordBriefOutcomes(p.guide, stale)
	assertRefusalSays(t, err, "conflict", "scope, outcomes or corrections changed")
	opened, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
	require.NoError(t, err)
	recheck, ok := opened.NextAction.Action.AsRecheckOutcomes()
	require.True(t, ok, "the Architect records the plan again on the repaired commit")
	assert.Equal(t, repaired, recheck.Commit)
	_, err = p.cp.ProposeChange(p.guide, &genhighbay.ProposeChangePayload{
		ChangeID: id, Analysis: refundAnalysis("Add a health page."), OutcomesRevision: opened.Revision,
	})
	assertRefusalSays(t, err, "conflict", "record the scope and outcomes on commit "+string(repaired))

	again := healthOutcomes(id)
	again.PreviousRevision = opened.Revision
	rechecked, err := p.cp.RecordBriefOutcomes(p.guide, again)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BriefNextActionKindContinueDesign, rechecked.NextAction.Action.Kind())
	replayed, err := p.cp.RecordBriefOutcomes(p.guide, again)
	require.NoError(t, err, "a lost reply replays")
	assert.Equal(t, rechecked.Revision, replayed.Revision)
}

// TestAPlanChosenBeforeTheTestsPassStaysAPlan covers Plan change chosen while
// the tests fail and received after a rerun of the same commit passed, for a
// new and for a saved request. Highbay admits each as a plan: the Architect is
// told once, no check runs, and design waits for the person's Start. A replay
// of the new request's exact submission returns it as it stands.
func TestAPlanChosenBeforeTheTestsPassStaysAPlan(t *testing.T) {
	p := newFailedTestsProject(t)
	plan := p.request("5f1c8e27-9a4d-4b36-8e0f-2d7b6a3c9e14", "plan", "adopt_with_request")
	save := p.request("a3d9e6b1-4c2f-4e87-b05a-7f8c1d2e6a39", "save", "adopt_with_request")
	saved, err := p.cp.StartRepositoryBrief(p.user, save)
	require.NoError(t, err)
	p.passTests(t)
	checks := len(p.goCommands.recorded())

	planned, err := p.cp.StartRepositoryBrief(p.user, plan)
	require.NoError(t, err)
	_, err = p.cp.StartSavedRepositoryBrief(p.user, &genhighbay.StartSavedRepositoryBriefPayload{
		Progress: "plan", ChangeID: saved.ChangeID, Commit: p.commit, Service: save.Service, Strategy: save.Strategy,
	})
	require.NoError(t, err)
	p.cp.work.wait(checkWork)
	for _, id := range []string{planned.ChangeID, saved.ChangeID} {
		assert.Equal(t, []string{"wake:" + id}, p.told(id))
		read := p.read(t, id)
		assert.Equal(t, [3]any{"sent", true, "start"},
			[3]any{read.Delivery.State, read.Delivery.Planning, offeredActions(read.Actions)}, id)
	}

	replayed, err := p.cp.StartRepositoryBrief(p.user, plan)
	require.NoError(t, err)
	p.cp.work.wait(checkWork)
	assert.Equal(t, [2]any{planned.ChangeID, true}, [2]any{replayed.ChangeID, replayed.Delivery.Planning})
	assert.Equal(t, []string{"wake:" + planned.ChangeID}, p.told(planned.ChangeID), "a replay sends no second notice")
	assert.Len(t, p.goCommands.recorded(), checks, "a plan runs no check")
}

// TestAPlanDuringTheImportReviewRecordsNoChoice covers Plan change on a new
// request while the owner reviews the service imports of a passing commit. A
// plan that carries a choice about the imports, to keep them or to migrate
// first, is refused and saves nothing. A plan without one tells the Architect
// and leaves the review to the request's Start; when Highbay cannot confirm
// its notice, Retry beside the review's Start sends only the plan. That Retry
// stays with the plan's commit: once the checkout moves to another commit's
// import review, a commit without a Go module or a branch with no commit, and
// once first use ends, the request offers none, and a click from a page that
// still shows it is refused and wakes no one. Back on the plan's commit, the
// Retry is offered again.
func TestAPlanDuringTheImportReviewRecordsNoChoice(t *testing.T) {
	p := newHeldBaselineProject(t)
	_, target, err := p.cp.inspectAdoption(p.user)
	require.NoError(t, err)
	findings := []importguard.SourceFinding{{
		SourceIssue: importguard.SourceIssue{Rule: importguard.RuleUnknownService, File: "main.go"},
		Message:     "Go file outside a declared service",
	}}
	opID := saveServiceImportCheck(t, p.cp, target, findings)
	plan := func(
		key string, strategy *genhighbay.RepositoryStrategy, importCheck *string,
	) *genhighbay.StartRepositoryBriefPayload {
		return &genhighbay.StartRepositoryBriefPayload{
			Progress: "plan", SubmissionKey: key, Brief: "Add a health page.",
			Attachments: []*genhighbay.TeamMessageAttachment{}, Commit: p.commit,
			Service:  genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
			Strategy: strategy, ImportCheckOpID: importCheck,
		}
	}
	for _, refused := range []*genhighbay.StartRepositoryBriefPayload{
		plan("0d6b2f84-3e1a-4c97-a5f2-8b9e7c1d4a63", new(genhighbay.RepositoryStrategy("leave_as_is")), &opID),
		plan("6c3e9a12-7b4d-4f80-9e25-1a8d0f6b3c47", new(genhighbay.RepositoryStrategy("migrate_first")), &opID),
		plan("e8a14c5d-2f6b-4093-8d71-5c0e9b3a2f86", nil, &opID),
	} {
		_, err := p.cp.StartRepositoryBrief(p.user, refused)
		assertRefusalSays(t, err, "unprocessable", "records no choice about the service imports")
		_, err = p.cp.ReadSubmittedBrief(p.user, &genhighbay.ReadSubmittedBriefPayload{
			ChangeID: briefIdentity(p.cp.team.Owner, "browser", refused.SubmissionKey, 0),
		})
		assertRefusalSays(t, err, "not_found", "")
	}

	p.setWakeErr(errors.New("the Architect was offline"))
	planned, err := p.cp.StartRepositoryBrief(p.user, plan("4b7e1d93-8c2a-4f56-b0e8-3d9a6c1f5e72", nil, nil))
	require.NoError(t, err)
	other, err := p.cp.StartRepositoryBrief(p.user, plan("9e2c6a48-1f7b-4d35-8a0e-5b3d7c9f1e24", nil, nil))
	require.NoError(t, err)
	p.cp.work.wait(checkWork)
	p.setWakeErr(nil)
	id := planned.ChangeID
	assert.Equal(t, "start+retry", offeredActions(p.read(t, id).Actions), "the plan's Retry stays beside the review's Start")

	// refused reads what the moved checkout offers, then clicks the Retry a
	// page read on the plan's commit still shows.
	refused := func(changeID, offered, refusal string) {
		t.Helper()
		assert.Equal(t, offered, offeredActions(p.read(t, changeID).Actions))
		err := p.cp.SendBriefToArchitect(p.user, &genhighbay.SendBriefToArchitectPayload{ChangeID: changeID})
		assertRefusalSays(t, err, "unprocessable", refusal)
		assert.Equal(t, 1, p.wakes("wake:"+changeID), "only the plan's notice Highbay could not confirm")
	}
	repo := p.opts.WorkspaceDir
	adoptionTestGit(t, repo, "switch", "--quiet", "-c", "next")
	adoptionTestGit(t, repo, "commit", "--quiet", "--allow-empty", "-m", "Move on")
	_, next, err := p.cp.inspectAdoption(p.user)
	require.NoError(t, err)
	saveServiceImportCheck(t, p.cp, next, findings)
	refused(id, "start+plan", "commit changed")
	adoptionTestGit(t, repo, "rm", "--quiet", "go.mod", "main.go")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "NOTES.md"), []byte("# Service notes\n"), 0o600))
	adoptionTestGit(t, repo, "add", "NOTES.md")
	adoptionTestGit(t, repo, "commit", "--quiet", "-m", "Keep only the notes")
	refused(id, "none", "commit changed")
	adoptionTestGit(t, repo, "switch", "--quiet", "--orphan", "empty")
	refused(id, "none", "no longer offers Retry")
	adoptionTestGit(t, repo, "switch", "--quiet", "main")
	saveServiceImportCheck(t, p.cp, target, findings)
	assert.Equal(t, "start+retry", offeredActions(p.read(t, id).Actions), "back on the plan's commit")

	require.NoError(t, p.cp.SendBriefToArchitect(p.user, &genhighbay.SendBriefToArchitectPayload{ChangeID: id}))
	p.cp.work.wait(checkWork)
	assert.Equal(t, 2, p.wakes("wake:"+id))
	read := p.read(t, id)
	assert.Equal(t, &genhighbay.BriefDelivery{
		Commit: p.commit, Service: planned.Delivery.Service, State: "sent", Planning: true,
	}, read.Delivery, "the plan keeps no service imports")
	assert.Equal(t, "start", offeredActions(read.Actions))
	workspace, err := p.cp.GetWorkspace(p.user)
	require.NoError(t, err)
	assert.EqualValues(t, "review_service_imports", workspace.Adoption.NextAction, "the review waits for the Start")

	// Recording the project's initialization ends first use as its first
	// merge does: the other plan then offers only its Start.
	require.NoError(t, p.cp.writeWorkspaceRecord(workspaceFile{Dir: "."}))
	refused(other.ChangeID, "start", "no longer offers Retry")
}

// newFailedTestsProject commits a plain Go service and opens a project server
// whose baseline of that commit failed its tests.
func newFailedTestsProject(t *testing.T) *failedTestsProject {
	t.Helper()
	goCommands := newFakeCheckGo(t)
	goCommands.setOnRun(func(command *checkGoCommand) (string, string, int) {
		if command.Args[0] != "test" {
			return "", "", 0
		}
		return `{"Action":"start","Package":"example.com/service"}
{"Action":"output","Package":"example.com/service","Test":"TestService","Output":"service failure\n"}
{"Action":"fail","Package":"example.com/service","Test":"TestService"}
{"Action":"fail","Package":"example.com/service"}
`, "", 1
	})
	repo := realTempDir(t)
	writeTree(t, repo, map[string]string{
		"go.mod":       "module example.com/service\n\ngo 1.27\n",
		"main.go":      "package main\nfunc main() {}\n",
		"main_test.go": "package main\nimport \"testing\"\nfunc TestService(t *testing.T) {}\n",
	})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "main.go", "main_test.go")
	adoptionTestGit(t, repo, "commit", "-m", "Existing Go service")
	binding := testTeamBinding()
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: binding, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: goCommands.checkHelper(t), CheckTimeout: time.Minute,
	}
	p := &failedTestsProject{
		heldBaselineProject: &heldBaselineProject{
			cp: newControlPlane(t, opts), opts: opts, team: binding.Service.(*teamServiceFixture),
			user:   WithPrincipal(t.Context(), Principal{ID: binding.Owner, Kind: CallerUser}),
			guide:  WithPrincipal(t.Context(), Principal{ID: binding.Owner, CallerID: "guide", Kind: CallerGuide}),
			commit: genhighbay.RepositoryCommit(adoptionTestGit(t, repo, "rev-parse", "HEAD")),
		},
		goCommands: goCommands,
	}
	_, err := p.cp.RunBaselineCheck(p.user, &genhighbay.RunBaselineCheckPayload{Commit: p.commit})
	require.NoError(t, err)
	p.cp.work.wait(checkWork)
	workspace, err := p.cp.GetWorkspace(p.user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Adoption)
	require.EqualValues(t, "fix_tests", workspace.Adoption.NextAction)
	return p
}

// request is the person's request for the existing service on the failing
// commit, with the button they chose and the adoption strategy.
func (p *failedTestsProject) request(
	key string, progress genhighbay.BriefProgress, strategy genhighbay.RepositoryStrategy,
) *genhighbay.StartRepositoryBriefPayload {
	return &genhighbay.StartRepositoryBriefPayload{
		Progress: progress, SubmissionKey: key, Brief: "Add a health page.",
		Attachments: []*genhighbay.TeamMessageAttachment{}, Commit: p.commit,
		Service:  genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
		Strategy: new(strategy),
	}
}

// passTests makes the tests pass and has the owner rerun the failed baseline.
func (p *failedTestsProject) passTests(t *testing.T) {
	t.Helper()
	failed, err := p.cp.GetWorkspace(p.user)
	require.NoError(t, err)
	require.NotNil(t, failed.Adoption.Baseline)
	p.goCommands.setOnRun(nil)
	_, err = p.cp.RerunBaselineCheck(p.user, &genhighbay.RerunBaselineCheckPayload{OpID: failed.Adoption.Baseline.OpID})
	require.NoError(t, err)
	p.cp.work.wait(checkWork)
	passed, err := p.cp.GetWorkspace(p.user)
	require.NoError(t, err)
	require.NotNil(t, passed.Adoption.Baseline)
	require.EqualValues(t, "passed", passed.Adoption.Baseline.State)
}

// told lists, in order, the wakes the team recorded for one request.
func (p *failedTestsProject) told(changeID string) []string {
	p.team.mu.Lock()
	defer p.team.mu.Unlock()
	var calls []string
	for _, call := range p.team.calls {
		if strings.HasSuffix(call, ":"+changeID) {
			calls = append(calls, call)
		}
	}
	return calls
}

// TestStartAfterAPlanAuthorizesItsOwnCheckout starts, on a Goa service, a
// request the person only planned while the tests failed, after a rerun of
// the same commit passed with service imports to review. Either choice
// authorizes the checkout the person just started on, as a start without a
// plan does: the plan authorized none. Keeping the imports starts design: an
// Architect who read the plan is told once that design can start, and an
// unread plan notice is not sent again. Fixing the imports first tells the
// Architect once about the separate migration, read plan or not, and holds
// the request: the plan's notice named only the request.
func TestStartAfterAPlanAuthorizesItsOwnCheckout(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		read     bool
		strategy genhighbay.RepositoryStrategy
		// followups and migrations count the Architect's notices that design
		// can start and about the separate migration.
		followups  int
		migrations int
	}{
		{name: "an Architect who read the plan", read: true, strategy: "leave_as_is", followups: 1},
		{name: "a plan notice the Architect has not read", strategy: "leave_as_is"},
		{name: "a migration after a plan the Architect read", read: true, strategy: "migrate_first", migrations: 1},
		{name: "a migration after an unread plan notice", strategy: "migrate_first", migrations: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			commands := newFakeCheckGo(t)
			commands.setOnRun(func(*checkGoCommand) (string, string, int) { return "ok", "", 0 })
			repo := realTempDir(t)
			writeTree(t, repo, map[string]string{
				"go.mod":                  "module example.com/shop\n\ngo 1.27\n",
				"go.sum":                  "",
				"main.go":                 "package main\nfunc main() {}\n",
				"eval/go.mod":             "module example.com/shop/eval\n\ngo 1.27\n",
				"design/design.go":        "package design\n",
				"services/shop/shop.go":   "package shop\n",
				importguard.InventoryPath: shopInventoryFixture,
			})
			adoptionTestGit(t, repo, "init", "--initial-branch=main")
			adoptionTestGit(t, repo, "add", "go.mod", "go.sum", "main.go", "eval/go.mod", "design", "services", importguard.InventoryPath)
			adoptionTestGit(t, repo, "commit", "-m", "Existing service")
			fixture := &teamServiceFixture{}
			team := &TeamBinding{Owner: "owner", Service: fixture}
			cp := newControlPlane(t, Options{
				CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team,
				CheckHelper: commands.checkHelper(t), CheckTimeout: time.Minute,
				ObserveWorkspace: func(ctx context.Context, root string) (WorkspaceObservation, error) {
					view, err := ObserveLocalWorkspace(ctx, root)
					view.Inspection.Class = repoclass.ClassGoaGoldenPath
					return view, err
				},
			})
			user := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
			_, target, err := cp.inspectAdoption(user)
			require.NoError(t, err)
			// A service's own file can keep its import or migrate it.
			opID := saveServiceImportCheck(t, cp, target, []importguard.SourceFinding{{
				SourceIssue: importguard.SourceIssue{
					Rule: importguard.RuleOtherService, Service: "shop", File: "services/shop/shop.go",
				},
				Message: "imports another service's package",
			}})
			saved, err := cp.cards.loadAdoption()
			require.NoError(t, err)
			saved.Rerun = true
			saved.PreviousBaseline = &genhighbay.BaselineCheck{
				OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "tests_failed",
			}
			saved.Dependencies = &adoptionDependencies{
				Target: target, Policy: cp.moduleFloorPolicy, OpID: newOperationID(), State: "passed",
			}
			require.NoError(t, cp.cards.saveAdoption(saved))
			service := genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."})
			// The plan came before any import review, so it could not keep imports yet.
			plan := queuedRepositoryDelivery(target.Commit, service)
			plan.Strategy = new(genhighbay.RepositoryStrategy("adopt_with_request"))
			plan.Planning, plan.State = true, "sent"
			scope := plan.briefRepositoryScope
			const key = "8c4f2a61-3b7e-4d09-a2f5-6e1b9c0d7a38"
			id := briefIdentity(team.Owner, "browser", key, 0)
			brief := briefRecord{
				ChangeID: id, Owner: team.Owner, SubmissionKey: key, Brief: "Add an order report.",
				SubmittedAt: time.Now().UTC(), Attachments: []briefAttachment{}, Delivery: plan,
				OriginalSubmission: &briefSubmissionScope{Scope: &scope, Progress: "plan"},
			}
			if tc.read {
				brief.ArchitectReadAt = &brief.SubmittedAt
			}
			require.NoError(t, cp.cards.saveBrief(brief, nil))
			// The person sees the review of the rerun that passed after the
			// failed check, and Start on the planned request.
			view, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			require.NotNil(t, view.Adoption)
			require.EqualValues(t, "review_service_imports", view.Adoption.NextAction)
			require.NotNil(t, view.Adoption.PreviousBaseline)
			assertMigrationBriefAction(t, cp, user, id, "start")

			_, err = cp.StartSavedRepositoryBrief(user, &genhighbay.StartSavedRepositoryBriefPayload{
				Progress: "start", ChangeID: id, Commit: target.Commit, Service: service,
				Strategy: new(tc.strategy), ImportCheckOpID: &opID,
			})
			require.NoError(t, err)
			cp.work.wait(checkWork)
			started, found, err := cp.cards.loadBrief(id)
			require.NoError(t, err)
			require.True(t, found)
			assert.False(t, started.Delivery.Planning)
			assert.Equal(t, opID, started.Delivery.ImportCheck)
			assert.Equal(t, &target, started.Delivery.DesignTarget, "the start authorizes the checkout it was made on")
			calls := fixture.recorded()
			assert.Zero(t, slicesCount(calls, "wake:"+id), "the plan notice is not sent again")
			assert.Equal(t, tc.followups, slicesCount(calls, "wake-brief-ready:"+id))
			assert.Equal(t, tc.migrations, slicesCount(calls, "wake-migration"))
			if tc.migrations == 0 {
				return
			}
			assert.Equal(t, "queued", started.Delivery.State, "the request waits for its migration")
			guide := WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: "guide", Kind: CallerGuide})
			_, err = cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: id})
			assertRefusalSays(t, err, "unprocessable", "waiting for its repository migration")
		})
	}
}
