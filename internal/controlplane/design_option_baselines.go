// This file checks which option a saved Design update makes current in the Story.
package controlplane

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// appliedDesignChoice ties the person's accepted input to the revisions on
// either side of its saved update. The input also names the revision they saw.
type appliedDesignChoice struct {
	// answer is the accepted option or the person's own wording.
	answer *genhighbay.DesignAnswer
	// from is the saved revision the Architect started from.
	from string
	// result is the revision published by applying the answer.
	result string
}

// checkAppliedOptionBaselines checks the newest applied choice for each
// Decision in queue order. A later edit keeps that choice marked as current
// while the Decision remains and its verified structural changes still hold.
// Commitment authorization and its verification history do not select choices.
func (record storedChangeCard) checkAppliedOptionBaselines(
	next storedRevision,
) ([]designeval.OptionDiagnostic, error) {
	choices := make(map[string]appliedDesignChoice)
	for _, update := range record.designUpdates {
		applied, ok := update.Item.Status.AsApplied()
		if !ok || applied.RequestRevision != next.card.RequestRevision &&
			!slices.Contains(record.revisionOrder, applied.RequestRevision) {
			continue
		}
		for answer := range answersForUpdate(update) {
			choices[answer.DecisionKey] = appliedDesignChoice{
				answer: answer, from: update.AppliedFrom, result: applied.RequestRevision,
			}
		}
	}

	var diagnostics []designeval.OptionDiagnostic
	for _, key := range slices.Sorted(maps.Keys(choices)) {
		choice := choices[key]
		if choice.answer.Selection != "selected_option" {
			continue
		}
		draft := findDecision(next.systemEval.Decisions, key)
		if draft == nil && choice.result != next.card.RequestRevision {
			continue
		}
		seen, found, err := record.revisionAt(choice.answer.SeenRevision)
		if err != nil {
			return nil, err
		}
		if !found || seen.systemEval == nil {
			return nil, fmt.Errorf("read the saved design for applied Decision %q", key)
		}
		decision := findDecision(seen.systemEval.Decisions, key)
		if decision == nil {
			return nil, fmt.Errorf("applied Decision %q is missing from the design the person answered", key)
		}
		selected := findDecisionOption(decision.Options, choice.answer.Answer)
		if selected == nil {
			return nil, fmt.Errorf("applied Decision %q has no option %q in the design the person answered", key, choice.answer.Answer)
		}
		applied := next
		if choice.result != next.card.RequestRevision {
			applied, found, err = record.revisionAt(choice.result)
			if err != nil {
				return nil, err
			}
			if !found || applied.systemEval == nil {
				return nil, fmt.Errorf("read the design that applied Decision %q", key)
			}
		}
		appliedOption := optionAcrossDecisionRevisions(findDecision(applied.systemEval.Decisions, key), selected)
		if appliedOption == nil {
			appliedOption = selected
		}
		var before *genhighbay.StudioDecision
		if len(selected.Deltas) > 0 {
			baseline := seen
			if choice.from != choice.answer.SeenRevision {
				baseline, found, err = record.revisionAt(choice.from)
				if err != nil {
					return nil, err
				}
				if !found || baseline.systemEval == nil {
					return nil, fmt.Errorf("read the design before applying Decision %q", key)
				}
			}
			before = findDecision(baseline.systemEval.Decisions, key)
		}
		message := appliedOptionBaselineFinding(key, selected, appliedOption, before, draft)
		if message == "" {
			continue
		}
		if len(selected.Deltas) > 0 {
			expectation := optionExpectationFromItem(decision.FlowKey, selected)
			if len(designeval.VerifyOptionTransition(key, expectation, seen.systemEval.Structural, applied.systemEval.Structural)) > 0 {
				continue
			}
			if choice.result != next.card.RequestRevision &&
				len(designeval.VerifyOptionTransition(key, expectation, seen.systemEval.Structural, next.systemEval.Structural)) > 0 {
				continue
			}
		}
		diagnostics = append(diagnostics, designeval.OptionDiagnostic{
			Code: designeval.CodeOptionMismatch, DecisionKey: key, TargetKey: key, Message: message,
		})
	}
	return diagnostics, nil
}

// appliedOptionBaselineFinding describes corrections to the authored Story.
// Only the chosen option marks the current draft. When the answer changed the
// structure, the former draft option describes what would return to it.
func appliedOptionBaselineFinding(
	key string,
	answered, applied *genhighbay.StudioDecisionOption,
	before, draft *genhighbay.StudioDecision,
) string {
	selected := optionAcrossDecisionRevisions(draft, applied)
	var corrections, earlier []string
	if selected == nil || selected.Draft || !selected.NoStructuralChange {
		corrections = append(corrections, fmt.Sprintf("Mark %q as the option already in the draft.", applied.Label))
	}
	if draft != nil {
		for _, option := range draft.Options {
			if option != selected && option.NoStructuralChange {
				corrections = append(corrections, fmt.Sprintf("Remove the draft marker from %q.", option.Label))
			}
		}
	}
	if before != nil {
		previous := optionAcrossDecisionRevisions(before, answered)
		for _, option := range before.Options {
			if option == previous || !option.NoStructuralChange {
				continue
			}
			earlier = append(earlier, fmt.Sprintf("%q", option.Label))
			alternate := optionAcrossDecisionRevisions(draft, option)
			if alternate == nil || alternate.Draft || alternate.NoStructuralChange || len(alternate.Deltas) == 0 {
				corrections = append(corrections, fmt.Sprintf("Describe the structural changes needed to return to %q.", option.Label))
			}
		}
	}
	if len(corrections) == 0 {
		return ""
	}
	start := fmt.Sprintf("The applied answer to Decision %q is %q", key, applied.Label)
	if len(earlier) > 0 {
		start += " in place of " + strings.Join(earlier, ", ")
	}
	return start + ". " + strings.Join(corrections, " ")
}

// optionAcrossDecisionRevisions follows a relabeled option by its exact
// commitment or locates the same label when its wording has changed.
func optionAcrossDecisionRevisions(
	decision *genhighbay.StudioDecision, previous *genhighbay.StudioDecisionOption,
) *genhighbay.StudioDecisionOption {
	if decision == nil {
		return nil
	}
	if previous.Commitment != nil {
		if exact := optionWithCommitment(decision, *previous.Commitment); exact != nil {
			return exact
		}
	}
	return findDecisionOption(decision.Options, previous.Label)
}
