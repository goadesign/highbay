// This file accepts the change owner's design edits and records their outcomes.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/goadesign/highbay/internal/gitread"
)

// savedDesignUpdate holds one accepted input and its current outcome. The
// retry key and the proposal before application belong to the server.
type savedDesignUpdate struct {
	// Item is the accepted input and its latest visible state.
	Item genhighbay.DesignUpdate `json:"item"`
	// RetryKey identifies repeated submissions of the same input.
	RetryKey string `json:"retry_key"`
	// RetryAliases records the retry keys from additional tabs that requested
	// the same project refresh while it was unfinished.
	RetryAliases []string `json:"retry_aliases,omitempty"`
	// AppliedFrom identifies the revision the Architect took. It names
	// the earlier design for applied updates and the last claim for blocked updates.
	AppliedFrom string `json:"applied_from,omitempty"`
	// ApprovedOverlap is the complete overlap review the owner accepted.
	ApprovedOverlap *genhighbay.DesignOverlapReview `json:"approved_overlap,omitempty"`
	// LegacyResolveAgainst identifies a saved decision from the old one-file
	// review. It never authorizes a new assignment or a new proposal.
	LegacyResolveAgainst string `json:"resolve_against,omitempty"`
	// ReturnID names the update's latest return to the Architect's queue
	// after the Architect took it or it waited for the person. Empty until
	// the first return; see returnToQueue.
	ReturnID string `json:"return_id,omitempty"`
}

// checkedDesignUpdate ties a publishable result to the assignment used when
// checking it, so an answer received during those checks requires a retry.
type checkedDesignUpdate struct {
	// Assignment is the state used to prepare the result.
	Assignment savedDesignUpdate
	// Refresh proves that a change request was evaluated from its assigned source.
	Refresh *assignedStoryRefreshWitness
	// Result describes the evaluated revision once it is saved.
	Result genhighbay.DesignUpdateStateBranchApplied
}

// savedHistoricalDesign holds a revision no longer in the card's current slots.
type savedHistoricalDesign struct {
	// Revision holds the evaluation and the commit it read.
	Revision *proposedFile `json:"revision"`
	// Layouts holds the adjustments saved on the change when this revision was
	// replaced, by view. Merging the revision writes only these.
	Layouts map[string]json.RawMessage `json:"layouts,omitempty"`
	// AgreedLayout is the complete arrangement the user agreed to, when captured.
	// It also holds the project's own positions, so it is shown and exported but
	// never merged.
	AgreedLayout json.RawMessage `json:"agreed_layout,omitempty"`
}

// SubmitDesignUpdate accepts the owner's saved Markdown against an exact
// revision or accepted edit. Retries return the originally accepted row.
func (c *ControlPlane) SubmitDesignUpdate(
	ctx context.Context, p *genhighbay.SubmitDesignUpdatePayload,
) (*genhighbay.DesignUpdate, error) {
	if p.Base == nil || p.Base.From.Validate() != nil || !validDesignDocumentPath(p.Path) ||
		!utf8.ValidString(p.Markdown) || len(p.Markdown) > maxLayoutFileBytes {
		return nil, genhighbay.MakeUnprocessable(errors.New("provide a saved document, its edit base, and valid UTF-8 Markdown"))
	}
	return c.acceptDesignUpdate(ctx, p.ChangeID, p.IdempotencyKey, genhighbay.DesignUpdate{
		Source: "document",
		Base:   p.Base,
		Input: genhighbay.NewDesignUpdateEditDocumentEdit(&genhighbay.DesignUpdateEditBranchDocumentEdit{
			Path: p.Path, Markdown: p.Markdown,
		}),
	})
}

// SubmitDesignChangeRequest queues the owner's words against the exact proposal
// and subject they reviewed. Replaying the same input returns its saved row.
func (c *ControlPlane) SubmitDesignChangeRequest(
	ctx context.Context, p *genhighbay.SubmitDesignChangeRequestPayload,
) (*genhighbay.DesignUpdate, error) {
	if p.Subject == nil || p.Subject.Target.Validate() != nil || strings.TrimSpace(p.Text) == "" {
		return nil, genhighbay.MakeUnprocessable(errors.New("provide the proposal subject and the requested change"))
	}
	return c.acceptDesignUpdate(ctx, p.ChangeID, p.IdempotencyKey, genhighbay.DesignUpdate{
		Source: "request",
		Base:   designRevisionBase(p.RequestRevision),
		Input: genhighbay.NewDesignUpdateEditChangeRequest(&genhighbay.DesignUpdateEditBranchChangeRequest{
			Subject: p.Subject,
			Text:    p.Text,
		}),
	})
}

