// This file checks that Studio supplies Model the participants and order of each path.
package designeval

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/model/mdl"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestAuthoredArchitectureOf checks both sets of view keys for the bound
// service and keeps an unreadable or failed evaluation distinct from absence.
func TestAuthoredArchitectureOf(t *testing.T) {
	t.Parallel()
	const model = `{"model":{"softwareSystems":[
		{"id":"response","containers":[{"id":"intake-1","key":"entry","serviceName":"intake"}]},
		{"id":"telemetry","containers":[{"id":"metric-1"}]}]},
		"views":{"systemContextViews":[%s],"containerViews":[%s]}}`
	const context = `{"key":"overview","softwareSystemId":"response","elements":[{"id":"response"}]}`
	const services = `{"key":"services","softwareSystemId":"response","elements":[{"id":"intake-1"}]}`
	const otherContext = `{"key":"other-overview","softwareSystemId":"telemetry","elements":[{"id":"telemetry"}]}`
	const otherServices = `{"key":"other-services","softwareSystemId":"telemetry","elements":[{"id":"metric-1"}]}`
	const omittedService = `{"key":"just-metrics","softwareSystemId":"response","elements":[{"id":"metric-1"}]}`
	const omittedSystem = `{"key":"just-metrics","softwareSystemId":"response","elements":[{"id":"telemetry"}]}`
	for _, tc := range []struct {
		name, model, outcome string
		contexts, services   []string
	}{
		{"no Model", "", OutcomeSucceeded, []string{}, []string{}},
		{"no authored views", fmt.Sprintf(model, "", ""), OutcomeSucceeded, []string{}, []string{}},
		{"missing Services", fmt.Sprintf(model, context, otherServices), OutcomeSucceeded, []string{"overview"}, []string{}},
		{"missing System context", fmt.Sprintf(model, otherContext, services), OutcomeSucceeded, []string{}, []string{"services"}},
		{"both views with diagnostics", fmt.Sprintf(model, context, services), OutcomeSucceededWithDiagnostics, []string{"overview"}, []string{"services"}},
		{"unrelated system", fmt.Sprintf(model, otherContext, otherServices), OutcomeSucceeded, []string{}, []string{}},
		{"service omitted", fmt.Sprintf(model, context, omittedService), OutcomeSucceeded, []string{"overview"}, []string{}},
		{"system omitted", fmt.Sprintf(model, omittedSystem, services), OutcomeSucceeded, []string{}, []string{"services"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evaluation := &SystemEvaluation{
				Outcome: tc.outcome, ModelJSON: tc.model,
				Bindings: CrossLayerBindings{ServiceContainers: map[string]string{"intake": "entry"}},
			}
			result, err := AuthoredArchitectureOf(evaluation, []string{"intake", "new-service"})
			require.NoError(t, err)
			require.NotNil(t, result)
			if tc.model == "" {
				assert.Empty(t, result.Systems)
				assert.Equal(t, []string{"intake", "new-service"}, result.UnboundServices)
				return
			}
			assert.Equal(t, []string{"new-service"}, result.UnboundServices)
			require.Len(t, result.Systems, 1)
			system := result.Systems[0]
			assert.Equal(t, "response", system.SystemKey)
			assert.Equal(t, tc.contexts, system.ContextViewKeys)
			assert.Equal(t, tc.services, system.ServicesViewKeys)
			assert.Equal(t, []ArchitectureService{{ServiceKey: "intake", Shown: len(tc.services) != 0}}, system.Services)
		})
	}
	evaluation := &SystemEvaluation{Outcome: OutcomeFailed, ModelJSON: fmt.Sprintf(model, context, services)}
	result, err := AuthoredArchitectureOf(evaluation, []string{"intake"})
	require.NoError(t, err)
	assert.Nil(t, result)

	evaluation.Outcome, evaluation.ModelJSON = OutcomeSucceeded, "{"
	result, err = AuthoredArchitectureOf(evaluation, []string{"intake"})
	assert.ErrorContains(t, err, "decode evaluated Model")
	assert.Nil(t, result)
}

