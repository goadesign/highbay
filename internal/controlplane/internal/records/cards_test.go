// This file checks how card files are named, listed and replaced, and that a
// closed store leaves them alone.
package records

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCardFileNames checks that a card's file name comes from a hash of its
// change ID, and that the names of other files are not taken for cards.
func TestCardFileNames(t *testing.T) {
	t.Parallel()
	name := CardFileName("../../etc/passwd")
	assert.Equal(t, name, filepath.Base(name), "the file stays inside the cards directory")
	assert.NotEqual(t, CardFileName("Req-1"), CardFileName("req-1"), "IDs differing only in case get different files")
	key, isCard := CardFileKey(name)
	assert.True(t, isCard)
	assert.Equal(t, name, key+".json")

	store := openStore(t, t.TempDir())
	require.NoError(t, store.SaveCard("chg", []byte("{}")))
	for _, other := range []string{"workspace.json", key, key + ".json.tmp", stagingFile} {
		_, isCard := CardFileKey(other)
		assert.False(t, isCard, other)
		require.NoError(t, os.WriteFile(filepath.Join(store.Dir(), other), nil, 0o600))
	}
	names, err := store.CardFileNames()
	require.NoError(t, err)
	assert.Equal(t, []string{CardFileName("chg")}, names)
}

// TestReadCardRefusesALink checks that a link at a card's name is not followed,
// and that a card nobody saved is absent instead of an error.
func TestReadCardRefusesALink(t *testing.T) {
	t.Parallel()
	store := openStore(t, t.TempDir())
	_, found, err := store.ReadCard("chg")
	require.NoError(t, err)
	assert.False(t, found)
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	require.NoError(t, os.WriteFile(elsewhere, []byte("{}"), 0o600))
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(store.Dir(), CardFileName("chg"))))
	_, found, err = store.ReadCard("chg")
	assert.ErrorIs(t, err, syscall.ELOOP)
	assert.False(t, found)
}

// TestSaveCardDoesNotFollowAStagingLink plants a link at the staging name and
// checks that a save fails instead of writing through it.
func TestSaveCardDoesNotFollowAStagingLink(t *testing.T) {
	t.Parallel()
	store := openStore(t, t.TempDir())
	victim := filepath.Join(t.TempDir(), "victim")
	require.NoError(t, os.WriteFile(victim, []byte("keep"), 0o600))
	require.NoError(t, os.Symlink(victim, filepath.Join(store.Dir(), stagingFile)))
	assert.ErrorContains(t, store.SaveCard("chg", []byte("{}")), `save change card "chg"`)
	assertFile(t, victim, "keep")
	assert.NoFileExists(t, filepath.Join(store.Dir(), CardFileName("chg")))
}

// TestSaveCardSaysWhenOnlyItsDurabilityFailed fails the flush after the rename.
// The new card is in place by then, and the error must not claim otherwise.
func TestSaveCardSaysWhenOnlyItsDurabilityFailed(t *testing.T) {
	t.Parallel()
	store := openStore(t, t.TempDir())
	require.NoError(t, store.SaveCard("chg", []byte("before")))
	store.syncCards = func(*os.File) error { return syscall.EIO }
	err := store.SaveCard("chg", []byte("after"))
	assert.ErrorIs(t, err, syscall.EIO)
	assert.ErrorContains(t, err, `change card "chg" is saved but may not survive a crash`)
	data, found, err := store.ReadCard("chg")
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, "after", string(data))
}

// TestAClosedStoreReadsAndWritesNoCard closes a store while another process
// may already hold its directory, and checks that late calls change nothing.
func TestAClosedStoreReadsAndWritesNoCard(t *testing.T) {
	t.Parallel()
	store := openStore(t, t.TempDir())
	require.NoError(t, store.SaveCard("chg", []byte("before")))
	assert.False(t, store.Closed())
	require.NoError(t, store.Close())
	assert.True(t, store.Closed())

	_, err := store.CardFileNames()
	assert.ErrorIs(t, err, ErrClosed)
	_, _, err = store.ReadCard("chg")
	assert.ErrorIs(t, err, ErrClosed)
	_, err = store.ReadCardFile(CardFileName("chg"))
	assert.ErrorIs(t, err, ErrClosed)
	assert.ErrorIs(t, store.SaveCard("chg", []byte("after")), ErrClosed)
	_, err = store.SaveEvidence("late")
	assert.ErrorIs(t, err, ErrClosed)
	assert.Nil(t, store.HandOver(), "a closed store has no lock to pass on")

	assertFile(t, filepath.Join(store.Dir(), CardFileName("chg")), "before")
	assert.NoDirExists(t, filepath.Join(store.Dir(), evidenceDirectory))
}

// openStore opens the store in dir and closes it when the test ends.
func openStore(t *testing.T, dir string) *Store {
	t.Helper()
	store, err := Open(dir)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, store.Close()) })
	return store
}

// assertFile checks the content of the file at path.
func assertFile(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, want, string(data))
}
