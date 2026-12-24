// This file derives what a proposed revision changes about the acceptance
// examples and preserved behaviors the revision in force already agreed,
// records the person's keep-or-accept responses to those changes, and gates
// Agreement on every unresolved earlier agreement (answers, examples, and
// preserved behaviors alike). Nothing here is stored: each review is derived
// from the agreed card and the proposed card on every read, and a response
// counts only while the exact agreed and proposed texts it accepted are
// unchanged.
package controlplane

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// earlierExampleReviews shows what the current proposal drops or edits from
// the agreed acceptance examples. An example the person chose to keep, or
// whose drop or edit the person already accepted for the exact agreed and
// proposed texts, is not shown again. Studio proposals report none: their
// flow examples are reviewed with the Stories, not as card examples.
func (record storedChangeCard) earlierExampleReviews() []*genhighbay.EarlierExampleReview {
	result := []*genhighbay.EarlierExampleReview{}
	if record.proposed == nil || record.proposed.evaluation.hasEvaluation(record.proposed.systemEval) {
		return result
	}
	agreed := record.card
	for _, previous := range agreed.Examples {
		if record.keptAgreedExample(previous) {
			continue
		}
		review := &genhighbay.EarlierExampleReview{
			Previous: recordedExample(agreed, previous),
			Change:   "removed",
		}
		if current := exampleByID(record.proposed.card.Examples, previous.ID); current != nil {
			if sameExample(previous, current) {
				continue
			}
			review.Change = "edited"
			review.Current = current
		}
		if record.acceptedExampleChange(review) {
			continue
		}
		result = append(result, review)
	}
	return result
}

// earlierPreservedReviews shows each preserved behavior the agreed revision
// carries that the current proposal no longer lists, once per dropped text,
// beside the behaviors the proposal adds so a rewording reads as a
// rewording. A behavior the person chose to keep, or whose removal the
// person already accepted for that exact text and revision, is not shown
// again.
func (record storedChangeCard) earlierPreservedReviews() []*genhighbay.EarlierPreservedReview {
	result := []*genhighbay.EarlierPreservedReview{}
	if record.proposed == nil {
		return result
	}
	agreed := record.card
	added := []string{}
	for _, text := range record.proposed.card.PreservedBehaviors {
		if !slices.Contains(agreed.PreservedBehaviors, text) {
			added = append(added, text)
		}
	}
	seen := make(map[string]bool, len(agreed.PreservedBehaviors))
	for _, text := range agreed.PreservedBehaviors {
		if seen[text] || slices.Contains(record.proposed.card.PreservedBehaviors, text) {
			continue
		}
		seen[text] = true
		if record.keptPreservedText(text) || record.acceptedPreservedRemoval(text, agreed.RequestRevision) {
			continue
		}
		result = append(result, &genhighbay.EarlierPreservedReview{
			Previous: &genhighbay.RecordedPreservedBehavior{
				Source: &genhighbay.ChangeRevision{
					ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision,
				},
				Summary: agreed.Summary, Text: text,
			},
			Current: added,
		})
	}
	return result
}

// agreedObligationCount is the number of earlier agreements (answers,
// acceptance examples, and preserved behaviors) the current proposal changes
// that still need the person's decision. Confirmation, the Studio
// agreement readiness, and the workspace overview all read this one count
// so they never disagree about whether Agreement may proceed.
func (record storedChangeCard) agreedObligationCount() int {
	return len(record.earlierAnswerReviews()) + len(record.earlierExampleReviews()) +
		len(record.earlierPreservedReviews())
}

