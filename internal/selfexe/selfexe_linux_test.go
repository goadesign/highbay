// This file proves the Linux handoff rejects source files it cannot execute safely.
package selfexe

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBindRefusesSourceWithoutOrdinaryExecuteAccess checks that Bind
// closes the original file on refusal and creates no executable copy.
func TestBindRefusesSourceWithoutOrdinaryExecuteAccess(t *testing.T) {
	for _, test := range []struct {
		name string
		mode os.FileMode
	}{
		{name: "execute bits absent", mode: 0o600},
		{name: "set-user-ID executable", mode: 0o700 | os.ModeSetuid},
		{name: "set-group-ID executable", mode: 0o700 | os.ModeSetgid},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			installed := filepath.Join(dir, "highbay")
			require.NoError(t, os.WriteFile(installed, []byte("executable fixture"), 0o600))
			require.NoError(t, os.Chmod(installed, test.mode))
			file, err := os.Open(installed)
			require.NoError(t, err)
			copies := filepath.Join(dir, "executables")

			image, err := Bind(copies, installed, file)
			if image != nil {
				require.NoError(t, image.Close())
			}
			assert.ErrorIs(t, err, ErrExecuteDenied)
			var access *ExecuteAccessError
			require.ErrorAs(t, err, &access)
			assert.False(t, access.SourceAllowed)
			assert.Nil(t, image)
			_, err = file.Stat()
			assert.ErrorIs(t, err, os.ErrClosed)
			assert.NoDirExists(t, copies)
		})
	}
}

// lockInherited reports false: on Linux no process holds a copy's lock.
func lockInherited() bool { return false }
