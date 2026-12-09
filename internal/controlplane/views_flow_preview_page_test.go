// This file checks the evaluated flow shown when a person opens a trace or its preview.
package controlplane

import (
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/require"
)

// TestViewsPageOpensAndPreviewsAvailableTrace checks an unqualified Walk link
// and keeps the example's parallel work separate from an alternate outcome.
func TestViewsPageOpensAndPreviewsAvailableTrace(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	evaluation := baseStudioSystemEval()
	flow := evaluation.Flows[0]
	trigger, outcome := flow.Steps[0], flow.Steps[1]
	one, two, refused := *outcome, *outcome, *outcome
	one.Key, one.Summary, one.IsOutcome, one.After = "check_count", "Check the count", false, []string{trigger.Key}
	two.Key, two.Summary, two.IsOutcome, two.After = "check_budget", "Check the budget", false, []string{trigger.Key}
	outcome.After = []string{one.Key, two.Key}
	refused.Key, refused.Summary, refused.BranchLabel = "hold", "Hold the order", new("Check fails")
	flow.Steps = []*genhighbay.StudioFlowStep{trigger, &one, &two, outcome, &refused}
	flow.Branches = []*genhighbay.StudioFlowBranch{{Label: *refused.BranchLabel, StepKeys: []string{refused.Key}}}
	flow.Examples = []*genhighbay.StudioFlowExample{{
		Key: "both_pass", Title: "Both checks pass", Input: "The order arrived.", Expect: "The order is placed.",
		VerificationKind: "deterministic", StepValues: map[string]string{},
	}}
	// The saved evaluation provides an example trace and a separate alternate trace.
	exampleKey := &flow.Examples[0].Key
	cue := func(step *genhighbay.StudioFlowStep) *genhighbay.TraceStepCue {
		return &genhighbay.TraceStepCue{StepKey: step.Key, C4EdgeKeys: []string{}}
	}
	evaluation.TraceTicks = []*genhighbay.TraceTick{
		{FlowKey: flow.Key, TickIndex: 0, ExampleKey: exampleKey, Steps: []*genhighbay.TraceStepCue{cue(trigger)}},
		{FlowKey: flow.Key, TickIndex: 1, ExampleKey: exampleKey, Steps: []*genhighbay.TraceStepCue{cue(&one), cue(&two)}},
		{FlowKey: flow.Key, TickIndex: 2, ExampleKey: exampleKey, Steps: []*genhighbay.TraceStepCue{cue(outcome)}},
		{FlowKey: flow.Key, TickIndex: 0, BranchLabel: refused.BranchLabel, Steps: []*genhighbay.TraceStepCue{cue(trigger)}},
		{FlowKey: flow.Key, TickIndex: 1, BranchLabel: refused.BranchLabel, Steps: []*genhighbay.TraceStepCue{cue(&refused)}},
	}
	op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("d", 32), "flow-preview", evaluation)
	card, err := proposeWithBriefFixture(t, cp, asCaller(pageOwner, CallerGuide), "Check the count and budget before placing the order.", &genhighbay.ProposeChangePayload{
		ChangeID:         "check-order",
		StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	server := startPageServer(t, cp)
	runPageScript(t, server, map[string]any{"change": card.ChangeID, "revision": card.RequestRevision, "flow": flow.Key}, `
const subject = "?change=" + input.change + "&revision=" + input.revision;
const walk = await openPage(origin, { link: input.link, search: subject + "&walk=flow&flow=" + input.flow });
await until(() => walk.$(".walk-steps"), "the direct Walk link did not open");
expect(walk.text(".walk-case").includes("The order is placed.") && walk.text(".walk-steps").includes("Check the count"),
  "the direct Walk link omitted the available trace");
const overview = await openPage(origin, { search: subject + "&view=overview&flow=" + input.flow, storage: walk.win.localStorage });
const lane = await until(() => overview.$(".overview-lane"), "the flow preview did not open");
const parallel = lane.querySelector('[aria-label="Steps that run in parallel"]');
expect(parallel?.children.length === 2 && parallel.textContent.includes("Check the count") && parallel.textContent.includes("Check the budget"),
  "the preview did not group parallel steps together");
expect(!lane.textContent.includes("Hold the order"), "the preview mixed in the alternate outcome");
expect(lane.querySelectorAll(".overview-next").length === 0 && lane.textContent.includes("After Check the count and Check the budget"),
  "the preview showed a single sequential dependency for a fork or join");
overview.close();
walk.close();
`)
}
