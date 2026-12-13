// This file checks stated relationships without compiling or interpreting tests.
package testwriter

import (
	"testing"

	"github.com/stretchr/testify/assert"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// TestCoverageReferences checks membership and multiplicity at their pure owner.
func TestCoverageReferences(t *testing.T) {
	row := func(scenario string, questions, examples []genhighbay.TestCoverageReference) *genhighbay.TestCoverageStatement {
		return &genhighbay.TestCoverageStatement{Scenario: genhighbay.TestCoverageReference(scenario),
			QuestionIds: questions, ExampleIds: examples, Explanation: "The test exercises the stated interaction."}
	}
	q, e := []genhighbay.TestCoverageReference{"tax"}, []genhighbay.TestCoverageReference{"check_01"}
	storyScenarios := []designeval.StoryScenario{
		{Story: "Incidents", Key: "flow-a", Scenario: "flow_a", Hook: "FlowA", ExampleIDs: []string{"happy_path", "only_a"}, QuestionIDs: []string{"tax"}},
		{Story: "Incidents", Key: "flow-b", Scenario: "flow_b", Hook: "FlowB", ExampleIDs: []string{"happy_path", "only_b"}},
		{Story: "Incidents", Key: "refund", Scenario: "refund", Hook: "Refund"},
		{Story: "Incidents", Key: "tax-boundary", Scenario: "tax_boundary", Hook: "TaxBoundary"},
	}
	for _, tc := range []struct {
		name     string
		rows     []*genhighbay.TestCoverageStatement
		examples []*genhighbay.AcceptanceExample
		studio   bool
		want     string
	}{
		{name: "not stated", rows: []*genhighbay.TestCoverageStatement{}, examples: []*genhighbay.AcceptanceExample{{ID: "check_01"}}},
		{name: "question", rows: []*genhighbay.TestCoverageStatement{row("refund", q, nil)}, examples: []*genhighbay.AcceptanceExample{{ID: "check_01"}}},
		{name: "example", rows: []*genhighbay.TestCoverageStatement{row("refund", nil, e)}, examples: []*genhighbay.AcceptanceExample{{ID: "check_01"}}},
		{name: "many scenarios per requirement", rows: []*genhighbay.TestCoverageStatement{row("refund", q, e), row("tax_boundary", q, nil)}, examples: []*genhighbay.AcceptanceExample{{ID: "check_01"}}},
		{name: "studio flow examples with empty card examples and shared local key", studio: true, rows: []*genhighbay.TestCoverageStatement{
			row("flow_a", nil, []genhighbay.TestCoverageReference{"happy_path", "only_a"}),
			row("flow_b", nil, []genhighbay.TestCoverageReference{"happy_path", "only_b"}),
		}},
		{name: "studio flow question", studio: true, rows: []*genhighbay.TestCoverageStatement{row("flow_a", q, nil)}},
		{name: "cross-flow question rejected", studio: true, rows: []*genhighbay.TestCoverageStatement{
			row("flow_b", q, nil),
		}, want: `question "tax" outside`},
		{name: "cross-flow example rejected", studio: true, rows: []*genhighbay.TestCoverageStatement{
			row("flow_a", nil, []genhighbay.TestCoverageReference{"only_b"}),
		}, want: `example "only_b" outside`},
		{name: "extra scenario cannot claim flow-scoped example", studio: true, rows: []*genhighbay.TestCoverageStatement{
			row("extra_boundary", nil, []genhighbay.TestCoverageReference{"only_a"}),
		}, want: `example "only_a" outside`},
		{name: "unknown question", rows: []*genhighbay.TestCoverageStatement{row("refund", []genhighbay.TestCoverageReference{"other"}, nil)}, examples: []*genhighbay.AcceptanceExample{{ID: "check_01"}}, want: `question "other" outside`},
		{name: "unknown example", rows: []*genhighbay.TestCoverageStatement{row("refund", nil, []genhighbay.TestCoverageReference{"other"})}, examples: []*genhighbay.AcceptanceExample{{ID: "check_01"}}, want: `example "other" outside`},
		{name: "duplicate scenario", rows: []*genhighbay.TestCoverageStatement{row("refund", q, nil), row("refund", nil, e)}, examples: []*genhighbay.AcceptanceExample{{ID: "check_01"}}, want: "more than one"},
		{name: "duplicate question", rows: []*genhighbay.TestCoverageStatement{row("refund", []genhighbay.TestCoverageReference{"tax", "tax"}, nil)}, examples: []*genhighbay.AcceptanceExample{{ID: "check_01"}}, want: `repeats question "tax"`},
		{name: "duplicate example", rows: []*genhighbay.TestCoverageStatement{row("refund", nil, []genhighbay.TestCoverageReference{"check_01", "check_01"})}, examples: []*genhighbay.AcceptanceExample{{ID: "check_01"}}, want: `repeats example "check_01"`},
		{name: "duplicate flow example", studio: true, rows: []*genhighbay.TestCoverageStatement{row("flow_a", nil, []genhighbay.TestCoverageReference{"happy_path", "happy_path"})}, want: `repeats example "happy_path"`},
		{name: "no requirement", rows: []*genhighbay.TestCoverageStatement{row("refund", nil, nil)}, examples: []*genhighbay.AcceptanceExample{{ID: "check_01"}}, want: "no question or example"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCoverageReferences(tc.rows, CandidatesFor(storyScenarios,
				[]*genhighbay.ConfirmedAnswer{{ID: "tax", Question: "Does the limit include tax?", Answer: "No"}},
				tc.examples, tc.studio))
			if tc.want != "" {
				assert.ErrorContains(t, err, tc.want)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}