// agreedObligationBlocker refuses Agreement while any earlier agreement the
// proposal changes is still unresolved, naming how many and where the
// person answers them. A proposal that carries every earlier agreement
// forward unchanged never blocks.
func (record storedChangeCard) agreedObligationBlocker() *genhighbay.StudioAgreementBlocker {
	answers := record.earlierAnswerReviews()
	examples := record.earlierExampleReviews()
	preserved := record.earlierPreservedReviews()
	count := len(answers) + len(examples) + len(preserved)
	if count == 0 {
		return nil
	}
	noun := "agreements"
	if count == 1 {
		noun = "agreement"
	}
	blocker := &genhighbay.StudioAgreementBlocker{
		Kind: "decision",
		Message: fmt.Sprintf(
			"%d earlier %s this proposal changes still need your decision in Needs you before Agreement",
			count, noun),
	}
	switch {
	case len(answers) > 0:
		blocker.TargetKey = &answers[0].Previous.QuestionID
	case len(examples) > 0:
		blocker.TargetKey = &examples[0].Previous.ExampleID
	default:
		blocker.TargetKey = &preserved[0].Previous.Text
	}
	return blocker
}

// earlierExampleReview finds the active review of an agreed example by its ID.
func (record storedChangeCard) earlierExampleReview(id string) *genhighbay.EarlierExampleReview {
	for _, review := range record.earlierExampleReviews() {
		if review.Previous.ExampleID == id {
			return review
		}
	}
	return nil
}

// earlierPreservedReview finds the active review of an agreed preserved
// behavior by its exact text.
func (record storedChangeCard) earlierPreservedReview(text string) *genhighbay.EarlierPreservedReview {
	for _, review := range record.earlierPreservedReviews() {
		if review.Previous.Text == text {
			return review
		}
	}
	return nil
}

// prepareEarlierObligationAnswer routes an example or preserved-behavior
// response to its review. The second result is false for every other answer
// kind, which the caller resolves as before.
func prepareEarlierObligationAnswer(
	record storedChangeCard, submission *genhighbay.DecisionSubmission,
) (preparedDecisionSubmission, bool, error) {
	switch submission.Answer.Kind() {
	case genhighbay.DecisionChoiceKindResolveExample:
		if review := record.earlierExampleReview(submission.DecisionKey); review != nil {
			prepared, err := prepareExampleReviewAnswer(review, submission.Answer)
			return prepared, true, err
		}
		return preparedDecisionSubmission{}, true, genhighbay.MakeNotFound(errors.New("the proposal has no earlier example to resolve for this Decision key"))
	case genhighbay.DecisionChoiceKindResolvePreserved:
		if review := record.earlierPreservedReview(submission.DecisionKey); review != nil {
			prepared, err := preparePreservedReviewAnswer(review, submission.Answer)
			return prepared, true, err
		}
		return preparedDecisionSubmission{}, true, genhighbay.MakeNotFound(errors.New("the proposal has no earlier preserved behavior to resolve for this Decision key"))
	default:
		return preparedDecisionSubmission{}, false, nil
	}
}

// prepareExampleReviewAnswer binds a response to the exact agreed example
// and accepts only keep or accept for the review the person opened.
func prepareExampleReviewAnswer(
	review *genhighbay.EarlierExampleReview, answer genhighbay.DecisionChoice,
) (preparedDecisionSubmission, error) {
	choice, ok := answer.AsResolveExample()
	if !ok {
		return preparedDecisionSubmission{}, genhighbay.MakeUnprocessable(errors.New("choose keep or accept for this example"))
	}
	var response genhighbay.ExampleReviewResponse
	switch choice.Action {
	case "keep":
		response = genhighbay.NewExampleReviewResponseKeep(&genhighbay.RetainExample{})
	case "accept":
		response = genhighbay.NewExampleReviewResponseAccept(&genhighbay.AcceptExampleChange{})
	default:
		return preparedDecisionSubmission{}, genhighbay.MakeUnprocessable(errors.New("choose keep or accept for this example"))
	}
	edit := genhighbay.NewDesignUpdateEditResolveExampleReview(
		&genhighbay.DesignUpdateEditBranchResolveExampleReview{
			Previous: review.Previous, Current: review.Current, Response: response,
		})
	if err := edit.Validate(); err != nil {
		return preparedDecisionSubmission{}, genhighbay.MakeUnprocessable(errors.New("choose a response shown for this example"))
	}
	return preparedDecisionSubmission{edit: edit}, nil
}

