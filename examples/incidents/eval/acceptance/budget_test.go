// Package acceptance tests deterministic token-budget accounting.
package acceptance

import (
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
