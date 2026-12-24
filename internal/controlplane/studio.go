// This file implements the System Studio operations on ControlPlane: 4-layer
// snapshots for repository HEAD and Change Card revisions, revision-bound
// Decision Pin answers with structural Option transition verification, and
// server-owned Skeptic review findings with target_key carry-forward.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

type (
	// savedSkepticPass identifies one assignment even when an earlier
	// proposal's content returns. The receipt identifies an accepted report
	// without storing its evidence a second time.
	savedSkepticPass struct {
		// ReviewID is assigned once and distinguishes repeated offers of the same revision.
		ReviewID string `json:"review_id,omitempty"`
		// DraftSeq orders assignments by the Architect draft that triggered them.
		DraftSeq uint64 `json:"draft_seq"`
		// ReportDigest is empty until this assignment's report is accepted.
		ReportDigest string `json:"report_digest,omitempty"`
	}

	// studioCardVersionPayload captures the Studio-owned card fields included in
	// ChangeList.Version so wait_for_changes wakes the browser whenever Skeptic
	// status/findings, Decision answers, diagram layouts, or 4-layer outcomes change.
	studioCardVersionPayload struct {
		// ChangeID identifies the Change Card.
		ChangeID string `json:"change_id"`
		// ReviewID identifies the latest pass, even when its revision and status repeat.
		ReviewID string `json:"review_id,omitempty"`
		// SkepticStatus is the Skeptic state on the revision in force.
		SkepticStatus string `json:"skeptic_status,omitempty"`
		// SkepticFindings lists Skeptic findings on the revision in force.
		SkepticFindings []*genhighbay.SkepticFinding `json:"skeptic_findings,omitempty"`
		// EarlyAgreementReview tracks whether the waived review has reported.
		EarlyAgreementReview savedEarlyAgreementReview `json:"early_agreement_review,omitzero"`
		// DecisionAnswers lists Decision answers on the revision in force.
		DecisionAnswers []*genhighbay.DecisionAnswerState `json:"decision_answers,omitempty"`
		// DiagramLayouts holds C4 view layouts saved on the Change Card.
		DiagramLayouts map[string]json.RawMessage `json:"diagram_layouts,omitempty"`
		// DeferredProposalRevision identifies the proposal the owner deferred.
		DeferredProposalRevision string `json:"deferred_proposal_revision,omitempty"`
		// ProposedSkepticStatus is the Skeptic state on a waiting proposal.
		ProposedSkepticStatus string `json:"proposed_skeptic_status,omitempty"`
		// ProposedSkepticFindings lists Skeptic findings on a waiting proposal.
		ProposedSkepticFindings []*genhighbay.SkepticFinding `json:"proposed_skeptic_findings,omitempty"`
		// ProposedDecisionAnswers lists Decision answers on a waiting proposal.
		ProposedDecisionAnswers []*genhighbay.DecisionAnswerState `json:"proposed_decision_answers,omitempty"`
	}
)

const (
	// skepticStatusPending indicates a 4-layer draft revision awaiting Skeptic review.
	skepticStatusPending = "pending"
	// skepticStatusRunning indicates the Skeptic is actively reviewing the revision.
	skepticStatusRunning = "running"
	// skepticStatusReviewed indicates an independent model family completed review.
	skepticStatusReviewed = "reviewed"
	// skepticStatusSameModelFamily indicates Skeptic ran in a separate read-only
	// session of the same coding-agent family as the Architect.
	skepticStatusSameModelFamily = "same_model_family"
	// skepticStatusWaivedWhileRunning indicates the user clicked Agree without
	// review while a Skeptic pass was still pending or running.
	skepticStatusWaivedWhileRunning = "waived_while_running"
	// skepticStatusDidNotRun indicates Skeptic did not run (for example repository
	// HEAD, pre-cutover card, or unavailable Skeptic session).
	skepticStatusDidNotRun = "did_not_run"

	// decisionStatusConfirmed marks an answer whose Option matches the current
	// draft (NoStructuralChange) or passed VerifyOptionTransition across revisions.
	decisionStatusConfirmed = "confirmed"
	// decisionStatusDraft marks an exploratory DraftOption choice awaiting
	// concrete Option modeling by the Architect.
	decisionStatusDraft = "draft"
	// decisionStatusPendingArchitect marks an Option with structural deltas or
	// custom answer awaiting an Architect draft revision.
	decisionStatusPendingArchitect = "pending_architect"
	// decisionStatusOptionsUpdated means the proposal no longer offers the
	// commitment the person authorized.
	decisionStatusOptionsUpdated = "options_updated"
	// decisionStatusSuperseded marks a previously verified Decision whose
	// structural post-state was altered by a later Decision or manual edit.
	decisionStatusSuperseded = "superseded"
)

