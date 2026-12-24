// This file records a review that arrives after the person accepts its proposal.
package controlplane

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

type (
	// savedEarlyAgreementReview links the agreed revision to the review that
	// was still pending when the person accepted the proposal.
	savedEarlyAgreementReview struct {
		// ReviewID binds late reports to the waived assignment.
		ReviewID string `json:"review_id,omitempty"`
		// ProposalRevision is the exact request revision the Skeptic reviewed.
		ProposalRevision string `json:"proposal_revision"`
		// AgreedRevision identifies the agreement that waived this review.
		AgreedRevision string `json:"agreed_revision,omitempty"`
		// DraftSeq orders the owed review while it remains unanswered.
		DraftSeq uint64 `json:"draft_seq,omitempty"`
		// Evidence identifies the evaluation and the decisions the person waived.
		Evidence *savedWaivedReviewEvidence `json:"evidence,omitempty"`
		// ReportDigest is empty until the late report arrives, including a
		// report with no findings.
		ReportDigest string `json:"report_digest,omitempty"`
		// Findings is the evidence received in that report.
		Findings []*genhighbay.SkepticFinding `json:"findings,omitempty"`
	}

	// savedWaivedReviewEvidence uses the existing immutable design and evaluation
	// records, while keeping the choices and baseline specific to this occurrence.
	savedWaivedReviewEvidence struct {
		// DesignCommit identifies the immutable authored files.
		DesignCommit string `json:"design_commit"`
		// Evaluation identifies the saved evidence for those files.
		Evaluation evaluationReference `json:"evaluation"`
		// DecisionAnswers records the effective choices when the proposal was waived.
		DecisionAnswers []*genhighbay.DecisionAnswerState `json:"decision_answers,omitempty"`
		// ComparedWith is the comparison displayed for the offered revision.
		ComparedWith string `json:"compared_with"`
		// BaselineCommit is the displayed repository commit, if any.
		BaselineCommit string `json:"baseline_commit,omitempty"`
		// BaselineDesignCommit identifies the comparison's saved source.
		BaselineDesignCommit string `json:"baseline_design_commit,omitempty"`
		// BaselineEvaluation identifies the comparison's saved evaluation, if any.
		BaselineEvaluation *evaluationReference `json:"baseline_evaluation,omitempty"`
	}
)

// waiveSkepticReview freezes the inspection inputs before Agreement replaces
// the proposal. Uses of the same request digest can have different baselines.
func (s *cardStore) waiveSkepticReview(
	base storedRevision, baseline studioBaseline, agreedRevision string,
) (savedEarlyAgreementReview, error) {
	body, comparison := base.systemEval, baseline.evaluation
	evaluation := base.evaluation.referenceFor(body)
	baselineEvaluation := baseline.binding.referenceFor(comparison)
	if err := s.persistEvaluation(&body, &evaluation); err != nil {
		return savedEarlyAgreementReview{}, fmt.Errorf("save the waived review evaluation: %w", err)
	}
	if evaluation == nil {
		return savedEarlyAgreementReview{}, errors.New("the waived review has no saved evaluation")
	}
	if err := s.persistEvaluation(&comparison, &baselineEvaluation); err != nil {
		return savedEarlyAgreementReview{}, fmt.Errorf("save the waived review baseline: %w", err)
	}
	return savedEarlyAgreementReview{
		ReviewID: base.skepticPass.ReviewID, ProposalRevision: base.card.RequestRevision,
		AgreedRevision: agreedRevision, DraftSeq: base.skepticPass.DraftSeq,
		Evidence: &savedWaivedReviewEvidence{
			DesignCommit: base.designCommit, Evaluation: *evaluation, DecisionAnswers: cloneDecisionAnswers(base.decisionAnswers),
			ComparedWith: baseline.comparedWith, BaselineCommit: baseline.projectCommit,
			BaselineDesignCommit: baseline.designCommit, BaselineEvaluation: baselineEvaluation,
		},
	}, nil
}

// waivedReviewBaseline reopens the exact comparison shown when the proposal
// was waived, without reading the revision now in force or the live checkout.
func (s *cardStore) waivedReviewBaseline(evidence *savedWaivedReviewEvidence) (studioBaseline, error) {
	binding := evaluationBinding{ref: evidence.BaselineEvaluation}
	workflow, err := s.agreementWorkflow(nil, binding)
	if err != nil {
		return studioBaseline{}, err
	}
	return studioBaseline{
		state: baselineStateOf(workflow, evidence.BaselineDesignCommit), comparedWith: evidence.ComparedWith,
		projectCommit: evidence.BaselineCommit, designCommit: evidence.BaselineDesignCommit,
		binding: binding, workflow: workflow,
	}, nil
}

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

// waivedSkepticReview locates a waiver by the assigned review occurrence.
// The boolean distinguishes the current agreement from a historical one.
func (record storedChangeCard) waivedSkepticReview(reviewID string) (savedEarlyAgreementReview, bool) {
	if record.earlyAgreementReview.ReviewID == reviewID {
		return record.earlyAgreementReview, true
	}
	return record.waivedReviewHistory[reviewID], false
}

// submitEarlyAgreementReview saves the report on the agreement that waived it.
// When a successor proposal already waits, its copy can be repaired and
// rechecked independently. The caller holds the Change Card write lock and
// the caller's principal, whose next work outcome the result returns.
func (c *ControlPlane) submitEarlyAgreementReview(
	ctx context.Context,
	principal Principal,
	record storedChangeCard,
	waived savedEarlyAgreementReview,
	active bool,
	report *genhighbay.SubmitDesignReviewPayload,
	reviewedTargets map[string]string,
	submitted string,
) (*genhighbay.SkepticAssignmentOutcome, error) {
	switch waived.ReportDigest {
	case submitted:
	case "":
		findings, err := appendSkepticFindings(nil, report, reviewedTargets, nil, true)
		if err != nil {
			return nil, genhighbay.MakeUnprocessable(err)
		}
		waived.ReportDigest = submitted
		waived.Findings = findings
		if active {
			record.earlyAgreementReview = waived
		} else {
			record.waivedReviewHistory[waived.ReviewID] = waived
		}
		carryEarlyReviewToSuccessor(&record, findings, reviewedTargets, active)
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

// carryEarlyReviewToSuccessor brings observations into the next proposal without
// completing a different pass or updating the verdict of another Agreement.
func carryEarlyReviewToSuccessor(
	record *storedChangeCard, findings []*genhighbay.SkepticFinding, reviewedTargets map[string]string, active bool,
) {
	if record.proposed == nil && active {
		return
	}
	latest := record.latest()
	latestTargets := allTargetFingerprints(latest.systemEval)
	var carriedFindings []*genhighbay.SkepticFinding
	for _, finding := range findings {
		carried := cloneSingleSkepticFinding(finding)
		carried.StaleTarget = reviewedTargets[finding.TargetKey] != latestTargets[finding.TargetKey]
		carriedFindings = append(carriedFindings, carried)
	}
	if latest.systemEval != nil {
		linkSkepticFindingsToDecisions(carriedFindings, latest.systemEval.Decisions)
	}
	if record.proposed != nil {
		record.proposed.skepticFindings = append(record.proposed.skepticFindings, carriedFindings...)
		return
	}
	record.deferredSkepticFindings = append(record.deferredSkepticFindings, carriedFindings...)
}
