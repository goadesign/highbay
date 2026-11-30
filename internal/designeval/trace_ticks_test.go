package designeval

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompileTraceTicksParallelReactionsMultiEdgeAndServiceContainerMap(t *testing.T) {
	flow := TraceFlowSpec{
		Key: "mitigate-incident",
		Steps: []TraceStepSpec{
			{
				Key:      "alert-webhook",
				ActorKey: "pager",
				Kind:     "trigger",
				AreaKey:  "ingestion",
				// Service "correlator_svc" lives in C4 Container "correlator-node",
				// AND step also publishes to incident_events -> BOTH edges must resolve!
				Calls:        []TraceCallRef{{ServiceKey: "correlator_svc", OperationKey: "open_incident"}},
				Publications: []TraceStreamRef{{StreamKey: "incident_events", Topic: "incident.opened"}},
			},
			{
				Key:       "collect-deploy-diff",
				Kind:      "reaction",
				AreaKey:   "correlation",
				AfterKeys: []string{"alert-webhook"},
				Calls:     []TraceCallRef{{ServiceKey: "intake_svc", OperationKey: "query_recent_deploys"}},
				IsOutcome: true,
			},
			{
				Key:       "propose-rollback",
				Kind:      "reaction",
				AreaKey:   "command",
				AfterKeys: []string{"alert-webhook"},
				Calls:     []TraceCallRef{{ServiceKey: "intake_svc", OperationKey: "read_error_spans"}},
				IsOutcome: true,
			},
		},
		Branches: []TraceBranchSpec{
			{
				Label: "false-positive",
				Steps: []TraceStepSpec{
					{
						Key:       "auto-close",
						Kind:      "happens",
						AreaKey:   "correlation",
						AfterKeys: []string{"alert-webhook"},
						IsOutcome: true,
					},
				},
			},
		},
	}

	bindings := CrossLayerBindings{
		AreaContainers: map[string]string{
			"ingestion":   "intake",
			"correlation": "correlator-node",
			"command":     "commander",
		},
		ServiceContainers: map[string]string{
			"intake_svc":     "intake",
			"correlator_svc": "correlator-node",
		},
		Containers: map[string]bool{
			"intake":          true,
			"correlator-node": true,
			"commander":       true,
		},
		EdgeKeys: map[string][]string{
			CallEdgeLookupKey("intake", "correlator-node", "open_incident"):        {"edge-intake-correlator", "second-edge"},
			StreamEdgeLookupKey("intake", "incident_events", "incident.opened"):    {"edge-intake-stream"},
			CallEdgeLookupKey("correlator-node", "intake", "query_recent_deploys"): {"edge-correlator-mcp"},
			CallEdgeLookupKey("commander", "intake", "read_error_spans"):           {"edge-commander-mcp"},
		},
		Operations: map[string]bool{
			contractOperationKey("call", "correlator_svc", "open_incident"):     true,
			contractOperationKey("event", "incident_events", "incident.opened"): true,
			contractOperationKey("call", "intake_svc", "query_recent_deploys"):  true,
			contractOperationKey("call", "intake_svc", "read_error_spans"):      true,
		},
	}

	ex := &TraceExampleSpec{
		Key:    "Elevated5xx",
		Input:  `{"service":"checkout-gw","error_rate":0.18}`,
		Expect: `{"action":"canary_rollback_proposed"}`,
	}

	ticks, err := CompileTraceTicks(flow, bindings, ex)
	require.NoError(t, err)
	require.Len(t, ticks, 4)

	// Tick 0: Trigger resolves BOTH the gRPC call edge and the Pulse stream edge!
	assert.Equal(t, TraceStepCue{
		StepKey:      "alert-webhook",
		AreaKey:      "ingestion",
		ContainerKey: "intake",
		C4EdgeKeys:   []string{"edge-intake-correlator", "second-edge", "edge-intake-stream"},
		ContractRef:  "correlator_svc.open_incident, incident_events.incident.opened",
		ValueSummary: `{"service":"checkout-gw","error_rate":0.18}`,
		Unbound:      false,
	}, ticks[0].Steps[0])

	// Tick 1: Parallel fan-out lights BOTH correlator-node and commander simultaneously!
	require.Len(t, ticks[1].Steps, 2)
	assert.Equal(t, "correlator-node", ticks[1].Steps[0].ContainerKey)
	assert.Equal(t, []string{"edge-correlator-mcp"}, ticks[1].Steps[0].C4EdgeKeys)
	assert.False(t, ticks[1].Steps[0].Unbound)
	assert.Equal(t, "commander", ticks[1].Steps[1].ContainerKey)
	assert.Equal(t, []string{"edge-commander-mcp"}, ticks[1].Steps[1].C4EdgeKeys)
	assert.False(t, ticks[1].Steps[1].Unbound)

	// Removing ONLY the second edge ("edge-intake-stream") on Tick 0 MUST mark Unbound=true!
	delete(bindings.EdgeKeys, StreamEdgeLookupKey("intake", "incident_events", "incident.opened"))
	ticksMissingSecondEdge, err := CompileTraceTicks(flow, bindings, nil)
	require.NoError(t, err)
	assert.True(t, ticksMissingSecondEdge[0].Steps[0].Unbound, "missing second C4 edge must mark step Unbound=true")
	assert.Equal(t, []string{"edge-intake-correlator", "second-edge"}, ticksMissingSecondEdge[0].Steps[0].C4EdgeKeys)
}

