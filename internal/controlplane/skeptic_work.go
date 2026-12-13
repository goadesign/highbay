// This file derives the Skeptic's current work outcome: the one read the
// Skeptic starts from and returns to after submitting a review. Highbay
// derives the outcome from the saved Change Cards and the authenticated
// session, so the result alone says what is owed and which call is valid
// next. Reading it records nothing: no assignment is marked read, because
// the saved proposals and submitted reviews are the whole derivation.
package controlplane

import (
	"cmp"
	"context"
	"errors"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel/attribute"
)

// getSkepticAssignmentSpan names the Skeptic work read's span.
const getSkepticAssignmentSpan = "highbay.controlplane.get_skeptic_assignment"

// The valid next calls a Skeptic work outcome can name.
const (
	nextGetSkepticAssignment  = genhighbay.SkepticNextAction("get_skeptic_assignment")
	nextGetStudioSnapshot     = genhighbay.SkepticNextAction("get_studio_snapshot")
	nextGetChange             = genhighbay.SkepticNextAction("get_change")
	nextGetBrief              = genhighbay.SkepticNextAction("get_brief")
	nextReportSkepticProgress = genhighbay.SkepticNextAction("report_progress")
	nextSubmitDesignReview    = genhighbay.SkepticNextAction("submit_design_review")
)

// skepticOwedWork is one derived item the Skeptic owes: a review of a
// proposal revision, verdicts on its carried defect repairs, or the waived
// review of an agreed design. reviewedRevision names the revision to
// inspect and submit against; for an early-agreement item it is the waived
// proposal revision.
type skepticOwedWork struct {
	kind             genhighbay.SkepticWorkKind
	changeID         string
	reviewedRevision string
	defectIDs        []string
	basedOn          string
	draftSeq         uint64
}

// skepticWorkSnapshot is one derived Skeptic outcome before the original
// brief is resolved for serving. A nil owed means no work is owed.
type skepticWorkSnapshot struct {
	owed          *skepticOwedWork
	remainingOwed int
}

// GetSkepticAssignment returns the Skeptic's current work outcome and the
// calls valid from it. It waits briefly only while no work is owed; an
// owed outcome returns at once. Reading it marks nothing read.
func (c *ControlPlane) GetSkepticAssignment(
	ctx context.Context,
) (*genhighbay.SkepticAssignmentOutcome, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, getSkepticAssignmentSpan)
	defer span.End()
	snap, err := c.waitForSkepticWork(ctx, principal)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, recordBuildError(span, err, "derive skeptic work")
	}
	span.SetAttributes(attribute.String("highbay.work_state", snap.state()))
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.buildSkepticOutcome(principal, snap)
}

// waitForSkepticWork derives the outcome on the shared bounded poll: while
// nothing is owed, the derivation repeats until work appears, the bounded
// wait ends, or the server begins to stop. The caller carries no cursor: a
// restarted session in the no-work state waits once and gets the truthful
// outcome.
func (c *ControlPlane) waitForSkepticWork(
	ctx context.Context, principal Principal,
) (skepticWorkSnapshot, error) {
	snap, _, err := waitForOutcome(ctx, c,
		func(context.Context) (skepticWorkSnapshot, error) {
			return c.deriveSkepticWork(principal)
		},
		func(snap skepticWorkSnapshot) bool { return snap.owed != nil })
	return snap, err
}

// deriveSkepticWork derives the current outcome from the owner's saved
// Change Cards. The caller of the outcome builder holds no lock here; this
// derivation takes the read lock itself, matching the supervisor's scan.
func (c *ControlPlane) deriveSkepticWork(principal Principal) (skepticWorkSnapshot, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	records, err := c.ownerChangeCards(principal.ID)
	if err != nil {
		return skepticWorkSnapshot{}, err
	}
	return skepticSnapshotFromRecords(records), nil
}

// skepticOutcomeAfterReview derives the Skeptic's next outcome from the
// saved state after a submission. The caller holds the control-plane lock
// (the submission path holds the write lock), so this reads the card store
// directly instead of taking the lock again.
func (c *ControlPlane) skepticOutcomeAfterReview(
	principal Principal,
) (*genhighbay.SkepticAssignmentOutcome, error) {
	records, err := c.ownerChangeCards(principal.ID)
	if err != nil {
		return nil, err
	}
	return c.buildSkepticOutcome(principal, skepticSnapshotFromRecords(records))
}

