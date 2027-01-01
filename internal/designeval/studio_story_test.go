// This file verifies Story's Studio rows and how Highbay resolves claims
// about the tools and service operations that belong to each step.
package designeval

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testmodule"
)

func TestEvaluateSystemPopulatesEnclosingStoryNames(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite covers it")
	}

	const entryDir = "api/public"
	authored := map[string]string{
		entryDir + "/design.go": `package public

import (
	_ "example.com/library/v2/design/stories"
	_ "example.com/library/v2/diagram/model"
	_ "example.com/library/v2/services/catalog/design"
	. "goa.design/goa/v3/dsl"
)

var _ = API("library", func() {
	Title("Library")
})
`,
		"services/catalog/design/design.go": `package design

import . "goa.design/goa/v3/dsl"

var CatalogService = Service("catalog", func() {
	Description("Finds and reserves catalog copies.")
	Method("search", func() {
		Payload(String)
		Result(String)
		HTTP(func() {
			GET("/search")
			Response(StatusOK)
		})
	})
	Method("reserve", func() {
		Payload(String)
		Result(String)
		HTTP(func() {
			POST("/reserve")
			Response(StatusOK)
		})
	})
})
`,
		"diagram/model/model.go": `package model

import (
	catalogdesign "example.com/library/v2/services/catalog/design"
	. "goa.design/model/dsl"
)

var _ = Design("Library", "Multi-story test system.", func() {
	Sys := SoftwareSystem("Library", "Manages books and loans.", func() {
		Key("library")
		Container(catalogdesign.CatalogService, "Catalog", func() {
			Key("catalog")
		})
	})
	Person("Member", "Searches and borrows books.", func() {
		Key("member")
		Uses("Library/Catalog", "Searches and reserves books", "HTTP", func() {
			Key("member_catalog")
			Transport("http")
			Calls("search", "reserve")
		})
	})
	Views(func() {
		ContainerView(Sys, "services", "Services", func() {
			AddAll()
		})
	})
})
`,
		"docs/design/index.md":   "# Library\n\nCatalog discovery and member loan flows.\n",
		"docs/design/catalog.md": "# Catalog\n\n@service:catalog finds and reserves catalog copies.\n",
		"design/stories/stories.go": `package stories

import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("  Catalog discovery  ", func() {
	Actor("member", "Member")
	Area("catalog_search", "Catalog work", func() {
		InContainer("catalog")
	})
	Flow("search_catalog", "Search the catalog", func() {
		Trigger("ask", "member", "Ask for a title", func() {
			InArea("catalog_search")
			Calls("catalog", "search")
		})
		Happens("show", "Show matching copies", func() {
			After("ask")
			InArea("catalog_search")
			AsOutcome()
		})
	})
})

var _ = Story("Member loans", func() {
	Actor("member", "Member")
	Area("loan_catalog", "Catalog work", func() {
		InContainer("catalog")
	})
	Flow("reserve_copy", "Reserve a copy", func() {
		Trigger("pick", "member", "Pick an available copy", func() {
			InArea("loan_catalog")
			Calls("catalog", "reserve")
		})
		Happens("held", "Hold the copy for pickup", func() {
			After("pick")
			InArea("loan_catalog")
			AsOutcome()
		})
	})
})
`,
	}

	manifests := testmodule.FixtureManifests(t, "../testmodule/testdata/studio-build-design")
	manifests = testmodule.Replace(t, manifests, "go.mod", "module example.com/studiobuild\n", "module example.com/library/v2\n")

	sysEval, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{
		Authored: authored, Manifests: manifests, EntryDir: entryDir,
	})
	require.NoError(t, err)
	for _, d := range sysEval.Diagnostics {
		t.Errorf("%s: %s", d.Code, d.Message)
	}
	assert.Equal(t, OutcomeSucceeded, sysEval.Outcome)
	assert.Empty(t, sysEval.Diagnostics)

	areaStories := make(map[string]string, len(sysEval.Areas))
	for _, area := range sysEval.Areas {
		areaStories[area.Key] = area.Story
	}
	assert.Equal(t, map[string]string{
		"catalog_search": "Catalog discovery",
		"loan_catalog":   "Member loans",
	}, areaStories, "each StudioArea must retain its enclosing Story name")

	flowStories := make(map[string]string, len(sysEval.Flows))
	for _, flow := range sysEval.Flows {
		flowStories[flow.Key] = flow.Story
	}
	assert.Equal(t, map[string]string{
		"search_catalog": "Catalog discovery",
		"reserve_copy":   "Member loans",
	}, flowStories, "each StudioFlow must retain its enclosing Story name")

	require.Len(t, sysEval.ServiceContracts, 1)
	assert.Equal(t, []string{"catalog_search", "loan_catalog"}, sysEval.ServiceContracts[0].AreaKeys)

	t.Run("blank_story_name_rejected", func(t *testing.T) {
		badAuthored := make(map[string]string, len(authored))
		for k, v := range authored {
			badAuthored[k] = v
		}
		badAuthored["design/stories/stories.go"] = `package stories

import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("   ", func() {
	Actor("member", "Member")
	Area("catalog_search", "Catalog work", func() {
		InContainer("catalog")
	})
	Flow("search_catalog", "Search the catalog", func() {
		Trigger("ask", "member", "Ask for a title", func() {
			InArea("catalog_search")
			Calls("catalog", "search")
		})
		Happens("show", "Show matching copies", func() {
			After("ask")
			InArea("catalog_search")
			AsOutcome()
		})
	})
})
`
		_, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{
			Authored: badAuthored, Manifests: manifests, EntryDir: entryDir,
		})
		require.Error(t, err)
		assert.ErrorContains(t, err, "Story name must not be empty")
	})
}

