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

// promptDiscoveryClient distinguishes a service with no prompt endpoint from
// a response that failed the generated endpoint's contract.
type promptDiscoveryClient struct {
	client http.Client
}

// errPromptEndpointAbsent represents the ordinary 404 served by a service
// that has no prompt registry mounted.
var errPromptEndpointAbsent = errors.New("service has no live prompt endpoint")

// DiscoverPromptIDs lists the editable prompts registered by a ready service.
// The key authorizes the single generated GET request within ctx. Services
// without a prompt endpoint return an empty list. A malformed response or an
// unsuccessful request returns an error so live startup can stop the system.
func DiscoverPromptIDs(ctx context.Context, origin, key string) ([]string, error) {
	u, err := parseLiveOrigin(origin)
	if err != nil {
		return nil, err
	}
	doer := &promptDiscoveryClient{
		client: http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	wire := genpromptsclient.NewClient(u.Scheme, u.Host, doer, goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	client := genprompts.NewClient(wire.ListPrompts(), wire.OverridePrompt())
	res, err := client.ListPrompts(ctx, &genprompts.ListPromptsPayload{Key: key})
	if errors.Is(err, errPromptEndpointAbsent) {
		return []string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("discover live prompts at %s: %w", origin, err)
	}
	ids := res.PromptIDs
	if err := validatePromptIDs(ids); err != nil {
		return nil, fmt.Errorf("discover live prompts at %s: %w", origin, err)
	}
	return ids, nil
}

// Do handles the expected absence before Goa decodes declared result and
// error bodies. HTTP redirects are returned to Goa as unexpected responses.
func (c *promptDiscoveryClient) Do(req *http.Request) (*http.Response, error) {
	res, err := c.client.Do(req)
	if err != nil || res.StatusCode != http.StatusNotFound {
		return res, err
	}
	if err := res.Body.Close(); err != nil {
		return nil, err
	}
	return nil, errPromptEndpointAbsent
}
