// This test checks concurrent owner retries and an arriving independent report.
package controlplane

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestReviewLaunchCannotReplaceAReport keeps two owed reviews in one project.
// A report can finish while the first launch is failing. Retrying the second
// review after that failure starts its own work, and a repeated click adds no start.
func TestReviewLaunchCannotReplaceAReport(t *testing.T) {
	const refused = "The coding agent could not start. Try again."
	launchFailure := genhighbay.MakeTeamUnavailable(errors.New(refused))
	team := &teamServiceFixture{ensureSkeptic: func(context.Context) error { return launchFailure }}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: team}})
	owner := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	skeptic := asCaller(studioOwner, CallerSkeptic)
	publish := func(changeID, operationKey string) genhighbay.RetryDesignReviewPayload {
		t.Helper()
		evaluation := baseStudioSystemEval()
		evaluation.Decisions = nil
		op := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat(operationKey, 32), changeID, evaluation)
		proposal, err := proposeWithBriefFixture(t, cp, guide, "Require approval for rollback.", &genhighbay.ProposeChangePayload{
			ChangeID: changeID, StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
		})
		require.NoError(t, err)
		snapshot, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &proposal.ChangeID})
		require.NoError(t, err)
		require.Equal(t, skepticStatusDidNotRun, snapshot.SkepticStatus)
		require.NotNil(t, snapshot.RetryReviewID)
		return genhighbay.RetryDesignReviewPayload{ChangeID: changeID, ReviewID: *snapshot.RetryReviewID}
	}
	first := publish("first-review", "a")
	second := publish("second-review", "b")
	require.NotEqual(t, first.ReviewID, second.ReviewID)
	oldest, err := cp.GetSkepticAssignment(skeptic)
	require.NoError(t, err)
	work, ok := oldest.Work.AsReviewOwed()
	require.True(t, ok)
	require.Equal(t, first.ReviewID, work.ReviewID)
	kept, err := cp.DeferProposal(owner, &genhighbay.ChangeRevision{
		ChangeID: first.ChangeID, RequestRevision: work.ReviewedRevision,
	})
	require.NoError(t, err)
	require.Len(t, kept.Waiting, 1)
	retry, ok := kept.Waiting[0].Request.AsReviewRetry()
	require.True(t, ok)
	require.Equal(t, second.ChangeID, retry.ChangeID)
	require.Len(t, kept.Designing, 2)
	firstRow := kept.Designing[1]
	require.Equal(t, first.ChangeID, firstRow.ChangeID)
	require.NotNil(t, firstRow.Deferral)
	require.False(t, firstRow.Deferral.AgreementReady, "the waiver does not make a kept proposal ready")
	require.Equal(t, &first.ReviewID, firstRow.RetryReviewID)

	entered, finish := make(chan struct{}), make(chan struct{})
	attempts := 0
	team.mu.Lock()
	team.ensureSkeptic = func(ctx context.Context) error {
		attempts++
		if attempts > 1 {
			return nil
		}
		close(entered)
		select {
		case <-finish:
			return launchFailure
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	team.mu.Unlock()

	ctx, cancel := context.WithTimeout(owner, 10*time.Second)
	defer cancel()
	firstResult := make(chan error, 1)
	go func() { firstResult <- cp.RetryDesignReview(ctx, &first) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("the first retry did not start")
	}
	secondResult := make(chan error, 1)
	go func() { secondResult <- cp.RetryDesignReview(ctx, &second) }()

	// Submit a real fresh report while the first launch is unresolved.
	outcome, err := cp.SubmitDesignReview(skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID: first.ChangeID, ReviewedRevision: work.ReviewedRevision, ReviewID: first.ReviewID,
		Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)
	next, ok := outcome.Work.AsReviewOwed()
	require.True(t, ok)
	require.Equal(t, second.ReviewID, next.ReviewID)
	close(finish)
	require.ErrorContains(t, <-firstResult, refused)
	require.NoError(t, <-secondResult)
	require.Equal(t, "conflict", goaErrorName(cp.RetryDesignReview(ctx, &second)))
	require.Equal(t, 2, attempts)

	accepted, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &first.ChangeID})
	require.NoError(t, err)
	require.Equal(t, skepticStatusReviewed, accepted.SkepticStatus)
	require.Nil(t, accepted.RetryReviewID)
	require.Equal(t, "ready", accepted.Agreement.State)
	waiting, err := cp.GetStudioSnapshot(owner, &genhighbay.GetStudioSnapshotPayload{ChangeID: &second.ChangeID})
	require.NoError(t, err)
	require.Equal(t, skepticStatusRunning, waiting.SkepticStatus)
	require.Nil(t, waiting.RetryReviewID)
	require.Equal(t, &second.ReviewID, waiting.Agreement.ReviewID)
	afterReport, err := cp.GetWorkspace(owner)
	require.NoError(t, err)
	require.Empty(t, afterReport.Waiting)
	require.Len(t, afterReport.Designing, 2)
	require.Equal(t, first.ChangeID, afterReport.Designing[1].ChangeID)
	require.NotNil(t, afterReport.Designing[1].Deferral)
	require.True(t, afterReport.Designing[1].Deferral.AgreementReady, "the accepted review makes the kept proposal ready")
}
