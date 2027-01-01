// This file exercises exact proposal and agreement placement through the workspace.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDeferProposal removes only the reviewed revision from Needs you and
// lets the next revision ask for review again.
func TestDeferProposal(t *testing.T) {
	t.Parallel()
	var failWorkspaceRead atomic.Bool
	opts := Options{CardsDir: t.TempDir(), WorkspaceDir: t.TempDir(),
		ObserveWorkspace: observePlacementTestWorkspace(&failWorkspaceRead),
	}
	cp := newControlPlane(t, opts)
	user := asCaller("alice@example.com", CallerUser)
	guide := asCaller("alice@example.com", CallerGuide)
	card := mustPropose(t, cp, guide, "refunds", "Cap refunds", refundAnalysis("Cap refunds"))
	for _, tc := range []struct{ name, changeID, revision, refusal string }{
		{"missing", "unknown-change", card.RequestRevision, "not_found"},
		{"older revision", card.ChangeID, strings.Repeat("0", 64), "conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := cp.DeferProposal(user, &genhighbay.ChangeRevision{ChangeID: tc.changeID, RequestRevision: tc.revision})
			assertRefused(t, err, tc.refusal)
		})
	}
	before, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, before.Waiting, 1)
	failWorkspaceRead.Store(true)
	assertPlacementAcknowledged(t, cp, user, "/changes/"+card.ChangeID+"/defer",
		fmt.Sprintf(`{"request_revision":%q}`, card.RequestRevision))
	_, err = cp.GetWorkspace(user)
	assert.ErrorContains(t, err, "workspace read interrupted")
	failWorkspaceRead.Store(false)
	deferred, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, deferred.Waiting)
	assert.Equal(t, before.ReadyProposals, deferred.ReadyProposals)
	require.Len(t, deferred.Designing, 1)
	assert.Equal(t, &genhighbay.ProposalDeferral{QuestionKeys: []string{}, AgreementReady: true}, deferred.Designing[0].Deferral)
	require.NoError(t, cp.Close())
	cp = newControlPlane(t, opts)
	reopened, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, deferred, reopened)

	payload := revisionPayload(card.ChangeID, card.RequestRevision, "Use a lower refund limit", card.Examples[0].ID)
	updated, err := cp.ReviseChange(guide, payload)
	require.NoError(t, err)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, view.Waiting, 1)
	proposal, ok := view.Waiting[0].Request.AsProposal()
	require.True(t, ok)
	assert.Equal(t, updated.RequestRevision, proposal.RequestRevision)
	assert.NotEqual(t, card.RequestRevision, proposal.RequestRevision)
	require.Len(t, view.Designing, 1)
	assert.Nil(t, view.Designing[0].Deferral)
}

