// This file records a review that arrives after the person accepts its proposal.
package controlplane

import (
	"context"
	"errors"
	"slices"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// earlyAgreementReviewItem reports a waived review on both the change and its build.
func earlyAgreementReviewItem(waived savedEarlyAgreementReview) *genhighbay.EarlyAgreementReview {
	if waived.ProposalRevision == "" {
		return nil
	}
	return &genhighbay.EarlyAgreementReview{
		ProposalRevision: waived.ProposalRevision,
		Reported:         waived.ReportDigest != "",
		LateFindings:     nonNilSlice(waived.Findings),
	}
}

// submitEarlyAgreementReview saves the report on the agreement that waived it.
// When a successor proposal already waits, its copy can be repaired and
// rechecked independently. The caller holds the Change Card write lock and
// the caller's principal, whose next work outcome the result returns.
func (c *ControlPlane) submitEarlyAgreementReview(
	ctx context.Context,
	principal Principal,
	record storedChangeCard,
	report *genhighbay.SubmitDesignReviewPayload,
	reviewedTargets map[string]string,
	submitted, reviewedStatus string,
) (*genhighbay.SkepticAssignmentOutcome, error) {
	waived := &record.earlyAgreementReview
	switch waived.ReportDigest {
	case submitted:
	case "":
		findings, err := appendSkepticFindings(nil, report, reviewedTargets, nil, true)
		if err != nil {
			return nil, genhighbay.MakeUnprocessable(err)
		}
		waived.ReportDigest = submitted
		waived.Findings = findings
		if proposal := record.proposed; proposal != nil {
			carryEarlyReviewToProposal(record, proposal, submitted, reviewedStatus)
		}
		if err := c.cards.save(record); err != nil {
			span := trace.SpanFromContext(ctx)
			span.RecordError(err)
			span.SetStatus(codes.Error, "save late design review")
			return nil, err
		}
	default:
		return nil, genhighbay.MakeConflict(errors.New("a different report was already accepted for the waived review"))
	}
	return c.currentSkepticOutcomeLocked(principal)
}

// carryEarlyReviewToProposal applies the same observations to the draft's own
// review record. A new review remains owed whenever the inspected contents
// differ or the proposal already owes specific defect rechecks.
func carryEarlyReviewToProposal(
	record storedChangeCard, proposal *storedRevision, submitted, reviewedStatus string,
) {
	waived := record.earlyAgreementReview
	if proposal.card.RequestRevision == waived.ProposalRevision &&
		(proposal.skepticStatus == skepticStatusPending || proposal.skepticStatus == skepticStatusRunning) &&
		!slices.ContainsFunc(proposal.skepticFindings, openDefect) {
		proposal.skepticStatus = reviewedStatus
		proposal.skepticPass.ReportDigest = submitted
	}
	for _, finding := range waived.Findings {
		carried := cloneSingleSkepticFinding(finding)
		carried.StaleTarget = targetKeyChangedOrRemoved(record.systemEval, proposal.systemEval, finding.TargetKey)
		proposal.skepticFindings = append(proposal.skepticFindings, carried)
	}
	if proposal.systemEval != nil {
		linkSkepticFindingsToDecisions(proposal.skepticFindings, proposal.systemEval.Decisions)
	}
}