// AnswerDecisions saves every valid choice in one write and returns the
// recorded answer or the exact update that owns its remaining work.
func (c *ControlPlane) AnswerDecisions(
	ctx context.Context, p *genhighbay.AnswerDecisionsPayload,
) (*genhighbay.AnswerDecisionsResult, error) {
	if _, err := c.ownedTeam(ctx); err != nil {
		return nil, err
	}
	principal, _ := PrincipalFromContext(ctx)
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.answer_decisions")
	defer span.End()
	span.SetAttributes(
		attribute.String("highbay.change_id", p.ChangeID),
		attribute.Int("highbay.decision_count", len(p.Answers)),
	)
	receipts, err := c.saveDecisionChoices(ctx, principal, p.ChangeID, p.RequestRevision, p.Answers)
	if err != nil {
		return nil, err
	}
	return &genhighbay.AnswerDecisionsResult{Receipts: receipts}, nil
}

// preparedDecisionSubmission binds validated words to the proposal they answer.
type preparedDecisionSubmission struct {
	edit         genhighbay.DesignUpdateEdit
	item         *genhighbay.DecisionAnswerState
	pendingCheck *pendingDecisionOptionCheck
}

// saveDecisionChoices validates every submission against the saved revision
// before mutating record, then records immediate choices and queues design
// updates under one lock and one card save.
func (c *ControlPlane) saveDecisionChoices(
	ctx context.Context, principal Principal, changeID, requestRevision string,
	submissions []*genhighbay.DecisionSubmission,
) ([]*genhighbay.DecisionAnswerReceipt, error) {
	if len(submissions) == 0 {
		return nil, genhighbay.MakeUnprocessable(errors.New("at least one decision answer is required"))
	}
	var launchReview bool
	c.mu.Lock()
	defer func() {
		c.mu.Unlock()
		if launchReview {
			c.triggerSkepticIfReady(ctx, principal.ID, changeID)
		}
	}()
	record, err := c.ownedCard(principal, changeID)
	if err != nil {
		return nil, err
	}
	if err := checkLatestRevision(record, requestRevision); err != nil {
		return nil, err
	}
	latest := record.latest()
	assessment, err := c.assessRevisionDecisions(record, latest)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(submissions))
	prepared := make([]preparedDecisionSubmission, 0, len(submissions))
	for _, sub := range submissions {
		entry, err := prepareDecisionSubmission(record, latest, assessment, sub)
		if err != nil {
			return nil, err
		}
		if seen[sub.DecisionKey] {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("duplicate decision_key %q in answers batch", sub.DecisionKey))
		}
		seen[sub.DecisionKey] = true
		prepared = append(prepared, entry)
	}
	receipts := make([]*genhighbay.DecisionAnswerReceipt, 0, len(prepared))
	anyQueued := false
	anyImmediate := false
	for index, entry := range prepared {
		key := submissions[index].DecisionKey
		receipt := &genhighbay.DecisionAnswerReceipt{DecisionKey: key}
		if earlierChoiceKey(entry.edit) != "" {
			updateID, changed, err := c.acceptEarlierChoice(ctx, &record, requestRevision, entry.edit)
			if err != nil {
				return nil, err
			}
			receipt.Destination = genhighbay.NewDecisionAnswerDestinationQueued(
				&genhighbay.DecisionAnswerDestinationBranchQueued{UpdateID: updateID},
			)
			anyQueued = anyQueued || changed
			receipts = append(receipts, receipt)
			continue
		}
		answer, _ := entry.edit.AsAnswer()
		recorded := findRecordedDecisionAnswer(latest.decisionAnswers, key)
		unchanged := sameDecisionChoice(recorded, entry.item)
		needsUpdate := !unchanged && (latest.card.Status == StatusConfirmed || entry.item.Status != decisionStatusConfirmed)
		updateID, changed, err := c.acceptDecisionUpdate(ctx, &record, answer.Choices[0], needsUpdate, assessment)
		if err != nil {
			return nil, err
		}
		switch {
		case updateID != "":
			receipt.Destination = genhighbay.NewDecisionAnswerDestinationQueued(
				&genhighbay.DecisionAnswerDestinationBranchQueued{UpdateID: updateID},
			)
			anyQueued = anyQueued || changed
		case unchanged:
			receipt.Destination = genhighbay.NewDecisionAnswerDestinationRecorded(recorded)
		default:
			record.setProposalDecision(entry.item, entry.pendingCheck)
			receipt.Destination = genhighbay.NewDecisionAnswerDestinationRecorded(entry.item)
			anyImmediate = true
		}
		receipts = append(receipts, receipt)
	}
	if !anyQueued && !anyImmediate {
		return receipts, nil
	}
	newReview := anyImmediate && latest.reviewableForSkeptic() &&
		!slices.EqualFunc(latest.decisionAnswers, record.latest().decisionAnswers, sameReviewedDecisionAnswer)
	if newReview {
		record.setProposalReview(skepticStatusPending, newSkepticPass(c.nextDraftSeqLocked()))
	}
	record.deferredProposalRevision = ""
	if err := c.cards.save(record); err != nil {
		span := trace.SpanFromContext(ctx)
		span.RecordError(err)
		span.SetStatus(codes.Error, "save decision answers")
		return nil, err
	}
	if anyQueued || newReview {
		notifyAssignmentsChanged(c.cards.assignmentsChanged)
	}
	launchReview = newReview
	return receipts, nil
}

