// This file validates the relationships the writer states, not assertion meaning.
package testwriter

import (
	"fmt"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// ValidateCoverageReferences checks cross-field references against one built
// agreement. The caller owns structural decoding; empty statements are valid.
// Scenario existence is checked against the program listed by Checker.Check.
//
// Each statement's example_ids may reference card-level examples[].id OR
// flow-level ExampleIDs declared on that statement's own Story scenario (scoped
// per scenario so two flows sharing a local example key never collide and
// cross-flow foreign example keys are rejected).
func ValidateCoverageReferences(
	statements []*genhighbay.TestCoverageStatement,
	answers []*genhighbay.ConfirmedAnswer,
	examples []*genhighbay.AcceptanceExample,
	storyScenarios []designeval.StoryScenario,
) error {
	questions := make(map[genhighbay.TestCoverageReference]bool, len(answers))
	for _, answer := range answers {
		questions[genhighbay.TestCoverageReference(answer.ID)] = true
	}
	cardExamples := make(map[genhighbay.TestCoverageReference]bool, len(examples))
	for _, example := range examples {
		cardExamples[genhighbay.TestCoverageReference(example.ID)] = true
	}
	scenarioExamples := make(map[genhighbay.TestCoverageReference]map[genhighbay.TestCoverageReference]bool, len(storyScenarios))
	for _, sc := range storyScenarios {
		if len(sc.ExampleIDs) == 0 {
			continue
		}
		allowed := make(map[genhighbay.TestCoverageReference]bool, len(sc.ExampleIDs))
		for _, id := range sc.ExampleIDs {
			allowed[genhighbay.TestCoverageReference(id)] = true
		}
		scenarioExamples[genhighbay.TestCoverageReference(sc.Scenario)] = allowed
	}
	scenarios := make(map[genhighbay.TestCoverageReference]bool, len(statements))
	for _, statement := range statements {
		if scenarios[statement.Scenario] {
			return fmt.Errorf("scenario %q has more than one coverage statement", statement.Scenario)
		}
		scenarios[statement.Scenario] = true
		if len(statement.QuestionIds)+len(statement.ExampleIds) == 0 {
			return fmt.Errorf("scenario %q states no question or example reference", statement.Scenario)
		}
		seenQuestions := make(map[genhighbay.TestCoverageReference]bool, len(statement.QuestionIds))
		for _, id := range statement.QuestionIds {
			if !questions[id] {
				return fmt.Errorf("scenario %q names question %q outside the built agreement", statement.Scenario, id)
			}
			if seenQuestions[id] {
				return fmt.Errorf("scenario %q repeats question %q", statement.Scenario, id)
			}
			seenQuestions[id] = true
		}
		flowExamples := scenarioExamples[statement.Scenario]
		seenExamples := make(map[genhighbay.TestCoverageReference]bool, len(statement.ExampleIds))
		for _, id := range statement.ExampleIds {
			if !cardExamples[id] && !flowExamples[id] {
				return fmt.Errorf("scenario %q names example %q outside the built agreement", statement.Scenario, id)
			}
			if seenExamples[id] {
				return fmt.Errorf("scenario %q repeats example %q", statement.Scenario, id)
			}
			seenExamples[id] = true
		}
	}
	return nil
}
