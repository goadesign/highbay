// Package pulsedev starts the native Redis used by local Pulse scenarios.
// A run owns the process. Concurrent scenarios use distinct stream and pool
// names, so their consumers and jobs cannot meet in a shared Redis key.
package pulsedev

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
)

// Server is one temporary, loopback-only Redis process. Start creates it in
// an operation-owned directory, and the caller closes it when the run ends.
type Server struct {
	address  string        // loopback endpoint selected by the run
	password string        // unique authentication for this instance
	process  *os.Process   // process started by Start and reaped by wait
	done     chan struct{} // closed after the only waiter records the result
	waitErr  error         // readable after done closes
}

// startAttempts bounds the number of retries when a child exits before its
// readiness check, which can happen if another process takes the selected port.
const startAttempts = 3

// errExitedBeforeReady marks a child that ended before readiness succeeded.
var errExitedBeforeReady = errors.New("Pulse Redis exited before becoming ready")

// Start launches an explicitly resolved Redis or Valkey executable with
// persistence disabled. ctx bounds startup. The caller closes the returned
// server after its clients exit. Readiness verifies the unique password so a
// competing endpoint on the chosen port cannot satisfy the probe.
func Start(ctx context.Context, executable, dir string) (server *Server, retErr error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(executable) || !filepath.IsAbs(dir) {
		return nil, errors.New("Pulse Redis executable and run directory must be absolute")
	}
	log, err := os.OpenFile(filepath.Join(dir, "redis.log"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := log.Close(); err != nil {
			retErr = errors.Join(retErr, err)
			if server != nil {
				retErr = errors.Join(retErr, server.Close())
				server = nil
			}
		}
	}()
	for attempt := 0; attempt < startAttempts; attempt++ {
		if attempt > 0 {
			if err := log.Truncate(0); err != nil {
				return nil, err
			}
			if _, err := log.Seek(0, io.SeekStart); err != nil {
				return nil, err
			}
		}
		server, err := startOnLoopback(ctx, executable, dir, log)
		if err == nil {
			return server, nil
		}
		retErr = err
		if !errors.Is(err, errExitedBeforeReady) || ctx.Err() != nil {
			break
		}
	}
	if _, err := log.Seek(0, io.SeekStart); err != nil {
		return nil, errors.Join(retErr, err)
	}
	diagnostic, err := io.ReadAll(io.LimitReader(log, 4096))
	if len(diagnostic) > 0 {
		retErr = fmt.Errorf("%w\nRedis startup output: %s", retErr, strings.TrimSpace(string(diagnostic)))
	}
	return nil, errors.Join(retErr, err)
}

// ClientOptions describes the run-owned instance. Scenarios use DB 0 with
// names derived from their own stable scenario IDs.
func (s *Server) ClientOptions() redis.Options {
	return redis.Options{Addr: s.address, Password: s.password, Protocol: 2}
}

// Close stops and reaps the server. It is safe to call more than once.
func (s *Server) Close() error {
	if err := s.process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("stop Pulse Redis: %w", err)
	}
	<-s.done
	var exit *exec.ExitError
	if errors.As(s.waitErr, &exit) {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signal() == syscall.SIGKILL {
			return nil
		}
	}
	return s.waitErr
}

// startOnLoopback owns one port selection and readiness attempt. It stops
// and reaps its native process before returning a failed attempt.
func startOnLoopback(ctx context.Context, executable, dir string, log *os.File) (_ *Server, retErr error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("choose Pulse Redis address: %w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		return nil, err
	}
	password := rand.Text()
	config := fmt.Sprintf("bind 127.0.0.1\nport %d\nsave \"\"\nappendonly no\nrequirepass %s\n", port, password)
	cmd := exec.Command(executable, "-")
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir}
	cmd.Stdin = strings.NewReader(config)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start Pulse Redis: %w", err)
	}
	server := &Server{address: address, password: password, process: cmd.Process, done: make(chan struct{})}
	go server.wait(cmd)
	defer func() {
		if retErr != nil && !errors.Is(retErr, errExitedBeforeReady) {
			retErr = errors.Join(retErr, server.Close())
		}
	}()
	if err := server.awaitReady(ctx); err != nil {
		return nil, err
	}
	return server, nil
}

// wait is the only waiter on the native process.
func (s *Server) wait(cmd *exec.Cmd) {
	s.waitErr = cmd.Wait()
	close(s.done)
}

// awaitReady bounds one startup and aborts immediately if Redis exits.
func (s *Server) awaitReady(ctx context.Context) (retErr error) {
	ready, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	opts := s.ClientOptions()
	opts.DialTimeout = 100 * time.Millisecond
	opts.ReadTimeout = 100 * time.Millisecond
	opts.MaxRetries = -1
	client := redis.NewClient(&opts)
	defer func() { retErr = errors.Join(retErr, client.Close()) }()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := client.Ping(ready).Err(); err == nil {
			return nil
		}
		select {
		case <-s.done:
			return errors.Join(errExitedBeforeReady, s.waitErr, ready.Err())
		case <-ready.Done():
			return fmt.Errorf("wait for Pulse Redis readiness: %w", ready.Err())
		case <-tick.C:
		}
	}
}
