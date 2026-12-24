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
	// AppliedFrom identifies the revision the Architect took. It names
	// the earlier design for applied updates and the last claim for blocked updates.
	AppliedFrom string `json:"applied_from,omitempty"`
	// ResolveAgainst records the proposal the user saw when choosing their edit.
	ResolveAgainst string `json:"resolve_against,omitempty"`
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
	Refresh *designUpdateRefreshWitness
	// Result describes the evaluated revision once it is saved.
	Result genhighbay.DesignUpdateStateBranchApplied
}

// savedHistoricalDesign holds a revision no longer in the card's current slots.
type savedHistoricalDesign struct {
	// Revision holds the evaluation and the commit it read.
	Revision *proposedFile `json:"revision"`
	// Layouts holds the per-view adjustments for an earlier proposal.
	Layouts map[string]json.RawMessage `json:"layouts,omitempty"`
	// AgreedLayout is the complete arrangement the user agreed to, when captured.
	AgreedLayout json.RawMessage `json:"agreed_layout,omitempty"`
}

const (
	// designAnswerAbsent indicates that a Design update has no answer with the key.
	designAnswerAbsent = -1 - iota
	// designAnswerReply addresses the reply to the Architect's question.
	designAnswerReply
	// designAnswerCommitment addresses a response to an earlier Story commitment.
	designAnswerCommitment
	// designAnswerQuestion addresses a response to an earlier Change Card answer.
	designAnswerQuestion
)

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
		switch update.Item.Status.Kind() {
		case genhighbay.DesignUpdateStateKindPending:
			update.Item.Status = genhighbay.NewDesignUpdateStateCancelled(&genhighbay.DesignUpdateCancelled{})
		case genhighbay.DesignUpdateStateKindApplying:
			if update.Item.Input.Kind() != genhighbay.DesignUpdateEditKindChangeRequest {
				return false, genhighbay.MakeConflict(errors.New("only a Design update waiting to proceed can be cancelled"))
			}
			update.Item.Status = genhighbay.NewDesignUpdateStateCancelled(&genhighbay.DesignUpdateCancelled{})
		case genhighbay.DesignUpdateStateKindNeedsAttention:
			waiting, _ := update.Item.Status.AsNeedsAttention()
			if waiting.Attention.Kind() == genhighbay.DesignUpdateObstacleKindConflict {
				return false, genhighbay.MakeConflict(errors.New("resolve the overlapping edit to finish this Design update"))
			}
			update.Item.Status = genhighbay.NewDesignUpdateStateCancelled(&genhighbay.DesignUpdateCancelled{})
		case genhighbay.DesignUpdateStateKindCancelled:
		case genhighbay.DesignUpdateStateKindApplied:
			if update.Item.Input.Kind() == genhighbay.DesignUpdateEditKindChangeRequest {
				return false, genhighbay.MakeConflict(errors.New("the Architect already included this request in a saved proposal"))
			}
			return false, genhighbay.MakeConflict(errors.New("only a Design update waiting to proceed can be cancelled"))
		default:
			return false, genhighbay.MakeConflict(errors.New("only a Design update waiting to proceed can be cancelled"))
		}
		return true, nil
	})
}