// TestDeferProposalQuestions keeps the questions available on the deferred
// proposal and returns the remaining question to Needs you after an answer.
func TestDeferProposalQuestions(t *testing.T) {
	t.Parallel()
	cp, _, card := answerFixture(t)
	payout, notice := card.Ambiguities[0].ID, card.Ambiguities[1].ID

	before, err := cp.GetWorkspace(agreedUser)
	require.NoError(t, err)
	require.Len(t, before.Waiting, 2)
	err = cp.DeferProposal(agreedUser, &genhighbay.ChangeRevision{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	deferred, err := cp.GetWorkspace(agreedUser)
	require.NoError(t, err)
	assert.Empty(t, deferred.Waiting)
	require.Len(t, deferred.Designing, 1)
	assert.Equal(t, &genhighbay.ProposalDeferral{QuestionKeys: []string{payout, notice}}, deferred.Designing[0].Deferral)

	require.NoError(t, sendAnswers(cp, card.RequestRevision, map[string]string{notice: "Nobody"}))
	answered, err := cp.GetWorkspace(agreedUser)
	require.NoError(t, err)
	require.Len(t, answered.Waiting, 1)
	question, ok := answered.Waiting[0].Request.AsQuestion()
	require.True(t, ok)
	assert.Equal(t, payout, question.DecisionKey)
	require.Len(t, answered.Designing, 1)
	assert.Nil(t, answered.Designing[0].Deferral)
}

// TestDeferProposalDecisionAnswer keeps open Decisions and failed review
// recovery in Work. Answering one Decision returns the remaining actions to Needs you.
func TestDeferProposalDecisionAnswer(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{ensureSkeptic: func(context.Context) error {
		return genhighbay.MakeTeamUnavailable(errors.New("The coding agent could not start. Try again."))
	}}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: team}})
	guide := asCaller(studioOwner, CallerGuide)
	user := asCaller(studioOwner, CallerUser)
	op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("e", 32), "defer-decision", baseStudioSystemEval())
	card, err := proposeWithBriefFixture(t, cp, guide, "Compare timeline transport", &genhighbay.ProposeChangePayload{
		ChangeID: "defer-decision", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	before, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, before.Waiting, 3)
	retry, ok := before.Waiting[0].Request.AsReviewRecovery()
	require.True(t, ok)
	assert.Equal(t, card.RequestRevision, retry.RequestRevision)
	err = cp.DeferProposal(user, &genhighbay.ChangeRevision{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	deferred, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Empty(t, deferred.Waiting)
	require.Len(t, deferred.Designing, 1)
	require.NotNil(t, deferred.Designing[0].ReviewRecovery)
	require.NotNil(t, deferred.Designing[0].Deferral)
	assert.False(t, deferred.Designing[0].Deferral.AgreementReady)
	assert.Equal(t, []string{"keep_sse_timeline", "rollback_gate"}, deferred.Designing[0].Deferral.QuestionKeys)

	_, err = cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: "keep_sse_timeline",
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("Stream timeline over HTTP SSE"),
		}},
	})
	require.NoError(t, err)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, view.Designing, 1)
	assert.Nil(t, view.Designing[0].Deferral)
	require.Len(t, view.Waiting, 2)
	retry, ok = view.Waiting[0].Request.AsReviewRecovery()
	require.True(t, ok)
	assert.Equal(t, card.RequestRevision, retry.RequestRevision)
	question, ok := view.Waiting[1].Request.AsQuestion()
	require.True(t, ok)
	assert.Equal(t, "rollback_gate", question.DecisionKey)
}

