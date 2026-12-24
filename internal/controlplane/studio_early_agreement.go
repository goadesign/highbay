// This file records a review that arrives after the person accepts its proposal.
package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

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

// identifiedActiveWaiver binds an older waiver to the Agreement that owns it.
// The caller saves the result before offering work or replacing the Agreement.
func (record storedChangeCard) identifiedActiveWaiver() savedEarlyAgreementReview {
	waived := record.earlyAgreementReview
	if waived.ProposalRevision != "" && waived.ReviewID == "" {
		waived.ReviewID = newSkepticPass(record.draftSeq).ReviewID
		waived.AgreedRevision = record.agreedRevision()
		waived.DraftSeq = cmp.Or(record.skepticPass.DraftSeq, record.draftSeq)
	}
	return waived
}

// agreementSkepticFindings reads the design's own findings and every waiver
// that belongs to this exact Agreement. The design keeps any rechecks of a
// carried finding. Distinct waived findings follow in stable order.
func (record storedChangeCard) agreementSkepticFindings(
	revision storedRevision,
) []*genhighbay.SkepticFinding {
	agreed := revision.card.RequestRevision
	sources := [][]*genhighbay.SkepticFinding{revision.skepticFindings}
	active := record.earlyAgreementReview
	legacyActive := active.ReviewID == "" && active.AgreedRevision == "" &&
		agreed == record.agreedRevision()
	if len(active.Findings) > 0 && (active.AgreedRevision == agreed || legacyActive) {
		sources = append(sources, active.Findings)
	}
	for _, id := range slices.Sorted(maps.Keys(record.waivedReviewHistory)) {
		waived := record.waivedReviewHistory[id]
		if waived.AgreedRevision == agreed && len(waived.Findings) > 0 {
			sources = append(sources, waived.Findings)
		}
	}
	if len(sources) == 1 {
		return revision.skepticFindings
	}
	return uniqueSkepticFindings(slices.Concat(sources...))
}

// uniqueSkepticFindings retains the first copy of each finding. Callers put the
// selected revision's evidence before earlier copies of the same observation.
func uniqueSkepticFindings(findings []*genhighbay.SkepticFinding) []*genhighbay.SkepticFinding {
	seen := make(map[string]bool, len(findings))
	return slices.DeleteFunc(findings, func(finding *genhighbay.SkepticFinding) bool {
		if seen[finding.ID] {
			return true
		}
		seen[finding.ID] = true
		return false
	})
}

// agreementEarlyReview returns only the waiver of the selected Agreement's
// saved review pass. The current waiver may belong to a newer Agreement.
func (record storedChangeCard) agreementEarlyReview(agreed string) *genhighbay.EarlyAgreementReview {
	active := record.earlyAgreementReview
	if active.ProposalRevision != "" &&
		(active.AgreedRevision == agreed || (active.AgreedRevision == "" && agreed == record.agreedRevision())) {
		return earlyAgreementReviewItem(active)
	}
	if prior := record.designHistory[agreed].Revision; prior != nil {
		waived := record.waivedReviewHistory[prior.SkepticPass.ReviewID]
		if waived.AgreedRevision == agreed {
			return earlyAgreementReviewItem(waived)
		}
	}
	return nil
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