// ResolveDesignUpdate records the owner's choice on an overlapping edit.
// Other reasons that require input have their own question or repair path.
func (c *ControlPlane) ResolveDesignUpdate(
	ctx context.Context, p *genhighbay.ResolveDesignUpdatePayload,
) (*genhighbay.DesignUpdate, error) {
	return c.transitionDesignUpdate(ctx, p.ChangeID, p.UpdateID, func(update *savedDesignUpdate, record storedChangeCard) (bool, error) {
		attention, ok := update.Item.Status.AsNeedsAttention()
		if !ok || attention.Attention.Kind() != genhighbay.DesignUpdateObstacleKindConflict {
			return false, genhighbay.MakeConflict(errors.New("this Design update has no overlapping edit to resolve"))
		}
		if update.ResolveAgainst != record.latest().card.RequestRevision {
			return false, genhighbay.MakeConflict(errors.New("the proposal changed since this conflict was prepared; reopen the Design update"))
		}
		switch p.Resolution {
		case "use_user_edit":
			update.returnToQueue()
		case "keep_architect_version":
			update.Item.Status = genhighbay.NewDesignUpdateStateNotApplied(&genhighbay.DesignUpdateNotApplied{})
			update.ResolveAgainst = ""
		default:
			return false, genhighbay.MakeUnprocessable(errors.New("choose use_user_edit or keep_architect_version"))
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
	if prior := slices.IndexFunc(record.designUpdates, func(u savedDesignUpdate) bool {
		return u.RetryKey == retryKey
	}); prior >= 0 {
		saved := record.designUpdates[prior].Item
		if item.Source != saved.Source || !sameDesignUpdateSubmission(item.Input, saved.Input) ||
			item.Base != nil && !reflect.DeepEqual(item.Base, saved.Base) {
			return nil, false, genhighbay.MakeConflict(errors.New("idempotency_key already identifies a different Design update"))
		}
		return &saved, false, nil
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
		case genhighbay.DesignUpdateEditKindResolveQuestionAnswer:
			return nil, false, genhighbay.MakeUnprocessable(errors.New("revise the Change Card to revisit this earlier answer"))
		case genhighbay.DesignUpdateEditKindResolveExampleReview:
			return nil, false, genhighbay.MakeUnprocessable(errors.New("revise the Change Card to revisit this earlier example"))
		case genhighbay.DesignUpdateEditKindResolvePreservedReview:
			return nil, false, genhighbay.MakeUnprocessable(errors.New("revise the Change Card to revisit this earlier preserved behavior"))
		}
		item.Base = designRevisionBase(latest.card.RequestRevision)
	}
	item.UpdateID = newOperationID()
	item.AcceptedAt = time.Now().UTC().Format(time.RFC3339Nano)
	item.Status = genhighbay.NewDesignUpdateStatePending(&genhighbay.DesignUpdatePending{})
	record.designUpdates = append(record.designUpdates, savedDesignUpdate{Item: item, RetryKey: retryKey})
	return &item, true, nil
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
	if wasApplying && update.Item.Status.Kind() != genhighbay.DesignUpdateStateKindApplying {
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
	saved := savedHistoricalDesign{
		Revision:     revisionFileOf(prior),
		AgreedLayout: json.RawMessage(prior.agreedLayoutJSON),
	}
	if len(saved.AgreedLayout) == 0 {
		saved.Layouts = cloneRawMessageMap(record.diagramLayouts)
	}
	record.designHistory[prior.card.RequestRevision] = saved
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

// ChangeDesignAnswer replaces the choice the owner read without moving its
// update. A different choice saved since then is returned to the owner. The
// Architect's claim and this write use the same lock.
func (c *ControlPlane) ChangeDesignAnswer(
	ctx context.Context, p *genhighbay.ChangeDesignAnswerPayload,
) (*genhighbay.DesignUpdate, error) {
	if p.Answer == nil || p.PreviousAnswer == nil {
		return nil, genhighbay.MakeUnprocessable(errors.New("the previous answer and its requested replacement are required"))
	}
	return c.transitionDesignUpdate(ctx, p.ChangeID, p.UpdateID, func(update *savedDesignUpdate, record storedChangeCard) (bool, error) {
		latest := record.latest()
		key := p.Answer.DecisionKey
		current, position := update.acceptedDecisionAnswer(key)
		if position == designAnswerAbsent {
			return false, genhighbay.MakeNotFound(errors.New("that update does not hold this answer"))
		}

		status := update.Item.Status.Kind()
		started := status == genhighbay.DesignUpdateStateKindApplying || status == genhighbay.DesignUpdateStateKindApplied
		switch status {
		case genhighbay.DesignUpdateStateKindApplying, genhighbay.DesignUpdateStateKindApplied:
		case genhighbay.DesignUpdateStateKindNeedsAttention:
			waiting, _ := update.Item.Status.AsNeedsAttention()
			if waiting.Attention.Kind() != genhighbay.DesignUpdateObstacleKindCannotApply {
				return false, genhighbay.MakeConflict(errors.New("resolve the requested question or document edit first"))
			}
		case genhighbay.DesignUpdateStateKindPending:
		default:
			return false, genhighbay.MakeConflict(errors.New("this Design update is no longer pending"))
		}
		if latest.card.RequestRevision != p.RequestRevision {
			if started {
				return false, genhighbay.MakeAnswerUpdateStarted(errors.New("the Architect already took these answers"))
			}
			return false, genhighbay.MakeConflict(errors.New("the proposal changed; review the current design before changing an answer"))
		}
		assessment, err := c.assessRevisionDecisions(record, latest)
		if err != nil {
			return false, err
		}
		answer, err := prepareDecisionSubmission(record, latest, assessment, p.Answer)
		if err != nil {
			return false, err
		}
		// An earlier choice has its own update, so replacing its response
		// cannot change another answer saved from the same proposal.
		input, _ := update.Item.Input.AsAnswer()
		singleEarlierChoice := assessment.standing[key].Kind() == genhighbay.DecisionStandingKindChangedCommitment &&
			position >= 0 && len(input.Choices) == 1 && update.Item.Reply == nil
		nextRemoval, resolvedRemoval := answer.edit.AsResolveRemoval()
		nextQuestion, resolvedQuestion := answer.edit.AsResolveQuestionAnswer()
		nextChoice, answered := answer.edit.AsAnswer()
		var replacement genhighbay.AcceptedDecisionAnswer
		switch {
		case resolvedRemoval && (position == designAnswerCommitment || singleEarlierChoice):
			replacement = acceptedCommitmentAction(p.RequestRevision, nextRemoval.Action)
		case resolvedQuestion && position == designAnswerQuestion:
			replacement = acceptedQuestionResponse(p.RequestRevision, nextQuestion.Response)
		case answered && position != designAnswerQuestion:
			replacement = acceptedOrdinaryAnswer(nextChoice.Choices[0])
		default:
			return false, genhighbay.MakeUnprocessable(errors.New("choose the response shown for this Decision"))
		}
		if replacement == current {
			return false, nil
		}
		if started {
			return false, genhighbay.MakeAnswerUpdateStarted(errors.New("the Architect already took these answers"))
		}
		if current != *p.PreviousAnswer {
			return false, answerChangeConflict(update.Item.UpdateID, key, current)
		}

		switch {
		case resolvedRemoval || resolvedQuestion || position == designAnswerCommitment:
			update.Item.Input = answer.edit
			update.Item.Base = designRevisionBase(p.RequestRevision)
		case position == designAnswerReply:
			update.Item.Reply = nextChoice.Choices[0]
		default:
			input.Choices[position] = nextChoice.Choices[0]
		}
		if status == genhighbay.DesignUpdateStateKindNeedsAttention {
			// Decline releases the old answer assignment. An Architect's own
			// report still names its assignment and can resume after one edit.
			if update.Item.Input.Kind() == genhighbay.DesignUpdateEditKindAnswer && update.AppliedFrom == "" {
				update.reviewAnswersOn(p.RequestRevision, "")
			} else {
				update.returnToQueue()
			}
		}
		return true, nil
	})
}

// answerChangeConflict lets the owner find and review the exact saved choice.
func answerChangeConflict(updateID, key string, current genhighbay.AcceptedDecisionAnswer) error {
	return &genhighbay.AnswerChangeConflict{
		Name: "answer_changed", Message: "Review the saved answer before replacing it.",
		UpdateID: updateID, DecisionKey: key, CurrentAnswer: &current,
	}
}

// acceptedOrdinaryAnswer preserves both the words and how the owner chose them.
func acceptedOrdinaryAnswer(answer *genhighbay.DesignAnswer) genhighbay.AcceptedDecisionAnswer {
	var choice genhighbay.AcceptedDecisionChoice
	if answer.Selection == "selected_option" {
		choice = genhighbay.NewAcceptedDecisionChoiceSelectedOption(
			genhighbay.AcceptedDecisionChoiceBranchSelectedOption(answer.Answer),
		)
	} else {
		choice = genhighbay.NewAcceptedDecisionChoiceCustomAnswer(
			genhighbay.AcceptedDecisionChoiceBranchCustomAnswer(answer.Answer),
		)
	}
	return genhighbay.AcceptedDecisionAnswer{SeenRevision: answer.SeenRevision, Choice: choice}
}

// acceptedCommitmentAction keeps the exact response to an earlier Story choice.
func acceptedCommitmentAction(revision, action string) genhighbay.AcceptedDecisionAnswer {
	return genhighbay.AcceptedDecisionAnswer{
		SeenRevision: revision,
		Choice: genhighbay.NewAcceptedDecisionChoiceCommitmentAction(
			genhighbay.AcceptedDecisionChoiceBranchCommitmentAction(action),
		),
	}
}

// acceptedQuestionResponse keeps the exact response to an earlier Card question.
func acceptedQuestionResponse(
	revision string, response genhighbay.QuestionAnswerResponse,
) genhighbay.AcceptedDecisionAnswer {
	if answer, ok := response.AsChoose(); ok {
		return genhighbay.AcceptedDecisionAnswer{
			SeenRevision: revision,
			Choice: genhighbay.NewAcceptedDecisionChoiceQuestionAnswer(
				genhighbay.AcceptedDecisionChoiceBranchQuestionAnswer(answer.Answer),
			),
		}
	}
	return genhighbay.AcceptedDecisionAnswer{
		SeenRevision: revision,
		Choice: genhighbay.NewAcceptedDecisionChoiceQuestionAction(
			genhighbay.AcceptedDecisionChoiceBranchQuestionAction(response.Kind()),
		),
	}
}

// acceptEarlierChoice saves one response to a changed or removed earlier
// choice. Repeating the exact response returns its existing queue entry.
func (c *ControlPlane) acceptEarlierChoice(
	ctx context.Context, record *storedChangeCard, revision string, input genhighbay.DesignUpdateEdit,
) (string, bool, error) {
	key := earlierChoiceKey(input)
	removal, resolvedRemoval := input.AsResolveRemoval()
	question, resolvedQuestion := input.AsResolveQuestionAnswer()
	if resolvedRemoval || resolvedQuestion {
		var replacement genhighbay.AcceptedDecisionAnswer
		if resolvedRemoval {
			replacement = acceptedCommitmentAction(revision, removal.Action)
		} else {
			replacement = acceptedQuestionResponse(revision, question.Response)
		}
		replay, followUp, err := record.checkDecisionAnswerSubmission(key, replacement)
		if err != nil || replay != "" {
			return replay, false, err
		}
		if resolvedQuestion && followUp {
			return "", false, genhighbay.MakeConflict(errors.New("this question already has a saved response; reopen it to change your answer"))
		}
	} else {
		replay, err := record.checkEarlierObligationSubmission(key, revision, input)
		if err != nil || replay != "" {
			return replay, false, err
		}
	}
	update, added, err := c.addDesignUpdate(ctx, record, "answer-"+newOperationID(), genhighbay.DesignUpdate{
		Source: "answer", Base: designRevisionBase(revision), Input: input,
	})
	if err != nil {
		return "", false, err
	}
	return update.UpdateID, added, nil
}

// checkEarlierObligationSubmission checks the saved response to an earlier
// example or preserved behavior. Those receipts record the response itself.
func (record storedChangeCard) checkEarlierObligationSubmission(
	key, revision string, input genhighbay.DesignUpdateEdit,
) (string, error) {
	for index := len(record.designUpdates) - 1; index >= 0; index-- {
		update := &record.designUpdates[index]
		prior := update.Item.Input
		if prior.Kind() != input.Kind() || earlierChoiceKey(prior) != key {
			continue
		}
		base, _ := update.Item.Base.From.AsRevision()
		switch update.Item.Status.Kind() {
		case genhighbay.DesignUpdateStateKindPending, genhighbay.DesignUpdateStateKindApplying,
			genhighbay.DesignUpdateStateKindNeedsAttention:
			if base.RequestRevision == revision && reflect.DeepEqual(prior, input) {
				return update.Item.UpdateID, nil
			}
			switch input.Kind() {
			case genhighbay.DesignUpdateEditKindResolveExampleReview:
				return "", genhighbay.MakeConflict(errors.New("this example already has a saved response; reopen it to change your answer"))
			case genhighbay.DesignUpdateEditKindResolvePreservedReview:
				return "", genhighbay.MakeConflict(errors.New("this preserved behavior already has a saved response; reopen it to change your answer"))
			}
		}
		break
	}
	return "", nil
}

// acceptDecisionUpdate returns the exact update that accepted a choice. New
// choices share the trailing pending answer update for the same revision.
// A changed earlier choice stays on its own update so the person can switch
// between a new choice and keeping the earlier one.
func (c *ControlPlane) acceptDecisionUpdate(
	ctx context.Context, record *storedChangeCard, choice *genhighbay.DesignAnswer,
	needsUpdate bool, assessment revisionDecisionAssessment,
) (string, bool, error) {
	revision := choice.SeenRevision
	if first := record.firstUnfinishedDesignUpdate(); first != nil {
		if waiting, ok := first.Item.Status.AsNeedsAttention(); ok {
			if question, ok := waiting.Attention.AsOpenedQuestion(); ok && question.QuestionID == choice.DecisionKey {
				first.Item.Reply = choice
				first.returnToQueue()
				return first.Item.UpdateID, true, nil
			}
		}
	}
	replay, followUp, err := record.checkDecisionAnswerSubmission(choice.DecisionKey, acceptedOrdinaryAnswer(choice))
	if err != nil || replay != "" {
		return replay, false, err
	}
	if !needsUpdate && !followUp {
		return "", false, nil
	}
	if count := len(record.designUpdates); count > 0 {
		last := &record.designUpdates[count-1]
		input, groupedAnswers := last.Item.Input.AsAnswer()
		base, fromRevision := last.Item.Base.From.AsRevision()
		if groupedAnswers && fromRevision && base.RequestRevision == revision &&
			last.Item.Status.Kind() == genhighbay.DesignUpdateStateKindPending &&
			canGroupDecisionAnswer(choice, input.Choices, assessment) {
			input.Choices = append(input.Choices, choice)
			return last.Item.UpdateID, true, nil
		}
	}
	update, added, err := c.addDesignUpdate(ctx, record, "answer-"+newOperationID(), genhighbay.DesignUpdate{
		Source: "answer", Base: designRevisionBase(revision),
		Input: genhighbay.NewDesignUpdateEditAnswer(&genhighbay.DesignUpdateEditBranchAnswer{
			Choices: []*genhighbay.DesignAnswer{choice},
		}),
	})
	if err != nil {
		return "", false, err
	}
	return update.UpdateID, added, nil
}

// canGroupDecisionAnswer keeps each changed earlier choice separately editable.
func canGroupDecisionAnswer(
	choice *genhighbay.DesignAnswer, queued []*genhighbay.DesignAnswer, assessment revisionDecisionAssessment,
) bool {
	if assessment.standing[choice.DecisionKey].Kind() == genhighbay.DecisionStandingKindChangedCommitment {
		return false
	}
	return !slices.ContainsFunc(queued, func(answer *genhighbay.DesignAnswer) bool {
		return assessment.standing[answer.DecisionKey].Kind() == genhighbay.DecisionStandingKindChangedCommitment
	})
}

// checkDecisionAnswerSubmission replays only the most recent active choice.
// If it still awaits the Architect or the owner's review after a decline, a
// different submission must go through the addressed answer receipt.
func (record storedChangeCard) checkDecisionAnswerSubmission(
	key string, replacement genhighbay.AcceptedDecisionAnswer,
) (replay string, followUp bool, err error) {
	previous, current := record.unfinishedDecisionAnswer(key)
	if previous == nil {
		return "", false, nil
	}
	if current == replacement {
		return previous.Item.UpdateID, false, nil
	}
	waiting, needsAttention := previous.Item.Status.AsNeedsAttention()
	if previous.Item.Status.Kind() == genhighbay.DesignUpdateStateKindPending ||
		(needsAttention && previous.AppliedFrom == "" && waiting.Attention.Kind() == genhighbay.DesignUpdateObstacleKindCannotApply) {
		return "", false, answerChangeConflict(previous.Item.UpdateID, key, current)
	}
	return "", true, nil
}

// unfinishedDecisionAnswer finds the most recent active choice for a
// Decision. A repeated submission returns its existing update.
func (record storedChangeCard) unfinishedDecisionAnswer(
	key string,
) (*savedDesignUpdate, genhighbay.AcceptedDecisionAnswer) {
	for i := len(record.designUpdates) - 1; i >= 0; i-- {
		update := &record.designUpdates[i]
		switch update.Item.Status.Kind() {
		case genhighbay.DesignUpdateStateKindPending, genhighbay.DesignUpdateStateKindApplying, genhighbay.DesignUpdateStateKindNeedsAttention:
		default:
			continue
		}
		if answer, position := update.acceptedDecisionAnswer(key); position != designAnswerAbsent {
			return update, answer
		}
	}
	return nil, genhighbay.AcceptedDecisionAnswer{}
}

// acceptedDecisionAnswer reads the exact choice shown on the receipt. Its
// position identifies a choice in the ordered group or a single named slot.
func (u savedDesignUpdate) acceptedDecisionAnswer(key string) (genhighbay.AcceptedDecisionAnswer, int) {
	if reply := u.Item.Reply; reply != nil && reply.DecisionKey == key {
		return acceptedOrdinaryAnswer(reply), designAnswerReply
	}
	if input, ok := u.Item.Input.AsAnswer(); ok {
		position := slices.IndexFunc(input.Choices, func(choice *genhighbay.DesignAnswer) bool {
			return choice.DecisionKey == key
		})
		if position >= 0 {
			return acceptedOrdinaryAnswer(input.Choices[position]), position
		}
	}
	if removal, ok := u.Item.Input.AsResolveRemoval(); ok && removal.DecisionKey == key {
		base, _ := u.Item.Base.From.AsRevision()
		return acceptedCommitmentAction(base.RequestRevision, removal.Action), designAnswerCommitment
	}
	if question, ok := u.Item.Input.AsResolveQuestionAnswer(); ok && question.Previous.QuestionID == key {
		base, _ := u.Item.Base.From.AsRevision()
		return acceptedQuestionResponse(base.RequestRevision, question.Response), designAnswerQuestion
	}
	return genhighbay.AcceptedDecisionAnswer{}, designAnswerAbsent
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
	return before.ResolveAgainst == after.ResolveAgainst &&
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
	if p.StoryRefreshOpID == nil && designUpdateNeedsStoryRefresh(record, *first) {
		if first.Item.Input.Kind() == genhighbay.DesignUpdateEditKindChangeRequest {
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
		original, err := c.cards.readDesignCommit(ctx, restoreCommit)
		if err != nil {
			return nil, err
		}
		if !maps.Equal(original, snapshot.files) {
			return nil, genhighbay.MakeUnprocessable(errors.New("the evaluated draft differs from the restored design; apply the prepared source as supplied"))
		}
		originalAssets := gitread.NewModuleSource(ctx, repo, "", restoreCommit)
		defer func() { resultErr = errors.Join(resultErr, originalAssets.Close()) }()
		changed, err := changedEmbeddedDesignPaths(ctx, original, originalAssets, snapshot.files, embedded)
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
			return c.evaluator.GenerateLocatedProject(ctx, module, locations)
		}
	}
	if _, err := generate(ctx, module); err != nil {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf("the revised design did not generate: %w", err))
	}
	before, err := c.cards.readAuthoredDesign(ctx, prior.designCommit)
	if err != nil {
		return nil, err
	}
	after, _ := splitAuthoredAndManifests(snapshot.files)
	changes := computeStudioChanges(prior.systemEval, snapshot.systemEval,
		studioDesignDocsFromAuthored(before, prior.systemEval), studioDesignDocsFromAuthored(after, snapshot.systemEval))
	applied := genhighbay.DesignUpdateStateBranchApplied{Changes: nonNilSlice(changes)}
	if edit, ok := applying.Item.Input.AsDocumentEdit(); ok {
		merged, conflict, err := c.prepareDesignDocument(ctx, record, applying, edit, before, prior.card.RequestRevision)
		if err != nil {
			return nil, err
		}
		if conflict != nil {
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
	for _, update := range record.designUpdates {
		result.Items = append(result.Items, &update.Item)
		switch update.Item.Status.Kind() {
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
