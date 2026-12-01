// This test uses the same registry for the live server and the agent renderer.
package targetprompt

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/runtime/agent/prompt"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"

	genpromptsclient "github.com/goadesign/highbay/internal/targetprompt/gen/http/prompts/client"
	genprompts "github.com/goadesign/highbay/internal/targetprompt/gen/prompts"
	"github.com/goadesign/highbay/verify/suite"
)

func TestLiveTargetMountUsesRuntimeRegistry(t *testing.T) {
	type arguments struct{ Incident string }
	registry := prompt.NewRegistry(prompt.NewInMemoryStore())
	const first = "incidents.summary"
	const second = "incidents.review"
	for _, id := range []prompt.Ident{first, second} {
		require.NoError(t, registry.Register(prompt.PromptSpec{
			ID: id, Role: prompt.PromptRoleSystem, Template: "Original {{.Incident}}",
			ArgsType: reflect.TypeFor[arguments](),
		}))
	}
	ctx := t.Context()
	mux := goahttp.NewMuxer()
	Mount(mux, "", registry)
	regular := httptest.NewServer(mux)
	t.Cleanup(regular.Close)
	response, err := regular.Client().Get(regular.URL + "/prompts")
	require.NoError(t, err)
	assert.NoError(t, response.Body.Close())
	assert.Equal(t, http.StatusNotFound, response.StatusCode)

	liveMux := goahttp.NewMuxer()
	Mount(liveMux, "live-key", registry)
	server := httptest.NewServer(liveMux)
	t.Cleanup(server.Close)
	ids, err := suite.DiscoverPromptIDs(ctx, server.URL, "live-key")
	require.NoError(t, err)
	assert.Equal(t, []string{second, first}, ids)
	wire := genpromptsclient.NewClient("http", strings.TrimPrefix(server.URL, "http://"),
		server.Client(), goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	client := genprompts.NewClient(wire.ListPrompts(), wire.OverridePrompt())

	wrongKey := "another-key"
	for _, key := range []*string{nil, &wrongKey} {
		var unauthorized genprompts.Unauthorized
		_, err := client.ListPrompts(ctx, &genprompts.ListPromptsPayload{Key: key})
		assert.ErrorAs(t, err, &unauthorized)
		_, err = client.OverridePrompt(ctx, &genprompts.OverridePromptPayload{
			Key: key, PromptID: first, Template: "Unauthorized {{.Incident}}",
		})
		assert.ErrorAs(t, err, &unauthorized)
	}
	for _, tc := range []struct{ id, text, name string }{
		{"incidents.missing", "Anything", "unknown_prompt"},
		{first, "Missing {{.Unknown}}", "invalid_prompt"},
	} {
		_, err := client.OverridePrompt(ctx, &genprompts.OverridePromptPayload{
			Key: new("live-key"), PromptID: tc.id, Template: tc.text,
		})
		var failure *goa.ServiceError
		require.ErrorAs(t, err, &failure)
		assert.Equal(t, tc.name, failure.GoaErrorName())
	}
	before, err := registry.Render(ctx, first, prompt.Scope{}, arguments{Incident: "checkout"})
	require.NoError(t, err)
	assert.Equal(t, "Original checkout", before.Text)

	saved, err := client.OverridePrompt(ctx, &genprompts.OverridePromptPayload{
		Key: new("live-key"), PromptID: first, Template: "Updated {{.Incident}}",
	})
	require.NoError(t, err)
	assert.Equal(t, first, saved.PromptID)
	content, err := registry.Render(ctx, first, prompt.Scope{}, arguments{Incident: "checkout"})
	require.NoError(t, err)
	assert.Equal(t, "Updated checkout", content.Text)
	assert.Equal(t, saved.Version, content.Ref.Version)
}
