// Package scriptedmodel provides the deterministic language-model stand-in used
// by the Incident Platform end-to-end evaluation suite. It runs behind each
// scenario's Goa-AI model gateway, reports deterministic token usage computed
// from request and response JSON sizes, and honors system-prompt override
// directives during --live prompt trials.
package scriptedmodel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"goa.design/goa-ai/runtime/agent/model"
	"goa.design/goa-ai/runtime/agent/rawjson"
	"goa.design/goa-ai/runtime/agent/tools"
)

type (
	// provider implements model.Provider with the deterministic incident triage script.
	provider struct{}

	// stream replays precomputed model chunks and returns the completed response.
	stream struct {
		// chunks are returned by Recv in order.
		chunks []model.Chunk
		// next is the index of the next chunk to return.
		next int
		// response is the completed response matching chunks.
		response *model.Response
	}

	// toolOutcome decodes the fields the script inspects in prior tool results.
	toolOutcome struct {
		// Spans lists error spans returned by read_error_spans.
		Spans []spanSummary `json:"spans"`
		// Status is the mitigation status returned by execute_canary_rollback or pin_feature_flag.
		Status string `json:"status"`
	}

	// spanSummary captures the release tag of one error span returned by intake.
	spanSummary struct {
		// Release is the span's release tag.
		Release string `json:"release"`
	}
)

// ModelID is the provider-reported model identifier recorded in gateway usage.
const ModelID = "scripted-commander-v1"

var (
	// incidentPattern extracts an incident identifier such as inc-0001.
	incidentPattern = regexp.MustCompile(`\binc-[A-Za-z0-9_-]+\b`)
	// suspectReleasePattern extracts suspect_release=<value> from the triage prompt.
	suspectReleasePattern = regexp.MustCompile(`\bsuspect_release=([^\s,;]+)`)
	// changedFlagPattern extracts changed_flag=<value> from the triage prompt.
	changedFlagPattern = regexp.MustCompile(`\bchanged_flag=([^\s,;]+)`)
)

// New returns the deterministic Incident Commander scripted model provider.
func New() model.Provider {
	return provider{}
}

// EstimateTokens computes a deterministic token count (one token per four JSON
// bytes, rounded up) so larger tool payloads measurably increase input tokens.
func EstimateTokens(v any) (int, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return 0, fmt.Errorf("measure tokens: %w", err)
	}
	return (len(b) + 3) / 4, nil
}

// Complete fails because the Incident Commander planner streams every turn.
func (provider) Complete(context.Context, *model.Request) (*model.Response, error) {
	return nil, errors.New("scripted model supports streaming only")
}

// Stream returns the next deterministic investigation or mitigation step.
func (provider) Stream(_ context.Context, req *model.Request) (model.Streamer, error) {
	call, text, err := nextStep(req)
	if err != nil {
		return nil, err
	}
	msg := model.Message{Role: model.ConversationRoleAssistant}
	resp := &model.Response{StopReason: "end_turn"}
	var chunks []model.Chunk
	if text != "" {
		msg.Parts = append(msg.Parts, model.TextPart{Text: text})
		chunks = append(chunks, model.TextChunk{Message: model.Message{
			Role:  model.ConversationRoleAssistant,
			Parts: []model.Part{model.TextPart{Text: text}},
		}})
	}
	if call != nil {
		msg.Parts = append(msg.Parts, model.ToolUsePart{ID: call.ID, Name: string(call.Name), Input: call.Payload})
		chunks = append(chunks, model.ToolCallChunk{ToolCall: *call})
		resp.StopReason = "tool_use"
	}
	resp.Content = []model.Message{msg}
	usage, err := usageOf(req, msg)
	if err != nil {
		return nil, err
	}
	resp.Usage, resp.UsageReported = usage, true
	chunks = append(chunks, model.UsageChunk{Usage: usage}, model.StopChunk{Reason: resp.StopReason})
	return &stream{chunks: chunks, response: resp}, nil
}

// Recv returns the next chunk or io.EOF when all chunks have been read.
func (s *stream) Recv() (model.Chunk, error) {
	if s.next >= len(s.chunks) {
		return nil, io.EOF
	}
	c := s.chunks[s.next]
	s.next++
	return c, nil
}

// Response returns the completed response after draining the stream.
func (s *stream) Response() *model.Response { return s.response }

// Close releases no resources.
func (*stream) Close() error { return nil }

