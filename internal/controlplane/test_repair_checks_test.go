package controlplane

import (
	"context"
	"errors"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRepairVerdictRetainsCompletedOutcome distinguishes late cancellation
// from an interruption that prevented the helper from returning a verdict.
func TestRepairVerdictRetainsCompletedOutcome(t *testing.T) {
	t.Parallel()
	const opID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const refusalText = "Go could not start in the selected module."
	refusal := genhighbay.MakeUnprocessable(errors.New(refusalText))
	passed := &genhighbay.RepairCheck{OpID: opID, State: "passed"}
	for _, tc := range []struct {
		name     string
		deadline bool
		result   *genhighbay.RepairCheck
		err      error
		state    string
		message  *string
	}{
		{"refusal followed by shutdown", false, nil, refusal, "setup_failed", new(refusalText)},
		{"refusal followed by deadline", true, nil, refusal, "setup_failed", new(refusalText)},
		{
			"actual shutdown interruption", false, nil, context.Canceled,
			"interrupted", new("The project server stopped before the check finished."),
		},
		{"success followed by shutdown", false, passed, nil, "passed", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, stop := context.WithCancel(t.Context())
			defer stop()
			ctx, expire := context.WithCancelCause(server)
			defer expire(nil)
			cp := &ControlPlane{serverCtx: server, checkTimeout: time.Minute}
			verdict, needsFreshCheck := cp.runRepairVerdict(ctx, opID, func(work context.Context) (checkHelperResult, error) {
				if tc.deadline {
					expire(errCheckTimeLimit)
					require.ErrorIs(t, context.Cause(work), errCheckTimeLimit)
				} else {
					stop()
					require.ErrorIs(t, context.Cause(work), context.Canceled)
				}
				return checkHelperResult{Repair: tc.result}, tc.err
			})
			assert.False(t, needsFreshCheck)
			require.NotNil(t, verdict.Repair)
			assert.Equal(t, opID, verdict.Repair.OpID)
			assert.Equal(t, tc.state, verdict.Repair.State)
			assert.Equal(t, tc.message, verdict.Repair.Message)
		})
	}
}
