// This file proves the Skeptic work derivation: which review, recheck, or
// waived early-agreement review is owed, how owed items order, what
// based_on names, and that the served outcome and the submit result carry
// the next owed work from saved state alone.
package controlplane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
)

// skepticTestCard builds one saved revision card for derivation fixtures.
func skepticTestCard(changeID, revision, status string) *genhighbay.ChangeCard {
	return &genhighbay.ChangeCard{ChangeID: changeID, RequestRevision: revision, Status: status}
}

// TestDeriveSkepticOwed proves the pure derivation over saved records:
// fresh review, carried-defect recheck with based_on at the latest
// submitted review, waived early agreement, completed review, and
// oldest-first ordering.
func TestDeriveSkepticOwed(t *testing.T) {
	t.Parallel()
	r1 := strings.Repeat("a", 64)
	r2 := strings.Repeat("b", 64)
	r3 := strings.Repeat("c", 64)
	const firstReview = "review_aaaaaaaaaaaaaaaaaaaaaaaaaa"
	const defectReview = "review_bbbbbbbbbbbbbbbbbbbbbbbbbb"
	const waivedReview = "review_cccccccccccccccccccccccccc"
	noBuildRead := func() (*buildFile, error) {
		t.Error("the build is only read for a matching superseded waiver")
		return nil, errors.New("unexpected placement read")
	}
	derive := func(records ...storedChangeCard) []skepticOwedWork {
		queue, err := deriveSkepticOwed(records, noBuildRead)
		require.NoError(t, err)
		return queue.work
	}

	reviewRecord := storedChangeCard{
		card:          skepticTestCard("chg-review", r1, StatusConfirmed),
		owner:         studioOwner,
		revisionOrder: []string{r1},
		proposed: &storedRevision{
			card:          skepticTestCard("chg-review", r1, StatusNeedsConfirmation),
			systemEval:    baseStudioSystemEval(),
			skepticStatus: skepticStatusPending,
			skepticPass:   savedSkepticPass{ReviewID: firstReview, DraftSeq: 7},
			draftSeq:      7,
		},
	}
	owed := derive(reviewRecord)
	require.Len(t, owed, 1)
	assert.Equal(t, genhighbay.SkepticWorkKindReviewOwed, owed[0].kind)
	assert.Equal(t, "chg-review", owed[0].changeID)
	assert.Equal(t, firstReview, owed[0].reviewID)
	assert.Equal(t, r1, owed[0].reviewedRevision)
	assert.Empty(t, owed[0].basedOn, "a first review has no earlier submitted review to compare against")
	assert.Empty(t, owed[0].defectIDs)

	// Fable's based_on case: review at r1, failed recheck at r2, pending
	// r3 carrying the still-open defect owes a recheck based on r2.
	recheckRecord := storedChangeCard{
		card:          skepticTestCard("chg-recheck", r1, StatusConfirmed),
		owner:         studioOwner,
		revisionOrder: []string{r1, r2, r3},
		proposed: &storedRevision{
			card:          skepticTestCard("chg-recheck", r3, StatusNeedsConfirmation),
			systemEval:    baseStudioSystemEval(),
			skepticStatus: skepticStatusPending,
			skepticPass:   savedSkepticPass{ReviewID: defectReview, DraftSeq: 9},
			draftSeq:      9,
			skepticFindings: []*genhighbay.SkepticFinding{{
				ID:               "finding-1",
				Kind:             "defect",
				ReviewedRevision: r1,
				Rechecks:         []*genhighbay.SkepticRecheck{{ReviewedRevision: r2, Outcome: "failed"}},
			}},
		},
	}
	owed = derive(recheckRecord)
	require.Len(t, owed, 1)
	assert.Equal(t, genhighbay.SkepticWorkKindRecheckOwed, owed[0].kind)
	assert.Equal(t, defectReview, owed[0].reviewID)
	assert.Equal(t, []string{"finding-1"}, owed[0].defectIDs)
	assert.Equal(t, r2, owed[0].basedOn, "based_on is the latest submitted review, not the first")

	earlyRecord := storedChangeCard{
		card:                 skepticTestCard("chg-early", r1, StatusConfirmed),
		owner:                studioOwner,
		revisionOrder:        []string{r1},
		earlyAgreementReview: savedEarlyAgreementReview{ReviewID: waivedReview, ProposalRevision: r1},
	}
	owed = derive(earlyRecord)
	require.Len(t, owed, 1)
	assert.Equal(t, genhighbay.SkepticWorkKindEarlyAgreementOwed, owed[0].kind)
	assert.Equal(t, waivedReview, owed[0].reviewID)
	assert.Equal(t, r1, owed[0].reviewedRevision)

	doneRecord := storedChangeCard{
		card:          skepticTestCard("chg-done", r1, StatusConfirmed),
		owner:         studioOwner,
		revisionOrder: []string{r1},
		systemEval:    baseStudioSystemEval(),
		skepticStatus: skepticStatusReviewed,
		draftSeq:      3,
	}
	assert.Empty(t, derive(doneRecord), "a completed review owes nothing")

	// Ordering is oldest draft first: the longest-waiting proposal is
	// reviewed first, matching the assignment-notice order. The snapshot
	// counts what waits behind the returned item.
	both := derive(reviewRecord, recheckRecord)
	require.Len(t, both, 2)
	assert.Equal(t, "chg-review", both[0].changeID)
	assert.Equal(t, "chg-recheck", both[1].changeID)
	queue, err := deriveSkepticOwed([]storedChangeCard{reviewRecord, recheckRecord}, noBuildRead)
	require.NoError(t, err)
	snap := queue.snapshot(skepticBuildObservation{})
	require.NotNil(t, snap.owed)
	assert.Equal(t, 1, snap.remainingOwed)
}

