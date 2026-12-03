// These tests make prompt discovery requests through the generated Goa client.
package suite

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	genpromptsserver "github.com/goadesign/highbay/internal/targetprompt/gen/http/prompts/server"
	genprompts "github.com/goadesign/highbay/internal/targetprompt/gen/prompts"
)

// promptDiscoveryFixture mounts the actual Go contract with a test-owned key.
type promptDiscoveryFixture struct {
	ids []string
}

func (f promptDiscoveryFixture) ListPrompts(context.Context, *genprompts.ListPromptsPayload) (*genprompts.ListPromptsResult, error) {
	return &genprompts.ListPromptsResult{PromptIDs: f.ids}, nil
}

func (promptDiscoveryFixture) OverridePrompt(context.Context, *genprompts.OverridePromptPayload) (*genprompts.OverridePromptResult, error) {
	return nil, errors.New("this fixture only lists prompts")
}

func (promptDiscoveryFixture) APIKeyAuth(ctx context.Context, key string, _ *security.APIKeyScheme) (context.Context, error) {
	if key != "run-key" {
		return ctx, genprompts.Unauthorized("wrong live key")
	}
	return ctx, nil
}

func TestDiscoverPromptIDs(t *testing.T) {
	t.Run("authenticated registry", func(t *testing.T) {
		ids := []string{"triage.system"}
		mux := goahttp.NewMuxer()
		target := genprompts.NewEndpoints(promptDiscoveryFixture{ids: ids})
		transport := genpromptsserver.New(target, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil)
		genpromptsserver.Mount(mux, transport)
		host := httptest.NewServer(mux)
		t.Cleanup(host.Close)
		got, err := DiscoverPromptIDs(t.Context(), host.URL, "run-key")
		require.NoError(t, err)
		assert.Equal(t, ids, got)
		_, err = DiscoverPromptIDs(t.Context(), host.URL, "wrong")
		var unauthorized genprompts.Unauthorized
		assert.ErrorAs(t, err, &unauthorized)
	})

	t.Run("unmounted endpoint stops discovery", func(t *testing.T) {
		host := httptest.NewServer(http.NotFoundHandler())
		t.Cleanup(host.Close)
		_, err := DiscoverPromptIDs(t.Context(), host.URL, "run-key")
		assert.ErrorContains(t, err, "404")
	})

	t.Run("empty key is refused before connecting", func(t *testing.T) {
		_, err := DiscoverPromptIDs(t.Context(), "http://127.0.0.1:1", "")
		assert.ErrorContains(t, err, "requires an authorization key")
	})

	t.Run("malformed registry stops discovery", func(t *testing.T) {
		host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, err := io.WriteString(w, `{"prompt_ids":null}`)
			assert.NoError(t, err)
		}))
		t.Cleanup(host.Close)
		_, err := DiscoverPromptIDs(t.Context(), host.URL, "run-key")
		assert.Error(t, err)
	})

	t.Run("redirect is refused before sending the key again", func(t *testing.T) {
		var redirected atomic.Bool
		other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			redirected.Store(true)
		}))
		t.Cleanup(other.Close)
		host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		}))
		t.Cleanup(host.Close)
		_, err := DiscoverPromptIDs(t.Context(), host.URL, "run-key")
		assert.Error(t, err)
		assert.False(t, redirected.Load())
	})
}
