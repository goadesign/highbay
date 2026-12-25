// These tests exercise what the Skeptic and the team can read while one archived
// review's build evidence is unavailable.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// skepticPollTeam holds a work-read poll at the same place it ordinarily
// checks for replies, before it reads the saved queue or Git.
type skepticPollTeam struct {
	*teamServiceFixture
	peek         func(context.Context)
	acknowledged atomic.Int32
}

// BeginSkepticQueueRead counts acknowledgments only when the test's work
// result reaches the caller.
func (team *skepticPollTeam) BeginSkepticQueueRead() func() {
	return func() { team.acknowledged.Add(1) }
}

// PendingPersonAnswers waits at the test barrier before reading saved replies.
func (team *skepticPollTeam) PendingPersonAnswers(
	ctx context.Context, handle string,
) ([]*genhighbay.PersonQuestionAnswer, error) {
	team.peek(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return team.teamServiceFixture.PendingPersonAnswers(ctx, handle)
}

// TestDamagedSkepticRunPreservesIndependentWork keeps a current review and
// an Architect edit visible while only a historical review is unresolved.
func TestDamagedSkepticRunPreservesIndependentWork(t *testing.T) {
	t.Parallel()
	f, _, waivedID := buildWithSupersededWaiverFixture(t)
	cp := f.cp
	owner := cp.team.Owner
	skeptic := asCaller(owner, CallerSkeptic)
	f.writeReport(t, passingReport)
	design := baseStudioSystemEval()
	design.Decisions = nil
	op := seedStudioRefreshOp(t, cp, owner, strings.Repeat("e", 32), "independent-review", design)
	current, err := proposeWithBriefFixture(t, cp, asCaller(owner, CallerGuide), "Record the rollback receipt.", &genhighbay.ProposeChangePayload{
		ChangeID: "independent-review", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	currentID := fixtureReviewID(t, cp, current.ChangeID, current.RequestRevision)
	edit, err := cp.SubmitDesignChangeRequest(asCaller(owner, CallerUser), &genhighbay.SubmitDesignChangeRequestPayload{
		ChangeID: current.ChangeID, RequestRevision: current.RequestRevision,
		Text: "Explain when the receipt arrives.", IdempotencyKey: "explain-receipt",
		Subject: &genhighbay.DesignChangeSubject{Target: genhighbay.NewDesignChangeTargetScope(&genhighbay.DesignChangeScope{})},
	})
	require.NoError(t, err)
	oldNotice, err := appendSkepticAssignment(nil, f.payload.ChangeID, string(waivedID))
	require.NoError(t, err)
	newNotice, err := appendSkepticAssignment(nil, current.ChangeID, string(currentID))
	require.NoError(t, err)
	resultPath := filepath.Join(cp.runsDir, f.payload.RunID, "result.json")
	readable, err := os.ReadFile(resultPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(resultPath, []byte("{"), 0o600))

	t.Run("notices", func(t *testing.T) {
		notices, err := cp.assignmentGenerations(t.Context())
		require.NoError(t, err)
		assert.True(t, notices.SkepticHasWork)
		assert.Equal(t, oldNotice, notices.UnresolvedSkeptic)
		assert.Contains(t, notices.Unread, newNotice[0])
		assert.NotContains(t, notices.Unread, oldNotice[0])
		assert.True(t, slices.ContainsFunc(notices.Unread, func(work AssignmentGeneration) bool {
			return work.Role == "guide" && work.ArchitectTask != nil &&
				work.ArchitectTask.ChangeID == current.ChangeID && work.ArchitectTask.UpdateID == edit.UpdateID
		}), "the saved Architect edit still has a delivery generation")
		assert.False(t, notices.Merged)
	})
	_, err = cp.GetSkepticAssignment(skeptic)
	assertRefused(t, err, "unavailable")
	_, found, err := cp.oldestOwedSkepticChange(skeptic)
	assert.ErrorIs(t, err, errBuildRunsUnreadable)
	assert.False(t, found, "the unresolved historical review is first")
	before := loadMetadataRecord(t, cp, current.ChangeID)
	_, err = cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID: current.ChangeID, ReviewID: currentID, ReviewedRevision: current.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	assertRefused(t, err, "unavailable")
	after := loadMetadataRecord(t, cp, current.ChangeID)
	assert.Equal(t, before.savedAt, after.savedAt)
	assert.Empty(t, after.latest().skepticPass.ReportDigest)

	var resumed atomic.Int32
	team := &teamServiceFixture{ensureSkeptic: func(context.Context) error {
		resumed.Add(1)
		return nil
	}}
	opts := Options{
		CardsDir: cp.cards.dir, WorkspaceDir: f.repo, Verification: cp.verifier.(storedVerification).cfg,
		Team: &TeamBinding{Owner: owner, Service: team},
	}
	require.NoError(t, cp.Close())
	reopened := pageControlPlane(t, opts)
	_, err = reopened.GetSkepticAssignment(skeptic)
	assertRefused(t, err, "unavailable")
	require.NoError(t, os.WriteFile(resultPath, readable, 0o600))
	assignment, err := reopened.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	oldest, ok := assignment.Work.AsEarlyAgreementOwed()
	require.True(t, ok)
	assert.Equal(t, waivedID, oldest.ReviewID)
	assert.Equal(t, 1, oldest.RemainingOwed)
	require.NoError(t, reopened.Close())
	assert.EqualValues(t, 1, resumed.Load(), "reopen launched for the independent current review")
}

// TestSkepticWaitRefreshesLandingEvidence changes the Git checkout or a run
// result after the first poll proved that the passing build had landed.
func TestSkepticWaitRefreshesLandingEvidence(t *testing.T) {
	t.Parallel()
	t.Run("checkout before the landing", func(t *testing.T) {
		checkSkepticWaitLandingChange(t, func(t *testing.T, f *mergeFixture, _ *ControlPlane, initialHead string) {
			t.Helper()
			productionBuildGit(t, f.repo, "switch", "--detach", initialHead)
		}, "")
	})
	t.Run("unreadable run result", func(t *testing.T) {
		checkSkepticWaitLandingChange(t, func(t *testing.T, f *mergeFixture, cp *ControlPlane, _ string) {
			t.Helper()
			path := filepath.Join(cp.runsDir, f.payload.RunID, "result.json")
			require.NoError(t, os.WriteFile(path, []byte("{"), 0o600))
		}, "unavailable")
	})
}

// checkSkepticWaitLandingChange holds the second read while one evidence
// source changes, without updating Highbay's saved build record.
func checkSkepticWaitLandingChange(
	t *testing.T, change func(*testing.T, *mergeFixture, *ControlPlane, string), wantError string,
) {
	t.Helper()
	f, _, waivedID := buildWithSupersededWaiverFixture(t)
	f.writeReport(t, passingReport)
	initialHead := productionBuildGit(t, f.repo, "rev-parse", "HEAD")
	productionBuildGit(t, f.repo, "merge", "--ff-only", f.payload.CandidateCommit)
	cp := f.cp
	entered, proceed := make(chan struct{}), make(chan struct{})
	var peeks atomic.Int32
	team := &skepticPollTeam{teamServiceFixture: &teamServiceFixture{}, peek: func(ctx context.Context) {
		if peeks.Add(1) != 2 {
			return
		}
		close(entered)
		select {
		case <-proceed:
		case <-ctx.Done():
		}
	}}
	opts := Options{
		CardsDir: cp.cards.dir, WorkspaceDir: f.repo, Verification: cp.verifier.(storedVerification).cfg,
		Team: &TeamBinding{Owner: cp.team.Owner, Service: team},
	}
	require.NoError(t, cp.Close())
	reopened := pageControlPlane(t, opts)
	reopened.assignmentWait, reopened.assignmentPoll = 4*time.Second, 10*time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	skeptic := WithPrincipal(ctx, Principal{ID: cp.team.Owner, Kind: CallerSkeptic, CallerID: "skeptic"})
	type readResult struct {
		outcome *genhighbay.SkepticAssignmentOutcome
		err     error
	}
	result := make(chan readResult, 1)
	go func() {
		outcome, err := reopened.GetSkepticAssignment(skeptic)
		result <- readResult{outcome: outcome, err: err}
	}()
	select {
	case <-entered:
	case got := <-result:
		t.Fatalf("the wait ended before a second derivation: %v", got.err)
	case <-ctx.Done():
		t.Fatal("no second derivation started")
	}
	change(t, f, reopened, initialHead)
	close(proceed)
	select {
	case got := <-result:
		if wantError != "" {
			assertRefused(t, got.err, wantError)
			assert.Zero(t, team.acknowledged.Load())
			return
		}
		require.NoError(t, got.err)
		oldest, ok := got.outcome.Work.AsEarlyAgreementOwed()
		require.True(t, ok)
		assert.Equal(t, waivedID, oldest.ReviewID)
		assert.EqualValues(t, 1, team.acknowledged.Load())
	case <-ctx.Done():
		t.Fatal("the wait did not notice the changed build evidence")
	}
}

// TestSkepticWaitRefusesInternalDeadline proves that an internal deadline
// before the first proof is retryable, and client cancellation stays distinct.
func TestSkepticWaitRefusesInternalDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		team := &skepticPollTeam{teamServiceFixture: &teamServiceFixture{}, peek: func(ctx context.Context) {
			<-ctx.Done()
		}}
		cp := &ControlPlane{
			serverCtx: t.Context(), assignmentWait: 40 * time.Millisecond,
			team: TeamBinding{Owner: studioOwner, Service: team},
		}
		identity := Principal{ID: studioOwner, Kind: CallerSkeptic, CallerID: "skeptic"}
		_, err := cp.GetSkepticAssignment(WithPrincipal(t.Context(), identity))
		assertRefused(t, err, "unavailable")
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		_, err = cp.GetSkepticAssignment(WithPrincipal(ctx, identity))
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Zero(t, team.acknowledged.Load())
	})
}
