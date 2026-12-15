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
		{Story: "Incidents", Key: "refund", Scenario: "refund", Hook: "Refund", QuestionIDs: []string{"tax"}, ExampleIDs: []string{"check_01"}},
		{Story: "Incidents", Key: "tax-boundary", Scenario: "tax_boundary", Hook: "TaxBoundary", QuestionIDs: []string{"tax"}},
	}
	for _, tc := range []struct {
		name string
		rows []*genhighbay.TestCoverageStatement

		want string
	}{
		{name: "not stated", rows: []*genhighbay.TestCoverageStatement{}},
		{name: "question", rows: []*genhighbay.TestCoverageStatement{row("refund", q, nil)}},
		{name: "example", rows: []*genhighbay.TestCoverageStatement{row("refund", nil, e)}},
		{name: "many scenarios per requirement", rows: []*genhighbay.TestCoverageStatement{row("refund", q, e), row("tax_boundary", q, nil)}},
		{name: "studio flow examples with empty card examples and shared local key", rows: []*genhighbay.TestCoverageStatement{
			row("flow_a", nil, []genhighbay.TestCoverageReference{"happy_path", "only_a"}),
			row("flow_b", nil, []genhighbay.TestCoverageReference{"happy_path", "only_b"}),
		}},
		{name: "studio flow question", rows: []*genhighbay.TestCoverageStatement{row("flow_a", q, nil)}},
		{name: "cross-flow question rejected", rows: []*genhighbay.TestCoverageStatement{
			row("flow_b", q, nil),
		}, want: `question "tax" outside`},
		{name: "cross-flow example rejected", rows: []*genhighbay.TestCoverageStatement{
			row("flow_a", nil, []genhighbay.TestCoverageReference{"only_b"}),
		}, want: `example "only_b" outside`},
		{name: "extra scenario cannot claim flow-scoped example", rows: []*genhighbay.TestCoverageStatement{
			row("extra_boundary", nil, []genhighbay.TestCoverageReference{"only_a"}),
		}, want: `example "only_a" outside`},
		{name: "unknown question", rows: []*genhighbay.TestCoverageStatement{row("refund", []genhighbay.TestCoverageReference{"other"}, nil)}, want: `question "other" outside`},
		{name: "unknown example", rows: []*genhighbay.TestCoverageStatement{row("refund", nil, []genhighbay.TestCoverageReference{"other"})}, want: `example "other" outside`},
		{name: "duplicate scenario", rows: []*genhighbay.TestCoverageStatement{row("refund", q, nil), row("refund", nil, e)}, want: "more than one"},
		{name: "duplicate question", rows: []*genhighbay.TestCoverageStatement{row("refund", []genhighbay.TestCoverageReference{"tax", "tax"}, nil)}, want: `repeats question "tax"`},
		{name: "duplicate example", rows: []*genhighbay.TestCoverageStatement{row("refund", nil, []genhighbay.TestCoverageReference{"check_01", "check_01"})}, want: `repeats example "check_01"`},
		{name: "duplicate flow example", rows: []*genhighbay.TestCoverageStatement{row("flow_a", nil, []genhighbay.TestCoverageReference{"happy_path", "happy_path"})}, want: `repeats example "happy_path"`},
		{name: "no requirement", rows: []*genhighbay.TestCoverageStatement{row("refund", nil, nil)}, want: "no question or example"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCoverageReferences(tc.rows, CandidatesFor(storyScenarios,
				[]*genhighbay.ConfirmedAnswer{{ID: "tax", Question: "Does the limit include tax?", Answer: "No"}}))
			if tc.want != "" {
				assert.ErrorContains(t, err, tc.want)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}
