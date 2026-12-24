// This file checks the callers of Highbay's evaluator and Go commands when
// those commands may still run: none reads it as a design failure, falls back
// as if nothing ran, or hands its raw text, kept folder included, to a caller.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/procgroup"
)

// keptStop is what an evaluation returns when its group did not empty: the
// stop, joined with the cancellation that started it, and the kept folder.
func keptStop() error {
	stop := &procgroup.StopError{PGID: 4242, Err: errors.New("process group 4242 still has processes after 5s")}
	return fmt.Errorf("load module dependencies: %w; the temporary directory /private/kept-dir is kept "+
		"because the load's processes may still use it", errors.Join(stop, context.Canceled))
}

// TestEndpointPolicyReportsGoCommandsThatMayStillRun checks the one owner of
// caller-visible text. An operation that returns a stop without naming it,
// even joined with a cleanup failure, answers with the operator fault, and
// its request span records the raw cause once. A named refusal keeps its own
// message, and Git commands that may still run and an ordinary failure are
// left as they were.
func TestEndpointPolicyReportsGoCommandsThatMayStillRun(t *testing.T) {
	t.Parallel()
	named := genhighbay.MakeMergeConflict(fmt.Errorf("Merge failed. Inspect the branch before retrying.\n%w", keptStop()))
	ordinary := errors.New("storage failed")
	git := fmt.Errorf("git merge failed: %w", fmt.Errorf("%w: %w", errMergeGitProcessActive,
		&procgroup.StopError{PGID: 4243, Err: errors.New("process group 4243 still has processes after 2s")}))
	cases := []struct {
		name      string
		err, want error
	}{
		{name: "an unnamed stop", err: keptStop()},
		{name: "a stop joined with a cleanup failure", err: errors.Join(keptStop(), errors.New("close /private/kept-dir/src"))},
		{name: "a named refusal that holds a stop", err: named, want: named},
		{name: "Git commands that may still run", err: git, want: git},
		{name: "an ordinary failure", err: ordinary, want: ordinary},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exporter := tracetest.NewInMemoryExporter()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
			defer func() { assert.NoError(t, provider.Shutdown(t.Context())) }()
			endpoint := authorizeOperation("diff",
				func(context.Context, any) (any, error) { return "partial", tc.err },
				provider.Tracer("test"), nil, ignoreOperation)
			result, err := endpoint(asCaller("alice@example.com", CallerGuide), nil)
			spans := exporter.GetSpans()
			require.Len(t, spans, 1)
			if tc.want != nil {
				assert.Same(t, tc.want, err)
				return
			}
			assert.Nil(t, result)
			fault, ok := err.(*goa.ServiceError)
			require.True(t, ok, "the fault is the top-level error")
			assert.True(t, fault.Fault)
			assert.Equal(t, "Highbay could not confirm that the request's Go commands stopped, so it kept their "+
				"files. The person running Highbay must make sure none of them is still running before the request "+
				"runs again.", fault.Message)
			assert.NotContains(t, err.Error(), "kept-dir")
			assert.Equal(t, codes.Error, spans[0].Status.Code)
			require.Len(t, spans[0].Events, 1, "the raw cause is recorded once")
			assert.Contains(t, fmt.Sprint(spans[0].Events[0].Attributes), "/private/kept-dir")
		})
	}
}

// TestBaselineEvaluationKeepsOnlyDesignFailures checks what ProposeChange and
// ReviseChange do with a failed evaluation of the committed baseline. Go
// commands that may still run end the call, even when it was canceled. A
// cancellation alone ends it as before, and a committed design that does not
// evaluate keeps the fallback that reads it as needing repair.
func TestBaselineEvaluationKeepsOnlyDesignFailures(t *testing.T) {
	t.Parallel()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	design := errors.New("Code generation failed while compiling the design.")

	assert.ErrorAs(t, baselineEvaluationFailure(canceled, keptStop()), new(*procgroup.StopError))
	assert.ErrorAs(t, baselineEvaluationFailure(t.Context(), keptStop()), new(*procgroup.StopError))
	assert.ErrorIs(t, baselineEvaluationFailure(canceled, design), context.Canceled)
	assert.NoError(t, baselineEvaluationFailure(t.Context(), design))
}