// TestAuthoredArchitectureOfCombinesDrawnConnections proves that the owner can
// inspect each contributing drawing. A relationship must have both endpoints
// drawn in the same view and can only cover a connection in its own direction.
func TestAuthoredArchitectureOfCombinesDrawnConnections(t *testing.T) {
	t.Parallel()
	const model = `{"model":{"people":[{"id":"operator-id","key":"operator","relationships":[
		{"id":"operator-intake","sourceId":"operator-id","destinationId":"intake-id"},
		{"id":"operator-system","sourceId":"operator-id","destinationId":"dispatch-id"}]}],"softwareSystems":[
		{"id":"dispatch-id","key":"dispatch","relationships":[
			{"id":"system-runner","sourceId":"dispatch-id","destinationId":"runner-id"}],"containers":[
			{"id":"intake-id","key":"intake","serviceName":"intake","relationships":[
				{"id":"intake-ledger","sourceId":"intake-id","destinationId":"ledger-id"},
				{"id":"intake-daemon","sourceId":"intake-id","destinationId":"runner-daemon"},
				{"id":"intake-runner","sourceId":"intake-id","destinationId":"runner-id"}]},
			{"id":"ledger-id","key":"ledger","serviceName":"ledger"}]},
		{"id":"runner-id","key":"runner","relationships":[
			{"id":"runner-system","sourceId":"runner-id","destinationId":"dispatch-id"}],"containers":[
			{"id":"runner-daemon","key":"runner-daemon"}]}]},"views":{
		"systemContextViews":[%s],"systemLandscapeViews":[%s],"containerViews":[%s]}}`
	const native = `{"key":"z-native","title":"People","softwareSystemId":"dispatch-id",
		"elements":[{"id":"operator-id"},{"id":"dispatch-id"}],"relationships":[{"id":"operator-system"}]}`
	const landscape = `{"key":"a-landscape","title":"Integrations","elements":[{"id":"dispatch-id"},{"id":"runner-id"}],
		"relationships":[{"id":"system-runner"},{"id":"runner-system"}]}`
	const reversed = `{"key":"incoming","elements":[{"id":"dispatch-id"},{"id":"runner-id"}],
		"relationships":[{"id":"runner-system"}]}`
	const hiddenRunner = `{"key":"hidden-runner","elements":[{"id":"dispatch-id"}],
		"relationships":[{"id":"system-runner"},{"id":"runner-system"}]}`
	const wrongContext = `{"key":"runner-context","softwareSystemId":"runner-id","elements":[
		{"id":"dispatch-id"},{"id":"runner-id"}],"relationships":[{"id":"system-runner"},{"id":"runner-system"}]}`
	const services = `{"key":"people-and-ledger","softwareSystemId":"dispatch-id","elements":[
		{"id":"operator-id"},{"id":"intake-id"},{"id":"ledger-id"}],"relationships":[
		{"id":"operator-intake"},{"id":"intake-ledger"}]}`
	const servicesRunner = `{"key":"runner-service","softwareSystemId":"dispatch-id","elements":[
		{"id":"intake-id"},{"id":"runner-id"},{"id":"runner-daemon"}],"relationships":[{"id":"intake-daemon"}]}`
	const groupedRunner = `{"key":"grouped-runner","softwareSystemId":"dispatch-id","elements":[
		{"id":"intake-id"},{"id":"runner-id"},{"id":"runner-daemon"}],"relationships":[{"id":"intake-runner"}]}`
	const wrongServices = `{"key":"runner-system-services","softwareSystemId":"runner-id","elements":[
		{"id":"intake-id"},{"id":"runner-daemon"}],"relationships":[{"id":"intake-daemon"}]}`
	const partialServices = `{"key":"runner-nodes-only","softwareSystemId":"dispatch-id","elements":[
		{"id":"intake-id"},{"id":"runner-daemon"}]}`
	const twoServices = services + "," + servicesRunner
	outgoing := ArchitectureConnection{From: "dispatch", To: "runner"}
	incoming := ArchitectureConnection{From: "runner", To: "dispatch"}
	serviceCrossing := ArchitectureConnection{From: "intake", To: "runner"}
	for _, tc := range []struct {
		name, contexts, landscapes, containers string
		contextKeys, serviceKeys               []string
		contextGaps, serviceGaps               []ArchitectureConnection
	}{
		{"complete together", native, landscape, twoServices,
			[]string{"z-native", "a-landscape"}, []string{"people-and-ledger", "runner-service"}, nil, nil},
		{"reverse direction does not cover the outgoing edge", native, reversed, twoServices,
			[]string{"z-native", "incoming"}, []string{"people-and-ledger", "runner-service"}, []ArchitectureConnection{outgoing}, nil},
		{"hidden context endpoint is not evidence", native, hiddenRunner, twoServices,
			[]string{"z-native", "hidden-runner"}, []string{"people-and-ledger", "runner-service"}, []ArchitectureConnection{outgoing, incoming}, nil},
		{"another system cannot supply context or Services", native + "," + wrongContext, "", services + "," + wrongServices,
			[]string{"z-native"}, []string{"people-and-ledger"}, []ArchitectureConnection{outgoing, incoming}, []ArchitectureConnection{serviceCrossing}},
		{"a system group is not a Services endpoint", native, landscape, services + "," + groupedRunner,
			[]string{"z-native", "a-landscape"}, []string{"people-and-ledger", "grouped-runner"}, nil, []ArchitectureConnection{serviceCrossing}},
		{"nodes in two Services views do not supply an arrow", native, landscape, services + "," + partialServices,
			[]string{"z-native", "a-landscape"}, []string{"people-and-ledger", "runner-nodes-only"}, nil, []ArchitectureConnection{serviceCrossing}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evaluation := &SystemEvaluation{
				Outcome: OutcomeSucceeded, ModelJSON: fmt.Sprintf(model, tc.contexts, tc.landscapes, tc.containers),
				Bindings: CrossLayerBindings{ServiceContainers: map[string]string{"intake": "intake", "ledger": "ledger"}},
			}
			result, err := AuthoredArchitectureOf(evaluation, []string{"ledger", "intake"})
			require.NoError(t, err)
			require.Len(t, result.Systems, 1)
			system := result.Systems[0]
			assert.Equal(t, []ArchitectureService{{ServiceKey: "intake", Shown: true}, {ServiceKey: "ledger", Shown: true}}, system.Services)
			assert.Equal(t, tc.contextKeys, system.ContextViewKeys)
			assert.Equal(t, tc.serviceKeys, system.ServicesViewKeys)
			assert.Equal(t, append([]ArchitectureConnection{}, tc.contextGaps...), system.MissingContextConnections)
			assert.Equal(t, append([]ArchitectureConnection{}, tc.serviceGaps...), system.MissingServiceConnections)
		})
	}
	regular := &genhighbay.StudioSnapshot{ModelJSON: fmt.Sprintf(model, native, landscape, twoServices)}
	require.NoError(t, PopulateStudioDiagramViews(regular))
	require.Len(t, regular.SystemContextViews, 1)
	require.Len(t, regular.LandscapeViews, 1)
	assert.Equal(t, &genhighbay.StudioModelView{ViewKey: "z-native", Title: new("People")}, regular.SystemContextViews[0])
	assert.Equal(t, &genhighbay.StudioModelView{ViewKey: "a-landscape", Title: new("Integrations")}, regular.LandscapeViews[0])
}

