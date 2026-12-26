// This file records whether the project could make a Skeptic available to
// review an exact current proposal.
package controlplane

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// skepticLaunch identifies a current review to update after starting its Skeptic.
type skepticLaunch struct {
	// changeID identifies the card holding the review.
	changeID string
	// reviewID keeps the outcome bound to the review the caller selected.
	reviewID string
}

// RetryDesignReview lets the project owner recover the exact incomplete
// review on offer. It checks whether a Skeptic terminal still needs to
// start. The review remains owed for the same proposal and Agreement.
func (c *ControlPlane) RetryDesignReview(ctx context.Context, p *genhighbay.RetryDesignReviewPayload) error {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return err
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.retry_design_review")
	defer span.End()
	err = team.EnsureSkeptic(ctx, func(ctx context.Context, start func() error) error {
		c.mu.RLock()
		record, found, err := c.cards.loadWorkflow(p.ChangeID)
		c.mu.RUnlock()
		if err != nil {
			return err
		}
		if !found || record.owner != c.team.Owner {
			return genhighbay.MakeConflict(errors.New("Open the current proposal before retrying its review."))
		}
		reviewID := record.latest().attemptedReviewID()
		if reviewID == nil || *reviewID != p.ReviewID || record.latest().card.RequestRevision != p.RequestRevision {
			return genhighbay.MakeConflict(errors.New("This review no longer needs a retry. Open the current proposal."))
		}
		observed, err := team.ReadTeam(ctx)
		if err != nil {
			return err
		}
		recovery := reviewRecovery(reviewID, observed)
		if recovery == nil || recovery.Action.Kind() != genhighbay.ReviewRecoveryActionKindRetry {
			return genhighbay.MakeConflict(errors.New("The review's availability changed. Open the current proposal."))
		}
		_, err = c.recordSkepticLaunch(ctx, []skepticLaunch{{changeID: p.ChangeID, reviewID: string(*reviewID)}}, start)
		return err
	})
	switch failure := requestErrorOwner(err).(type) {
	case nil:
		return nil
	case *TeamPolicyRefusal:
		return genhighbay.MakeUnprocessable(errors.New(failure.Step("then choose Retry review again.")))
	case *goa.ServiceError:
		if failure.Name == "conflict" || failure.Name == "team_unavailable" {
			return failure
		}
	}
	span.RecordError(err)
	span.SetStatus(codes.Error, "retry the current proposal review")
	return genhighbay.MakeTeamUnavailable(errors.New("Highbay could not complete the retry. Reopen the proposal and check its review status."))
}

// resumeSkepticReview makes a listener available to saved work at startup.
// A start outcome can update current proposals. Earlier waived reviews keep
// their Agreement and use the same listener without changing the card.
func (c *ControlPlane) resumeSkepticReview(work []skepticOwedWork) {
	ctx, span := c.tracer("highbay/controlplane").Start(c.serverCtx, "highbay.controlplane.resume_skeptic_review")
	defer span.End()
	err := c.team.Service.EnsureSkeptic(ctx, func(ctx context.Context, start func() error) error {
		reviews, waived, readErr := c.savedSkepticLaunches(work)
		if len(reviews) == 0 && !waived {
			return readErr
		}
		_, launchErr := c.recordSkepticLaunch(ctx, reviews, start)
		return errors.Join(readErr, launchErr)
	})
	if err != nil && ctx.Err() == nil && !skepticLaunchRefused(err) {
		span.RecordError(err)
		span.SetStatus(codes.Error, "resume the Skeptic for saved review work")
	}
}

// savedSkepticLaunches rechecks the queue selected on reopen after taking the
// launch lock. A person or Skeptic can finish an item before the lock is taken.
func (c *ControlPlane) savedSkepticLaunches(work []skepticOwedWork) ([]skepticLaunch, bool, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var reviews []skepticLaunch
	var waived bool
	var readErrors []error
	for _, item := range work {
		record, found, err := c.cards.loadWorkflow(item.changeID)
		if err != nil {
			readErrors = append(readErrors, err)
			continue
		}
		if !found || record.owner != c.team.Owner {
			continue
		}
		if item.kind == genhighbay.SkepticWorkKindEarlyAgreementOwed {
			review, _ := record.waivedSkepticReview(item.reviewID)
			waived = waived || (review.ReviewID != "" && review.ReportDigest == "")
			continue
		}
		review := skepticLaunch{changeID: item.changeID, reviewID: item.reviewID}
		if review.matches(record.latest()) {
			reviews = append(reviews, review)
		}
	}
	return reviews, waived, errors.Join(readErrors...)
}

