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

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/verify/candidate"
	"github.com/goadesign/highbay/verify/service"
)

const scenarioProbeMode = "HIGHBAY_SUITE_PROCESS_FIXTURE"

func TestMain(m *testing.M) {
	if listen := os.Getenv("ADOPTED_FIXTURE_LISTEN"); listen != "" {
		if err := serveAdoptedProbe(listen); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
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

// TestApprovedStartupRunsAnAdoptedCommand exercises ordinary port binding,
// argument tokens and scenario-owned processes using the same pinned artifact.
func TestApprovedStartupRunsAnAdoptedCommand(t *testing.T) {
	pin, module, setup := adoptedProbeFixture(t)
	startup := &startupSession{
		snapshot: LaunchSnapshot{Setup: setup, ModuleDir: module},
		values:   map[string]string{"LOCAL_FIXTURE_KEY": "fixture-key"},
	}
	ctx := context.WithValue(t.Context(), startupSessionKey{}, startup)
	runDir := t.TempDir()
	first := startAdoptedProbe(t, ctx, runDir, pin)
	second := startAdoptedProbe(t, ctx, runDir, pin)
	assert.NotEqual(t, first.Address("orders", HTTPListener), second.Address("orders", HTTPListener))
	require.NoError(t, first.Close())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+second.Address("orders", HTTPListener)+"/status", nil)
	require.NoError(t, err)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	assert.NoError(t, res.Body.Close())
	assert.Equal(t, http.StatusOK, res.StatusCode)
	require.NoError(t, second.Close())
	assertEmptyDir(t, runDir)
}

// adoptedProbeFixture supplies the pinned program and its ordinary launch inputs.
func adoptedProbeFixture(t *testing.T) (candidate.Artifact, string, LaunchSetup) {
	t.Helper()
	binary, err := os.Executable()
	require.NoError(t, err)
	store := t.TempDir()
	t.Cleanup(func() { require.NoError(t, candidate.RemoveStore(store)) })
	pin, err := candidate.Pin(store, binary)
	require.NoError(t, err)
	module := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(module, "dev.conf"), []byte("ready"), 0o600))
	setup := LaunchSetup{Services: map[string]ServiceLaunch{
		"orders": {
			Args: []LaunchValue{{{ProjectFile: "dev.conf"}}},
			Env: map[string]LaunchValue{
				"ADOPTED_FIXTURE_LISTEN": {{Endpoint: &LaunchEndpoint{
					Service: "orders", Listener: HTTPListener, Format: EndpointAddress,
				}}},
				"ADOPTED_FIXTURE_KEY": {{DevelopmentEnv: "LOCAL_FIXTURE_KEY"}},
			},
			Listeners: []ListenerKind{HTTPListener},
			Readiness: LaunchReadiness{Listener: HTTPListener, Probe: ProbeHTTP, Path: "/status"},
		},
	}}
	require.NoError(t, setup.Validate())
	return pin, module, setup
}

// startAdoptedProbe starts the selected candidate the same way as a generated scenario.
func startAdoptedProbe(t *testing.T, ctx context.Context, runDir string, pin candidate.Artifact) *CandidateProcesses {
	t.Helper()
	service := []CandidateService{{
		Key: "orders", Listeners: []ListenerKind{HTTPListener},
		Environment: func(func(string, ListenerKind) string) []string { return nil },
	}}
	process, err := StartCandidateProcesses(ctx, runDir, map[string]candidate.Artifact{"orders": pin}, service)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, process.Close()) })
	return process
}

// serveAdoptedProbe uses an ordinary address and config argument, without
// depending on Highbay's listener or health convention.
func serveAdoptedProbe(addr string) (retErr error) {
	if len(os.Args) != 2 {
		return errors.New("the config argument was missing")
	}
	config, err := os.ReadFile(os.Args[1])
	if err != nil {
		return err
	}
	if string(config) != "ready" || os.Getenv("ADOPTED_FIXTURE_KEY") != "fixture-key" {
		return errors.New("the approved startup inputs did not reach the binary")
	}
	stopping, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	listener, err := net.Listen("tcp4", addr)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	if backend := os.Getenv("ADOPTED_FIXTURE_BACKEND"); backend != "" {
		db := redis.NewClient(&redis.Options{Addr: backend, Protocol: 2, MaxRetries: -1})
		defer func() { retErr = errors.Join(retErr, db.Close()) }()
		mux.HandleFunc("PUT /state/{value}", func(w http.ResponseWriter, r *http.Request) {
			if err := db.Set(r.Context(), "state", r.PathValue("value"), 0).Err(); err != nil {
				http.Error(w, "could not write state", http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
		mux.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) {
			value, err := db.Get(r.Context(), "state").Result()
			switch {
			case errors.Is(err, redis.Nil):
				w.WriteHeader(http.StatusNotFound)
			case err != nil:
				http.Error(w, "could not read state", http.StatusBadGateway)
			default:
				_, err := io.WriteString(w, value)
				if err != nil {
					return
				}
			}
		})
	}
	server := &http.Server{Handler: mux}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-stopping.Done():
		return server.Close()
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