// TestRepairsAuthoredDrawings separates a missing drawing from missing behavior.
// Only the checked starting Model can supply an interaction to draw, including
// the parent-level arrows Model copies for AddImpliedRelationships.
func TestRepairsAuthoredDrawings(t *testing.T) {
	t.Parallel()
	const design = `{"model":{"people":[{"id":"operator","relationships":[%s]}],"softwareSystems":[
		{"id":"dispatch","containers":[{"id":"intake","serviceName":"intake","technology":"%s"},
		{"id":"standby","serviceName":"standby"}]},{"id":"runner"}]},
		"views":{"systemContextViews":[%s],"containerViews":[
		{"key":"services","softwareSystemId":"dispatch","elements":[{"id":"operator"},{"id":"intake"},{"id":"standby"}],
		"relationships":[{"id":"operator-intake"}]}]}}`
	const interaction = `{"id":"operator-intake","sourceId":"operator","destinationId":"intake",
		"description":"Submits a dispatch request","technology":"HTTPS","transport":"http"}`
	const projection = `{"id":"operator-dispatch","sourceId":"operator","destinationId":"dispatch",
		"description":"Submits a dispatch request","technology":"HTTPS"}`
	const callableProjection = `{"id":"operator-dispatch","sourceId":"operator","destinationId":"dispatch",
		"description":"Submits a dispatch request","technology":"HTTPS","transport":"http"}`
	const summary = `{"id":"operator-dispatch","sourceId":"operator","destinationId":"dispatch",
		"description":"Posts requests"}`
	const context = `{"key":"dispatch-context","softwareSystemId":"dispatch",
		"elements":[{"id":"operator"},{"id":"dispatch"}],"relationships":[{"id":"operator-dispatch"}]}`
	const partial = `{"key":"dispatch-context","softwareSystemId":"dispatch","title":"Dispatch",
		"elements":[{"id":"dispatch","x":90}]}`
	const runner = `{"key":"runner-context","softwareSystemId":"runner","elements":[{"id":"runner"}]}`
	const repurposed = `{"key":"runner-context","softwareSystemId":"dispatch","elements":[{"id":"dispatch"}]}`
	const landscape = `{"key":"landscape","elements":[{"id":"dispatch"},{"id":"runner"}]}`
	const repairedLandscape = `{"key":"landscape","elements":[{"id":"operator"},{"id":"dispatch"},{"id":"runner"}],
		"relationships":[{"id":"operator-dispatch"}]}`
	const narrowedLandscape = `{"key":"landscape","elements":[{"id":"operator"},{"id":"dispatch"}],
		"relationships":[{"id":"operator-dispatch"}]}`
	const both = interaction + "," + projection
	// Supported older Model versions (such as v1.17.4) omit derived impliedBy
	// provenance on existing AddImpliedRelationships edges, whereas v1.17.5
	// populates impliedBy on those same edges.
	const projectionWithImpliedBy = `{"id":"operator-dispatch","sourceId":"operator","destinationId":"dispatch",
		"description":"Submits a dispatch request","technology":"HTTPS","impliedBy":["operator-intake"]}`
	const interactionRenamedID = `{"id":"operator-intake-v2","sourceId":"operator","destinationId":"intake",
		"description":"Submits a dispatch request","technology":"HTTPS","transport":"http"}`
	const interactionWithPermission = `{"id":"operator-intake","sourceId":"operator","destinationId":"intake",
		"description":"Submits a dispatch request","technology":"HTTPS","transport":"http","properties":{"permission":"admin"}}`
	const projectionChangedDesc = `{"id":"operator-dispatch","sourceId":"operator","destinationId":"dispatch",
		"description":"Cancels a dispatch request","technology":"HTTPS","impliedBy":["operator-intake"]}`
	const projectionKeyed = `{"id":"operator-dispatch","key":"operator_dispatch","sourceId":"operator","destinationId":"dispatch",
		"description":"Submits a dispatch request","technology":"HTTPS","impliedBy":["operator-intake"]}`
	const bothV1175 = interaction + "," + projectionWithImpliedBy
	model := func(relationships, technology, drawing string) *SystemEvaluation {
		return &SystemEvaluation{
			Outcome: OutcomeSucceeded, ModelJSON: fmt.Sprintf(design, relationships, technology, drawing),
			Bindings: CrossLayerBindings{ServiceContainers: map[string]string{"intake": "intake"}},
		}
	}
	baseline := model(interaction, "Go", "")
	repaired := model(both, "Go", context)
	withExistingLinks := model(interaction, "Go", partial+","+runner)
	withRecoveredLinks := model(both, "Go", context+","+runner)
	withLandscape := func(relationships, contexts, drawing string) *SystemEvaluation {
		eval := model(relationships, "Go", contexts)
		eval.ModelJSON = strings.Replace(eval.ModelJSON, `"views":{`, `"views":{"systemLandscapeViews":[`+drawing+`],`, 1)
		return eval
	}
	oldLandscape := withLandscape(interaction, "", landscape)
	redirected := func(relationships, drawing, binding string) *SystemEvaluation {
		eval := model(relationships, "Go", drawing)
		eval.ModelJSON = strings.Replace(eval.ModelJSON, `"serviceName":"standby"`, `"serviceName":"intake"`, 1)
		eval.Bindings.ServiceContainers["intake"] = binding
		return eval
	}
	// The compiler would refuse to bind duplicate declarations. These saved
	// values isolate the binding comparison from otherwise complete drawings.
	moved := redirected(both, context, "standby")
	movedDrawings, err := AuthoredArchitectureOf(moved, []string{"intake"})
	require.NoError(t, err)
	require.True(t, movedDrawings.CoversSystemContext() && movedDrawings.CoversServices())
	// The ledger design has calls in both directions at different levels. Model
	// copies each one's words to the parents and leaves its key and transport.
	arrow := func(id, from, to, description string) string {
		return fmt.Sprintf(`{"id":"%s","sourceId":"%s","destinationId":"%s","description":"%s",
			"technology":"HTTPS","tags":"Relationship"}`, id, from, to, description)
	}
	const ledgerDesign = `{"model":{"softwareSystems":[
		{"id":"dispatch","relationships":[%s],"containers":[
			{"id":"intake","serviceName":"intake","relationships":[
				{"id":"reads","key":"reads","sourceId":"intake","destinationId":"api","transport":"http",
				"description":"Reads entries","technology":"HTTPS","tags":"Relationship"}%s]},
			{"id":"standby","serviceName":"standby","relationships":[
				{"id":"posts","key":"posts","sourceId":"standby","destinationId":"ledger",
				"description":"Posts entries","technology":"HTTPS","tags":"Relationship"},
				{"id":"rereads","key":"rereads","sourceId":"standby","destinationId":"ledger",
				"description":"Reads entries","technology":"HTTPS","tags":"Relationship"},
				{"id":"checks","sourceId":"standby","destinationId":"intake","description":"Checks in",
				"technology":"HTTPS","tags":"Relationship"}]}]},
		{"id":"ledger","location":"%s","relationships":[%s],"containers":[{"id":"api","relationships":[
			{"id":"sends","sourceId":"api","destinationId":"intake","description":"Sends receipts",
			"technology":"HTTPS","tags":"Relationship"}]}]}]},
		"views":{"systemContextViews":[%s],"containerViews":[{"key":"services","softwareSystemId":"dispatch",
			"elements":[{"id":"intake"},{"id":"standby"},{"id":"api"}],
			"relationships":[{"id":"reads"},{"id":"checks"},{"id":"sends"}]}]}}`
	const ledgerContext = `{"key":"dispatch-context","softwareSystemId":"dispatch",
		"elements":[{"id":"dispatch"},{"id":"ledger"}],"relationships":[{"id":"out"},{"id":"in"}]}`
	ledger := func(location, fromDispatch, fromIntake, fromLedger, drawing string) *SystemEvaluation {
		design := fmt.Sprintf(ledgerDesign, fromDispatch, fromIntake, location, fromLedger, drawing)
		return &SystemEvaluation{
			Outcome:   OutcomeSucceeded,
			ModelJSON: strings.ReplaceAll(design, `"relationships":[],`, ""), // Model omits empty lists.
			Bindings:  CrossLayerBindings{ServiceContainers: map[string]string{"intake": "intake"}},
		}
	}
	internal, external := ledger("Internal", "", "", "", ""), ledger("External", "", "", "", "")
	reads, sends := arrow("out", "dispatch", "ledger", "Reads entries"), arrow("in", "ledger", "dispatch", "Sends receipts")
	rereads := arrow("out-again", "dispatch", "ledger", "Reads entries")
	posts := arrow("out-posts", "dispatch", "ledger", "Posts entries")
	fromIntake := "," + arrow("intake-ledger", "intake", "ledger", "Reads entries")
	implied := strings.Join([]string{reads, posts, rereads, arrow("dispatch-api", "dispatch", "api", "Reads entries")}, ",")
	impliedBack := sends + "," + arrow("ledger-intake", "ledger", "intake", "Sends receipts")
	invented := arrow("out-deletes", "dispatch", "ledger", "Deletes entries")
	anotherProtocol := strings.Replace(arrow("out-grpc", "dispatch", "ledger", "Posts entries"), "HTTPS", "gRPC", 1)
	submits := &ArchitectureConnection{From: "operator", To: "dispatch"}
	outgoing := &ArchitectureConnection{From: "dispatch", To: "ledger"}
	for _, tc := range []struct {
		name               string
		original, proposed *SystemEvaluation
		repairs            bool
		unexpected         *ArchitectureConnection
	}{
		{"draw an existing system relationship", model(both, "Go", ""), repaired, true, nil},
		{"draw an existing implied relationship across Model v1.17.4 to v1.17.5", model(both, "Go", ""), model(bothV1175, "Go", context), true, nil},
		{"reject changed edge description across Model versions", model(both, "Go", ""), model(interaction+","+projectionChangedDesc, "Go", context), false, nil},
		{"reject changed authored edge ID across Model versions", model(both, "Go", ""), model(interactionRenamedID+","+projectionWithImpliedBy, "Go", context), false, &ArchitectureConnection{From: "operator", To: "intake"}},
		{"reject added key on existing implied edge across Model versions", model(both, "Go", ""), model(interaction+","+projectionKeyed, "Go", context), false, nil},
		{"reject changed permission property on authored edge across Model versions", model(both, "Go", ""), model(interactionWithPermission+","+projectionWithImpliedBy, "Go", context), false, nil},
		{"draw a higher level of a committed interaction", baseline, repaired, true, nil},
		{"summarize an existing interaction in the drawing", baseline, model(interaction+","+summary, "Go", context), true, nil},
		{"retain existing links while updating their labels and layout", withExistingLinks, withRecoveredLinks, true, nil},
		{"remove another system's view", withExistingLinks, repaired, false, nil},
		{"reuse another system's view key", withExistingLinks, model(both, "Go", context+","+repurposed), false, nil},
		{"move the default to another system", withExistingLinks, model(both, "Go", runner+","+context), false, nil},
		{"repair the existing Landscape", oldLandscape, withLandscape(both, "", repairedLandscape), true, nil},
		{"add a first native Context and retain the existing Landscape", oldLandscape, withLandscape(both, context, repairedLandscape), true, nil},
		{"drop a system from a linked Landscape", oldLandscape, withLandscape(both, "", narrowedLandscape), false, nil},
		{"redirect the saved service binding", redirected(interaction, "", "intake"), moved, false, nil},
		{"no original evaluation", nil, repaired, false, nil},
		{"new feature cannot supply starting interactions", model("", "Go", ""), repaired, false, &ArchitectureConnection{From: "operator", To: "intake"}},
		{"new Model direction with no underlying interaction", model("", "Go", ""), model(projection, "Go", context), false, submits},
		{"new callable relationship", baseline, model(interaction+","+callableProjection, "Go", context), false, submits},
		{"a service changed with the drawing", baseline, model(both, "Rust", context), false, nil},
		{"the proposal leaves the context arrow undrawn", baseline, model(both, "Go", ""), false, nil},
		{"only the proposal has a gap", repaired, baseline, false, nil},
		{"copy every interaction to its parents", internal, ledger("Internal", implied, fromIntake, impliedBack, ledgerContext), true, nil},
		{"summarize where a copy would add a client", external, ledger("External", reads, "", sends, ledgerContext), true, nil},
		{"copy a service call to an external system", external, ledger("External", implied, fromIntake, sends, ledgerContext), false,
			&ArchitectureConnection{From: "intake", To: "ledger"}},
		{"copy an external system's call to a service", external, ledger("External", implied, "", impliedBack, ledgerContext), false,
			&ArchitectureConnection{From: "ledger", To: "intake"}},
		{"copy one interaction twice", internal, ledger("Internal", implied+","+strings.Replace(posts, "out-posts", "out-posts-2", 1), "", sends, ledgerContext), false, outgoing},
		{"invent an arrow before the copies", internal, ledger("Internal", invented+","+reads+","+rereads, "", sends, ledgerContext), false, outgoing},
		{"summarize one connection twice", internal, ledger("Internal", invented+","+anotherProtocol, "", sends, ledgerContext), false, outgoing},
		{"copy an interaction with another protocol", internal, ledger("Internal", reads+","+rereads+","+anotherProtocol, "", sends, ledgerContext), false, outgoing},
		{"join a system to its own service", internal, ledger("Internal", implied+","+arrow("own", "dispatch", "intake", "Checks in"), "", sends, ledgerContext), false,
			&ArchitectureConnection{From: "dispatch", To: "intake"}},
		{"key a copied arrow", internal, ledger("Internal", reads+","+posts+","+strings.Replace(rereads, `"out-again"`, `"out-keyed","key":"again"`, 1), "", sends, ledgerContext), false, outgoing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repairs, unexpected, err := RepairsAuthoredDrawings(tc.original, tc.proposed, []string{"intake"})
			require.NoError(t, err)
			assert.Equal(t, tc.repairs, repairs)
			assert.Equal(t, tc.unexpected, unexpected)
		})
	}
	invalid := &SystemEvaluation{Outcome: OutcomeSucceeded, ModelJSON: "{"}
	for _, pair := range [][2]*SystemEvaluation{{invalid, repaired}, {baseline, invalid}} {
		repairs, unexpected, err := RepairsAuthoredDrawings(pair[0], pair[1], []string{"intake"})
		assert.ErrorContains(t, err, "decode evaluated Model")
		assert.False(t, repairs)
		assert.Nil(t, unexpected)
	}
}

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
	assert.ElementsMatch(t, []*mdl.ElementView{
		{ID: "n"}, {ID: "p"}, {ID: "db"}, {ID: "s"}, {ID: "a"}, {ID: "v"},
	}, proposal.ElementViews)
	assert.ElementsMatch(t, []*mdl.RelationshipView{
		{ID: "r"}, {ID: "rs"}, {ID: "rb"}, {ID: "rd"}, {ID: "ra"}, {ID: "rv"},
	}, proposal.RelationshipViews)
}

