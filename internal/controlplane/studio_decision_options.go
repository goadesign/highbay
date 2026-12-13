// This file decides which option a saved answer settles on: by its exact
// authorized commitment, or by the finalized option implementing an
// exploratory draft answer under the same label.
package controlplane

import (
	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// findDecisionOption returns the StudioDecisionOption matching label, or nil.
func findDecisionOption(
	options []*genhighbay.StudioDecisionOption,
	label string,
) *genhighbay.StudioDecisionOption {
	for _, o := range options {
		if o != nil && o.Label == label {
			return o
		}
	}
	return nil
}

// optionWithCommitment finds the option that carries the exact authorized
// promise, independent of its label and how the draft implements it.
func optionWithCommitment(
	decision *genhighbay.StudioDecision, commitment string,
) *genhighbay.StudioDecisionOption {
	for _, opt := range decision.Options {
		if opt.Commitment != nil && *opt.Commitment == commitment {
			return opt
		}
	}
	return nil
}

// hasFinalizedDecisionOption reports whether decision offers at least one
// non-draft option with a concrete Commitment the person can authorize.
func hasFinalizedDecisionOption(decision *genhighbay.StudioDecision) bool {
	if decision == nil {
		return false
	}
	for _, opt := range decision.Options {
		if opt != nil && !opt.Draft && opt.Commitment != nil {
			return true
		}
	}
	return false
}

// appliedFinalizedOption returns the finalized option that implements an
// exploratory draft answer: the person chose a draft option (no saved
// commitment, draft status) and the Architect later finalized an option
// with the exact same label and a concrete commitment. That choice is
// settled on the finalized option; the saved answer records the commitment
// only when the person confirms intent, never at refresh.
func appliedFinalizedOption(
	decision *genhighbay.StudioDecision, answer *genhighbay.DecisionAnswerState,
) *genhighbay.StudioDecisionOption {
	if decision == nil || answer == nil || answer.Commitment != nil ||
		answer.Status != decisionStatusDraft {
		return nil
	}
	for _, opt := range decision.Options {
		if opt != nil && !opt.Draft && opt.Commitment != nil && *opt.Commitment != "" &&
			opt.Label == answer.Answer {
			return opt
		}
	}
	return nil
}
