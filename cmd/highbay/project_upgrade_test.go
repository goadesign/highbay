// These tests exercise the interactive upgrade through the CLI and its
// generated management client using isolated project and terminal fixtures.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	genprojectserver "github.com/goadesign/highbay/gen/http/project/server"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/project"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestInteractiveUpgradeStartsNewBuild verifies ordered shutdown, targeted
// terminal cleanup, model handoff, and a new browser link on the same project.
func TestInteractiveUpgradeStartsNewBuild(t *testing.T) {
	t.Chdir(t.TempDir())
	isolateProviderFamilies(t)
	t.Setenv("ANTHROPIC_API_KEY", "test-model-setting")
	runtime := projectDispatchRuntime(t)
	state, err := runtime.admitAndDiscover(t.Context(), ".")
	require.NoError(t, err)
	lock, err := state.StartLock(t.Context())
	require.NoError(t, err)
	_, initErr := state.Initialize("uid:test")
	require.NoError(t, lock.Close())
	require.NoError(t, initErr)
	oldBuild := strings.Repeat("0", 64)
	oldCredential := strings.Repeat("a", 64)
	oldStopped := serveUpgradeFixture(t, state, oldBuild, oldCredential, nil)

	terminals := []hc.Terminal{
		{Address: "t1", State: hc.StateLive, Foreground: &hc.Foreground{Argv: []string{"agent"}},
			Reported: true, Status: &hc.Status{State: "idle"},
			Labels: map[string]string{"highbay.managed": "true", "highbay.project": state.Record.ID, "highbay.role": "guide", "chorus.handle": "guide-example"}},
		{Address: "t2", State: hc.StateLive, Labels: map[string]string{"highbay.project": state.Record.ID}},
		{Address: "t3", State: hc.StateLive, Labels: map[string]string{"highbay.managed": "true", "highbay.project": "other"}},
	}
	var events []string
	core := &fakeHerdrDownClient{events: &events, terminals: terminals}
	runtime.stopHerdr = func(context.Context) (herdrDownClient, error) {
		select {
		case <-oldStopped:
		default:
			t.Error("terminal cleanup must follow ordered server shutdown")
		}
		return core, nil
	}

	var output bytes.Buffer
	require.NoError(t, runWithRuntime(nil, &output, runtime))
	assert.Contains(t, output.String(), "Restarted Highbay with the current build. Closed idle agent terminals (Architect).\n")
	assert.Contains(t, output.String(), "ANTHROPIC_API_KEY (from this shell)")
	assert.NotContains(t, output.String(), "test-model-setting")
	assert.Equal(t, []string{"hc.list:all", "hc.get:t1", "hc.kill:t1", "hc.rm:t1", "hc.close"}, events)
	running, err := state.ReadRunning()
	require.NoError(t, err)
	assert.NotEqual(t, oldCredential, running.ManagementCredential)
	identity, err := confirmProject(t.Context(), state, projectClient(state))
	require.NoError(t, err)
	require.NoError(t, confirmBuild(identity))
}

// TestInteractiveUpgradeLeavesLegacyServerRunning verifies that a legacy
// server's unconditional stop is never used as an upgrade fallback.
func TestInteractiveUpgradeLeavesLegacyServerRunning(t *testing.T) {
	isolateServeWorkspace(t)
	state, err := fixtureProjectState("")
	require.NoError(t, err)
	serveFixtureIdentity(t, state, strings.Repeat("0", 64))
	runtime := testProjectRuntime()
	runtime.preflight = func(bool) error { return nil }
	var output bytes.Buffer
	err = runWithRuntime(nil, &output, runtime)
	require.ErrorContains(t, err, "Once its work has finished, run highbay stop, then highbay")
	assert.Empty(t, output.String())
	held, err := controlplane.CardStoreInUse(state.CardsDir())
	require.NoError(t, err)
	assert.True(t, held, "the legacy server still owns its project")
	err = runWithRuntime([]string{"--print-link"}, &output, runtime)
	assert.ErrorIs(t, err, errOtherBuild)
	assert.Empty(t, output.String())
}

