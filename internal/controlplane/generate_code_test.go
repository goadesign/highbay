// This file checks the generated mock-refresh request contract and what
// generate_code tells the Builder when mock generation fails.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhttpserver "github.com/goadesign/highbay/gen/http/highbay/server"
	genmcphighbay "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
)

// generationDoer authenticates test requests through the real ingress handler.
type generationDoer struct{ client *http.Client }

// stoppedGenerationService answers generate_code with what generate_code
// returns when the test's failure ends a canceled mock generation.
type stoppedGenerationService struct {
	refusalContractService
	cp      *ControlPlane
	failure error
}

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

// TestGenerateCodeRefusesAgainWhileItsGoCommandsMayRun checks the Builder's
// reading of a canceled mock generation. When the load's Go commands may still
// run, the refusal outranks the cancellation: the Builder learns the person
// running Highbay must check first, never to call again, and never sees the
// kept folder or process group. A plain cancellation still says to call again.
func TestGenerateCodeRefusesAgainWhileItsGoCommandsMayRun(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	stop := &procgroup.StopError{PGID: 4242, Err: errors.New("process group 4242 still has processes after 5s")}
	cases := []struct {
		name, want string
		failure    error
	}{
		{
			name: "Go commands that may still run",
			failure: fmt.Errorf("load external client module dependencies: %w; the temporary directory "+
				"/private/kept-dir is kept because the load's processes may still use it",
				errors.Join(stop, context.Canceled)),
			want: "Highbay could not confirm that the mock generation's Go commands stopped, so it kept their " +
				"files. The person running Highbay must make sure none of them is still running before the mock " +
				"generation runs again.",
		},
		{
			name:    "a cancellation alone",
			failure: fmt.Errorf("load external client module dependencies: %w", context.Canceled),
			want:    "code generation was canceled; call again on a running server",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			service := stoppedGenerationService{
				refusalContractService: refusalContractService{Service: cp}, cp: cp, failure: tc.failure,
			}
			handler := NewHTTPHandler(service, func(*http.Request) (Principal, error) {
				return Principal{ID: "alice@example.com", Kind: CallerBuilder}, nil
			})
			body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"generate_code",` +
				`"arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",` +
				`"io.modelcontextprotocol/clientCapabilities":{}}}}`
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("MCP-Protocol-Version", "2026-07-28")
			req.Header.Set("Mcp-Method", "tools/call")
			req.Header.Set("Mcp-Name", "generate_code")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			raw := rec.Body.String()
			assert.NotContains(t, raw, "kept-dir")
			assert.NotContains(t, raw, "4242")
			var reply struct {
				Error *struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &reply), raw)
			require.NotNil(t, reply.Error, raw)
			assert.Equal(t, -32603, reply.Error.Code)
			assert.Equal(t, tc.want, reply.Error.Message)
		})
	}
}

// Do supplies the configured bearer token to the generated clients' requests.
func (d generationDoer) Do(request *http.Request) (*http.Response, error) {
	request.Header.Set("Authorization", "Bearer generation-token-builder")
	return d.client.Do(request)
}

// GenerateCode classifies the test's failure as generate_code does after the
// evaluator returns it for a canceled call.
func (s stoppedGenerationService) GenerateCode(
	ctx context.Context, _ *genhighbay.GenerateCodePayload,
) (*genhighbay.GenerateCodeResult, error) {
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	return nil, s.cp.mockGenerationFailure(canceled, trace.SpanFromContext(ctx), s.failure)
}

// TestGenerateCodeCloseFailureStaysOnTheSpan checks the two cleanup steps of
// generate_code: closing the Studio base source and the module directories.
// The raw failure, which can name a path, reaches only the span. After an
// earlier failure the caller's error is left as it was, since neither
// function's error result can be set from a deferred close. After
// publication the caller gets the fixed warning.
func TestGenerateCodeCloseFailureStaysOnTheSpan(t *testing.T) {
	t.Parallel()
	const warning = "external mocks were updated; closing the Studio base source failed; inspect the server trace for details"
	closeErr := errors.New("close /private/kept-dir/module: bad file descriptor")
	for _, published := range []bool{false, true} {
		t.Run(map[bool]string{false: "after an earlier failure", true: "after publication"}[published], func(t *testing.T) {
			t.Parallel()
			spans := tracetest.NewSpanRecorder()
			_, span := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)).Tracer("test").Start(t.Context(), "op")
			var res *genhighbay.GenerateCodeResult
			if published {
				res = &genhighbay.GenerateCodeResult{FilesWritten: []string{"clients/pay/mocks/mock_gen.go"}, Warnings: []string{}}
			}
			recordCloseFailure(span, res, closeErr, warning)
			span.End()
			if published {
				assert.Equal(t, []string{warning}, res.Warnings)
			}
			ended := spans.Ended()
			require.Len(t, ended, 1)
			require.Len(t, ended[0].Events(), 1)
			assert.Contains(t, fmt.Sprint(ended[0].Events()[0].Attributes), "/private/kept-dir")
		})
	}
}
