// This file checks writer-lock behavior that needs the underlying descriptor.
package records

import (
	"os"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCardStoreCloseReleasesDuplicatedLock checks that closing a store lets
// the next one open even while a child has a duplicate descriptor of its lock.
func TestCardStoreCloseReleasesDuplicatedLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	first := openStore(t, dir)
	fd, err := syscall.Dup(int(first.lock.file.Fd()))
	require.NoError(t, err)
	duplicate := os.NewFile(uintptr(fd), "duplicated cards lock")
	t.Cleanup(func() { assert.NoError(t, duplicate.Close()) })

	_, err = Open(dir)
	require.ErrorContains(t, err, "is in use by another process")
	require.NoError(t, first.Close())

	openStore(t, dir)
	_, err = Open(dir)
	assert.ErrorContains(t, err, "is in use by another process", "the new store still holds an exclusive lock")
}
