// These tests start the test binary as a pinned candidate to exercise actual
// descriptor inheritance and process ownership without an extra build.
package suite

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/verify/candidate"
	"github.com/goadesign/highbay/verify/service"
)

const scenarioProbeMode = "HIGHBAY_SUITE_PROCESS_FIXTURE"

func TestMain(m *testing.M) {
	switch os.Getenv(scenarioProbeMode) {
	case "serve":
		if err := serveScenarioProbe(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	case "crash":
		fmt.Fprintln(os.Stderr, "test service exited during startup")
		os.Exit(7)
	default:
		os.Exit(m.Run())
	}
}

func TestStartCandidateProcessesIsolatesScenarios(t *testing.T) {
	binary, err := os.Executable()
	require.NoError(t, err)
	store := t.TempDir()
	t.Cleanup(func() { require.NoError(t, candidate.RemoveStore(store)) })
	artifact, err := candidate.Pin(store, binary)
	require.NoError(t, err)
	pinned := map[string]candidate.Artifact{"gateway": artifact, "worker": artifact}
	runDir := t.TempDir()
	released := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	type result struct {
		id  string
		sc  *CandidateProcesses
		err error
	}
	started := make(chan result, 2)
	for _, id := range []string{"first", "second"} {
		go func() {
			sc, err := StartCandidateProcesses(ctx, runDir, pinned, probeServices(id, "serve", released))
			started <- result{id, sc, err}
		}()
	}
	scenarios := make(map[string]*CandidateProcesses)
	for range 2 {
		item := <-started
		require.NoError(t, item.err)
		scenarios[item.id] = item.sc
		t.Cleanup(func() { assert.NoError(t, item.sc.Close()) })
	}
	first, second := scenarios["first"], scenarios["second"]
	assert.NotEqual(t, first.Address("gateway", HTTPListener), second.Address("gateway", HTTPListener))
	assert.NotEqual(t, first.Address("worker", GRPCListener), second.Address("worker", GRPCListener))
	assertScenarioPeer(t, first, "first")
	assertScenarioPeer(t, second, "second")

	require.NoError(t, first.Close())
	assert.FileExists(t, filepath.Join(released, "first-gateway"))
	assert.FileExists(t, filepath.Join(released, "first-worker"))
	_, err = StartCandidateProcesses(ctx, runDir, pinned, probeServices("failed", "crash", released))
	require.ErrorContains(t, err, `candidate service "worker" exited`)
	assert.ErrorContains(t, err, "test service exited during startup")
	assertScenarioPeer(t, second, "second")
	entries, err := os.ReadDir(runDir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "the failed and stopped scenarios each release their own state")
	cancel()
	require.NoError(t, second.Wait())
	assert.FileExists(t, filepath.Join(released, "second-gateway"))
	assert.FileExists(t, filepath.Join(released, "second-worker"))
	assertEmptyDir(t, runDir)
}

// probeServices passes the related service's address to the gateway after
// binding both children. Only the worker claims the gRPC listener.
func probeServices(id, workerMode, released string) []CandidateService {
	return []CandidateService{
		{
			Key: "gateway", Listeners: []ListenerKind{HTTPListener},
			Environment: func(address func(string, ListenerKind) string) []string {
				return []string{
					scenarioProbeMode + "=serve", "PROBE_SCENARIO=" + id,
					"PROBE_PEER=" + address("worker", GRPCListener),
					"PROBE_RELEASE=" + filepath.Join(released, id+"-gateway"),
				}
			},
		},
		{
			Key: "worker", Listeners: []ListenerKind{HTTPListener, GRPCListener},
			Environment: func(func(string, ListenerKind) string) []string {
				return []string{
					scenarioProbeMode + "=" + workerMode, "PROBE_SCENARIO=" + id,
					"PROBE_RELEASE=" + filepath.Join(released, id+"-worker"),
				}
			},
		},
	}
}

// assertScenarioPeer reads what the process received through its explicit
// environment, proving it connects only to its own instance of the worker.
func assertScenarioPeer(t *testing.T, process *CandidateProcesses, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	url := "http://" + process.Address("gateway", HTTPListener) + "/scenario"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	require.NoError(t, err)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	data, err := io.ReadAll(res.Body)
	require.NoError(t, errors.Join(err, res.Body.Close()))
	assert.Equal(t, id+" "+process.Address("worker", GRPCListener)+" "+id, string(data))
}

// serveScenarioProbe takes the inherited descriptors exactly as a generated
// candidate would. Its HTTP service reports the configured sibling address.
func serveScenarioProbe() (retErr error) {
	stopping, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	httpListener, err := service.Listen(os.Getenv(listenerEnv(HTTPListener)), "")
	if err != nil {
		return err
	}
	if inherited := os.Getenv(listenerEnv(GRPCListener)); inherited != "" {
		listener, err := service.Listen(inherited, "")
		if err != nil {
			return errors.Join(err, httpListener.Close())
		}
		defer func() { retErr = errors.Join(retErr, listener.Close()) }()
		go serveProbePeer(listener)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/livez", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/scenario", func(w http.ResponseWriter, r *http.Request) {
		peer := os.Getenv("PROBE_PEER")
		dialer := net.Dialer{Timeout: time.Second}
		conn, err := dialer.DialContext(r.Context(), "tcp", peer)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		data, err := io.ReadAll(conn)
		if err := errors.Join(err, conn.Close()); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if _, err := fmt.Fprint(w, os.Getenv("PROBE_SCENARIO")+" "+peer+" "+string(data)); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	})
	server := &http.Server{Handler: mux}
	served := make(chan error, 1)
	go func() { served <- server.Serve(httpListener) }()
	select {
	case err := <-served:
		return err
	case <-stopping.Done():
		closeErr := server.Close()
		serveErr := <-served
		if errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = nil
		}
		// The application must still have its state directory during release.
		if err := os.WriteFile("closing", []byte("closed"), 0o600); err != nil {
			return errors.Join(closeErr, serveErr, err)
		}
		return errors.Join(closeErr, serveErr, os.WriteFile(os.Getenv("PROBE_RELEASE"), nil, 0o600))
	}
}

// serveProbePeer identifies the runtime reached through the inherited TCP socket.
func serveProbePeer(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		_, writeErr := fmt.Fprint(conn, os.Getenv("PROBE_SCENARIO"))
		if err := errors.Join(writeErr, conn.Close()); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}
}