// TestDeriveSupersededSkepticWork exercises the exact Agreement occurrence
// and its saved placement, including a build that has stopped preparing.
func TestDeriveSupersededSkepticWork(t *testing.T) {
	t.Parallel()
	agreed, current := strings.Repeat("a", 64), strings.Repeat("b", 64)
	waivedProposal, latestProposal := strings.Repeat("c", 64), strings.Repeat("d", 64)
	const changeID = "chg-waived"
	const waivedID = "review_aaaaaaaaaaaaaaaaaaaaaaaaaa"
	const nextID = "review_bbbbbbbbbbbbbbbbbbbbbbbbbb"
	agreement := buildAgreement{ChangeID: changeID, RequestRevision: agreed}
	currentAgreement := buildAgreement{ChangeID: changeID, RequestRevision: current}
	oldTarget := buildTarget{ID: "earlier", Agreements: []buildAgreement{agreement}}
	newTarget := buildTarget{ID: "latest", Agreements: []buildAgreement{currentAgreement}}
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	published := buildFile{ChangeID: changeID, StartedAt: started, Targets: []publishedBuildTarget{{buildTarget: oldTarget}}}
	interrupted := buildFile{
		TargetSetup:    buildTargetSetup{State: "stopped"},
		PendingBaseGen: &pendingBaseGeneration{Target: &oldTarget},
	}
	newer := published
	newer.PendingTargets = []buildTargetTransition{{buildTarget: newTarget}}
	dropped := madeFromRecord{Start: madeFromStart{Dropped: &droppedBuild{ChangeID: changeID, StartedAt: started}}}
	finished := finishedBuild{Targets: []buildTarget{oldTarget}, Merge: &buildMerge{TargetID: oldTarget.ID}, ChecksOnly: true}
	checksAgain := buildFile{TestWriterOnly: true, Targets: published.Targets}
	setAside := []buildAgreement{agreement}
	unreadable := errors.New("build record unreadable")
	for _, tc := range []struct {
		name       string
		builds     projectBuilds
		provenance madeFromRecord
		loadErr    error
		repeated   bool
		owed       bool
	}{
		{name: "no placement"},
		{name: "published target", builds: projectBuilds{Current: &published}, owed: true},
		{name: "stopped setup", builds: projectBuilds{Current: &interrupted}, owed: true},
		{name: "target replaced", builds: projectBuilds{Current: &newer}},
		{name: "dropped build", builds: projectBuilds{Current: &published}, provenance: dropped},
		{name: "set aside after drop", builds: projectBuilds{Current: &published, SetAside: setAside}, provenance: dropped},
		{name: "set aside without a build", builds: projectBuilds{SetAside: setAside}},
		{name: "closed checks", builds: projectBuilds{Finished: []finishedBuild{finished}}},
		{name: "accepted checks again", builds: projectBuilds{Current: &checksAgain, Finished: []finishedBuild{finished}}, owed: true},
		{name: "same content agreed again", builds: projectBuilds{Current: &published}, repeated: true},
		{name: "unreadable build record", loadErr: unreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := storedChangeCard{
				card: skepticTestCard(changeID, current, StatusConfirmed),
				proposed: &storedRevision{
					card:          skepticTestCard(changeID, latestProposal, StatusNeedsConfirmation),
					systemEval:    baseStudioSystemEval(),
					skepticStatus: skepticStatusPending,
					skepticPass:   savedSkepticPass{ReviewID: nextID, DraftSeq: 9},
				},
				designHistory: map[string]savedHistoricalDesign{
					agreed: {Revision: &proposedFile{SkepticPass: savedSkepticPass{DraftSeq: 2}}},
				},
				waivedReviewHistory: map[string]savedEarlyAgreementReview{
					waivedID: {ReviewID: waivedID, ProposalRevision: waivedProposal, AgreedRevision: agreed, DraftSeq: 2},
				},
			}
			if tc.repeated {
				record.designHistory[agreed].Revision.SkepticPass.DraftSeq = 7
			}
			reads := 0
			queue, err := deriveSkepticOwed([]storedChangeCard{record}, func() (*buildFile, error) {
				reads++
				return tc.builds.savedOpenBuild(tc.provenance), tc.loadErr
			})
			if tc.loadErr != nil {
				assert.ErrorIs(t, err, tc.loadErr)
				require.Len(t, queue.work, 2)
				assert.Equal(t, skepticReviewUnresolved, queue.work[0].eligibility(false, err))
				assert.Equal(t, nextID, queue.work[1].reviewID)
				assert.Equal(t, skepticReviewOwed, queue.work[1].eligibility(false, err))
				return
			}
			require.NoError(t, err)
			if tc.repeated {
				assert.Zero(t, reads)
			} else {
				assert.Equal(t, 1, reads)
			}
			owed := queue.work
			if tc.owed {
				require.Len(t, owed, 2)
				assert.Equal(t, genhighbay.SkepticWorkKindEarlyAgreementOwed, owed[0].kind)
				assert.Equal(t, waivedID, owed[0].reviewID)
				afterLanding := queue.snapshot(skepticBuildObservation{landed: true})
				require.NotNil(t, afterLanding.owed)
				assert.Equal(t, nextID, afterLanding.owed.reviewID)
				assert.Zero(t, afterLanding.remainingOwed)
			} else {
				require.Len(t, owed, 1)
				assert.Equal(t, nextID, owed[0].reviewID)
			}
		})
	}
}