// CancelDesignUpdate cancels an update waiting to proceed or withdraws the
// owner's change request while the Architect is applying it.
// Repeating a cancellation on that same item returns its saved result.
func (c *ControlPlane) CancelDesignUpdate(
	ctx context.Context, p *genhighbay.CancelDesignUpdatePayload,
) (*genhighbay.DesignUpdate, error) {
	return c.transitionDesignUpdate(ctx, p.ChangeID, p.UpdateID, func(update *savedDesignUpdate, _ storedChangeCard) (bool, error) {
		if update.legacyOverlapApplying() {
			return false, genhighbay.MakeConflict(errors.New("open History to stop the incomplete overlap review"))
		}
		switch update.Item.Status.Kind() {
		case genhighbay.DesignUpdateStateKindPending:
			update.Item.Status = genhighbay.NewDesignUpdateStateCancelled(&genhighbay.DesignUpdateCancelled{})
		case genhighbay.DesignUpdateStateKindApplying:
			if !withdrawableDesignRequest(update.Item.Input) {
				return false, genhighbay.MakeConflict(errors.New("only a Design update waiting to proceed can be cancelled"))
			}
			update.Item.Status = genhighbay.NewDesignUpdateStateCancelled(&genhighbay.DesignUpdateCancelled{})
		case genhighbay.DesignUpdateStateKindNeedsAttention:
			waiting, _ := update.Item.Status.AsNeedsAttention()
			if waiting.Attention.Kind() == genhighbay.DesignUpdateObstacleKindConflict ||
				waiting.Attention.Kind() == genhighbay.DesignUpdateObstacleKindConflictUnavailable {
				return false, genhighbay.MakeConflict(errors.New("resolve the overlapping edit to finish this Design update"))
			}
			update.Item.Status = genhighbay.NewDesignUpdateStateCancelled(&genhighbay.DesignUpdateCancelled{})
		case genhighbay.DesignUpdateStateKindCancelled:
		case genhighbay.DesignUpdateStateKindApplied:
			if withdrawableDesignRequest(update.Item.Input) {
				return false, genhighbay.MakeConflict(errors.New("the Architect already included this request in a saved proposal"))
			}
			return false, genhighbay.MakeConflict(errors.New("only a Design update waiting to proceed can be cancelled"))
		default:
			return false, genhighbay.MakeConflict(errors.New("only a Design update waiting to proceed can be cancelled"))
		}
		return true, nil
	})
}

// ResolveDesignUpdate admits the owner's decision for one complete review.
// Git reads happen before the lock that checks and records the decision.
func (c *ControlPlane) ResolveDesignUpdate(
	ctx context.Context, p *genhighbay.ResolveDesignUpdatePayload,
) (*genhighbay.DesignUpdate, error) {
	const reviewClosed = "This overlap review is no longer open. Your choice wasn’t applied. Check the update in History."
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerUser {
		return nil, genhighbay.MakeForbidden(errors.New("only the project owner can decide an overlap review"))
	}
	var observed *savedDesignUpdate
	if p.Resolution == "proceed" {
		record, update, err := c.designOverlapRecord(ctx, p.ChangeID, p.UpdateID, p.RequestRevision, CallerUser)
		if err != nil {
			return nil, err
		}
		review := update.waitingOverlap()
		if review == nil {
			return nil, genhighbay.MakeConflict(errors.New(reviewClosed))
		}
		if review.RequestRevision != p.RequestRevision {
			return nil, genhighbay.MakeConflict(errors.New(overlapProposalChangedMessage))
		}
		if _, err := c.readDesignOverlaps(ctx, record, *update, review, ""); err != nil {
			return nil, err
		}
		observed = update
	}
	return c.transitionDesignUpdate(ctx, p.ChangeID, p.UpdateID, func(update *savedDesignUpdate, record storedChangeCard) (bool, error) {
		if p.RequestRevision != record.latest().card.RequestRevision {
			return false, genhighbay.MakeConflict(errors.New(overlapProposalChangedMessage))
		}
		switch p.Resolution {
		case "proceed":
			review := update.waitingOverlap()
			if review == nil {
				return false, genhighbay.MakeConflict(errors.New(reviewClosed))
			}
			if review.RequestRevision != p.RequestRevision {
				return false, genhighbay.MakeConflict(errors.New(overlapProposalChangedMessage))
			}
			if !sameDesignUpdatePreparation(observed, update) || !reflect.DeepEqual(observed.waitingOverlap(), review) {
				return false, genhighbay.MakeConflict(errors.New("This overlap review changed. Your choice wasn’t applied. Check the update in History."))
			}
			update.ApprovedOverlap = review
			update.LegacyResolveAgainst = ""
			update.returnToQueue()
		case "stop":
			if !update.canStopOverlap(p.RequestRevision) {
				return false, genhighbay.MakeConflict(errors.New(reviewClosed))
			}
			update.Item.Status = genhighbay.NewDesignUpdateStateNotApplied(&genhighbay.DesignUpdateNotApplied{})
			update.ApprovedOverlap = nil
		default:
			return false, genhighbay.MakeUnprocessable(errors.New("choose proceed or stop"))
		}
		return true, nil
	})
}

