// This file determines which choice a saved Studio revision implements.
package controlplane

import (
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// studioAppliedChoice identifies the chosen option in the revision being read.
// An empty choice indicates that an applied answer does not identify an option.
type studioAppliedChoice struct {
	// label carries the person's chosen label before any further Story edits.
	label string
	// commitment carries the exact promise when the option has one on record.
	commitment string
}

// studioAppliedAnswers reads the newest applied answer per Decision through
// this revision. Waiting updates and updates applied to later drafts do not
// change what the person sees when reopening a saved revision.
func (record storedChangeCard) studioAppliedAnswers(revision storedRevision) map[string]studioAppliedChoice {
	id := revision.card.RequestRevision
	order := record.versionsThrough(id)
	index := len(order) - 1
	if index < 0 {
		order = record.revisionOrder
	}
	sequence := record.revisionDraftSeq(id)
	choices := make(map[string]studioAppliedChoice)
	for _, update := range record.designUpdates {
		applied, ok := update.Item.Status.AsApplied()
		if !ok {
			continue
		}
		if applied.RequestRevision != id {
			if !slices.Contains(order, applied.RequestRevision) {
				continue
			}
			if index < 0 && record.revisionDraftSeq(applied.RequestRevision) >= sequence {
				continue
			}
		}
		if removal, ok := update.Item.Input.AsResolveRemoval(); ok {
			choice := studioAppliedChoice{}
			saved := findRecordedDecisionAnswer(revision.decisionAnswers, removal.DecisionKey)
			if removal.Action == "keep" && saved != nil && saved.Status != decisionStatusSuperseded {
				choice.commitment = removal.Previous.Commitment
			}
			choices[removal.DecisionKey] = choice
		}
		for answer := range answersForUpdate(update) {
			choice := studioAppliedChoice{}
			saved := findRecordedDecisionAnswer(revision.decisionAnswers, answer.DecisionKey)
			if answer.Selection == "selected_option" && saved != nil && saved.Status != decisionStatusSuperseded {
				choice.label = answer.Answer
				if saved.Answer == answer.Answer && saved.Commitment != nil {
					choice.commitment = *saved.Commitment
				}
			}
			choices[answer.DecisionKey] = choice
		}
	}
	return choices
}

// studioSnapshotDecisions associates each option with the exact revision's
// implemented choice without changing the stored evaluation.
func studioSnapshotDecisions(
	authored []*genhighbay.StudioDecision, assessment revisionDecisionAssessment,
) []*genhighbay.RevisionDecision {
	decisions := make([]*genhighbay.RevisionDecision, 0, len(authored))
	for _, decision := range authored {
		choice, answered := assessment.applied[decision.Key]
		current := assessment.inDraft[decision.Key]
		if current == nil {
			current = draftOptionAtRevision(decision, choice, answered)
		}
		standing, assessed := assessment.standing[decision.Key]
		if !assessed {
			standing = genhighbay.NewDecisionStandingOpen(&genhighbay.OpenDecision{})
		}
		options := make([]*genhighbay.RevisionOption, 0, len(decision.Options))
		for _, option := range decision.Options {
			options = append(options, &genhighbay.RevisionOption{
				Label:              option.Label,
				Commitment:         option.Commitment,
				Summary:            option.Summary,
				Draft:              option.Draft,
				Deltas:             nonNilSlice(option.Deltas),
				NoStructuralChange: option.NoStructuralChange,
				InDraft:            option == current,
			})
		}
		decisions = append(decisions, &genhighbay.RevisionDecision{
			Key:                decision.Key,
			FlowKey:            decision.FlowKey,
			StepKey:            decision.StepKey,
			Prompt:             decision.Prompt,
			ArchitectView:      decision.ArchitectView,
			AddressesFindingID: decision.AddressesFindingID,
			Options:            options,
			Assessment:         &genhighbay.DecisionAssessment{Standing: standing},
		})
	}
	return decisions
}

// draftOptionAtRevision uses the applied choice when one exists. For a new
// decision, only a single option declaring no structural change identifies
// the draft option without an applied answer.
func draftOptionAtRevision(
	decision *genhighbay.StudioDecision, choice studioAppliedChoice, answered bool,
) *genhighbay.StudioDecisionOption {
	if answered {
		if choice.commitment != "" {
			return optionWithCommitment(decision, choice.commitment)
		}
		return findDecisionOption(decision.Options, choice.label)
	}
	var current *genhighbay.StudioDecisionOption
	for _, option := range decision.Options {
		if !option.NoStructuralChange {
			continue
		}
		if current != nil {
			return nil
		}
		current = option
	}
	return current
}
