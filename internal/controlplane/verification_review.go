// This file serves the user's evidence and approval observation for one saved run.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// ReviewVerification returns one run's immutable Story and current approval
// observation to the user. It shares approval preflight with ApproveMerge but
// never saves approval or changes build/assignment state. Agent reads keep their
// existing builder-safe contract; this result retains that same safe report.
func (c *ControlPlane) ReviewVerification(
	ctx context.Context, p *genhighbay.ReviewVerificationPayload,
) (*genhighbay.VerificationReviewResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerUser {
		return nil, genhighbay.MakeForbidden(errors.New("only the user may review a verification for approval"))
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.review_verification",
		trace.WithAttributes(attribute.String("highbay.run_id", p.RunID)))
	defer span.End()
	req, state, inputsCurrent, err := c.readVerificationRun(principal, p.RunID, span)
	if err != nil {
		return nil, err
	}
	story, err := runStoryContext(req)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read run Story context")
		return nil, errors.New("saved verification Story context could not be read")
	}
	independentReviews, err := c.runIndependentReviews(principal, req.StoryContext.Agreements)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read selected Agreements' review evidence")
		return nil, genhighbay.MakeUnavailable(errors.New("Highbay could not read the independent review for a request this run checked. Retry before approving the result."))
	}
	approval, err := c.reviewRunApproval(ctx, principal, req, state)
	if err != nil {
		if expectedRequestRefusal(err) {
			approval = blockedRunApproval(err.Error())
		} else {
			span.RecordError(err)
			span.SetStatus(codes.Error, "observe approval")
			approval = blockedRunApproval("Approval requirements could not be read. Refresh this result before approving.")
		}
	}
	// A private binaries path is useful only with a configured promotion target.
	// A failed target read does not hide the saved report or its unverified record.
	var binaries *string
	if state.Kind == verifyrun.StateCompleted {
		visible, readErr := c.verificationBinariesVisible(ctx, principal)
		if readErr == nil {
			binaries, readErr = verificationBinariesDirectory(req, state, visible)
		}
		if readErr != nil {
			span.RecordError(readErr)
			span.SetStatus(codes.Error, "read verification binaries location")
		}
	}
	digests := map[string]string{}
	if state.Kind == verifyrun.StateCompleted {
		for binary, digest := range state.Report.Binding.Artifacts {
			digests[binary] = digest
		}
	}
	appID, err := verifyrun.AppID(req.Plan)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "identify run's app")
		return nil, errors.New("saved verification plan could not be read")
	}
	status := statusResult(req, state, inputsCurrent, binaries)
	return &genhighbay.VerificationReviewResult{
		RunID: status.RunID, ChangeID: status.ChangeID, TargetID: status.TargetID, Agreements: status.Agreements,
		RequestRevision: status.RequestRevision, CandidateCommit: status.CandidateCommit,
		SuiteCommit: status.SuiteCommit, AcceptedAt: status.AcceptedAt,
		InputsCurrent: status.InputsCurrent, CandidateBinariesDir: status.CandidateBinariesDir,
		TestSource: status.TestSource, State: status.State, AppID: genhighbay.LiveAppID(appID),
		Review: &genhighbay.VerificationReview{
			StoryContext: story, Approval: approval, BinaryDigests: digests, IndependentReviews: independentReviews,
		},
	}, nil
}