// pausedSkepticAnswerLookup holds the assignment between its wait snapshot
// and its final response while a new proposal is saved.
type pausedSkepticAnswerLookup struct {
	teamServiceFixture
	started chan struct{}
	release chan struct{}
}

// PendingPersonAnswers lets the test advance the saved proposal before the read resumes.
func (team *pausedSkepticAnswerLookup) PendingPersonAnswers(
	ctx context.Context, _ string,
) ([]*genhighbay.PersonQuestionAnswer, error) {
	close(team.started)
	select {
	case <-team.release:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TestGetSkepticAssignmentServesTheCurrentRevision replaces a proposal while
// an assignment read is between selecting work and returning it.
func TestGetSkepticAssignmentServesTheCurrentRevision(t *testing.T) {
	t.Parallel()
	team := &pausedSkepticAnswerLookup{started: make(chan struct{}), release: make(chan struct{})}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: team}})
	guide := asCaller(studioOwner, CallerGuide)
	design := baseStudioSystemEval()
	design.Decisions = nil
	first := seedStudioAuthoredRefreshOp(t, cp, studioOwner, strings.Repeat("1", 32), "1", design, map[string]string{
		"docs/design/commander.md": "# Approval\nA request can wait indefinitely.\n",
	})
	card, err := proposeWithBriefFixture(t, cp, guide, "Require approval before rollback.", &genhighbay.ProposeChangePayload{
		ChangeID: "chg-current-skeptic", StoryRefreshOpID: &first, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	second := seedStudioAuthoredRefreshOp(t, cp, studioOwner, strings.Repeat("2", 32), "2", design, map[string]string{
		"docs/design/commander.md": "# Approval\nReject requests after they expire.\n",
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ctx = WithPrincipal(ctx, Principal{ID: studioOwner, CallerID: "skeptic", Kind: CallerSkeptic})
	type reply struct {
		outcome *genhighbay.SkepticAssignmentOutcome
		err     error
	}
	done := make(chan reply, 1)
	go func() {
		outcome, err := cp.GetSkepticAssignment(ctx)
		done <- reply{outcome, err}
	}()
	select {
	case <-team.started:
	case <-ctx.Done():
		t.Fatal("Skeptic read did not reach the pending-answer lookup")
	}
	latest, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
		RevisionNote: "Reject expired approvals", StoryRefreshOpID: &second,
		Analysis: studioCP1RevisionAnalysis(card.Examples),
	}))
	require.NoError(t, err)
	require.NotEqual(t, card.RequestRevision, latest.RequestRevision)
	close(team.release)
	result := <-done
	require.NoError(t, result.err)
	review, ok := result.outcome.Work.AsReviewOwed()
	require.True(t, ok)
	assert.Equal(t, latest.RequestRevision, review.ReviewedRevision)
}

