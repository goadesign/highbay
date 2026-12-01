// This file implements the Incident Commander agent planner, rendering its
// system prompt through the runtime's PromptRegistry so live prompt overrides
// take effect without rebuilding the binary.
package commander

import (
	"context"
	"errors"
	"fmt"

	genagent "github.com/goadesign/highbay/examples/incidents/gen/commander/agents/incident_commander"
	"goa.design/goa-ai/runtime/agent/model"
	"goa.design/goa-ai/runtime/agent/planner"
	"goa.design/goa-ai/runtime/agent/prompt"
)

// incidentPlanner asks the configured model client for the next investigation
// or mitigation step. It performs no direct side effects so Temporal activity
// retries stay safe.
type incidentPlanner struct {
	// modelID selects the model client registered on the Goa-AI runtime.
	modelID string
}

// newPlanner returns a planner wired to modelID.
func newPlanner(modelID string) *incidentPlanner {
	return &incidentPlanner{modelID: modelID}
}

// PlanStart decides the first tool call or response for a triage run.
func (p *incidentPlanner) PlanStart(ctx context.Context, in *planner.PlanInput) (*planner.PlanResult, error) {
	return p.plan(ctx, in.Agent, in.Messages, false)
}

// PlanResume decides the next step after tool results or confirmation outcomes.
func (p *incidentPlanner) PlanResume(ctx context.Context, in *planner.PlanResumeInput) (*planner.PlanResult, error) {
	return p.plan(ctx, in.Agent, in.Messages, in.Finalize != nil)
}

// plan renders the system prompt, sends conversation history and advertised
// tools to the configured model stream, and returns tool calls or a final reply.
func (p *incidentPlanner) plan(ctx context.Context, pctx planner.PlannerContext, messages []*model.Message, finalize bool) (*planner.PlanResult, error) {
	system, err := genagent.RenderSystemPrompt(ctx, pctx)
	if err != nil {
		return nil, fmt.Errorf("render system prompt: %w", err)
	}
	client, ok := pctx.PlannerModelClient(p.modelID)
	if !ok {
		return nil, fmt.Errorf("model %q is not configured", p.modelID)
	}
	req := &model.Request{
		ModelClass: model.ModelClassHighReasoning,
		PromptRefs: []prompt.PromptRef{system.Ref},
		Messages: append([]*model.Message{
			{
				Role:  model.ConversationRoleSystem,
				Parts: []model.Part{model.TextPart{Text: system.Text}},
			},
		}, messages...),
		Stream: true,
	}
	if !finalize {
		req.Tools = pctx.AdvertisedToolDefinitions()
	}
	sum, err := client.Stream(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("model step: %w", err)
	}
	if len(sum.ToolCalls) > 0 {
		if finalize {
			return nil, errors.New("model requested tools while the run is finalizing")
		}
		return &planner.PlanResult{ToolCalls: sum.ToolCalls}, nil
	}
	return &planner.PlanResult{FinalResponse: sum.FinalResponse()}, nil
}
