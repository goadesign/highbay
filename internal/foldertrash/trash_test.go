package foldertrash

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMoveRefusesNestedMount checks that the host rejects even a same-device
// mount before it tries to move the folder.
func TestMoveRefusesNestedMount(t *testing.T) {
	home := t.TempDir()
	folder := filepath.Join(home, "copy")
	mount := filepath.Join(folder, "mounted content")
	require.NoError(t, os.MkdirAll(mount, 0o700))
	trash := New(home, "")
	trash.mounts = func() ([]string, error) { return []string{mount}, nil }
	called := false
	err := trash.Move(t.Context(), folder, func() error {
		called = true
		return errors.New("test must never invoke the host Trash")
	})
	assert.ErrorContains(t, err, mount)
	assert.False(t, called)
	assert.DirExists(t, mount)
}
