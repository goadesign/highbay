// This file saves a person's correction to the scope or an outcome of a submitted brief.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

type (
	// briefCorrectionTarget identifies the scope (zero) or a one-based outcome in Discover.
	briefCorrectionTarget int

	// briefCorrectionState states who still needs to act and what was saved.
	briefCorrectionState string

	// briefCorrection retains the owner's accepted words and the result on the same brief.
	briefCorrection struct {
		// ID identifies the saved correction and any Architect work it creates.
		ID string `json:"id"`
		// Submission records exactly what an acceptance retry must match.
		Submission briefCorrectionSubmission `json:"submission"`
		// CurrentTarget follows this row if an earlier correction removes another outcome.
		CurrentTarget briefCorrectionTarget `json:"current_target"`
		// Original is the precise wording the person saw when they requested the change.
		Original string `json:"original"`
		// State describes the latest result of this request.
		State briefCorrectionState `json:"state"`
		// Reason explains why the existing wording covers the request or what needs clarification.
		Reason string `json:"reason,omitempty"`
		// Revised is the wording shown when the requested change was applied or found already covered.
		Revised string `json:"revised,omitempty"`
		// Removed records that the accepted edit removed the affected outcome.
		Removed bool `json:"removed,omitempty"`
		// DecidedRevision identifies the brief revision that recorded the latest disposition.
		DecidedRevision int64 `json:"decided_revision,omitempty"`
	}

	// briefCorrectionSubmission is the owner's instruction for one row in a known brief revision.
	briefCorrectionSubmission struct {
		// Revision names the direction and corrections the person reviewed before submitting.
		Revision int64 `json:"revision"`
		// Target identifies the row in that revision, even after it moves in Discover.
		Target briefCorrectionTarget `json:"target"`
		// Words are the person's requested change.
		Words string `json:"words"`
		// RetryKey identifies exactly one submission, independent of its outcome.
		RetryKey string `json:"retry_key"`
		// Replaces identifies an earlier open correction the person chose to replace.
		Replaces string `json:"replaces,omitempty"`
	}
)

const (
	// correctionPending owes the Architect an outcome edit or an explicit explanation.
	correctionPending briefCorrectionState = "pending"
	// correctionClarify owes the person a decision before the correction can proceed.
	correctionClarify briefCorrectionState = "clarification_requested"
	// correctionApplied records an actual change to the direction.
	correctionApplied briefCorrectionState = "applied"
	// correctionCovered records the wording that already satisfies the request.
	correctionCovered briefCorrectionState = "already_covered"
	// correctionWithdrawn records the person's decision to stop waiting for a change.
	correctionWithdrawn briefCorrectionState = "withdrawn"
	// correctionReplaced records that the person submitted replacement words.
	correctionReplaced briefCorrectionState = "replaced"
)

// AddressBriefCorrection answers the pending correction at the Architect's saved
// revision. It commits the result, any private source reads, and who acts next.
func (c *ControlPlane) AddressBriefCorrection(
	ctx context.Context, p *genhighbay.AddressBriefCorrectionPayload,
) (*genhighbay.BriefDirectionStatus, error) {
	result, err := c.updateBriefDirection(ctx, p.ChangeID, func(brief *briefRecord) (bool, error) {
		if err := c.checkBriefCorrectionRevision(*brief, p.PreviousRevision); err != nil {
			return false, err
		}
		if err := brief.applyBriefCorrection(p.Response); err != nil {
			return false, err
		}
		direction := brief.Outcomes.Direction
		direction.SourceReads = includeBriefSourceReads(direction.SourceReads, p.AdditionalSourceReads)
		return true, nil
	})
	if err == nil {
		notifyAssignmentsChanged(c.cards.assignmentsChanged)
	}
	return result, err
}

