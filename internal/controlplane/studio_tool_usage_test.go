// This test verifies the shared finished-flow usage shown to a reviewer.
package controlplane

import (
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStudioToolUsageCountsFinishedFlowsPerAction(t *testing.T) {
	const triage, research = "ops.triage", "ops.research"
	const lookup = "records.lookup"
	const exposure = "mcp_tool:lookup"
	service := &genhighbay.StudioServiceContract{
		ServiceKey: "ops", ContainerKey: new("ops-container"),
		AgentTools: []*genhighbay.ToolContract{{ID: triage + "/" + lookup}, {ID: research + "/" + lookup}},
		Methods:    []*genhighbay.StudioMethod{{Kind: "mcp_tool", ExposureKey: exposure}},
	}
	inside := &genhighbay.StudioFlowStep{AgentID: new(triage), UsesTools: []string{lookup}}
	outside := &genhighbay.StudioFlowStep{Calls: []*genhighbay.StudioFlowCall{{ServiceKey: "ops-container", McpTool: new(exposure)}}}
	eval := &designeval.SystemEvaluation{
		ServiceContracts: []*genhighbay.StudioServiceContract{service},
		Flows: []*genhighbay.StudioFlow{
			{Key: "lookup", Complete: true, Steps: []*genhighbay.StudioFlowStep{inside, inside, outside}},
			{Key: "second", Complete: true, Steps: []*genhighbay.StudioFlowStep{outside}},
			{Key: "draft", Steps: []*genhighbay.StudioFlowStep{{AgentID: new(research), UsesTools: []string{lookup}}}},
		},
	}
	snapshot := buildStudioSnapshotFromEval("repository_head", eval, "idle", false, nil, "", "", nil, nil, nil, nil)
	usage := snapshot.ToolUsage
	require.Len(t, usage, 3)
	assert.Equal(t, []string{"lookup"}, usage[0].FlowKeys)
	assert.Equal(t, []string{}, usage[1].FlowKeys)
	assert.Equal(t, []string{"lookup", "second"}, usage[2].FlowKeys)
	_, evidence, err := summarizeDesignEvidence(studioDesignEvidence(&studioDesign{snapshot: snapshot}), "unused_tools")
	require.NoError(t, err)
	require.Len(t, evidence, 1)
	assert.Equal(t, genhighbay.DesignEvidenceKind("unused_tools"), evidence[0].Kind)
}

// TestStudioToolChangeUpdatesFlowEvidence checks the shared comparison used
// to decide whether agreement and verification still cover a finished flow.
func TestStudioToolChangeUpdatesFlowEvidence(t *testing.T) {
	before := &genhighbay.StudioFlow{
		Key: "lookup", Complete: true,
		Steps: []*genhighbay.StudioFlowStep{{Key: "read", UsesTools: []string{"records.lookup"}}},
	}
	after := *before
	step := *before.Steps[0]
	step.UsesTools = []string{"records.lookup_fresh"}
	after.Steps = []*genhighbay.StudioFlowStep{&step}

	assert.False(t, sameFinishedFlowStructure(before, &after))
	assert.Equal(t, []string{"lookup"}, changedFinishedFlowKeys(
		&evaluationWorkflow{Flows: []*genhighbay.StudioFlow{before}},
		&evaluationWorkflow{Flows: []*genhighbay.StudioFlow{&after}},
	))
}