// prepareDecisionSubmission resolves the submitted label or words against
// the evaluated decisions on the exact revision.
func prepareDecisionSubmission(
	record storedChangeCard, revision storedRevision, assessment revisionDecisionAssessment,
	submission *genhighbay.DecisionSubmission,
) (preparedDecisionSubmission, error) {
	if submission == nil {
		return preparedDecisionSubmission{}, genhighbay.MakeUnprocessable(errors.New("decision answer entry is required"))
	}
	if prepared, handled, err := prepareEarlierObligationAnswer(record, submission); handled {
		return prepared, err
	}
	if review := record.earlierQuestionReview(submission.DecisionKey); review != nil {
		return prepareEarlierQuestionAnswer(revision.card, review, submission.Answer)
	}
	if revision.systemEval == nil {
		return preparedDecisionSubmission{}, genhighbay.MakeNotFound(errors.New("the change has no evaluated decisions"))
	}
	if assessment.carried[submission.DecisionKey] != nil {
		return preparedDecisionSubmission{}, genhighbay.MakeConflict(errors.New("review the carried choice in the proposal, or ask the Architect to revise it before Agreement"))
	}
	if source, deferred := assessment.standing[submission.DecisionKey].AsDecideInPredecessor(); deferred {
		return preparedDecisionSubmission{}, genhighbay.MakeConflict(fmt.Errorf("answer this Decision in %s", source.Summary))
	}
	if removal, ok := submission.Answer.AsResolveRemoval(); ok {
		var choice *genhighbay.RecordedCommitment
		switch removal.Action {
		case "keep":
			choice, _ = assessment.standing[submission.DecisionKey].AsChangedCommitment()
		case "remove":
		default:
			return preparedDecisionSubmission{}, genhighbay.MakeUnprocessable(errors.New("choose keep or remove"))
		}
		if choice == nil {
			for _, prior := range assessment.removals {
				if prior.DecisionKey == submission.DecisionKey {
					choice = prior.Previous
					break
				}
			}
		}
		if choice == nil {
			return preparedDecisionSubmission{}, genhighbay.MakeNotFound(errors.New("the proposal has no earlier choice to resolve for this Decision"))
		}
		return preparedDecisionSubmission{edit: genhighbay.NewDesignUpdateEditResolveRemoval(&genhighbay.DesignUpdateEditBranchResolveRemoval{
			DecisionKey: submission.DecisionKey, Action: removal.Action, Previous: choice,
		})}, nil
	}
	decision := findDecision(revision.systemEval.Decisions, submission.DecisionKey)
	if decision == nil {
		return preparedDecisionSubmission{}, genhighbay.MakeNotFound(fmt.Errorf(
			"unknown decision_key %q on change_id %q", submission.DecisionKey, revision.card.ChangeID,
		))
	}
	item, pendingCheck, err := prepareDecisionAnswer(revision, revision.systemEval.Structural, decision, submission.Answer)
	if err != nil {
		return preparedDecisionSubmission{}, err
	}
	return preparedDecisionSubmission{
		edit: genhighbay.NewDesignUpdateEditAnswer(&genhighbay.DesignUpdateEditBranchAnswer{Choices: []*genhighbay.DesignAnswer{{
			DecisionKey:  submission.DecisionKey,
			Answer:       item.Answer,
			Selection:    string(submission.Answer.Kind()),
			SeenRevision: revision.card.RequestRevision,
		}}}),
		item:         item,
		pendingCheck: pendingCheck,
	}, nil
}

// sameDecisionChoice identifies a replay of a choice already on the revision.
func sameDecisionChoice(previous, next *genhighbay.DecisionAnswerState) bool {
	return previous != nil && previous.Status == next.Status && previous.Answer == next.Answer &&
		derefStr(previous.Commitment) == derefStr(next.Commitment)
}

// setProposalDecision updates only the unconfirmed revision's answer and
// preserves verification evidence for the same commitment.
func (record *storedChangeCard) setProposalDecision(
	answer *genhighbay.DecisionAnswerState, check *pendingDecisionOptionCheck,
) {
	if record.proposed != nil {
		setRevisionDecision(record.proposed, answer, check)
		return
	}
	revision := record.revisionInForce()
	setRevisionDecision(&revision, answer, check)
	record.decisionAnswers = revision.decisionAnswers
	record.pendingOptionChecks = revision.pendingOptionChecks
	record.verifiedTransitions = revision.verifiedTransitions
}

// setProposalReview updates the open revision and its public review status together.
func (record *storedChangeCard) setProposalReview(status string, pass savedSkepticPass) {
	if proposal := record.proposed; proposal != nil {
		proposal.skepticPass, proposal.skepticStatus = pass, status
		proposal.card.SkepticStatus = new(status)
		return
	}
	record.skepticPass, record.skepticStatus = pass, status
	record.card.SkepticStatus = new(status)
}