// SubmitBriefCorrection accepts the owner's input against the exact saved direction.
// A replay returns the same correction and its current disposition.
func (c *ControlPlane) SubmitBriefCorrection(
	ctx context.Context, p *genhighbay.SubmitBriefCorrectionPayload,
) (*genhighbay.BriefCorrection, error) {
	input := briefCorrectionSubmission{
		Revision: p.OutcomesRevision, Target: correctionTarget(p.Subject), Words: p.Text,
		RetryKey: p.IdempotencyKey,
	}
	if p.Replaces != nil {
		input.Replaces = *p.Replaces
	}
	correction, err := c.submitBriefCorrection(ctx, p.ChangeID, input)
	if err != nil {
		return nil, err
	}
	return correction.result(), nil
}

// WithdrawBriefCorrection closes the owner's open request to change the direction.
// Earlier retries return the saved withdrawal without changing the scope or outcomes.
func (c *ControlPlane) WithdrawBriefCorrection(
	ctx context.Context, p *genhighbay.WithdrawBriefCorrectionPayload,
) (*genhighbay.BriefCorrection, error) {
	correction, err := c.withdrawBriefCorrection(ctx, p.ChangeID, p.CorrectionID, p.OutcomesRevision)
	if err != nil {
		return nil, err
	}
	return correction.result(), nil
}

// submitBriefCorrection saves an exact instruction before asking the Architect to reopen the brief.
func (c *ControlPlane) submitBriefCorrection(
	ctx context.Context, changeID string, input briefCorrectionSubmission,
) (briefCorrection, error) {
	if !utf8.ValidString(input.Words) || strings.TrimSpace(input.Words) == "" || len(input.RetryKey) == 0 || len(input.RetryKey) > 128 {
		return briefCorrection{}, genhighbay.MakeUnprocessable(errors.New("provide the correction and its submission key"))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, err := c.readBriefForCorrection(ctx, changeID)
	if err != nil {
		return briefCorrection{}, err
	}
	for _, saved := range brief.Corrections {
		if saved.Submission.RetryKey == input.RetryKey {
			if saved.Submission != input {
				return briefCorrection{}, genhighbay.MakeConflict(errors.New("this submission key already saved a different correction"))
			}
			return saved, nil
		}
	}
	if err := c.checkBriefCorrectionRevision(brief, input.Revision); err != nil {
		return briefCorrection{}, err
	}
	original, visible := input.Target.wording(brief.Outcomes.Direction)
	if !visible {
		return briefCorrection{}, genhighbay.MakeUnprocessable(errors.New("this outcome is not on the saved brief"))
	}
	if input.Replaces != "" {
		replaced := brief.correction(input.Replaces)
		if replaced == nil || !replaced.open() {
			return briefCorrection{}, genhighbay.MakeConflict(errors.New("this correction has already been resolved or withdrawn"))
		}
		replaced.State = correctionReplaced
		replaced.DecidedRevision = brief.Outcomes.Revision + 1
	}
	saved := briefCorrection{
		ID: newOperationID(), Submission: input, CurrentTarget: input.Target, Original: original,
		State: correctionPending,
	}
	brief.Corrections = append(brief.Corrections, saved)
	brief.Outcomes.Revision++
	if err := c.cards.replaceBriefManifest(brief); err != nil {
		return briefCorrection{}, err
	}
	notifyAssignmentsChanged(c.cards.assignmentsChanged)
	return saved, nil
}

// withdrawBriefCorrection closes the exact open correction without editing the direction.
func (c *ControlPlane) withdrawBriefCorrection(
	ctx context.Context, changeID, correctionID string, revision int64,
) (briefCorrection, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	brief, err := c.readBriefForCorrection(ctx, changeID)
	if err != nil {
		return briefCorrection{}, err
	}
	correction := brief.correction(correctionID)
	if correction == nil {
		return briefCorrection{}, genhighbay.MakeNotFound(errors.New("there is no saved correction with this ID"))
	}
	if correction.State == correctionWithdrawn {
		return *correction, nil
	}
	if !correction.open() {
		return briefCorrection{}, genhighbay.MakeConflict(errors.New("this correction already has a saved result"))
	}
	if err := c.checkBriefCorrectionRevision(brief, revision); err != nil {
		return briefCorrection{}, err
	}
	brief.Outcomes.Revision++
	correction.State = correctionWithdrawn
	correction.DecidedRevision = brief.Outcomes.Revision
	if err := c.cards.replaceBriefManifest(brief); err != nil {
		return briefCorrection{}, err
	}
	notifyAssignmentsChanged(c.cards.assignmentsChanged)
	return *correction, nil
}

// readBriefForCorrection admits only the person who owns the saved brief. The caller holds the card lock.
func (c *ControlPlane) readBriefForCorrection(ctx context.Context, changeID string) (briefRecord, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerUser {
		return briefRecord{}, genhighbay.MakeForbidden(errors.New("only the project owner can change a brief correction"))
	}
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return briefRecord{}, err
	}
	if !found || brief.Owner != principal.ID {
		return briefRecord{}, genhighbay.MakeNotFound(errors.New("there is no saved brief for this change"))
	}
	return brief, nil
}

