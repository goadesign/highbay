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

// retireDeclinedAnswer ends the obsolete assignment without altering its saved
// choices. Only answers whose context survived can go back to the Architect.
func (u *savedDesignUpdate) retireDeclinedAnswer(declined, restored string) {
	switch {
	case u.answersSeenOn(declined):
		u.Item.Status = genhighbay.NewDesignUpdateStateCancelled(&genhighbay.DesignUpdateCancelled{})
	case u.answersSeenOn(restored):
		u.AppliedFrom = ""
		u.returnToQueue()
	default:
		var stale []string
		for answer := range u.effectiveAnswers() {
			if answer.SeenRevision != restored {
				stale = append(stale, fmt.Sprintf("%q", answer.Answer))
			}
		}
		u.Item.Status = genhighbay.NewDesignUpdateStateNeedsAttention(&genhighbay.DesignUpdateAttention{
			Attention: genhighbay.NewDesignUpdateObstacleCannotApply(&genhighbay.DesignUpdateObstacleBranchCannotApply{
				Reason: fmt.Sprintf("Review these saved choices (%s). Their proposal is no longer open. Change the affected answer on the current design or cancel this update and submit your choices again.", strings.Join(stale, ", ")),
			}),
		})
	}
}
