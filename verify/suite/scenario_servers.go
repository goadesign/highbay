// This file owns the loopback servers that a generated scenario uses for
// typed external fakes and the model gateway.
package suite

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"google.golang.org/grpc"
)

// ScenarioServer serves one scenario's dependencies on a private loopback
// address. The generated scenario closes it after its candidate services stop.
type ScenarioServer struct {
	address   string        // assigned TCP address, without a URL scheme
	stop      func() error  // stops receiving calls and releases the listener
	done      chan struct{} // closes after the serve goroutine records its result
	serveErr  error         // available once done closes
	closeOnce sync.Once     // prevents two callers from stopping the same server
	closeErr  error         // shutdown and serving errors, available after closeOnce
}

// StartScenarioHTTP serves an evaluator-owned HTTP handler for one scenario.
// The caller owns the resulting server and closes it when the scenario ends.
func StartScenarioHTTP(handler http.Handler) (*ScenarioServer, error) {
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	return startScenarioServer(func(listener net.Listener) error {
		err := server.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			return errors.Join(err, server.Close())
		}
		return nil
	})
}

// StartScenarioGRPC serves the generated gRPC services registered on server.
// It takes ownership of the server after binding the scenario's listener.
func StartScenarioGRPC(server *grpc.Server) (*ScenarioServer, error) {
	return startScenarioServer(func(listener net.Listener) error {
		err := server.Serve(listener)
		if errors.Is(err, grpc.ErrServerStopped) {
			return nil
		}
		return err
	}, func() error {
		server.Stop()
		return nil
	})
}

// Address returns the loopback address passed to the candidate environment.
func (s *ScenarioServer) Address() string { return s.address }

// Close stops this server and waits for its serving loop to exit. Reports any
// unexpected serving failure and is safe to call more than once.
func (s *ScenarioServer) Close() error {
	s.closeOnce.Do(func() {
		s.closeErr = s.stop()
		<-s.done
		s.closeErr = errors.Join(s.closeErr, s.serveErr)
	})
	return s.closeErr
}

// startScenarioServer assigns a dedicated listener before returning so the
// candidate can connect as soon as its factory starts.
func startScenarioServer(serve func(net.Listener) error, stop func() error) (*ScenarioServer, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("bind scenario dependency: %w", err)
	}
	server := &ScenarioServer{address: listener.Addr().String(), stop: stop, done: make(chan struct{})}
	go server.serve(serve, listener)
	return server, nil
}

// serve preserves the result before releasing the scenario's shutdown wait.
func (s *ScenarioServer) serve(serve func(net.Listener) error, listener net.Listener) {
	s.serveErr = serve(listener)
	close(s.done)
}
