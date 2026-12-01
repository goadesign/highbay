// Package acceptance defines deterministic token-budget checks for Incident
// Commander agent runs inside the end-to-end evaluation suite.
package acceptance

import (
	"context"
	"fmt"
	"sync"

	"goa.design/goa-ai/eval"
	"goa.design/goa-ai/runtime/agent/model"
)

type (
	// tokenBudget bounds cumulative input and output tokens across one scenario's
	// Incident Commander turns.
	tokenBudget struct {
		// maxInputTokens is the ceiling on cumulative prompt + tool-result tokens.
		maxInputTokens int
		// maxOutputTokens is the ceiling on cumulative assistant completion tokens.
		maxOutputTokens int
	}

	// meteredProvider wraps a model.Provider and accumulates reported token usage
	// per scenario so bounded-result regressions fail deterministically.
	meteredProvider struct {
		// inner produces the underlying scripted model streams.
		inner model.Provider

		// mu guards inputTokens and outputTokens.
		mu sync.Mutex
		// inputTokens is the sum of InputTokens across completed streams.
		inputTokens int
		// outputTokens is the sum of OutputTokens across completed streams.
		outputTokens int
	}

	// meteredStream records a stream's usage once drained.
	meteredStream struct {
		// inner is the underlying model.Streamer.
		inner model.Streamer
		// owner accumulates the reported usage on Close or EOF.
		owner *meteredProvider
		// recorded ensures usage is counted at most once per stream.
		recorded bool
	}
)

var (
	// triageBudget bounds a standard three-turn Incident Commander triage +
	// confirmation continuation run (real two-tool schemas + system prompt + 25
	// bounded error spans + post-confirmation summary), rejecting unbounded
	// 40-span dumps (~4,850 input tokens).
	triageBudget = tokenBudget{maxInputTokens: 4200, maxOutputTokens: 400}

	// holdoutBudget bounds a two-turn Incident Commander holdout run without rollback.
	holdoutBudget = tokenBudget{maxInputTokens: 3200, maxOutputTokens: 400}
)

// newMeteredProvider wraps inner so token usage across turns can be asserted.
func newMeteredProvider(inner model.Provider) *meteredProvider {
	return &meteredProvider{inner: inner}
}

// Complete delegates to inner.Complete and records usage when present.
func (m *meteredProvider) Complete(ctx context.Context, req *model.Request) (*model.Response, error) {
	resp, err := m.inner.Complete(ctx, req)
	if err == nil && resp != nil && resp.UsageReported {
		m.record(resp.Usage)
	}
	return resp, err
}

// Stream wraps inner.Stream to record reported token usage when the stream finishes.
func (m *meteredProvider) Stream(ctx context.Context, req *model.Request) (model.Streamer, error) {
	st, err := m.inner.Stream(ctx, req)
	if err != nil {
		return nil, err
	}
	return &meteredStream{inner: st, owner: m}, nil
}

// Totals returns cumulative (inputTokens, outputTokens) observed so far.
func (m *meteredProvider) Totals() (in, out int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inputTokens, m.outputTokens
}

// withinBudget checks that cumulative token usage stayed within b.
func (m *meteredProvider) withinBudget(b tokenBudget) eval.Check {
	in, out := m.Totals()
	passed := in > 0 && in <= b.maxInputTokens && out > 0 && out <= b.maxOutputTokens
	var msg string
	if !passed {
		msg = fmt.Sprintf("tokens=(in:%d, out:%d), want 1..%d in and 1..%d out",
			in, out, b.maxInputTokens, b.maxOutputTokens)
	}
	return eval.Check{Name: "within_token_budget", Passed: passed, Diagnostic: msg}
}

// record adds u to the provider's running totals.
func (m *meteredProvider) record(u model.TokenUsage) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inputTokens += u.InputTokens
	m.outputTokens += u.OutputTokens
}

// Recv reads the next chunk and records usage when UsageChunk arrives.
func (s *meteredStream) Recv() (model.Chunk, error) {
	ch, err := s.inner.Recv()
	if u, ok := ch.(model.UsageChunk); ok && !s.recorded {
		s.recorded = true
		s.owner.record(u.Usage)
	}
	return ch, err
}

// Response delegates to inner.Response.
func (s *meteredStream) Response() *model.Response {
	return s.inner.Response()
}

// Close records final response usage if not yet recorded and closes inner.
func (s *meteredStream) Close() error {
	if !s.recorded {
		if resp := s.inner.Response(); resp != nil && resp.UsageReported {
			s.recorded = true
			s.owner.record(resp.Usage)
		}
	}
	return s.inner.Close()
}
