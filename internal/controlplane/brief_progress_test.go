// This file tests which running first-use check a newly started request may
// join for its early Architect notice.
package controlplane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/repoclass"
)

type (
	// heldBaselineProject is a project server on a plain Go service whose
	// baseline test waits until release, with a team that records each wake.
	heldBaselineProject struct {
		cp          *ControlPlane
		opts        Options
		team        *teamServiceFixture
		user, guide context.Context
		commit      genhighbay.RepositoryCommit
		// away is the commit passAway made on another branch; empty before.
		away    genhighbay.RepositoryCommit
		started <-chan struct{}
		release func()
	}
)

// TestCombinedBriefNoticeDeliversFollowup covers a saved request that owes
// both notices. An existing first instruction can only have carried the
// initial request, so the single delivery must cover the new readiness too.
func TestCombinedBriefNoticeDeliversFollowup(t *testing.T) {
	t.Parallel()
	const commit genhighbay.RepositoryCommit = "1111111111111111111111111111111111111111"
	const changeID = "request-with-two-notices"
	team := testTeamBinding()
	release := make(chan struct{})
	close(release)
	fixture := &repositoryBriefTeam{
		teamServiceFixture: team.Service.(*teamServiceFixture),
		started:            make(chan ArchitectNotice, 2), release: release,
	}
	team.Service = fixture
	cp := newControlPlane(t, Options{Team: team})
	delivery := queuedRepositoryDelivery(commit,
		genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{}))
	delivery.Resume = "owed"
	require.NoError(t, cp.cards.saveBrief(briefRecord{
		ChangeID: changeID, Owner: team.Owner, SubmissionKey: changeID, Brief: "Add a health page.",
		SubmittedAt: time.Now().UTC(), Attachments: []briefAttachment{}, Delivery: delivery,
	}, nil))

	require.NoError(t, cp.deliverRepositoryBrief(t.Context(), changeID, commit, nil, false))
	require.Len(t, fixture.started, 1)
	assert.Equal(t, ArchitectNotice{
		Task: ArchitectTask{Kind: ArchitectBrief, ChangeID: changeID}, FreshDelivery: true,
	}, <-fixture.started)
	saved, found, err := cp.cards.loadBrief(changeID)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "sent", saved.Delivery.State)
	assert.Empty(t, saved.Delivery.Resume)
}

// TestChangeStartNoticeFollowsTheCardsWork covers the step after the checks
// that a Start of a proposal or agreement let run ("checking"). The Architect
// already holds the change, so it hears that the checks passed only for a
// wait it was told or for work its card has then; otherwise the follow-up
// settles with no notice.
func TestChangeStartNoticeFollowsTheCardsWork(t *testing.T) {
	t.Parallel()
	const commit genhighbay.RepositoryCommit = "2222222222222222222222222222222222222222"
	const changeID = "order-report"
	for _, tc := range []struct {
		name   string
		resume string
		// update is the state of the card's Design update, nil for none.
		update *genhighbay.DesignUpdateState
		told   bool
	}{
		{name: "nothing waits for the Architect", resume: "checking"},
		{
			name: "a Design update waits", resume: "checking", told: true,
			update: new(genhighbay.NewDesignUpdateStatePending(&genhighbay.DesignUpdatePending{})),
		},
		{
			name: "a Design update is being applied", resume: "checking", told: true,
			update: new(genhighbay.NewDesignUpdateStateApplying(&genhighbay.DesignUpdateApplying{})),
		},
		{
			name: "the Design update was cancelled before the checks passed", resume: "checking",
			update: new(genhighbay.NewDesignUpdateStateCancelled(&genhighbay.DesignUpdateCancelled{})),
		},
		{name: "the Architect was told to wait", resume: "owed", told: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			team := testTeamBinding()
			release := make(chan struct{})
			close(release)
			fixture := &repositoryBriefTeam{
				teamServiceFixture: team.Service.(*teamServiceFixture),
				started:            make(chan ArchitectNotice, 2), release: release,
			}
			team.Service = fixture
			cp := newControlPlane(t, Options{Team: team})
			card := saveProposedCardFixture(t, cp, team.Owner, changeID, "Add an order report.", studioCP1Analysis())
			brief, found, err := cp.cards.loadBrief(changeID)
			require.NoError(t, err)
			require.True(t, found)
			brief.Delivery = queuedRepositoryDelivery(commit,
				genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{}))
			brief.Delivery.State, brief.Delivery.Resume = "sent", tc.resume
			cp.mu.Lock()
			require.NoError(t, cp.cards.replaceBriefManifest(brief))
			if tc.update != nil {
				record, found, err := cp.cards.load(changeID)
				require.NoError(t, err)
				require.True(t, found)
				record.designUpdates = append(record.designUpdates, savedDesignUpdate{
					Item: genhighbay.DesignUpdate{
						UpdateID: newOperationID(), AcceptedAt: time.Now().UTC().Format(time.RFC3339Nano),
						Source: "document", Base: designRevisionBase(card.RequestRevision), Status: *tc.update,
						Input: genhighbay.NewDesignUpdateEditDocumentEdit(&genhighbay.DesignUpdateEditBranchDocumentEdit{
							Path: "docs/design/report.md", Markdown: "# Order report\n",
						}),
					},
					RetryKey: "report-edit",
				})
				require.NoError(t, cp.cards.save(record))
			}
			cp.mu.Unlock()

			require.NoError(t, cp.deliverRepositoryBrief(t.Context(), changeID, commit, nil, false))
			var notices []ArchitectNotice
			for len(fixture.started) > 0 {
				notices = append(notices, <-fixture.started)
			}
			if tc.told {
				assert.Equal(t, []ArchitectNotice{{Task: ArchitectTask{Kind: ArchitectBriefReady, ChangeID: changeID}}}, notices)
			} else {
				assert.Empty(t, notices)
			}
			saved, found, err := cp.cards.loadBrief(changeID)
			require.NoError(t, err)
			require.True(t, found)
			assert.Equal(t, [2]string{"sent", ""}, [2]string{saved.Delivery.State, saved.Delivery.Resume},
				"the step after the checks settles the follow-up either way")
		})
	}
}