// preparePreservedReviewAnswer binds a response to the exact agreed
// preserved behavior and accepts only keep or accept for the review the
// person opened.
func preparePreservedReviewAnswer(
	review *genhighbay.EarlierPreservedReview, answer genhighbay.DecisionChoice,
) (preparedDecisionSubmission, error) {
	choice, ok := answer.AsResolvePreserved()
	if !ok {
		return preparedDecisionSubmission{}, genhighbay.MakeUnprocessable(errors.New("choose keep or accept for this preserved behavior"))
	}
	var response genhighbay.PreservedReviewResponse
	switch choice.Action {
	case "keep":
		response = genhighbay.NewPreservedReviewResponseKeep(&genhighbay.RetainPreservedBehavior{})
	case "accept":
		response = genhighbay.NewPreservedReviewResponseAccept(&genhighbay.AcceptPreservedChange{})
	default:
		return preparedDecisionSubmission{}, genhighbay.MakeUnprocessable(errors.New("choose keep or accept for this preserved behavior"))
	}
	edit := genhighbay.NewDesignUpdateEditResolvePreservedReview(
		&genhighbay.DesignUpdateEditBranchResolvePreservedReview{
			Previous: review.Previous, Response: response,
		})
	if err := edit.Validate(); err != nil {
		return preparedDecisionSubmission{}, genhighbay.MakeUnprocessable(errors.New("choose a response shown for this preserved behavior"))
	}
	return preparedDecisionSubmission{edit: edit}, nil
}

// recordAppliedExampleReview makes a verified example response visible on
// the replacement proposal: an acceptance is retained by update ID, and a
// keep the replacement does not already satisfy is retained by exact agreed
// content. Consent to one example does not approve changing another.
func recordAppliedExampleReview(
	draft *answerDraft, revision, updateID string,
	response *genhighbay.DesignUpdateEditBranchResolveExampleReview, next *genhighbay.ChangeCard,
) *answerDraft {
	if draft == nil {
		draft = &answerDraft{baseRevision: revision, answers: map[string]string{}}
	}
	switch response.Response.Kind() {
	case genhighbay.ExampleReviewResponseKindAccept:
		draft.exampleAccepts = append(draft.exampleAccepts, updateID)
	case genhighbay.ExampleReviewResponseKindKeep:
		previous := response.Previous
		if current := exampleByID(next.Examples, previous.ExampleID); current != nil &&
			sameRecordedContent(previous, current) {
			return draft
		}
		if draft.keptExamples == nil {
			draft.keptExamples = make(map[string]keptExample)
		}
		draft.keptExamples[previous.ExampleID] = keptExample{
			Scenario: previous.Scenario, InputSummary: previous.InputSummary,
			ExpectedOutcome: previous.ExpectedOutcome, VerificationKind: previous.VerificationKind,
		}
	}
	return draft
}

// recordAppliedPreservedReview makes a verified preserved-behavior response
// visible on the replacement proposal: an acceptance is retained by update
// ID, and a keep the replacement does not already satisfy is retained by
// exact text.
func recordAppliedPreservedReview(
	draft *answerDraft, revision, updateID string,
	response *genhighbay.DesignUpdateEditBranchResolvePreservedReview, next *genhighbay.ChangeCard,
) *answerDraft {
	if draft == nil {
		draft = &answerDraft{baseRevision: revision, answers: map[string]string{}}
	}
	switch response.Response.Kind() {
	case genhighbay.PreservedReviewResponseKindAccept:
		draft.preservedAccepts = append(draft.preservedAccepts, updateID)
	case genhighbay.PreservedReviewResponseKindKeep:
		if !slices.Contains(next.PreservedBehaviors, response.Previous.Text) &&
			!slices.Contains(draft.keptPreserved, response.Previous.Text) {
			draft.keptPreserved = append(draft.keptPreserved, response.Previous.Text)
		}
	}
	return draft
}

