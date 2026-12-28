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
	    "people":[
	      {"id":"p","key":"operator","name":"Operator","relationships":[
	        {"id":"r","key":"look_up","sourceId":"p","destinationId":"n","description":"Looks up an order","interactionStyle":"Synchronous"},
	        {"id":"rs","key":"uses_orders","sourceId":"p","destinationId":"s","description":"Uses Orders"},
	        {"id":"rb","key":"audits","sourceId":"p","destinationId":"db","description":"Audits order history"}
	      ]},
	      {"id":"a","key":"auditor","name":"Auditor","relationships":[
	        {"id":"ra","key":"audits_system","sourceId":"a","destinationId":"s","description":"Audits Orders"}
	      ]},
	      {"id":"v","key":"visitor","name":"Visitor","relationships":[
	        {"id":"rv","key":"visits_system","sourceId":"v","destinationId":"s","description":"Visits Orders"}
	      ]}
	    ],
	    "softwareSystems":[{"id":"s","key":"system","name":"Orders","containers":[
      {"id":"n","key":"orders","name":"Order service","serviceName":"orders","relationships":[
	        {"id":"rd","key":"stores","sourceId":"n","destinationId":"db","description":"Stores orders"}
	      ]},
	      {"id":"db","key":"history","name":"Order history"},
	      {"id":"u","key":"unrelated","name":"Unrelated service","relationships":[
	        {"id":"ru","key":"reads_history","sourceId":"u","destinationId":"db","description":"Reads order history"}
	      ]}
    ]},{"id":"supplier","key":"supplier","name":"Supplier","containers":[
      {"id":"depot","key":"depot","name":"Depot"}
    ]}]
	  },
	  "views":{
    "systemContextViews":[{"key":"overview","softwareSystemId":"s","elements":[{"id":"p"},{"id":"s"}]}],
    "systemLandscapeViews":[
      {"key":"z-region","title":"Order region","elements":[{"id":"s"},{"id":"supplier"}]},
      {"key":"supplier-only","elements":[{"id":"supplier"}]},
      {"key":"a-region","elements":[{"id":"s"}]}
    ],
	    "containerViews":[{"key":"services","title":"Services","softwareSystemId":"s","elements":[{"id":"n"},{"id":"u"}]}]
	  }
	}`
	flow := &genhighbay.StudioFlow{
		Key: "tracking", Title: "Track an order", Story: "Order tracking",
		Steps: []*genhighbay.StudioFlowStep{
			{Key: "read", Summary: "The operator looks up an order."},
			{Key: "log", Summary: "The service records the request."},
			{Key: "retry", Summary: "The operator retries the lookup."},
			{Key: "offline", Summary: "The operator sees that orders are unavailable.", ActorKey: new("operator")},
			{Key: "late", Summary: "The operator sees that the order is late.", ActorKey: new("operator")},
			{Key: "draft_note", Summary: " \t"},
			{Key: "incomplete"},
		},
		Branches: []*genhighbay.StudioFlowBranch{
			{Label: "Orders unavailable", StepKeys: []string{"offline"}},
			{Label: "Order late", StepKeys: []string{"late", "draft_note"}},
			{Label: "Incomplete", StepKeys: []string{"incomplete"}},
		},
		Examples: []*genhighbay.StudioFlowExample{
			{Key: "tracking_succeeds", StepValues: map[string]string{"log": "Lookup recorded"}},
			{Key: "tracking_unavailable", StepValues: map[string]string{"offline": "Orders service unavailable"}},
		},
	}
	read := &genhighbay.TraceStepCue{StepKey: "read", C4EdgeKeys: []string{"look_up"}}
	log := &genhighbay.TraceStepCue{StepKey: "log", ContainerKey: new("orders")}
	retry := &genhighbay.TraceStepCue{StepKey: "retry", C4EdgeKeys: []string{"look_up"}}
	offline := &genhighbay.TraceStepCue{StepKey: "offline"}
	const layout = `{"services":{"orders":{"x":12,"y":34}}}`
	snapshot := &genhighbay.StudioSnapshot{
		SubjectKind: "proposal", ComparedWith: "base_commit", ModelJSON: model, LayoutJSON: layout,
		Flows: []*genhighbay.StudioFlow{flow},
		Changes: []*genhighbay.StudioChange{
			{Kind: "step", Key: "log", ParentKey: &flow.Key, Change: "added"},
			{Kind: "software_system", Key: "system", Change: "modified"},
			{Kind: "relationship", Key: "audits_system", Change: "modified"},
		},
		TraceTicks: []*genhighbay.TraceTick{
			{FlowKey: flow.Key, TickIndex: 0, Steps: []*genhighbay.TraceStepCue{read, log}},
			{FlowKey: flow.Key, TickIndex: 1, Steps: []*genhighbay.TraceStepCue{retry}},
			{FlowKey: flow.Key, TickIndex: 0, BranchLabel: &flow.Branches[0].Label, Steps: []*genhighbay.TraceStepCue{offline}},
			{FlowKey: flow.Key, TickIndex: 0, BranchLabel: &flow.Branches[1].Label, Steps: []*genhighbay.TraceStepCue{
				{StepKey: "late"}, {StepKey: "draft_note", ContainerKey: new("orders")},
			}},
			{FlowKey: flow.Key, TickIndex: 0, BranchLabel: &flow.Branches[2].Label, Steps: []*genhighbay.TraceStepCue{
				{StepKey: "incomplete", ContainerKey: new("orders")},
			}},
			{FlowKey: flow.Key, TickIndex: 0, ExampleKey: new("ordered"), Steps: []*genhighbay.TraceStepCue{read, log}},
		},
	}
	require.NoError(t, PopulateStudioDiagramViews(snapshot))
	assert.Equal(t, []*genhighbay.StudioModelView{{ViewKey: "overview"}}, snapshot.SystemContextViews)
	assert.Equal(t, []*genhighbay.StudioModelView{
		{ViewKey: "z-region", Title: new("Order region")},
		{ViewKey: "a-region"},
	}, snapshot.LandscapeViews)
	assert.Equal(t, []*genhighbay.StudioModelView{{ViewKey: "services", Title: new("Services")}}, snapshot.ServicesViews)
	assert.Equal(t, []string{flow.Key}, snapshot.ProposalFlowKeys)
	assert.Equal(t, layout, snapshot.LayoutJSON)
	assert.Nil(t, flow.DiagramViewKey, "the saved Flow keeps its authored data")
	assert.Nil(t, flow.Branches[0].DiagramViewKey, "the saved branch keeps its authored data")

	noModel := &genhighbay.StudioSnapshot{}
	require.NoError(t, PopulateStudioDiagramViews(noModel))
	assert.Equal(t, []*genhighbay.StudioModelView{}, noModel.LandscapeViews)

	var rendered mdl.Design
	require.NoError(t, json.Unmarshal([]byte(snapshot.ModelJSON), &rendered))
	assert.Len(t, rendered.Views.DynamicViews, 3)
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
	require.NotNil(t, snapshot.Flows[0].Branches[1].DiagramViewKey, "a path is available without an authored example")
	lateIndex := slices.IndexFunc(rendered.Views.DynamicViews, func(view *mdl.DynamicView) bool {
		return *snapshot.Flows[0].Branches[1].DiagramViewKey == view.Key
	})
	require.NotEqual(t, -1, lateIndex)
	assert.Equal(t, []*mdl.DynamicViewNote{
		{ElementID: "p", Order: "1", Text: flow.Steps[4].Summary},
	}, rendered.Views.DynamicViews[lateIndex].Notes)
	assert.Nil(t, snapshot.Flows[0].Branches[2].DiagramViewKey, "an unfinished path has no sequence")

	require.Len(t, rendered.Views.ContainerViews, 2)
	proposalIndex := slices.IndexFunc(rendered.Views.ContainerViews, func(view *mdl.ContainerView) bool {
		return studioValue(snapshot.ProposalViewKey) == view.Key
	})
	require.NotEqual(t, -1, proposalIndex)
	proposal := rendered.Views.ContainerViews[proposalIndex]
	assert.ElementsMatch(t, []*mdl.ElementView{{ID: "n"}, {ID: "p"}, {ID: "db"}}, proposal.ElementViews)
	assert.ElementsMatch(t, []*mdl.RelationshipView{{ID: "r"}, {ID: "rb"}, {ID: "rd"}}, proposal.RelationshipViews)
}

// TestStudioDiagramDefaultStylesAndSemanticTags verifies that PopulateStudioDiagramViews
// attaches default C4 role shapes/colors and infers semantic tags (External,
// State store, Event stream, Async) for untagged models while preserving
// explicit author styles and tags.
func TestStudioDiagramDefaultStylesAndSemanticTags(t *testing.T) {
	t.Parallel()
	const model = `{
	  "name":"Dispatch",
	  "model":{
	    "people":[
	      {"id":"p","key":"operator","name":"Operator","relationships":[
	        {"id":"r1","key":"open_job","sourceId":"p","destinationId":"api","description":"Creates a job"}
	      ]}
	    ],
	    "softwareSystems":[
	      {"id":"ext","key":"billing","name":"Billing API","location":"External"},
	      {"id":"sys","key":"dispatch","name":"Dispatch","containers":[
	        {"id":"api","key":"api","name":"API service","serviceName":"api","technology":"Go / Goa","relationships":[
	          {"id":"r2","key":"write_db","sourceId":"api","destinationId":"pg","description":"Saves job state"},
	          {"id":"r3","key":"pub_ev","sourceId":"api","destinationId":"bus","description":"Publishes job events","publishes":[{"stream":"jobs","topics":["created"]}]},
	          {"id":"r4","key":"call_ext","sourceId":"api","destinationId":"ext","description":"Charges account"}
	        ]},
	        {"id":"pg","key":"jobs_db","name":"Jobs database","technology":"PostgreSQL"},
	        {"id":"bus","key":"job_stream","name":"Job events","technology":"Pulse Stream"},
	        {"id":"spa","key":"dashboard","name":"Operator console","technology":"React SPA"}
	      ]}
	    ]
	  },
	  "views":{
	    "containerViews":[{"key":"services","title":"Services","softwareSystemId":"sys","elements":[{"id":"p"},{"id":"api"},{"id":"pg"},{"id":"bus"},{"id":"spa"},{"id":"ext"}]}],
	    "styles":{
	      "elements":[{"tag":"Person","background":"#123456","color":"#ffffff","stroke":"#000000","shape":"Circle"}]
	    }
	  }
	}`
	snapshot := &genhighbay.StudioSnapshot{
		SubjectKind:  "repository_head",
		ComparedWith: "none",
		ModelJSON:    model,
	}
	require.NoError(t, PopulateStudioDiagramViews(snapshot))

	var rendered mdl.Design
	require.NoError(t, json.Unmarshal([]byte(snapshot.ModelJSON), &rendered))
	require.NotNil(t, rendered.Views.Styles)

	// Explicit Person author style is preserved; the remaining 5 default roles are added.
	byTag := map[string]*mdl.ElementStyle{}
	for _, style := range rendered.Views.Styles.Elements {
		byTag[style.Tag] = style
	}
	require.Len(t, byTag, 6)
	assert.Equal(t, "#123456", byTag["Person"].Background, "author ElementStyle must not be overwritten")
	assert.Equal(t, mdl.ShapeCircle, byTag["Person"].Shape)
	assert.Equal(t, mdl.ShapeRoundedBox, byTag["Software System"].Shape)
	assert.Equal(t, mdl.ShapeRoundedBox, byTag["Container"].Shape)
	assert.Equal(t, mdl.ShapeBox, byTag["External"].Shape)
	assert.Equal(t, mdl.ShapeCylinder, byTag["State store"].Shape)
	assert.Equal(t, mdl.ShapePipe, byTag["Event stream"].Shape)

	// Default Relationship (solid) and Async (dashed) edge styles are added.
	relByTag := map[string]*mdl.RelationshipStyle{}
	for _, style := range rendered.Views.Styles.Relationships {
		relByTag[style.Tag] = style
	}
	require.Len(t, relByTag, 2)
	require.NotNil(t, relByTag["Relationship"].Dashed)
	assert.False(t, *relByTag["Relationship"].Dashed)
	require.NotNil(t, relByTag["Async"].Dashed)
	assert.True(t, *relByTag["Async"].Dashed)
	assert.Nil(t, relByTag["Relationship"].Width,
		"synthetic Relationship style must leave label width to the Model viewer's default")
	assert.Nil(t, relByTag["Async"].Width,
		"synthetic Async style must leave label width to the Model viewer's default")

	// Semantic tags are inferred without misclassifying a React SPA as a store.
	systemByKey := map[string]*mdl.SoftwareSystem{}
	for _, sys := range rendered.Model.Systems {
		systemByKey[sys.Key] = sys
	}
	require.NotNil(t, systemByKey["billing"])
	require.NotNil(t, systemByKey["dispatch"])
	assert.Contains(t, systemByKey["billing"].Tags, "External")

	containerByKey := map[string]*mdl.Container{}
	for _, ctr := range systemByKey["dispatch"].Containers {
		containerByKey[ctr.Key] = ctr
	}
	require.NotNil(t, containerByKey["api"])
	require.NotNil(t, containerByKey["jobs_db"])
	require.NotNil(t, containerByKey["job_stream"])
	require.NotNil(t, containerByKey["dashboard"])
	assert.NotContains(t, containerByKey["api"].Tags, "State store")
	assert.NotContains(t, containerByKey["api"].Tags, "Event stream")
	assert.Contains(t, containerByKey["jobs_db"].Tags, "State store")
	assert.Contains(t, containerByKey["job_stream"].Tags, "Event stream")
	assert.NotContains(t, containerByKey["dashboard"].Tags, "State store")
	assert.NotContains(t, containerByKey["dashboard"].Tags, "Event stream")

	edgeByKey := map[string]*mdl.Relationship{}
	for _, edge := range containerByKey["api"].Relationships {
		edgeByKey[edge.Key] = edge
	}
	require.NotNil(t, edgeByKey["write_db"])
	require.NotNil(t, edgeByKey["pub_ev"])
	assert.NotContains(t, edgeByKey["write_db"].Tags, "Async")
	assert.Contains(t, edgeByKey["pub_ev"].Tags, "Async")
}

// TestStudioDiagramTagPrecedenceAndCustomAuthorStyles verifies that required
// base tags are prefixed rather than appended after specialized tags and that
// custom author-styled tags are never overwritten by heuristic role tags.
func TestStudioDiagramTagPrecedenceAndCustomAuthorStyles(t *testing.T) {
	t.Parallel()
	const model = `{
	  "name":"Dispatch",
	  "model":{
	    "softwareSystems":[
	      {"id":"ext","key":"partner","name":"Partner","location":"External","tags":"External"},
	      {"id":"sys","key":"dispatch","name":"Dispatch","containers":[
	        {"id":"api","key":"api","name":"API","serviceName":"api","relationships":[
	          {"id":"r1","key":"pub","sourceId":"api","destinationId":"store","tags":"Async"},
	          {"id":"r2","key":"audit","sourceId":"api","destinationId":"ledger","interactionStyle":"Asynchronous","tags":"Relationship,Audit"}
	        ]},
	        {"id":"store","key":"store","name":"Custom Cache","tags":"State store"},
	        {"id":"ledger","key":"ledger","name":"Order Ledger","technology":"PostgreSQL","tags":"Element,Container,Compliance"}
	      ]}
	    ]
	  },
	  "views":{
	    "containerViews":[{"key":"services","title":"Services","softwareSystemId":"sys","elements":[{"id":"api"},{"id":"store"},{"id":"ledger"},{"id":"ext"}]}],
	    "styles":{
	      "elements":[{"tag":"Compliance","shape":"Hexagon","background":"#223344","color":"#ffffff","stroke":"#112233"}],
	      "relationships":[{"tag":"Audit","color":"#990000"}]
	    }
	  }
	}`
	snapshot := &genhighbay.StudioSnapshot{
		SubjectKind:  "repository_head",
		ComparedWith: "none",
		ModelJSON:    model,
	}
	require.NoError(t, PopulateStudioDiagramViews(snapshot))

	var rendered mdl.Design
	require.NoError(t, json.Unmarshal([]byte(snapshot.ModelJSON), &rendered))

	systemByKey := map[string]*mdl.SoftwareSystem{}
	for _, sys := range rendered.Model.Systems {
		systemByKey[sys.Key] = sys
	}
	assert.Equal(t, "Element,Software System,External", systemByKey["partner"].Tags,
		"base tags must be prefixed before External so last-tag-wins keeps External active")

	containerByKey := map[string]*mdl.Container{}
	for _, ctr := range systemByKey["dispatch"].Containers {
		containerByKey[ctr.Key] = ctr
	}
	assert.Equal(t, "Element,Container,State store", containerByKey["store"].Tags,
		"base tags must be prefixed before State store so last-tag-wins keeps State store active")
	assert.Equal(t, "Element,Container,Compliance", containerByKey["ledger"].Tags,
		"inferred State store must not clobber a container with an explicit custom ElementStyle")

	edgeByKey := map[string]*mdl.Relationship{}
	for _, edge := range containerByKey["api"].Relationships {
		edgeByKey[edge.Key] = edge
	}
	assert.Equal(t, "Relationship,Async", edgeByKey["pub"].Tags,
		"Relationship base tag must be prefixed before Async")
	assert.Equal(t, "Relationship,Audit", edgeByKey["audit"].Tags,
		"inferred Async must not clobber an edge with an explicit custom RelationshipStyle")
}