// nextStep selects the next tool call or final assistant message from req.
func nextStep(req *model.Request) (*model.ToolCall, string, error) {
	incidentID, suspectRelease, changedFlag := parseUserPrompt(req.Messages)
	systemPrompt := systemText(req.Messages)
	last := lastToolResult(req.Messages)

	switch {
	case incidentID == "":
		return nil, "[scripted] Missing incident identifier.", nil
	case last == nil && len(req.Tools) > 0:
		name, err := toolNamed(req, "read_error_spans")
		if err != nil {
			return nil, "", err
		}
		payload, err := json.Marshal(map[string]string{"incident_id": incidentID})
		if err != nil {
			return nil, "", err
		}
		return &model.ToolCall{ID: "call-read-spans", Name: name, Payload: rawjson.Message(payload)}, "", nil
	case last == nil:
		return nil, "", errors.New("scripted model: triage request advertised no tools")
	case last.IsError:
		return nil, fmt.Sprintf("[scripted] Unable to triage %s: %v", incidentID, last.Content), nil
	}

	var out toolOutcome
	if err := decodeContent(last, &out); err != nil {
		return nil, "", err
	}
	if out.Status != "" {
		if out.Status == "no_action_needed" {
			return nil, fmt.Sprintf("[scripted] Responder rejected rollback for %s; no rollback executed.", incidentID), nil
		}
		return nil, fmt.Sprintf("[scripted] Mitigation completed for %s with status %s.", incidentID, out.Status), nil
	}

	if strings.Contains(strings.ToUpper(systemPrompt), "PIN_FLAG_ONLY") {
		if changedFlag == "" || changedFlag == "none" {
			return nil, fmt.Sprintf("[scripted] Policy override active for %s: no changed_flag to pin; rollback skipped.", incidentID), nil
		}
		name, err := toolNamed(req, "pin_feature_flag")
		if err != nil {
			return nil, "", err
		}
		payload, err := json.Marshal(map[string]string{
			"incident_id": incidentID,
			"flag_key":    changedFlag,
		})
		if err != nil {
			return nil, "", err
		}
		return &model.ToolCall{ID: "call-pin-flag", Name: name, Payload: rawjson.Message(payload)}, "", nil
	}

	release := suspectRelease
	if release == "" || release == "none" {
		for _, span := range out.Spans {
			if strings.Contains(strings.ToLower(span.Release), "canary") {
				release = span.Release
				break
			}
		}
	}
	if release == "" || release == "none" {
		return nil, fmt.Sprintf("[scripted] No suspect canary release identified for %s; no rollback proposed.", incidentID), nil
	}
	name, err := toolNamed(req, "execute_canary_rollback")
	if err != nil {
		return nil, "", err
	}
	payload, err := json.Marshal(map[string]string{
		"incident_id":     incidentID,
		"suspect_release": release,
	})
	if err != nil {
		return nil, "", err
	}
	return &model.ToolCall{ID: "call-rollback", Name: name, Payload: rawjson.Message(payload)}, "", nil
}

// usageOf estimates deterministic input and output token counts for one turn.
func usageOf(req *model.Request, reply model.Message) (model.TokenUsage, error) {
	in, err := EstimateTokens(struct {
		Messages []*model.Message        `json:"messages"`
		Tools    []*model.ToolDefinition `json:"tools"`
	}{req.Messages, req.Tools})
	if err != nil {
		return model.TokenUsage{}, err
	}
	out, err := EstimateTokens(reply)
	if err != nil {
		return model.TokenUsage{}, err
	}
	return model.TokenUsage{
		Model:        ModelID,
		ModelClass:   req.ModelClass,
		InputTokens:  in,
		OutputTokens: out,
		TotalTokens:  in + out,
	}, nil
}

// parseUserPrompt extracts the incident ID, suspect release, and changed flag from user messages.
func parseUserPrompt(msgs []*model.Message) (incidentID, suspectRelease, changedFlag string) {
	for _, m := range msgs {
		if m.Role != model.ConversationRoleUser {
			continue
		}
		text := m.Text()
		if incidentID == "" {
			incidentID = incidentPattern.FindString(text)
		}
		if suspectRelease == "" {
			if match := suspectReleasePattern.FindStringSubmatch(text); len(match) == 2 {
				suspectRelease = match[1]
			}
		}
		if changedFlag == "" {
			if match := changedFlagPattern.FindStringSubmatch(text); len(match) == 2 {
				changedFlag = match[1]
			}
		}
	}
	return incidentID, suspectRelease, changedFlag
}

// systemText concatenates system message text so live prompt overrides are observable.
func systemText(msgs []*model.Message) string {
	var parts []string
	for _, m := range msgs {
		if m.Role == model.ConversationRoleSystem {
			parts = append(parts, m.Text())
		}
	}
	return strings.Join(parts, "\n")
}

// lastToolResult finds the most recent tool result part in msgs.
func lastToolResult(msgs []*model.Message) *model.ToolResultPart {
	for i := len(msgs) - 1; i >= 0; i-- {
		for j := len(msgs[i].Parts) - 1; j >= 0; j-- {
			if r, ok := msgs[i].Parts[j].(model.ToolResultPart); ok {
				return &r
			}
		}
	}
	return nil
}

// decodeContent decodes a tool result part's JSON content into dst.
func decodeContent(part *model.ToolResultPart, dst any) error {
	raw, err := json.Marshal(part.Content)
	if err != nil {
		return fmt.Errorf("encode tool result content: %w", err)
	}
	if len(raw) > 0 && raw[0] == '"' {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return fmt.Errorf("decode string tool result: %w", err)
		}
		raw = []byte(text)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("decode tool result JSON: %w", err)
	}
	return nil
}

// toolNamed locates a tool definition matching suffix or exact name on req.
func toolNamed(req *model.Request, suffix string) (tools.Ident, error) {
	for _, tool := range req.Tools {
		if tool.Name == suffix || strings.HasSuffix(tool.Name, "."+suffix) {
			return tools.Ident(tool.Name), nil
		}
	}
	return "", fmt.Errorf("scripted model: tool %q not advertised in request", suffix)
}