// cardOnlyDesignUpdate reports whether an update changes only the Change
// Card, so it needs no evaluated design to attach to. This is the one list
// of card-only kinds: designUpdateNeedsStoryRefresh consults it for the
// example and preserved-behavior responses, which also revise directly,
// while a question-answer response's refresh need follows that rule's
// finer keep/remove/choose cases.
func cardOnlyDesignUpdate(kind genhighbay.DesignUpdateEditKind) bool {
	return slices.Contains([]genhighbay.DesignUpdateEditKind{
		genhighbay.DesignUpdateEditKindResolveQuestionAnswer,
		genhighbay.DesignUpdateEditKindResolveExampleReview,
		genhighbay.DesignUpdateEditKindResolvePreservedReview,
	}, kind)
}

// earlierChoiceKey locates the earlier agreement affected by a queued
// response: the question, example, or preserved behavior it answers.
func earlierChoiceKey(input genhighbay.DesignUpdateEdit) string {
	if response, ok := input.AsResolveQuestionAnswer(); ok {
		return response.Previous.QuestionID
	}
	if response, ok := input.AsResolveExampleReview(); ok {
		return response.Previous.ExampleID
	}
	if response, ok := input.AsResolvePreservedReview(); ok {
		return response.Previous.Text
	}
	if response, ok := input.AsResolveRemoval(); ok {
		return response.DecisionKey
	}
	return ""
}

// checkExampleReviewResponse verifies that the revised card implements the
// person's example response exactly: keeping restores the agreed example
// (appending it when the revision omitted it), and accepting leaves the
// example dropped or at the accepted edited text.
func (record storedChangeCard) checkExampleReviewResponse(
	applying savedDesignUpdate, revised *genhighbay.ChangeCard,
) (*checkedDesignUpdate, error) {
	choice, _ := applying.Item.Input.AsResolveExampleReview()
	previous := choice.Previous
	current := exampleByID(revised.Examples, previous.ExampleID)
	switch choice.Response.Kind() {
	case genhighbay.ExampleReviewResponseKindAccept:
		if choice.Current == nil {
			if current != nil {
				return nil, genhighbay.MakeUnprocessable(fmt.Errorf("remove example %q before recording this update", previous.ExampleID))
			}
		} else if current == nil || !sameExample(current, choice.Current) {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("keep example %q at the accepted text before recording this update", previous.ExampleID))
		}
	case genhighbay.ExampleReviewResponseKindKeep:
		if current == nil {
			revised.Examples = append(revised.Examples, &genhighbay.AcceptanceExample{
				ID: previous.ExampleID, Scenario: previous.Scenario, InputSummary: previous.InputSummary,
				ExpectedOutcome: previous.ExpectedOutcome, VerificationKind: previous.VerificationKind,
			})
			break
		}
		if !sameRecordedContent(previous, current) {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("restore the earlier example %q before recording this update", previous.ExampleID))
		}
	}
	return &checkedDesignUpdate{
		Assignment: applying, Result: genhighbay.DesignUpdateStateBranchApplied{Changes: []*genhighbay.StudioChange{}},
	}, nil
}

// checkPreservedReviewResponse verifies that the revised card implements
// the person's preserved-behavior response exactly: keeping restores the
// agreed text (appending it when the revision omitted it), and accepting
// leaves it out.
func (record storedChangeCard) checkPreservedReviewResponse(
	applying savedDesignUpdate, revised *genhighbay.ChangeCard,
) (*checkedDesignUpdate, error) {
	choice, _ := applying.Item.Input.AsResolvePreservedReview()
	previous := choice.Previous
	present := slices.Contains(revised.PreservedBehaviors, previous.Text)
	switch choice.Response.Kind() {
	case genhighbay.PreservedReviewResponseKindAccept:
		if present {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("remove preserved behavior %q before recording this update", previous.Text))
		}
	case genhighbay.PreservedReviewResponseKindKeep:
		if !present {
			revised.PreservedBehaviors = append(revised.PreservedBehaviors, previous.Text)
		}
	}
	return &checkedDesignUpdate{
		Assignment: applying, Result: genhighbay.DesignUpdateStateBranchApplied{Changes: []*genhighbay.StudioChange{}},
	}, nil
}

