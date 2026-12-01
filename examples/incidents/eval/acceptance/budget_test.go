// Package acceptance tests deterministic token-budget accounting against the
// Incident Commander agent's real generated tool schemas, system prompt, and
// exact intake span payloads, proving that 25-span BoundedResult pages fit
// within triageBudget while an unbounded 40-span dump exceeds it.
package acceptance

import (
	"encoding/json"
	"fmt"
	"testing"

	gendeploycontroller "github.com/goadesign/highbay/examples/incidents/eval/gen/deploy_controller"
	"github.com/goadesign/highbay/examples/incidents/eval/scriptedmodel"
	genagent "github.com/goadesign/highbay/examples/incidents/gen/commander/agents/incident_commander"
	genagentspecs "github.com/goadesign/highbay/examples/incidents/gen/commander/agents/incident_commander/specs"
	genintakemcp "github.com/goadesign/highbay/examples/incidents/gen/intake/toolsets/intake_mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/runtime/agent/model"
	"goa.design/goa-ai/runtime/agent/prompt"
	goa "goa.design/goa/v3/pkg"
)

func TestMeteredProviderTracksStreamUsageAgainstBudget(t *testing.T) {
	t.Parallel()

	metered := newMeteredProvider(scriptedmodel.New())
	st, err := metered.Stream(t.Context(), &model.Request{
		Tools: []*model.ToolDefinition{{Name: "intake-telemetry.read_error_spans"}},
		Messages: []*model.Message{
			{
				Role:  model.ConversationRoleUser,
				Parts: []model.Part{model.TextPart{Text: "Triage inc-0001 suspect_release=v2.14.0-canary"}},
			},
		},
	})
	require.NoError(t, err)
	for {
		if _, recvErr := st.Recv(); recvErr != nil {
			break
		}
	}
	require.NoError(t, st.Close())

	assert.True(t, metered.withinBudget(triageBudget).Passed)
	assert.False(t, metered.withinBudget(tokenBudget{maxInputTokens: 5, maxOutputTokens: 5}).Passed)
}

func TestUnboundedFortySpanPayloadExceedsTriageBudget(t *testing.T) {
	t.Parallel()

	specs := genagentspecs.Specs()
	require.Len(t, specs, 2, "incident-commander must advertise exactly read_error_spans and execute_canary_rollback")
	realTools := make([]*model.ToolDefinition, len(specs))
	for i, sp := range specs {
		realTools[i] = model.ToolDefinitionFromSpec(sp)
	}

	buildExactIntakeSpans := func(n int) any {
		spans := make([]*genintakemcp.ErrorSpanItem, n)
		for i := range n {
			spans[i] = &genintakemcp.ErrorSpanItem{
				TraceID:      fmt.Sprintf("inc-0001-trace-%04d", i+1),
				Operation:    "POST /checkout/authorize",
				Release:      "v2.14.0-canary",
				ErrorMessage: "POST /checkout/authorize: upstream 503 (5xx rate 14.2%)",
			}
		}
		raw, err := genintakemcp.ReadErrorSpansResultCodec().ToJSON(&genintakemcp.ReadErrorSpansResult{
			Spans:     spans,
			Returned:  n,
			Total:     40,
			Truncated: n < 40,
		})
		require.NoError(t, err)
		var content any
		require.NoError(t, json.Unmarshal(raw, &content))
		return content
	}

	promptReg := prompt.NewRegistry(prompt.NewInMemoryStore())
	require.NoError(t, genagent.RegisterPrompts(promptReg))
	renderedSys, err := genagent.RenderSystemPromptWithRegistry(t.Context(), promptReg, prompt.Scope{})
	require.NoError(t, err)

	sysMsg := &model.Message{
		Role:  model.ConversationRoleSystem,
		Parts: []model.Part{model.TextPart{Text: renderedSys.Text}},
	}
	userMsg := &model.Message{
		Role: model.ConversationRoleUser,
		Parts: []model.Part{model.TextPart{
			Text: "Investigate incident inc-0001. Correlation bundle: suspect_release=v2.14.0-canary changed_flag=checkout_fast_retry_v2 error_rate_pct=14.2. Inspect bounded error spans with read_error_spans before proposing any mitigation.",
		}},
	}

	runThreeTurnTranscript := func(spanCount int) *meteredProvider {
		metered := newMeteredProvider(scriptedmodel.New())
		spansResult := buildExactIntakeSpans(spanCount)
		rollbackResult := map[string]any{
			"incident_id": "inc-0001",
			"status":      "rolled_back",
			"release":     "v2.14.0-canary",
		}
		turns := [][]*model.Message{
			{sysMsg, userMsg},
			{
				sysMsg,
				userMsg,
				{Role: model.ConversationRoleUser, Parts: []model.Part{model.ToolResultPart{ToolUseID: "call-read-spans", Content: spansResult}}},
			},
			{
				sysMsg,
				userMsg,
				{Role: model.ConversationRoleUser, Parts: []model.Part{model.ToolResultPart{ToolUseID: "call-read-spans", Content: spansResult}}},
				{Role: model.ConversationRoleUser, Parts: []model.Part{model.ToolResultPart{ToolUseID: "call-rollback", Content: rollbackResult}}},
			},
		}
		for _, msgs := range turns {
			st, err := metered.Stream(t.Context(), &model.Request{Tools: realTools, Messages: msgs})
			require.NoError(t, err)
			for {
				if _, recvErr := st.Recv(); recvErr != nil {
					break
				}
			}
			require.NoError(t, st.Close())
		}
		return metered
	}

	bounded := runThreeTurnTranscript(25)
	unbounded := runThreeTurnTranscript(40)

	assert.True(t, bounded.withinBudget(triageBudget).Passed,
		"real 25-span bounded window must stay within triageBudget (%s)", bounded.withinBudget(triageBudget).Diagnostic)
	assert.False(t, unbounded.withinBudget(triageBudget).Passed,
		"real 40-span unbounded dump must exceed triageBudget")
}

func TestFakeDeployControllerIdempotencyAndConflict(t *testing.T) {
	t.Parallel()

	fake := newFakeDeployController()
	rbPayload := &gendeploycontroller.ExecuteRollbackPayload{
		IdempotencyKey: "rollback/inc-0001/v2.14.0-canary",
		IncidentID:     "inc-0001",
		ResponderID:    "oncall-1",
		SuspectRelease: "v2.14.0-canary",
	}
	res1, err := fake.ExecuteRollback(t.Context(), rbPayload)
	require.NoError(t, err)
	assert.Equal(t, "rolled_back", res1.Status)

	res2, err := fake.ExecuteRollback(t.Context(), rbPayload)
	require.NoError(t, err)
	assert.Equal(t, "rolled_back", res2.Status)

	records, count := fake.rollbacks()
	assert.Equal(t, 1, count, "duplicate rollback with same Idempotency-Key must apply once")
	require.Len(t, records, 1)

	_, conflictErr := fake.PinFeatureFlag(t.Context(), &gendeploycontroller.PinFeatureFlagPayload{
		IdempotencyKey: "flag-pin/inc-0001/checkout_fast_retry_v2",
		IncidentID:     "inc-0001",
		ResponderID:    "oncall-1",
		FlagKey:        "checkout_fast_retry_v2",
	})
	var se *goa.ServiceError
	require.ErrorAs(t, conflictErr, &se)
	assert.Equal(t, "conflict", se.Name)
}