// TestGetSkepticAssignmentOutcomes proves the served read and the submit
// envelope over the live review lifecycle: review owed, defect submitted,
// repair owed as recheck, verdict submitted, then no work; plus the
// no-saved-brief original and the bare no-work outcome.
func TestGetSkepticAssignmentOutcomes(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(studioOwner, CallerGuide)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	user := asCaller(studioOwner, CallerUser)
	// Owed outcomes return as soon as one derivation completes, so the
	// bound only needs to cover a derivation over the saved cards.
	cp.assignmentWait, cp.assignmentPoll = 10*time.Second, 5*time.Millisecond

	design := baseStudioSystemEval()
	design.Decisions = nil
	op1 := seedStudioAuthoredRefreshOp(t, cp, studioOwner, strings.Repeat("1", 32), "1", design, map[string]string{
		"docs/design/commander.md": "# Approval\nA late response can approve the rollback.\n",
	})
	card, err := proposeWithBriefFixture(t, cp, guide, "An approval must expire before a rollback can run late.", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-skeptic-work",
		StoryRefreshOpID: &op1,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)

	outcome, err := cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	reviewOwed, ok := outcome.Work.AsReviewOwed()
	require.True(t, ok, "a pending complete proposal owes a review")
	assert.Equal(t, card.ChangeID, reviewOwed.ChangeID)
	assert.Equal(t, card.RequestRevision, reviewOwed.ReviewedRevision)
	assert.Zero(t, reviewOwed.RemainingOwed)
	savedBrief, ok := reviewOwed.OriginalBrief.Origin.AsSavedBrief()
	require.True(t, ok, "the fixture saved a brief")
	assert.Equal(t, card.ChangeID, savedBrief.ChangeID)
	assert.Contains(t, outcome.NextActions, genhighbay.SkepticNextAction("get_brief"))
	assert.Contains(t, outcome.NextActions, genhighbay.SkepticNextAction("submit_design_review"))

	submitted, err := submitDesignReviewFixture(t, cp, skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID:         card.ChangeID,
		ReviewedRevision: card.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{{
			TargetKey:   "commander",
			Kind:        "defect",
			Title:       "A late response can approve a rollback",
			SkepticView: "An approval delivered after expiry still reaches the deploy controller.",
		}},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)
	_, noWork := submitted.Work.AsNoWork()
	assert.True(t, noWork, "after the only review is submitted, the envelope says no work")
	assert.Empty(t, submitted.NextActions, "no_work names no next call; the assignment notice wakes the Skeptic")

	defectID := savedSkepticFindings(t, cp, user, card.ChangeID, "")[0].ID

	op2 := seedStudioAuthoredRefreshOp(t, cp, studioOwner, strings.Repeat("2", 32), "2", design, map[string]string{
		"docs/design/commander.md": "# Approval\nThe receiver rejects expired approvals.\n",
	})
	revised, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID:         card.ChangeID,
		RequestRevision:  card.RequestRevision,
		Prompt:           card.Prompt,
		RevisionNote:     "Reject expired approvals at the receiver",
		StoryRefreshOpID: &op2,
		Analysis:         studioCP1RevisionAnalysis(card.Examples),
	}))
	require.NoError(t, err)

	outcome, err = cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	recheckOwed, ok := outcome.Work.AsRecheckOwed()
	require.True(t, ok, "the repaired proposal owes a defect verdict")
	assert.Equal(t, []string{defectID}, recheckOwed.DefectIds)
	assert.Equal(t, revised.RequestRevision, recheckOwed.ReviewedRevision)
	assert.Equal(t, card.RequestRevision, recheckOwed.BasedOn)

	// The recheck creates a Skeptic assignment without hiding the Architect's
	// independent repair notice for the still-open defect.
	assignments, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, assignments.SkepticHasWork)
	require.Len(t, assignments.Unread, 2)
	byRole := make(map[string]AssignmentGeneration)
	for _, notice := range assignments.Unread {
		byRole[notice.Role] = notice
	}
	assert.Equal(t, NoticeSkepticFollowup, byRole["guide"].NoticeKind)
	assert.Equal(t, card.ChangeID, byRole["guide"].ChangeID)
	assert.True(t, byRole["skeptic"].Owed())
	assert.NotEmpty(t, byRole["skeptic"].Generation)

	verdict, err := submitDesignReviewFixture(t, cp, skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID:         card.ChangeID,
		ReviewedRevision: revised.RequestRevision,
		Findings:         []*genhighbay.ReportedSkepticFinding{},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{{
			FindingID: defectID, Outcome: "passed", Observation: "The receiver rejected the expired approval.",
		}},
	})
	require.NoError(t, err)
	_, noWork = verdict.Work.AsNoWork()
	assert.True(t, noWork, "a passed recheck completes the owed work")
	assert.Empty(t, verdict.NextActions)

	// A change whose brief was never saved (a record from before saved
	// briefs) names the request recorded on the Change Card itself.
	op3 := seedStudioAuthoredRefreshOp(t, cp, studioOwner, strings.Repeat("3", 32), "3", design, map[string]string{
		"docs/design/commander.md": "# Approval\nCheck expiry again before sending.\n",
	})
	plain, err := proposeWithBriefFixture(t, cp, guide, "Check expiry before sending.", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-skeptic-work-plain",
		StoryRefreshOpID: &op3,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(filepath.Join(
		cp.cards.dir, briefsDirectory, briefDirectoryName(plain.ChangeID),
	)))
	outcome, err = cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	plainOwed, ok := outcome.Work.AsReviewOwed()
	require.True(t, ok)
	assert.Equal(t, plain.ChangeID, plainOwed.ChangeID)
	noBrief, ok := plainOwed.OriginalBrief.Origin.AsNoSavedBrief()
	require.True(t, ok, "no brief was saved for this change")
	assert.Equal(t, plain.ChangeID, noBrief.ChangeID)
	assert.Contains(t, outcome.NextActions, genhighbay.SkepticNextAction("get_change"))
	assert.NotContains(t, outcome.NextActions, genhighbay.SkepticNextAction("get_brief"))
}

