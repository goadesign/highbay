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
	trash, home, files, info := privateLinuxTrash(t)
	folder := filepath.Join(home, "copy % #")
	require.NoError(t, os.Mkdir(folder, 0o700))
	notes := filepath.Join(folder, "notes.txt")
	require.NoError(t, os.WriteFile(notes, []byte("draft"), 0o600))
	saved := savedFolder(t, folder)
	refused := errors.New("copy changed")
	err := trash.Move(t.Context(), saved, func() error {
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
	require.NoError(t, trash.Move(t.Context(), saved, func() error { return nil }))
	assert.NoDirExists(t, folder)
	moved, err := os.ReadDir(files)
	require.NoError(t, err)
	require.Len(t, moved, 1)
	movedFolder := filepath.Join(files, moved[0].Name())
	after := savedFolder(t, movedFolder)
	assert.Equal(t, saved.Inode, after.Inode)
	assert.FileExists(t, filepath.Join(movedFolder, "notes.txt"))
	restore, err := os.ReadFile(filepath.Join(info, moved[0].Name()+".trashinfo"))
	require.NoError(t, err)
	assert.Contains(t, string(restore), "[Trash Info]\nPath="+home+"/copy%20%25%20%23\nDeletionDate=")
}

// TestLinuxTrashRefusesChangedParent checks the open parent's child and the
// absolute path against the saved identity when the two paths diverge.
func TestLinuxTrashRefusesChangedParent(t *testing.T) {
	for _, tc := range []struct {
		name         string
		liveOriginal bool
		refusal      string
	}{
		{"open parent holds the replacement", false, "opened parent no longer contains the original folder"},
		{"absolute path leads to the replacement", true, "changed before the move"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trash, home, files, info := privateLinuxTrash(t)
			liveParent := filepath.Join(home, "live")
			otherParent := filepath.Join(home, "other")
			openedParent := filepath.Join(home, "opened")
			live := filepath.Join(liveParent, "copy")
			other := filepath.Join(otherParent, "copy")
			require.NoError(t, os.MkdirAll(live, 0o700))
			require.NoError(t, os.MkdirAll(other, 0o700))
			original := other
			if tc.liveOriginal {
				original = live
			}
			saved := savedFolder(t, original)
			saved.Path = live
			err := trash.Move(t.Context(), saved, func() error {
				if tc.liveOriginal {
					require.NoError(t, saved.verifyPath())
				}
				require.NoError(t, os.Rename(liveParent, openedParent))
				require.NoError(t, os.Rename(otherParent, liveParent))
				if !tc.liveOriginal {
					return saved.verifyPath()
				}
				return nil
			})
			assert.ErrorContains(t, err, tc.refusal)
			assert.DirExists(t, live)
			assert.DirExists(t, filepath.Join(openedParent, "copy"))
			for _, path := range []string{files, info} {
				entries, err := os.ReadDir(path)
				require.NoError(t, err)
				assert.Empty(t, entries)
			}
		})
	}
}

// privateLinuxTrash creates the restore and payload directories on the same
// filesystem as the folders under test.
func privateLinuxTrash(t *testing.T) (trash Trash, home, files, info string) {
	t.Helper()
	home = t.TempDir()
	data := filepath.Join(home, "share")
	files, info = filepath.Join(data, "Trash", "files"), filepath.Join(data, "Trash", "info")
	require.NoError(t, os.MkdirAll(files, 0o700))
	require.NoError(t, os.MkdirAll(info, 0o700))
	return New(home, data), home, files, info
}

// TestReadMountPaths recognizes an escaped mount point in a Linux table.
func TestReadMountPaths(t *testing.T) {
	paths, err := readMountPaths(strings.NewReader(`21 20 0:3 / /home/copy\040folder rw shared:1 - tmpfs tmpfs rw`))
	require.NoError(t, err)
	assert.Equal(t, []string{"/home/copy folder"}, paths)
}