// acceptedExampleChange reports whether the person already accepted this
// exact example change: the same agreed example from the same revision,
// and, for an edit, the same proposed text. An acceptance stops matching
// when a later revision edits the example differently.
func (record storedChangeCard) acceptedExampleChange(review *genhighbay.EarlierExampleReview) bool {
	if record.answers == nil {
		return false
	}
	for _, updateID := range record.answers.exampleAccepts {
		update := record.designUpdate(updateID)
		if update == nil {
			continue
		}
		choice, _ := update.Item.Input.AsResolveExampleReview()
		if choice == nil || choice.Response.Kind() != genhighbay.ExampleReviewResponseKindAccept ||
			!sameRecordedExample(choice.Previous, review.Previous) {
			continue
		}
		if choice.Current == nil || review.Current == nil {
			if choice.Current == nil && review.Current == nil {
				return true
			}
			continue
		}
		if sameExample(choice.Current, review.Current) {
			return true
		}
	}
	return false
}

// acceptedPreservedRemoval reads only the completed approvals retained by
// this proposal. Consent to one preserved behavior does not approve
// dropping another.
func (record storedChangeCard) acceptedPreservedRemoval(text, revision string) bool {
	if record.answers == nil {
		return false
	}
	for _, updateID := range record.answers.preservedAccepts {
		update := record.designUpdate(updateID)
		if update == nil {
			continue
		}
		choice, _ := update.Item.Input.AsResolvePreservedReview()
		if choice == nil || choice.Response.Kind() != genhighbay.PreservedReviewResponseKindAccept {
			continue
		}
		previous := choice.Previous
		if previous.Text == text && previous.Source.RequestRevision == revision {
			return true
		}
	}
	return false
}

// exampleReviewCurrent reports whether the review this response answers is
// still derivable exactly as submitted, so an apply racing a newer proposal
// cannot record consent against changed texts.
func (record storedChangeCard) exampleReviewCurrent(
	response *genhighbay.DesignUpdateEditBranchResolveExampleReview,
) bool {
	for _, review := range record.earlierExampleReviews() {
		if !sameRecordedExample(review.Previous, response.Previous) {
			continue
		}
		if review.Current == nil || response.Current == nil {
			if review.Current == nil && response.Current == nil {
				return true
			}
			continue
		}
		if sameExample(review.Current, response.Current) {
			return true
		}
	}
	return false
}

// preservedReviewCurrent reports whether the preserved-behavior review this
// response answers is still derivable with the same exact text.
func (record storedChangeCard) preservedReviewCurrent(
	response *genhighbay.DesignUpdateEditBranchResolvePreservedReview,
) bool {
	for _, review := range record.earlierPreservedReviews() {
		if review.Previous.Text == response.Previous.Text &&
			review.Previous.Source.RequestRevision == response.Previous.Source.RequestRevision {
			return true
		}
	}
	return false
}

// keptAgreedExample reports whether the person already chose to keep this
// exact agreed example and the proposal still does not carry it unchanged.
func (record storedChangeCard) keptAgreedExample(example *genhighbay.AcceptanceExample) bool {
	if record.answers == nil {
		return false
	}
	kept, ok := record.answers.keptExamples[example.ID]
	return ok && kept.matches(example)
}

// keptPreservedText reports whether the person already chose to keep this
// exact agreed preserved behavior.
func (record storedChangeCard) keptPreservedText(text string) bool {
	return record.answers != nil && slices.Contains(record.answers.keptPreserved, text)
}

