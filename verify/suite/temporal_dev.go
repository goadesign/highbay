// This file supervises the headless native Temporal server for a cluster run.
package suite

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/goadesign/highbay/verify/candidate"
)

// temporalDev owns the process and typed client for one run's Temporal server.
type temporalDev struct {
	address    string                 // loopback frontend endpoint
	namespaces client.NamespaceClient // shared by concurrent scenario setup calls
	process    *os.Process            // child in the outer evaluator's process group
	done       chan struct{}          // closes after the sole waiter sets exitErr
	exitErr    error                  // process result, available after done closes
}

const (
	// temporalStartupTimeout bounds readiness before the run reports a failure.
	temporalStartupTimeout = 30 * time.Second
	// temporalRegisterTimeout bounds one scenario's namespace registration.
	temporalRegisterTimeout = 5 * time.Second
)

// startTemporalDev starts the pinned headless server and transfers its process
// only after the SDK can describe the unique namespace provisioned at startup.
// ctx bounds readiness. The caller closes the child after its workers exit.
func startTemporalDev(ctx context.Context, binary, dir string) (_ *temporalDev, retErr error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	port, err := temporalPort()
	if err != nil {
		return nil, err
	}
	addr := net.JoinHostPort("127.0.0.1", port)
	name := "startup-" + strings.ToLower(rand.Text())
	logPath := filepath.Join(dir, "temporal.log")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create Temporal log: %w", err)
	}
	cmd := exec.Command(binary,
		"server", "start-dev", "--headless", "--ip", "127.0.0.1", "--port", port,
		"--namespace", name, "--log-level", "error",
	)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir}
	cmd.Stdout, cmd.Stderr = log, log
	startErr := cmd.Start()
	if startErr != nil {
		return nil, errors.Join(fmt.Errorf("start Temporal: %w", startErr), log.Close())
	}
	server := &temporalDev{address: addr, process: cmd.Process, done: make(chan struct{})}
	go server.wait(cmd)
	defer func() {
		if retErr == nil {
			return
		}
		retErr = errors.Join(retErr, server.close())
		excerpt, _, err := candidate.ExcerptFile(logPath, 4096)
		retErr = errors.Join(retErr, err)
		if excerpt != "" {
			retErr = fmt.Errorf("%w\nTemporal startup output: %s", retErr, excerpt)
		}
	}()
	if err := log.Close(); err != nil {
		return nil, err
	}
	server.namespaces, err = client.NewNamespaceClient(client.Options{HostPort: addr})
	if err != nil {
		return nil, fmt.Errorf("create Temporal namespace client: %w", err)
	}
	if err := server.awaitReady(ctx, name); err != nil {
		return nil, err
	}
	return server, nil
}

// temporalPort reserves a loopback port while selecting it. The CLI needs
// the listener released before starting, so awaitReady verifies the server's
// private startup namespace at the address.
func temporalPort() (string, error) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return "", fmt.Errorf("choose Temporal loopback port: %w", err)
	}
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	return port, listener.Close()
}

// wait is the only waiter on the native child.
func (s *temporalDev) wait(cmd *exec.Cmd) {
	s.exitErr = cmd.Wait()
	close(s.done)
}

// awaitReady accepts only the server that created the requested namespace.
func (s *temporalDev) awaitReady(ctx context.Context, name string) error {
	ready, cancel := context.WithTimeout(ctx, temporalStartupTimeout)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		probe, stop := context.WithTimeout(ready, 250*time.Millisecond)
		_, err := s.namespaces.Describe(probe, name)
		stop()
		if err == nil {
			return nil
		}
		select {
		case <-s.done:
			return errors.New("Temporal exited before becoming ready")
		case <-ready.Done():
			return fmt.Errorf("wait for Temporal readiness: %w", errors.Join(ready.Err(), err))
		case <-tick.C:
		}
	}
}

// register gives a scenario its own workflow and task queue namespace. The
// run discards every namespace when the ephemeral server stops.
func (s *temporalDev) register(ctx context.Context, name string) error {
	registration, cancel := context.WithTimeout(ctx, temporalRegisterTimeout)
	defer cancel()
	err := s.namespaces.Register(registration, &workflowservice.RegisterNamespaceRequest{
		Namespace: name, WorkflowExecutionRetentionPeriod: durationpb.New(24 * time.Hour),
	})
	if err != nil {
		return fmt.Errorf("register Temporal namespace %q: %w", name, err)
	}
	return nil
}

// close stops and reaps the native process, including on startup failure.
func (s *temporalDev) close() error {
	if s.namespaces != nil {
		s.namespaces.Close()
	}
	if err := s.process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("stop Temporal: %w", err)
	}
	<-s.done
	var exit *exec.ExitError
	if errors.As(s.exitErr, &exit) {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signal() == syscall.SIGKILL {
			return nil
		}
	}
	return s.exitErr
}
