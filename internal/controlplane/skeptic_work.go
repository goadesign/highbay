// This file derives the Skeptic's current work outcome: the one read the
// Skeptic starts from and returns to after submitting a review. Highbay
// derives the outcome from the authenticated session, saved Change Cards,
// and the build membership that can still use an earlier waived review.
// The result says what is owed and which call is valid next. The team
// records delivery only for the result served to the Skeptic.
package controlplane

import (
	"cmp"
	"context"
	"errors"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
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
	// requiresOpenBuild marks a superseded waiver whose eligibility depends on the build.
	requiresOpenBuild bool
}

// skepticReviewEligibility distinguishes known work, work that ended, and
// work whose eligibility could not be established from the saved build.
type skepticReviewEligibility uint8

const (
	skepticReviewOwed skepticReviewEligibility = iota
	skepticReviewEnded
	skepticReviewUnresolved
)

// skepticReviewQueue holds the ordered work from one read of saved state.
// build is set only when at least one review still depends on its landing.
type skepticReviewQueue struct {
	work  []skepticOwedWork
	build *buildFile
}

// skepticBuildObservation binds one derivation's checkout read to the saved
// inputs it observed. It never changes the saved build or records a merge.
type skepticBuildObservation struct {
	build  *buildFile
	landed bool
}

// skepticWorkSnapshot is one derived Skeptic outcome before the original
// brief is resolved for serving. A nil owed means no work is owed.
type skepticWorkSnapshot struct {
	owed          *skepticOwedWork
	remainingOwed int
}

// skepticWorkRead holds one completed queue derivation and the evidence the
// caller can record with the team when it serves the result.
type skepticWorkRead struct {
	outcome        *genhighbay.SkepticAssignmentOutcome
	answersPending bool
	served         func()
}

// skepticPendingAnswersError identifies a failure reading person replies,
// independent of the queue and the server's bounded assignment wait.
type skepticPendingAnswersError struct {
	cause error
}

// GetSkepticAssignment returns the Skeptic's current work outcome and the
// calls valid from it. It waits briefly only while no work is owed; an
// owed outcome returns at once.
func (c *ControlPlane) GetSkepticAssignment(
	ctx context.Context,
) (*genhighbay.SkepticAssignmentOutcome, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, getSkepticAssignmentSpan)
	defer span.End()
	read, err := c.waitForSkepticWork(ctx, principal)
	if err != nil {
		if callerErr := ctx.Err(); callerErr != nil {
			return nil, callerErr
		}
		var pending skepticPendingAnswersError
		if errors.As(err, &pending) {
			return nil, recordBuildError(span, pending.cause, "derive skeptic work")
		}
		return nil, skepticWorkUnavailable(ctx, err, "Highbay could not read the current Skeptic assignment. Try reading it again.")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	span.SetAttributes(attribute.String("highbay.work_state", string(read.outcome.Work.Kind())))
	read.outcome.Answers = c.drainPersonAnswers(ctx, span, principal)
	if read.served != nil && ctx.Err() == nil {
		read.served()
	}
	return read.outcome, nil
}

// Error returns the underlying provider's failure for the assignment waiter.
func (err skepticPendingAnswersError) Error() string {
	return err.cause.Error()
}

