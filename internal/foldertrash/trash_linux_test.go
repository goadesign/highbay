package foldertrash

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLinuxTrashMovesWholeFolder checks a real rename with restore metadata
// in a private Trash, including a refused move whose source stays in place.
func TestLinuxTrashMovesWholeFolder(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, "share")
	files, info := filepath.Join(data, "Trash", "files"), filepath.Join(data, "Trash", "info")
	require.NoError(t, os.MkdirAll(files, 0o700))
	require.NoError(t, os.MkdirAll(info, 0o700))
	folder := filepath.Join(home, "copy % #")
	require.NoError(t, os.Mkdir(folder, 0o700))
	notes := filepath.Join(folder, "notes.txt")
	require.NoError(t, os.WriteFile(notes, []byte("draft"), 0o600))
	before, err := folderID(folder)
	require.NoError(t, err)
	trash := New(home, data)
	refused := errors.New("copy changed")
	err = trash.Move(t.Context(), folder, func() error {
		entries, err := os.ReadDir(info)
		require.NoError(t, err)
		assert.Empty(t, entries)
		return refused
	})
	assert.ErrorIs(t, err, refused)
	assert.FileExists(t, notes)
	names, err := os.ReadDir(info)
	require.NoError(t, err)
	assert.Empty(t, names)
	require.NoError(t, trash.Move(t.Context(), folder, func() error { return nil }))
	assert.NoDirExists(t, folder)
	moved, err := os.ReadDir(files)
	require.NoError(t, err)
	require.Len(t, moved, 1)
	movedFolder := filepath.Join(files, moved[0].Name())
	after, err := folderID(movedFolder)
	require.NoError(t, err)
	assert.Equal(t, before.Ino, after.Ino)
	assert.FileExists(t, filepath.Join(movedFolder, "notes.txt"))
	restore, err := os.ReadFile(filepath.Join(info, moved[0].Name()+".trashinfo"))
	require.NoError(t, err)
	assert.Contains(t, string(restore), "[Trash Info]\nPath="+home+"/copy%20%25%20%23\nDeletionDate=")
}

// TestReadMountPaths recognizes an escaped mount point in a Linux table.
func TestReadMountPaths(t *testing.T) {
	paths, err := readMountPaths(strings.NewReader(`21 20 0:3 / /home/copy\040folder rw shared:1 - tmpfs tmpfs rw`))
	require.NoError(t, err)
	assert.Equal(t, []string{"/home/copy folder"}, paths)
}