// checkBriefCorrectionRevision refuses edits after a proposal or another brief write wins the same lock.
func (c *ControlPlane) checkBriefCorrectionRevision(brief briefRecord, revision int64) error {
	_, proposed, err := c.cards.load(brief.ChangeID)
	if err != nil {
		return err
	}
	if proposed {
		return genhighbay.MakeConflict(errors.New("a proposal is ready; open Design to request a change"))
	}
	if brief.Outcomes == nil || brief.Outcomes.Revision != revision {
		return genhighbay.MakeConflict(errors.New("the scope, outcomes or corrections changed; reopen the brief"))
	}
	return nil
}

// actionableCorrection returns the next correction the Architect can address in this brief.
// A correction waiting on the person is still open but does not wake the Architect.
func (brief *briefRecord) actionableCorrection() *briefCorrection {
	for i := range brief.Corrections {
		correction := &brief.Corrections[i]
		if correction.State == correctionPending {
			return correction
		}
	}
	return nil
}

// correctionNextAction projects the waiting correction with the role that can act on it.
// The task owner decides whether the brief is eligible for correction work on its saved scope.
func (brief briefRecord) correctionNextAction() *genhighbay.BriefNextActionOutcome {
	if next := brief.actionableCorrection(); next != nil {
		return &genhighbay.BriefNextActionOutcome{
			Actor: "architect", Action: genhighbay.NewBriefNextActionAddressCorrection(next.result()),
		}
	}
	for _, correction := range brief.Corrections {
		if correction.State == correctionClarify {
			return &genhighbay.BriefNextActionOutcome{
				Actor: "person", Action: genhighbay.NewBriefNextActionClarifyCorrection(correction.result()),
			}
		}
	}
	return nil
}

// directionStatus returns the Architect's next step for the exact saved
// direction from the derivation get_brief uses. Saved outcomes mean it is
// never record_outcomes.
func (brief briefRecord) directionStatus(next *genhighbay.BriefNextActionOutcome) *genhighbay.BriefDirectionStatus {
	if next == nil {
		next = &genhighbay.BriefNextActionOutcome{
			Actor: "architect", Action: genhighbay.NewBriefNextActionReadyToDraft(&genhighbay.ReadyToDraft{}),
		}
	}
	return &genhighbay.BriefDirectionStatus{
		Revision: brief.Outcomes.Revision, Direction: brief.Outcomes.Direction, NextAction: next,
	}
}