// matches reports whether kept is the exact content of example.
func (kept keptExample) matches(example *genhighbay.AcceptanceExample) bool {
	return kept.Scenario == example.Scenario && kept.InputSummary == example.InputSummary &&
		kept.ExpectedOutcome == example.ExpectedOutcome && kept.VerificationKind == example.VerificationKind
}

// recordedExample is example exactly as agreed, with the revision that
// agreed it.
func recordedExample(agreed *genhighbay.ChangeCard, example *genhighbay.AcceptanceExample) *genhighbay.RecordedExample {
	return &genhighbay.RecordedExample{
		Source: &genhighbay.ChangeRevision{
			ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision,
		},
		Summary: agreed.Summary, ExampleID: example.ID, Scenario: example.Scenario,
		InputSummary: example.InputSummary, ExpectedOutcome: example.ExpectedOutcome,
		VerificationKind: example.VerificationKind,
	}
}

// sameExample reports whether two acceptance examples carry identical text
// under the same ID.
func sameExample(a, b *genhighbay.AcceptanceExample) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID && a.Scenario == b.Scenario && a.InputSummary == b.InputSummary &&
		a.ExpectedOutcome == b.ExpectedOutcome && a.VerificationKind == b.VerificationKind
}

// sameRecordedExample reports whether two recorded examples are the same
// agreed example: same ID, same agreeing revision, and identical text.
func sameRecordedExample(a, b *genhighbay.RecordedExample) bool {
	return a.ExampleID == b.ExampleID && a.Source.RequestRevision == b.Source.RequestRevision &&
		a.Scenario == b.Scenario && a.InputSummary == b.InputSummary &&
		a.ExpectedOutcome == b.ExpectedOutcome && a.VerificationKind == b.VerificationKind
}

// sameRecordedContent reports whether example carries the exact text of the
// recorded agreed example.
func sameRecordedContent(recorded *genhighbay.RecordedExample, example *genhighbay.AcceptanceExample) bool {
	return recorded.ExampleID == example.ID && recorded.Scenario == example.Scenario &&
		recorded.InputSummary == example.InputSummary &&
		recorded.ExpectedOutcome == example.ExpectedOutcome &&
		recorded.VerificationKind == example.VerificationKind
}

// exampleByID returns the example with id from examples, or nil.
func exampleByID(examples []*genhighbay.AcceptanceExample, id string) *genhighbay.AcceptanceExample {
	for _, example := range examples {
		if example.ID == id {
			return example
		}
	}
	return nil
}

// savedAnswerDraft is the saved form of an answerDraft.
type savedAnswerDraft struct {
	// BaseRevision is the request_revision the answers were chosen on,
	// always the change's latest revision.
	BaseRevision string `json:"base_revision"`
	// Answers maps that revision's question IDs to the user's answer.
	Answers map[string]string `json:"answers"`
	// Earlier holds draft choices the current proposal changes or removes.
	Earlier []earlierDraftAnswer `json:"earlier,omitempty"`
	// Removals binds authorized removals to the current proposal.
	Removals []string `json:"removals,omitempty"`
	// KeptExamples maps an agreed example's ID to its exact agreed
	// content the person chose to keep.
	KeptExamples map[string]keptExample `json:"kept_examples,omitempty"`
	// ExampleAccepts binds accepted example changes to the current proposal.
	ExampleAccepts []string `json:"example_accepts,omitempty"`
	// KeptPreserved holds agreed preserved-behavior texts the person
	// chose to keep.
	KeptPreserved []string `json:"kept_preserved,omitempty"`
	// PreservedAccepts binds accepted preserved-behavior removals to
	// the current proposal.
	PreservedAccepts []string `json:"preserved_accepts,omitempty"`
}