func TestVerifyOptionTransitionRejectsNoOpsAndAttributesSupersessionAccurately(t *testing.T) {
	const flowKey = "investigation"
	currentGate := ConfirmationSnapKey(flowKey, "existing-gate")
	otherGate := ConfirmationSnapKey("different-flow", "execute-rollback")
	r0 := StructuralSnapshot{
		Containers: map[string]ContainerSnap{
			"intake":    {Kind: "service", Fingerprint: "fp-intake-1"},
			"commander": {Kind: "service", Fingerprint: "fp-cmd-1"},
		},
		Calls: map[string]CallSnap{
			CallSnapKey("commander", "intake", "read_error_spans"): {MCP: "sig-1"},
		},
		Streams: map[string]bool{
			StreamSnapKey("incident_events", "incident.opened"): true,
		},
		Confirmations: map[string]bool{
			currentGate: true,
			otherGate:   true,
		},
		AreaContainers: map[string]string{
			"command": "commander",
		},
	}

	// 1. Every delta kind rejects a no-op where before == after!
	noOpDeltas := []OptionDeltaSpec{
		{Kind: "adds_call", TargetKey: "commander", SecondaryKey: "intake", Transport: "mcp", Operation: "read_error_spans"},
		{Kind: "changes_call", TargetKey: "commander", SecondaryKey: "intake", Transport: "mcp", Operation: "read_error_spans"},
		{Kind: "removes_call", TargetKey: "commander", SecondaryKey: "intake", Operation: "nonexistent"},
		{Kind: "adds_stream", TargetKey: "incident_events", SecondaryKey: "incident.opened"},
		{Kind: "adds_confirmation", TargetKey: "existing-gate"},
		{Kind: "moves_area", TargetKey: "command", SecondaryKey: "commander"},
	}
	for _, d := range noOpDeltas {
		diags := VerifyOptionTransition("dec-noop", OptionExpectation{
			FlowKey:     flowKey,
			OptionLabel: "No-op option",
			Deltas:      []OptionDeltaSpec{d},
		}, r0, r0)
		require.Len(t, diags, 1, "expected no-op %s to be rejected", d.Kind)
		assert.Equal(t, CodeOptionMismatch, diags[0].Code)
	}

	// 2. Genuine transition R0 -> R1 passes, and supersession distinguishes a
	// later Decision transition from an intervening manual edit before that Decision.
	opt1 := OptionExpectation{
		FlowKey:     flowKey,
		OptionLabel: "Split correlator service",
		Deltas: []OptionDeltaSpec{
			{Kind: "adds_container", TargetKey: "correlator", ContainerKind: "service"},
			{Kind: "adds_confirmation", TargetKey: "execute-rollback"},
		},
	}
	r1 := StructuralSnapshot{
		Containers: map[string]ContainerSnap{
			"intake":     {Kind: "service", Fingerprint: "fp-intake-1"},
			"commander":  {Kind: "service", Fingerprint: "fp-cmd-1"},
			"correlator": {Kind: "service", Fingerprint: "fp-corr-1"},
		},
		Calls:   r0.Calls,
		Streams: r0.Streams,
		Confirmations: map[string]bool{
			currentGate: true,
			otherGate:   true,
			ConfirmationSnapKey(flowKey, "execute-rollback"): true,
		},
		AreaContainers: r0.AreaContainers,
	}
	assert.Empty(t, VerifyOptionTransition("dec-1", opt1, r0, r1))
	withHTTP := r0
	withHTTP.Calls = map[string]CallSnap{
		CallSnapKey("commander", "intake", "read_error_spans"): {MCP: "sig-1", HTTP: "http-signature"},
	}
	assert.Empty(t, VerifyOptionTransition("add-http", OptionExpectation{
		FlowKey: flowKey, OptionLabel: "Add HTTP endpoint",
		Deltas: []OptionDeltaSpec{{
			Kind: "adds_call", TargetKey: "commander", SecondaryKey: "intake",
			Transport: "http", Operation: "read_error_spans",
		}},
	}, r0, withHTTP), "mounting a new transport preserves the previously declared call")

	// Case A: An intervening manual edit deletes "correlator" BEFORE dec-2's Before snapshot!
	rBeforeDec2Broken := StructuralSnapshot{
		Containers: map[string]ContainerSnap{
			"intake":    {Kind: "service", Fingerprint: "fp-intake-1"},
			"commander": {Kind: "service", Fingerprint: "fp-cmd-1"},
		},
		Confirmations: r1.Confirmations,
	}
	rAfterDec2 := StructuralSnapshot{
		Containers: map[string]ContainerSnap{
			"intake":    {Kind: "service", Fingerprint: "fp-intake-2"},
			"commander": {Kind: "service", Fingerprint: "fp-cmd-1"},
		},
		Confirmations: r1.Confirmations,
	}
	opt2 := OptionExpectation{
		OptionLabel: "Update intake",
		Deltas:      []OptionDeltaSpec{{Kind: "changes_container", TargetKey: "intake"}},
	}
	assert.Empty(t, VerifyOptionTransition("dec-2", opt2, rBeforeDec2Broken, rAfterDec2))
	supersededManual := FindSupersededDecisions([]VerifiedDecisionTransition{
		{DecisionKey: "dec-1", Expectation: opt1, Before: r0, After: r1},
		{DecisionKey: "dec-2", Expectation: opt2, Before: rBeforeDec2Broken, After: rAfterDec2},
	}, rAfterDec2)
	assert.Equal(t, map[string]string{"dec-1": "intervening_edit"}, supersededManual)

	// Case B: dec-3 itself removes "correlator" (intact in dec-3.Before, absent in dec-3.After).
	opt3 := OptionExpectation{
		OptionLabel: "Merge correlator into commander",
		Deltas:      []OptionDeltaSpec{{Kind: "removes_container", TargetKey: "correlator"}},
	}
	assert.Empty(t, VerifyOptionTransition("dec-3", opt3, r1, rBeforeDec2Broken))
	supersededByDec3 := FindSupersededDecisions([]VerifiedDecisionTransition{
		{DecisionKey: "dec-1", Expectation: opt1, Before: r0, After: r1},
		{DecisionKey: "dec-3", Expectation: opt3, Before: r1, After: rBeforeDec2Broken},
	}, rBeforeDec2Broken)
	assert.Equal(t, map[string]string{"dec-1": "dec-3"}, supersededByDec3)
}
