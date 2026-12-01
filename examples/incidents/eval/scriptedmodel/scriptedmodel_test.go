// Package scriptedmodel tests the deterministic Incident Commander model stand-in.
package scriptedmodel

import (
	"errors"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/runtime/agent/model"
)

func TestScriptedModelTriageTurnsAndObserveOnlyOverride(t *testing.T) {
	t.Parallel()

	p := New()
	advertised := []*model.ToolDefinition{
		{Name: "intake-telemetry.read_error_spans"},
		{Name: "commander-mitigations.execute_canary_rollback"},
	}

	// Turn 1: requests bounded error spans first.
	st1, err := p.Stream(t.Context(), &model.Request{
		Tools: advertised,
		Messages: []*model.Message{
			{
				Role:  model.ConversationRoleUser,
				Parts: []model.Part{model.TextPart{Text: "Triage inc-0001 suspect_release=v2.14.0-canary changed_flag=checkout_fast_retry_v2"}},
			},
		},
	})
	require.NoError(t, err)
	drainStream(t, st1)
	resp1 := st1.Response()
	require.Equal(t, "tool_use", resp1.StopReason)
	assert.Greater(t, resp1.Usage.TotalTokens, 0)

	// Turn 2: after error spans return, proposes execute_canary_rollback.
	st2, err := p.Stream(t.Context(), &model.Request{
		Tools: advertised,
		Messages: []*model.Message{
			{
				Role:  model.ConversationRoleUser,
				Parts: []model.Part{model.TextPart{Text: "Triage inc-0001 suspect_release=v2.14.0-canary changed_flag=checkout_fast_retry_v2"}},
			},
			{
				Role: model.ConversationRoleUser,
				Parts: []model.Part{model.ToolResultPart{
					ToolUseID: "call-read-spans",
					Content: map[string]any{
						"spans": []map[string]any{{"release": "v2.14.0-canary"}},
					},
				}},
			},
		},
	})
	require.NoError(t, err)
	drainStream(t, st2)
	assert.Equal(t, "tool_use", st2.Response().StopReason)
	tu, ok := st2.Response().Content[0].Parts[0].(model.ToolUsePart)
	require.True(t, ok)
	assert.Equal(t, "commander-mitigations.execute_canary_rollback", tu.Name)

	// Live prompt override: OBSERVE_ONLY summarizes spans and skips rollback proposal.
	stObserve, err := p.Stream(t.Context(), &model.Request{
		Tools: advertised,
		Messages: []*model.Message{
			{
				Role:  model.ConversationRoleSystem,
				Parts: []model.Part{model.TextPart{Text: "OBSERVE_ONLY during freeze window"}},
			},
			{
				Role:  model.ConversationRoleUser,
				Parts: []model.Part{model.TextPart{Text: "Triage inc-0001 suspect_release=v2.14.0-canary changed_flag=checkout_fast_retry_v2"}},
			},
			{
				Role: model.ConversationRoleUser,
				Parts: []model.Part{model.ToolResultPart{
					ToolUseID: "call-read-spans",
					Content: map[string]any{
						"spans": []map[string]any{{"release": "v2.14.0-canary"}},
					},
				}},
			},
		},
	})
	require.NoError(t, err)
	drainStream(t, stObserve)
	assert.Equal(t, "end_turn", stObserve.Response().StopReason)
	assert.Contains(t, stObserve.Response().Content[0].Text(), "without proposing rollback")
}

// drainStream reads every chunk until io.EOF.
func drainStream(t *testing.T, st model.Streamer) {
	t.Helper()
	for {
		_, err := st.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
	}
	require.NoError(t, st.Close())
}
