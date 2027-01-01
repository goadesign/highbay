// This file compares the published inputs that an independent design review covers.
package controlplane

import (
	"context"
	"maps"
	"reflect"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// sameSkepticInputs permits a pass to cross adjacent publications only when
// they carry the same intent, evaluation, source, baseline and Decision choices.
// The proposal's summary and revision note label the design without changing it.
func (s *cardStore) sameSkepticInputs(ctx context.Context, before, after storedRevision) (bool, error) {
	sameContext := samePublishedBehavior(before, after) &&
		slices.Equal(changeRevisions(before.card.BasedOn), changeRevisions(after.card.BasedOn)) &&
		maps.Equal(before.designDeps, after.designDeps) &&
		before.madeFrom.reviewedProjectCommit() == after.madeFrom.reviewedProjectCommit() &&
		before.baselineCommit == after.baselineCommit && before.baselineDesignCommit == after.baselineDesignCommit &&
		sameReviewEvaluation(before.baselineEval, after.baselineEval)
	if !sameContext {
		return false, nil
	}
	if before.designCommit == after.designCommit {
		return sameReviewEvaluation(before.systemEval, after.systemEval), nil
	}
	links := changedReviewLinks(before, after)
	if len(links) == 0 || !sameReviewEvaluation(withoutReviewLinks(before.systemEval), withoutReviewLinks(after.systemEval)) {
		return false, nil
	}
	return s.sameAuthoredReviewInputs(ctx, before, after, links)
}

// samePublishedBehavior compares the stated request and prior choices.
// Callers separately verify the earlier designs the request relies on.
func samePublishedBehavior(before, after storedRevision) bool {
	return before.card.Prompt == after.card.Prompt &&
		maps.Equal(before.card.Answers, after.card.Answers) &&
		reflect.DeepEqual(nonNilSlice(before.card.Ambiguities), nonNilSlice(after.card.Ambiguities)) &&
		reflect.DeepEqual(nonNilSlice(before.card.QuestionCarries), nonNilSlice(after.card.QuestionCarries)) &&
		slices.EqualFunc(before.card.Examples, after.card.Examples, sameExample) &&
		slices.Equal(before.card.PreservedBehaviors, after.card.PreservedBehaviors) &&
		slices.EqualFunc(before.decisionAnswers, after.decisionAnswers, sameReviewedDecisionAnswer)
}

// sameRefreshedAgreementDesign compares the Agreement and proposal produced
// by evaluation. Go module versions can move while their evaluated design
// stays the same. Every other evaluated fact must match.
func (s *cardStore) sameRefreshedAgreementDesign(before studioBaseline, after storedRevision) (bool, error) {
	prior, next := before.binding.referenceFor(before.evaluation), after.evaluation.referenceFor(after.systemEval)
	if sameEvaluation(prior, next) {
		return true, nil
	}
	if prior != nil && next != nil && prior.Workflow != next.Workflow {
		return false, nil
	}
	if err := s.readBoundEvaluation(&before.evaluation, &before.binding); err != nil {
		return false, err
	}
	if err := s.readBoundEvaluation(&after.systemEval, &after.evaluation); err != nil {
		return false, err
	}
	if before.evaluation == nil || after.systemEval == nil {
		return false, nil
	}
	oldDesign, newDesign := *before.evaluation, *after.systemEval
	oldDesign.DesignDeps, newDesign.DesignDeps = nil, nil
	return sameReviewEvaluation(&oldDesign, &newDesign), nil
}

// sameReviewEvaluation compares the design readers' saved evidence. The three
// compiler-only package maps guide generation and are absent from saved reads.
func sameReviewEvaluation(before, after *designeval.SystemEvaluation) bool {
	if before == after {
		return true
	}
	if before == nil || after == nil {
		return false
	}
	old, next := *before, *after
	old.ServicePackages, next.ServicePackages = nil, nil
	old.WorkerAgentPackages, next.WorkerAgentPackages = nil, nil
	old.ServiceSelections, next.ServiceSelections = nil, nil
	return reflect.DeepEqual(old, next)
}

// sameReviewedDecisionAnswer compares the chosen behavior and its standing.
// The revision addresses say when the choice was seen and verified.
func sameReviewedDecisionAnswer(before, after *genhighbay.DecisionAnswerState) bool {
	return before.DecisionKey == after.DecisionKey && before.Answer == after.Answer &&
		derefStr(before.Commitment) == derefStr(after.Commitment) && before.Status == after.Status &&
		derefStr(before.SupersededBy) == derefStr(after.SupersededBy)
}

// withoutReviewLinks compares complete evaluated designs independently of links
// to findings, after the caller has identified the links allowed to change.
func withoutReviewLinks(eval *designeval.SystemEvaluation) *designeval.SystemEvaluation {
	copy := *eval
	copy.Decisions = make([]*genhighbay.StudioDecision, len(eval.Decisions))
	for i, decision := range eval.Decisions {
		if decision != nil {
			copy.Decisions[i] = new(decisionWithoutFindingLink(decision))
		}
	}
	return &copy
}

// decisionWithoutFindingLink keeps the design and choices that a finding targets.
// Connecting an existing observation to that Decision does not change them.
func decisionWithoutFindingLink(decision *genhighbay.StudioDecision) genhighbay.StudioDecision {
	content := *decision
	content.AddressesFindingID = nil
	return content
}