// recordBriefDirection reports the scope and outcomes while the direction is
// open to a full replacement. The caller holds the card lock.
func (c *ControlPlane) recordBriefDirection(
	brief *briefRecord, p *genhighbay.RecordBriefOutcomesPayload,
) (bool, error) {
	if brief.savedOnly() {
		return false, savedRequestWaits()
	}
	if brief.hasOpenCorrection() {
		return false, genhighbay.MakeConflict(errors.New("a brief correction still needs a response; reopen it with get_brief"))
	}
	direction := *p.Direction
	revision := brief.revision()
	// A direction saved for another commit is confirmed or replaced, never
	// replayed, so a recheck always records the request's current commit.
	recheck := brief.needsRecheck(false)
	saved := brief.Outcomes
	if saved != nil {
		direction.SourceReads = includeBriefSourceReads(saved.Direction.SourceReads, p.Direction.SourceReads)
		if !recheck && sameBriefDirection(saved.Direction, &direction) &&
			brief.canReplayOutcomeReport(p.PreviousRevision) {
			return false, nil
		}
	} else {
		direction.SourceReads = includeBriefSourceReads(nil, direction.SourceReads)
	}
	if p.PreviousRevision != revision {
		return false, genhighbay.MakeConflict(errors.New(
			"the request's scope, outcomes or corrections changed; reopen it with get_brief"))
	}
	_, hasProposal, err := c.cards.load(brief.ChangeID)
	if err != nil {
		return false, err
	}
	if hasProposal {
		return false, genhighbay.MakeConflict(errors.New("the brief already has a proposal; use revise_change"))
	}
	if slices.ContainsFunc(brief.Corrections, func(correction briefCorrection) bool {
		return correction.State == correctionApplied || correction.State == correctionCovered
	}) {
		switch {
		case !recheck:
			return false, genhighbay.MakeConflict(errors.New("a correction already settled the saved direction; reopen it with get_brief and report new private sources with record_brief_source_reads"))
		case !sameBriefScopeAndOutcomes(saved.Direction, &direction):
			// The person settled this wording. Only the person changes it.
			return false, genhighbay.MakeConflict(fmt.Errorf("a correction the person settled fixed this direction; "+
				"record the same scope and outcomes on commit %s, or ask the person with ask_person to request "+
				"a change from the request's page", brief.Delivery.Commit))
		}
	}
	brief.Outcomes = &genhighbay.BriefOutcomes{
		Revision: revision + 1, Direction: &direction, PlannedCommit: brief.requestCommit(),
	}
	return true, nil
}

// includeBriefSourceReads keeps saved private reads and adds each exact new
// observation once. Multiple observations of a source may establish distinct facts.
func includeBriefSourceReads(saved, reported []*genhighbay.BriefSourceRead) []*genhighbay.BriefSourceRead {
	if len(reported) == 0 {
		return saved
	}
	type sourceRead struct{ label, locator, observed, readAt string }
	key := func(read *genhighbay.BriefSourceRead) sourceRead {
		value := sourceRead{label: read.Label, locator: read.Locator, observed: read.Observed}
		if read.ReadAt != nil {
			value.readAt = *read.ReadAt
		}
		return value
	}
	seen := make(map[sourceRead]struct{}, len(saved)+len(reported))
	for _, read := range saved {
		seen[key(read)] = struct{}{}
	}
	for _, read := range reported {
		value := key(read)
		if _, found := seen[value]; !found {
			seen[value] = struct{}{}
			saved = append(saved, read)
		}
	}
	return saved
}

// sameBriefDirection compares the direction and its source evidence for a report replay.
func sameBriefDirection(a, b *genhighbay.BriefDesignDirection) bool {
	return sameBriefScopeAndOutcomes(a, b) &&
		slices.EqualFunc(a.SourceReads, b.SourceReads, func(left, right *genhighbay.BriefSourceRead) bool {
			return reflect.DeepEqual(left, right)
		})
}

// sameBriefScopeAndOutcomes reports whether two directions state the same
// system scope and outcomes, the words a person's correction settles. Source
// reads are evidence the Architect may add without changing them.
func sameBriefScopeAndOutcomes(a, b *genhighbay.BriefDesignDirection) bool {
	return a.SystemScope == b.SystemScope && slices.Equal(a.Outcomes, b.Outcomes)
}

// requestCommit is the commit the request is scoped to, which a direction
// recorded now is planned on, or nil for a request without one.
func (brief briefRecord) requestCommit() *genhighbay.RepositoryCommit {
	if brief.Delivery == nil {
		return nil
	}
	commit := brief.Delivery.Commit
	return &commit
}