// TestRepairCheckSavesTheStop checks what a repair's candidate check saves
// when its design evaluation could not confirm its Go commands stopped after
// the check's time limit ended it. The design check says so with no design
// output, the verdict the worker reads says so instead of the time limit, and
// only the span records the raw cause, once. A design that does not evaluate
// is still saved with its output.
func TestRepairCheckSavesTheStop(t *testing.T) {
	t.Parallel()
	const opID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	stopped := "Highbay could not confirm that the repair check's Go commands stopped, so it kept their files. " +
		"Make sure none of them is still running, then retry the repair check."
	spans := tracetest.NewSpanRecorder()
	server, stop := context.WithCancel(t.Context())
	defer stop()
	ctx, expire := context.WithCancelCause(server)
	defer expire(nil)
	ctx, span := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)).Tracer("test").Start(ctx, "repair")
	cp := &ControlPlane{serverCtx: server, checkTimeout: time.Minute}
	design, output, stoppedErr := repairDesignEvaluationFailure(
		&genhighbay.RepairDesignCheck{State: "failed", ExampleLocations: []*genhighbay.RepairExampleLocation{}},
		testRepairRecord{}, map[string]string{}, keptStop())
	assert.Equal(t, stopped, design.Message)
	assert.Nil(t, output, "no design output is saved for a check that did not finish")
	require.ErrorAs(t, stoppedErr, new(*procgroup.StopError), "the stop ends the candidate check")
	verdict, needsFreshCheck := cp.runRepairVerdict(ctx, opID, func(context.Context) (checkHelperResult, error) {
		expire(errCheckTimeLimit)
		return checkHelperResult{}, stoppedErr
	})
	span.End()

	assert.False(t, needsFreshCheck)
	require.NotNil(t, verdict.Repair)
	assert.Equal(t, "setup_failed", verdict.Repair.State)
	assert.Equal(t, new(stopped), verdict.Repair.Message)
	require.Len(t, spans.Ended()[0].Events(), 1)
	assert.Contains(t, fmt.Sprint(spans.Ended()[0].Events()[0].Attributes), "/private/kept-dir")

	design, output, stoppedErr = repairDesignEvaluationFailure(
		&genhighbay.RepairDesignCheck{State: "failed", ExampleLocations: []*genhighbay.RepairExampleLocation{}},
		testRepairRecord{}, map[string]string{}, errors.New("compile the design: exit status 1"))
	assert.NoError(t, stoppedErr)
	assert.Equal(t, "Highbay could not evaluate the updated design.", design.Message)
	assert.NotNil(t, output)
}

// TestRepairCheckReadsAKeptMarker runs a repair check through the real helper
// boundary. A helper that keeps its marker and reports an interrupted test,
// as one does after a stop it could not confirm, gives a setup failure that
// says the Go commands may still run, not an interrupted check to retry.
func TestRepairCheckReadsAKeptMarker(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{
		CardsDir: filepath.Join(realTempDir(t), "cards"), CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
	})
	interrupted := repairSetupFailure(newOperationID(), "The check was canceled before it finished.")
	interrupted.State = "interrupted"
	standInCheckHelper(t, cp, checkHelperResult{Repair: interrupted})
	check, needsFreshCheck := cp.runRepairModuleCheck(t.Context(), newOperationID(), checkToolRepair,
		func(_ context.Context, source string, _ *os.Root) (string, error) {
			return "", os.WriteFile(filepath.Join(source, "go.mod"), []byte("module example.test/source\n"), 0o600)
		})
	assert.False(t, needsFreshCheck)
	require.NotNil(t, check)
	assert.Equal(t, "setup_failed", check.State)
	assert.Equal(t, new("Highbay could not confirm that the repair check's Go commands stopped, so it kept their "+
		"files. Make sure none of them is still running, then retry the repair check."), check.Message)
}

// TestRepositoryHeadSnapshotNamesTheStop checks the Studio snapshot of the
// repository head. Go commands that may still run are named, even when the
// evaluation's time limit also ended, in place of an evaluation the design
// failed. A time limit alone is unavailable, and a design failure stays one.
func TestRepositoryHeadSnapshotNamesTheStop(t *testing.T) {
	t.Parallel()
	stopped := "Highbay could not confirm that the design evaluation's Go commands stopped, so it kept their " +
		"files. Make sure none of them is still running, then retry the design evaluation."
	for _, timedOut := range []bool{true, false} {
		_, diags, unavailable := repositoryHeadEvaluationFailure(t.Context(), timedOut, keptStop())
		require.NoError(t, unavailable, "timed out: %v", timedOut)
		require.Len(t, diags, 1)
		assert.Contains(t, diags[0].Message, stopped)
		assert.NotContains(t, diags[0].Message, "kept-dir")
	}
	_, _, unavailable := repositoryHeadEvaluationFailure(t.Context(), true, nil)
	assertServiceError(t, unavailable, "unavailable")
	_, diags, unavailable := repositoryHeadEvaluationFailure(t.Context(), false, errors.New("compile: exit status 1"))
	require.NoError(t, unavailable)
	require.Len(t, diags, 1)
	assert.NotContains(t, diags[0].Message, "could not confirm")
}

// TestDraftCreationKeepsTheStopUnnamed checks the error the draft's operation
// returns. Go commands that may still run stay unnamed for the endpoint
// policy; another failure is unprocessable, and a refusal stays itself.
func TestDraftCreationKeepsTheStopUnnamed(t *testing.T) {
	t.Parallel()
	stop := keptStop()
	assert.Same(t, stop, draftCreationError(stop))
	refusal := genhighbay.MakeConflict(errors.New("Read again."))
	assert.Same(t, refusal, draftCreationError(refusal))
	assertServiceError(t, draftCreationError(errors.New("write draft list")), "unprocessable")
}
