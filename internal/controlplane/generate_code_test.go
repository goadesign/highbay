// This file checks the generated mock-refresh request contract.
package controlplane

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhttpserver "github.com/goadesign/highbay/gen/http/highbay/server"
	genmcphighbay "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
)

// generationDoer authenticates test requests through the real ingress handler.
type generationDoer struct{ client *http.Client }

// generationDesign declares only a small Goa HTTP service; no model is needed.
const generationDesign = `package design
import . "goa.design/goa/v3/dsl"
var _ = Service("orders", func() {
	Method("get_order", func() {
		Payload(String)
		Result(String)
		HTTP(func() { GET("/orders/{id}") })
	})
})
`

// TestGenerateCodeRequestRejectsLegacyTarget checks the generated HTTP and MCP
// ingress. A request to regenerate eval must never enter the mock refresher.
func TestGenerateCodeRequestRejectsLegacyTarget(t *testing.T) {
	t.Parallel()
	const invalid = `{"target":"eval"}`
	t.Run("HTTP", func(t *testing.T) {
		decode := genhttpserver.DecodeGenerateCodeRequest(goahttp.NewMuxer(), StrictJSONRequestDecoder)
		valid := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/workspace/generate", strings.NewReader("{}"))
		_, err := decode(valid)
		require.NoError(t, err)
		invalidRequest := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/workspace/generate", strings.NewReader(invalid))
		_, err = decode(invalidRequest)
		assertServiceError(t, err, "decode_payload")
		assert.ErrorContains(t, err, `unknown field "target"`)
	})
	t.Run("MCP", func(t *testing.T) {

		adapter := genmcphighbay.NewMCPAdapter(&genhighbay.Endpoints{
			GenerateCode: func(context.Context, any) (any, error) {
				t.Fatal("the request reached the endpoint before validation")
				return nil, nil
			},
		}, nil)
		result, err := adapter.ToolsCall(t.Context(), &genmcphighbay.ToolsCallPayload{
			Name: "generate_code", Arguments: []byte(invalid),
		})
		require.NoError(t, err)
		complete, ok := result.Outcome.AsComplete()
		require.True(t, ok)
		require.NotNil(t, complete.IsError)
		assert.True(t, *complete.IsError)
		require.NotEmpty(t, complete.Content)
		require.NotNil(t, complete.Content[0].Text)
		assert.Contains(t, *complete.Content[0].Text, `unknown field "target"`)
	})
}

// Do supplies the configured bearer token to the generated clients' requests.
func (d generationDoer) Do(request *http.Request) (*http.Response, error) {
	request.Header.Set("Authorization", "Bearer generation-token-builder")
	return d.client.Do(request)
}

// writeGenerationFiles lays out trusted test fixtures only in t.TempDir roots.
func writeGenerationFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
	}
}
