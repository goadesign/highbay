// This file accepts exact Skeptic reports, determines the next assignment
// before publishing a new receipt, and serves exact replays.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// stagedSkepticReport is ready to publish once its next work is known.
// A replay uses an existing receipt.
type stagedSkepticReport struct {
	// record contains the validated findings and receipt.
	record storedChangeCard
	// replay reports that the exact receipt is already saved.
	replay bool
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
	staged, err := c.prepareSkepticReportLocked(principal, p, reviewedStatus)
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	queue, err := c.skepticQueueAfterReportLocked(principal.ID, staged)
	if err != nil {
		c.mu.Unlock()
		c.noteSkepticQueueFailure(ctx, queue)
		return nil, staged.assignmentUnavailable(ctx, err)
	}
	if queue.build == nil {
		outcome, err := c.saveSkepticReportLocked(ctx, staged, queue.snapshot(skepticBuildObservation{}))
		c.mu.Unlock()
		return outcome, err
	}
	c.mu.Unlock()

	observed, observeErr := c.observeSkepticBuild(ctx, principal.ID, queue.build)
	c.mu.Lock()
	defer c.mu.Unlock()
	// A review or revision saved during the checkout read can change this
	// report into a replay or a conflict. Never overwrite that newer card.
	current, err := c.ownedCardWorkflow(principal.ID, p.ChangeID)
	if err != nil {
		return nil, staged.assignmentUnavailable(ctx, err)
	}
	if !current.savedAt.Equal(staged.record.savedAt) {
		staged, err = c.prepareSkepticReportLocked(principal, p, reviewedStatus)
		if err != nil {
			return nil, err
		}
	}
	queue, err = c.skepticQueueAfterReportLocked(principal.ID, staged)
	if err != nil {
		c.noteSkepticQueueFailure(ctx, queue)
		return nil, staged.assignmentUnavailable(ctx, err)
	}
	if queue.build != nil && observeErr != nil {
		c.noteSkepticQueueFailure(ctx, queue)
		return nil, staged.assignmentUnavailable(ctx, observeErr)
	}
	if !observed.covers(queue.build) {
		c.noteSkepticQueueFailure(ctx, queue)
		return nil, staged.assignmentUnavailable(ctx, errors.New("the build changed while reading the Skeptic assignment"))
	}
	return c.saveSkepticReportLocked(ctx, staged, queue.snapshot(observed))
}

// skepticQueueAfterReportLocked derives the resulting work with the staged
// card in place of its saved record. It never writes to the card store.
func (c *ControlPlane) skepticQueueAfterReportLocked(
	owner string, staged *stagedSkepticReport,
) (skepticReviewQueue, error) {
	records, err := c.ownerChangeCards(owner)
	if err != nil {
		return skepticReviewQueue{}, err
	}
	for i := range records {
		if records[i].card.ChangeID == staged.record.card.ChangeID {
			records[i] = staged.record
			return deriveSkepticOwed(records, c.loadSkepticOpenBuild)
		}
	}
	return skepticReviewQueue{}, errors.New("the report's Change Card is missing from the saved work list")
}

// saveSkepticReportLocked renders the exact next work before publishing the
// staged report. A repeat with an existing receipt needs no write.
func (c *ControlPlane) saveSkepticReportLocked(
	ctx context.Context, staged *stagedSkepticReport, snapshot skepticWorkSnapshot,
) (*genhighbay.SkepticAssignmentOutcome, error) {
	outcome, err := c.buildSkepticOutcome(snapshot)
	if err != nil {
		return nil, staged.assignmentUnavailable(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !staged.replay {
		if err := c.cards.save(staged.record); err != nil {
			return nil, recordBuildError(trace.SpanFromContext(ctx), err, "save skeptic design review")
		}
	}
	return outcome, nil
}

// assignmentUnavailable distinguishes an existing exact receipt from a new
// report whose next work could not be checked before saving.
func (staged *stagedSkepticReport) assignmentUnavailable(ctx context.Context, err error) error {
	if staged.replay {
		return skepticWorkUnavailable(ctx, err, "This exact design review was already accepted. Highbay could not read the next assignment. Try reading your assignment again.")
	}
	return skepticWorkUnavailable(ctx, err, "Highbay could not read the next assignment. Your design review was not saved. Try submitting the same review again.")
}

// prepareSkepticReportLocked authorizes the submission and reads any accepted
// receipt before opening design evidence for a new report. It leaves the
// saved Change Card untouched while work is selected.
func (c *ControlPlane) prepareSkepticReportLocked(
	principal Principal, p *genhighbay.SubmitDesignReviewPayload, reviewedStatus string,
) (*stagedSkepticReport, error) {
	record, err := c.ownedCardWorkflow(principal.ID, p.ChangeID)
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
	switch {
	case waived && waiver.ReportDigest != "":
		if waiver.ReportDigest != submitted {
			return nil, genhighbay.MakeConflict(errors.New("a different report was already accepted for the waived review"))
		}
		return &stagedSkepticReport{record: record, replay: true}, nil
	case current:
		accepted = latest.skepticPass.ReportDigest
	case !waived:
		accepted = record.earlierSkepticReceipt(reviewID)
	}
	if accepted != "" {
		if accepted != submitted {
			return nil, genhighbay.MakeConflict(fmt.Errorf("revision %q does not have a pending review for this submission", p.ReviewedRevision))
		}
		return &stagedSkepticReport{record: record, replay: true}, nil
	}
	if err := c.cards.readCurrentEvaluations(&record); err != nil {
		return nil, err
	}
	latest = record.latest()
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
		return stageEarlyAgreementReview(record, waiver, activeWaiver, p, reviewedTargets, submitted)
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
	return &stagedSkepticReport{record: record}, nil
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
