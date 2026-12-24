package controlplane

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/procgroup"
)

// TestReleaseExportKeepsAFolderGoCommandsMayStillUse checks the one decision
// both committed exports make once their Go commands return: an export whose
// command groups were not confirmed stopped is kept and named, and the
// caller still finds the stop failure; any other result removes the export.
func TestReleaseExportKeepsAFolderGoCommandsMayStillUse(t *testing.T) {
	t.Parallel()
	failed := errors.New("go list exited 1")
	stuck := &procgroup.StopError{PGID: 4242, Err: errors.New("the group did not empty")}
	cases := []struct {
		name string
		err  error
		kept bool
	}{
		{name: "the commands succeeded", err: nil},
		{name: "a command failed and its group stopped", err: failed},
		{name: "a command group was not confirmed stopped", err: fmt.Errorf("list packages: %w", errors.Join(failed, stuck)), kept: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "proposal-go-packages-1")
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "services"), 0o700))

			err := releaseExport(dir, tc.err)

			if !tc.kept {
				assert.NoDirExists(t, dir)
				if tc.err == nil {
					assert.NoError(t, err)
				} else {
					assert.ErrorIs(t, err, tc.err)
					assert.NotContains(t, err.Error(), "is kept")
				}
				return
			}
			assert.DirExists(t, dir)
			assert.ErrorContains(t, err, dir+" is kept")
			var found *procgroup.StopError
			require.ErrorAs(t, err, &found)
			assert.Equal(t, 4242, found.PGID)
			assert.ErrorIs(t, err, failed)
		})
	}
}
