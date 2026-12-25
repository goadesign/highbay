// This file derives the Skeptic's current work outcome: the one read the
// Skeptic starts from and returns to after submitting a review. Highbay
// derives the outcome from the authenticated session, saved Change Cards,
// and the build membership that can still use an earlier waived review.
// The result says what is owed and which call is valid next. Reading it
// records nothing.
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
	nextGetStudioSnapshot     = genhighbay.SkepticNextAction("get_studio_snapshot")
	nextReadDesignDetail      = genhighbay.SkepticNextAction("read_design_detail")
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
	reviewID         string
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
	// answersPending reports that a person answer awaits delivery to this
	// handle. Only the wait derivation sets it; it decides when the wait
	// ends, never what is served.
	answersPending bool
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
	if err := c.waitForSkepticWork(ctx, principal); err != nil {
		if cancelErr := ctx.Err(); cancelErr != nil {
			return nil, cancelErr
		}
		return nil, recordBuildError(span, err, "derive skeptic work")
	}
	c.mu.RLock()
	if err := ctx.Err(); err != nil {
		c.mu.RUnlock()
		return nil, err
	}
	outcome, err := c.currentSkepticOutcomeLocked(principal)
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	span.SetAttributes(attribute.String("highbay.work_state", string(outcome.Work.Kind())))
	outcome.Answers = c.drainPersonAnswers(ctx, span, principal)
	return outcome, nil
}

// waitForSkepticWork waits until work or a person answer appears, the wait
// expires, or the server begins to stop. Its snapshot only decides when to
// return. The reply reads the current draft under the final card lock.
func (c *ControlPlane) waitForSkepticWork(
	ctx context.Context, principal Principal,
) error {
	_, _, err := waitForOutcome(ctx, c,
		func(readCtx context.Context) (skepticWorkSnapshot, error) {
			snap, err := c.deriveSkepticWork(principal)
			if err != nil {
				return snap, err
			}
			pending, err := c.pendingPersonAnswers(readCtx, principal)
			snap.answersPending = pending
			return snap, err
		},
		func(snap skepticWorkSnapshot) bool { return snap.owed != nil || snap.answersPending })
	return err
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
	return skepticSnapshotFromRecords(records, c.loadSkepticReviewPlacements)
}

// currentSkepticOutcomeLocked reads the owed revision, queue count, and
// original brief together from saved state. Assignment reads and review
// submissions both hold the card lock when they use it.
func (c *ControlPlane) currentSkepticOutcomeLocked(
	principal Principal,
) (*genhighbay.SkepticAssignmentOutcome, error) {
	records, err := c.ownerChangeCards(principal.ID)
	if err != nil {
		return nil, err
	}
	snap, err := skepticSnapshotFromRecords(records, c.loadSkepticReviewPlacements)
	if err != nil {
		return nil, err
	}
	return c.buildSkepticOutcome(principal, snap)
}

// skepticSnapshotFromRecords selects the first owed item (oldest draft
// first) and how many owed items wait behind it.
func skepticSnapshotFromRecords(
	records []storedChangeCard, loadPlacements func() (map[buildAgreement]struct{}, error),
) (skepticWorkSnapshot, error) {
	owed, err := deriveSkepticOwed(records, loadPlacements)
	if err != nil || len(owed) == 0 {
		return skepticWorkSnapshot{}, err
	}
	first := owed[0]
	return skepticWorkSnapshot{owed: &first, remainingOwed: len(owed) - 1}, nil
}

