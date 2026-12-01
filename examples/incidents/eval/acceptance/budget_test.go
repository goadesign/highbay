// Package acceptance tests deterministic token-budget accounting and proves
// that unbounded 40-span dumps exceed triageBudget while 25-span BoundedResult
// pages fit comfortably within it.
package acceptance

import (
	"fmt"
	"strings"
	"testing"

	"github.com/goadesign/highbay/examples/incidents/eval/scriptedmodel"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/runtime/agent/model"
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

	type spanWire struct {
		TraceID      string `json:"trace_id"`
		Operation    string `json:"operation"`
		Release      string `json:"release"`
		ErrorMessage string `json:"error_message"`
	}
	buildSpans := func(n int) []spanWire {
		out := make([]spanWire, n)
		detail := strings.Repeat("POST /checkout/authorize: upstream 503 (5xx rate 14.2%) ", 2)
		for i := range n {
			out[i] = spanWire{
				TraceID:      fmt.Sprintf("inc-0001-trace-%04d", i+1),
				Operation:    "POST /checkout/authorize",
				Release:      "v2.14.0-canary",
				ErrorMessage: detail,
			}
		}
		return out
	}

	runThreeTurnTranscript := func(spanCount int) *meteredProvider {
		metered := newMeteredProvider(scriptedmodel.New())
		tools := []*model.ToolDefinition{
			{Name: "intake-telemetry.read_error_spans"},
			{Name: "commander-mitigations.execute_canary_rollback"},
			{Name: "commander-mitigations.pin_feature_flag"},
		}
		userMsg := &model.Message{
			Role:  model.ConversationRoleUser,
			Parts: []model.Part{model.TextPart{Text: "Investigate incident inc-0001. Correlation bundle: suspect_release=v2.14.0-canary changed_flag=checkout_fast_retry_v2 error_rate_pct=14.2."}},
		}
		spansResult := map[string]any{"spans": buildSpans(spanCount)}
		rollbackResult := map[string]any{"incident_id": "inc-0001", "status": "rolled_back", "release": "v2.14.0-canary"}

		turns := [][]*model.Message{
			{userMsg},
			{userMsg, {Role: model.ConversationRoleUser, Parts: []model.Part{model.ToolResultPart{ToolUseID: "call-1", Content: spansResult}}}},
			{
				userMsg,
				{Role: model.ConversationRoleUser, Parts: []model.Part{model.ToolResultPart{ToolUseID: "call-1", Content: spansResult}}},
				{Role: model.ConversationRoleUser, Parts: []model.Part{model.ToolResultPart{ToolUseID: "call-2", Content: rollbackResult}}},
			},
		}
		for _, msgs := range turns {
			st, err := metered.Stream(t.Context(), &model.Request{Tools: tools, Messages: msgs})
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
		"25-span bounded window must stay within triageBudget (%s)", bounded.withinBudget(triageBudget).Diagnostic)
	assert.False(t, unbounded.withinBudget(triageBudget).Passed,
		"unbounded 40-span dump must exceed triageBudget so BoundedResult paging is enforced")
}

func TestPinFlagOnlyPromptOverrideEmitsStructuredToolCall(t *testing.T) {
	t.Parallel()

	st, err := scriptedmodel.New().Stream(t.Context(), &model.Request{
		Tools: []*model.ToolDefinition{
			{Name: "intake-telemetry.read_error_spans"},
			{Name: "commander-mitigations.execute_canary_rollback"},
			{Name: "commander-mitigations.pin_feature_flag"},
		},
		Messages: []*model.Message{
			{
				Role:  model.ConversationRoleSystem,
				Parts: []model.Part{model.TextPart{Text: "PIN_FLAG_ONLY during live rehearsal"}},
			},
			{
				Role:  model.ConversationRoleUser,
				Parts: []model.Part{model.TextPart{Text: "Investigate incident inc-0001. Correlation bundle: suspect_release=v2.14.0-canary changed_flag=checkout_fast_retry_v2 error_rate_pct=14.2."}},
			},
			{
				Role: model.ConversationRoleUser,
				Parts: []model.Part{model.ToolResultPart{
					ToolUseID: "call-read-spans",
					Content:   map[string]any{"spans": []map[string]any{{"release": "v2.14.0-canary"}}},
				}},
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
	resp := st.Response()
	require.NotNil(t, resp)
	assert.Equal(t, "tool_use", resp.StopReason)
	require.Len(t, resp.Content, 1)
	require.Len(t, resp.Content[0].Parts, 1)
	tu, ok := resp.Content[0].Parts[0].(model.ToolUsePart)
	require.True(t, ok)
	assert.Equal(t, "commander-mitigations.pin_feature_flag", tu.Name)
}