// RestoreDesignRevision queues a design the owner previously evaluated as a
// new proposal on the change.
func (c *ControlPlane) RestoreDesignRevision(
	ctx context.Context, p *genhighbay.RestoreDesignRevisionPayload,
) (*genhighbay.DesignUpdate, error) {
	return c.acceptDesignUpdate(ctx, p.ChangeID, p.IdempotencyKey, genhighbay.DesignUpdate{
		Source: "restore",
		Base:   designRevisionBase(p.BaseRevision),
		Input: genhighbay.NewDesignUpdateEditRestore(&genhighbay.DesignUpdateEditBranchRestore{
			TargetRevision: p.TargetRevision,
		}),
	})
}

// UndoDesignUpdate queues the reverse of one applied update. The Architect
// applies that difference to the proposal then current.
func (c *ControlPlane) UndoDesignUpdate(
	ctx context.Context, p *genhighbay.UndoDesignUpdatePayload,
) (*genhighbay.DesignUpdate, error) {
	return c.acceptDesignUpdate(ctx, p.ChangeID, p.IdempotencyKey, genhighbay.DesignUpdate{
		Source: "undo",
		Input: genhighbay.NewDesignUpdateEditUndo(&genhighbay.DesignUpdateEditBranchUndo{
			TargetUpdateID: p.UpdateID,
		}),
	})
}

