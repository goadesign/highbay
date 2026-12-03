// Package service supplies the listener contract between a generated service
// command and the evaluator that starts it.
package service

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"
)

// Listen takes ownership of an inherited listening descriptor. For a regular
// deployment without an inherited descriptor, it binds the configured address.
// The caller owns the returned listener. An invalid descriptor fails startup
// before another address can receive traffic intended for the inherited one.
func Listen(inherited, address string) (net.Listener, error) {
	if inherited == "" {
		if address == "" {
			return nil, errors.New("a listen address is required without an inherited socket")
		}
		return net.Listen("tcp", address)
	}
	fd, err := strconv.ParseUint(inherited, 10, strconv.IntSize)
	if err != nil || fd < 3 {
		return nil, fmt.Errorf("invalid inherited listener descriptor %q", inherited)
	}
	var state syscall.Stat_t
	if err := syscall.Fstat(int(fd), &state); err != nil {
		return nil, fmt.Errorf("inspect inherited listener descriptor %d: %w", fd, err)
	}
	if state.Mode&syscall.S_IFMT != syscall.S_IFSOCK {
		return nil, fmt.Errorf("inherited listener descriptor %d is not a socket", fd)
	}
	file := os.NewFile(uintptr(fd), "inherited-listener")
	listener, openErr := net.FileListener(file)
	if err := errors.Join(openErr, file.Close()); err != nil {
		if listener != nil {
			err = errors.Join(err, listener.Close())
		}
		return nil, fmt.Errorf("claim inherited listener: %w", err)
	}
	return listener, nil
}
