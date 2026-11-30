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
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/verify/candidate"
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
			sc, err := StartCandidateProcesses(ctx, runDir, pinned, probeServices(id, "serve"))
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
	_, err = StartCandidateProcesses(ctx, runDir, pinned, probeServices("failed", "crash"))
	require.ErrorContains(t, err, `candidate service "worker" exited`)
	assert.ErrorContains(t, err, "test service exited during startup")
	assertScenarioPeer(t, second, "second")
	entries, err := os.ReadDir(runDir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "the failed and stopped scenarios each release their own state")
	require.NoError(t, second.Close())
	assertEmptyDir(t, runDir)
}

// probeServices passes the related service's address to the gateway after
// binding both children. Only the worker claims the gRPC listener.
func probeServices(id, workerMode string) []CandidateService {
	return []CandidateService{
		{
			Key: "gateway", Listeners: []ListenerKind{HTTPListener},
			Environment: func(address func(string, ListenerKind) string) []string {
				return []string{scenarioProbeMode + "=serve", "PROBE_SCENARIO=" + id, "PROBE_PEER=" + address("worker", GRPCListener)}
			},
		},
		{
			Key: "worker", Listeners: []ListenerKind{HTTPListener, GRPCListener},
			Environment: func(func(string, ListenerKind) string) []string {
				return []string{scenarioProbeMode + "=" + workerMode, "PROBE_SCENARIO=" + id}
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
	httpListener, err := openProbeListener(HTTPListener)
	if err != nil {
		return err
	}
	if os.Getenv(listenerEnv(GRPCListener)) != "" {
		listener, err := openProbeListener(GRPCListener)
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
	return http.Serve(httpListener, mux)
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

// openProbeListener duplicates one inherited descriptor into a net.Listener
// and closes the original child descriptor.
func openProbeListener(kind ListenerKind) (net.Listener, error) {
	fd, err := strconv.ParseUint(os.Getenv(listenerEnv(kind)), 10, 32)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), string(kind))
	listener, err := net.FileListener(file)
	return listener, errors.Join(err, file.Close())
}