// TestSetAsideAndRestoreAnOpenAgreement keeps the earlier build prefix, asks
// later designs to reconcile, and stops the exact build if its first member leaves.
func TestSetAsideAndRestoreAnOpenAgreement(t *testing.T) {
	t.Parallel()
	var failWorkspaceRead atomic.Bool
	team := &mergeLifecycleTeam{teamServiceFixture: &teamServiceFixture{}}
	cp := newBuildControlPlane(t, Options{
		Team:             &TeamBinding{Owner: "alice@example.com", Service: team},
		ObserveWorkspace: observePlacementTestWorkspace(&failWorkspaceRead),
	})
	user := asCaller("alice@example.com", CallerUser)
	a := orderedAgreementFixture(t, cp, "a-refunds")
	b := orderedAgreementFixture(t, cp, "b-receipt", a)
	c := orderedAgreementFixture(t, cp, "c-audit", a, b)
	card, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: c.ChangeID})
	require.NoError(t, err)
	saved := numberedTargetFixture(t, cp, card, 1)
	saved.Targets[0].Agreements = []buildAgreement{a, b, c}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	// Keep target preparation from running while the owner makes these changes.
	cp.workingCopyTurn <- struct{}{}
	defer func() { <-cp.workingCopyTurn }()
	request := func(agreement buildAgreement, id string) *genhighbay.SetAsideChangePayload {
		return &genhighbay.SetAsideChangePayload{
			Agreement: agreement.reference(),
			From: genhighbay.NewAgreementPlacementCurrentTarget(&genhighbay.AgreementPlacementBranchCurrentTarget{
				TargetID: genhighbay.BuildTargetID(id),
			}),
		}
	}
	for _, tc := range []struct {
		name, refusal string
		agreement     buildAgreement
	}{
		{"missing", "not_found", buildAgreement{ChangeID: "unknown", RequestRevision: a.RequestRevision}},
		{"older revision", "conflict", buildAgreement{ChangeID: a.ChangeID, RequestRevision: strings.Repeat("0", 64)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := readBuildFile(t, cp, saved.ChangeID)
			_, err := cp.SetAsideChange(user, request(tc.agreement, saved.AttemptID))
			assertRefused(t, err, tc.refusal)
			assert.Equal(t, before, readBuildFile(t, cp, saved.ChangeID))
		})
	}
	effect, err := cp.SetAsideChange(user, request(b, saved.AttemptID))
	require.NoError(t, err)
	assert.Equal(t, "stays_open", effect.Build)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, view.OpenBuild)
	prefix := view.OpenBuild.TargetProgress.Target
	assert.Equal(t, []*genhighbay.BuildAgreement{a.reference()}, prefix.Agreements)
	assert.Equal(t, []*genhighbay.BuildAgreement{b.reference()}, view.SetAsideAgreements)
	assert.Equal(t, []*genhighbay.BuildAgreement{c.reference()}, view.PreparingAgreements)
	assert.Empty(t, team.stopped)
	_, err = cp.SetAsideChange(user, request(a, saved.AttemptID))
	var changed *genhighbay.BuildTargetChanged
	require.ErrorAs(t, err, &changed)
	assert.Equal(t, prefix, changed.Target)
	team.onStop = func(ctx context.Context) error {
		view, err := cp.GetWorkspace(ctx)
		if assert.NoError(t, err) {
			assert.Nil(t, view.OpenBuild)
		}
		return nil
	}
	ended, err := cp.SetAsideChange(user, request(a, string(prefix.ID)))
	require.NoError(t, err)
	assert.Equal(t, "ended", ended.Build)
	assert.Equal(t, []BuildIdentity{{ChangeID: saved.ChangeID, StartedAt: saved.StartedAt}}, team.stopped)
	// Sending the same request again finds it set aside: it claims no build
	// effect and stops nothing more.
	again, err := cp.SetAsideChange(user, request(a, string(prefix.ID)))
	require.NoError(t, err)
	assert.Equal(t, "unchanged", again.Build)
	assert.Len(t, team.stopped, 1)

	for _, tc := range []struct {
		name, refusal string
		agreement     buildAgreement
	}{
		{"missing", "not_found", buildAgreement{ChangeID: "unknown", RequestRevision: a.RequestRevision}},
		{"not set aside", "conflict", c},
	} {
		t.Run("restore "+tc.name, func(t *testing.T) {
			err := cp.RestoreSetAsideChange(user, tc.agreement.reference())
			assertRefused(t, err, tc.refusal)
		})
	}
	failWorkspaceRead.Store(true)
	assertPlacementAcknowledged(t, cp, user, "/build/set-aside/restore",
		fmt.Sprintf(`{"change_id":%q,"request_revision":%q}`, a.ChangeID, a.RequestRevision))
	_, err = cp.GetWorkspace(user)
	assert.ErrorContains(t, err, "workspace read interrupted")
	failWorkspaceRead.Store(false)
	restored, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.BuildAgreement{b.reference()}, restored.SetAsideAgreements)
	assert.Equal(t, []*genhighbay.BuildAgreement{a.reference()}, restored.ReadyAgreements)
	// Setting aside a waiting agreement changes no build.
	waiting, err := cp.SetAsideChange(user, &genhighbay.SetAsideChangePayload{
		Agreement: a.reference(), From: genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
	})
	require.NoError(t, err)
	assert.Equal(t, "unchanged", waiting.Build)
}