// feedback returns the accepted corrections in the same order as their brief manifest.
func (brief briefRecord) feedback() *genhighbay.BriefFeedback {
	items := make([]*genhighbay.BriefCorrection, 0, len(brief.Corrections))
	for _, correction := range brief.Corrections {
		items = append(items, correction.result())
	}
	return &genhighbay.BriefFeedback{Corrections: items}
}

// result projects the saved correction without exposing the browser's retry key.
func (correction briefCorrection) result() *genhighbay.BriefCorrection {
	result := &genhighbay.BriefCorrection{
		CorrectionID: correction.ID, Subject: correction.Submission.Target.result(), Original: correction.Original,
		Text: correction.Submission.Words, OutcomesRevision: correction.DecidedRevision,
	}
	switch correction.State {
	case correctionPending:
		result.OutcomesRevision = correction.Submission.Revision + 1
		result.Disposition = genhighbay.NewBriefCorrectionDispositionPending(&genhighbay.PendingBriefCorrection{
			Subject: correction.CurrentTarget.result(),
		})
	case correctionClarify:
		result.Disposition = genhighbay.NewBriefCorrectionDispositionClarificationRequested(&genhighbay.BriefCorrectionClarification{
			Reason: correction.Reason,
		})
	case correctionApplied:
		if correction.Removed {
			result.Disposition = genhighbay.NewBriefCorrectionDispositionOutcomeRemoved(&genhighbay.RemovedBriefOutcome{})
		} else {
			result.Disposition = genhighbay.NewBriefCorrectionDispositionReworded(&genhighbay.RevisedBriefWording{
				Wording: correction.Revised,
			})
		}
	case correctionCovered:
		result.Disposition = genhighbay.NewBriefCorrectionDispositionAlreadyCovered(&genhighbay.BriefCorrectionCoverage{
			Reason: correction.Reason, Wording: correction.Revised,
		})
	case correctionWithdrawn:
		result.Disposition = genhighbay.NewBriefCorrectionDispositionWithdrawn(&genhighbay.ClosedBriefCorrection{})
	case correctionReplaced:
		result.Disposition = genhighbay.NewBriefCorrectionDispositionReplaced(&genhighbay.ClosedBriefCorrection{})
	}
	return result
}

// correctionTarget translates the validated Discover subject to the brief owner's stored position.
func correctionTarget(subject *genhighbay.BriefCorrectionSubject) briefCorrectionTarget {
	if outcome, ok := subject.Target.AsOutcome(); ok {
		return briefCorrectionTarget(outcome.Number)
	}
	return 0
}

// result returns a typed subject without exposing the scope position as an outcome number.
func (target briefCorrectionTarget) result() *genhighbay.BriefCorrectionSubject {
	if target == 0 {
		return &genhighbay.BriefCorrectionSubject{Target: genhighbay.NewBriefCorrectionTargetScope(&genhighbay.BriefScope{})}
	}
	return &genhighbay.BriefCorrectionSubject{Target: genhighbay.NewBriefCorrectionTargetOutcome(&genhighbay.BriefOutcomeNumber{
		Number: int(target),
	})}
}

// hasOpenCorrection prevents first proposal publication while either role still owes a response.
func (brief briefRecord) hasOpenCorrection() bool {
	return slices.ContainsFunc(brief.Corrections, briefCorrection.open)
}

// checkProposalOutcomes checks that the proposal names the brief's current
// revision, that no correction still needs a response, and that the saved
// direction was recorded on the request's commit.
func (brief briefRecord) checkProposalOutcomes(expected int64) error {
	if brief.hasOpenCorrection() {
		return genhighbay.MakeConflict(errors.New("a brief correction still needs a response; reopen it with get_brief"))
	}
	if expected != brief.revision() {
		return genhighbay.MakeConflict(errors.New("the proposal must use the current revision from get_brief"))
	}
	if brief.needsRecheck(false) {
		return genhighbay.MakeConflict(fmt.Errorf(
			"record the scope and outcomes on commit %s with record_brief_outcomes before proposing", brief.Delivery.Commit))
	}
	return nil
}