// loadSkepticReviewPlacements reads the saved build and drop decision together.
// The caller holds c.mu or is recovering work before the server starts.
func (c *ControlPlane) loadSkepticReviewPlacements() (map[buildAgreement]struct{}, error) {
	builds, err := c.cards.loadProjectBuilds()
	if err != nil {
		return nil, err
	}
	var provenance madeFromRecord
	if builds.Current != nil {
		provenance, _, err = c.cards.loadMadeFrom()
		if err != nil {
			return nil, err
		}
	}
	return builds.skepticReviewPlacements(provenance), nil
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

// deriveSkepticOwed selects unfinished waived reviews and pending reviews or
// rechecks of the latest proposal, oldest draft first. The work read, its wait,
// review results, assignment notices, question subject and reopen all use this
// list. Only a matching superseded waiver can require the placement read,
// which runs once for the whole list and fails the read if state is unavailable.
func deriveSkepticOwed(
	records []storedChangeCard, loadPlacements func() (map[buildAgreement]struct{}, error),
) ([]skepticOwedWork, error) {
	var owed []skepticOwedWork
	var placements map[buildAgreement]struct{}
	for _, rec := range records {
		if rec.card == nil {
			continue
		}
		changeID := rec.card.ChangeID
		if item, pending := pendingWaivedSkepticWork(changeID, rec.earlyAgreementReview); pending {
			owed = append(owed, item)
		}
		for _, waived := range rec.waivedReviewHistory {
			item, pending := pendingWaivedSkepticWork(changeID, waived)
			if !pending {
				continue
			}
			agreement, superseded := rec.supersededWaiverAgreement(waived)
			if !superseded {
				continue
			}
			if placements == nil {
				var err error
				placements, err = loadPlacements()
				if err != nil {
					return nil, err
				}
			}
			if _, held := placements[agreement]; held {
				owed = append(owed, item)
			}
		}
		if rec.proposed == nil && rec.card.Status != StatusNeedsConfirmation {
			continue
		}
		latest := rec.latest()
		if latest.skepticPass.ReviewID == "" || !latest.owesSkepticReview() {
			continue
		}
		item := skepticOwedWork{
			kind:             genhighbay.SkepticWorkKindReviewOwed,
			changeID:         changeID,
			reviewID:         latest.skepticPass.ReviewID,
			reviewedRevision: latest.card.RequestRevision,
			draftSeq:         cmp.Or(latest.skepticPass.DraftSeq, latest.draftSeq),
		}
		if defects := openDefectIDs(rec.skepticFindingsOnRevision(latest, latest.skepticFindings)); len(defects) > 0 {
			item.kind = genhighbay.SkepticWorkKindRecheckOwed
			item.defectIDs = defects
			item.basedOn = skepticBasedOnRevision(rec)
		}
		owed = append(owed, item)
	}
	slices.SortFunc(owed, func(a, b skepticOwedWork) int {
		if a.draftSeq != b.draftSeq {
			return cmp.Compare(a.draftSeq, b.draftSeq)
		}
		return cmp.Or(cmp.Compare(a.changeID, b.changeID), cmp.Compare(a.reviewID, b.reviewID))
	})
	return owed, nil
}

// supersededWaiverAgreement identifies the saved Agreement occurrence the
// waiver was made for. Identical content can repeat the revision digest.
// The draft sequence distinguishes occurrences even if startup bound a new
// review ID for a legacy waiver (identifiedActiveWaiver).
func (record storedChangeCard) supersededWaiverAgreement(
	waived savedEarlyAgreementReview,
) (buildAgreement, bool) {
	if waived.AgreedRevision == record.agreedRevision() {
		return buildAgreement{}, false
	}
	prior := record.designHistory[waived.AgreedRevision].Revision
	if prior == nil || cmp.Or(prior.SkepticPass.DraftSeq, prior.DraftSeq) != waived.DraftSeq {
		return buildAgreement{}, false
	}
	return buildAgreement{ChangeID: record.card.ChangeID, RequestRevision: waived.AgreedRevision}, true
}

// pendingWaivedSkepticWork describes the waived occurrence until its report
// lands. The caller decides whether that Agreement is still eligible.
func pendingWaivedSkepticWork(
	changeID string, waived savedEarlyAgreementReview,
) (skepticOwedWork, bool) {
	if waived.ReviewID == "" || waived.ReportDigest != "" {
		return skepticOwedWork{}, false
	}
	return skepticOwedWork{
		kind: genhighbay.SkepticWorkKindEarlyAgreementOwed, changeID: changeID, reviewID: waived.ReviewID,
		reviewedRevision: waived.ProposalRevision, draftSeq: waived.DraftSeq,
	}, true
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

// buildSkepticOutcome assembles the served outcome for one derived
// snapshot, resolving how the original request is reached. The caller
// holds the control-plane lock, read or write.
func (c *ControlPlane) buildSkepticOutcome(
	principal Principal, snap skepticWorkSnapshot,
) (*genhighbay.SkepticAssignmentOutcome, error) {
	if snap.owed == nil {
		return &genhighbay.SkepticAssignmentOutcome{
			Work:        genhighbay.NewSkepticWorkNoWork(&genhighbay.SkepticNoWork{}),
			NextActions: []genhighbay.SkepticNextAction{},
			// The read drains answers over this default after unlocking;
			// review-submission results carry the empty list.
			Answers: []*genhighbay.PersonQuestionAnswer{},
		}, nil
	}
	owed := snap.owed
	brief, briefNext, err := c.originalBrief(owed.changeID)
	if err != nil {
		return nil, err
	}
	nextActions := []genhighbay.SkepticNextAction{
		nextReportSkepticProgress, briefNext, nextGetStudioSnapshot, nextReadDesignDetail, nextSubmitDesignReview,
	}
	outcome := &genhighbay.SkepticAssignmentOutcome{
		NextActions: nextActions,
		Answers:     []*genhighbay.PersonQuestionAnswer{},
	}
	switch owed.kind {
	case genhighbay.SkepticWorkKindRecheckOwed:
		outcome.Work = genhighbay.NewSkepticWorkRecheckOwed(&genhighbay.SkepticRecheckOwed{
			ChangeID:         owed.changeID,
			ReviewID:         genhighbay.ReviewID(owed.reviewID),
			ReviewedRevision: owed.reviewedRevision,
			DefectIds:        owed.defectIDs,
			RemainingOwed:    snap.remainingOwed,
			BasedOn:          owed.basedOn,
			OriginalBrief:    brief,
		})
	case genhighbay.SkepticWorkKindEarlyAgreementOwed:
		outcome.Work = genhighbay.NewSkepticWorkEarlyAgreementOwed(&genhighbay.SkepticEarlyAgreementOwed{
			ChangeID:         owed.changeID,
			ReviewID:         genhighbay.ReviewID(owed.reviewID),
			ProposalRevision: owed.reviewedRevision,
			RemainingOwed:    snap.remainingOwed,
			OriginalBrief:    brief,
		})
	default:
		outcome.Work = genhighbay.NewSkepticWorkReviewOwed(&genhighbay.SkepticReviewOwed{
			ChangeID:         owed.changeID,
			ReviewID:         genhighbay.ReviewID(owed.reviewID),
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