// TestSetAsideFinishesAPublishedSave ends a build whose save published the
// closed record and then failed: the reply is that error, so the page treats
// it as unconfirmed, yet Set aside itself stops the ended build's workers and
// a later read shows the build closed with the agreement set aside.
func TestSetAsideFinishesAPublishedSave(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// fail makes the save fail after it publishes the closed record.
		fail func(t *testing.T, cp *ControlPlane)
		// err is the error type the save returns.
		err any
	}{
		{
			name: "flushing the record's directory failed",
			fail: func(t *testing.T, cp *ControlPlane) {
				cp.mu.Lock()
				cp.cards.syncBuildDir = func(*os.File) error { return errors.New("flush failed") }
				cp.mu.Unlock()
			},
			err: new(*unflushedSaveError),
		},
		{
			// A file where the merge comparisons folder belongs makes the
			// removal of the closed build's comparison fail for every user.
			name: "removing the closed build's merge comparison failed",
			fail: func(t *testing.T, cp *ControlPlane) {
				require.NoError(t, os.WriteFile(filepath.Join(cp.cards.dir, mergeReviewDirectory), nil, 0o600))
			},
			err: new(*leftoverFilesError),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			team := &mergeLifecycleTeam{teamServiceFixture: &teamServiceFixture{}}
			cp := newBuildControlPlane(t, Options{Team: &TeamBinding{Owner: "alice@example.com", Service: team}})
			user := asCaller("alice@example.com", CallerUser)
			a := orderedAgreementFixture(t, cp, "a-refunds")
			card, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: a.ChangeID})
			require.NoError(t, err)
			saved := numberedTargetFixture(t, cp, card, 1)
			saved.Targets[0].Agreements = []buildAgreement{a}
			saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
			tc.fail(t, cp)

			_, err = cp.SetAsideChange(user, &genhighbay.SetAsideChangePayload{
				Agreement: a.reference(),
				From: genhighbay.NewAgreementPlacementCurrentTarget(&genhighbay.AgreementPlacementBranchCurrentTarget{
					TargetID: genhighbay.BuildTargetID(saved.AttemptID),
				}),
			})
			assert.ErrorAs(t, err, tc.err)
			assert.Equal(t, []BuildIdentity{{ChangeID: saved.ChangeID, StartedAt: saved.StartedAt}}, team.stopped)
			view, err := cp.GetWorkspace(user)
			require.NoError(t, err)
			assert.Nil(t, view.OpenBuild)
			assert.Equal(t, []*genhighbay.BuildAgreement{a.reference()}, view.SetAsideAgreements)
			cp.mu.Lock()
			state, err := cp.cards.loadProjectBuilds()
			cp.mu.Unlock()
			require.NoError(t, err)
			require.Len(t, state.Finished, 1)
			ended := state.Finished[0]
			assert.Equal(t, BuildIdentity{ChangeID: saved.ChangeID, StartedAt: saved.StartedAt},
				BuildIdentity{ChangeID: ended.ChangeID, StartedAt: ended.StartedAt})
			assert.Nil(t, ended.Merge)
		})
	}
}

// observePlacementTestWorkspace makes the separate Workspace read fail after
// a test saves an owner action, without changing the card or its project.
func observePlacementTestWorkspace(fail *atomic.Bool) func(context.Context, string) (WorkspaceObservation, error) {
	return func(ctx context.Context, dir string) (WorkspaceObservation, error) {
		if fail.Load() {
			return WorkspaceObservation{}, errors.New("workspace read interrupted")
		}
		return observeEstablishedTestWorkspace(ctx, dir)
	}
}

// assertPlacementAcknowledged checks the generated route's response when a
// fresh Workspace read is unavailable.
func assertPlacementAcknowledged(t *testing.T, cp *ControlPlane, owner context.Context, path, payload string) {
	t.Helper()
	principal, ok := PrincipalFromContext(owner)
	require.True(t, ok)
	handler := NewHTTPHandler(cp, func(*http.Request) (Principal, error) { return principal, nil })
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(payload))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(BrowserBuildHeader, ViewsPageScriptSHA256)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	assert.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
	assert.Empty(t, response.Body.String())
}

// TestAddToBuildRefusesNonReadySelection refuses a skipped ready agreement
// and a design whose earlier agreements need reconciliation.
func TestAddToBuildRefusesNonReadySelection(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	user := asCaller("alice@example.com", CallerUser)
	a := orderedAgreementFixture(t, cp, "a-refunds")
	b := orderedAgreementFixture(t, cp, "b-receipt", a)
	c := orderedAgreementFixture(t, cp, "c-audit", a)
	view, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Equal(t, []*genhighbay.BuildAgreement{a.reference(), b.reference()}, view.ReadyAgreements)
	require.Equal(t, []*genhighbay.BuildAgreement{c.reference()}, view.PreparingAgreements)
	for _, tc := range []struct {
		name, refusal, message string
		agreement              buildAgreement
	}{
		{"skips the first ready agreement", "conflict", "choose their first changes in order", b},
		{"requires reconciliation", "unprocessable", "must be reconciled", c},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cp.AddToBuild(user, &genhighbay.AddToBuildPayload{
				Agreements: []*genhighbay.BuildAgreement{tc.agreement.reference()},
				Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
			})
			assertRefusalSays(t, err, tc.refusal, tc.message)
			assertNoBuildSaved(t, cp, tc.agreement.ChangeID)
		})
	}
}

