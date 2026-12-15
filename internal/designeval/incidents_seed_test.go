// This file verifies that the 3-service incidents_v2 showcase seed under
// testdata/incidents_v2 reads cleanly through ReadSystemDesignFromRoot, parses
// all modular docs/design/ @symbol anchors, and evaluates end to end through
// EvaluateSystem.
package designeval

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testmodule"
)

func TestIncidentsV2SeedEvaluatesEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the Go toolchain; the full suite covers it")
	}

	root, err := os.OpenRoot("testdata/incidents_v2")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })

	authored, _, err := ReadSystemDesignFromRoot(root)
	require.NoError(t, err)
	assert.Contains(t, authored, "design/design.go")
	assert.Contains(t, authored, "design/events.go")
	assert.Contains(t, authored, "design/stories/incidents.go")
	assert.Contains(t, authored, "services/intake/design/design.go")
	assert.Contains(t, authored, "services/correlator/design/design.go")
	assert.Contains(t, authored, "services/commander/design/design.go")
	assert.Contains(t, authored, "diagram/model/model.go")
	assert.Contains(t, authored, "docs/design/index.md")
	assert.Contains(t, authored, "docs/design/intake.md")
	assert.Contains(t, authored, "docs/design/correlator.md")
	assert.Contains(t, authored, "docs/design/commander.md")
	assert.Contains(t, authored, "docs/design/decisions/rollback_gate.md")

	files := make(map[string]string, len(authored)+1)
	for k, v := range authored {
		files[k] = v
	}
	// Keep the example's pins independent of the evaluator's minimums so
	// raising one would catch a compatibility regression after update.
	const (
		storyVersion = "v0.0.0-20261206235228-f92b7124876d"
		goaVersion   = "v3.35.1-0.20261103205041-35e789e8f9b1"
		goaAIVersion = "v0.91.0"
		modelVersion = "v1.16.12-0.20261202183701-121f780f5bae"
	)
	files["go.mod"] = "module example.com/incidents\n\ngo 1.24\n\nrequire (\n" +
		"\tgithub.com/goadesign/highbay/story " + storyVersion + "\n" +
		"\tgoa.design/goa-ai " + goaAIVersion + "\n" +
		"\tgoa.design/goa/v3 " + goaVersion + "\n" +
		"\tgoa.design/model " + modelVersion + "\n" +
		")\n"
	tidied := testmodule.Tidy(t, files)
	manifests := map[string]string{
		"go.mod": tidied["go.mod"],
		"go.sum": tidied["go.sum"],
	}

	updates, err := testEvaluator.InspectModuleFloors(t.Context(), manifests, nil)
	require.NoError(t, err)
	require.Empty(t, updates, "the project is compatible at its selected versions")

	sysEval, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: authored, Manifests: manifests})
	require.NoError(t, err)
	for _, diagnostic := range sysEval.Diagnostics {
		t.Errorf("%s: %s", diagnostic.Code, diagnostic.Message)
	}
	assert.Equal(t, OutcomeSucceeded, sysEval.Outcome)
	require.NotEmpty(t, sysEval.ModelJSON)
	assert.Contains(t, sysEval.ModelJSON, `"serviceName":"intake"`)
	assert.Contains(t, sysEval.ModelJSON, `"key":"read_correlation"`)
	for module, version := range map[string]string{
		harnessGoaModule:   goaVersion,
		harnessGoaAIModule: goaAIVersion,
		harnessModelModule: modelVersion,
		harnessStoryModule: storyVersion,
	} {
		selected, checksum, found := strings.Cut(sysEval.DesignDeps[module], "#")
		assert.True(t, found, "%s has a recorded checksum", module)
		assert.Equal(t, version, selected, module)
		assert.Regexp(t, `^h1:[A-Za-z0-9+/]+={0,2}$`, checksum, module)
	}
	assert.NotContains(t, sysEval.DesignDeps, "example.com/incidents", "authored files already bind the main module")
	assert.Contains(t, sysEval.Declarations, "Service:intake/Method:ingest_alert")
	assert.Contains(t, sysEval.Declarations, "Service:intake/Method:stream_timeline")
	assert.Contains(t, sysEval.Declarations, "Service:intake/Method:read_error_spans")
	assert.Contains(t, sysEval.Declarations, "Service:correlator/Method:get_correlation")
	assert.Contains(t, sysEval.Declarations, "Service:commander/Method:triage_incident")
	assert.Contains(t, sysEval.Declarations, "Service:commander/Method:confirm_mitigation")
	require.NotNil(t, sysEval.ParsedDocs)
	assert.True(t, sysEval.ParsedDocs.HasModularIndex)
	assert.Contains(t, sysEval.ParsedDocs.ServiceDocs, "intake")
	assert.Contains(t, sysEval.ParsedDocs.ServiceDocs, "correlator")
	assert.Contains(t, sysEval.ParsedDocs.ServiceDocs, "commander")
	assert.Contains(t, sysEval.ParsedDocs.DecisionDocs, "rollback_gate")
	assert.GreaterOrEqual(t, len(sysEval.ParsedDocs.Refs), 10)
	require.Len(t, sysEval.ServiceContracts, 3)
	contracts := make(map[string]*genhighbay.StudioServiceContract, len(sysEval.ServiceContracts))
	for _, svc := range sysEval.ServiceContracts {
		contracts[svc.ServiceKey] = svc
	}
	assert.ElementsMatch(t, []string{"http", "sse", "mcp", "pulse"}, contracts["intake"].Transports)
	assert.Contains(t, contracts["correlator"].Transports, "grpc")
	require.Len(t, contracts["correlator"].Methods, 1)
	correlation := contracts["correlator"].Methods[0]
	assert.Equal(t, "grpc/get_correlation", correlation.ExposureKey)
	require.Len(t, correlation.Payload.Fields, 1)
	field := correlation.Payload.Fields[0]
	assert.Equal(t, "incident_id", field.Name)
	assert.True(t, field.Required)
	assert.Equal(t, new(1), field.Number)
	assert.Equal(t, new(1), field.Value.Validation.MinLength)
	require.Len(t, correlation.Callers, 1)
	assert.Equal(t, "read_correlation", correlation.Callers[0].RelationshipKey)
	assert.Equal(t, new("commander"), correlation.Callers[0].ServiceKey)
	assert.True(t, slices.ContainsFunc(correlation.Wire.Responses, func(response *genhighbay.StudioWireResponse) bool {
		return response.Code != nil && *response.Code == 5 && studioValue(response.ErrorName) == "not_found"
	}))
	timeline := slices.IndexFunc(contracts["intake"].Methods, func(method *genhighbay.StudioMethod) bool {
		return method.ExposureKey == "http_sse/stream_timeline"
	})
	require.NotEqual(t, -1, timeline)
	stream := contracts["intake"].Methods[timeline]
	assert.Equal(t, []*genhighbay.StudioMethodRoute{{Verb: "GET", Path: "/incidents/{incident_id}/events"}}, stream.Wire.Routes)
	require.Len(t, stream.Wire.RequestFields, 1)
	assert.Equal(t, "path", stream.Wire.RequestFields[0].Location)
	assert.Equal(t, "incident_id", stream.Wire.RequestFields[0].WireName)
	assert.NotNil(t, stream.StreamingResult.TypeKey)
	spans := slices.IndexFunc(contracts["intake"].Methods, func(method *genhighbay.StudioMethod) bool {
		return method.ExposureKey == "mcp_tool/read_error_spans"
	})
	require.NotEqual(t, -1, spans)
	tool := contracts["intake"].Methods[spans]
	assert.Equal(t, new("tools/call"), tool.Wire.ProtocolMethod)
	assert.Equal(t, []*genhighbay.StudioMethodRoute{{Verb: "POST", Path: "/mcp"}}, tool.Wire.Routes)
	assert.NotNil(t, tool.Wire.Request)
	require.Len(t, tool.Wire.Responses, 1)
	assert.NotNil(t, tool.Wire.Responses[0].Body)
	assert.Len(t, contracts["correlator"].Dispatches, 2)
	assert.Len(t, contracts["correlator"].Processes, 2)
	assert.Len(t, contracts["correlator"].Subscribes, 1)
	require.NotNil(t, contracts["commander"].DocFile)
	assert.Equal(t, "docs/design/commander.md", *contracts["commander"].DocFile)
	assert.True(t, slices.ContainsFunc(contracts["commander"].AgentTools, func(tool *genhighbay.ToolContract) bool {
		return tool.Name == "execute_canary_rollback" && tool.RequiresConfirmation
	}), "the commander contract includes the tool's compiled confirmation requirement")
	assert.True(t, sysEval.Structural.Confirmations[ConfirmationSnapKey("auto_triage_and_rollback", "execute_rollback")])
	require.Len(t, sysEval.Flows, 1)
	assert.True(t, sysEval.Flows[0].Complete)
	assumptions := make(map[string][]string)
	for _, step := range sysEval.Flows[0].Steps {
		if step.Key == "execute_rollback" || step.Key == "rollback_rejected" {
			assumptions[step.Key] = step.Assumptions
		} else {
			assert.Equal(t, []string{}, step.Assumptions, "%s", step.Key)
		}
	}
	assert.Equal(t, map[string][]string{
		"execute_rollback": {
			"The rollback status uses the release tag.",
			"The completion notice shows timestamps in UTC.",
		},
		"rollback_rejected": {"The rejection notice shows the current release first."},
	}, assumptions)
	require.Len(t, sysEval.Stories, 1)
	require.Len(t, sysEval.Stories[0].Flows, 1)
	var kinds []string
	for _, step := range sysEval.Stories[0].Flows[0].Steps {
		kinds = append(kinds, step.Kind)
	}
	assert.Equal(t, []string{"start", "step", "step", "step", "step", "step", "step", "outcome"}, kinds,
		"causal steps reach the Story summary as start, step and outcome")
	assert.Equal(t, []string{"sev1_checkout_canary"}, sysEval.Stories[0].Flows[0].ExampleIDs)
	require.Len(t, sysEval.Decisions, 1)
	assert.Equal(t, "rollback_gate", sysEval.Decisions[0].Key)
	require.Len(t, sysEval.Decisions[0].Options, 2)
	assert.Equal(t, new("Only the on-call responder can confirm a rollback before it runs."),
		sysEval.Decisions[0].Options[0].Commitment)
	assert.True(t, sysEval.Decisions[0].Options[1].Draft)
	assert.Nil(t, sysEval.Decisions[0].Options[1].Commitment)
	require.Len(t, sysEval.PulseStreams, 1)
	topic := sysEval.PulseStreams[0].Topics["mitigation.completed"]
	require.NotNil(t, topic)
	assert.Equal(t, "MitigationCompletedEvent", topic.TypeName)
	assert.True(t, slices.ContainsFunc(sysEval.PulseStreams[0].Types, func(typ *genhighbay.StudioContractType) bool {
		return topic.TypeKey != nil && typ.TypeKey == *topic.TypeKey && len(typ.Value.Fields) == 3
	}))
	require.Len(t, sysEval.PulsePools, 1)
	job := sysEval.PulsePools[0].Jobs["scan_trace_anomalies"]
	require.NotNil(t, job)
	assert.Equal(t, "DiagnosticJobPayload", job.TypeName)
	assert.True(t, slices.ContainsFunc(sysEval.PulsePools[0].Types, func(typ *genhighbay.StudioContractType) bool {
		return job.TypeKey != nil && typ.TypeKey == *job.TypeKey && len(typ.Value.Fields) == 3
	}))
	var opens, parallel, inspect, rejection bool
	for _, tick := range sysEval.TraceTicks {
		if studioValue(tick.ExampleKey) != "sev1_checkout_canary" {
			continue
		}
		if tick.BranchLabel == nil && len(tick.Steps) == 2 && tick.Steps[0].StepKey == "diff_deploy_worker" {
			assert.Equal(t, "scan_traces_worker", tick.Steps[1].StepKey)
			parallel = true
		}
		for _, step := range tick.Steps {
			assert.False(t, step.Unbound, "%s", step.StepKey)
			if step.StepKey == "webhook_arrives" {
				assert.Contains(t, step.C4EdgeKeys, "post_alert_webhook")
				opens = true
			}
			if tick.BranchLabel == nil && step.StepKey == "agent_triages" {
				assert.ElementsMatch(t, []string{"read_correlation", "read_spans_mcp"}, step.C4EdgeKeys)
				assert.Contains(t, studioValue(step.ValueSummary), "25 spans")
				inspect = true
			}
			if step.StepKey == "rollback_rejected" {
				assert.Equal(t, "responder_rejects_rollback", studioValue(tick.BranchLabel))
				rejection = true
			}
		}
	}
	assert.True(t, opens, "the trigger lights the paging service's inbound relationship")
	assert.True(t, parallel, "both worker steps share a tick")
	assert.True(t, inspect, "the example includes both contract edges and the observed intermediate value")
	assert.True(t, rejection, "the alternate path includes its outcome")

	t.Run("valid draft keeps its live flow", func(t *testing.T) {
		draft := map[string]string{
			"design/design.go": `package design
import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("An early incident draft", func() {
	Actor("pager", "Pager")
	Area("alerts", "Alerts", func() { InContainer("planned_intake") })
	Flow("ingest", "Receive an alert", func() {
		Trigger("receive", "pager", "Notify the intake service", func() {
			InArea("alerts")
			Calls("intake", "ingest_alert")
		})
	})
})
`,
		}
		result, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: draft, Manifests: manifests})
		require.NoError(t, err)
		assert.Equal(t, OutcomeSucceededWithDiagnostics, result.Outcome)
		assert.Empty(t, result.ModelJSON)
		require.Len(t, result.Flows, 1)
		assert.False(t, result.Flows[0].Complete)
		require.Len(t, result.TraceTicks, 1)
		assert.True(t, result.TraceTicks[0].Steps[0].Unbound)
		require.Len(t, result.Diagnostics, 2)
		for _, diagnostic := range result.Diagnostics {
			assert.Equal(t, "unresolved_key", diagnostic.Code)
			assert.Equal(t, "ingest", studioValue(diagnostic.TargetKey))
			assert.Equal(t, "ingest", studioValue(diagnostic.FlowKey))
		}
	})

	t.Run("unresolved documentation keeps valid service and model data", func(t *testing.T) {
		draft := maps.Clone(authored)
		delete(draft, "docs/design/intake.md")
		draft["docs/design/index.md"] += "\nSee @method:intake.nonexistent.\n"
		draft["design/stories/incidents.go"] += `
var _ = Story("Early intake draft", func() {
	Actor("responder", "Responder")
	Flow("intake", "Draft alternate intake", func() {
		Trigger("receive", "responder", "Receive an alert")
	})
})
`
		result, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: draft, Manifests: manifests})
		require.NoError(t, err)
		assert.Equal(t, sysEval.ModelJSON, result.ModelJSON)
		assert.Len(t, result.ServiceContracts, 3)
		require.Len(t, result.Diagnostics, 3)
		assert.Equal(t, "unresolved_key", result.Diagnostics[0].Code)
		assert.Equal(t, "intake", studioValue(result.Diagnostics[0].FlowKey))
		assert.Equal(t, "missing_doc_anchor", result.Diagnostics[1].Code)
		assert.Nil(t, result.Diagnostics[1].FlowKey)
		assert.Equal(t, "missing_service_doc", result.Diagnostics[2].Code)
		assert.Equal(t, "intake", studioValue(result.Diagnostics[2].TargetKey))
		assert.Nil(t, result.Diagnostics[2].FlowKey, "the service error stays separate from the unfinished intake Flow")
	})

	t.Run("missing C4 call keeps its authored Story steps", func(t *testing.T) {
		draft := maps.Clone(authored)
		const path = "diagram/model/model.go"
		const edgeCall = `Calls("read_error_spans")`
		require.Contains(t, draft[path], edgeCall)
		draft[path] = strings.Replace(draft[path], edgeCall, "", 1)
		result, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: draft, Manifests: manifests})
		require.NoError(t, err)
		assert.Equal(t, OutcomeSucceededWithDiagnostics, result.Outcome)
		require.Len(t, result.Flows, 1)
		assert.True(t, result.Flows[0].Complete)
		assert.True(t, slices.ContainsFunc(result.Diagnostics, func(diagnostic *genhighbay.StudioDesignDiagnostic) bool {
			return diagnostic.Code == "missing_c4_edge" && studioValue(diagnostic.FlowKey) == "auto_triage_and_rollback" &&
				strings.Contains(diagnostic.Message, "read_error_spans")
		}))
	})

	t.Run("container kinds follow the evaluated contracts", func(t *testing.T) {
		draft := maps.Clone(authored)
		const path = "diagram/model/model.go"
		draft[path] = replaceFixture(t, draft[path], `Correlator = Container(`, `Container("Incident archive", "Stores incident history", "SQL", func() {
			Key("incident_archive")
		})
		Correlator = Container(`)
		result, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: draft, Manifests: manifests})
		require.NoError(t, err)
		assert.Empty(t, VerifyOptionTransition("new-containers", OptionExpectation{
			OptionLabel: "Add the incident containers",
			Deltas: []OptionDeltaSpec{
				{Kind: "adds_container", TargetKey: "intake", ContainerKind: "service"},
				{Kind: "adds_container", TargetKey: "intake", ContainerKind: "mcp"},
				{Kind: "adds_container", TargetKey: "commander", ContainerKind: "agent"},
				{Kind: "adds_container", TargetKey: "incident_archive", ContainerKind: "store"},
				{Kind: "adds_container", TargetKey: "deploy_controller", ContainerKind: "external"},
			},
		}, StructuralSnapshot{}, result.Structural))
	})

	for _, tc := range []struct {
		name, path, before, after string
	}{
		{
			"state ownership", "design/stories/incidents.go",
			`OwnsState("incidents", "error_spans")`, `OwnsState("incidents", "error_spans", "delivery_attempts")`,
		},
		{
			"Goa declaration", "services/intake/design/design.go",
			`Export(IntakeMCPTools)`, `Method("count_dropped_alerts", func() { Result(Int) })
	Export(IntakeMCPTools)`,
		},
	} {
		t.Run("container changed by "+tc.name, func(t *testing.T) {
			draft := maps.Clone(authored)
			draft[tc.path] = replaceFixture(t, draft[tc.path], tc.before, tc.after)
			result, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: draft, Manifests: manifests})
			require.NoError(t, err)
			assert.Empty(t, VerifyOptionTransition("change-intake", OptionExpectation{
				OptionLabel: "Change the intake container",
				Deltas:      []OptionDeltaSpec{{Kind: "changes_container", TargetKey: "intake"}},
			}, sysEval.Structural, result.Structural))
			assert.NotEmpty(t, VerifyOptionTransition("no-change", OptionExpectation{
				OptionLabel: "Keep the same contract", NoStructuralChange: true,
			}, sysEval.Structural, result.Structural))
		})
	}

	t.Run("visual person arrow still resolves without changing service structure", func(t *testing.T) {
		draft := maps.Clone(authored)
		const path = "diagram/model/model.go"
		draft[path] = replaceFixture(t, draft[path], `Calls("ingest_alert", "stream_timeline")`, `Calls("stream_timeline")`)
		draft[path] = replaceFixture(t, draft[path], "Key(\"watch_timeline\")\n\t\t\tTransport(\"http\")", `Key("watch_timeline")`)
		result, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: draft, Manifests: manifests})
		require.NoError(t, err)
		assert.Empty(t, result.Diagnostics, "a visual Person relationship needs no client transport")
		assert.Contains(t, result.Bindings.EdgeKeys[CallEdgeLookupKey("oncall_engineer", "intake", "stream_timeline")], "watch_timeline")
		assert.Equal(t, sysEval.Structural, result.Structural)
		assert.Empty(t, AffectedServices(sysEval, result, authored, draft, nil))

		// The Model container's key can differ from the exact Goa service name.
		draft[path] = replaceFixture(t, draft[path], `Key("intake")`, `Key("gateway")`)
		const storyPath = "design/stories/incidents.go"
		draft[storyPath] = replaceFixture(t, draft[storyPath], `InContainer("intake")`, `InContainer("gateway")`)
		result, err = testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: draft, Manifests: manifests})
		require.NoError(t, err)
		assert.Empty(t, result.Diagnostics)
		assert.Contains(t, result.Bindings.EdgeKeys[CallEdgeLookupKey("oncall_engineer", "gateway", "stream_timeline")], "watch_timeline")
	})

	t.Run("visual person arrow with a transport must match the mounted service", func(t *testing.T) {
		draft := maps.Clone(authored)
		const path = "diagram/model/model.go"
		draft[path] = replaceFixture(t, draft[path], "Key(\"watch_timeline\")\n\t\t\tTransport(\"http\")", "Key(\"watch_timeline\")\n\t\t\tTransport(\"grpc\")")
		result, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: draft, Manifests: manifests})
		require.NoError(t, err)
		assert.True(t, slices.ContainsFunc(result.Diagnostics, func(item *genhighbay.StudioDesignDiagnostic) bool {
			return item.Code == "unresolved_key" && studioValue(item.TargetKey) == "watch_timeline"
		}), "the visual relationship explicitly names a transport that does not serve this operation")
		assert.NotContains(t, result.Bindings.EdgeKeys[CallEdgeLookupKey("oncall_engineer", "intake", "stream_timeline")], "watch_timeline")
	})

	t.Run("Calls to a visual endpoint needs a contract", func(t *testing.T) {
		draft := maps.Clone(authored)
		const path = "diagram/model/model.go"
		draft[path] = replaceFixture(t, draft[path], "Key(\"deploy_controller\")\n\t\tExternal()", `Key("deploy_controller")`)
		result, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: draft, Manifests: manifests})
		require.NoError(t, err)
		assert.True(t, slices.ContainsFunc(result.Diagnostics, func(item *genhighbay.StudioDesignDiagnostic) bool {
			return item.Code == "unresolved_key" && studioValue(item.TargetKey) == "exec_rollback"
		}), "an edge with Calls needs a callable target")
	})

	t.Run("mixed SSE result records the event signature", func(t *testing.T) {
		draft := maps.Clone(authored)
		const path = "services/intake/design/design.go"
		draft[path] = replaceFixture(t, draft[path], `StreamingResult(TimelineEvent)`, `Result(String)
		StreamingResult(TimelineEvent)`)
		result, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: draft, Manifests: manifests})
		require.NoError(t, err)
		const declaration = "Service:intake/Method:stream_timeline"
		assert.Contains(t, result.Declarations[declaration], `"streaming_result"`)
		assert.Contains(t, result.Declarations[declaration], `"incident_id"`)
	})

	t.Run("ServiceGenerated isolates server CLI, MCP JSON-RPC routes, and MCP package collisions", func(t *testing.T) {
		// 1. Changing intake's MCP JSON-RPC route updates ServiceGenerated:intake
		// without affecting sibling services correlator or commander.
		mcpRouteDraft := maps.Clone(authored)
		const intakePath = "services/intake/design/design.go"
		mcpRouteDraft[intakePath] = replaceFixture(t, mcpRouteDraft[intakePath], `POST("/mcp")`, `POST("/v2/mcp")`)
		mcpRouteEval, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: mcpRouteDraft, Manifests: manifests})
		require.NoError(t, err)
		assert.NotEmpty(t, sysEval.Declarations["ServiceGenerated:intake"])
		assert.NotEqual(t, sysEval.Declarations["ServiceGenerated:intake"], mcpRouteEval.Declarations["ServiceGenerated:intake"])
		assert.Equal(t, sysEval.Declarations["ServiceGenerated:correlator"], mcpRouteEval.Declarations["ServiceGenerated:correlator"])
		assert.Equal(t, sysEval.Declarations["ServiceGenerated:commander"], mcpRouteEval.Declarations["ServiceGenerated:commander"])
		assert.Equal(t, []string{"intake"}, AffectedServices(sysEval, mcpRouteEval, nil, nil, nil))

		// 2. API("orders") matching Service("orders") alongside Service("payments"),
		// plus Service("mcp logs") (HTTP-only) colliding with MCP Service("logs").
		collisionBase := map[string]string{
			"design/design.go": `package design
import (
	. "goa.design/goa/v3/dsl"
	. "goa.design/goa-ai/dsl"
)
var _ = API("orders", func() {})
var _ = Service("orders", func() {
	Method("get", func() {
		Result(String)
		HTTP(func() { GET("/orders") })
	})
})
var _ = Service("payments", func() {
	Method("charge", func() {
		Result(String)
		HTTP(func() { POST("/payments/v1") })
	})
})
var _ = Service("mcp logs", func() {
	Method("tail", func() {
		Result(String)
		HTTP(func() { GET("/logs/http") })
	})
})
var _ = Service("logs", func() {
	MCP("logs-mcp", "1.0.0")
	JSONRPC(func() { POST("/logs/mcp/v1") })
	Method("query", func() {
		Payload(func() { Attribute("q", String, "Log query") })
		Result(String)
		Tool("query_logs", "Query logs")
		JSONRPC(func() {})
	})
})
`,
		}
		baseCollisionEval, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: collisionBase, Manifests: manifests})
		require.NoError(t, err)
		for _, svc := range []string{"orders", "payments", "mcp logs", "logs"} {
			assert.NotEmpty(t, baseCollisionEval.Declarations["ServiceGenerated:"+svc], "missing ServiceGenerated:%s", svc)
		}
		assert.Equal(t, "query", baseCollisionEval.Declarations["MCPMethodTarget:logs/query_logs"])

		// Edit payments only: gen/http/cli/orders/cli.go changes, yet orders stays untouched.
		paymentsEdited := map[string]string{
			"design/design.go": replaceFixture(t, collisionBase["design/design.go"], `POST("/payments/v1")`, `POST("/payments/v2")`),
		}
		paymentsEval, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: paymentsEdited, Manifests: manifests})
		require.NoError(t, err)
		assert.NotEqual(t, baseCollisionEval.Declarations["ServiceGenerated:payments"], paymentsEval.Declarations["ServiceGenerated:payments"])
		assert.Equal(t, baseCollisionEval.Declarations["ServiceGenerated:orders"], paymentsEval.Declarations["ServiceGenerated:orders"], "server-scoped CLI must not contaminate orders")
		assert.Equal(t, baseCollisionEval.Declarations["ServiceGenerated:mcp logs"], paymentsEval.Declarations["ServiceGenerated:mcp logs"])
		assert.Equal(t, baseCollisionEval.Declarations["ServiceGenerated:logs"], paymentsEval.Declarations["ServiceGenerated:logs"])

		// Edit logs MCP route only: synthetic mcp_logs2 changes, leaving HTTP "mcp logs" untouched.
		logsEdited := map[string]string{
			"design/design.go": replaceFixture(t, collisionBase["design/design.go"], `POST("/logs/mcp/v1")`, `POST("/logs/mcp/v2")`),
		}
		logsEval, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: logsEdited, Manifests: manifests})
		require.NoError(t, err)
		assert.NotEqual(t, baseCollisionEval.Declarations["ServiceGenerated:logs"], logsEval.Declarations["ServiceGenerated:logs"])
		assert.Equal(t, baseCollisionEval.Declarations["ServiceGenerated:mcp logs"], logsEval.Declarations["ServiceGenerated:mcp logs"], "MCP service logs must not collide with HTTP service mcp logs")
		assert.Equal(t, baseCollisionEval.Declarations["ServiceGenerated:orders"], logsEval.Declarations["ServiceGenerated:orders"])

		// Edit HTTP "mcp logs" only: gen/mcp_logs/ changes, leaving MCP service "logs" untouched.
		mcpLogsEdited := map[string]string{
			"design/design.go": replaceFixture(t, collisionBase["design/design.go"], `GET("/logs/http")`, `GET("/logs/http/v2")`),
		}
		mcpLogsEval, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: mcpLogsEdited, Manifests: manifests})
		require.NoError(t, err)
		assert.NotEqual(t, baseCollisionEval.Declarations["ServiceGenerated:mcp logs"], mcpLogsEval.Declarations["ServiceGenerated:mcp logs"])
		assert.Equal(t, baseCollisionEval.Declarations["ServiceGenerated:logs"], mcpLogsEval.Declarations["ServiceGenerated:logs"], "HTTP service mcp logs must not contaminate MCP service logs")
	})

	t.Run("explicit connections, unused area and repeated decision", func(t *testing.T) {
		draft := map[string]string{
			"design/design.go": `package design
import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("A handoff in progress", func() {
	Actor("responder", "Responder")
	Area("unused", "Unused responsibility", func() { InContainer("missing") })
	Flow("handoff", "Escalate report", func() {
		Trigger("open", "responder", "Open the report")
		Happens("send", "The responder sends the report", func() { After("open") })
		Happens("accepted", "The report reaches the next owner", func() {
			After("send")
			AsOutcome()
		})
		Decision("mode", "How to send it?", func() { DraftOption("Page") })
	})
	Flow("followup", "Follow up", func() {
		Decision("mode", "How to follow up?", func() { DraftOption("Call") })
	})
})
`,
		}
		result, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: draft, Manifests: manifests})
		require.NoError(t, err)
		require.Len(t, result.Flows, 2)
		require.Len(t, result.Flows[0].Steps, 3)
		assert.Empty(t, result.Flows[0].Steps[0].After)
		assert.Equal(t, []string{"open"}, result.Flows[0].Steps[1].After)
		assert.Equal(t, []string{"send"}, result.Flows[0].Steps[2].After)
		require.Len(t, result.TraceTicks, 3)
		for i, tick := range result.TraceTicks {
			assert.Equal(t, i, tick.TickIndex)
		}
		require.Len(t, result.Decisions, 1)
		for _, key := range []string{"unused", "mode"} {
			assert.True(t, slices.ContainsFunc(result.Diagnostics, func(item *genhighbay.StudioDesignDiagnostic) bool {
				return item.Code == "unresolved_key" && studioValue(item.TargetKey) == key
			}), "diagnostic for %s", key)
		}
	})
	t.Run("retired step kind cannot enter the Studio graph", func(t *testing.T) {
		draft := map[string]string{
			"design/design.go": `package design
import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("Handoff", func() {
	Actor("responder", "Responder")
	Flow("handoff", "Escalate report", func() {
		StartsWith("open", "responder", "Open the report")
		Outcome("accepted", "responder", "The report reaches the next owner")
	})
})
`,
		}
		_, err := testEvaluator.EvaluateSystem(t.Context(), SystemSnapshot{Authored: draft, Manifests: manifests})
		require.ErrorContains(t, err, `flow "handoff" uses retired Story step kind "start" at "open"`)
	})
}

// replaceFixture keeps each scenario's mutation pinned to exactly one source site.
func replaceFixture(t *testing.T, content, before, after string) string {
	t.Helper()
	require.Equal(t, 1, strings.Count(content, before), "fixture changed around %q", before)
	return strings.Replace(content, before, after, 1)
}