// TestStartedRequestReachesArchitectWhileChecksRun follows requests the owner
// starts while Highbay's baseline test runs, through each order of the
// Architect's read, its outcome report and the passing test. The Architect
// hears about the request once while the test runs, and gets one follow-up
// exactly when it was told to wait.
func TestStartedRequestReachesArchitectWhileChecksRun(t *testing.T) {
	t.Parallel()
	t.Run("the test passes before the Architect reads", func(t *testing.T) {
		p := newHeldBaselineProject(t)
		id := p.start(t, "6f1d9c3e-2a4b-4c5d-8e9f-0a1b2c3d4e5f")
		p.awaitWakes(t, "wake:"+id, 1)
		require.Eventually(t, func() bool { return p.read(t, id).Delivery.State == "sent" }, 15*time.Second, 10*time.Millisecond)
		p.pass()
		opened, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
		require.NoError(t, err)
		assert.Equal(t, genhighbay.BriefNextActionKindContinueDesign, opened.NextAction.Action.Kind())
		assert.Zero(t, p.wakes("wake-brief-ready:"+id), "the first read reports the passed test")
	})

	t.Run("the test passes between the read and the report", func(t *testing.T) {
		p := newHeldBaselineProject(t)
		id := p.start(t, "7a2e0d4f-3b5c-4d6e-9f0a-1b2c3d4e5f60")
		p.awaitWakes(t, "wake:"+id, 1)
		opened, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
		require.NoError(t, err)
		assert.Equal(t, "architect", opened.NextAction.Actor)
		assert.Equal(t, genhighbay.BriefNextActionKindRecordOutcomes, opened.NextAction.Action.Kind())
		p.pass()
		recorded, err := p.cp.RecordBriefOutcomes(p.guide, healthOutcomes(id))
		require.NoError(t, err)
		assert.Equal(t, genhighbay.BriefNextActionKindContinueDesign, recorded.NextAction.Action.Kind())
		assert.Zero(t, p.wakes("wake-brief-ready:"+id), "an Architect never told to wait needs no follow-up")
	})

	t.Run("a report while the test runs owes one follow-up", func(t *testing.T) {
		p := newHeldBaselineProject(t)
		id := p.start(t, "8b3f1e50-4c6d-4e7f-a01b-2c3d4e5f6071")
		p.awaitWakes(t, "wake:"+id, 1)
		_, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
		require.NoError(t, err)
		recorded, err := p.cp.RecordBriefOutcomes(p.guide, healthOutcomes(id))
		require.NoError(t, err)
		assert.Equal(t, "highbay", recorded.NextAction.Actor)
		assert.Equal(t, genhighbay.BriefNextActionKindWaitForChecks, recorded.NextAction.Action.Kind())
		again, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
		require.NoError(t, err)
		assert.Equal(t, genhighbay.BriefNextActionKindWaitForChecks, again.NextAction.Action.Kind())
		correction, err := p.cp.SubmitBriefCorrection(p.user, &genhighbay.SubmitBriefCorrectionPayload{
			ChangeID: id, OutcomesRevision: recorded.Revision, Subject: briefCorrectionTarget(1).result(),
			Text: "Name the on-call operator.", IdempotencyKey: "operator",
		})
		require.NoError(t, err)
		answered, err := p.cp.AddressBriefCorrection(p.guide, &genhighbay.AddressBriefCorrectionPayload{
			ChangeID: id, PreviousRevision: correction.OutcomesRevision,
			Response: genhighbay.NewBriefCorrectionResponseReword(&genhighbay.BriefWordingEdit{
				Wording: "The on-call operator can see whether the service is up.",
			}),
		})
		require.NoError(t, err)
		assert.Equal(t, genhighbay.BriefNextActionKindWaitForChecks, answered.NextAction.Action.Kind())
		p.pass()
		assert.Equal(t, 1, p.wakes("wake-brief-ready:"+id))
		opened, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
		require.NoError(t, err)
		assert.Equal(t, genhighbay.BriefNextActionKindContinueDesign, opened.NextAction.Action.Kind())

		// A follow-up interrupted by a stop becomes the owner's retry.
		p.cp.mu.Lock()
		brief, found, err := p.cp.cards.loadBrief(id)
		if err == nil && found {
			brief.Delivery.Resume = "sending"
			err = p.cp.cards.replaceBriefManifest(brief)
		}
		p.cp.mu.Unlock()
		require.NoError(t, err)
		require.True(t, found)
		require.NoError(t, p.cp.Close())
		p.cp = newControlPlane(t, p.opts)
		p.cp.work.wait(checkWork)
		interrupted := p.read(t, id)
		assert.Equal(t, genhighbay.BriefAction("retry"), interrupted.Action)
		assert.Equal(t, "sent", interrupted.Delivery.State, "the first notice stays settled")
		assert.Equal(t, 1, p.wakes("wake-brief-ready:"+id), "startup never repeats an uncertain notice")
		require.NoError(t, p.cp.SendBriefToArchitect(p.user, &genhighbay.SendBriefToArchitectPayload{ChangeID: id}))
		assert.Equal(t, 2, p.wakes("wake-brief-ready:"+id))
		assert.Equal(t, 1, p.wakes("wake:"+id))
		assert.Equal(t, genhighbay.BriefAction("none"), p.read(t, id).Action)
	})

	t.Run("a report after a failed first notice settles it", func(t *testing.T) {
		p := newHeldBaselineProject(t)
		p.setWakeErr(errors.New("channel unavailable"))
		id := p.start(t, "9c40227f-5d7e-4f80-b12c-3d4e5f607182")
		require.Eventually(t, func() bool { return p.read(t, id).Delivery.State == "retry" }, 15*time.Second, 10*time.Millisecond)
		assert.Equal(t, genhighbay.BriefAction("retry"), p.read(t, id).Action, "a failed first notice can be resent while the test runs")
		recorded, err := p.cp.RecordBriefOutcomes(p.guide, healthOutcomes(id))
		require.NoError(t, err)
		assert.Equal(t, genhighbay.BriefNextActionKindWaitForChecks, recorded.NextAction.Action.Kind())
		reported := p.read(t, id)
		assert.Equal(t, "sent", reported.Delivery.State)
		assert.Nil(t, reported.ArchitectReadAt, "a report is not a read")
		assert.Equal(t, genhighbay.BriefAction("none"), reported.Action)
		p.pass()
		assert.Equal(t, 1, p.wakes("wake-brief-ready:"+id))
		failed := p.read(t, id)
		assert.Equal(t, genhighbay.BriefAction("retry"), failed.Action)
		assert.Equal(t, "sent", failed.Delivery.State, "the retry is the follow-up")
		p.setWakeErr(nil)
		require.NoError(t, p.cp.SendBriefToArchitect(p.user, &genhighbay.SendBriefToArchitectPayload{ChangeID: id}))
		assert.Equal(t, 2, p.wakes("wake-brief-ready:"+id))
		assert.Equal(t, 1, p.wakes("wake:"+id), "no second first notice")
	})

	t.Run("a request joins the owner's own running test", func(t *testing.T) {
		p := newHeldBaselineProject(t)
		_, err := p.cp.RunBaselineCheck(p.user, &genhighbay.RunBaselineCheckPayload{Commit: p.commit})
		require.NoError(t, err)
		p.awaitStart(t)
		id := p.start(t, "ad51338a-6e8f-4a91-b23d-4e5f60718293")
		p.awaitWakes(t, "wake:"+id, 1)
		p.team.mu.Lock()
		wakes := slices.DeleteFunc(slices.Clone(p.team.calls), func(call string) bool { return !strings.HasPrefix(call, "wake") })
		p.team.mu.Unlock()
		assert.Equal(t, []string{"wake:" + id}, wakes, "the owner's test alone notifies nobody")
		p.pass()
		assert.Equal(t, 1, p.wakes("wake:"+id))
	})

	t.Run("a request recovered at startup waits for its test", func(t *testing.T) {
		p := newHeldBaselineProject(t)
		const recovered = "recovered-request"
		_, checkout, err := p.cp.inspectAdoption(p.user)
		require.NoError(t, err)
		delivery := queuedRepositoryDelivery(p.commit, genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}))
		delivery.Strategy = new(genhighbay.RepositoryStrategy("adopt_with_request"))
		delivery.DesignTarget = &checkout
		require.NoError(t, p.cp.cards.saveBrief(briefRecord{
			ChangeID: recovered, Owner: p.cp.team.Owner, SubmissionKey: recovered, Brief: "Add a status page.",
			SubmittedAt: time.Now().UTC(), Attachments: []briefAttachment{}, Delivery: delivery,
		}, nil))
		require.NoError(t, p.cp.Close())
		p.cp = newControlPlane(t, p.opts)
		p.awaitStart(t)
		started := p.start(t, "be624490-7f90-4ba2-834e-5f6071829304")
		p.awaitWakes(t, "wake:"+started, 1)
		assert.Zero(t, p.wakes("wake:"+recovered), "recovery delivers only after its test")
		// The passing verdict is published but not flushed; it is what every
		// later read returns, so the request moves on.
		restore := failAdoptionFlushes(t, p.cp, func(saved savedAdoption) bool {
			return saved.Baseline != nil && saved.Baseline.State == "passed"
		})
		p.pass()
		restore()
		assert.Equal(t, 1, p.wakes("wake:"+recovered))
		assert.Equal(t, 1, p.wakes("wake:"+started))
	})
}