// startSkepticReview starts the exact pending review the caller saved. It
// returns the card with its saved launch status when that status changed.
func (c *ControlPlane) startSkepticReview(
	ctx context.Context, owner string, review skepticLaunch,
) (*genhighbay.ChangeCard, bool) {
	if review.reviewID == "" || c.team.Service == nil || c.team.Owner != owner {
		return nil, false
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.start_design_review")
	defer span.End()
	var updated *storedChangeCard
	err := c.team.Service.EnsureSkeptic(ctx, func(ctx context.Context, start func() error) error {
		c.mu.RLock()
		record, found, err := c.cards.loadWorkflow(review.changeID)
		c.mu.RUnlock()
		if err != nil || !found || record.owner != owner {
			return err
		}
		latest := record.latest()
		if latest.skepticStatus != skepticStatusPending || !review.matches(latest) {
			return nil
		}
		updated, err = c.recordSkepticLaunch(ctx, []skepticLaunch{review}, start)
		return err
	})
	if err != nil && c.serverCtx.Err() == nil && !skepticLaunchRefused(err) {
		span.RecordError(err)
		span.SetStatus(codes.Error, "start the current proposal review")
	}
	if updated == nil {
		return nil, false
	}
	result, err := c.changeResult(ctx, *updated)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read the proposal after starting its review")
		return nil, false
	}
	return result, true
}

// recordSkepticLaunch runs the project launcher once and publishes its outcome
// to the reviews that still owe the same work. The launcher holds the project
// role lock through this write. A newly accepted report, replacement or
// Agreement takes precedence over the outcome of starting its listener.
func (c *ControlPlane) recordSkepticLaunch(
	ctx context.Context, reviews []skepticLaunch, start func() error,
) (*storedChangeCard, error) {
	launchErr := start()
	if c.serverCtx.Err() != nil {
		return nil, launchErr
	}
	status := skepticStatusRunning
	if launchErr != nil {
		status = skepticStatusDidNotRun
		span := trace.SpanFromContext(ctx)
		if skepticLaunchRefused(launchErr) {
			span.AddEvent("skeptic.launch_refused")
		} else {
			span.RecordError(launchErr)
			span.SetStatus(codes.Error, "start the Skeptic for the current review")
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	var updated *storedChangeCard
	var saveErrors []error
	for _, review := range reviews {
		record, found, err := c.cards.loadWorkflow(review.changeID)
		if err != nil {
			saveErrors = append(saveErrors, err)
			continue
		}
		if !found || record.owner != c.team.Owner {
			continue
		}
		latest := record.latest()
		// A later unsuccessful start cannot undo a prior successful launch.
		if !review.matches(latest) || latest.skepticStatus == status || latest.skepticStatus == skepticStatusRunning {
			continue
		}
		record.setProposalReview(status, latest.skepticPass)
		if err := c.cards.saveAt(record, record.savedAt); err != nil {
			saveErrors = append(saveErrors, err)
			continue
		}
		updated = &record
	}
	if updated != nil {
		notifyAssignmentsChanged(c.cards.assignmentsChanged)
	}
	publishErr := errors.Join(saveErrors...)
	if publishErr != nil {
		span := trace.SpanFromContext(ctx)
		span.RecordError(publishErr)
		span.SetStatus(codes.Error, "save the current review's launch outcome")
	}
	return updated, errors.Join(launchErr, publishErr)
}

// skepticLaunchRefused classifies an ordinary refusal of a launch. A
// conflict joined to an independent fault still needs error telemetry.
func skepticLaunchRefused(err error) bool {
	switch failure := requestErrorOwner(err).(type) {
	case *TeamPolicyRefusal:
		return true
	case *goa.ServiceError:
		return failure.Name == "conflict"
	default:
		return false
	}
}

// pendingSkepticLaunch binds an automatic start to the saved pending review.
// A revision with an active, failed, or accepted review does not need a start.
func (revision storedRevision) pendingSkepticLaunch() skepticLaunch {
	if revision.skepticStatus != skepticStatusPending {
		return skepticLaunch{}
	}
	return skepticLaunch{changeID: revision.card.ChangeID, reviewID: revision.skepticPass.ReviewID}
}

// matches reports that the proposal still needs the review this start named.
func (start skepticLaunch) matches(revision storedRevision) bool {
	return start.reviewID != "" && start.reviewID == revision.skepticPass.ReviewID && revision.owesSkepticReview()
}