// TestProposalScopeNamesServiceOwner checks which system the proposal view
// describes and that the view keeps directly affected elements and 1-hop calls,
// including calls whose endpoint is the owning system itself.
// The first Services view belongs to CRM, so its order must not decide.
func TestProposalScopeNamesServiceOwner(t *testing.T) {
	t.Parallel()
	const model = `{
	  "name":"Shop",
	  "model":{"softwareSystems":[
	    {"id":"acme","key":"acme","name":"Acme","location":"External","tags":"Partner"},
	    {"id":"crm","key":"crm","name":"CRM","containers":[
	      {"id":"crm_api","key":"crm_api","name":"CRM API","serviceName":%q,"relationships":[
	        {"id":"calls_orders","key":"calls_orders","sourceId":"crm_api","destinationId":"orders","description":"Notifies orders"}
	      ]}
	    ]},
	    {"id":"orders","key":"orders","name":"Orders","relationships":[
	      {"id":"orders_reports","key":"orders_reports","sourceId":"orders","destinationId":"acme","description":"Reports order status"}
	    ],"containers":[
	      {"id":"order_api","key":"order_api","name":"Order API","serviceName":%q,"relationships":[
	        {"id":"reads","key":"reads","sourceId":"order_api","destinationId":"crm","description":"Reads customer"},
	        {"id":"sends","key":"sends","sourceId":"order_api","destinationId":"acme","description":"Sends order"}
	      ]}
	    ]}
	  ]},
	  "views":{
	    "containerViews":[
	      {"key":"crm-services","softwareSystemId":"crm","elements":[{"id":"crm_api"}]},
	      {"key":"services","softwareSystemId":"orders","elements":[{"id":"order_api"},{"id":"crm"},{"id":"acme"}]}
	    ],
	    "styles":{"elements":[{"tag":"Partner","background":"#ffe4e6"}]}
	  }
	}`
	for _, test := range []struct {
		name, crmService, orderService, owner string
		changes                               []*genhighbay.StudioChange
		wantElements, wantEdges               []string
	}{
		{
			name: "one system owns the services", orderService: "order_api", owner: "orders",
			changes:      []*genhighbay.StudioChange{{Kind: "container", Key: "order_api", Change: "modified"}},
			wantElements: []string{"order_api", "crm", "acme"},
			wantEdges:    []string{"reads", "sends"},
		},
		{
			name: "two systems own services", crmService: "crm_api", orderService: "order_api",
			changes:      []*genhighbay.StudioChange{{Kind: "container", Key: "order_api", Change: "modified"}},
			wantElements: []string{"order_api", "crm", "acme"},
			wantEdges:    []string{"reads", "sends"},
		},
		{
			name:         "no service is bound in two internal systems",
			changes:      []*genhighbay.StudioChange{{Kind: "container", Key: "order_api", Change: "modified"}},
			wantElements: []string{"order_api", "crm", "acme"},
			wantEdges:    []string{"reads", "sends"},
		},
		{
			name: "endpoint-only change keeps incoming call to owning system", orderService: "order_api", owner: "orders",
			changes:      []*genhighbay.StudioChange{{Kind: "container", Key: "crm_api", Change: "modified"}},
			wantElements: []string{"crm_api", "orders"},
			wantEdges:    []string{"calls_orders"},
		},
		{
			name: "direct relationship change to owning system keeps both endpoints", orderService: "order_api", owner: "orders",
			changes:      []*genhighbay.StudioChange{{Kind: "relationship", Key: "calls_orders", Change: "modified"}},
			wantElements: []string{"crm_api", "orders", "acme"},
			wantEdges:    []string{"calls_orders", "orders_reports"},
		},
		{
			name: "owning-system change without containers keeps incoming and outgoing calls", orderService: "order_api", owner: "orders",
			changes:      []*genhighbay.StudioChange{{Kind: "software_system", Key: "orders", Change: "modified"}},
			wantElements: []string{"crm_api", "orders", "acme"},
			wantEdges:    []string{"calls_orders", "orders_reports"},
		},
		{
			name: "both systems touched keeps calls to sibling and owning system", orderService: "order_api", owner: "orders",
			changes: []*genhighbay.StudioChange{
				{Kind: "container", Key: "order_api", Change: "modified"},
				{Kind: "container", Key: "crm_api", Change: "modified"},
			},
			wantElements: []string{"order_api", "orders", "crm_api", "crm", "acme"},
			wantEdges:    []string{"reads", "sends", "calls_orders", "orders_reports"},
		},
		{
			name: "ambiguous owners keep both own-system and sibling calls", crmService: "crm_api", orderService: "order_api",
			changes: []*genhighbay.StudioChange{
				{Kind: "container", Key: "order_api", Change: "modified"},
				{Kind: "container", Key: "crm_api", Change: "modified"},
			},
			wantElements: []string{"order_api", "orders", "crm_api", "crm", "acme"},
			wantEdges:    []string{"reads", "sends", "calls_orders", "orders_reports"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			snapshot := &genhighbay.StudioSnapshot{
				SubjectKind: "proposal", ComparedWith: "confirmed_revision",
				ModelJSON: fmt.Sprintf(model, test.crmService, test.orderService),
				Changes:   test.changes,
			}
			require.NoError(t, PopulateStudioDiagramViews(snapshot))
			require.NotNil(t, snapshot.ProposalViewKey)
			var rendered mdl.Design
			require.NoError(t, json.Unmarshal([]byte(snapshot.ModelJSON), &rendered))
			index := slices.IndexFunc(rendered.Views.ContainerViews, func(view *mdl.ContainerView) bool {
				return studioValue(snapshot.ProposalViewKey) == view.Key
			})
			require.NotEqual(t, -1, index, "only a container view outlines the systems")
			proposal := rendered.Views.ContainerViews[index]
			assert.Equal(t, test.owner, proposal.SoftwareSystemID)
			wantElements := make([]*mdl.ElementView, len(test.wantElements))
			for i, id := range test.wantElements {
				wantElements[i] = &mdl.ElementView{ID: id}
			}
			wantEdges := make([]*mdl.RelationshipView, len(test.wantEdges))
			for i, id := range test.wantEdges {
				wantEdges[i] = &mdl.RelationshipView{ID: id}
			}
			assert.ElementsMatch(t, wantElements, proposal.ElementViews)
			assert.ElementsMatch(t, wantEdges, proposal.RelationshipViews)
		})
	}

	// Before any service is bound, the only internal system owns the design.
	assert.Equal(t, "shop", serviceSystemID(&mdl.Model{Systems: []*mdl.SoftwareSystem{
		{ID: "acme", Location: mdl.LocationExternal}, {ID: "shop"},
	}}))
}

