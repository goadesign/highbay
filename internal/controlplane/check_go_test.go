package controlplane

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	goa "goa.design/goa/v3/pkg"

	"github.com/goadesign/highbay/internal/procgroup"
)

// TestCheckGoUsesFetchSettingsOnlyForResolution checks the command boundary
// shared by baseline and repair. Their dependency download gets the Git
// setting, while tests and their package inventory use the offline environment.
func TestCheckGoUsesFetchSettingsOnlyForResolution(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	op := &checkOperation{
		scratchDir: dir,
		goTool: CheckGo{ResolveEnv: []string{
			"GOPROXY=file:///fixture-go-proxy",
			"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=fetch.unpackLimit", "GIT_CONFIG_VALUE_0=1",
		}},
	}
	for _, step := range []string{"download", "resolve", "tidy"} {
		env := op.goEnv(dir, step)
		assert.Subset(t, env, op.goTool.ResolveEnv, step)
	}
	for _, step := range []string{"test", "inventory", "telemetry"} {
		env := op.goEnv(dir, step)
		assert.Contains(t, env, "GOPROXY=off", step)
		for _, value := range op.goTool.ResolveEnv {
			assert.NotContains(t, env, value, step)
		}
	}
}

// TestUnconfirmedStopFaultKeepsTheCauseOnTheSpan checks the one refusal for Go
// commands that may still run. A stop error found through wrapping and a
// join with a cancellation becomes a top-level fault with the safe message
// alone, while the kept folder and process group reach only the span. Other
// errors, a bare cancellation included, are not this refusal.
func TestUnconfirmedStopFaultKeepsTheCauseOnTheSpan(t *testing.T) {
	t.Parallel()
	stop := &procgroup.StopError{PGID: 4242, Err: errors.New("process group 4242 still has processes after 5s")}
	kept := fmt.Errorf("load external client module dependencies: %w; the temporary directory "+
		"/private/kept-dir is kept because the load's processes may still use it", errors.Join(stop, context.Canceled))
	cases := []struct {
		name  string
		err   error
		stuck bool
	}{
		{"a wrapped stop joined with a cancellation", kept, true},
		{"a cancellation alone", fmt.Errorf("load external client module dependencies: %w", context.Canceled), false},
		{"an ordinary failure", errors.New("go: example.com/dep@v1.0.0: not found"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spans := tracetest.NewSpanRecorder()
			_, span := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)).Tracer("test").Start(t.Context(), "op")
			fault, stuck := unconfirmedStopFault(span, tc.err, "mock generation")
			span.End()
			ended := spans.Ended()
			require.Len(t, ended, 1)
			assert.Equal(t, tc.stuck, stuck)
			if !tc.stuck {
				assert.NoError(t, fault)
				assert.Equal(t, codes.Unset, ended[0].Status().Code)
				assert.Empty(t, ended[0].Events())
				return
			}
			message := "Highbay could not confirm that the mock generation's Go commands stopped, so it kept their " +
				"files. The person running Highbay must make sure none of them is still running before the mock " +
				"generation runs again."
			disclosed, ok := fault.(*goa.ServiceError)
			require.True(t, ok, "the fault is the top-level error, so the MCP adapter finds it")
			assert.True(t, disclosed.Fault)
			assert.Equal(t, message, disclosed.Message)
			assert.NotContains(t, fault.Error(), "kept-dir")
			assert.NotContains(t, fault.Error(), "4242")
			assert.Equal(t, codes.Error, ended[0].Status().Code)
			assert.Equal(t, message, ended[0].Status().Description)
			require.Len(t, ended[0].Events(), 1)
			assert.Contains(t, fmt.Sprint(ended[0].Events()[0].Attributes), "/private/kept-dir")
		})
	}
}