// waitForSkepticWork waits until work or a person answer appears, the wait
// expires, or the server begins to stop. Each poll independently checks any
// needed build evidence and prepares the outcome it can return.
func (c *ControlPlane) waitForSkepticWork(
	ctx context.Context, principal Principal,
) (skepticWorkRead, error) {
	result, _, err := waitForOutcome(ctx, c,
		func(readCtx context.Context) (skepticWorkRead, error) {
			pending, err := c.pendingPersonAnswers(readCtx, principal)
			if err != nil {
				return skepticWorkRead{}, skepticPendingAnswersError{cause: err}
			}
			var delivery SkepticQueueRead
			if principal.ID == c.team.Owner {
				delivery = c.team.Service.BeginSkepticQueueRead()
			}
			c.mu.RLock()
			queue, err := c.skepticQueueLocked(principal.ID)
			c.mu.RUnlock()
			if err != nil {
				c.noteSkepticQueueFailure(readCtx, queue)
				return skepticWorkRead{}, err
			}
			queue, observed, err := c.observeSkepticQueue(readCtx, principal.ID, queue)
			if err != nil {
				c.noteSkepticQueueFailure(readCtx, queue)
				return skepticWorkRead{}, err
			}
			snapshot := queue.snapshot(observed)
			c.mu.RLock()
			outcome, err := c.buildSkepticOutcome(snapshot)
			c.mu.RUnlock()
			if err != nil {
				return skepticWorkRead{}, err
			}
			served, err := c.skepticReadDelivery(delivery, snapshot, queue, observed)
			return skepticWorkRead{outcome: outcome, answersPending: pending, served: served}, err
		},
		func(read skepticWorkRead) bool {
			return read.outcome.Work.Kind() != genhighbay.SkepticWorkKindNoWork || read.answersPending
		})
	return result, err
}

// skepticReadDelivery binds the exact result to its delivery callback. Even
// if a later poll is still running, a served no-work result uses its own proof.
func (c *ControlPlane) skepticReadDelivery(
	delivery SkepticQueueRead, snapshot skepticWorkSnapshot, queue skepticReviewQueue,
	observed skepticBuildObservation,
) (func(), error) {
	if delivery.Assignment == nil {
		return nil, nil
	}
	if work := snapshot.owed; work != nil {
		generation, err := skepticAssignmentGeneration(work.changeID, work.reviewID)
		return func() { delivery.Assignment(generation) }, err
	}
	if !observed.landed || queue.build == nil {
		return nil, nil
	}
	var ended []AssignmentGeneration
	for _, work := range queue.work {
		if !work.requiresOpenBuild {
			continue
		}
		generation, err := skepticAssignmentGeneration(work.changeID, work.reviewID)
		if err != nil {
			return nil, err
		}
		ended = append(ended, generation)
	}
	return func() {
		if delivery.NoWork(ended) {
			notifyAssignmentsChanged(c.cards.assignmentsChanged)
		}
	}, nil
}

// observeSkepticQueue checks the checkout outside the card lock and reselects
// work. Even on a build error the reselected queue identifies independent work.
func (c *ControlPlane) observeSkepticQueue(
	ctx context.Context, owner string, queue skepticReviewQueue,
) (skepticReviewQueue, skepticBuildObservation, error) {
	if queue.build == nil {
		return queue, skepticBuildObservation{}, nil
	}
	observed, observeErr := c.observeSkepticBuild(ctx, owner, queue.build)
	c.mu.RLock()
	queue, err := c.skepticQueueLocked(owner)
	c.mu.RUnlock()
	if err != nil || queue.build == nil {
		return queue, skepticBuildObservation{}, err
	}
	if observeErr != nil {
		return queue, observed, observeErr
	}
	if !observed.covers(queue.build) {
		err = errors.New("the build changed while reading the Skeptic assignment")
	}
	return queue, observed, err
}

// skepticQueueLocked reads the review candidates and their exact saved build
// together. The caller holds the card lock, read or write.
func (c *ControlPlane) skepticQueueLocked(owner string) (skepticReviewQueue, error) {
	records, err := c.ownerChangeCards(owner)
	if err != nil {
		return skepticReviewQueue{}, err
	}
	return deriveSkepticOwed(records, c.loadSkepticOpenBuild)
}

// observeSkepticBuild reads the build's passing runs and checkout without
// holding the card lock. A caller must check the saved inputs before use.
func (c *ControlPlane) observeSkepticBuild(
	ctx context.Context, owner string, build *buildFile,
) (skepticBuildObservation, error) {
	runs, err := c.readBuildRuns(ctx, owner, *build)
	if err != nil {
		return skepticBuildObservation{}, err
	}
	landed, err := observedBuildLanding(ctx, c.currentWorkspaceDir(), *build, runs)
	return skepticBuildObservation{build: build, landed: landed != nil}, err
}

// covers reports whether this queue needs no checkout observation or still
// has the exact inputs the current request has already observed.
func (observed skepticBuildObservation) covers(build *buildFile) bool {
	return build == nil || observed.build != nil && sameBuildLandingInputs(*observed.build, *build)
}