// revision is the one revision an Architect write names: the saved
// direction's revision, or before any direction the revision the last scope
// replacement produced. Every scope replacement raises it, so a report or
// proposal prepared on an earlier scope never passes, even after the request
// returns to that scope.
func (brief briefRecord) revision() int64 {
	if brief.Outcomes != nil {
		return brief.Outcomes.Revision
	}
	return brief.ScopeRevision
}

// noteScopeChanged raises revision when the request's repository scope is
// replaced, and records that revision as the scope's own, so a replay check
// never mistakes it for a direction write. The caller holds the card lock.
func (brief *briefRecord) noteScopeChanged() {
	next := brief.revision() + 1
	if brief.Outcomes != nil {
		brief.Outcomes.Revision = next
	}
	brief.ScopeRevision = next
}

// needsRecheck reports whether the saved direction must be recorded again on
// the request's commit before design: the request has a commit, the direction
// was recorded on another commit or Highbay holds none for it, and the change
// has no proposal. get_brief, propose_change and the change's stage all use it.
func (brief briefRecord) needsRecheck(proposed bool) bool {
	return !proposed && brief.Delivery != nil && brief.Outcomes != nil &&
		(brief.Outcomes.PlannedCommit == nil || *brief.Outcomes.PlannedCommit != brief.Delivery.Commit)
}

// canReplayOutcomeReport distinguishes a retry from an unchanged report prepared before a person acted.
func (brief briefRecord) canReplayOutcomeReport(previous int64) bool {
	if previous == brief.Outcomes.Revision {
		return true
	}
	// Only the write that produced the saved revision can be retried: a scope
	// replacement or an older report never replays.
	if previous != brief.Outcomes.Revision-1 || brief.ScopeRevision == brief.Outcomes.Revision {
		return false
	}
	for _, correction := range brief.Corrections {
		if correction.Submission.Revision == previous || correction.DecidedRevision == brief.Outcomes.Revision {
			return false
		}
	}
	return true
}

// validateBriefCorrections rejects an unreadable feedback history before it can affect a proposal or a wake.
func (brief briefRecord) validateBriefCorrections() error {
	if len(brief.Corrections) == 0 {
		return nil
	}
	if brief.Outcomes == nil {
		return errors.New("saved corrections have no reported brief outcomes")
	}
	ids := make(map[string]bool, len(brief.Corrections))
	retries := make(map[string]bool, len(brief.Corrections))
	for _, correction := range brief.Corrections {
		input := correction.Submission
		if !opIDPattern.MatchString(correction.ID) || ids[correction.ID] || retries[input.RetryKey] ||
			input.Revision < 1 || input.Revision >= brief.Outcomes.Revision || input.Target < 0 ||
			correction.CurrentTarget < 0 || (input.Target == 0) != (correction.CurrentTarget == 0) ||
			strings.TrimSpace(input.Words) == "" || len(input.RetryKey) == 0 || len(input.RetryKey) > 128 ||
			strings.TrimSpace(correction.Original) == "" || (input.Replaces != "" && !ids[input.Replaces]) {
			return errors.New("saved correction has invalid identity or input")
		}
		ids[correction.ID] = true
		retries[input.RetryKey] = true
		if correction.State == correctionPending {
			if _, found := correction.CurrentTarget.wording(brief.Outcomes.Direction); !found || correction.DecidedRevision != 0 {
				return errors.New("a pending correction has no current outcome or already has a result")
			}
			continue
		}
		if correction.DecidedRevision <= input.Revision || correction.DecidedRevision > brief.Outcomes.Revision {
			return errors.New("saved correction result has an invalid revision")
		}
		switch correction.State {
		case correctionApplied, correctionCovered, correctionClarify, correctionReplaced, correctionWithdrawn:
		default:
			return errors.New("saved correction has an unknown result")
		}
	}
	return nil
}

