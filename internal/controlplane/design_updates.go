// This file accepts the change owner's design edits and records their outcomes.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designversion"
)

// savedDesignUpdate holds one accepted input and its current outcome. The
// retry key and the proposal before application belong to the server.
type savedDesignUpdate struct {
	// Item is the accepted input and its latest visible state.
	Item genhighbay.DesignUpdate `json:"item"`
	// RetryKey identifies repeated submissions of the same input.
	RetryKey string `json:"retry_key"`
	// AppliedFrom identifies the proposal before this update changed it.
	AppliedFrom string `json:"applied_from,omitempty"`
	// ResolveAgainst records the proposal the user saw when choosing their edit.
	ResolveAgainst string `json:"resolve_against,omitempty"`
	// Notified says the Architect received a pointer to this pending item.
	Notified bool `json:"notified,omitempty"`
	// QuestionAnswer records a choice that resolved the Architect's question.
	QuestionAnswer *savedDesignAnswer `json:"question_answer,omitempty"`
}

// savedDesignAnswer binds a reply to the decision definitions the person read.
type savedDesignAnswer struct {
	// Choice is the person's selected option or exact words.
	Choice genhighbay.DesignUpdateEditBranchAnswer `json:"choice"`
	// Revision identifies the evaluated decisions the person saw.
	Revision string `json:"revision"`
}