// TestAddToBuildChecksTheGroupManifest keeps the paused build available when
// the group's final agreement cannot use its project commit.
func TestAddToBuildChecksTheGroupManifest(t *testing.T) {
	t.Parallel()
	opts := Options{
		CardsDir: t.TempDir(), WorkspaceDir: t.TempDir(),
		Verification: &VerificationConfig{RunsDir: t.TempDir()},
	}
	cp := newBuildControlPlane(t, opts)
	owner := asCaller("alice@example.com", CallerUser)
	repo := cp.currentWorkspaceDir()
	mod, err := os.ReadFile(filepath.Join(repo, "go.mod"))
	require.NoError(t, err)
	beforeMod := string(mod) + "\n// Project module before the build.\n"
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": beforeMod})
	productionBuildGit(t, repo, "commit", "-m", "Record the project's build dependencies", "--", "go.mod")

	a := orderedAgreementFixture(t, cp, "a-refunds")
	record := loadMetadataRecord(t, cp, a.ChangeID)
	saved := numberedTargetFixture(t, cp, record.card, 1)
	saved.Paused = true
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	service := saved.Slices[0].ServiceKey
	copy, err := testwriter.MakeCopy(t.Context(), repo, testwriter.BuilderSlotRole(0),
		testwriter.SliceBranch(saved.Number, service), saved.CurrentBaseCommit())
	require.NoError(t, err)
	const workInProgress = "Work in progress\n"
	writeWorkspaceFiles(t, copy.Project(), map[string]string{"notes.txt": workInProgress})
	files := &genhighbay.ListBuildWorkingCopyFilesPayload{
		TargetID: genhighbay.BuildTargetID(saved.Targets[0].ID), ServiceKey: service,
	}
	listing, err := cp.ListBuildWorkingCopyFiles(owner, files)
	require.NoError(t, err)
	require.Len(t, listing.Files, 1)
	buildBefore := readBuildFile(t, cp, a.ChangeID)

	// The first selected agreement replaces the build's existing request on
	// the same source. Only the final agreement needs the newer go.mod.
	prior := record.revisionInForce()
	replacement := *record.card
	replacement.Prompt += " Include online orders."
	replacement.RequestRevision, err = computeCanonicalRevision(&replacement, record.owner, record.designCommit)
	require.NoError(t, err)
	record.card = &replacement
	record.rememberDesign(prior)
	saveMetadataRecord(t, cp, record)
	first := buildAgreement{ChangeID: a.ChangeID, RequestRevision: replacement.RequestRevision}
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": string(mod) + "\n// New project dependencies.\n"})
	productionBuildGit(t, repo, "commit", "-m", "Update project dependencies", "--", "go.mod")
	final := orderedAgreementFixture(t, cp, "b-receipts", first)
	selection := &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{first.reference(), final.reference()},
		Base: genhighbay.NewActiveBuildStateCurrentTarget(&genhighbay.ActiveBuildStateBranchCurrentTarget{
			TargetID: files.TargetID,
		}),
	}

	// A missing Git blob is a retryable read failure, even when the saved
	// commit names it. Restore it before retrying the same request.
	blob := productionBuildGit(t, repo, "rev-parse", saved.Targets[0].ProjectCommit+":go.mod")
	object := filepath.Join(repo, ".git", "objects", blob[:2], blob[2:])
	require.NoError(t, os.Rename(object, object+".held"))
	_, readErr := cp.AddToBuild(owner, selection)
	require.NoError(t, os.Rename(object+".held", object))
	require.Error(t, readErr)
	assertRefused(t, readErr, "unavailable")
	assert.Equal(t, buildBefore, readBuildFile(t, cp, a.ChangeID))

	_, err = cp.AddToBuild(owner, selection)
	require.Error(t, err)
	assertRefusalSays(t, err, "design_changed_outside", "go.mod")
	require.NoError(t, cp.Close())
	cp = newBuildControlPlane(t, opts)
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.NotNil(t, view.OpenBuild)
	progress := view.OpenBuild.TargetProgress
	require.NotNil(t, progress)
	assert.Equal(t, files.TargetID, progress.Target.ID)
	assert.True(t, progress.Paused)
	assert.Equal(t, []*genhighbay.BuildAgreement{a.reference()}, progress.Target.Agreements)
	assert.Equal(t, selection.Agreements, view.ReadyAgreements)
	assert.Equal(t, buildBefore, readBuildFile(t, cp, a.ChangeID))
	reopened, err := cp.GetBuildWorkingCopyFile(owner, &genhighbay.GetBuildWorkingCopyFilePayload{
		TargetID: files.TargetID, ServiceKey: service, Revision: listing.Revision, File: gitPathKey("notes.txt"),
	})
	require.NoError(t, err)
	text, ok := reopened.Current.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, workInProgress, string(text))

	// A later agreement that explicitly approves the exact go.mod already
	// in the paused build can enter it, even when reviewed on another commit.
	record = loadMetadataRecord(t, cp, final.ChangeID)
	agreed := readDesignFixture(t, cp, record.designCommit)
	agreed["go.mod"] = beforeMod
	record.designCommit = saveDesignFixture(t, cp, agreed)
	record.architecture.DesignDigest = designeval.SnapshotDigest(agreed)
	record.dependencyReview, err = compareProposalDependencies(t.Context(), repo, record.madeFrom, agreed)
	require.NoError(t, err)
	record.card.RequestRevision, err = computeCanonicalRevisionWithEvidence(
		record.card, record.owner, record.designCommit, record.designDeps, record.stories, nil, nil, record.dependencyReview,
		nil, record.madeFrom,
	)
	require.NoError(t, err)
	saveMetadataRecord(t, cp, record)
	compatible := buildAgreement{ChangeID: final.ChangeID, RequestRevision: record.card.RequestRevision}
	selection.Agreements[1] = compatible.reference()
	cp.workingCopyTurn <- struct{}{}
	defer func() { <-cp.workingCopyTurn }()
	added, err := cp.AddToBuild(owner, selection)
	require.NoError(t, err)
	assert.True(t, added.Paused)
	assert.Equal(t, selection.Agreements, added.Target.Agreements)
	assert.NotEqual(t, files.TargetID, added.Target.ID)
}

