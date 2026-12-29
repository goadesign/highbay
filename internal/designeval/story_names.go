// This file names the tests a Story requires without generating anything.
package designeval

import (
	"fmt"
	"slices"
	"strings"

	"goa.design/goa/v3/codegen"
)

// storyFlowError reports a complete flow that cannot name its test, or whose
// example IDs are unusable. Its text quotes only flow keys, story names and
// example IDs from the design, so the design's author can read it whole.
// mapStoryFlows is its only constructor.
type storyFlowError struct {
	// err names the flows and the scenario, hook or example ID involved.
	err error
}

// StoryScenarios returns, in declaration order, the scenario and hook method
// the Story table (StoryTests) declares for each complete flow of stories, and
// the incomplete flows it leaves out. A flow's key maps to its scenario with
// Goa's codegen.SnakeCase and to its hook method with codegen.Goify(scenario,
// true); the scenario's description is the flow's title, or its key when the
// title is blank. It applies the same rule and the same collision check as
// StoryTests, because both call mapStoryFlows, so a caller that shows the
// required tests names exactly what generation will require. It runs nothing
// and reads no files. An error names two complete flows that map to the same
// scenario or hook, a flow whose key maps to an empty name, or a flow with
// blank or duplicate example IDs; StoryTests refuses the same stories.
func StoryScenarios(stories []StorySummary) ([]StoryScenario, []StoryDraft, error) {
	included, excluded, _, err := mapStoryFlows(stories)
	return included, excluded, err
}

// mapStoryFlows maps observed Story summaries into included scenarios,
// excluded drafts, and the Story table's rows. It rejects any two complete
// flows whose keys map to the same scenario name or hook method, naming both
// source flows, as well as blank or repeated example IDs within one flow.
func mapStoryFlows(stories []StorySummary) ([]StoryScenario, []StoryDraft, []storyScenarioSpec, error) {
	var (
		included []StoryScenario
		excluded []StoryDraft
		specs    []storyScenarioSpec
	)
	byScenario := make(map[string]StoryScenario)
	byHook := make(map[string]StoryScenario)
	for _, st := range stories {
		for _, flow := range st.Flows {
			if !flow.Complete {
				excluded = append(excluded, StoryDraft{
					Story: st.Name,
					Key:   flow.Key,
				})
				continue
			}
			scenario := codegen.SnakeCase(flow.Key)
			hook := codegen.Goify(scenario, true)
			if scenario == "" || hook == "" {
				return nil, nil, nil, &storyFlowError{fmt.Errorf(
					"story flow %q in story %q has an empty scenario name",
					flow.Key, st.Name,
				)}
			}
			if prev, dup := byScenario[scenario]; dup {
				return nil, nil, nil, &storyFlowError{fmt.Errorf(
					"story flow %q in story %q and flow %q in story %q both map to scenario %q",
					prev.Key, prev.Story, flow.Key, st.Name, scenario,
				)}
			}
			if prev, dup := byHook[hook]; dup {
				return nil, nil, nil, &storyFlowError{fmt.Errorf(
					"story flow %q in story %q and flow %q in story %q both map to hook %q",
					prev.Key, prev.Story, flow.Key, st.Name, hook,
				)}
			}
			desc := flow.Title
			if desc == "" {
				desc = flow.Key
			}
			seenExampleIDs := make(map[string]bool, len(flow.ExampleIDs))
			for _, id := range flow.ExampleIDs {
				if strings.TrimSpace(id) == "" {
					return nil, nil, nil, &storyFlowError{fmt.Errorf(
						"story flow %q in story %q has a blank example ID",
						flow.Key, st.Name,
					)}
				}
				if seenExampleIDs[id] {
					return nil, nil, nil, &storyFlowError{fmt.Errorf(
						"story flow %q in story %q repeats example ID %q",
						flow.Key, st.Name, id,
					)}
				}
				seenExampleIDs[id] = true
			}
			item := StoryScenario{
				Story:       st.Name,
				Key:         flow.Key,
				Scenario:    scenario,
				Hook:        hook,
				ExampleIDs:  slices.Clone(flow.ExampleIDs),
				QuestionIDs: slices.Clone(flow.DecisionKeys),
			}
			byScenario[scenario] = item
			byHook[hook] = item
			included = append(included, item)
			specs = append(specs, storyScenarioSpec{
				name:        scenario,
				description: desc,
				flowKey:     flow.Key,
				exampleIDs:  flow.ExampleIDs,
			})
		}
	}
	return included, excluded, specs, nil
}

// Error returns the text that names the flows.
func (e *storyFlowError) Error() string { return e.err.Error() }

// Unwrap preserves the original cause.
func (e *storyFlowError) Unwrap() error { return e.err }
