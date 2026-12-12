// This file validates the relationships the writer states, not assertion meaning.
package testwriter

import (
	"fmt"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// CoverageCandidates are the question and example IDs the test writer may
// claim for one scenario: exactly the IDs the assignment lists for it.
type CoverageCandidates struct {
	// Questions lists candidate question IDs for the scenario.
	Questions []genhighbay.TestCoverageReference
	// Examples lists candidate Example IDs for the scenario.
	Examples []genhighbay.TestCoverageReference
}

// CandidatesFor derives each scenario's candidate coverage IDs from one
// built agreement's basis. On a Studio build, a scenario's questions are the
// confirmed answers whose Decision is anchored to its flow and its examples
// are the flow's declared Examples. On a build without a system design there
// is no structural link, so every answer and example is a candidate for
// every scenario. The writer chooses from these lists; nothing derives a
// claim the writer did not make.
func CandidatesFor(
	scenarios []designeval.StoryScenario,
	answers []*genhighbay.ConfirmedAnswer,
	examples []*genhighbay.AcceptanceExample,
	studio bool,
) map[string]CoverageCandidates {
	allQuestions := make([]genhighbay.TestCoverageReference, len(answers))
	for i, answer := range answers {
		allQuestions[i] = genhighbay.TestCoverageReference(answer.ID)
	}
	allExamples := make([]genhighbay.TestCoverageReference, len(examples))
	for i, example := range examples {
		allExamples[i] = genhighbay.TestCoverageReference(example.ID)
	}
	out := make(map[string]CoverageCandidates, len(scenarios))
	for _, scenario := range scenarios {
		if !studio {
			out[scenario.Scenario] = CoverageCandidates{
				Questions: slices.Clone(allQuestions),
				Examples:  slices.Clone(allExamples),
			}
			continue
		}
		anchored := make(map[genhighbay.TestCoverageReference]bool, len(scenario.QuestionIDs))
		for _, id := range scenario.QuestionIDs {
			anchored[genhighbay.TestCoverageReference(id)] = true
		}
		questions := make([]genhighbay.TestCoverageReference, 0, len(scenario.QuestionIDs))
		for _, id := range allQuestions {
			if anchored[id] {
				questions = append(questions, id)
			}
		}
		flowExamples := make([]genhighbay.TestCoverageReference, len(scenario.ExampleIDs))
		for i, id := range scenario.ExampleIDs {
			flowExamples[i] = genhighbay.TestCoverageReference(id)
		}
		out[scenario.Scenario] = CoverageCandidates{Questions: questions, Examples: flowExamples}
	}
	return out
}

// ValidateCoverageReferences checks every statement against one scenario's
// candidate IDs. A statement may claim only IDs listed for its scenario;
// nothing is claimed unless the writer picks it. The caller owns structural
// decoding; empty statements are valid. Scenario existence in the generated
// program is checked separately by the checker.
func ValidateCoverageReferences(
	statements []*genhighbay.TestCoverageStatement,
	candidates map[string]CoverageCandidates,
) error {
	scenarios := make(map[genhighbay.TestCoverageReference]bool, len(statements))
	for _, statement := range statements {
		if scenarios[statement.Scenario] {
			return fmt.Errorf("scenario %q has more than one coverage statement", statement.Scenario)
		}
		scenarios[statement.Scenario] = true
		if len(statement.QuestionIds)+len(statement.ExampleIds) == 0 {
			return fmt.Errorf("scenario %q states no question or example reference", statement.Scenario)
		}
		allowed := candidates[string(statement.Scenario)]
		questions := make(map[genhighbay.TestCoverageReference]bool, len(allowed.Questions))
		for _, id := range allowed.Questions {
			questions[id] = true
		}
		examples := make(map[genhighbay.TestCoverageReference]bool, len(allowed.Examples))
		for _, id := range allowed.Examples {
			examples[id] = true
		}
		seenQuestions := make(map[genhighbay.TestCoverageReference]bool, len(statement.QuestionIds))
		for _, id := range statement.QuestionIds {
			if !questions[id] {
				return fmt.Errorf("scenario %q names question %q outside its candidate question IDs in the assignment", statement.Scenario, id)
			}
			if seenQuestions[id] {
				return fmt.Errorf("scenario %q repeats question %q", statement.Scenario, id)
			}
			seenQuestions[id] = true
		}
		seenExamples := make(map[genhighbay.TestCoverageReference]bool, len(statement.ExampleIds))
		for _, id := range statement.ExampleIds {
			if !examples[id] {
				return fmt.Errorf("scenario %q names example %q outside its candidate Example IDs in the assignment", statement.Scenario, id)
			}
			if seenExamples[id] {
				return fmt.Errorf("scenario %q repeats example %q", statement.Scenario, id)
			}
			seenExamples[id] = true
		}
	}
	return nil
}