// TestStoryStepTools checks the named agent's exact tool catalog and each
// way a step can report an approval inconsistent with that catalog.
func TestStoryStepTools(t *testing.T) {
	const (
		inspect  = "ops.inspect"
		lookup   = "ops.lookup"
		rollback = "ops.rollback"
		undo     = "ops.undo"
	)
	service := &genhighbay.StudioServiceContract{
		ServiceKey: "intake",
		Agents: []*genhighbay.AgentPolicy{
			{AgentID: "agent:intake.triage"}, {AgentID: "agent:intake.reporter"},
		},
		AgentTools: []*genhighbay.ToolContract{
			{ID: "intake.triage/" + undo, RequiresConfirmation: true},
			{ID: "intake.triage/" + lookup},
			{ID: "intake.triage/" + inspect},
			{ID: "intake.triage/" + rollback, RequiresConfirmation: true},
			{ID: "intake.reporter/" + lookup},
		},
	}
	otherService := &genhighbay.StudioServiceContract{
		ServiceKey: "admin",
		Agents:     []*genhighbay.AgentPolicy{{AgentID: "agent:admin.operator"}},
		AgentTools: []*genhighbay.ToolContract{{ID: "admin.operator/" + undo, RequiresConfirmation: true}},
	}
	tests := []struct {
		name, agent string
		tools       []string
		approval    bool
		want        string
		otherArea   bool
	}{
		{name: "ordinary step", agent: "triage", tools: []string{lookup}},
		{name: "one approval tool", agent: "triage", tools: []string{rollback}, approval: true},
		{name: "judgment step", agent: "triage"},
		{name: "exact ID required", agent: "triage", tools: []string{"lookup"},
			want: `Use one of the tools agent "triage" can call (UsesTool("ops.inspect"), UsesTool("ops.lookup"), UsesTool("ops.rollback"), UsesTool("ops.undo")).`},
		{name: "one other agent", agent: "reporter", tools: []string{rollback},
			want: `Use ByAgent("triage") in service "intake"`},
		{name: "two other agents", agent: "reporter", tools: []string{undo},
			want: `Use ByAgent("operator") in service "admin" or ByAgent("triage") in service "intake"`, otherArea: true},
		{name: "no tool and several choices", agent: "triage", approval: true, want: `UsesTool("ops.rollback"), UsesTool("ops.undo")`},
		{name: "no tool and no choice", agent: "reporter", approval: true, want: `agent "reporter" has no tool with Confirmation(). Add Confirmation()`},
		{name: "no tool and one choice", agent: "operator", approval: true, want: `Declare it with UsesTool("ops.undo").`},
		{name: "one approval among several tools", agent: "triage", tools: []string{lookup, rollback}, approval: true,
			want: `Keep only UsesTool("ops.rollback") on this step and move the other calls to separate steps.`},
		{name: "several tools but none asks for approval", agent: "triage", tools: []string{lookup, inspect}, approval: true,
			want: `None of the tools on this step asks for approval. Choose one approval tool (UsesTool("ops.rollback"), UsesTool("ops.undo"))`},
		{name: "several approval tools", agent: "triage", tools: []string{rollback, undo}, approval: true,
			want: `Put each of UsesTool("ops.rollback"), UsesTool("ops.undo") on its own step with RequiresConfirmation().`},
		{name: "wrong tool with choices", agent: "triage", tools: []string{lookup}, approval: true, want: `Use a tool of agent "triage" that asks for approval (UsesTool("ops.rollback"), UsesTool("ops.undo"))`},
		{name: "wrong tool without choices", agent: "reporter", tools: []string{lookup}, approval: true, want: `Add Confirmation() to "ops.lookup" or remove RequiresConfirmation().`},
		{name: "hidden approval", agent: "triage", tools: []string{rollback}, want: "Add RequiresConfirmation() to this step."},
		{name: "hidden approval alongside another tool", agent: "triage", tools: []string{lookup, rollback}, want: `Move "ops.rollback" to its own step with RequiresConfirmation().`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := &SystemEvaluation{ServiceContracts: []*genhighbay.StudioServiceContract{service, otherService}}
			compiler := studioCompiler{out: out}
			step := &genhighbay.StudioFlowStep{
				Key: "mitigate", ByAgent: &tt.agent, RequiresConfirmation: tt.approval, UsesTools: tt.tools,
			}
			owner := service
			if tt.agent == "operator" {
				owner = otherService
			}
			compiler.checkStepAgent("response", step, owner)
			if tt.want == "" {
				assert.Empty(t, out.Diagnostics)
				return
			}
			require.Len(t, out.Diagnostics, 1)
			diagnostic := out.Diagnostics[0]
			assert.Equal(t, "unresolved_key", diagnostic.Code)
			assert.Equal(t, new("response"), diagnostic.FlowKey)
			assert.Equal(t, new("mitigate"), diagnostic.StepKey)
			assert.Contains(t, diagnostic.Message, `Step "mitigate" in flow "response"`)
			assert.Contains(t, diagnostic.Message, tt.want)
			assert.Equal(t, tt.otherArea, strings.Contains(diagnostic.Message, "use InArea(...)"), diagnostic.Message)
		})
	}
}

