// This file accepts and compares saved answers queued in Design updates.
package controlplane

import (
	"context"
	"errors"
	"reflect"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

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