// eligibility applies the build observation only to an archived waiver.
func (work skepticOwedWork) eligibility(landed bool, observeErr error) skepticReviewEligibility {
	if work.requiresOpenBuild {
		if observeErr != nil {
			return skepticReviewUnresolved
		}
		if landed {
			return skepticReviewEnded
		}
	}
	return skepticReviewOwed
}

// snapshot names the first owed item and how many wait behind it using the
// successful observation already checked for this queue.
func (queue skepticReviewQueue) snapshot(observed skepticBuildObservation) skepticWorkSnapshot {
	var snapshot skepticWorkSnapshot
	for i := range queue.work {
		if queue.work[i].eligibility(observed.landed, nil) != skepticReviewOwed {
			continue
		}
		if snapshot.owed == nil {
			snapshot.owed = &queue.work[i]
			continue
		}
		snapshot.remainingOwed++
	}
	return snapshot
}

// loadSkepticOpenBuild reads the saved build and drop decision together.
// The caller holds c.mu or is recovering work before the server starts.
func (c *ControlPlane) loadSkepticOpenBuild() (*buildFile, error) {
	builds, err := c.cards.loadProjectBuilds()
	if err != nil || builds.Current == nil {
		return nil, err
	}
	provenance, _, err := c.cards.loadMadeFrom()
	if err != nil {
		return nil, err
	}
	return builds.savedOpenBuild(provenance), nil
}

// skepticWorkUnavailable records why an assignment read failed and tells the
// caller which operation can be retried without exposing local file paths.
func skepticWorkUnavailable(ctx context.Context, err error, message string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	recordBuildError(trace.SpanFromContext(ctx), err, "read skeptic work")
	return genhighbay.MakeUnavailable(errors.New(message))
}

// noteSkepticQueueFailure lets the notice owner recover a wake even if the
// evidence is repaired between two ordinary team reads.
func (c *ControlPlane) noteSkepticQueueFailure(ctx context.Context, queue skepticReviewQueue) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || ctx.Err() != nil || c.team.Service == nil || principal.ID != c.team.Owner {
		return
	}
	if slices.ContainsFunc(queue.work, func(work skepticOwedWork) bool { return work.requiresOpenBuild }) {
		c.team.Service.SkepticQueueReadBlocked()
		notifyAssignmentsChanged(c.cards.assignmentsChanged)
	}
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
// which runs once for the whole list. Its error leaves independent work known.
func deriveSkepticOwed(
	records []storedChangeCard, loadBuild func() (*buildFile, error),
) (skepticReviewQueue, error) {
	var queue skepticReviewQueue
	var build *buildFile
	var members map[buildAgreement]struct{}
	var buildErr error
	for _, rec := range records {
		if rec.card == nil {
			continue
		}
		changeID := rec.card.ChangeID
		if item, pending := pendingWaivedSkepticWork(changeID, rec.earlyAgreementReview); pending {
			queue.work = append(queue.work, item)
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
			if members == nil {
				build, buildErr = loadBuild()
				members = make(map[buildAgreement]struct{})
				if buildErr == nil && build != nil {
					if target := build.newestAcceptedTarget(); target != nil {
						for _, agreement := range target.Agreements {
							members[agreement] = struct{}{}
						}
					}
				}
			}
			if _, held := members[agreement]; held || buildErr != nil {
				item.requiresOpenBuild = true
				if buildErr == nil {
					queue.build = build
				}
				queue.work = append(queue.work, item)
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
		queue.work = append(queue.work, item)
	}
	slices.SortFunc(queue.work, func(a, b skepticOwedWork) int {
		if a.draftSeq != b.draftSeq {
			return cmp.Compare(a.draftSeq, b.draftSeq)
		}
		return cmp.Or(cmp.Compare(a.changeID, b.changeID), cmp.Compare(a.reviewID, b.reviewID))
	})
	return queue, buildErr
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
func (c *ControlPlane) buildSkepticOutcome(snap skepticWorkSnapshot) (*genhighbay.SkepticAssignmentOutcome, error) {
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
