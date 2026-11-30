// A generated service may claim a listening socket from its supervisor.
package service

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListenRejectsARegularFileWithoutClosingIt(t *testing.T) {
	descriptor, err := os.Create(filepath.Join(t.TempDir(), "payload"))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, descriptor.Close()) })
	listener, err := Listen(strconv.Itoa(int(descriptor.Fd())), "")
	require.ErrorContains(t, err, "is not a socket")
	assert.Nil(t, listener)
	_, err = descriptor.Stat()
	assert.NoError(t, err)
}