// setRevisionDecision replaces the choice and discards verification of a
// different commitment or a superseded implementation.
func setRevisionDecision(
	revision *storedRevision, answer *genhighbay.DecisionAnswerState, check *pendingDecisionOptionCheck,
) {
	prior := findRecordedDecisionAnswer(revision.decisionAnswers, answer.DecisionKey)
	if prior == nil || prior.Status == decisionStatusSuperseded ||
		derefStr(prior.Commitment) != derefStr(answer.Commitment) {
		revision.verifiedTransitions = removeDecisionTransition(slices.Clone(revision.verifiedTransitions), answer.DecisionKey)
	}
	revision.decisionAnswers = upsertDecisionAnswer(revision.decisionAnswers, answer)
	revision.pendingOptionChecks = setPendingOptionCheck(revision.pendingOptionChecks, answer.DecisionKey, check)
}

// SubmitDesignReview saves the Skeptic's observations on the inspected
// revision and applies rechecks only to the proposal currently on offer.
// Every path returns the Skeptic's next work outcome, derived from the
// saved state after the submission (or unchanged, on an exact replay), so
// the caller learns the next owed review or recheck from this result.
func (c *ControlPlane) SubmitDesignReview(
	ctx context.Context, p *genhighbay.SubmitDesignReviewPayload,
) (*genhighbay.SkepticAssignmentOutcome, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.submit_design_review")
	defer span.End()
	span.SetAttributes(
		attribute.String("highbay.change_id", p.ChangeID),
		attribute.Int("highbay.finding_count", len(p.Findings)),
		attribute.Int("highbay.recheck_count", len(p.Rechecks)),
	)
	reviewedStatus := c.skepticReviewedStatus(ctx, principal.ID)

	c.mu.Lock()
	defer c.mu.Unlock()
	record, err := c.ownedCard(principal, p.ChangeID)
	if err != nil {
		return nil, err
	}
	latest := record.latest()
	latestRev := latest.card.RequestRevision
	agreed := record.proposed == nil && record.card.Status == StatusConfirmed
	reviewID := string(p.ReviewID)
	previous := record.designHistory[p.ReviewedRevision].Revision
	previousPass := previous != nil && previous.SkepticPass.ReviewID == reviewID
	current := !agreed && latest.skepticPass.ReviewID == reviewID &&
		(p.ReviewedRevision == latestRev || previousPass)
	waiver, activeWaiver := record.waivedSkepticReview(reviewID)
	waived := waiver.ReviewID != "" && waiver.ProposalRevision == p.ReviewedRevision
	if reviewID != "" && waiver.ReviewID != "" && !waived {
		return nil, genhighbay.MakeConflict(fmt.Errorf("open proposal_revision %q to report on this waived review", waiver.ProposalRevision))
	}
	if reviewID == "" || (!current && !waived && !previousPass) {
		return nil, genhighbay.MakeConflict(errors.New("this submission does not name the assigned review. Read get_skeptic_assignment again before submitting."))
	}
	submitted, err := skepticReviewDigest(p)
	if err != nil {
		return nil, err
	}
	var accepted string
	if current {
		accepted = latest.skepticPass.ReportDigest
	} else if !waived {
		accepted = record.earlierSkepticReceipt(reviewID)
	}
	if accepted != "" {
		if accepted != submitted {
			return nil, genhighbay.MakeConflict(fmt.Errorf("revision %q does not have a pending review for this submission", p.ReviewedRevision))
		}
		return c.currentSkepticOutcomeLocked(principal)
	}
	if len(p.Rechecks) > 0 && (!current || p.ReviewedRevision != latestRev) {
		return nil, genhighbay.MakeConflict(fmt.Errorf(
			"reviewed revision %q is no longer the proposal on offer; read the current proposal before rechecking",
			p.ReviewedRevision,
		))
	}
	reviewedTargets, known := record.revisionTargets[p.ReviewedRevision]
	if waived && waiver.Evidence != nil {
		workflow, err := c.cards.readWorkflow(waiver.Evidence.Evaluation.Workflow)
		if err != nil {
			return nil, err
		}
		eval, err := c.cards.readEvaluation(waiver.Evidence.Evaluation, workflow)
		if err != nil {
			return nil, err
		}
		reviewedTargets, known = allTargetFingerprints(eval), true
	}
	if current && p.ReviewedRevision == latestRev && latest.reviewableForSkeptic() {
		reviewedTargets, known = allTargetFingerprints(latest.systemEval), true
	}
	if !known {
		if current || slices.Contains(record.revisionOrder, p.ReviewedRevision) {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
				"reviewed_revision %q of change_id %q is incomplete and not yet eligible for Skeptic review",
				p.ReviewedRevision, p.ChangeID,
			))
		}
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
			"reviewed_revision %q does not belong to change_id %q", p.ReviewedRevision, p.ChangeID,
		))
	}

	if waived {
		return c.submitEarlyAgreementReview(ctx, principal, record, waiver, activeWaiver, p, reviewedTargets, submitted)
	}
	if !current && (p.ReviewedRevision == latestRev || !slices.Contains(record.revisionOrder, p.ReviewedRevision)) {
		return nil, genhighbay.MakeConflict(errors.New("this proposal is no longer on offer for the submitted review. Read get_skeptic_assignment again."))
	}

	// Retain observations on the current design without dropping the original revision.
	findings := cloneSkepticFindings(latest.skepticFindings)
	agreedFindings := len(findings)
	if agreed {
		findings = append(findings, cloneSkepticFindings(record.deferredSkepticFindings)...)
	}
	// Apply the assigned rechecks before appending new findings. A defect
	// found during this review belongs to the next repair assignment.
	if current {
		if err := record.applySkepticRechecks(latest, findings, p); err != nil {
			return nil, genhighbay.MakeUnprocessable(err)
		}
	}
	findings, err = appendSkepticFindings(findings, p, reviewedTargets, allTargetFingerprints(latest.systemEval), current)
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	if latest.systemEval != nil {
		linkSkepticFindingsToDecisions(findings, latest.systemEval.Decisions)
	}
	if current {
		pass := latest.skepticPass
		pass.ReportDigest = submitted
		record.setProposalReview(reviewedStatus, pass)
	} else {
		previous.SkepticPass.ReportDigest = submitted
	}
	switch {
	case agreed:
		record.deferredSkepticFindings = findings[agreedFindings:]
	case record.proposed != nil:
		record.proposed.skepticFindings = findings
	default:
		record.skepticFindings = findings
	}
	if err := c.cards.save(record); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "save skeptic design review")
		return nil, err
	}
	return c.currentSkepticOutcomeLocked(principal)
}

