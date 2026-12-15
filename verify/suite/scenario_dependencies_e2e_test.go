//go:build e2e && docker

// This test starts real Docker dependencies through the approved scenario setup.
package suite

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/verify/candidate"
)

// TestApprovedStartupKeepsRealDependenciesScoped proves that two adopted
// binaries receive different Redis containers and release them independently.
func TestApprovedStartupKeepsRealDependenciesScoped(t *testing.T) {
	ctx := t.Context()
	engine, err := candidate.NewContainerRunner().Open(ctx, t.TempDir())
	require.NoError(t, err)
	pin, module, setup := adoptedProbeFixture(t)
	setup.Dependencies = map[string]DependencyLaunch{"cache": {
		Image:   "redis:7.4-alpine@sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe",
		Port:    6379,
		DataDir: "/data",
	}}
	setup.Services["orders"].Env["ADOPTED_FIXTURE_BACKEND"] = LaunchValue{{Endpoint: &LaunchEndpoint{
		Dependency: "cache", Format: EndpointAddress,
	}}}
	require.NoError(t, setup.Validate())
	runDir := t.TempDir()
	owner := StartupOwner(runDir)
	startup := &startupSession{
		snapshot: LaunchSnapshot{Setup: setup, ModuleDir: module, Owner: owner},
		engine:   engine,
		values:   map[string]string{"LOCAL_FIXTURE_KEY": "fixture-key"},
	}
	ctx = context.WithValue(ctx, startupSessionKey{}, startup)
	first := startAdoptedProbe(t, ctx, runDir, pin)
	secondCtx, cancelSecond := context.WithCancel(ctx)
	defer cancelSecond()
	second := startAdoptedProbe(t, secondCtx, runDir, pin)
	assert.NotEqual(t, first.dependencyAddresses["cache"], second.dependencyAddresses["cache"])
	assertAdoptedState(t, first, http.MethodPut, "/state/first", http.StatusNoContent, "")
	assertAdoptedState(t, second, http.MethodGet, "/state", http.StatusNotFound, "")
	assertAdoptedState(t, second, http.MethodPut, "/state/second", http.StatusNoContent, "")
	assertAdoptedState(t, first, http.MethodGet, "/state", http.StatusOK, "first")
	require.NoError(t, first.Close())
	names, err := engine.ListDependencies(owner)
	require.NoError(t, err)
	assert.Len(t, names, 1)
	assertAdoptedState(t, second, http.MethodGet, "/state", http.StatusOK, "second")
	cancelSecond()
	require.NoError(t, second.Wait())
	names, err = engine.ListDependencies(owner)
	require.NoError(t, err)
	assert.Empty(t, names)
	assertEmptyDir(t, runDir)
}

// assertAdoptedState exercises Redis through the actual adopted service.
func assertAdoptedState(
	t *testing.T, process *CandidateProcesses, method, path string, status int, expected string,
) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, "http://"+process.Address("orders", HTTPListener)+path, nil)
	require.NoError(t, err)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	assert.Equal(t, status, res.StatusCode)
	assert.Equal(t, expected, string(body))
}
