// Package targetprompt mounts Highbay's authenticated prompt endpoints on
// a generated service started as an interactive live target.
package targetprompt

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"

	"goa.design/goa-ai/runtime/agent/prompt"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	genpromptserver "github.com/goadesign/highbay/internal/targetprompt/gen/http/prompts/server"
	genprompts "github.com/goadesign/highbay/internal/targetprompt/gen/prompts"
)

// service implements the live prompt contract with the running agent registry.
type service struct {
	key      string           // credential minted for this live target
	registry *prompt.Registry // source of the prompt specs and running overrides
}

// Mount adds prompt discovery and overrides to a live service. The key comes
// from the enclosing evaluator. Without a key, as during verification or a
// regular deployment, no live prompt routes are mounted. The runtime registry
// must use an in-memory prompt store so edits end when the live service exits.
func Mount(mux goahttp.Muxer, key string, registry *prompt.Registry) {
	if key == "" {
		return
	}
	endpoints := genprompts.NewEndpoints(&service{key: key, registry: registry})
	genpromptserver.Mount(mux, genpromptserver.New(
		endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil,
	))
}

// APIKeyAuth accepts only the key assigned to this live target.
func (s *service) APIKeyAuth(ctx context.Context, key string, _ *security.APIKeyScheme) (context.Context, error) {
	if subtle.ConstantTimeCompare([]byte(key), []byte(s.key)) != 1 {
		return ctx, genprompts.Unauthorized("missing or wrong live key")
	}
	return ctx, nil
}

// ListPrompts returns the running registry's IDs in its stable order.
func (s *service) ListPrompts(context.Context, *genprompts.ListPromptsPayload) (*genprompts.ListPromptsResult, error) {
	specs := s.registry.List()
	ids := make([]string, len(specs))
	for i, spec := range specs {
		ids[i] = string(spec.ID)
	}
	return &genprompts.ListPromptsResult{PromptIDs: ids}, nil
}

// OverridePrompt validates the template against its registered argument type
// and changes the version the next live request renders.
func (s *service) OverridePrompt(
	ctx context.Context, input *genprompts.OverridePromptPayload,
) (*genprompts.OverridePromptResult, error) {
	err := s.registry.SetOverride(ctx, prompt.Ident(input.PromptID), prompt.Scope{}, input.Template, nil)
	switch {
	case errors.Is(err, prompt.ErrPromptNotFound):
		return nil, genprompts.MakeUnknownPrompt(err)
	case errors.Is(err, prompt.ErrInvalidPromptSpec), errors.Is(err, prompt.ErrTemplateParse),
		errors.Is(err, prompt.ErrTemplateFieldNotFound):
		return nil, genprompts.MakeInvalidPrompt(err)
	case err != nil:
		return nil, fmt.Errorf("save override for prompt %q: %w", input.PromptID, err)
	}
	return &genprompts.OverridePromptResult{
		PromptID: input.PromptID, Version: prompt.VersionFromTemplate(input.Template),
	}, nil
}