// TestSkepticAssignmentAndAskPersonSubjectNameOldestOwedChange proves
// the work read, remaining_owed, and the Skeptic's ask_person subject all
// name the same change when two reviews are owed: the oldest draft first.
func TestSkepticAssignmentAndAskPersonSubjectNameOldestOwedChange(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: team}})
	guide := asCaller(studioOwner, CallerGuide)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	cp.assignmentWait, cp.assignmentPoll = 10*time.Second, 5*time.Millisecond

	design := baseStudioSystemEval()
	design.Decisions = nil
	proposeOwed := func(changeID, opID, dir string) *genhighbay.ChangeCard {
		op := seedStudioAuthoredRefreshOp(t, cp, studioOwner, opID, dir, design, map[string]string{
			"docs/design/commander.md": "# Approval\nA late response can approve the rollback.\n",
		})
		card, err := proposeWithBriefFixture(t, cp, guide, "An approval must expire before a rollback can run late.", &genhighbay.ProposeChangePayload{
			ChangeID:         changeID,
			StoryRefreshOpID: &op,
			Analysis:         studioCP1Analysis(),
		})
		require.NoError(t, err)
		return card
	}
	oldest := proposeOwed("chg-skeptic-oldest", strings.Repeat("3", 32), "3")
	proposeOwed("chg-skeptic-newer", strings.Repeat("4", 32), "4")

	outcome, err := cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	reviewOwed, ok := outcome.Work.AsReviewOwed()
	require.True(t, ok, "two pending proposals owe reviews")
	assert.Equal(t, oldest.ChangeID, reviewOwed.ChangeID, "the longest-waiting proposal is returned first")
	assert.Equal(t, 1, reviewOwed.RemainingOwed, "the newer review waits behind it")

	_, err = cp.AskPerson(skeptic, &genhighbay.AskPersonPayload{Question: "Which rollback window?"})
	require.NoError(t, err)
	require.Len(t, team.asked, 1)
	assert.Equal(t, oldest.ChangeID, askedChangeID(team.asked[0]),
		"the ask_person subject names the same change the work read returned")
}

// TestGetSkepticAssignmentNoWorkIsBare proves the waiting read returns the
// bare truthful outcome after its bounded wait: no waiting instruction and
// no next actions, so the Skeptic waits for its assignment notice instead
// of being told to read again.
func TestGetSkepticAssignmentNoWorkIsBare(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}}})
	cp.assignmentWait, cp.assignmentPoll = 400*time.Millisecond, 20*time.Millisecond

	outcome, err := cp.GetSkepticAssignment(asCaller(studioOwner, CallerSkeptic))
	require.NoError(t, err)
	_, ok := outcome.Work.AsNoWork()
	require.True(t, ok)
	assert.Empty(t, outcome.NextActions)
}