// runIndependentReviews joins the run's saved, ordered Agreement references
// to their review evidence. A newer open Build cannot substitute its Agreements.
func (c *ControlPlane) runIndependentReviews(
	principal Principal, agreements []verifyrun.AgreementEvidence,
) ([]*genhighbay.AgreementIndependentReview, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	result := []*genhighbay.AgreementIndependentReview{}
	for _, agreement := range agreements {
		record, err := c.ownedCardWorkflow(principal.ID, agreement.ChangeID)
		if err != nil {
			return nil, err
		}
		revision, found, err := record.revisionMetadataAt(agreement.RequestRevision)
		if err != nil {
			return nil, err
		}
		waived := record.agreementEarlyReview(agreement.RequestRevision)
		var open []*genhighbay.SkepticFinding
		if found {
			open = record.unresolvedAgreementDefects(revision)
		} else if waived != nil || slices.Contains(record.revisionOrder, agreement.RequestRevision) {
			return nil, fmt.Errorf("read agreement %q of change %q: saved revision is missing", agreement.RequestRevision, agreement.ChangeID)
		}
		if waived != nil {
			open = slices.DeleteFunc(open, func(finding *genhighbay.SkepticFinding) bool {
				return slices.ContainsFunc(waived.LateFindings, func(late *genhighbay.SkepticFinding) bool {
					return finding.ID == late.ID
				})
			})
		}
		if waived != nil || len(open) != 0 {
			result = append(result, &genhighbay.AgreementIndependentReview{
				Agreement: &genhighbay.AgreedChangeSummary{
					ChangeID: agreement.ChangeID, RequestRevision: agreement.RequestRevision, Summary: agreement.Summary,
				},
				ReviewAfterAgreement: waived,
				FollowupDefects:      nonNilSlice(open),
			})
		}
	}
	return result, nil
}

// runStoryContext renders only the accepted run's snapshot and owner's exact
// test mapping. It never reads today's card or infers operator-test coverage.
func runStoryContext(req verifyrun.Request) (genhighbay.RunStoryEvidence, error) {
	context := req.StoryContext
	if context.State == verifyrun.StoryNotRecorded {
		return genhighbay.NewRunStoryEvidenceNotRecorded(&genhighbay.RunStoryNotRecorded{}), nil
	}
	changedFlows, flowAgreements := runFlowAgreements(context.Agreements)
	recorded := &genhighbay.RecordedRunStory{
		ChangedFlowKeys: changedFlows,
		CheckedServices: nonNilSlice(context.CheckedServices),
		BuildNumber:     context.BuildNumber,
		BuildStartedAt:  context.BuildStartedAt.UTC().Format(time.RFC3339Nano),
		Stories:         storySummaryItems(context.Stories),
		TestCoverage:    genhighbay.NewRunTestCoverageEvidenceNotRecorded(&genhighbay.TestCoverageNotRecorded{}),
	}
	if context.TestCoverage != nil {
		recorded.TestCoverage = genhighbay.NewRunTestCoverageEvidenceRecorded((*genhighbay.RecordedTestCoverage)(context.TestCoverage))
	}
	if req.Plan.Tests == verify.TestsEvaluator {
		recorded.Mapping = genhighbay.NewRunStoryTestMappingNotRecordedForEvaluator(&genhighbay.RunEvaluatorMappingUnknown{})
	} else {
		var covAnswers []*genhighbay.ConfirmedAnswer
		if context.TestCoverage != nil {
			covAnswers = context.TestCoverage.Answers
		}
		required, err := requiredStoryTests(context.Stories, covAnswers)
		if err != nil {
			return genhighbay.RunStoryEvidence{}, err
		}
		for _, flow := range required {
			flow.TouchingAgreements = nonNilSlice(flowAgreements[flow.FlowKey])
		}
		recorded.Mapping = genhighbay.NewRunStoryTestMappingMapped(&genhighbay.RunStoryMapping{RequiredTests: required})
	}
	return genhighbay.NewRunStoryEvidenceRecorded(recorded), nil
}