// TestKeepingServiceImportsResumesSavedBrief uses a passing import report and
// an early delivery. The choice keeps the original submission and wakes only
// an Architect who was told to wait, even if the request has to be replayed.
func TestKeepingServiceImportsResumesSavedBrief(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		waiting    bool
		failSave   bool
		replaySave bool
		reopen     bool
		newCommit  bool
		proposed   bool
		renewed    bool
	}{
		{name: "already waiting", waiting: true},
		{name: "first read races the choice"},
		{name: "browser retries after the choice failed to save", waiting: true, failSave: true},
		{name: "browser retries after the choice was saved", waiting: true, replaySave: true},
		{name: "server restarts after the choice was saved", waiting: true, replaySave: true, reopen: true},
		{name: "waiting Architect resumes after reauthorization on a new commit", waiting: true, newCommit: true},
		{name: "browser replay after the first proposal", waiting: true, replaySave: true, proposed: true},
		{name: "waiting Architect resumes after the import check is renewed", waiting: true, renewed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newHeldBaselineProject(t)
			insp, target, err := p.cp.inspectAdoption(p.user)
			require.NoError(t, err)
			findings := []importguard.SourceFinding{{
				SourceIssue: importguard.SourceIssue{Rule: importguard.RuleUnknownService, File: "main.go"},
				Message:     "Go file outside a declared service",
			}}
			opID := saveServiceImportCheck(t, p.cp, target, findings)
			original := &genhighbay.StartRepositoryBriefPayload{
				Progress:      "start",
				SubmissionKey: "38b5d787-5acf-43ee-b9eb-759913f93bab",
				Brief:         "Add a health page.", Commit: p.commit,
				Service:  genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
				Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
			}
			id := briefIdentity(p.cp.team.Owner, "browser", original.SubmissionKey, 0)
			delivery := queuedRepositoryDelivery(original.Commit, original.Service)
			delivery.DesignTarget = &target
			if tc.renewed {
				original.Strategy = new(genhighbay.RepositoryStrategy("leave_as_is"))
				priorCheck := newOperationID()
				original.ImportCheckOpID = &priorCheck
				delivery.ImportCheck = priorCheck
				delivery.KeptServiceImports = new(1)
				saved, err := p.cp.cards.loadAdoption()
				require.NoError(t, err)
				saved.Rerun = true
				saved.PreviousBaseline = &genhighbay.BaselineCheck{
					OpID: newOperationID(), Commit: p.commit, ModulePath: target.Module, State: "tests_failed",
				}
				require.NoError(t, p.cp.cards.saveAdoption(saved))
			}
			delivery.Strategy, delivery.State, delivery.Resume = original.Strategy, "sent", "checking"
			scope := delivery.briefRepositoryScope
			brief := briefRecord{
				ChangeID: id, Owner: p.cp.team.Owner, SubmissionKey: original.SubmissionKey,
				Brief: original.Brief, SubmittedAt: time.Now().UTC(), Attachments: []briefAttachment{},
				Delivery: delivery, OriginalSubmission: &briefSubmissionScope{Scope: &scope, Progress: "start"},
			}
			if tc.waiting {
				brief.ArchitectReadAt = &brief.SubmittedAt
			}
			require.NoError(t, p.cp.cards.saveBrief(brief, nil))
			if tc.waiting {
				outcomes, err := p.cp.RecordBriefOutcomes(p.guide, healthOutcomes(id))
				require.NoError(t, err)
				require.Equal(t, genhighbay.BriefNextActionKindWorkspace, outcomes.NextAction.Action.Kind())
			}
			p.cp.workspaceMu.RLock()
			reading, err := p.cp.inspectedWorkspaceAdoption(insp, target)
			p.cp.workspaceMu.RUnlock()
			require.NoError(t, err)
			require.EqualValues(t, "review_service_imports", reading.adoption.NextAction)
			choice := &genhighbay.StartSavedRepositoryBriefPayload{
				Progress: "start",
				ChangeID: id, Commit: p.commit, Service: original.Service,
				Strategy: new(genhighbay.RepositoryStrategy("leave_as_is")), ImportCheckOpID: &opID,
			}
			wantRead := formatBriefRead(brief)
			if tc.failSave {
				if os.Geteuid() == 0 {
					t.Skip("the directory needs to be unwritable")
				}
				dir := filepath.Join(p.cp.cards.dir, briefsDirectory, briefDirectoryName(id))
				require.NoError(t, os.Chmod(dir, 0o500))
				_, err := p.cp.StartSavedRepositoryBrief(p.user, choice)
				require.NoError(t, os.Chmod(dir, 0o700))
				require.ErrorContains(t, err, "stage brief manifest")
				assert.Equal(t, original.Strategy, p.read(t, id).Delivery.Strategy)
				assert.Zero(t, p.wakes("wake-brief-ready:"+id))
			}
			if tc.newCommit {
				adoptionTestGit(t, p.opts.WorkspaceDir, "commit", "--allow-empty", "-m", "New repository scope")
				_, next, err := p.cp.inspectAdoption(p.user)
				require.NoError(t, err)
				require.NotEqual(t, p.commit, next.Commit)
				choice.Commit = next.Commit
				opID = saveServiceImportCheck(t, p.cp, next, findings)
				wantRead = nil
			}
			if tc.replaySave {
				// Simulate an acceptance saved before the worker was scheduled.
				chosen := queuedRepositoryDelivery(choice.Commit, choice.Service)
				chosen.Strategy = choice.Strategy
				p.cp.workspaceMu.RLock()
				_, started, err := p.cp.setSavedRepositoryScope(p.user, id, chosen, &opID)
				p.cp.workspaceMu.RUnlock()
				require.NoError(t, err)
				require.Equal(t, startFirstUse, started)
			}
			if tc.proposed {
				saveProposedCardFixture(t, p.cp, brief.Owner, id, original.Brief, &genhighbay.CP1Analysis{
					Summary: original.Brief, Examples: []*genhighbay.CP1AnalysisExample{{
						Scenario: "Inspect a healthy service", InputSummary: "The service is running",
						ExpectedOutcome: "The health page reports healthy", VerificationKind: "deterministic",
					}},
				})
				replayed, err := p.cp.StartSavedRepositoryBrief(p.user, choice)
				require.NoError(t, err)
				p.cp.work.wait(checkWork)
				assert.Equal(t, id, replayed.ChangeID)
				assert.EqualValues(t, "none", replayed.Action)
				assert.Zero(t, p.wakes("wake-brief-ready:"+id), "the proposal closes the pending notice")
				return
			}
			if tc.reopen {
				require.NoError(t, p.cp.Close())
				p.cp = newControlPlane(t, p.opts)
			} else {
				_, err := p.cp.StartSavedRepositoryBrief(p.user, choice)
				require.NoError(t, err)
			}
			p.cp.work.wait(checkWork)
			assert.Zero(t, p.wakes("wake:"+id), "keeping the existing imports cannot dispatch a second first notice")
			wantFollowups := 0
			if tc.waiting {
				wantFollowups = 1
			}
			assert.Equal(t, wantFollowups, p.wakes("wake-brief-ready:"+id))
			saved := p.read(t, id)
			assert.Equal(t, wantRead, saved.ArchitectReadAt)
			assert.Equal(t, choice.Commit, saved.Delivery.Commit)
			if !tc.waiting {
				principal, _ := PrincipalFromContext(p.guide)
				// These calls already inspected the checkout before the owner's
				// choice was saved. Both must see its current saved readiness.
				p.cp.workspaceMu.RLock()
				direction, directionErr := p.cp.saveBriefDirection(p.guide, principal, id, insp, target, func(brief *briefRecord) (bool, error) {
					return p.cp.recordBriefDirection(brief, healthOutcomes(id))
				})
				opened, openErr := p.cp.readBriefForRole(p.guide, principal, id, insp, target)
				p.cp.workspaceMu.RUnlock()
				require.NoError(t, directionErr)
				require.NoError(t, openErr)
				assert.Equal(t, genhighbay.BriefNextActionKindContinueDesign, direction.NextAction.Action.Kind())
				assert.Equal(t, genhighbay.BriefNextActionKindContinueDesign, opened.NextAction.Action.Kind())
			}
			read, err := p.cp.GetBrief(p.guide, &genhighbay.GetBriefPayload{ChangeID: id})
			require.NoError(t, err)
			wantNext := genhighbay.BriefNextActionKindContinueDesign
			if tc.waiting && tc.newCommit {
				// The direction was recorded on the earlier commit.
				wantNext = genhighbay.BriefNextActionKindRecheckOutcomes
			}
			assert.Equal(t, wantNext, read.NextAction.Action.Kind())
			assert.Equal(t, choice.Strategy, read.RepositoryScope.Strategy)
			replayed, err := p.cp.StartRepositoryBrief(p.user, original)
			require.NoError(t, err)
			assert.Equal(t, id, replayed.ChangeID)
			if tc.renewed {
				original.Strategy = new(genhighbay.RepositoryStrategy("adopt_with_request"))
			} else {
				original.Strategy = choice.Strategy
			}
			_, err = p.cp.StartRepositoryBrief(p.user, original)
			require.ErrorContains(t, err, "already saved different input")
			_, err = p.cp.StartSavedRepositoryBrief(p.user, choice)
			require.NoError(t, err)
			p.cp.work.wait(checkWork)
			assert.Equal(t, wantFollowups, p.wakes("wake-brief-ready:"+id))
		})
	}
}