// acceptDesignUpdate checks the immutable input and saves a new queue row.
// The change lock keeps base selection, retry detection and order consistent.
func (c *ControlPlane) acceptDesignUpdate(
	ctx context.Context, changeID, retryKey string, item genhighbay.DesignUpdate,
) (*genhighbay.DesignUpdate, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	if len(retryKey) == 0 || len(retryKey) > 128 {
		return nil, genhighbay.MakeUnprocessable(errors.New("idempotency_key must be 1 to 128 bytes"))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	record, err := c.ownedCard(principal, changeID)
	if err != nil {
		return nil, err
	}
	saved, accepted, err := c.addDesignUpdate(ctx, &record, retryKey, item)
	if err != nil || !accepted {
		return saved, err
	}
	if err := c.cards.save(record); err != nil {
		return nil, err
	}
	notifyAssignmentsChanged(c.cards.assignmentsChanged)
	return saved, nil
}

// addDesignUpdate checks the exact base and adds any newly accepted row while
// the caller holds c.mu. The caller saves it together with related metadata.
func (c *ControlPlane) addDesignUpdate(
	ctx context.Context, record *storedChangeCard, retryKey string, item genhighbay.DesignUpdate,
) (*genhighbay.DesignUpdate, bool, error) {
	if prior, err := record.replayDesignUpdate(retryKey, item); prior != nil || err != nil {
		return prior, false, err
	}
	latest := record.latest()
	if latest.designCommit == "" && !cardOnlyDesignUpdate(item.Input.Kind()) {
		return nil, false, genhighbay.MakeConflict(errors.New("the change has no evaluated design to update"))
	}
	switch item.Input.Kind() {
	case genhighbay.DesignUpdateEditKindChangeRequest:
		base, _ := item.Base.From.AsRevision()
		if latest.card.Status != StatusNeedsConfirmation || base.RequestRevision != latest.card.RequestRevision {
			return nil, false, genhighbay.MakeConflict(errors.New("the proposal changed; reopen it before requesting a change"))
		}
		request, _ := item.Input.AsChangeRequest()
		subject, err := record.designChangeSubject(latest, request.Subject.Target)
		if err != nil {
			return nil, false, err
		}
		if subject.title == "" {
			return nil, false, genhighbay.MakeUnprocessable(errors.New("the selected subject is not in this proposal"))
		}
		request.SubjectTitle, request.FlowTitle = subject.title, subject.flowTitle
	case genhighbay.DesignUpdateEditKindDocumentEdit:
		edit, _ := item.Input.AsDocumentEdit()
		base, err := c.designUpdateMarkdown(ctx, *record, item.Base, edit.Path)
		if err != nil {
			return nil, false, err
		}
		if item.Source == "document" && !generatedBlocksMatch(base, edit.Markdown) {
			return nil, false, genhighbay.MakeUnprocessable(errors.New("generated sections are read-only in the document editor"))
		}
	case genhighbay.DesignUpdateEditKindRestore:
		restore, _ := item.Input.AsRestore()
		base, _ := item.Base.From.AsRevision()
		if base.RequestRevision != latest.card.RequestRevision {
			return nil, false, genhighbay.MakeConflict(errors.New("the current proposal changed; reopen it before restoring a design"))
		}
		if record.designAtRevision(restore.TargetRevision) == "" {
			return nil, false, genhighbay.MakeNotFound(errors.New("the requested design revision is not saved on this change"))
		}
	case genhighbay.DesignUpdateEditKindUndo:
		undo, _ := item.Input.AsUndo()
		target := record.designUpdate(undo.TargetUpdateID)
		if target == nil {
			return nil, false, genhighbay.MakeNotFound(errors.New("the update to undo does not exist on this change"))
		}
		if target.Item.Status.Kind() != genhighbay.DesignUpdateStateKindApplied {
			return nil, false, genhighbay.MakeConflict(errors.New("only an applied Design update can be undone"))
		}
		switch target.Item.Input.Kind() {
		case genhighbay.DesignUpdateEditKindProjectRefresh:
			return nil, false, genhighbay.MakeUnprocessable(errors.New("decline the revised proposal to keep the previous Agreement"))
		case genhighbay.DesignUpdateEditKindResolveQuestionAnswer:
			return nil, false, genhighbay.MakeUnprocessable(errors.New("revise the Change Card to revisit this earlier answer"))
		case genhighbay.DesignUpdateEditKindResolveExampleReview:
			return nil, false, genhighbay.MakeUnprocessable(errors.New("revise the Change Card to revisit this earlier example"))
		case genhighbay.DesignUpdateEditKindResolvePreservedReview:
			return nil, false, genhighbay.MakeUnprocessable(errors.New("revise the Change Card to revisit this earlier preserved behavior"))
		}
		item.Base = designRevisionBase(latest.card.RequestRevision)
	}
	return record.queueDesignUpdate(retryKey, item), true, nil
}

// replayDesignUpdate returns the exact previously accepted input for a retry.
// Reusing its key for a different submission returns a conflict.
func (record storedChangeCard) replayDesignUpdate(
	retryKey string, item genhighbay.DesignUpdate,
) (*genhighbay.DesignUpdate, error) {
	for _, update := range record.designUpdates {
		if update.RetryKey != retryKey && !slices.Contains(update.RetryAliases, retryKey) {
			continue
		}
		saved := update.Item
		if item.Source != saved.Source || !sameDesignUpdateSubmission(item.Input, saved.Input) ||
			item.Base != nil && !reflect.DeepEqual(item.Base, saved.Base) {
			return nil, genhighbay.MakeConflict(errors.New("idempotency_key already identifies a different Design update"))
		}
		return &saved, nil
	}
	return nil, nil
}

// queueDesignUpdate gives a checked submission its saved identity and position.
func (record *storedChangeCard) queueDesignUpdate(retryKey string, item genhighbay.DesignUpdate) *genhighbay.DesignUpdate {
	item.UpdateID = newOperationID()
	item.AcceptedAt = time.Now().UTC().Format(time.RFC3339Nano)
	item.Status = genhighbay.NewDesignUpdateStatePending(&genhighbay.DesignUpdatePending{})
	record.designUpdates = append(record.designUpdates, savedDesignUpdate{Item: item, RetryKey: retryKey})
	return &item
}

// transitionDesignUpdate saves the owner's change under the card lock. A
// callback reporting an unchanged update returns its receipt without a write.
func (c *ControlPlane) transitionDesignUpdate(
	ctx context.Context, changeID, updateID string,
	change func(*savedDesignUpdate, storedChangeCard) (bool, error),
) (*genhighbay.DesignUpdate, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	record, err := c.ownedCard(principal, changeID)
	if err != nil {
		return nil, err
	}
	update := record.designUpdate(updateID)
	if update == nil {
		return nil, genhighbay.MakeNotFound(errors.New("the Design update does not exist on this change"))
	}
	wasApplying := update.Item.Status.Kind() == genhighbay.DesignUpdateStateKindApplying
	changed, err := change(update, record)
	if err != nil {
		return nil, err
	}
	if !changed {
		return &update.Item, nil
	}
	if err := c.cards.save(record); err != nil {
		return nil, err
	}
	if wasApplying && !update.keepLegacyOverlapInputs() && update.Item.Status.Kind() != genhighbay.DesignUpdateStateKindApplying {
		c.retireDesignUpdateInputs(ctx, changeID, update)
	}
	notifyAssignmentsChanged(c.cards.assignmentsChanged)
	return &update.Item, nil
}

// designUpdateMarkdown reads the exact authored Markdown on which a save was based.
func (c *ControlPlane) designUpdateMarkdown(
	ctx context.Context, record storedChangeCard, base *genhighbay.DesignTextOrigin, path string,
) (string, error) {
	if prior, ok := base.From.AsUpdate(); ok {
		update := record.designUpdate(prior.UpdateID)
		if update != nil {
			if edit, ok := update.Item.Input.AsDocumentEdit(); ok && edit.Path == path {
				return edit.Markdown, nil
			}
		}
		return "", genhighbay.MakeNotFound(errors.New("the edit base is not an accepted edit to this document"))
	}
	revision, _ := base.From.AsRevision()
	commit := record.designAtRevision(revision.RequestRevision)
	if commit == "" {
		return "", genhighbay.MakeNotFound(errors.New("the edit base does not name an evaluated revision of this change"))
	}
	files, err := c.cards.readAuthoredDesign(ctx, commit)
	if err != nil {
		return "", err
	}
	text, exists := files[path]
	if !exists {
		return "", genhighbay.MakeNotFound(fmt.Errorf("document %q is not present in the edit base", path))
	}
	return text, nil
}

// designRevisionBase makes the base reference carried by edits of a saved revision.
func designRevisionBase(revision string) *genhighbay.DesignTextOrigin {
	return &genhighbay.DesignTextOrigin{
		From: genhighbay.NewDesignTextSourceRevision(&genhighbay.DesignTextSourceBranchRevision{RequestRevision: revision}),
	}
}

// designAtRevision finds the commit pinned by the current or an earlier revision.
func (record storedChangeCard) designAtRevision(revision string) string {
	if record.card.RequestRevision == revision {
		return record.designCommit
	}
	if record.proposed != nil && record.proposed.card.RequestRevision == revision {
		return record.proposed.designCommit
	}
	if prior, exists := record.designHistory[revision]; exists {
		return prior.Revision.DesignCommit
	}
	return ""
}

// rememberDesign preserves the source of a revision when it leaves the card's
// current slots. Reopening that source never reads the live project folder.
func (record *storedChangeCard) rememberDesign(prior storedRevision) {
	if prior.designCommit == "" || prior.card.RequestRevision == record.card.RequestRevision ||
		record.proposed != nil && prior.card.RequestRevision == record.proposed.card.RequestRevision {
		return
	}
	if record.designHistory == nil {
		record.designHistory = make(map[string]savedHistoricalDesign)
	}
	record.designHistory[prior.card.RequestRevision] = savedHistoricalDesign{
		Revision:     revisionFileOf(prior),
		Layouts:      cloneRawMessageMap(record.diagramLayouts),
		AgreedLayout: json.RawMessage(prior.agreedLayoutJSON),
	}
}

// designUpdate returns the uniquely addressed update in this change's queue.
func (record storedChangeCard) designUpdate(id string) *savedDesignUpdate {
	for i := range record.designUpdates {
		if record.designUpdates[i].Item.UpdateID == id {
			return &record.designUpdates[i]
		}
	}
	return nil
}

// firstUnfinishedDesignUpdate gives the Architect the earliest edit still needing work.
func (record storedChangeCard) firstUnfinishedDesignUpdate() *savedDesignUpdate {
	for i := range record.designUpdates {
		update := &record.designUpdates[i]
		switch update.Item.Status.Kind() {
		case genhighbay.DesignUpdateStateKindPending, genhighbay.DesignUpdateStateKindApplying, genhighbay.DesignUpdateStateKindNeedsAttention:
			return update
		}
	}
	return nil
}

// pendingDesignUpdate identifies the queue head available to an Architect.
// An update already taken or waiting for the person holds later items in order.
func (record storedChangeCard) pendingDesignUpdate() *savedDesignUpdate {
	head := record.firstUnfinishedDesignUpdate()
	if head != nil && head.Item.Status.Kind() == genhighbay.DesignUpdateStateKindPending {
		return head
	}
	return nil
}

// designUpdateAgreementBlocker gives the proposal and the agreement operation
// the same reason to wait for the next accepted Design update.
func (record storedChangeCard) designUpdateAgreementBlocker() *genhighbay.StudioAgreementBlocker {
	update := record.firstUnfinishedDesignUpdate()
	if update == nil {
		return nil
	}
	return &genhighbay.StudioAgreementBlocker{
		Kind:      "pending_design_updates",
		TargetKey: &update.Item.UpdateID,
		Message:   "Pending Design updates must finish before you can agree.",
	}
}

// designAnswerState reopens the decision the person saw, so applying a queued
// answer cannot authorize an option whose commitment later changed.
func (record storedChangeCard) designAnswerState(
	accepted *genhighbay.DesignAnswer,
) (*genhighbay.DecisionAnswerState, *pendingDecisionOptionCheck, error) {
	revision, found, err := record.revisionMetadataAt(accepted.SeenRevision)
	if err != nil {
		return nil, nil, err
	}
	if !found {
		return nil, nil, errors.New("the saved decision revision is missing")
	}
	workflow, err := record.revisionWorkflow(revision)
	if err != nil {
		return nil, nil, err
	}
	if workflow == nil {
		return nil, nil, errors.New("the saved decision revision has no evaluated decisions")
	}
	decision := findDecision(workflow.Decisions, accepted.DecisionKey)
	if decision == nil {
		return nil, nil, errors.New("the decision is missing from its saved revision")
	}
	var answer genhighbay.DecisionChoice
	switch accepted.Selection {
	case "selected_option":
		answer = genhighbay.NewDecisionChoiceSelectedOption(genhighbay.DecisionChoiceBranchSelectedOption(accepted.Answer))
	case "custom_answer":
		answer = genhighbay.NewDecisionChoiceCustomAnswer(genhighbay.DecisionChoiceBranchCustomAnswer(accepted.Answer))
	default:
		return nil, nil, errors.New("the saved decision selection is invalid")
	}
	return prepareDecisionAnswer(revision, *workflow.Structural, decision, answer)
}

// answersForUpdate returns the accepted choices and any later answer to the
// Architect's question in their order of acceptance.
func answersForUpdate(update savedDesignUpdate) iter.Seq[*genhighbay.DesignAnswer] {
	return func(yield func(*genhighbay.DesignAnswer) bool) {
		if input, ok := update.Item.Input.AsAnswer(); ok {
			for _, choice := range input.Choices {
				if !yield(choice) {
					return
				}
			}
		}
		if update.Item.Reply != nil {
			yield(update.Item.Reply)
		}
	}
}

// sameDesignUpdatePreparation guards the accepted input and the person's
// conflict or question resolution while preparation runs outside the lock.
func sameDesignUpdatePreparation(before, after *savedDesignUpdate) bool {
	return before.LegacyResolveAgainst == after.LegacyResolveAgainst &&
		before.ReturnID == after.ReturnID && reflect.DeepEqual(before.ApprovedOverlap, after.ApprovedOverlap) &&
		reflect.DeepEqual(before.Item.Input, after.Item.Input) &&
		reflect.DeepEqual(before.Item.Reply, after.Item.Reply)
}

// returnToQueue puts an update that the Architect took, or that waited for
// the person, back in the Architect's queue under a new ReturnID. Every
// writer that returns an update to pending calls it, so each return is a new
// Architect task and wake notice, and a notice or launch from an earlier
// delivery of the same update cannot stand in for it.
func (u *savedDesignUpdate) returnToQueue() {
	u.Item.Status = genhighbay.NewDesignUpdateStatePending(&genhighbay.DesignUpdatePending{})
	u.ReturnID = newOperationID()
}

// proposedDecisionAnswers shows choices still in the queue without binding
// them to a design other than the one the Architect eventually publishes.
func (record storedChangeCard) proposedDecisionAnswers(revision storedRevision) ([]*genhighbay.DecisionAnswerState, error) {
	answers := revision.decisionAnswers
	for _, update := range record.designUpdates {
		switch update.Item.Status.Kind() {
		case genhighbay.DesignUpdateStateKindPending, genhighbay.DesignUpdateStateKindApplying, genhighbay.DesignUpdateStateKindNeedsAttention:
		default:
			continue
		}
		for accepted := range answersForUpdate(update) {
			answer, _, err := record.designAnswerState(accepted)
			if err != nil {
				return nil, err
			}
			answers = upsertDecisionAnswer(answers, answer)
		}
	}
	return answers, nil
}

// designUpdateForRevision binds a result to the current assignment. An
// unrelated proposal cannot replace a revision the Architect is updating.
func designUpdateForRevision(record storedChangeCard, p *genhighbay.ReviseChangePayload) (*savedDesignUpdate, error) {
	first := record.firstUnfinishedDesignUpdate()
	if first == nil || first.Item.Status.Kind() != genhighbay.DesignUpdateStateKindApplying {
		if p.DesignUpdateID != nil {
			return nil, genhighbay.MakeConflict(errors.New("no Design update is assigned against that revision"))
		}
		return nil, nil
	}
	if p.DesignUpdateID == nil || first.Item.UpdateID != *p.DesignUpdateID || first.AppliedFrom != p.RequestRevision {
		return nil, genhighbay.MakeConflict(errors.New("finish the assigned Design update on its current revision before replacing the proposal"))
	}
	if first.legacyOverlapApplying() {
		return nil, genhighbay.MakeConflict(errors.New("this update was prepared after an incomplete overlap review; open History to stop it before starting another update"))
	}
	if p.StoryRefreshOpID == nil && designUpdateNeedsStoryRefresh(record, *first) {
		if withdrawableDesignRequest(first.Item.Input) || record.latest().madeFrom.reviewedProjectCommit() != "" {
			return nil, genhighbay.MakeUnprocessable(errors.New("call refresh_design_update on the assigned source before proposing the result"))
		}
		return nil, genhighbay.MakeUnprocessable(errors.New("run refresh_story against the update's completed draft before proposing the result"))
	}
	return first, nil
}

// checkDesignUpdateResult checks that the refreshed result generates and
// calculates the changes the person will see after publication.
func (c *ControlPlane) checkDesignUpdateResult(
	ctx context.Context, record storedChangeCard, prior storedRevision, applying savedDesignUpdate, snapshot refreshedSnapshot,
) (_ *checkedDesignUpdate, resultErr error) {
	if snapshot.systemEval == nil {
		return nil, genhighbay.MakeUnprocessable(errors.New("the Design update needs a succeeded evaluation of its system design"))
	}
	if response, removal := applying.Item.Input.AsResolveRemoval(); removal {
		decision := findDecision(snapshot.systemEval.Decisions, response.DecisionKey)
		switch response.Action {
		case "remove":
			if decision != nil {
				return nil, genhighbay.MakeUnprocessable(fmt.Errorf("remove decision %q before recording this update", response.DecisionKey))
			}
		case "keep":
			if decision == nil || optionWithCommitment(decision, response.Previous.Commitment) == nil {
				return nil, genhighbay.MakeUnprocessable(fmt.Errorf("restore the accepted commitment for decision %q before recording this update", response.DecisionKey))
			}
		}
	}
	repo := filepath.Join(c.cards.dir, designRepoName)
	embedded := gitread.NewModuleSource(ctx, repo, "", snapshot.prepared.commit)
	defer func() { resultErr = errors.Join(resultErr, embedded.Close()) }()
	if restore, ok := applying.Item.Input.AsRestore(); ok {
		restoreCommit := record.designAtRevision(restore.TargetRevision)
		original, entryDir, err := c.cards.readDesignCommit(ctx, restoreCommit)
		if err != nil {
			return nil, err
		}
		if !maps.Equal(original, snapshot.files) {
			return nil, genhighbay.MakeUnprocessable(errors.New("the evaluated draft differs from the restored design; apply the prepared source as supplied"))
		}
		originalAssets := gitread.NewModuleSource(ctx, repo, "", restoreCommit)
		defer func() { resultErr = errors.Join(resultErr, originalAssets.Close()) }()
		changed, err := changedEmbeddedDesignPaths(ctx, original, originalAssets, snapshot.files, embedded, entryDir)
		if err != nil {
			return nil, err
		}
		if len(changed) > 0 {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("the evaluated draft differs from the restored design at %s; apply the prepared source as supplied", changed[0]))
		}
	}
	compiled := maps.Clone(snapshot.files)
	maps.DeleteFunc(compiled, func(path, _ string) bool { return strings.HasSuffix(path, ".md") })
	module := designeval.ModuleSnapshot{Files: compiled}
	module.Embedded = embedded
	generate := c.evaluator.Generate
	if snapshot.madeFrom != nil && snapshot.madeFrom.projectCommit() != "" {
		wsDir, _, _ := c.currentWorkspaceTarget()
		repo, prefix, _, err := currentProjectCommit(ctx, wsDir)
		if err != nil {
			return nil, err
		}
		commit := snapshot.madeFrom.projectCommit()
		source := gitread.NewModuleSource(ctx, repo, prefix, commit)
		defer func() { resultErr = errors.Join(resultErr, source.Close()) }()
		module.Source = source
	}
	if locations := snapshot.systemEval.ServiceLocations; locations != nil {
		generate = func(ctx context.Context, module designeval.ModuleSnapshot) (map[string][]byte, error) {
			return c.evaluator.GenerateLocatedProject(ctx, module, snapshot.entryDir, locations)
		}
	}
	if _, err := generate(ctx, module); err != nil {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf("the revised design did not generate: %w", err))
	}
	before, err := c.cards.readAuthoredDesign(ctx, prior.designCommit)
	if err != nil {
		return nil, err
	}
	after, _ := splitAuthoredAndManifests(snapshot.files, snapshot.entryDir)
	changes := computeStudioChanges(prior.systemEval, snapshot.systemEval,
		studioDesignDocsFromAuthored(before, prior.systemEval), studioDesignDocsFromAuthored(after, snapshot.systemEval))
	applied := genhighbay.DesignUpdateStateBranchApplied{Changes: nonNilSlice(changes)}
	if edit, ok := applying.Item.Input.AsDocumentEdit(); ok {
		var overlaps designOverlaps
		merged, err := c.prepareDesignDocument(ctx, record, applying, edit, before, &overlaps)
		if err != nil {
			return nil, err
		}
		review, unavailable := overlaps.review(prior.card.RequestRevision)
		if unavailable != nil || !reflect.DeepEqual(review, applying.ApprovedOverlap) {
			return nil, genhighbay.MakeConflict(errors.New("the assigned edit now overlaps the proposal; reopen the Design update"))
		}
		if saved, exists := after[edit.Path]; merged && exists {
			prepared := strings.ReplaceAll(before[edit.Path], "\r\n", "\n")
			applied.Reworded = prepared != saved
			if !applied.Reworded {
				applied.Changes = slices.DeleteFunc(applied.Changes, func(change *genhighbay.StudioChange) bool {
					return change.Kind == "doc" && change.Key == edit.Path
				})
			}
		}
	}
	return &checkedDesignUpdate{Assignment: applying, Result: applied}, nil
}

