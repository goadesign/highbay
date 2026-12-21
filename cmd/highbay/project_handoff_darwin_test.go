// These tests cover the macOS handoff socket at its size boundary: the
// largest handoff this system lets a socket hold arrives whole, one byte
// more is refused while the server still serves, and the next server reads
// no more than a socket's receive buffer admits.
package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// ordinaryFileRefusal is how the next server refuses, on macOS, a descriptor
// of an ordinary file.
const ordinaryFileRefusal = "holds no server handoff"

// TestServerHandoffSocketBoundary holds a handoff of exactly the largest
// buffer this system allows a socket (kern.ipc.maxsockbuf), which the next
// server reads whole, and one a byte larger, which is refused when the
// replacement prepares it: macOS may cap a larger buffer without an error, so
// only the bytes the socket took prove it fits.
func TestServerHandoffSocketBoundary(t *testing.T) {
	limit, err := unix.SysctlUint32("kern.ipc.maxsockbuf")
	require.NoError(t, err)
	largest := int(limit)

	t.Run("the largest handoff a socket holds arrives whole", func(t *testing.T) {
		raw := bytes.Repeat([]byte{'x'}, largest)
		held, err := holdHandoff(raw)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, held.Close()) })
		content, err := handoffContent(held)
		require.NoError(t, err)
		read, err := io.ReadAll(content)
		require.NoError(t, err)
		assert.True(t, bytes.Equal(raw, read), "read %d of %d bytes", len(read), len(raw))
	})

	t.Run("one byte more is refused", func(t *testing.T) {
		held, err := holdHandoff(bytes.Repeat([]byte{'x'}, largest+1))
		require.ErrorContains(t, err, fmt.Sprintf("the server handoff (%d bytes)", largest+1))
		assert.ErrorContains(t, err, "kern.ipc.maxsockbuf")
		assert.Nil(t, held)
	})

	t.Run("a socket holding more than its receive buffer admits is refused", func(t *testing.T) {
		// macOS keeps bytes already queued when the buffer shrinks, as a
		// writer that never sized it would leave them.
		fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
		require.NoError(t, err)
		raw := `{"sessions":{},"model_settings":{}}` + string(bytes.Repeat([]byte{' '}, 6000))
		written, err := unix.Write(fds[1], []byte(raw))
		require.NoError(t, err)
		require.Equal(t, len(raw), written)
		require.NoError(t, unix.SetsockoptInt(fds[0], unix.SOL_SOCKET, unix.SO_RCVBUF, 2048))
		require.NoError(t, unix.Close(fds[1]))
		nameDescriptor(t, os.NewFile(uintptr(fds[0]), "handoff"))
		_, found, err := takeServerHandoff()
		require.ErrorContains(t, err, "writer had not finished it")
		assert.False(t, found)
	})
}