// withSavedAnswerDraft returns record with the answers saved beside it, after
// checking that they belong to its latest revision: they name that revision,
// answer only its questions, and none is blank.
func withSavedAnswerDraft(
	label string, record storedChangeCard, saved *savedAnswerDraft,
) (storedChangeCard, error) {
	if saved == nil {
		return record, nil
	}
	latest := record.latest().card
	if saved.BaseRevision != latest.RequestRevision ||
		len(saved.Answers)+len(saved.Earlier)+len(saved.Removals)+len(saved.KeptExamples)+
			len(saved.ExampleAccepts)+len(saved.KeptPreserved)+len(saved.PreservedAccepts) == 0 {
		return storedChangeCard{}, fmt.Errorf("change card %q has recorded answers that are not for its latest revision", label)
	}
	for id, answer := range saved.Answers {
		if questionByID(latest.Ambiguities, id) == nil || strings.TrimSpace(answer) == "" {
			return storedChangeCard{}, fmt.Errorf("change card %q has a recorded answer its latest revision does not ask for", label)
		}
	}
	for _, previous := range saved.Earlier {
		if previous.Question == nil || previous.Source.ChangeID != latest.ChangeID ||
			!cardFileDigestPattern.MatchString(previous.Source.RequestRevision) ||
			!acceptsAnswer(previous.Question, previous.Answer) || saved.Answers[previous.Question.ID] != "" ||
			earlierQuestionChange(previous.Question, questionByID(latest.Ambiguities, previous.Question.ID), previous.Answer) == "" {
			return storedChangeCard{}, fmt.Errorf("change card %q has an invalid earlier question answer", label)
		}
	}
	for _, updateID := range saved.Removals {
		update := record.designUpdate(updateID)
		if update == nil || update.Item.Status.Kind() != genhighbay.DesignUpdateStateKindApplied {
			return storedChangeCard{}, fmt.Errorf("change card %q has an unrecorded removal response", label)
		}
		choice, ok := update.Item.Input.AsResolveQuestionAnswer()
		if !ok || choice.Response.Kind() != genhighbay.QuestionAnswerResponseKindRemove {
			return storedChangeCard{}, fmt.Errorf("change card %q has an invalid removal response", label)
		}
	}
	for id, kept := range saved.KeptExamples {
		agreed := exampleByID(record.card.Examples, id)
		if agreed == nil || !kept.matches(agreed) {
			return storedChangeCard{}, fmt.Errorf("change card %q has a kept example its agreed revision does not carry", label)
		}
	}
	for _, updateID := range saved.ExampleAccepts {
		update := record.designUpdate(updateID)
		if update == nil || update.Item.Status.Kind() != genhighbay.DesignUpdateStateKindApplied {
			return storedChangeCard{}, fmt.Errorf("change card %q has an unrecorded example response", label)
		}
		choice, ok := update.Item.Input.AsResolveExampleReview()
		if !ok || choice.Response.Kind() != genhighbay.ExampleReviewResponseKindAccept {
			return storedChangeCard{}, fmt.Errorf("change card %q has an invalid example response", label)
		}
	}
	for _, text := range saved.KeptPreserved {
		if !slices.Contains(record.card.PreservedBehaviors, text) {
			return storedChangeCard{}, fmt.Errorf("change card %q has a kept preserved behavior its agreed revision does not carry", label)
		}
	}
	for _, updateID := range saved.PreservedAccepts {
		update := record.designUpdate(updateID)
		if update == nil || update.Item.Status.Kind() != genhighbay.DesignUpdateStateKindApplied {
			return storedChangeCard{}, fmt.Errorf("change card %q has an unrecorded preserved-behavior response", label)
		}
		choice, ok := update.Item.Input.AsResolvePreservedReview()
		if !ok || choice.Response.Kind() != genhighbay.PreservedReviewResponseKindAccept {
			return storedChangeCard{}, fmt.Errorf("change card %q has an invalid preserved-behavior response", label)
		}
	}
	record.answers = &answerDraft{
		baseRevision: saved.BaseRevision, answers: saved.Answers, earlier: saved.Earlier, removals: saved.Removals,
		keptExamples: saved.KeptExamples, exampleAccepts: saved.ExampleAccepts,
		keptPreserved: saved.KeptPreserved, preservedAccepts: saved.PreservedAccepts,
	}
	return record, nil
}
