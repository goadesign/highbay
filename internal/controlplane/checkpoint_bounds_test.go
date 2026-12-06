// This file checks numeric bounds at the page generator and response boundary.
package controlplane

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestCheckpointGeneratedNumericBounds generates validators in t.TempDir,
// retaining real declared bounds and adding synthetic number/maximum cases.
// It never rewrites the checkout or adds a production schema for a test.
func TestCheckpointGeneratedNumericBounds(t *testing.T) {
	node := requirePageTools(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "../../ui/checkpoint/testing/build_bounds.cjs", t.TempDir())
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "numeric validator generation failed:\n%s", out)
	require.True(t, strings.HasSuffix(string(out), "NUMERIC-BOUNDS-PASSED\n"), "unexpected generator proof output:\n%s", out)
}