// reviewRunApproval preserves currentCard's saved-approval semantics and uses
// the same report checks and locked rechecks as the approval write for offers.
func (c *ControlPlane) reviewRunApproval(
	ctx context.Context, principal Principal, req verifyrun.Request, state verifyrun.State,
) (genhighbay.RunApprovalObservation, error) {
	if state.Kind != verifyrun.StateCompleted {
		return blockedRunApproval("This run has no completed passed report. Read its progress or failure before checking again."), nil
	}
	run := verifyrun.Run{Request: req, State: state}
	if !state.Report.Passed {
		missing, err := run.MissingStoryTests()
		if err != nil || len(missing) > 0 {
			return blockedRunApproval(requiredStoryVerification), nil
		}
		return blockedRunApproval("This run did not pass. The builder corrects the reported failures and verifies again."), nil
	}
	payload := &genhighbay.ApproveMergePayload{
		ChangeID: req.ChangeID, RequestRevision: req.Plan.RequestRevision,
		TargetID: genhighbay.BuildTargetID(req.StoryContext.TargetID), RunID: req.RunID,
		CandidateCommit: req.Plan.CandidateCommit, ReportDigest: state.Report.Digest,
	}
	revision, err := c.reviewApprovalCard(principal, payload)
	if err != nil {
		return genhighbay.RunApprovalObservation{}, err
	}
	if revision != nil && matchesApprovalRun(revision.Approval, payload) {
		card, _ := c.observeSavedApproval(ctx, principal.ID, revision, c.resolvePromotion)
		latest, err := c.reviewApprovalCard(principal, payload)
		if err != nil {
			return genhighbay.RunApprovalObservation{}, err
		}
		if latest == nil || !matchesApprovalRun(latest.Approval, payload) {
			return blockedRunApproval("The approval changed while reading this result. Refresh the verification review."), nil
		}
		if card.UnverifiedApproval != nil {
			return genhighbay.NewRunApprovalObservationUnverified(card.UnverifiedApproval), nil
		}
		if card.Approval == nil {
			return blockedRunApproval("The staged binaries no longer match this run. Publish its binaries before approving."), nil
		}
		return genhighbay.NewRunApprovalObservationRecorded(card.Approval), nil
	}
	inputs, err := c.approvalInputsForRun(ctx, principal, payload, run)
	if err == nil {
		report, loadErr := c.loadApprovalReport(ctx, inputs.target, payload.ReportDigest)
		err = loadErr
		var checked approvalChecks
		if err == nil {
			checked, err = c.checkApprovalReport(ctx, payload, inputs, report)
		}
		if err == nil {
			c.mu.RLock()
			_, err = c.recheckApproval(principal, payload, inputs, checked)
			c.mu.RUnlock()
		}
	}
	if err != nil {
		if expectedRequestRefusal(err) {
			return blockedRunApproval(err.Error()), nil
		}
		return genhighbay.RunApprovalObservation{}, err
	}
	return genhighbay.NewRunApprovalObservationAvailable(&genhighbay.RunApprovalAvailable{}), nil
}

// reviewApprovalCard opens the exact revision that owns the selected run's
// approval, including a prior agreement retained in the card's design history.
func (c *ControlPlane) reviewApprovalCard(
	principal Principal, payload *genhighbay.ApproveMergePayload,
) (*genhighbay.ChangeCard, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	record, err := c.ownedCard(principal, payload.ChangeID)
	if err != nil {
		return nil, err
	}
	revision, found, err := record.revisionAt(payload.RequestRevision)
	if err != nil || !found {
		return nil, err
	}
	return revision.card, nil
}

// matchesApprovalRun compares every identity carried by a verification approval.
func matchesApprovalRun(saved *genhighbay.PromotionApproval, p *genhighbay.ApproveMergePayload) bool {
	return saved != nil && saved.RunID == p.RunID && saved.TargetID == p.TargetID &&
		saved.CandidateCommit == p.CandidateCommit && saved.ReportDigest == p.ReportDigest
}

// blockedRunApproval centralizes the required owner reason for unavailable offers.
func blockedRunApproval(reason string) genhighbay.RunApprovalObservation {
	return genhighbay.NewRunApprovalObservationBlocked(&genhighbay.RunApprovalBlocked{Reason: reason})
}