// TestStoryActorCallBindings checks that a step and its animated path agree
// about which Model relationship connects the actor to the service call.
func TestStoryActorCallBindings(t *testing.T) {
	tests := []struct {
		name, kind, areaContainer string
		actorEdge, areaEdge       bool
		operation                 string
		wantCode                  string
		wantEdges                 []string
	}{
		{name: "trigger can use area edge", kind: "trigger", areaContainer: "gateway", areaEdge: true, operation: "assign", wantEdges: []string{"area-edge"}},
		{name: "trigger can show both edges", kind: "trigger", areaContainer: "gateway", actorEdge: true, areaEdge: true, operation: "assign", wantEdges: []string{"actor-edge", "area-edge"}},
		{name: "actor needs its own remote edge", kind: "reaction", areaContainer: "gateway", areaEdge: true, operation: "assign", wantCode: "missing_c4_edge"},
		{name: "actor needs its own local edge", kind: "reaction", areaContainer: "intake-node", operation: "assign", wantCode: "missing_c4_edge"},
		{name: "actor uses only its edge", kind: "reaction", areaContainer: "gateway", actorEdge: true, areaEdge: true, operation: "assign", wantEdges: []string{"actor-edge"}},
		{name: "actor cannot call unknown operation", kind: "reaction", areaContainer: "gateway", operation: "unknown", wantCode: "unresolved_key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := &SystemEvaluation{Bindings: CrossLayerBindings{
				AreaContainers:    map[string]string{"response": tt.areaContainer},
				ServiceContainers: map[string]string{"intake": "intake-node"},
				Containers:        map[string]bool{"gateway": true, "intake-node": true},
				EdgeKeys:          map[string][]string{},
				Operations:        map[string]bool{contractOperationKey("call", "intake", "assign"): true},
			}}
			if tt.areaEdge {
				out.Bindings.EdgeKeys[CallEdgeLookupKey(tt.areaContainer, "intake-node", "assign")] = []string{"area-edge"}
			}
			if tt.actorEdge {
				out.Bindings.EdgeKeys[CallEdgeLookupKey("engineer", "intake-node", "assign")] = []string{"actor-edge"}
			}
			compiler := studioCompiler{out: out}
			step := compiler.compileStep("triage", &genhighbay.StudioFlowStep{
				Key: "route", Kind: tt.kind, AreaKey: new("response"), ActorKey: new("engineer"),
				Calls: []*genhighbay.StudioFlowCall{{ServiceKey: "intake", Operation: tt.operation}},
			}, nil)
			cue := buildStepCue(step, out.Bindings, nil)
			assert.Equal(t, tt.wantEdges, cue.C4EdgeKeys)
			assert.Equal(t, tt.wantCode != "", cue.Unbound)
			if tt.wantCode == "" {
				assert.Empty(t, out.Diagnostics)
				return
			}
			require.Len(t, out.Diagnostics, 1)
			diagnostic := out.Diagnostics[0]
			assert.Equal(t, tt.wantCode, diagnostic.Code)
			assert.Equal(t, new("triage"), diagnostic.FlowKey)
			assert.Equal(t, new("route"), diagnostic.StepKey)
			assert.Contains(t, diagnostic.Message, `"intake.`+tt.operation+`"`)
			if tt.wantCode == "missing_c4_edge" {
				assert.Contains(t, diagnostic.Message, `Add a Model relationship from "engineer" to container "intake-node" for "assign".`)
			}
		})
	}
}