// checkedDesignUpdate ties a publishable result to the assignment used when
// checking it, so an answer received during those checks requires a retry.
type checkedDesignUpdate struct {
	// Assignment is the state used to prepare the result.
	Assignment savedDesignUpdate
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

// CancelDesignUpdate cancels the owner's named update while it is pending.
// Repeating a cancellation on that same item returns its saved result.
func (c *ControlPlane) CancelDesignUpdate(
	ctx context.Context, p *genhighbay.CancelDesignUpdatePayload,
) (*genhighbay.DesignUpdate, error) {
	return c.transitionDesignUpdate(ctx, p.ChangeID, p.UpdateID, func(update *savedDesignUpdate, _ storedRevision) error {
		switch update.Item.Status.Kind() {
		case genhighbay.DesignUpdateStateKindPending:
			update.Item.Status = genhighbay.NewDesignUpdateStateCancelled(&genhighbay.DesignUpdateCancelled{})
		case genhighbay.DesignUpdateStateKindNeedsAttention:
			waiting, _ := update.Item.Status.AsNeedsAttention()
			if waiting.Attention.Kind() == genhighbay.DesignUpdateObstacleKindConflict {
				return genhighbay.MakeConflict(errors.New("resolve the overlapping edit to finish this Design update"))
			}
			update.Item.Status = genhighbay.NewDesignUpdateStateCancelled(&genhighbay.DesignUpdateCancelled{})
		case genhighbay.DesignUpdateStateKindCancelled:
		default:
			return genhighbay.MakeConflict(errors.New("only a Design update waiting to proceed can be cancelled"))
		}
		return nil
	})
}

// ResolveDesignUpdate records the owner's choice on an overlapping edit.
// Other reasons that require input have their own question or repair path.
func (c *ControlPlane) ResolveDesignUpdate(
	ctx context.Context, p *genhighbay.ResolveDesignUpdatePayload,
) (*genhighbay.DesignUpdate, error) {
	return c.transitionDesignUpdate(ctx, p.ChangeID, p.UpdateID, func(update *savedDesignUpdate, revision storedRevision) error {
		attention, ok := update.Item.Status.AsNeedsAttention()
		if !ok || attention.Attention.Kind() != genhighbay.DesignUpdateObstacleKindConflict {
			return genhighbay.MakeConflict(errors.New("this Design update has no overlapping edit to resolve"))
		}
		if update.ResolveAgainst != revision.card.RequestRevision {
			return genhighbay.MakeConflict(errors.New("the proposal changed since this conflict was prepared; reopen the Design update"))
		}
		switch p.Resolution {
		case "use_user_edit":
			update.Item.Status = genhighbay.NewDesignUpdateStatePending(&genhighbay.DesignUpdatePending{})
			update.Notified = false
		case "keep_architect_version":
			update.Item.Status = genhighbay.NewDesignUpdateStateNotApplied(&genhighbay.DesignUpdateNotApplied{})
			update.ResolveAgainst = ""
		default:
			return genhighbay.MakeUnprocessable(errors.New("choose use_user_edit or keep_architect_version"))
		}
		return nil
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
	c.signalDesignUpdate()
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
		if item.Source != saved.Source || !reflect.DeepEqual(item.Input, saved.Input) ||
			item.Base != nil && !reflect.DeepEqual(item.Base, saved.Base) {
			return nil, false, genhighbay.MakeConflict(errors.New("idempotency_key already identifies a different Design update"))
		}
		return &saved, false, nil
	}
	latest := record.latest()
	if latest.designCommit == "" {
		return nil, false, genhighbay.MakeConflict(errors.New("the change has no evaluated design to update"))
	}
	switch item.Input.Kind() {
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
		item.Base = designRevisionBase(latest.card.RequestRevision)
	}
	item.UpdateID = newOperationID()
	item.AcceptedAt = time.Now().UTC().Format(time.RFC3339Nano)
	item.Status = genhighbay.NewDesignUpdateStatePending(&genhighbay.DesignUpdatePending{})
	record.designUpdates = append(record.designUpdates, savedDesignUpdate{Item: item, RetryKey: retryKey})
	return &item, true, nil
}

// transitionDesignUpdate saves the owner's state transition on a named row.
func (c *ControlPlane) transitionDesignUpdate(
	ctx context.Context, changeID, updateID string, change func(*savedDesignUpdate, storedRevision) error,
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
	if err := change(update, record.latest()); err != nil {
		return nil, err
	}
	if err := c.cards.save(record); err != nil {
		return nil, err
	}
	if wasApplying && update.Item.Status.Kind() != genhighbay.DesignUpdateStateKindApplying {
		c.retireDesignUpdateInputs(ctx, changeID, update)
	}
	c.signalDesignUpdate()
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

// acceptDecisionUpdate queues a choice once, or resumes the edit whose
// question it answers. A new choice replaces an older pending choice for
// the same decision before the Architect takes it.
func (c *ControlPlane) acceptDecisionUpdate(
	ctx context.Context, record *storedChangeCard, choice *genhighbay.DesignUpdateEditBranchAnswer, needsUpdate bool,
) (bool, error) {
	revision := record.latest().card.RequestRevision
	if first := record.firstUnfinishedDesignUpdate(); first != nil {
		if waiting, ok := first.Item.Status.AsNeedsAttention(); ok {
			if question, ok := waiting.Attention.AsOpenedQuestion(); ok && question.QuestionID == choice.DecisionKey {
				first.QuestionAnswer = &savedDesignAnswer{Choice: *choice, Revision: revision}
				first.Item.Status = genhighbay.NewDesignUpdateStatePending(&genhighbay.DesignUpdatePending{})
				first.Notified = false
				return true, nil
			}
		}
		if answer := first.QuestionAnswer; answer != nil && answer.Revision == revision && answer.Choice == *choice {
			return false, nil
		}
		if answer, ok := first.Item.Input.AsAnswer(); ok && *answer == *choice &&
			first.Item.Status.Kind() == genhighbay.DesignUpdateStateKindApplying &&
			reflect.DeepEqual(first.Item.Base, designRevisionBase(revision)) {
			return false, nil
		}
	}
	base := designRevisionBase(revision)
	cancelled := false
	for i := range record.designUpdates {
		prior := &record.designUpdates[i]
		if prior.Item.Status.Kind() != genhighbay.DesignUpdateStateKindPending {
			continue
		}
		answer, ok := prior.Item.Input.AsAnswer()
		if !ok || answer.DecisionKey != choice.DecisionKey {
			continue
		}
		if needsUpdate && *answer == *choice && reflect.DeepEqual(prior.Item.Base, base) {
			return cancelled, nil
		}
		prior.Item.Status = genhighbay.NewDesignUpdateStateCancelled(&genhighbay.DesignUpdateCancelled{})
		cancelled = true
	}
	if !needsUpdate {
		return cancelled, nil
	}
	_, added, err := c.addDesignUpdate(ctx, record, "answer-"+newOperationID(), genhighbay.DesignUpdate{
		Source: "answer", Base: base, Input: genhighbay.NewDesignUpdateEditAnswer(choice),
	})
	return added, err
}

// designAnswerState reopens the decision the person saw, so applying a queued
// answer cannot authorize an option whose commitment later changed.
func (record storedChangeCard) designAnswerState(
	accepted savedDesignAnswer,
) (*genhighbay.DecisionAnswerState, *pendingDecisionOptionCheck, error) {
	revision := record.latest()
	if revision.card.RequestRevision != accepted.Revision {
		revision = record.revisionInForce()
	}
	if revision.card.RequestRevision != accepted.Revision {
		archived, ok := record.designHistory[accepted.Revision]
		if !ok {
			return nil, nil, errors.New("the saved decision revision is missing")
		}
		revision = storedRevision{
			card: &genhighbay.ChangeCard{RequestRevision: accepted.Revision}, systemEval: archived.Revision.SystemEval,
			decisionAnswers: archived.Revision.DecisionAnswers,
		}
	}
	if revision.systemEval == nil {
		return nil, nil, errors.New("the saved decision revision has no evaluated decisions")
	}
	decision := findDecision(revision.systemEval.Decisions, accepted.Choice.DecisionKey)
	if decision == nil {
		return nil, nil, errors.New("the decision is missing from its saved revision")
	}
	var answer genhighbay.DecisionChoice
	switch accepted.Choice.Selection {
	case "selected_option":
		answer = genhighbay.NewDecisionChoiceSelectedOption(genhighbay.DecisionChoiceBranchSelectedOption(accepted.Choice.Answer))
	case "custom_answer":
		answer = genhighbay.NewDecisionChoiceCustomAnswer(genhighbay.DecisionChoiceBranchCustomAnswer(accepted.Choice.Answer))
	default:
		return nil, nil, errors.New("the saved decision selection is invalid")
	}
	return prepareDecisionAnswer(revision, decision, answer)
}

// answersForUpdate returns the accepted choice and any later answer to the
// Architect's question in their order of acceptance.
func answersForUpdate(update savedDesignUpdate) []savedDesignAnswer {
	var answers []savedDesignAnswer
	if choice, ok := update.Item.Input.AsAnswer(); ok {
		base, _ := update.Item.Base.From.AsRevision()
		answers = append(answers, savedDesignAnswer{Choice: *choice, Revision: base.RequestRevision})
	}
	if update.QuestionAnswer != nil {
		answers = append(answers, *update.QuestionAnswer)
	}
	return answers
}

// sameDesignUpdatePreparation distinguishes two preparations of an update
// on the same revision when the person resolved its conflict or question.
func sameDesignUpdatePreparation(before, after *savedDesignUpdate) bool {
	if before.ResolveAgainst != after.ResolveAgainst {
		return false
	}
	a, b := before.QuestionAnswer, after.QuestionAnswer
	return a == b || (a != nil && b != nil && *a == *b)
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
		for _, accepted := range answersForUpdate(update) {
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
	if p.StoryRefreshOpID == nil {
		return nil, genhighbay.MakeUnprocessable(errors.New("run refresh_story against the update's completed draft before proposing the result"))
	}
	return first, nil
}

// checkDesignUpdateResult checks that the refreshed result generates and
// calculates the changes the person will see after publication.
func (c *ControlPlane) checkDesignUpdateResult(
	ctx context.Context, record storedChangeCard, prior storedRevision, applying savedDesignUpdate, snapshot refreshedSnapshot,
) (*checkedDesignUpdate, error) {
	if snapshot.systemEval == nil {
		return nil, genhighbay.MakeUnprocessable(errors.New("the Design update needs a succeeded evaluation of its system design"))
	}
	if restore, ok := applying.Item.Input.AsRestore(); ok {
		original, err := c.cards.readDesignCommit(ctx, record.designAtRevision(restore.TargetRevision))
		if err != nil {
			return nil, err
		}
		if !maps.Equal(original, snapshot.files) {
			return nil, genhighbay.MakeUnprocessable(errors.New("the evaluated draft differs from the restored design; apply the prepared source as supplied"))
		}
	}
	compiled := maps.Clone(snapshot.files)
	maps.DeleteFunc(compiled, func(path, _ string) bool { return strings.HasSuffix(path, ".md") })
	if _, err := c.evaluator.Generate(ctx, compiled); err != nil {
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

// validateSavedDesignUpdates checks the historical identity and typed inputs
// before callers use them to open a document or update.
func validateSavedDesignUpdates(file cardFile) error {
	for revision, archived := range file.DesignHistory {
		if archived.Revision == nil || archived.Revision.Card == nil ||
			archived.Revision.Card.ChangeID != file.Card.ChangeID || archived.Revision.Card.RequestRevision != revision ||
			!isDesignCommit(archived.Revision.DesignCommit) {
			return errors.New("a historical design does not identify its saved change and revision")
		}
	}
	for _, update := range file.DesignUpdates {
		if update.Item.UpdateID == "" || update.RetryKey == "" || update.Item.Base == nil ||
			update.Item.Base.From.Validate() != nil || update.Item.Input.Validate() != nil || update.Item.Status.Validate() != nil {
			return errors.New("a saved Design update has an invalid identity, input or state")
		}
		if update.Item.Input.Kind() == genhighbay.DesignUpdateEditKindAnswer && update.Item.Base.From.Kind() != genhighbay.DesignTextSourceKindRevision {
			return errors.New("a saved answer does not name the revision the person read")
		}
		if update.Item.Input.Kind() == genhighbay.DesignUpdateEditKindRestore && update.Item.Base.From.Kind() != genhighbay.DesignTextSourceKindRevision {
			return errors.New("a saved restore does not name the revision the person reviewed")
		}
		if answer := update.QuestionAnswer; answer != nil && answer.Revision == "" {
			return errors.New("a saved reply does not name the revision the person read")
		}
	}
	for copyID, copy := range file.EditableDocuments {
		if !opIDPattern.MatchString(copyID) || !validDesignDocumentPath(copy.Path) ||
			copy.Base == nil || copy.Base.From.Validate() != nil {
			return errors.New("an editable document has an invalid ID, path or base")
		}
	}
	return nil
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