// applyBriefCorrection edits the selected item or saves the explanation. The
// caller holds the card lock and has checked the exact direction revision.
func (brief *briefRecord) applyBriefCorrection(response genhighbay.BriefCorrectionResponse) error {
	correction := brief.actionableCorrection()
	if correction == nil {
		return genhighbay.MakeConflict(errors.New("no correction needs an Architect response at this revision; reopen the brief"))
	}
	direction := brief.Outcomes.Direction
	target := correction.CurrentTarget
	revision := brief.Outcomes.Revision + 1
	switch response.Kind() {
	case genhighbay.BriefCorrectionResponseKindReword:
		edit, _ := response.AsReword()
		old, _ := target.wording(direction)
		if edit.Wording == old {
			return genhighbay.MakeUnprocessable(errors.New("give new wording or explain why the existing wording covers the correction"))
		}
		if target == 0 {
			direction.SystemScope = edit.Wording
		} else {
			direction.Outcomes[target-1] = edit.Wording
		}
		correction.Revised = edit.Wording
		correction.State = correctionApplied
	case genhighbay.BriefCorrectionResponseKindRemoveOutcome:
		if target == 0 || len(direction.Outcomes) == 1 {
			return genhighbay.MakeUnprocessable(errors.New("the scope and the only remaining outcome cannot be removed"))
		}
		direction.Outcomes = slices.Delete(direction.Outcomes, int(target)-1, int(target))
		correction.Removed = true
		correction.State = correctionApplied
		brief.moveCorrectionsAfterRemoval(correction.ID, target, revision)
	case genhighbay.BriefCorrectionResponseKindAlreadyCovered:
		covered, _ := response.AsAlreadyCovered()
		wording, found := correctionTarget(covered.Subject).wording(direction)
		if !found {
			return genhighbay.MakeUnprocessable(errors.New("choose the existing wording that covers this correction"))
		}
		correction.Revised = wording
		correction.Reason = strings.TrimSpace(covered.Reason)
		correction.State = correctionCovered
	case genhighbay.BriefCorrectionResponseKindNeedsClarification:
		clarify, _ := response.AsNeedsClarification()
		correction.Reason = strings.TrimSpace(clarify.Reason)
		correction.State = correctionClarify
	default:
		return genhighbay.MakeUnprocessable(errors.New("choose how the Architect answered the correction"))
	}
	correction.DecidedRevision = revision
	brief.Outcomes.Revision = revision
	return nil
}

// moveCorrectionsAfterRemoval follows untouched rows and surfaces a second request on the removed row.
func (brief *briefRecord) moveCorrectionsAfterRemoval(
	appliedID string, removed briefCorrectionTarget, revision int64,
) {
	for i := range brief.Corrections {
		correction := &brief.Corrections[i]
		if correction.ID == appliedID || !correction.open() {
			continue
		}
		if correction.CurrentTarget > removed {
			correction.CurrentTarget--
		} else if correction.CurrentTarget == removed {
			correction.State = correctionClarify
			correction.Reason = "Another correction removed this outcome. Choose a current outcome or withdraw this correction."
			correction.DecidedRevision = revision
		}
	}
}

// correction returns the saved row for a retry or transition under the card lock.
func (brief *briefRecord) correction(id string) *briefCorrection {
	for i := range brief.Corrections {
		if brief.Corrections[i].ID == id {
			return &brief.Corrections[i]
		}
	}
	return nil
}

// open reports whether publishing a proposal would leave this correction unresolved.
func (correction briefCorrection) open() bool {
	return correction.State == correctionPending || correction.State == correctionClarify
}

// wording reads one exact row of the supplied direction without guessing at another position.
func (target briefCorrectionTarget) wording(direction *genhighbay.BriefDesignDirection) (string, bool) {
	switch index := int(target); {
	case index == 0:
		return direction.SystemScope, true
	case index > 0 && index <= len(direction.Outcomes):
		return direction.Outcomes[index-1], true
	default:
		return "", false
	}
}