// TestInteractiveUpgradeNamesBusyWork proves the generated management
// refusal reaches the person while the old server keeps the writer lock.
func TestInteractiveUpgradeNamesBusyWork(t *testing.T) {
	isolateServeWorkspace(t)
	state, err := fixtureProjectState("")
	require.NoError(t, err)
	serveUpgradeFixture(t, state, strings.Repeat("0", 64), strings.Repeat("a", 64),
		&genproject.UpgradeStopRefusal{Name: "upgrade_blocked", Cause: "verification"})
	runtime := testProjectRuntime()
	runtime.preflight = func(bool) error { return nil }

	var output bytes.Buffer
	err = runWithRuntime(nil, &output, runtime)
	require.ErrorContains(t, err, "verification is running")
	assert.Empty(t, output.String())
	held, err := controlplane.CardStoreInUse(state.CardsDir())
	require.NoError(t, err)
	assert.True(t, held)
}

// TestUpgradeCleanupLeavesWokenAgentRunning proves a stale idle list entry
// cannot authorize killing a terminal that started working again.
func TestUpgradeCleanupLeavesWokenAgentRunning(t *testing.T) {
	listed := hc.Terminal{Address: "t1", State: hc.StateLive, Foreground: &hc.Foreground{Argv: []string{"agent"}},
		Reported: true, Status: &hc.Status{State: "idle"},
		Labels: map[string]string{"highbay.project": "project", "highbay.managed": "true"}}
	current := listed
	current.Status = &hc.Status{State: "working"}
	var events []string
	core := &fakeHerdrDownClient{events: &events, terminals: []hc.Terminal{current}}
	ended, err := removeIdleProjectAgent(t.Context(), core, listed)
	require.ErrorContains(t, err, "a managed agent is active")
	assert.False(t, ended)
	assert.Equal(t, []string{"hc.get:t1"}, events)
}

// serveUpgradeFixture holds the old project's writer lock until its generated
// conditional stop call has named its build and received an acceptance.
func serveUpgradeFixture(
	t *testing.T, state *project.State, build, credential string, refusal *genproject.UpgradeStopRefusal,
) <-chan struct{} {
	t.Helper()
	cp, err := openFixtureProjectCards(state)
	require.NoError(t, err)
	done := make(chan struct{})
	var closeOnce sync.Once
	var api *httptest.Server
	shutdown := func() {
		closeOnce.Do(func() {
			api.Close()
			assert.NoError(t, state.RemoveRunning())
			close(done)
			assert.NoError(t, cp.Close())
		})
	}
	api = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer "+credential, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case genprojectserver.IdentityProjectPath():
			assert.NoError(t, json.NewEncoder(w).Encode(genprojectserver.NewIdentityResponseBody(&genproject.ProjectIdentity{
				ProjectID: state.Record.ID, Directory: state.Record.Directory, Owner: state.Record.Owner, Build: &build,
			})))
		case genprojectserver.StopForUpgradeProjectPath():
			var body genprojectserver.StopForUpgradeRequestBody
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			assert.Equal(t, &build, body.Build)
			if refusal != nil {
				w.WriteHeader(http.StatusConflict)
				assert.NoError(t, json.NewEncoder(w).Encode(genprojectserver.NewStopForUpgradeUpgradeBlockedResponseBody(refusal)))
				return
			}
			w.WriteHeader(http.StatusAccepted)
			go shutdown()
		default:
			t.Errorf("unexpected request to old server %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	require.NoError(t, api.Listener.Close())
	api.Listener, err = net.Listen("tcp", state.Address())
	require.NoError(t, err)
	api.Start()
	t.Cleanup(shutdown)
	require.NoError(t, state.SaveRunning(project.Running{ManagementCredential: credential}))
	return done
}
