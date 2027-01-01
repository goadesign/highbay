// This file checks writer-lock behavior that needs the underlying descriptor.
package records

import (
	"os"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCardStoreCloseReleasesDuplicatedLock checks that releasing a writer lets
// the next one acquire the lock even while a child has a duplicate descriptor.
func TestCardStoreCloseReleasesDuplicatedLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, first, err := AcquireWriter(dir)
	require.NoError(t, err)
	t.Cleanup(func() {
		if first != nil {
			assert.NoError(t, first.Release())
		}
	})
	fd, err := syscall.Dup(int(first.file.Fd()))
	require.NoError(t, err)
	duplicate := os.NewFile(uintptr(fd), "duplicated cards lock")
	t.Cleanup(func() { assert.NoError(t, duplicate.Close()) })

	_, _, err = AcquireWriter(dir)
	require.ErrorContains(t, err, "is in use by another process")
	released := first
	first = nil
	require.NoError(t, released.Release())

	_, second, err := AcquireWriter(dir)
	require.NoError(t, err, "Release unlocks the directory while the duplicate remains open")
	t.Cleanup(func() { assert.NoError(t, second.Release()) })
	_, _, err = AcquireWriter(dir)
	assert.ErrorContains(t, err, "is in use by another process", "the new writer still holds an exclusive lock")
}
