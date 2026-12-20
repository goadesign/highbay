// This file carries answered Change Card questions into the first Story.
package controlplane

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// storyQuestionCarries binds earlier answers to the exact evaluated options
// shown for Agreement. A carry records what the Architect proposes. When
// the revision applies a saved response to an earlier question, the carry
// keeps that response's exact earlier answer as its source, even when a
// newer draft answer has since been archived ahead of the confirmed one.
func (record storedChangeCard) storyQuestionCarries(
	prior storedRevision, evaluated *designeval.SystemEvaluation, edits []*genhighbay.AmbiguityEdit, applying *savedDesignUpdate,
) ([]*genhighbay.QuestionCarry, error) {
	carries := []*genhighbay.QuestionCarry{}
	explicit := map[string]bool{}
	targets := map[string]string{}
	for _, entry := range edits {
		edit, ok := entry.Edit.AsCarry()
		if !ok {
			continue
		}
		previous := record.questionAnswerForCarry(prior, edit.QuestionID)
		if applying != nil {
			if choice, ok := applying.Item.Input.AsResolveQuestionAnswer(); ok && choice.Previous.QuestionID == edit.QuestionID {
				previous = choice.Previous
			}
		}
		if previous == nil {
			return nil, fmt.Errorf("carry refers to question %q with no earlier answer to carry", edit.QuestionID)
		}
		if explicit[edit.QuestionID] {
			return nil, fmt.Errorf("question_edits repeats question %q", edit.QuestionID)
		}
		carry := &genhighbay.QuestionCarry{Previous: previous, DecisionKey: edit.DecisionKey, Option: edit.Option}
		if questionCarryOption(evaluated, carry) == nil {
			return nil, fmt.Errorf("carry for %q needs an implemented Story option with a commitment: %q / %q",
				edit.QuestionID, edit.DecisionKey, edit.Option)
		}
		if selected, exists := targets[edit.DecisionKey]; exists && selected != edit.Option {
			return nil, fmt.Errorf("carry chooses different options for Story decision %q", edit.DecisionKey)
		}
		explicit[edit.QuestionID] = true
		targets[edit.DecisionKey] = edit.Option
		carries = append(carries, carry)
	}
	if prior.card.Status != StatusConfirmed {
		for _, carry := range prior.card.QuestionCarries {
			if explicit[carry.Previous.QuestionID] {
				continue
			}
			oldOption := questionCarryOption(prior.systemEval, carry)
			current := questionCarryOption(evaluated, carry)
			if oldOption == nil || current == nil || *oldOption.Commitment != *current.Commitment {
				return nil, fmt.Errorf("carry question %q to the Story option that now implements it",
					carry.Previous.QuestionID)
			}
			if selected, exists := targets[carry.DecisionKey]; exists && selected != carry.Option {
				return nil, fmt.Errorf("carry chooses different options for Story decision %q", carry.DecisionKey)
			}
			targets[carry.DecisionKey] = carry.Option
			carries = append(carries, carry)
		}
	}
	slices.SortFunc(carries, func(left, right *genhighbay.QuestionCarry) int {
		return cmp.Compare(left.Previous.QuestionID, right.Previous.QuestionID)
	})
	return carries, nil
}

// questionAnswerForCarry reads the newest recorded answer for an exact
// question ID, including an earlier answer still waiting for review.
func (record storedChangeCard) questionAnswerForCarry(prior storedRevision, id string) *genhighbay.RecordedQuestionAnswer {
	card := prior.card
	if question := questionByID(card.Ambiguities, id); question != nil && record.answers != nil {
		if answer := record.answers.answers[id]; answer != "" && answer != record.card.Answers[id] {
			return &genhighbay.RecordedQuestionAnswer{
				Source:  &genhighbay.ChangeRevision{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision},
				Summary: card.Summary, QuestionID: id, Question: question.Question, Answer: answer,
			}
		}
	}
	if question := questionByID(record.card.Ambiguities, id); question != nil {
		if answer := record.card.Answers[id]; answer != "" {
			return &genhighbay.RecordedQuestionAnswer{
				Source:  &genhighbay.ChangeRevision{ChangeID: record.card.ChangeID, RequestRevision: record.card.RequestRevision},
				Summary: record.card.Summary, QuestionID: id, Question: question.Question, Answer: answer,
			}
		}
	}
	if review := record.earlierQuestionReview(id); review != nil {
		return review.Previous
	}
	if card.Status != StatusConfirmed {
		if carry := carriedQuestion(card.QuestionCarries, id); carry != nil {
			return carry.Previous
		}
	}
	return nil
}

// questionCarryOption reads the exact commitment in the evaluated Story.
// A structurally different option still requires the Architect to implement it.
func questionCarryOption(
	evaluated *designeval.SystemEvaluation, carry *genhighbay.QuestionCarry,
) *genhighbay.StudioDecisionOption {
	if evaluated == nil {
		return nil
	}
	return carriedDecisionOption(evaluated.Decisions, carry)
}

// carriedDecisionOption identifies the implemented commitment in the evaluated Story.
func carriedDecisionOption(decisions []*genhighbay.StudioDecision, carry *genhighbay.QuestionCarry) *genhighbay.StudioDecisionOption {
	decision := findDecision(decisions, carry.DecisionKey)
	if decision == nil {
		return nil
	}
	option := findDecisionOption(decision.Options, carry.Option)
	if option == nil || option.Draft || !option.NoStructuralChange || option.Commitment == nil || *option.Commitment == "" {
		return nil
	}
	return option
}

// carriedQuestion finds the recorded source of an earlier question carried into a Story.
func carriedQuestion(carries []*genhighbay.QuestionCarry, questionID string) *genhighbay.QuestionCarry {
	for _, carry := range carries {
		if carry.Previous.QuestionID == questionID {
			return carry
		}
	}
	return nil
}

// validateSavedQuestionCarries checks that each carried answer names
// an earlier question and a Story option on this change.
func validateSavedQuestionCarries(changeID string, carries []*genhighbay.QuestionCarry) error {
	for _, carry := range carries {
		if carry == nil || carry.Previous == nil || carry.Previous.Source == nil ||
			carry.Previous.Source.ChangeID != changeID ||
			!cardFileDigestPattern.MatchString(carry.Previous.Source.RequestRevision) ||
			carry.Previous.QuestionID == "" || carry.Previous.Answer == "" || carry.DecisionKey == "" || carry.Option == "" {
			return errors.New("invalid earlier answer carried into a Story")
		}
	}
	return nil
}