// earlierSkepticReceipt finds the receipt of a superseded pass. Adjacent
// equivalent revisions can name the same review ID in the design history.
func (record storedChangeCard) earlierSkepticReceipt(reviewID string) string {
	for _, historical := range record.designHistory {
		if revision := historical.Revision; revision != nil && revision.SkepticPass.ReviewID == reviewID {
			if digest := revision.SkepticPass.ReportDigest; digest != "" {
				return digest
			}
		}
	}
	return ""
}

// skepticReviewDigest identifies the evidence accepted for one review pass.
// A summary edit can change the proposal revision while retaining that pass.
// Rechecks are keyed by finding so their submission order is immaterial.
func skepticReviewDigest(report *genhighbay.SubmitDesignReviewPayload) (string, error) {
	evidence := struct {
		Findings []*genhighbay.ReportedSkepticFinding
		Rechecks []*genhighbay.ReportedSkepticRecheck
	}{
		Findings: nonNilSlice(report.Findings),
		Rechecks: nonNilSlice(slices.Clone(report.Rechecks)),
	}
	slices.SortFunc(evidence.Rechecks, func(a, b *genhighbay.ReportedSkepticRecheck) int {
		return strings.Compare(a.FindingID, b.FindingID)
	})
	raw, err := json.Marshal(evidence)
	if err != nil {
		return "", fmt.Errorf("identify Skeptic report: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// RecordDissentResponse saves the Architect's reason on a dissent for the
// proposal on offer. Defects and user choices have their own resolution paths.
func (c *ControlPlane) RecordDissentResponse(
	ctx context.Context, p *genhighbay.RecordDissentResponsePayload,
) (*genhighbay.SkepticFinding, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	record, err := c.ownedCard(principal, p.ChangeID)
	if err != nil {
		return nil, err
	}
	if err := checkLatestRevision(record, p.RequestRevision); err != nil {
		return nil, err
	}
	if record.proposed == nil && record.card.Status == StatusConfirmed {
		return nil, genhighbay.MakeConflict(errors.New("this change is agreed and has no proposal to keep"))
	}
	latest := record.latest()
	for _, finding := range latest.skepticFindings {
		if finding.ID != p.FindingID {
			continue
		}
		if finding.Kind != "dissent" {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("finding %q is not a dissent", p.FindingID))
		}
		finding.KeptAsDesigned = &genhighbay.SkepticDissentResponse{
			RequestRevision: p.RequestRevision,
			Reason:          p.Reason,
		}
		if err := c.cards.save(record); err != nil {
			return nil, err
		}
		return finding, nil
	}
	return nil, genhighbay.MakeNotFound(fmt.Errorf("proposal has no finding %q", p.FindingID))
}

// applyRevisionStudioTransitions carries forward Skeptic findings, verifies
// pending Decision Option transitions from their answered StructuralSnapshot to
// next, invites confirmation when own-words or exploratory answers receive a
// finalized commitment option, and detects superseded Decisions when
// revise_change saves a new revision.
func applyRevisionStudioTransitions(
	prior storedRevision,
	next *storedRevision,
	refreshed bool,
	appliedAnswers map[string]bool,
	optionDiagnostics []designeval.OptionDiagnostic,
) {
	next.verifiedTransitions = slices.Clone(prior.verifiedTransitions)
	pendingChecks := maps.Clone(prior.pendingOptionChecks)
	carriedFindings := cloneSkepticFindings(prior.skepticFindings)

	if next.systemEval == nil {
		next.skepticStatus = prior.skepticStatus
		next.skepticPass = prior.skepticPass
		next.skepticFindings = carriedFindings
		next.decisionAnswers = cloneDecisionAnswers(prior.decisionAnswers)
		next.pendingOptionChecks = pendingChecks
		return
	}

	if refreshed {
		for _, f := range carriedFindings {
			if targetKeyChangedOrRemoved(prior.systemEval, next.systemEval, f.TargetKey) {
				f.StaleTarget = true
			}
		}
	}
	linkSkepticFindingsToDecisions(carriedFindings, next.systemEval.Decisions)
	next.skepticFindings = carriedFindings

	updatedAnswers := make([]*genhighbay.DecisionAnswerState, 0, len(prior.decisionAnswers))
	for _, oldAns := range prior.decisionAnswers {
		ans := cloneSingleDecisionAnswer(oldAns)
		nextDec := findDecision(next.systemEval.Decisions, ans.DecisionKey)
		if nextDec == nil {
			delete(pendingChecks, ans.DecisionKey)
			next.verifiedTransitions = removeDecisionTransition(next.verifiedTransitions, ans.DecisionKey)
			continue
		}
		updatedAnswers = append(updatedAnswers, ans)
		if ans.Commitment == nil {
			if ans.Status != decisionStatusOptionsUpdated && refreshed &&
				hasFinalizedDecisionOption(nextDec) && appliedFinalizedOption(nextDec, ans) == nil &&
				(appliedAnswers[ans.DecisionKey] || !sameDecisionOptions(prior.systemEval, ans.DecisionKey, nextDec)) {
				ans.Status = decisionStatusOptionsUpdated
				ans.VerifiedAtRevision = nil
				ans.SupersededBy = nil
				delete(pendingChecks, ans.DecisionKey)
				next.verifiedTransitions = removeDecisionTransition(next.verifiedTransitions, ans.DecisionKey)
			}
			continue
		}
		opt := optionWithCommitment(nextDec, *ans.Commitment)
		if opt == nil {
			ans.Status = decisionStatusOptionsUpdated
			ans.VerifiedAtRevision = nil
			ans.SupersededBy = nil
			delete(pendingChecks, ans.DecisionKey)
			next.verifiedTransitions = removeDecisionTransition(next.verifiedTransitions, ans.DecisionKey)
			continue
		}
		if ans.Status == decisionStatusOptionsUpdated && opt.NoStructuralChange {
			// The draft implements the exact commitment the person already authorized.
			ans.Status = decisionStatusConfirmed
			ans.VerifiedAtRevision = &next.card.RequestRevision
			continue
		}
		if !refreshed {
			continue
		}
		check, pending := pendingChecks[ans.DecisionKey]
		if !pending {
			check, pending = revisedDecisionMechanism(prior, nextDec, opt)
		}
		if !pending {
			continue
		}
		diags := designeval.VerifyOptionTransition(
			ans.DecisionKey, check.Expectation, check.Before, next.systemEval.Structural,
		)
		if len(diags) > 0 {
			optionDiagnostics = append(optionDiagnostics, diags...)
			ans.Status = decisionStatusPendingArchitect
			ans.VerifiedAtRevision = nil
			ans.SupersededBy = nil
			if pendingChecks == nil {
				pendingChecks = make(map[string]pendingDecisionOptionCheck)
			}
			pendingChecks[ans.DecisionKey] = check
			continue
		}
		ans.Status = decisionStatusConfirmed
		ans.VerifiedAtRevision = &next.card.RequestRevision
		ans.SupersededBy = nil
		delete(pendingChecks, ans.DecisionKey)
		next.verifiedTransitions = append(
			removeDecisionTransition(next.verifiedTransitions, ans.DecisionKey),
			designeval.VerifiedDecisionTransition{
				DecisionKey: ans.DecisionKey,
				Expectation: check.Expectation,
				Before:      check.Before,
				After:       next.systemEval.Structural,
			},
		)
	}

	if len(next.verifiedTransitions) > 0 {
		superseded := designeval.FindSupersededDecisions(next.verifiedTransitions, next.systemEval.Structural)
		for _, ans := range updatedAnswers {
			if ans.Status == decisionStatusConfirmed {
				if by, ok := superseded[ans.DecisionKey]; ok {
					s := by
					ans.Status = decisionStatusSuperseded
					ans.SupersededBy = &s
				}
			}
		}
	}
	next.decisionAnswers = updatedAnswers
	if len(pendingChecks) > 0 {
		next.pendingOptionChecks = pendingChecks
	} else {
		next.pendingOptionChecks = nil
	}
	next.systemEval = withOptionMismatchDiagnostics(next.systemEval, optionDiagnostics)
}

// studioCardVersionDigest hashes the Studio-specific fields of record for
// ChangeList.Version so wait_for_changes wakes the browser on Studio updates.
func studioCardVersionDigest(record storedChangeCard) (string, error) {
	payload := studioCardVersionPayload{
		ChangeID:                 record.card.ChangeID,
		ReviewID:                 record.latest().skepticPass.ReviewID,
		SkepticStatus:            record.skepticStatus,
		SkepticFindings:          record.skepticFindings,
		EarlyAgreementReview:     record.earlyAgreementReview,
		DecisionAnswers:          record.decisionAnswers,
		DiagramLayouts:           record.diagramLayouts,
		DeferredProposalRevision: record.deferredProposalRevision,
	}
	if record.proposed != nil {
		payload.ProposedSkepticStatus = record.proposed.skepticStatus
		payload.ProposedSkepticFindings = record.proposed.skepticFindings
		payload.ProposedDecisionAnswers = record.proposed.decisionAnswers
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// prepareDecisionAnswer records the chosen option's promise or the person's
// own words. It freezes the current structure when there is a delta to verify.
func prepareDecisionAnswer(
	latest storedRevision,
	before designeval.StructuralSnapshot,
	decision *genhighbay.StudioDecision,
	answer genhighbay.DecisionChoice,
) (*genhighbay.DecisionAnswerState, *pendingDecisionOptionCheck, error) {
	item := &genhighbay.DecisionAnswerState{
		DecisionKey:  decision.Key,
		SeenRevision: latest.card.RequestRevision,
		Status:       decisionStatusPendingArchitect,
	}
	if words, ok := answer.AsCustomAnswer(); ok {
		item.Answer = string(words)
		return item, nil, nil
	}
	label, ok := answer.AsSelectedOption()
	if !ok {
		return nil, nil, genhighbay.MakeUnprocessable(errors.New("select an option or enter your own answer"))
	}
	opt := findDecisionOption(decision.Options, string(label))
	if opt == nil {
		return nil, nil, genhighbay.MakeUnprocessable(fmt.Errorf("decision %q has no option %q", decision.Key, label))
	}
	item.Answer = opt.Label
	if opt.Draft {
		item.Status = decisionStatusDraft
		return item, nil, nil
	}
	if opt.Commitment == nil {
		return nil, nil, genhighbay.MakeUnprocessable(fmt.Errorf("option %q has no declared commitment to authorize", label))
	}
	item.Commitment = opt.Commitment
	prior := findRecordedDecisionAnswer(latest.decisionAnswers, decision.Key)
	if prior != nil && prior.Commitment != nil && *prior.Commitment == *opt.Commitment &&
		prior.Status != decisionStatusOptionsUpdated && prior.Status != decisionStatusSuperseded {
		item.Status = prior.Status
		item.VerifiedAtRevision = prior.VerifiedAtRevision
		item.SupersededBy = prior.SupersededBy
		if check, pending := latest.pendingOptionChecks[decision.Key]; pending {
			return item, &check, nil
		}
		return item, nil, nil
	}
	if opt.NoStructuralChange {
		item.Status = decisionStatusConfirmed
		item.VerifiedAtRevision = &item.SeenRevision
		return item, nil, nil
	}
	return item, &pendingDecisionOptionCheck{
		Expectation: optionExpectationFromItem(decision.FlowKey, opt),
		Before:      before,
	}, nil
}

// revisedDecisionMechanism checks a returned commitment or newly declared
// structural effects against the preceding design. Unfinished checks keep
// their original expectations and baseline.
func revisedDecisionMechanism(
	prior storedRevision,
	decision *genhighbay.StudioDecision,
	opt *genhighbay.StudioDecisionOption,
) (pendingDecisionOptionCheck, bool) {
	if prior.systemEval == nil || opt.NoStructuralChange {
		return pendingDecisionOptionCheck{}, false
	}
	before := findDecision(prior.systemEval.Decisions, decision.Key)
	if before == nil {
		return pendingDecisionOptionCheck{}, false
	}
	expectation := optionExpectationFromItem(decision.FlowKey, opt)
	if prevOpt := optionWithCommitment(before, *opt.Commitment); prevOpt != nil {
		previous := optionExpectationFromItem(before.FlowKey, prevOpt)
		if previous.FlowKey == expectation.FlowKey && slices.Equal(previous.Deltas, expectation.Deltas) {
			return pendingDecisionOptionCheck{}, false
		}
	}
	return pendingDecisionOptionCheck{
		Expectation: expectation,
		Before:      prior.systemEval.Structural,
	}, true
}

// setPendingOptionCheck updates or clears key in in without mutating callers' maps.
func setPendingOptionCheck(
	in map[string]pendingDecisionOptionCheck,
	key string,
	check *pendingDecisionOptionCheck,
) map[string]pendingDecisionOptionCheck {
	out := maps.Clone(in)
	if check == nil {
		delete(out, key)
		if len(out) == 0 {
			return nil
		}
		return out
	}
	if out == nil {
		out = make(map[string]pendingDecisionOptionCheck, 1)
	}
	out[key] = *check
	return out
}

// jsonFingerprint returns the SHA-256 hex digest of v's JSON encoding.
func jsonFingerprint(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// optionExpectationFromItem converts a StudioDecisionOption into a
// designeval.OptionExpectation for VerifyOptionTransition.
func optionExpectationFromItem(flowKey string, opt *genhighbay.StudioDecisionOption) designeval.OptionExpectation {
	deltas := make([]designeval.OptionDeltaSpec, 0, len(opt.Deltas))
	for _, d := range opt.Deltas {
		if d == nil {
			continue
		}
		deltas = append(deltas, designeval.OptionDeltaSpec{
			Kind:          d.Op,
			TargetKey:     d.Target,
			SecondaryKey:  derefStr(d.Detail),
			ContainerKind: derefStr(d.ContainerKind),
			Transport:     derefStr(d.Transport),
			Operation:     derefStr(d.Operation),
		})
	}
	return designeval.OptionExpectation{
		FlowKey:            flowKey,
		OptionLabel:        opt.Label,
		Draft:              opt.Draft,
		NoStructuralChange: opt.NoStructuralChange,
		Deltas:             deltas,
	}
}

// withOptionMismatchDiagnostics adds revision-specific findings without
// modifying the source evaluation reused by other Story refresh callers.
func withOptionMismatchDiagnostics(
	sysEval *designeval.SystemEvaluation,
	diags []designeval.OptionDiagnostic,
) *designeval.SystemEvaluation {
	if len(diags) == 0 {
		return sysEval
	}
	evaluation := *sysEval
	evaluation.Diagnostics = make([]*genhighbay.StudioDesignDiagnostic, len(sysEval.Diagnostics), len(sysEval.Diagnostics)+len(diags))
	copy(evaluation.Diagnostics, sysEval.Diagnostics)
	for _, d := range diags {
		target := d.TargetKey
		item := &genhighbay.StudioDesignDiagnostic{
			Code:    designeval.CodeOptionMismatch,
			Message: d.Message,
		}
		if target != "" {
			item.TargetKey = &target
		}
		evaluation.Diagnostics = append(evaluation.Diagnostics, item)
	}
	if evaluation.Outcome == designeval.OutcomeSucceeded {
		evaluation.Outcome = designeval.OutcomeSucceededWithDiagnostics
	}
	return &evaluation
}

// findDecision returns the StudioDecision with key, or nil when absent.
func findDecision(decisions []*genhighbay.StudioDecision, key string) *genhighbay.StudioDecision {
	for _, d := range decisions {
		if d != nil && d.Key == key {
			return d
		}
	}
	return nil
}

// sameDecisionOptions reports whether priorEval already contained decisionKey
// with identical option definitions.
func sameDecisionOptions(
	priorEval *designeval.SystemEvaluation,
	decisionKey string,
	nextDec *genhighbay.StudioDecision,
) bool {
	if priorEval == nil || nextDec == nil {
		return false
	}
	prev := findDecision(priorEval.Decisions, decisionKey)
	if prev == nil {
		return false
	}
	return jsonFingerprint(prev.Options) == jsonFingerprint(nextDec.Options)
}

// removeDecisionTransition drops a replaced mechanism from the owned history
// so it cannot make its own replacement look superseded.
func removeDecisionTransition(
	history []designeval.VerifiedDecisionTransition, key string,
) []designeval.VerifiedDecisionTransition {
	return slices.DeleteFunc(history, func(check designeval.VerifiedDecisionTransition) bool {
		return check.DecisionKey == key
	})
}

// findRecordedDecisionAnswer locates the person's previous answer to this decision.
func findRecordedDecisionAnswer(
	answers []*genhighbay.DecisionAnswerState, key string,
) *genhighbay.DecisionAnswerState {
	for _, answer := range answers {
		if answer.DecisionKey == key {
			return answer
		}
	}
	return nil
}

// upsertDecisionAnswer replaces an existing answer for item.DecisionKey or
// appends item in order.
func upsertDecisionAnswer(
	existing []*genhighbay.DecisionAnswerState,
	item *genhighbay.DecisionAnswerState,
) []*genhighbay.DecisionAnswerState {
	out := cloneDecisionAnswers(existing)
	for i, cur := range out {
		if cur != nil && cur.DecisionKey == item.DecisionKey {
			out[i] = cloneSingleDecisionAnswer(item)
			return out
		}
	}
	return append(out, cloneSingleDecisionAnswer(item))
}

// cloneDecisionAnswers deep-copies a slice of DecisionAnswerState pointers.
func cloneDecisionAnswers(in []*genhighbay.DecisionAnswerState) []*genhighbay.DecisionAnswerState {
	if len(in) == 0 {
		return nil
	}
	out := make([]*genhighbay.DecisionAnswerState, 0, len(in))
	for _, item := range in {
		if item != nil {
			out = append(out, cloneSingleDecisionAnswer(item))
		}
	}
	return out
}

// cloneSingleDecisionAnswer deep-copies one DecisionAnswerState.
func cloneSingleDecisionAnswer(in *genhighbay.DecisionAnswerState) *genhighbay.DecisionAnswerState {
	cp := *in
	if in.Commitment != nil {
		s := *in.Commitment
		cp.Commitment = &s
	}
	if in.VerifiedAtRevision != nil {
		s := *in.VerifiedAtRevision
		cp.VerifiedAtRevision = &s
	}
	if in.SupersededBy != nil {
		s := *in.SupersededBy
		cp.SupersededBy = &s
	}
	return &cp
}