// TestBuildOrdersLaterAgreementOnRefreshedSource keeps a later agreement
// out of the target until the Architect reviews it on the earlier source.
func TestBuildOrdersLaterAgreementOnRefreshedSource(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	owner := asCaller("alice@example.com", CallerUser)
	a := orderedAgreementFixture(t, cp, "a-refunds")
	b := orderedAgreementFixture(t, cp, "b-receipt", a)
	record := loadMetadataRecord(t, cp, a.ChangeID)
	original := record.revisionInForce()
	next := original
	next.madeFrom = cloneMadeFromSnapshot(original.madeFrom)
	next.madeFrom.Start.ProjectCommit = strings.Repeat("f", 40)
	next.madeFrom.Start.Origin = projectRefreshOrigin
	refreshed, err := record.confirmedRevisionIdentity(record.card, &next, record.decisionAnswers, nil, false)
	require.NoError(t, err)
	card := *record.card
	card.RequestRevision = refreshed
	record.card, record.madeFrom = &card, next.madeFrom
	record.rememberDesign(original)
	saveMetadataRecord(t, cp, record)

	earlier := buildAgreement{ChangeID: a.ChangeID, RequestRevision: refreshed}
	workspace, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.BuildAgreement{earlier.reference()}, workspace.ReadyAgreements)
	assert.Equal(t, []*genhighbay.BuildAgreement{b.reference()}, workspace.PreparingAgreements)
	_, err = cp.AddToBuild(owner, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{earlier.reference(), b.reference()},
		Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	})
	assertRefusalSays(t, err, "unprocessable", "must be reconciled")
	assertNoBuildSaved(t, cp, a.ChangeID)
	principal, _ := PrincipalFromContext(owner)
	cp.mu.Lock()
	err = cp.checkReadyAgreements(owner, principal, []buildAgreement{earlier}, nil)
	cp.mu.Unlock()
	require.NoError(t, err, "the owner can proceed with the first agreement")

	const landedTarget = "earlier-build"
	state := projectBuilds{Finished: []finishedBuild{{
		Targets: []buildTarget{{ID: landedTarget, ProjectCommit: next.madeFrom.projectCommit(), Agreements: []buildAgreement{earlier}}},
		Merge:   &buildMerge{TargetID: landedTarget},
	}}}
	later := loadMetadataRecord(t, cp, b.ChangeID)
	afterLanding, err := cp.projectAgreements(t.Context(), []storedChangeCard{record, later}, state, madeFromRecord{})
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.BuildAgreement{b.reference()}, afterLanding.Preparing)
	assert.Empty(t, afterLanding.Ready)

	// A new evaluation reads the merged project commit. It relies on the
	// committed earlier design, so its list of unmerged predecessors is empty.
	onMergedSource := *later.card
	onMergedSource.BasedOn = nil
	onMergedSource.RequestRevision, err = computeCanonicalRevision(&onMergedSource, later.owner, later.designCommit)
	require.NoError(t, err)
	later.card = &onMergedSource
	later.madeFrom = cloneMadeFromSnapshot(later.madeFrom)
	later.madeFrom.ProjectCommit = strings.Repeat("e", 40)
	reconciled, err := cp.projectAgreements(t.Context(), []storedChangeCard{record, later}, state, madeFromRecord{})
	require.NoError(t, err)
	assert.Empty(t, reconciled.Preparing)
	assert.Equal(t, []*genhighbay.BuildAgreement{{
		ChangeID: b.ChangeID, RequestRevision: onMergedSource.RequestRevision,
	}}, reconciled.Ready)
}

