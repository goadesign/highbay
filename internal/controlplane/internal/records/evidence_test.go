// This file checks that a reference returned by SaveEvidence always names a
// complete, durable file, and that a damaged file is never returned.
package records

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// TestSaveEvidenceIgnoresAnUnfinishedSave leaves the staging file of an
// interrupted save, or a link at its name, and checks that no reader sees it
// and that the next save replaces it.
func TestSaveEvidenceIgnoresAnUnfinishedSave(t *testing.T) {
	t.Parallel()
	victim := filepath.Join(t.TempDir(), "victim")
	require.NoError(t, os.WriteFile(victim, []byte("keep"), 0o600))
	for name, leave := range map[string]func(staging string) error{
		"partly written": func(staging string) error { return os.WriteFile(staging, []byte(`{"out`), 0o600) },
		"a link":         func(staging string) error { return os.Symlink(victim, staging) },
	} {
		t.Run(name, func(t *testing.T) {
			store := openStore(t, t.TempDir())
			first, err := store.SaveEvidence("first")
			require.NoError(t, err)
			staging := filepath.Join(store.Dir(), evidenceDirectory, stagingFile)
			require.NoError(t, leave(staging))
			require.NoError(t, store.CheckEvidence(first))

			second, err := store.SaveEvidence("second")
			require.NoError(t, err)
			value, err := ReadEvidence[string](store, second)
			require.NoError(t, err)
			assert.Equal(t, "second", *value)
			_, err = os.Lstat(staging)
			assert.ErrorIs(t, err, fs.ErrNotExist)
			assertFile(t, victim, "keep")
		})
	}
}

// TestSaveEvidenceWaitsForTheDirectory fails the flush that makes the file's
// name durable. SaveEvidence must then return no reference, whether it wrote
// the file or found it there, because a card would name it.
func TestSaveEvidenceWaitsForTheDirectory(t *testing.T) {
	t.Parallel()
	store := openStore(t, t.TempDir())
	flush := store.syncEvidence
	store.syncEvidence = func(int) error { return syscall.EIO }
	for _, state := range []string{"new file", "existing file"} {
		ref, err := store.SaveEvidence("design")
		assert.ErrorIs(t, err, syscall.EIO, state)
		assert.Zero(t, ref, state)
	}
	store.syncEvidence = flush
	ref, err := store.SaveEvidence("design")
	require.NoError(t, err)
	assert.NoError(t, store.CheckEvidence(ref))
}

// TestPublishEvidenceNeverReplacesAFile gives the final name to another file
// first. Cards that name it must keep the content they were saved with.
func TestPublishEvidenceNeverReplacesAFile(t *testing.T) {
	t.Parallel()
	store := openStore(t, t.TempDir())
	ref, err := store.SaveEvidence("design")
	require.NoError(t, err)
	dirFD, err := store.openEvidenceDirectory()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, unix.Close(dirFD)) })

	err = publishEvidence(dirFD, evidenceFileName(ref), []byte("other"))
	assert.ErrorIs(t, err, fs.ErrExist)
	assertFile(t, evidencePath(store, ref), `"design"`)
	assert.NoFileExists(t, filepath.Join(store.Dir(), evidenceDirectory, stagingFile))
}

// TestDamagedEvidence checks what each reader refuses. CheckEvidence reads no
// content, so it can't see a change that keeps the length.
func TestDamagedEvidence(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		damage func(t *testing.T, path string)
		says   string
		// unchecked is true when CheckEvidence accepts the damage.
		unchecked bool
	}{
		{
			name:   "missing file",
			damage: func(t *testing.T, path string) { require.NoError(t, os.Remove(path)) },
			says:   "open saved design evaluation",
		},
		{
			name: "another length",
			damage: func(t *testing.T, path string) {
				require.NoError(t, os.WriteFile(path, []byte(`"design" `), 0o600))
			},
			says: "length or file type does not match its reference",
		},
		{
			name: "other content of the same length",
			damage: func(t *testing.T, path string) {
				require.NoError(t, os.WriteFile(path, []byte(`"Design"`), 0o600))
			},
			says:      "does not match its reference",
			unchecked: true,
		},
		{
			name: "a link to the same content",
			damage: func(t *testing.T, path string) {
				moved := filepath.Join(t.TempDir(), "moved")
				require.NoError(t, os.Rename(path, moved))
				require.NoError(t, os.Symlink(moved, path))
			},
			says: "open saved design evaluation",
		},
		{
			name: "a directory others can read",
			damage: func(t *testing.T, path string) {
				require.NoError(t, os.Chmod(filepath.Dir(path), 0o750))
			},
			says: "must be private to this account",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			store := openStore(t, t.TempDir())
			ref, err := store.SaveEvidence("design")
			require.NoError(t, err)
			path := evidencePath(store, ref)
			test.damage(t, path)

			_, err = ReadEvidence[string](store, ref)
			assert.ErrorContains(t, err, test.says)
			if err := store.CheckEvidence(ref); test.unchecked {
				assert.NoError(t, err)
				_, err = store.SaveEvidence("design")
				assert.ErrorContains(t, err, test.says, "a save does not adopt the damaged file either")
				assertFile(t, path, `"Design"`)
			} else {
				assert.ErrorContains(t, err, test.says)
			}
		})
	}
}

// evidencePath returns the file ref names.
func evidencePath(store *Store, ref EvidenceReference) string {
	return filepath.Join(store.Dir(), evidenceDirectory, evidenceFileName(ref))
}
