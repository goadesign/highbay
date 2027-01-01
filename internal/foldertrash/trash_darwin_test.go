package foldertrash

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMacTrashCommand exercises the exact invocation without using the
// logged-in user's Trash.
func TestMacTrashCommand(t *testing.T) {
	home := t.TempDir()
	folder := filepath.Join(home, "folder with a space")
	require.NoError(t, os.Mkdir(folder, 0o700))
	saved := savedFolder(t, folder)
	verified, calls := false, 0
	verify := func() error { verified = true; return nil }
	run := func(_ context.Context, path string, args ...string) ([]byte, error) {
		calls++
		assert.True(t, verified)
		assert.Equal(t, "/usr/bin/trash", path)
		assert.Equal(t, []string{"-s", folder}, args)
		return nil, nil
	}
	require.NoError(t, moveOnMac(t.Context(), saved, home, verify, run))
	assert.Equal(t, 1, calls)
	refused := errors.New("copy changed")
	err := moveOnMac(t.Context(), saved, home, func() error { return refused }, run)
	assert.ErrorIs(t, err, refused)
	assert.Equal(t, 1, calls)
	assert.DirExists(t, folder)
}
