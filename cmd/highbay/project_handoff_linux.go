// This file holds the server handoff on Linux in a sealed memory file
// (memfd): anonymous memory with no size limit but the memory it takes, whose
// bytes cannot change once it is sealed. It also reads the handoff v0.4.0
// leaves in a pipe.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// handoffSeals are the seals a handoff memory file carries: its bytes and its
// size are fixed once written, and no seal can be added or removed after.
const handoffSeals = unix.F_SEAL_SEAL | unix.F_SEAL_SHRINK | unix.F_SEAL_GROW | unix.F_SEAL_WRITE

// holdHandoff writes raw into a new memory file, seals it and returns it,
// close-on-exec. It never waits for a reader. A failure, such as too little
// memory for raw, closes the file and leaves nothing open.
func holdHandoff(raw []byte) (*os.File, error) {
	fd, err := unix.MemfdCreate("highbay-server-handoff", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, fmt.Errorf("create memory for the server handoff: %w", err)
	}
	file := os.NewFile(uintptr(fd), "server handoff")
	if _, err := file.Write(raw); err != nil {
		return nil, errors.Join(fmt.Errorf("hold the server handoff (%d bytes) in memory: %w", len(raw), err), file.Close())
	}
	if _, err := unix.FcntlInt(file.Fd(), unix.F_ADD_SEALS, handoffSeals); err != nil {
		return nil, errors.Join(fmt.Errorf("seal the server handoff: %w", err), file.Close())
	}
	return file, nil
}

// handoffContent returns what file holds: every byte of a memory file
// holdHandoff sealed, read from its start, or what a pipe that v0.4.0 wrote
// and closed holds (readClosedStream). Any other descriptor is refused before
// anything is read. The pipe is read for one release: delete it in the
// release after the one that holds handoffs in memory.
func handoffContent(file *os.File) (io.Reader, error) {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return nil, fmt.Errorf("check the handoff descriptor: %w", err)
	}
	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		seals, err := unix.FcntlInt(file.Fd(), unix.F_GET_SEALS, 0)
		if err != nil || seals&handoffSeals != handoffSeals {
			return nil, errors.New("the descriptor is not a sealed server handoff")
		}
		return io.NewSectionReader(file, 0, stat.Size), nil
	case unix.S_IFIFO:
		return readClosedStream(file, handoffPipeLimit)
	}
	return nil, errors.New("the descriptor holds no server handoff")
}