// questionAnswerResponseCurrent checks whether the exact earlier answer still
// needs this response. A newer answer or proposal can resolve it independently.
func (record storedChangeCard) questionAnswerResponseCurrent(input *genhighbay.DesignUpdateEditBranchResolveQuestionAnswer) bool {
	review := record.earlierQuestionReview(input.Previous.QuestionID)
	if review == nil || !reflect.DeepEqual(review.Previous, input.Previous) {
		return false
	}
	switch input.Response.Kind() {
	case genhighbay.QuestionAnswerResponseKindRemove:
		return review.Change == "removed"
	case genhighbay.QuestionAnswerResponseKindChoose:
		return review.Change != "removed"
	default:
		return true
	}
}

// checkQuestionAnswerResponse verifies the revised Change Card implements
// the person's accepted response. A restored question keeps its saved ID.
func (record storedChangeCard) checkQuestionAnswerResponse(
	applying savedDesignUpdate, revised *genhighbay.ChangeCard,
) (*checkedDesignUpdate, error) {
	choice, _ := applying.Item.Input.AsResolveQuestionAnswer()
	previous := choice.Previous
	current := questionByID(revised.Ambiguities, previous.QuestionID)
	switch choice.Response.Kind() {
	case genhighbay.QuestionAnswerResponseKindRemove:
		if current != nil || carriedQuestion(revised.QuestionCarries, previous.QuestionID) != nil {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("remove question %q before recording this update", previous.QuestionID))
		}
	case genhighbay.QuestionAnswerResponseKindKeep:
		if carry := carriedQuestion(revised.QuestionCarries, previous.QuestionID); carry != nil {
			if !reflect.DeepEqual(carry.Previous, previous) {
				return nil, genhighbay.MakeConflict(errors.New("the Story does not carry the exact earlier answer"))
			}
			break
		}
		if current == nil {
			current = record.questionBeforeReview(previous)
			if current == nil {
				return nil, genhighbay.MakeConflict(errors.New("the earlier question is unavailable; reopen the current proposal"))
			}
			revised.Ambiguities = append(revised.Ambiguities, current)
		}
		if !acceptsAnswer(current, previous.Answer) {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("restore the earlier answer for question %q before recording this update", previous.QuestionID))
		}
	case genhighbay.QuestionAnswerResponseKindChoose:
		newChoice, _ := choice.Response.AsChoose()
		if carry := carriedQuestion(revised.QuestionCarries, previous.QuestionID); carry != nil {
			// The chosen answer reaches the Story through this carry, whose
			// option was verified against the refreshed evaluation when the
			// carries were built. The carry must still attribute the exact
			// earlier answer the person reviewed, and its option must be
			// labelled with the exact answer the person chose.
			if !reflect.DeepEqual(carry.Previous, previous) {
				return nil, genhighbay.MakeConflict(errors.New("the Story does not carry the exact earlier answer being replaced"))
			}
			if carry.Option != newChoice.Answer {
				return nil, genhighbay.MakeUnprocessable(fmt.Errorf("carry question %q with the Decision option labelled %q, the answer the person chose", previous.QuestionID, newChoice.Answer))
			}
			break
		}
		if current == nil || !acceptsAnswer(current, newChoice.Answer) {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("implement the accepted answer for question %q before recording this update", previous.QuestionID))
		}
	}
	return &checkedDesignUpdate{
		Assignment: applying, Result: genhighbay.DesignUpdateStateBranchApplied{Changes: []*genhighbay.StudioChange{}},
	}, nil
}