// newHeldBaselineProject commits a plain Go service and opens a project
// server whose baseline test holds until pass.
func newHeldBaselineProject(t *testing.T) *heldBaselineProject {
	t.Helper()
	goCommands := newFakeCheckGo(t)
	repo := realTempDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/service\n\ngo 1.27\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\nfunc main() {}\n"), 0o600))
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "main.go")
	adoptionTestGit(t, repo, "commit", "-m", "Existing Go service")
	started, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	var announce sync.Once
	goCommands.setBeforeRun(func(ctx context.Context, command string) {
		if command != "test" {
			return
		}
		announce.Do(func() { close(started) })
		select {
		case <-held:
		case <-ctx.Done():
		}
	})
	binding := testTeamBinding()
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: binding, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: goCommands.checkHelper(t), CheckTimeout: time.Minute,
	}
	p := &heldBaselineProject{
		cp: newControlPlane(t, opts), opts: opts, team: binding.Service.(*teamServiceFixture),
		user:    WithPrincipal(t.Context(), Principal{ID: binding.Owner, Kind: CallerUser}),
		guide:   WithPrincipal(t.Context(), Principal{ID: binding.Owner, CallerID: "guide", Kind: CallerGuide}),
		started: started, release: release,
	}
	workspace, err := p.cp.GetWorkspace(p.user)
	require.NoError(t, err)
	require.NotNil(t, workspace.Adoption)
	require.NotNil(t, workspace.Adoption.Repository.Commit)
	p.commit = *workspace.Adoption.Repository.Commit
	return p
}

