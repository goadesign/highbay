// These tests cover what the next server refuses, on Linux, before reading a
// memory file: one holdHandoff did not seal, and one whose size claims more
// than was written.
package main

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// ordinaryFileRefusal is how the next server refuses, on Linux, a descriptor
// of an ordinary file.
const ordinaryFileRefusal = "is not a sealed server handoff"

// TestServerHandoffMemoryFileRefusals checks that a memory file still open
// to writing is refused before it is read, and that a sealed one whose size
// is far larger than what it holds is refused at its first byte, without
// reading or allocating that size.
func TestServerHandoffMemoryFileRefusals(t *testing.T) {
	// memoryFile returns a memory file holding raw, sized to size and sealed
	// with seals.
	memoryFile := func(t *testing.T, raw string, size int64, seals int) *os.File {
		t.Helper()
		fd, err := unix.MemfdCreate("handoff", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
		require.NoError(t, err)
		file := os.NewFile(uintptr(fd), "handoff")
		_, err = file.WriteString(raw)
		require.NoError(t, err)
		require.NoError(t, file.Truncate(size))
		_, err = unix.FcntlInt(file.Fd(), unix.F_ADD_SEALS, seals)
		require.NoError(t, err)
		return file
	}
	handoff := `{"sessions":{},"model_settings":{}}`
	for _, test := range []struct {
		name string
		file func(*testing.T) *os.File
		want string
	}{
		{name: "a memory file that can still be written", file: func(t *testing.T) *os.File {
			return memoryFile(t, handoff, int64(len(handoff)), unix.F_SEAL_SHRINK|unix.F_SEAL_GROW)
		}, want: "is not a sealed server handoff"},
		{name: "a sealed memory file far larger than it holds", file: func(t *testing.T) *os.File {
			return memoryFile(t, "", 1<<40, handoffSeals)
		}, want: "is not valid"},
	} {
		t.Run(test.name, func(t *testing.T) {
			nameDescriptor(t, test.file(t))
			_, found, err := takeServerHandoff()
			require.ErrorContains(t, err, test.want)
			assert.False(t, found)
		})
	}
}
