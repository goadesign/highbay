// This file lists what agreeing to a proposal saves and ends, so the proposal a
// person reads and the Agreement Highbay saves come from one calculation.
package controlplane

import (
	"cmp"
	"reflect"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// agreementTerms is what the person authorizes by agreeing to one proposal.
// Both lists follow Decision key order and are never nil.
type agreementTerms struct {
	// choices holds every answer the Agreement saves.
	choices []*genhighbay.AgreementChoice
	// removals holds the earlier choices that end with the Agreement.
	removals []*genhighbay.DroppedChoice
}

// newAgreementTerms describes the answers agreementDecisionAnswers prepared for
// one proposal, and the earlier choices it drops without answering them again.
// A card without an evaluated design has no Decisions and so no terms.
func newAgreementTerms(
	workflow *evaluationWorkflow, decisions revisionDecisionAssessment, answers []*genhighbay.DecisionAnswerState,
) agreementTerms {
	terms := agreementTerms{choices: []*genhighbay.AgreementChoice{}, removals: []*genhighbay.DroppedChoice{}}
	if workflow == nil {
		return terms
	}
	for _, decision := range workflow.Decisions {
		if decision == nil {
			continue
		}
		answer := findRecordedDecisionAnswer(answers, decision.Key)
		if answer == nil {
			continue
		}
		choice := &genhighbay.AgreementChoice{
			DecisionKey: decision.Key, Question: decision.Prompt, Answer: answer.Answer,
		}
		if finalizedAnswer(answer) {
			choice.Commitment = answer.Commitment
		}
		terms.choices = append(terms.choices, choice)
	}
	for key, dropped := range decisions.dropped {
		_, stands := decisions.choices[key]
		if stands || findRecordedDecisionAnswer(answers, key) != nil {
			continue
		}
		terms.removals = append(terms.removals, &genhighbay.DroppedChoice{
			DecisionKey: key, Question: dropped.question, Previous: dropped.choice,
		})
	}
	slices.SortFunc(terms.choices, func(a, b *genhighbay.AgreementChoice) int {
		return cmp.Compare(a.DecisionKey, b.DecisionKey)
	})
	slices.SortFunc(terms.removals, func(a, b *genhighbay.DroppedChoice) int {
		return cmp.Compare(a.DecisionKey, b.DecisionKey)
	})
	return terms
}

// proposalAgreementReview reads what agreeing to a waiting proposal would
// save and end. Callers hold the card lock.
func (c *ControlPlane) proposalAgreementReview(
	record storedChangeCard, proposal storedRevision,
) (*genhighbay.AgreementReview, error) {
	workflow, err := record.revisionWorkflow(proposal)
	if err != nil {
		return nil, err
	}
	decisions, err := c.assessWorkflowDecisions(record, proposal, workflow)
	if err != nil {
		return nil, err
	}
	return newAgreementReview(record, proposal, workflow, decisions), nil
}

// newAgreementReview binds the proposed answers, examples and terms to the
// same read that selected the proposal and its earlier revisions.
func newAgreementReview(
	record storedChangeCard, proposal storedRevision, workflow *evaluationWorkflow,
	decisions revisionDecisionAssessment,
) *genhighbay.AgreementReview {
	decisionAnswers, _ := agreementDecisionAnswers(proposal, workflow, decisions)
	terms := newAgreementTerms(workflow, decisions, decisionAnswers)
	accepted, _ := record.answers.views(proposal.card.Ambiguities)
	answers := make([]*genhighbay.AgreementAnswer, 0, len(accepted))
	for _, question := range proposal.card.Ambiguities {
		if answer, ok := accepted[question.ID]; ok {
			answers = append(answers, &genhighbay.AgreementAnswer{
				QuestionID: question.ID, Question: question.Question, Answer: answer,
			})
		}
	}
	return &genhighbay.AgreementReview{
		Predecessors: revisionReferences(decisions.predecessors),
		Answers:      answers,
		Examples:     nonNilSlice(proposal.card.Examples),
		Choices:      terms.choices,
		Removals:     terms.removals,
	}
}

// reviewed reports whether the person was shown exactly these terms.
func (t agreementTerms) reviewed(
	choices []*genhighbay.AgreementChoice, removals []*genhighbay.DroppedChoice,
) bool {
	return reflect.DeepEqual(t.choices, nonNilSlice(choices)) && reflect.DeepEqual(t.removals, nonNilSlice(removals))
}