// healthOutcomes is the Architect's first outcome report for a request.
func healthOutcomes(changeID string) *genhighbay.RecordBriefOutcomesPayload {
	return &genhighbay.RecordBriefOutcomesPayload{
		ChangeID: changeID,
		Direction: &genhighbay.BriefDesignDirection{
			SystemScope: "Add a health page.", Outcomes: []string{"An operator can see whether the service is up."},
		},
	}
}

// start sends the owner's request for the existing service and waits until
// the baseline test runs.
func (p *heldBaselineProject) start(t *testing.T, key string) string {
	t.Helper()
	accepted, err := p.cp.StartRepositoryBrief(p.user, &genhighbay.StartRepositoryBriefPayload{
		Progress: "start",
		Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")), SubmissionKey: key,
		Commit: p.commit, Brief: "Add a health page.", Attachments: []*genhighbay.TeamMessageAttachment{},
		Service: genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
	})
	require.NoError(t, err)
	p.awaitStart(t)
	return accepted.ChangeID
}

// awaitStart waits until the held baseline test runs.
func (p *heldBaselineProject) awaitStart(t *testing.T) {
	t.Helper()
	select {
	case <-p.started:
	case <-time.After(15 * time.Second):
		t.Fatal("the baseline test did not start")
	}
}

// pass lets the baseline test finish and waits for the steps after it.
func (p *heldBaselineProject) pass() {
	p.release()
	p.cp.work.wait(checkWork)
}

