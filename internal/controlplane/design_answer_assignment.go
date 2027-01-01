// This file checks when a saved answer assignment can finish or must end
// with the proposal on which the person answered.
package controlplane

import (
	"fmt"
	"iter"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// requireFinalizedDraftSelections keeps an assignment open when its evaluated
// result still offers the exact exploratory option the person selected.
// Replacements and choices the person entered in their own words follow the
// existing Decision transitions when the revision is saved.
func (record storedChangeCard) requireFinalizedDraftSelections(
	update savedDesignUpdate, decisions []*genhighbay.StudioDecision, refreshTool string,
) error {
	var unfinished []string
	for accepted := range update.effectiveAnswers() {
		if accepted.Selection != "selected_option" {
			continue
		}
		decision := findDecision(decisions, accepted.DecisionKey)
		if decision == nil {
			continue
		}
		option := findDecisionOption(decision.Options, accepted.Answer)
		if option == nil || !option.Draft {
			continue
		}
		original, _, err := record.designAnswerState(accepted)
		if err != nil {
			return err
		}
		if original.Status == decisionStatusDraft {
			unfinished = append(unfinished, fmt.Sprintf("%q on Decision %q", accepted.Answer, accepted.DecisionKey))
		}
	}
	if len(unfinished) == 0 {
		return nil
	}
	return genhighbay.MakeUnprocessable(fmt.Errorf(
		"The selected options are still exploratory (%s). Finalize each under the same label with a concrete commitment, then call %s and retry revise_change. If you need the person's input, call report_design_update_attention for this assignment.",
		strings.Join(unfinished, ", "), refreshTool,
	))
}

// effectiveAnswers returns the exact choices that still apply to this update.
// A reply to the Architect can replace a choice for the same Decision.
func (u savedDesignUpdate) effectiveAnswers() iter.Seq[*genhighbay.DesignAnswer] {
	return func(yield func(*genhighbay.DesignAnswer) bool) {
		reply := u.Item.Reply
		for answer := range answersForUpdate(u) {
			if reply != nil && reply.DecisionKey == answer.DecisionKey && answer != reply {
				continue
			}
			if !yield(answer) {
				return
			}
		}
	}
}

// answersSeenOn reports whether every effective answer in the group was
// submitted for the named revision.
func (u savedDesignUpdate) answersSeenOn(revision string) bool {
	for answer := range u.effectiveAnswers() {
		if answer.SeenRevision != revision {
			return false
		}
	}
	return true
}

// answersOn reports whether the receipt includes an effective answer to the
// named revision, even when the Architect has never taken it.
func (u savedDesignUpdate) answersOn(revision string) bool {
	for answer := range u.effectiveAnswers() {
		if answer.SeenRevision == revision {
			return true
		}
	}
	return false
}

// retireDeclinedAnswer releases any old assignment. Decisions absent from the
// kept design end in History, while usable answers stay on the same receipt.
func (u *savedDesignUpdate) retireDeclinedAnswer(declined string, restored storedRevision) *savedDesignUpdate {
	u.AppliedFrom = ""
	if u.answersSeenOn(declined) {
		u.Item.Status = genhighbay.NewDesignUpdateStateCancelled(&genhighbay.DesignUpdateCancelled{})
		return nil
	}
	if u.answersSeenOn(restored.card.RequestRevision) {
		u.returnToQueue()
		return nil
	}

	var decisions []*genhighbay.StudioDecision
	if restored.systemEval != nil {
		decisions = restored.systemEval.Decisions
	}
	absent := make(map[string]bool)
	for answer := range u.effectiveAnswers() {
		if findDecision(decisions, answer.DecisionKey) == nil {
			absent[answer.DecisionKey] = true
		}
	}
	if len(absent) == 0 {
		u.reviewAnswersOn(restored.card.RequestRevision, "")
		return nil
	}

	input, _ := u.Item.Input.AsAnswer()
	var kept, ended []*genhighbay.DesignAnswer
	for _, answer := range input.Choices {
		if absent[answer.DecisionKey] {
			ended = append(ended, answer)
		} else {
			kept = append(kept, answer)
		}
	}
	keptReply := u.Item.Reply
	var endedReply *genhighbay.DesignAnswer
	if keptReply != nil && absent[keptReply.DecisionKey] {
		endedReply, keptReply = keptReply, nil
	}
	if len(kept) == 0 && keptReply == nil {
		u.Item.Status = genhighbay.NewDesignUpdateStateNotApplied(&genhighbay.DesignUpdateNotApplied{})
		return nil
	}

	history := finishedAnswers(u.Item.AcceptedAt, u.Item.Base,
		genhighbay.NewDesignUpdateStateNotApplied(&genhighbay.DesignUpdateNotApplied{}), ended, endedReply)
	setGroupedAnswers(&u.Item, kept, keptReply)
	u.reviewAnswersOn(restored.card.RequestRevision, " Answers to Decisions missing from this design are in History.")
	return history
}

// finishedAnswers returns a History entry for answers that leave their update.
// It records the original acceptance time. It never becomes queued work or
// receives a new delivery to the Architect.
func finishedAnswers(
	acceptedAt string, base *genhighbay.DesignTextOrigin, status genhighbay.DesignUpdateState,
	choices []*genhighbay.DesignAnswer, reply *genhighbay.DesignAnswer,
) *savedDesignUpdate {
	id := newOperationID()
	history := &savedDesignUpdate{
		Item: genhighbay.DesignUpdate{
			UpdateID: id, AcceptedAt: acceptedAt, Source: "answer", Base: base, Status: status,
		},
		RetryKey: "retired-answer-" + id,
	}
	setGroupedAnswers(&history.Item, choices, reply)
	return history
}

// setGroupedAnswers preserves a reply's override. A group containing only
// the reply stores it as its first answer, so a saved group is never empty.
func setGroupedAnswers(item *genhighbay.DesignUpdate, choices []*genhighbay.DesignAnswer, reply *genhighbay.DesignAnswer) {
	if len(choices) == 0 {
		choices, reply = []*genhighbay.DesignAnswer{reply}, nil
	}
	item.Input = genhighbay.NewDesignUpdateEditAnswer(&genhighbay.DesignUpdateEditBranchAnswer{Choices: choices})
	item.Reply = reply
}

// reviewAnswersOn saves the remaining owner action for the current design or
// gives the Architect a new assignment when no choice requires review.
func (u *savedDesignUpdate) reviewAnswersOn(revision, historyNotice string) {
	var stale []string
	for answer := range u.effectiveAnswers() {
		if answer.SeenRevision != revision {
			stale = append(stale, fmt.Sprintf("%q", answer.Answer))
		}
	}
	if len(stale) == 0 {
		u.returnToQueue()
		return
	}
	u.Item.Status = genhighbay.NewDesignUpdateStateNeedsAttention(&genhighbay.DesignUpdateAttention{
		Attention: genhighbay.NewDesignUpdateObstacleCannotApply(&genhighbay.DesignUpdateObstacleBranchCannotApply{
			Reason: fmt.Sprintf("Review these saved choices on the current design (%s).%s", strings.Join(stale, ", "), historyNotice),
		}),
	})
}