// skepticSnapshotFromRecords selects the first owed item (newest draft
// first) and how many owed items wait behind it.
func skepticSnapshotFromRecords(records []storedChangeCard) skepticWorkSnapshot {
	owed := deriveSkepticOwed(records)
	if len(owed) == 0 {
		return skepticWorkSnapshot{}
	}
	first := owed[0]
	return skepticWorkSnapshot{owed: &first, remainingOwed: len(owed) - 1}
}

// ownerChangeCards loads every saved Change Card the owner holds. The
// caller holds the control-plane lock, read or write.
func (c *ControlPlane) ownerChangeCards(owner string) ([]storedChangeCard, error) {
	all, err := c.cards.all()
	if err != nil {
		return nil, err
	}
	records := make([]storedChangeCard, 0, len(all))
	for _, record := range all {
		if record.owner == owner {
			records = append(records, record)
		}
	}
	return records, nil
}

// deriveSkepticOwed lists everything the Skeptic owes across the given
// records, newest draft first. The conditions mirror the supervisor scan
// in assignmentGenerations exactly: a waived early-agreement review whose
// report is not yet saved; a complete latest draft whose review is pending
// or running (a recheck when that revision carries open defects from an
// earlier review, a fresh review otherwise). Cards with no waiting
// proposal owe only the Architect's follow-up, never a Skeptic assignment.
func deriveSkepticOwed(records []storedChangeCard) []skepticOwedWork {
	var owed []skepticOwedWork
	for _, rec := range records {
		if rec.card == nil {
			continue
		}
		changeID := rec.card.ChangeID
		if waived := rec.earlyAgreementReview; waived.ProposalRevision != "" && waived.ReportDigest == "" {
			owed = append(owed, skepticOwedWork{
				kind:             genhighbay.SkepticWorkKindEarlyAgreementOwed,
				changeID:         changeID,
				reviewedRevision: waived.ProposalRevision,
				draftSeq:         cmp.Or(rec.skepticPass.DraftSeq, rec.draftSeq),
			})
		}
		if rec.proposed == nil && rec.card.Status != StatusNeedsConfirmation {
			continue
		}
		latest := rec.latest()
		if !isCompleteStudioDraft(latest.systemEval) {
			continue
		}
		if latest.skepticStatus != skepticStatusPending && latest.skepticStatus != skepticStatusRunning {
			continue
		}
		item := skepticOwedWork{
			kind:             genhighbay.SkepticWorkKindReviewOwed,
			changeID:         changeID,
			reviewedRevision: latest.card.RequestRevision,
			draftSeq:         cmp.Or(latest.skepticPass.DraftSeq, latest.draftSeq),
		}
		if defects := openDefectIDs(latest.skepticFindings); len(defects) > 0 {
			item.kind = genhighbay.SkepticWorkKindRecheckOwed
			item.defectIDs = defects
			item.basedOn = skepticBasedOnRevision(rec)
		}
		owed = append(owed, item)
	}
	slices.SortFunc(owed, func(a, b skepticOwedWork) int {
		if a.draftSeq != b.draftSeq {
			return cmp.Compare(b.draftSeq, a.draftSeq)
		}
		return cmp.Compare(a.changeID, b.changeID)
	})
	return owed
}

// openDefectIDs returns the IDs of the findings still awaiting a passed
// recheck, in recorded order.
func openDefectIDs(findings []*genhighbay.SkepticFinding) []string {
	var ids []string
	for _, finding := range findings {
		if openDefect(finding) {
			ids = append(ids, finding.ID)
		}
	}
	return ids
}

// skepticBasedOnRevision returns the request revision of the Skeptic's
// latest submitted review on this change: the newest revision, in the
// record's saved order, that a carried finding or recheck names. Empty
// when no review was ever submitted on the change.
func skepticBasedOnRevision(record storedChangeCard) string {
	rank := make(map[string]int, len(record.revisionOrder))
	for i, revision := range record.revisionOrder {
		rank[revision] = i
	}
	best := ""
	bestRank := -1
	last := ""
	consider := func(revision string) {
		if revision == "" {
			return
		}
		last = revision
		if r, ok := rank[revision]; ok && r > bestRank {
			best, bestRank = revision, r
		}
	}
	for _, finding := range record.latest().skepticFindings {
		consider(finding.ReviewedRevision)
		for _, recheck := range finding.Rechecks {
			consider(recheck.ReviewedRevision)
		}
	}
	if best == "" {
		// A carried finding whose revision predates the saved order still
		// names the latest submitted review by its last recorded pass.
		best = last
	}
	return best
}