// read returns the owner's view of a saved request.
func (p *heldBaselineProject) read(t *testing.T, changeID string) *genhighbay.SubmittedBrief {
	t.Helper()
	brief, err := p.cp.ReadSubmittedBrief(p.user, &genhighbay.ReadSubmittedBriefPayload{ChangeID: changeID})
	require.NoError(t, err)
	return brief
}

// wakes counts the team calls recorded for one wake.
func (p *heldBaselineProject) wakes(call string) int {
	p.team.mu.Lock()
	defer p.team.mu.Unlock()
	return slicesCount(p.team.calls, call)
}

// awaitWakes waits until the team recorded a wake n times.
func (p *heldBaselineProject) awaitWakes(t *testing.T, call string, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return p.wakes(call) == n }, 15*time.Second, 10*time.Millisecond, call)
}

// setWakeErr makes later wakes fail with err, or succeed when err is nil.
func (p *heldBaselineProject) setWakeErr(err error) {
	p.team.mu.Lock()
	defer p.team.mu.Unlock()
	p.team.wakeErr = err
}

// TestEarlyNoticeJoinsOnlyTheRequestsOwnCheck checks the claim against the
// saved record of the operation holding the check slot: a check of the
// request's own checkout counts, including one that moved on to its next
// check, while another module or folder on the same commit, a free slot, a
// check that waits for the owner to confirm its commands ended, a request
// saved earlier with a migration strategy, or a Start saved without a folder
// does not.
func TestEarlyNoticeJoinsOnlyTheRequestsOwnCheck(t *testing.T) {
	t.Parallel()
	const commit genhighbay.RepositoryCommit = "1111111111111111111111111111111111111111"
	cp := newControlPlane(t, Options{})
	design := adoptionTarget{
		Directory: "/work/shop", Device: 1, Inode: 7, Class: repoclass.ClassGoaGoldenPath,
		Commit: commit, Module: "example.com/shop",
	}
	otherModule := design
	otherModule.Module = "example.com/shop/admin"
	bound := adoptionTarget{
		Directory: cp.initialWorkspaceRoot, Device: cp.initialWorkspaceDev, Inode: cp.initialWorkspaceIno,
		VolumeID: cp.initialWorkspaceVolumeID, Class: repoclass.ClassGo, Commit: commit, Module: "example.com/service",
	}
	otherFolder := bound
	otherFolder.Directory, otherFolder.Inode = "/work/copy", bound.Inode+1
	dependencies, baseline := newOperationID(), newOperationID()
	passedDependencies := &adoptionDependencies{
		Target: design, Policy: cp.moduleFloorPolicy, OpID: dependencies, State: "passed",
	}
	checkingDependencies := *passedDependencies
	checkingDependencies.State, checkingDependencies.StartedAt = "checking", dependencyCheckStart
	unconfirmedDependencies := checkingDependencies
	unconfirmedDependencies.State = "cleanup_failed"
	running := &genhighbay.BaselineCheck{OpID: baseline, Commit: commit, ModulePath: design.Module, State: "running"}
	// runningOn is the running baseline on target as the server saves it.
	runningOn := func(target adoptionTarget) savedAdoption {
		return savedAdoption{Baseline: running, BaselineStartedAt: dependencyCheckStart, BaselineTarget: target}
	}
	for i, tc := range []struct {
		name     string
		target   *adoptionTarget
		strategy genhighbay.RepositoryStrategy
		saved    savedAdoption
		slot     string
		claims   bool
	}{
		{name: "the design's dependency check", target: &design, slot: dependencies, claims: true,
			saved: savedAdoption{Dependencies: &checkingDependencies}},
		{name: "a dependency check waiting for the owner's confirmation", target: &design, slot: dependencies,
			saved: savedAdoption{Dependencies: &unconfirmedDependencies}},
		{name: "the baseline that check handed the slot to", target: &design, slot: baseline, claims: true,
			saved: savedAdoption{
				Dependencies: passedDependencies, Baseline: running, BaselineStartedAt: dependencyCheckStart,
				BaselineTarget: design,
			}},
		{name: "another module's baseline on the same commit", target: &design, slot: baseline,
			saved: runningOn(otherModule)},
		{name: "a free slot", target: &design,
			saved: runningOn(design)},
		{name: "a migration first", target: &design, strategy: "migrate_first", slot: baseline,
			saved: runningOn(design)},
		{name: "the bound folder's check for a service without a design", target: &bound, slot: baseline, claims: true,
			saved: runningOn(bound)},
		{name: "another folder's check for a service without a design", target: &bound, slot: baseline,
			saved: runningOn(otherFolder)},
		{name: "a Start saved without a folder", slot: baseline,
			saved: runningOn(bound)},
	} {
		changeID := "request-" + string(rune('a'+i))
		delivery := queuedRepositoryDelivery(commit, genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}))
		delivery.DesignTarget = tc.target
		delivery.Strategy = new(genhighbay.RepositoryStrategy("adopt_with_request"))
		if tc.strategy != "" {
			delivery.Strategy = &tc.strategy
			delivery.Migration = &repositoryMigration{Repo: design.Directory, Ref: "refs/heads/main", Target: design, Notice: "queued"}
		}
		require.NoError(t, cp.cards.saveBrief(briefRecord{
			ChangeID: changeID, Owner: cp.team.Owner, SubmissionKey: changeID, Brief: "Add a health page.",
			SubmittedAt: time.Now().UTC(), Attachments: []briefAttachment{}, Delivery: delivery,
		}, nil), tc.name)
		require.NoError(t, cp.cards.saveAdoption(tc.saved), tc.name)
		cp.mu.Lock()
		cp.activeAdoptionBaseline = tc.slot
		cp.mu.Unlock()

		_, claimed, err := cp.claimEarlyNotice(changeID)
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.claims, claimed, tc.name)
		saved, found, err := cp.cards.loadBrief(changeID)
		require.NoError(t, err, tc.name)
		require.True(t, found, tc.name)
		want := briefDelivery{State: "queued"}
		if tc.claims {
			want = briefDelivery{State: "sending", Resume: "checking"}
		}
		assert.Equal(t, [2]string{want.State, want.Resume}, [2]string{saved.Delivery.State, saved.Delivery.Resume}, tc.name)
	}
}