// questionBeforeReview reads the saved options needed to restore a choice
// from either the revision in force or an answered draft.
func (record storedChangeCard) questionBeforeReview(previous *genhighbay.RecordedQuestionAnswer) *genhighbay.AmbiguityQuestion {
	if record.card.RequestRevision == previous.Source.RequestRevision {
		return questionByID(record.card.Ambiguities, previous.QuestionID)
	}
	if record.answers != nil {
		for _, removed := range record.answers.earlier {
			if removed.Source == *previous.Source && removed.Question.ID == previous.QuestionID {
				return removed.Question
			}
		}
	}
	return nil
}

// designUpdateView reports the change's saved queue and the two current counts.
func (record storedChangeCard) designUpdateView() *genhighbay.DesignUpdates {
	result := &genhighbay.DesignUpdates{Items: make([]*genhighbay.DesignUpdate, 0, len(record.designUpdates))}
	revision := record.latest().card.RequestRevision
	for _, update := range record.designUpdates {
		item := update.Item
		item.Status = update.overlapStatusFor(revision)
		result.Items = append(result.Items, &item)
		switch item.Status.Kind() {
		case genhighbay.DesignUpdateStateKindPending, genhighbay.DesignUpdateStateKindApplying:
			result.PendingCount++
		case genhighbay.DesignUpdateStateKindNeedsAttention:
			result.AttentionCount++
		}
	}
	return result
}