// skepticBoundChangeIDFromRecords returns the change the Skeptic's own
// binding comes from, derived from saved state alone: the change of the
// first owed item when anything is owed, else the change whose latest
// submitted review is complete (the newest such draft), else empty. The
// milestone derivation and the settled-work retire bind from this one
// selection, so their rows cannot disagree with the Skeptic's work read.
func skepticBoundChangeIDFromRecords(records []storedChangeCard) string {
	if owed := deriveSkepticOwed(records); len(owed) > 0 {
		return owed[0].changeID
	}
	bound := ""
	var boundSeq uint64
	for _, rec := range records {
		if rec.card == nil || !skepticReviewComplete(rec) {
			continue
		}
		latest := rec.latest()
		seq := cmp.Or(latest.skepticPass.DraftSeq, latest.draftSeq)
		if bound == "" || seq > boundSeq || (seq == boundSeq && rec.card.ChangeID < bound) {
			bound, boundSeq = rec.card.ChangeID, seq
		}
	}
	return bound
}

// state names the snapshot's outcome for span attributes.
func (s skepticWorkSnapshot) state() string {
	if s.owed == nil {
		return string(genhighbay.SkepticWorkKindNoWork)
	}
	return string(s.owed.kind)
}

// buildSkepticOutcome assembles the served outcome for one derived
// snapshot, resolving how the original request is reached. The caller
// holds the control-plane lock, read or write.
func (c *ControlPlane) buildSkepticOutcome(
	principal Principal, snap skepticWorkSnapshot,
) (*genhighbay.SkepticAssignmentOutcome, error) {
	if snap.owed == nil {
		return &genhighbay.SkepticAssignmentOutcome{
			Work:        genhighbay.NewSkepticWorkNoWork(&genhighbay.SkepticNoWork{}),
			NextActions: []genhighbay.SkepticNextAction{nextGetSkepticAssignment},
		}, nil
	}
	owed := snap.owed
	brief, briefNext, err := c.originalBrief(owed.changeID)
	if err != nil {
		return nil, err
	}
	nextActions := []genhighbay.SkepticNextAction{
		nextReportSkepticProgress, briefNext, nextGetStudioSnapshot, nextSubmitDesignReview,
	}
	outcome := &genhighbay.SkepticAssignmentOutcome{NextActions: nextActions}
	switch owed.kind {
	case genhighbay.SkepticWorkKindRecheckOwed:
		outcome.Work = genhighbay.NewSkepticWorkRecheckOwed(&genhighbay.SkepticRecheckOwed{
			ChangeID:         owed.changeID,
			ReviewedRevision: owed.reviewedRevision,
			DefectIds:        owed.defectIDs,
			RemainingOwed:    snap.remainingOwed,
			BasedOn:          owed.basedOn,
			OriginalBrief:    brief,
		})
	case genhighbay.SkepticWorkKindEarlyAgreementOwed:
		outcome.Work = genhighbay.NewSkepticWorkEarlyAgreementOwed(&genhighbay.SkepticEarlyAgreementOwed{
			ChangeID:         owed.changeID,
			ProposalRevision: owed.reviewedRevision,
			RemainingOwed:    snap.remainingOwed,
			OriginalBrief:    brief,
		})
	default:
		outcome.Work = genhighbay.NewSkepticWorkReviewOwed(&genhighbay.SkepticReviewOwed{
			ChangeID:         owed.changeID,
			ReviewedRevision: owed.reviewedRevision,
			RemainingOwed:    snap.remainingOwed,
			OriginalBrief:    brief,
		})
	}
	return outcome, nil
}

// originalBrief resolves how the original request for one change is
// reached: the brief the person saved when one exists, else the request
// recorded on the Change Card. The caller holds the control-plane lock,
// read or write.
func (c *ControlPlane) originalBrief(changeID string) (*genhighbay.OriginalBrief, genhighbay.SkepticNextAction, error) {
	_, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return nil, "", err
	}
	if found {
		return &genhighbay.OriginalBrief{
			Origin: genhighbay.NewOriginalBriefOriginSavedBrief(&genhighbay.SavedBrief{ChangeID: changeID}),
		}, nextGetBrief, nil
	}
	return &genhighbay.OriginalBrief{
		Origin: genhighbay.NewOriginalBriefOriginNoSavedBrief(&genhighbay.NoSavedBrief{ChangeID: changeID}),
	}, nextGetChange, nil
}
