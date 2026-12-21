// This file holds the server handoff on macOS in a socket pair whose buffers
// are sized to hold all of it, since macOS has no sealed memory file. It also
// reads the handoff v0.4.0 leaves in a pipe.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// holdHandoff writes raw into a new socket pair and returns its read end,
// close-on-exec, once the write end is closed and the read end holds every
// byte of raw within its receive buffer, the most the next server reads from
// it (readClosedStream). It never waits for a reader. A handoff larger than the
// system lets a socket buffer hold (kern.ipc.maxsockbuf) is refused, and a
// failure leaves nothing open.
func holdHandoff(raw []byte) (*os.File, error) {
	// macOS has no atomic close-on-exec socket pair; the fork lock keeps a
	// concurrent exec from inheriting either end in between.
	syscall.ForkLock.RLock()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(fds[0])
		unix.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, fmt.Errorf("open the server handoff socket: %w", err)
	}
	read, write := fds[0], fds[1]
	err = fillHandoffSocket(read, write, raw)
	if closeErr := unix.Close(write); err == nil && closeErr != nil {
		err = fmt.Errorf("close the server handoff socket: %w", closeErr)
	}
	if err == nil {
		err = checkHandoffBudget(read, len(raw))
	}
	if err != nil {
		return nil, errors.Join(err, unix.Close(read))
	}
	return os.NewFile(uintptr(read), "server handoff"), nil
}

// handoffContent returns what file holds: what a socket that
// holdHandoff filled and closed holds, or what a pipe that v0.4.0 wrote and
// closed holds (readClosedStream). Any other descriptor is refused before
// anything is read. The pipe is read for one release: delete it in the
// release after the one that holds handoffs in sockets.
func handoffContent(file *os.File) (io.Reader, error) {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return nil, fmt.Errorf("check the handoff descriptor: %w", err)
	}
	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFSOCK:
		budget, err := unix.GetsockoptInt(int(file.Fd()), unix.SOL_SOCKET, unix.SO_RCVBUF)
		if err != nil {
			return nil, fmt.Errorf("read the handoff socket's buffer size: %w", err)
		}
		return readClosedStream(file, budget)
	case unix.S_IFIFO:
		return readClosedStream(file, handoffPipeLimit)
	}
	return nil, errors.New("the descriptor holds no server handoff")
}

// fillHandoffSocket sizes the write end's send buffer and the read end's
// receive buffer to hold raw whole, when they hold less, then writes raw
// without waiting: a write that would wait means the buffers hold less, as
// when macOS caps a size above kern.ipc.maxsockbuf without an error.
func fillHandoffSocket(read, write int, raw []byte) error {
	for _, buffer := range []struct{ fd, option int }{{write, unix.SO_SNDBUF}, {read, unix.SO_RCVBUF}} {
		size, err := unix.GetsockoptInt(buffer.fd, unix.SOL_SOCKET, buffer.option)
		if err != nil {
			return fmt.Errorf("read the server handoff socket's buffer size: %w", err)
		}
		if size >= len(raw) {
			continue
		}
		if err := unix.SetsockoptInt(buffer.fd, unix.SOL_SOCKET, buffer.option, len(raw)); err != nil {
			return fmt.Errorf("the server handoff (%d bytes) is larger than this system lets a socket hold (kern.ipc.maxsockbuf): %w",
				len(raw), err)
		}
	}
	if err := unix.SetNonblock(write, true); err != nil {
		return fmt.Errorf("write the server handoff without waiting: %w", err)
	}
	for written := 0; written < len(raw); {
		n, err := unix.Write(write, raw[written:])
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return fmt.Errorf("the server handoff (%d bytes) does not fit in its socket, which this system limits to kern.ipc.maxsockbuf: %w",
				len(raw), err)
		}
		written += n
	}
	return nil
}

// checkHandoffBudget confirms that the read end's receive buffer, which
// bounds what the next server reads from it, admits all size bytes the write
// end put there.
func checkHandoffBudget(read, size int) error {
	budget, err := unix.GetsockoptInt(read, unix.SOL_SOCKET, unix.SO_RCVBUF)
	if err != nil {
		return fmt.Errorf("read the server handoff socket's buffer size: %w", err)
	}
	if budget < size {
		return fmt.Errorf("the next server would read at most %d of the server handoff's %d bytes", budget, size)
	}
	return nil
}