// TestProposalScopeShowsWhoUsesAChangedStream checks that a changed stream or job
// pool draws only the arrows that use it. The Archive box shares the stream's
// key and nothing else, and CRM is another neighbor of the service that uses it.
func TestProposalScopeShowsWhoUsesAChangedStream(t *testing.T) {
	t.Parallel()
	const model = `{
	  "name":"Shop",
	  "model":{"softwareSystems":[
	    {"id":"crm","key":"crm","name":"CRM","location":"External"},
	    {"id":"orders","key":"orders","name":"Orders","containers":[
	      {"id":"order_api","key":"order_api","name":"Order API","serviceName":"order_api","relationships":[
	        {"id":"reads","key":"reads","sourceId":"order_api","destinationId":"crm","description":"Reads customer"},
	        {"id":"saves","key":"saves","sourceId":"order_api","destinationId":"archive","description":"Saves orders"},
	        {"id":"announces","key":"announces","sourceId":"order_api","destinationId":"event_log","description":"Announces orders",
	          "publishes":[{"stream":"order_events"}]},
	        {"id":"queues","key":"queues","sourceId":"order_api","destinationId":"worker","description":"Queues settlements",
	          "dispatches":[{"pool":"settlement_jobs"}]}
	      ]},
	      {"id":"archive","key":"order_events","name":"Archive"},
	      {"id":"event_log","key":"event_log","name":"Event log"},
	      {"id":"worker","key":"worker","name":"Settlement worker"}
	    ]}
	  ]},
	  "views":{"containerViews":[{"key":"services","softwareSystemId":"orders","elements":[{"id":"order_api"}]}]}
	}`
	for _, test := range []struct {
		name, kind, key         string
		wantElements, wantEdges []string
	}{
		{"stream", "stream", "order_events", []string{"event_log", "order_api"}, []string{"announces"}},
		{"job pool", "pool", "settlement_jobs", []string{"order_api", "worker"}, []string{"queues"}},
		{"stream that no arrow uses", "stream", "worker", nil, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			snapshot := &genhighbay.StudioSnapshot{
				SubjectKind: "proposal", ComparedWith: "confirmed_revision", ModelJSON: model,
				Changes: []*genhighbay.StudioChange{{Kind: test.kind, Key: test.key, Change: "changed"}},
			}
			require.NoError(t, PopulateStudioDiagramViews(snapshot))
			var elements, edges []string
			if snapshot.ProposalViewKey != nil {
				var rendered mdl.Design
				require.NoError(t, json.Unmarshal([]byte(snapshot.ModelJSON), &rendered))
				for _, view := range rendered.Views.ContainerViews {
					if view.Key != *snapshot.ProposalViewKey {
						continue
					}
					for _, element := range view.ElementViews {
						elements = append(elements, element.ID)
					}
					for _, edge := range view.RelationshipViews {
						edges = append(edges, edge.ID)
					}
				}
			}
			assert.Equal(t, test.wantElements, elements)
			assert.Equal(t, test.wantEdges, edges)
		})
	}
}

