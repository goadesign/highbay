// This file discovers editable prompts through the live target's Goa client.
package suite

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	goahttp "goa.design/goa/v3/http"

	genpromptsclient "github.com/goadesign/highbay/internal/targetprompt/gen/http/prompts/client"
	genprompts "github.com/goadesign/highbay/internal/targetprompt/gen/prompts"
)

// DiscoverPromptIDs lists the editable prompts registered by a ready service.
// The key authorizes the single generated GET request within ctx. A missing
// endpoint, malformed response or unsuccessful request stops live startup.
func DiscoverPromptIDs(ctx context.Context, origin, key string) ([]string, error) {
	if key == "" {
		return nil, errors.New("live prompt discovery requires an authorization key")
	}
	u, err := parseLiveOrigin(origin)
	if err != nil {
		return nil, err
	}
	doer := &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	wire := genpromptsclient.NewClient(u.Scheme, u.Host, doer, goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	client := genprompts.NewClient(wire.ListPrompts(), wire.OverridePrompt())
	res, err := client.ListPrompts(ctx, &genprompts.ListPromptsPayload{Key: &key})
	if err != nil {
		return nil, fmt.Errorf("discover live prompts at %s: %w", origin, err)
	}
	ids := res.PromptIDs
	if err := validatePromptIDs(ids); err != nil {
		return nil, fmt.Errorf("discover live prompts at %s: %w", origin, err)
	}
	return ids, nil
}