// sameDesignUpdateSubmission compares what the person sent before Highbay
// recorded any subject names from the exact saved proposal.
func sameDesignUpdateSubmission(incoming, saved genhighbay.DesignUpdateEdit) bool {
	request, requested := incoming.AsChangeRequest()
	original, wasRequest := saved.AsChangeRequest()
	if requested && wasRequest {
		return request.Text == original.Text && reflect.DeepEqual(request.Subject, original.Subject)
	}
	return reflect.DeepEqual(incoming, saved)
}

// withdrawableDesignRequest identifies owner requests that can be withdrawn
// while the Architect is evaluating their private assignment.
func withdrawableDesignRequest(input genhighbay.DesignUpdateEdit) bool {
	return input.Kind() == genhighbay.DesignUpdateEditKindChangeRequest ||
		input.Kind() == genhighbay.DesignUpdateEditKindProjectRefresh
}

// validDesignDocumentPath restricts edits to authored Markdown in the design.
func validDesignDocumentPath(path string) bool {
	return fs.ValidPath(path) && strings.HasSuffix(path, ".md") && validProvenancePath(path)
}

// generatedBlocksMatch reports whether both Markdown texts have valid
// Highbay generated markers with identical raw block contents in order.
func generatedBlocksMatch(a, b string) bool {
	blocksA, errA := designversion.GeneratedBlockRaws(a)
	blocksB, errB := designversion.GeneratedBlockRaws(b)
	return errA == nil && errB == nil && slices.Equal(blocksA, blocksB)
}