// TestStudioDiagramOptionViewsPreserveOwnershipAndEndpoints checks that
// PopulateStudioDiagramViews derives each option's exact preview view from the
// single server ownership rule without fabricating ProposalViewKey, falling
// back to the first authored view, or dropping split-view/external endpoints.
func TestStudioDiagramOptionViewsPreserveOwnershipAndEndpoints(t *testing.T) {
	t.Parallel()
	const multiSystemModel = `{
	  "name":"Shop",
	  "model":{
	    "people":[{"id":"cust","key":"customer","name":"Customer"}],
	    "softwareSystems":[
	      {"id":"stripe","key":"stripe","name":"Stripe","location":"External"},
	      {"id":"crm","key":"crm","name":"CRM","containers":[
	        {"id":"crm_api","key":"crm_api","name":"CRM API","serviceName":%q}
	      ]},
	      {"id":"archive_sys","key":"archive_sys","name":"Archive","containers":[
	        {"id":"archive","key":"archive","name":"Archive Store"}
	      ]},
	      {"id":"orders","key":"orders","name":"Orders","relationships":[
	        {"id":"orders_stripe_implied","key":"orders_stripe_implied","sourceId":"orders","destinationId":"stripe","description":"Charges card","impliedBy":["billing_stripe"]}
	      ],"containers":[
	        {"id":"order_api","key":"order_api","name":"Order API","serviceName":%q,"relationships":[
	          {"id":"reads_crm","key":"reads_crm","sourceId":"order_api","destinationId":"crm","description":"Reads customer"}
	        ]},
	        {"id":"billing","key":"billing","name":"Billing","relationships":[
	          {"id":"billing_stripe","key":"billing_stripe","sourceId":"billing","destinationId":"stripe","description":"Charges card"}
	        ]}
	      ]}
	    ]
	  },
	  "views":{
	    "systemContextViews":[
	      {"key":"context","softwareSystemId":"orders","elements":[{"id":"cust"},{"id":"orders"},{"id":"stripe"},{"id":"crm"}]}
	    ],
	    "containerViews":[
	      {"key":"crm-services","softwareSystemId":"crm","elements":[{"id":"crm_api"}]},
	      {"key":"orders-services","softwareSystemId":"orders","elements":[{"id":"order_api"},{"id":"crm"}]},
	      {"key":"archive-services","softwareSystemId":"archive_sys","elements":[{"id":"archive"}]}
	    ]
	  }
	}`
	findView := func(t *testing.T, modelJSON, key string) *mdl.ContainerView {
		t.Helper()
		var rendered mdl.Design
		require.NoError(t, json.Unmarshal([]byte(modelJSON), &rendered))
		idx := slices.IndexFunc(rendered.Views.ContainerViews, func(v *mdl.ContainerView) bool { return v.Key == key })
		require.NotEqual(t, -1, idx, "expected generated container view %q", key)
		return rendered.Views.ContainerViews[idx]
	}
	elementIDs := func(view *mdl.ContainerView) []string {
		out := make([]string, len(view.ElementViews))
		for i, el := range view.ElementViews {
			out[i] = el.ID
		}
		return out
	}
	edgeIDs := func(view *mdl.ContainerView) []string {
		out := make([]string, len(view.RelationshipViews))
		for i, rel := range view.RelationshipViews {
			out[i] = rel.ID
		}
		return out
	}

	// 1. Blank-change Story-only decision (no C4 changes, ProposalViewKey == nil)
	//    keeps unique owner Orders and avoids blanket neighbor expansion.
	t.Run("story-only blank-change preserves unique owner without ProposalViewKey", func(t *testing.T) {
		t.Parallel()
		snapshot := &genhighbay.StudioSnapshot{
			SubjectKind:  "proposal",
			ComparedWith: "confirmed_revision",
			ModelJSON:    fmt.Sprintf(multiSystemModel, "", "order_api"),
			Changes:      []*genhighbay.StudioChange{{Kind: "decision", Key: "dec_mail", Change: "added"}},
			Decisions: []*genhighbay.RevisionDecision{{
				Key: "dec_mail", FlowKey: "notify", Prompt: "Where should mail live?",
				Options: []*genhighbay.RevisionOption{
					{
						Label: "Dedicated Mailer",
						Deltas: []*genhighbay.StudioProposedDelta{
							{Op: "adds_container", Target: "mailer", ContainerKind: new("service")},
						},
					},
					{
						Label: "Order API calls Mailer",
						Deltas: []*genhighbay.StudioProposedDelta{
							{Op: "adds_container", Target: "mailer", ContainerKind: new("service")},
							{Op: "adds_call", Target: "order_api", Detail: new("mailer")},
						},
					},
					{
						Label: "Both-new Worker and Queue",
						Deltas: []*genhighbay.StudioProposedDelta{
							{Op: "adds_container", Target: "worker", ContainerKind: new("service")},
							{Op: "adds_container", Target: "queue", ContainerKind: new("store")},
							{Op: "adds_call", Target: "worker", Detail: new("queue")},
						},
					},
				},
			}},
		}
		require.NoError(t, PopulateStudioDiagramViews(snapshot))
		assert.Nil(t, snapshot.ProposalViewKey, "Story-only decision must not fabricate ProposalViewKey")
		assert.Len(t, snapshot.ServicesViews, 3, "authored ServicesViews must stay unchanged")

		opts := snapshot.Decisions[0].Options
		require.NotNil(t, opts[0].DiagramViewKey)
		require.NotNil(t, opts[1].DiagramViewKey)
		require.NotNil(t, opts[2].DiagramViewKey)
		// Isolated Mailer and Both-new Worker+Queue share the exact same Orders backdrop.
		assert.Equal(t, *opts[0].DiagramViewKey, *opts[2].DiagramViewKey, "identical option scopes share one generated view")

		v0 := findView(t, snapshot.ModelJSON, *opts[0].DiagramViewKey)
		assert.Equal(t, "orders", v0.SoftwareSystemID)
		assert.Equal(t, "Option scope", v0.Title, "a view shared by several options must not carry one option's name")
		assert.ElementsMatch(t, []string{"orders"}, elementIDs(v0))
		assert.Empty(t, edgeIDs(v0))

		v1 := findView(t, snapshot.ModelJSON, *opts[1].DiagramViewKey)
		assert.Equal(t, "orders", v1.SoftwareSystemID)
		assert.ElementsMatch(t, []string{"order_api"}, elementIDs(v1), "must not pull in unrelated neighbors like crm or billing")
		assert.Empty(t, edgeIDs(v1))
	})

	// 2. Split-view unlinked target and external calls include both endpoints.
	t.Run("split-view and external calls cover both endpoints", func(t *testing.T) {
		t.Parallel()
		snapshot := &genhighbay.StudioSnapshot{
			SubjectKind:  "proposal",
			ComparedWith: "confirmed_revision",
			ModelJSON:    fmt.Sprintf(multiSystemModel, "", "order_api"),
			Changes:      []*genhighbay.StudioChange{{Kind: "container", Key: "order_api", Change: "modified"}},
			Decisions: []*genhighbay.RevisionDecision{{
				Key: "dec_arch", FlowKey: "archive_flow", Prompt: "Where should events go?",
				Options: []*genhighbay.RevisionOption{
					{
						Label: "Call existing Archive in another view",
						Deltas: []*genhighbay.StudioProposedDelta{
							{Op: "adds_call", Target: "order_api", Detail: new("archive")},
						},
					},
					{
						Label: "Call existing external Stripe from Context view",
						Deltas: []*genhighbay.StudioProposedDelta{
							{Op: "adds_call", Target: "order_api", Detail: new("stripe")},
						},
					},
					{
						Label: "New internal Worker calls remote external Stripe",
						Deltas: []*genhighbay.StudioProposedDelta{
							{Op: "adds_container", Target: "worker", ContainerKind: new("service")},
							{Op: "adds_call", Target: "worker", Detail: new("stripe")},
						},
					},
					{
						Label: "New external Gateway called by Order API",
						Deltas: []*genhighbay.StudioProposedDelta{
							{Op: "adds_container", Target: "gateway", ContainerKind: new("external")},
							{Op: "adds_call", Target: "order_api", Detail: new("gateway")},
						},
					},
				},
			}},
		}
		require.NoError(t, PopulateStudioDiagramViews(snapshot))
		require.NotNil(t, snapshot.ProposalViewKey)
		proposalView := findView(t, snapshot.ModelJSON, *snapshot.ProposalViewKey)
		assert.ElementsMatch(t, []string{"order_api", "crm"}, elementIDs(proposalView),
			"ProposalViewKey must stay scoped to actual proposal changes without unchosen options")

		opts := snapshot.Decisions[0].Options
		var design mdl.Design
		require.NoError(t, json.Unmarshal([]byte(snapshot.ModelJSON), &design))
		spaced := map[string]mdl.LayoutSpacingOverrides{*snapshot.ProposalViewKey: {Rank: true}}
		for _, option := range opts {
			require.NotNil(t, option.DiagramViewKey)
			spaced[*option.DiagramViewKey] = mdl.LayoutSpacingOverrides{Rank: true}
		}
		assert.Equal(t, spaced, design.LayoutSpacingOverrides, "only generated views set their own gap")
		for key := range spaced {
			layout := findView(t, snapshot.ModelJSON, key).AutoLayout
			if assert.NotNil(t, layout, key) && assert.NotNil(t, layout.RankSep, key) {
				assert.Equal(t, generatedCallGap, *layout.RankSep, key)
			}
		}
		vSplit := findView(t, snapshot.ModelJSON, studioValue(opts[0].DiagramViewKey))
		assert.Equal(t, "orders", vSplit.SoftwareSystemID)
		assert.ElementsMatch(t, []string{"order_api", "archive"}, elementIDs(vSplit))

		vExtExisting := findView(t, snapshot.ModelJSON, studioValue(opts[1].DiagramViewKey))
		assert.Equal(t, "orders", vExtExisting.SoftwareSystemID)
		assert.ElementsMatch(t, []string{"order_api", "stripe"}, elementIDs(vExtExisting))

		vRemotePair := findView(t, snapshot.ModelJSON, studioValue(opts[2].DiagramViewKey))
		assert.Equal(t, "orders", vRemotePair.SoftwareSystemID)
		assert.ElementsMatch(t, []string{"orders", "stripe"}, elementIDs(vRemotePair))
		assert.Empty(t, edgeIDs(vRemotePair),
			"owner boundary anchor must not pull implied system-level edges onto the outline")

		vNewExt := findView(t, snapshot.ModelJSON, studioValue(opts[3].DiagramViewKey))
		assert.Equal(t, "orders", vNewExt.SoftwareSystemID)
		assert.ElementsMatch(t, []string{"order_api"}, elementIDs(vNewExt))
	})

	// 3. Multiple service-owning systems leave SoftwareSystemID empty, including
	//    both-new additions with zero existing model elements.
	t.Run("multiple owners keep SoftwareSystemID empty and support both-new", func(t *testing.T) {
		t.Parallel()
		snapshot := &genhighbay.StudioSnapshot{
			SubjectKind:  "proposal",
			ComparedWith: "confirmed_revision",
			ModelJSON:    fmt.Sprintf(multiSystemModel, "crm_api", "order_api"),
			Decisions: []*genhighbay.RevisionDecision{{
				Key: "dec_multi", FlowKey: "notify", Prompt: "Add notification worker?",
				Options: []*genhighbay.RevisionOption{
					{
						Label: "Order API calls Mailer",
						Deltas: []*genhighbay.StudioProposedDelta{
							{Op: "adds_container", Target: "mailer", ContainerKind: new("service")},
							{Op: "adds_call", Target: "order_api", Detail: new("mailer")},
						},
					},
					{
						Label: "Both-new Worker and Queue",
						Deltas: []*genhighbay.StudioProposedDelta{
							{Op: "adds_container", Target: "worker", ContainerKind: new("service")},
							{Op: "adds_container", Target: "queue", ContainerKind: new("store")},
							{Op: "adds_call", Target: "worker", Detail: new("queue")},
						},
					},
				},
			}},
		}
		require.NoError(t, PopulateStudioDiagramViews(snapshot))
		opts := snapshot.Decisions[0].Options
		v0 := findView(t, snapshot.ModelJSON, studioValue(opts[0].DiagramViewKey))
		assert.Empty(t, v0.SoftwareSystemID)
		assert.ElementsMatch(t, []string{"order_api"}, elementIDs(v0))

		v1 := findView(t, snapshot.ModelJSON, studioValue(opts[1].DiagramViewKey))
		assert.Empty(t, v1.SoftwareSystemID)
		assert.Empty(t, elementIDs(v1), "ambiguous both-new option must not pull in arbitrary existing systems")
	})

	// 4. An option with no structural change has nothing to preview, and missing
	//    endpoints never fabricate a view.
	t.Run("no structural change and missing endpoints", func(t *testing.T) {
		t.Parallel()
		stepKey := "step_1"
		snapshot := &genhighbay.StudioSnapshot{
			SubjectKind:  "proposal",
			ComparedWith: "confirmed_revision",
			ModelJSON:    fmt.Sprintf(multiSystemModel, "", "order_api"),
			Areas:        []*genhighbay.StudioArea{{Key: "area_orders", ContainerKey: new("order_api")}},
			Flows: []*genhighbay.StudioFlow{
				{Key: "bound_flow", Steps: []*genhighbay.StudioFlowStep{{Key: stepKey, AreaKey: new("area_orders")}}},
			},
			Decisions: []*genhighbay.RevisionDecision{
				{
					Key: "dec_bound", FlowKey: "bound_flow", StepKey: &stepKey, Prompt: "Keep inline?",
					Options: []*genhighbay.RevisionOption{
						{Label: "Keep inline", NoStructuralChange: true},
						{
							Label: "Call missing target",
							Deltas: []*genhighbay.StudioProposedDelta{
								{Op: "adds_call", Target: "ghost_a", Detail: new("ghost_b")},
							},
						},
					},
				},
			},
		}
		require.NoError(t, PopulateStudioDiagramViews(snapshot))
		assert.Nil(t, snapshot.Decisions[0].Options[0].DiagramViewKey, "an option with no structural change has no preview")
		assert.NotContains(t, snapshot.ModelJSON, "Option scope")
		assert.Nil(t, snapshot.Decisions[0].Options[1].DiagramViewKey, "unresolved endpoints must leave DiagramViewKey nil")
	})

	// 5. Models without a Views section still emit option previews when drawable
	//    and leave ModelJSON unchanged when no option is drawable.
	t.Run("adds_stream never selects a box by the stream's key", func(t *testing.T) {
		t.Parallel()
		topic := func(stream string) *genhighbay.StudioProposedDelta {
			return &genhighbay.StudioProposedDelta{Op: "adds_stream", Target: stream, Detail: new("order.placed")}
		}
		snapshot := &genhighbay.StudioSnapshot{
			SubjectKind: "proposal", ComparedWith: "none",
			ModelJSON:    fmt.Sprintf(multiSystemModel, "", "order_api"),
			PulseStreams: []*genhighbay.StudioPulseStream{{Key: "archive"}},
			Decisions: []*genhighbay.RevisionDecision{{Key: "events", FlowKey: "none", Prompt: "Which events?", Options: []*genhighbay.RevisionOption{
				{Label: "New stream", Deltas: []*genhighbay.StudioProposedDelta{topic("billing")}},
				{Label: "Declared stream", Deltas: []*genhighbay.StudioProposedDelta{topic("archive")}},
				{Label: "Declared stream and a call", Deltas: []*genhighbay.StudioProposedDelta{
					topic("archive"), {Op: "adds_call", Target: "order_api", Detail: new("billing")},
				}},
			}}},
		}
		require.NoError(t, PopulateStudioDiagramViews(snapshot))
		options := snapshot.Decisions[0].Options
		assert.Equal(t, []string{"orders"}, elementIDs(findView(t, snapshot.ModelJSON, studioValue(options[0].DiagramViewKey))),
			"a new stream needs only the system that will hold its box")
		assert.Nil(t, options[1].DiagramViewKey, "a topic on a declared stream has no box to draw")
		assert.ElementsMatch(t, []string{"order_api", "billing"},
			elementIDs(findView(t, snapshot.ModelJSON, studioValue(options[2].DiagramViewKey))))
	})

	t.Run("nil views emits drawable option preview and leaves undrawable model untouched", func(t *testing.T) {
		t.Parallel()
		const noViewsModel = `{"name":"Shop","model":{"softwareSystems":[{"id":"orders","key":"orders","name":"Orders","containers":[{"id":"order_api","key":"order_api","name":"Order API","serviceName":"order_api"}]}]}}`
		undrawable := &genhighbay.StudioSnapshot{
			SubjectKind:  "proposal",
			ComparedWith: "none",
			ModelJSON:    noViewsModel,
			Decisions: []*genhighbay.RevisionDecision{{
				Key: "dec_plain", FlowKey: "unbound", Prompt: "Plain?",
				Options: []*genhighbay.RevisionOption{{Label: "Plain", NoStructuralChange: true}},
			}},
		}
		require.NoError(t, PopulateStudioDiagramViews(undrawable))
		assert.Nil(t, undrawable.Decisions[0].Options[0].DiagramViewKey)
		assert.Equal(t, noViewsModel, undrawable.ModelJSON, "undrawable model without views must stay untouched")

		drawable := &genhighbay.StudioSnapshot{
			SubjectKind:  "proposal",
			ComparedWith: "none",
			ModelJSON:    noViewsModel,
			Decisions: []*genhighbay.RevisionDecision{{
				Key: "dec_mail", FlowKey: "notify", Prompt: "Add Mailer?",
				Options: []*genhighbay.RevisionOption{{
					Label: "Add Mailer",
					Deltas: []*genhighbay.StudioProposedDelta{
						{Op: "adds_container", Target: "mailer", ContainerKind: new("service")},
					},
				}},
			}},
		}
		require.NoError(t, PopulateStudioDiagramViews(drawable))
		v := findView(t, drawable.ModelJSON, studioValue(drawable.Decisions[0].Options[0].DiagramViewKey))
		assert.Equal(t, "orders", v.SoftwareSystemID)
		assert.ElementsMatch(t, []string{"orders"}, elementIDs(v))
	})

	// 6. Repeated step keys across flows resolve adds_confirmation strictly in
	//    the decision's owning flow, stay identical across reversed flow input
	//    orders, and never leak another flow's step into an existing flow that
	//    lacks that step key.
	t.Run("adds_confirmation resolves repeated step keys strictly within the decision flow", func(t *testing.T) {
		t.Parallel()
		billingFlow := &genhighbay.StudioFlow{
			Key: "billing_flow", Title: "Charge customer",
			Steps: []*genhighbay.StudioFlowStep{
				{Key: "confirm", Summary: "Confirm card charge", AreaKey: new("billing_area")},
			},
		}
		ordersFlow := &genhighbay.StudioFlow{
			Key: "orders_flow", Title: "Cancel order",
			Steps: []*genhighbay.StudioFlowStep{
				{Key: "confirm", Summary: "Confirm order cancellation", AreaKey: new("orders_area")},
			},
		}
		auditFlow := &genhighbay.StudioFlow{
			Key: "audit_flow", Title: "Record audit entry",
			Steps: []*genhighbay.StudioFlowStep{
				{Key: "record", Summary: "Write audit log", AreaKey: new("orders_area")},
			},
		}
		build := func(flows []*genhighbay.StudioFlow) *genhighbay.StudioSnapshot {
			return &genhighbay.StudioSnapshot{
				SubjectKind:  "proposal",
				ComparedWith: "none",
				ModelJSON:    fmt.Sprintf(multiSystemModel, "", "order_api"),
				Areas: []*genhighbay.StudioArea{
					{Key: "billing_area", Title: "Billing", ContainerKey: new("billing")},
					{Key: "orders_area", Title: "Orders", ContainerKey: new("order_api")},
				},
				Flows: flows,
				Decisions: []*genhighbay.RevisionDecision{
					{
						Key: "dec_billing_confirm", FlowKey: "billing_flow", Prompt: "Require confirmation before charging?",
						Options: []*genhighbay.RevisionOption{
							{
								Label:  "Require billing confirmation",
								Deltas: []*genhighbay.StudioProposedDelta{{Op: "adds_confirmation", Target: "confirm"}},
							},
						},
					},
					{
						Key: "dec_cancel_confirm", FlowKey: "orders_flow", Prompt: "Require confirmation before canceling?",
						Options: []*genhighbay.RevisionOption{
							{
								Label:  "Require confirmation",
								Deltas: []*genhighbay.StudioProposedDelta{{Op: "adds_confirmation", Target: "confirm"}},
							},
						},
					},
					{
						Key: "dec_missing_confirm", FlowKey: "audit_flow", Prompt: "Require confirmation before auditing?",
						Options: []*genhighbay.RevisionOption{
							{
								Label:  "Require missing step",
								Deltas: []*genhighbay.StudioProposedDelta{{Op: "adds_confirmation", Target: "confirm"}},
							},
						},
					},
				},
			}
		}
		forward := build([]*genhighbay.StudioFlow{billingFlow, ordersFlow, auditFlow})
		reversed := build([]*genhighbay.StudioFlow{auditFlow, ordersFlow, billingFlow})
		require.NoError(t, PopulateStudioDiagramViews(forward))
		require.NoError(t, PopulateStudioDiagramViews(reversed))

		for name, snapshot := range map[string]*genhighbay.StudioSnapshot{"forward": forward, "reversed": reversed} {
			vBilling := findView(t, snapshot.ModelJSON, studioValue(snapshot.Decisions[0].Options[0].DiagramViewKey))
			assert.Equal(t, "orders", vBilling.SoftwareSystemID, name)
			assert.ElementsMatch(t, []string{"billing"}, elementIDs(vBilling),
				"%s: must bind to billing_flow's step owner, never orders_flow's matching step key", name)
			vOrders := findView(t, snapshot.ModelJSON, studioValue(snapshot.Decisions[1].Options[0].DiagramViewKey))
			assert.Equal(t, "orders", vOrders.SoftwareSystemID, name)
			assert.ElementsMatch(t, []string{"order_api"}, elementIDs(vOrders),
				"%s: must bind to orders_flow's step owner, never billing_flow's matching step key", name)
			assert.Nil(t, snapshot.Decisions[2].Options[0].DiagramViewKey,
				"%s: existing flow without that step key must not borrow another flow's step", name)
		}
		assert.Equal(t, forward.ModelJSON, reversed.ModelJSON,
			"ModelJSON must stay identical when flow inputs arrive in reversed order")
	})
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
