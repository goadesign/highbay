// This file checks that Studio supplies Model the participants and order of each path.
package designeval

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/model/mdl"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestStudioDiagramViewsKeepCausalPathsSeparate checks a repeated call, a
// simultaneous local note, and an alternate path with no example.
func TestStudioDiagramViewsKeepCausalPathsSeparate(t *testing.T) {
	t.Parallel()
	const model = `{
	  "name":"Order tracking",
	  "model":{
	    "people":[{"id":"p","key":"operator","name":"Operator","relationships":[
	      {"id":"r","key":"look_up","sourceId":"p","destinationId":"n","description":"Looks up an order","interactionStyle":"Synchronous"}
	    ]}],
	    "softwareSystems":[{"id":"s","name":"Orders","containers":[
	      {"id":"n","key":"orders","name":"Order service"},
	      {"id":"u","key":"unrelated","name":"Unrelated service"}
	    ]}]
	  },
	  "views":{
	    "systemContextViews":[{"key":"overview","title":"System context","softwareSystemId":"s","elements":[{"id":"p"},{"id":"s"}]}],
	    "containerViews":[{"key":"services","title":"Services","softwareSystemId":"s","elements":[{"id":"n"},{"id":"u"}]}]
	  }
	}`
	flow := &genhighbay.StudioFlowItem{
		Key: "tracking", Title: "Track an order",
		Steps: []*genhighbay.StudioFlowStepItem{
			{Key: "read", Summary: "The operator looks up an order."},
			{Key: "log", Summary: "The service records the request."},
			{Key: "retry", Summary: "The operator retries the lookup."},
			{Key: "offline", Summary: "The operator sees that orders are unavailable.", ActorKey: new("operator")},
		},
		Branches: []*genhighbay.StudioFlowBranchItem{{Label: "Orders unavailable", StepKeys: []string{"offline"}}},
		Examples: []*genhighbay.StudioFlowExampleItem{
			{Key: "tracking_succeeds", StepValues: map[string]string{"log": "Lookup recorded"}},
			{Key: "tracking_unavailable", StepValues: map[string]string{"offline": "Orders service unavailable"}},
		},
	}
	read := &genhighbay.TraceStepCueItem{StepKey: "read", C4EdgeKeys: []string{"look_up"}}
	log := &genhighbay.TraceStepCueItem{StepKey: "log", ContainerKey: new("orders")}
	retry := &genhighbay.TraceStepCueItem{StepKey: "retry", C4EdgeKeys: []string{"look_up"}}
	offline := &genhighbay.TraceStepCueItem{StepKey: "offline"}
	const layout = `{"services":{"orders":{"x":12,"y":34}}}`
	snapshot := &genhighbay.StudioSnapshotResult{
		SubjectKind: "proposal", ComparedWith: "base_commit", ModelJSON: model, LayoutJSON: layout,
		Flows:   []*genhighbay.StudioFlowItem{flow},
		Changes: []*genhighbay.StudioChangeItem{{Kind: "step", Key: "log", ParentKey: &flow.Key, Change: "added"}},
		TraceTicks: []*genhighbay.TraceTickItem{
			{FlowKey: flow.Key, TickIndex: 0, Steps: []*genhighbay.TraceStepCueItem{read, log}},
			{FlowKey: flow.Key, TickIndex: 1, Steps: []*genhighbay.TraceStepCueItem{retry}},
			{FlowKey: flow.Key, TickIndex: 0, BranchLabel: &flow.Branches[0].Label, Steps: []*genhighbay.TraceStepCueItem{offline}},
			{FlowKey: flow.Key, TickIndex: 0, ExampleKey: new("ordered"), Steps: []*genhighbay.TraceStepCueItem{read, log}},
		},
	}
	require.NoError(t, PopulateStudioDiagramViews(snapshot))
	require.Len(t, snapshot.SystemContextViews, 1)
	require.Len(t, snapshot.ServicesViews, 1)
	assert.Equal(t, "overview", snapshot.SystemContextViews[0].ViewKey)
	assert.Equal(t, "services", snapshot.ServicesViews[0].ViewKey)
	assert.Equal(t, layout, snapshot.LayoutJSON)
	assert.Nil(t, flow.DiagramViewKey, "the saved Flow keeps its authored data")
	assert.Nil(t, flow.Branches[0].DiagramViewKey, "the saved branch keeps its authored data")

	var rendered mdl.Design
	require.NoError(t, json.Unmarshal([]byte(snapshot.ModelJSON), &rendered))
	require.Len(t, rendered.Views.DynamicViews, 2)
	trunkIndex := slices.IndexFunc(rendered.Views.DynamicViews, func(view *mdl.DynamicView) bool {
		return studioValue(snapshot.Flows[0].DiagramViewKey) == view.Key
	})
	branchIndex := slices.IndexFunc(rendered.Views.DynamicViews, func(view *mdl.DynamicView) bool {
		return studioValue(snapshot.Flows[0].Branches[0].DiagramViewKey) == view.Key
	})
	require.NotEqual(t, -1, trunkIndex)
	require.NotEqual(t, -1, branchIndex)
	trunk, branch := rendered.Views.DynamicViews[trunkIndex], rendered.Views.DynamicViews[branchIndex]
	assert.Nil(t, snapshot.Flows[0].Examples[0].BranchLabel)
	assert.Equal(t, &trunk.Key, snapshot.Flows[0].Examples[0].DiagramViewKey)
	assert.Equal(t, &flow.Branches[0].Label, snapshot.Flows[0].Examples[1].BranchLabel)
	assert.Equal(t, &branch.Key, snapshot.Flows[0].Examples[1].DiagramViewKey)
	assert.Equal(t, []*mdl.RelationshipView{{ID: "r", Order: "1"}, {ID: "r", Order: "2"}}, trunk.RelationshipViews)
	assert.Equal(t, []*mdl.DynamicViewNote{{ElementID: "n", Order: "1", Text: flow.Steps[1].Summary}}, trunk.Notes)
	assert.Empty(t, branch.RelationshipViews)
	assert.Equal(t, []*mdl.DynamicViewNote{{ElementID: "p", Order: "1", Text: flow.Steps[3].Summary}}, branch.Notes)

	require.Len(t, rendered.Views.ContainerViews, 2)
	proposalIndex := slices.IndexFunc(rendered.Views.ContainerViews, func(view *mdl.ContainerView) bool {
		return studioValue(snapshot.ProposalViewKey) == view.Key
	})
	require.NotEqual(t, -1, proposalIndex)
	proposal := rendered.Views.ContainerViews[proposalIndex]
	assert.ElementsMatch(t, []*mdl.ElementView{{ID: "n"}, {ID: "p"}}, proposal.ElementViews)
	assert.Equal(t, []*mdl.RelationshipView{{ID: "r"}}, proposal.RelationshipViews)
}