// TestBuildMembershipKeepsStoppedPredecessor checks the owner's latest target
// and its stopped reason after both membership controls and Resume.
func TestBuildMembershipKeepsStoppedPredecessor(t *testing.T) {
	cp := newBuildControlPlane(t, Options{})
	owner := asCaller("alice@example.com", CallerUser)
	a := orderedAgreementFixture(t, cp, "a-refunds")
	b := orderedAgreementFixture(t, cp, "b-receipt", a)
	c := orderedAgreementFixture(t, cp, "c-audit", a, b)
	card, err := cp.GetChange(owner, &genhighbay.GetChangePayload{ChangeID: a.ChangeID})
	require.NoError(t, err)
	saved := numberedTargetFixture(t, cp, card, 1)
	failed := saved.Targets[0].buildTarget
	failed.ID, err = newStudioAttemptID()
	require.NoError(t, err)
	failed.Agreements = []buildAgreement{a, b}
	failed.DesignCommit = loadMetadataRecord(t, cp, b.ChangeID).designCommit
	saved.PendingTargets = []buildTargetTransition{{buildTarget: failed, PredecessorID: saved.Targets[0].ID}}
	saved.TargetSetup = buildTargetSetup{State: "stopped", Step: "prepare_base", Reason: "Fixture needs the operator."}
	saved.Paused = true
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})

	// No worker may enter the fixture's pending preparation. The calls must
	// save a stopped outcome before this turn is even available.
	cp.workingCopyTurn <- struct{}{}
	releaseTurn := sync.OnceFunc(func() { <-cp.workingCopyTurn })
	defer releaseTurn()
	added, err := cp.AddToBuild(owner, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{c.reference()},
		Base: genhighbay.NewActiveBuildStateCurrentTarget(&genhighbay.ActiveBuildStateBranchCurrentTarget{
			TargetID: genhighbay.BuildTargetID(failed.ID),
		}),
	})
	require.NoError(t, err)
	require.NotNil(t, added)
	assert.Equal(t, []*genhighbay.BuildAgreement{a.reference(), b.reference(), c.reference()}, added.Target.Agreements)
	stopped, ok := added.Setup.Progress.AsStopped()
	require.True(t, ok)
	assert.Equal(t, saved.TargetSetup.Reason, stopped.Reason)

	// Setup may still publish the preceding target's dependencies. An
	// unrelated go.mod cannot enter this queue on that assumption.
	repo := cp.currentWorkspaceDir()
	branch := productionBuildGit(t, repo, "branch", "--show-current")
	productionBuildGit(t, repo, "switch", "-c", "changed-go-mod")
	mod, err := os.ReadFile(filepath.Join(repo, "go.mod"))
	require.NoError(t, err)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod": string(mod) + "\nexclude example.com/unused v1.2.3\n",
	})
	productionBuildGit(t, repo, "commit", "-m", "Exclude an incompatible version", "--", "go.mod")
	incompatible := orderedAgreementFixture(t, cp, "d-incompatible", a, b, c)
	beforeRefusal := mustOpenBuildFile(t, cp)
	_, err = cp.AddToBuild(owner, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{incompatible.reference()},
		Base: genhighbay.NewActiveBuildStateCurrentTarget(&genhighbay.ActiveBuildStateBranchCurrentTarget{
			TargetID: added.Target.ID,
		}),
	})
	assertRefusalSays(t, err, "conflict", "Retry build setup")
	assert.Equal(t, beforeRefusal, mustOpenBuildFile(t, cp))
	productionBuildGit(t, repo, "switch", branch)

	effect, err := cp.SetAsideChange(owner, &genhighbay.SetAsideChangePayload{
		Agreement: c.reference(),
		From: genhighbay.NewAgreementPlacementCurrentTarget(&genhighbay.AgreementPlacementBranchCurrentTarget{
			TargetID: added.Target.ID,
		}),
	})
	require.NoError(t, err)
	// The build stays open while its stopped setup prepares nothing.
	assert.Equal(t, "stays_open", effect.Build)
	view, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.NotNil(t, view.OpenBuild)
	latest := view.OpenBuild.TargetProgress
	require.NotNil(t, latest)
	assert.NotEqual(t, added.Target.ID, latest.Target.ID)
	assert.Equal(t, []*genhighbay.BuildAgreement{a.reference(), b.reference()}, latest.Target.Agreements)
	assert.Equal(t, []*genhighbay.BuildAgreement{c.reference()}, view.SetAsideAgreements)
	assert.Equal(t, added.Setup.Progress, latest.Setup.Progress)
	releaseTurn()
	_, err = cp.FinishBuildSetup(owner, &genhighbay.FinishBuildSetupPayload{TargetID: added.Target.ID})
	var changed *genhighbay.BuildTargetChanged
	require.ErrorAs(t, err, &changed)
	assert.Equal(t, latest.Target, changed.Target)

	resumed, err := cp.ResumeBuild(owner, &genhighbay.ResumeBuildPayload{TargetID: latest.Target.ID})
	require.NoError(t, err)
	require.NotNil(t, resumed)
	assert.False(t, resumed.Paused)
	assert.Equal(t, latest.Setup.Progress, resumed.Setup.Progress)
	assert.Equal(t, resumed, mustStartedBuild(t, cp, owner, a.ChangeID).TargetProgress)
}

// orderedAgreementFixture pins prior saved agreements without re-running the
// compiler for a test of the project's placement and selection rules.
func orderedAgreementFixture(t *testing.T, cp *ControlPlane, id string, basis ...buildAgreement) buildAgreement {
	t.Helper()
	card := buildableChange(t, cp, id)
	record := loadMetadataRecord(t, cp, card.ChangeID)
	refs := make([]changeRevision, len(basis))
	for i, agreement := range basis {
		refs[i] = changeRevision(agreement)
	}
	record.card.BasedOn = revisionReferences(refs)
	digest, err := computeCanonicalRevision(record.card, record.owner, record.designCommit)
	require.NoError(t, err)
	record.card.RequestRevision = digest
	saveMetadataRecord(t, cp, record)
	return buildAgreement{ChangeID: id, RequestRevision: digest}
}
