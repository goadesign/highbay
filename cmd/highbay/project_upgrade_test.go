// These tests exercise the interactive upgrade through the CLI and its
// generated management client using isolated project and terminal fixtures.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	genprojectserver "github.com/goadesign/highbay/gen/http/project/server"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/project"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// canceledClose is the answer to a close question about one agent that the
// person did not answer with close.
const canceledClose = "This build wasn't started, and no terminal was closed. When it's waiting for you, run this same command again and type close"

// upgradeTestCore can observe a new terminal on a read after an agent ends.
type upgradeTestCore struct {
	*fakeHerdrDownClient
	beforeList func()
	beforeGet  func()
}

func (c upgradeTestCore) List(ctx context.Context, request hc.ListRequest) ([]hc.Terminal, error) {
	c.beforeList()
	return c.fakeHerdrDownClient.List(ctx, request)
}

func (c upgradeTestCore) Get(ctx context.Context, address string) (hc.Terminal, error) {
	c.beforeGet()
	return c.fakeHerdrDownClient.Get(ctx, address)
}

// TestInteractiveUpgradeSilentAgents drives consent and changed conditions
// through the ordinary launcher against a project server's management API.
// Both questions wait with the start lock free, and only the typed word
// close closes a terminal. An idle agent that reports its status keeps its
// terminal and its saved binding in every case: the launcher never reads,
// stops or removes it.
func TestInteractiveUpgradeSilentAgents(t *testing.T) {
	for _, test := range []struct {
		name             string
		answer           string
		tty              bool
		young            bool
		active           bool
		addTeamRoles     bool
		replaceBeforeEnd bool
		reportBeforeEnd  bool
		startDuringRetry bool
		serverChanges    bool
		nextRefusals     []string
		wantPrompt       bool
		wantKill         bool
		wantError        string
	}{
		{name: "close and a delayed terminal event", tty: true, answer: "close\n",
			nextRefusals: []string{"agent_state_unknown", "agent_state_unknown"},
			wantPrompt:   true, wantKill: true},
		{name: "Enter", tty: true, answer: "\n", wantPrompt: true, wantError: canceledClose},
		{name: "y does not close a terminal", tty: true, answer: "y\n", wantPrompt: true, wantError: canceledClose},
		{name: "EOF", tty: true, answer: "close", wantPrompt: true, wantError: canceledClose},
		{name: "piped stdin", answer: "yes\n", wantError: "This build wasn't started. The project is still running."},
		{name: "another agent is working", tty: true, active: true, wantError: "a managed agent is active"},
		{name: "agent is starting", tty: true, young: true, wantError: "could not confirm"},
		{name: "names three roles including a service-scoped Builder", tty: true, answer: "\n", addTeamRoles: true,
			wantPrompt: true, wantError: "This build wasn't started, and no terminal was closed. When they're waiting for you"},
		{name: "a different process has the same terminal address", tty: true, answer: "close\n",
			replaceBeforeEnd: true, wantPrompt: true, wantError: "An agent changed while you were deciding. Highbay closed no terminals. Run this same command again."},
		{name: "the server restarts while the person decides", tty: true, answer: "close\n",
			serverChanges: true, wantPrompt: true, wantError: errServerChanged.Error()},
		{name: "the agent reports after the list check", tty: true, answer: "close\n",
			reportBeforeEnd: true, wantPrompt: true, wantError: "The Architect (Cursor) changed after you confirmed. Highbay left it running. Run this same command again."},
		{name: "the second check finds work", tty: true, answer: "close\n",
			nextRefusals: []string{"verification"}, wantPrompt: true, wantError: "verification is running"},
		{name: "the retry finds work after closing the approved terminal", tty: true, answer: "close\n",
			nextRefusals: []string{"agent_state_unknown", "verification"},
			wantPrompt:   true, wantKill: true, wantError: "Closed the terminal of the Architect (Cursor) as you asked."},
		{name: "a role starts during retry", tty: true, answer: "close\n", startDuringRetry: true,
			nextRefusals: []string{"agent_state_unknown", "agent_state_unknown"},
			wantPrompt:   true, wantKill: true, wantError: "could not confirm"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			isolateProviderFamilies(t)
			var runtime projectRuntime
			// handoff holds the saved terminals of the Architect and the
			// Builder when the launcher starts the new server, before that
			// server checks them against its own view of Herdr Core.
			var handoff []string
			if test.wantError == "" {
				runtime = projectDispatchRuntime(t)
				start := runtime.startTerminal
				runtime.startTerminal = func(ctx context.Context, state *project.State) (string, error) {
					guide, builder := upgradeBindings(t, state)
					handoff = []string{guide, builder}
					return start(ctx, state)
				}
			} else {
				runtime = testProjectRuntimeAt(t.TempDir())
				runtime.preflight = func(bool) error { return nil }
			}
			state, err := runtime.admitAndDiscover(t.Context(), ".")
			require.NoError(t, err)
			lock, err := state.StartLock(t.Context())
			require.NoError(t, err)
			_, initErr := state.Initialize("uid:test")
			require.NoError(t, lock.Close())
			require.NoError(t, initErr)
			saveUpgradeBindings(t, state)
			runtime.consoleInput = func() (io.Reader, bool) {
				// The restart of a server without replace_build asks first.
				return &consoleLines{t: t, state: state, lines: []string{"yes\n", test.answer}, beforeLine: func(line int) {
					if line == 1 && test.serverChanges {
						require.NoError(t, state.SaveRunning(project.Running{PID: 99, ManagementCredential: strings.Repeat("a", 64)}))
					}
				}}, test.tty
			}
			causes := append([]string{"agent_state_unknown"}, test.nextRefusals...)
			var refusals []*genproject.UpgradeStopRefusal
			for _, cause := range causes {
				refusals = append(refusals, &genproject.UpgradeStopRefusal{Name: "upgrade_blocked", Cause: cause})
			}
			// Only the successful case may get past the last refused request.
			if test.wantError == "" {
				refusals = append(refusals, nil)
			}
			oldStopped, stopAttempts := serveUpgradeFixture(t, state, strings.Repeat("0", 64), strings.Repeat("a", 64), refusals...)

			created := time.Now().Add(-2 * time.Minute)
			if test.young {
				created = time.Now()
			}
			silent := hc.Terminal{
				Address: "t1", State: hc.StateLive, PID: 101, CreatedMS: uint64(created.UnixMilli()),
				Foreground: &hc.Foreground{Argv: []string{"cursor-agent"}},
				Labels: map[string]string{"highbay.managed": "true", "highbay.project": state.Record.ID,
					"highbay.role": "guide", "highbay.launch.client": "cursor", "chorus.handle": "guide-example"},
			}
			idle := hc.Terminal{
				Address: "t4", State: hc.StateLive, PID: 104, CreatedMS: uint64(created.UnixMilli()),
				Foreground: &hc.Foreground{Argv: []string{"codex"}}, Reported: true, Status: &hc.Status{State: "idle"},
				Labels: map[string]string{"highbay.managed": "true", "highbay.project": state.Record.ID,
					"highbay.role": "builder", "highbay.launch.client": "codex", "chorus.handle": "builder-idle"},
			}
			var events []string
			core := &fakeHerdrDownClient{events: &events, terminals: []hc.Terminal{silent, idle}}
			if test.active {
				active := silent
				active.Address, active.Reported, active.Status = "t2", true, &hc.Status{State: "working"}
				core.terminals = append(core.terminals, active)
			}
			if test.addTeamRoles {
				builder := silent
				builder.Address = "t2"
				builder.Labels = map[string]string{"highbay.managed": "true", "highbay.project": state.Record.ID,
					"highbay.role": "builder", "highbay.launch.client": "cursor", "chorus.handle": "builder-example"}
				tester := silent
				tester.Address = "t3"
				tester.Labels = map[string]string{"highbay.managed": "true", "highbay.project": state.Record.ID,
					"highbay.role": "test_writer", "highbay.launch.client": "cursor", "chorus.handle": "tester-example"}
				core.terminals = append(core.terminals, builder, tester)
			}
			runtime.stopHerdr = func(context.Context) (herdrDownClient, error) {
				return upgradeTestCore{
					fakeHerdrDownClient: core,
					beforeList: func() {
						if test.replaceBeforeEnd && slices.Contains(events, "hc.list:live") {
							core.terminals[0].PID++
						}
						if test.startDuringRetry && slices.Contains(events, "hc.rm:t1") &&
							!slices.ContainsFunc(core.terminals, func(terminal hc.Terminal) bool { return terminal.Address == "t3" }) {
							starting := silent
							starting.Address, starting.CreatedMS = "t3", uint64(time.Now().UnixMilli())
							core.terminals = append(core.terminals, starting)
						}
					},
					beforeGet: func() {
						if test.reportBeforeEnd {
							core.terminals[0].Reported = true
							core.terminals[0].Status = &hc.Status{State: "idle"}
						}
					},
				}, nil
			}

			var output bytes.Buffer
			err = runWithRuntime(nil, &output, runtime)
			assert.Equal(t, test.wantPrompt, strings.Contains(output.String(), " and restart Highbay, or press Enter to cancel: "))
			if test.wantPrompt {
				who := "The Architect runs in Cursor"
				if test.addTeamRoles {
					who = "The Architect, Builder (api), and Tester run in Cursor"
				}
				assert.Contains(t, output.String(), who+", which doesn't report")
			}
			assert.Equal(t, test.wantKill, slices.Contains(events, "hc.kill:t1"))
			assert.NotContains(t, events, "hc.kill:t3", "consent for t1 cannot end a replacement")
			if test.startDuringRetry {
				assert.Equal(t, int32(3), stopAttempts.Load(), "a new role stops retries after the first refused retry")
			}
			if test.tty {
				assert.Contains(t, events, "hc.list:live", "the launcher checks real local terminal state")
			}
			for _, call := range []string{"hc.get:t4", "hc.kill:t4", "hc.rm:t4"} {
				assert.NotContains(t, events, call, "an idle agent that reports keeps its terminal")
			}
			if test.wantError != "" {
				require.ErrorContains(t, err, test.wantError)
				// While the earlier server holds the project, it records each
				// end it observes; the launcher writes nothing.
				guide, builder := upgradeBindings(t, state)
				assert.Equal(t, []string{"t1", "t4"}, []string{guide, builder})
				whenStopped := false
				select {
				case <-oldStopped:
					whenStopped = true
				default:
				}
				assert.False(t, whenStopped, "the project server remains running")
				return
			}
			require.NoError(t, err)
			assert.Contains(t, output.String(),
				"Restarted Highbay with the current build. Closed the terminal of the Architect (Cursor) as you asked.\n")
			assert.Equal(t, []string{"", "t4"}, handoff,
				"the end the person agreed to is recorded once the earlier server stopped, and the idle agent keeps its terminal")
			select {
			case <-oldStopped:
			default:
				t.Error("the project server did not stop")
			}
		})
	}
}

// TestInteractiveUpgradeStartsNewBuild verifies ordered shutdown, model
// handoff, and a new browser link on the same project, with every agent
// terminal left running and never read.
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
	oldStopped, _ := serveUpgradeFixture(t, state, oldBuild, oldCredential, nil)

	terminals := []hc.Terminal{
		{Address: "t1", State: hc.StateLive, Foreground: &hc.Foreground{Argv: []string{"agent"}},
			Reported: true, Status: &hc.Status{State: "idle"},
			Labels: map[string]string{"highbay.managed": "true", "highbay.project": state.Record.ID, "highbay.role": "guide", "chorus.handle": "guide-example"}},
		{Address: "t2", State: hc.StateLive, Labels: map[string]string{"highbay.project": state.Record.ID}},
		{Address: "t3", State: hc.StateLive, Labels: map[string]string{"highbay.managed": "true", "highbay.project": "other"}},
	}
	runtime.stopHerdr = func(context.Context) (herdrDownClient, error) {
		t.Error("a restart that the earlier server accepted reads no agent terminal")
		return &fakeHerdrDownClient{events: new([]string), terminals: terminals}, nil
	}
	runtime.consoleInput = func() (io.Reader, bool) { return strings.NewReader("y\n"), true }

	var output bytes.Buffer
	require.NoError(t, runWithRuntime(nil, &output, runtime))
	assert.Contains(t, output.String(), "The running project server can't switch to this build while it runs. "+
		"Restarting it on this build signs out open Highbay pages and forgets a model chosen on the page and "+
		"model settings from other shells. Your saved project is kept, and Highbay closes no agent's terminal without asking. Restart now? [y/N] ")
	assert.Contains(t, output.String(), "Restarted Highbay with the current build.\n")
	assert.Contains(t, output.String(), "ANTHROPIC_API_KEY (from this shell)")
	assert.NotContains(t, output.String(), "test-model-setting")
	select {
	case <-oldStopped:
	default:
		t.Error("the earlier server did not stop")
	}
	running, err := state.ReadRunning()
	require.NoError(t, err)
	assert.NotEqual(t, oldCredential, running.ManagementCredential)
	identity, err := confirmProject(t.Context(), state, projectClient(state))
	require.NoError(t, err)
	require.NoError(t, confirmBuild(identity))
}

// TestInteractiveUpgradeRefusesWhenGuardedStopIsUnavailable keeps the server running if
// it cannot report whether it is safe to stop.
func TestInteractiveUpgradeRefusesWhenGuardedStopIsUnavailable(t *testing.T) {
	isolateServeWorkspace(t)
	state, err := fixtureProjectState("")
	require.NoError(t, err)
	serveFixtureIdentity(t, state, strings.Repeat("0", 64))
	runtime := testProjectRuntime()
	runtime.preflight = func(bool) error { return nil }
	runtime.consoleInput = func() (io.Reader, bool) { return strings.NewReader("y\n"), true }
	var output bytes.Buffer
	err = runWithRuntime(nil, &output, runtime)
	require.ErrorContains(t, err, "Once its work has finished, run highbay stop, then run this same command again")
	assert.Contains(t, output.String(), "Restart now? [y/N] ")
	assert.NotContains(t, output.String(), "Restarted")
	held, err := controlplane.CardStoreInUse(state.CardsDir())
	require.NoError(t, err)
	assert.True(t, held, "the server without the guarded stop endpoint still owns its project")
	// A caller asking for a link never switches builds, so it never asks.
	output.Reset()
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
	runtime.consoleInput = func() (io.Reader, bool) { return strings.NewReader("y\n"), true }

	var output bytes.Buffer
	err = runWithRuntime(nil, &output, runtime)
	require.ErrorContains(t, err, "verification is running")
	assert.NotContains(t, output.String(), "Restarted")
	held, err := controlplane.CardStoreInUse(state.CardsDir())
	require.NoError(t, err)
	assert.True(t, held)
}

// saveUpgradeBindings saves, as a running project server does, a managed
// Architect bound to terminal t1 and a managed Builder bound to terminal t4.
func saveUpgradeBindings(t *testing.T, state *project.State) {
	t.Helper()
	path := filepath.Join(state.Dir, "project.json")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	record := map[string]any{}
	require.NoError(t, json.Unmarshal(raw, &record))
	record["agents"] = map[string]any{
		"guide-example": map[string]any{"role": "guide", "folder": state.Record.Directory, "terminal": "t1"},
		"builder-idle":  map[string]any{"role": "builder", "folder": state.Record.Directory, "service_key": "api"},
	}
	encoded, err := json.Marshal(record)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, encoded, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(state.Dir, "managed-agent-sessions.json"),
		[]byte(`{"builder-idle":{"terminal":"t4"}}`), 0o600))
}

// upgradeBindings reads the saved terminals of the Architect and the Builder
// that saveUpgradeBindings saved; an empty address means the end was recorded.
func upgradeBindings(t *testing.T, state *project.State) (guide, builder string) {
	t.Helper()
	var record struct {
		Agents map[string]struct {
			Terminal string `json:"terminal"`
		} `json:"agents"`
	}
	raw, err := os.ReadFile(filepath.Join(state.Dir, "project.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &record))
	var sessions map[string]struct {
		Terminal string `json:"terminal"`
		Retired  bool   `json:"retired"`
	}
	raw, err = os.ReadFile(filepath.Join(state.Dir, "managed-agent-sessions.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &sessions))
	if session := sessions["builder-idle"]; !session.Retired {
		builder = session.Terminal
	}
	return record.Agents["guide-example"].Terminal, builder
}

// serveUpgradeFixture holds the old project's writer lock until its generated
// conditional stop call has named its build and received an acceptance. Its
// build has no replace_build route. It returns the shutdown signal and the
// number of conditional stop attempts.
func serveUpgradeFixture(
	t *testing.T, state *project.State, build, credential string, refusals ...*genproject.UpgradeStopRefusal,
) (<-chan struct{}, *atomic.Int32) {
	t.Helper()
	cp, err := openFixtureProjectCards(state)
	require.NoError(t, err)
	done := make(chan struct{})
	var attempts atomic.Int32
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
		case genprojectserver.ReplaceBuildProjectPath():
			http.NotFound(w, r)
		case genprojectserver.IdentityProjectPath():
			assert.NoError(t, json.NewEncoder(w).Encode(genprojectserver.NewIdentityResponseBody(&genproject.ProjectIdentity{
				ProjectID: state.Record.ID, Directory: state.Record.Directory, Owner: state.Record.Owner, Build: build, Version: "(devel)",
			})))
		case genprojectserver.StopForUpgradeProjectPath():
			var body genprojectserver.StopForUpgradeRequestBody
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			assert.Equal(t, &build, body.Build)
			at := int(attempts.Add(1)) - 1
			var refusal *genproject.UpgradeStopRefusal
			if len(refusals) > 0 {
				refusal = refusals[min(at, len(refusals)-1)]
			}
			if refusal != nil {
				w.WriteHeader(http.StatusConflict)
				assert.NoError(t, json.NewEncoder(w).Encode(genprojectserver.NewStopForUpgradeUpgradeBlockedResponseBody(refusal)))
				return
			}
			w.WriteHeader(http.StatusAccepted)
			go shutdown()
		case genprojectserver.StopProjectPath():
			w.WriteHeader(http.StatusAccepted)
			go shutdown()
		case genprojectserver.StatusProjectPath():
			assert.NoError(t, json.NewEncoder(w).Encode(genprojectserver.NewStatusResponseBody(&genproject.ProjectStatus{
				ProjectName: "fixture", Directory: state.Record.Directory, Team: state.Record.Team, Stage: "describe",
				Roles: []*genproject.RoleStatus{{
					Role: "builder", Handle: "builder-example", ServiceKey: new("api"),
					State: "unknown", Attention: "none", Assignment: "unknown",
				}},
			})))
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
	return done, &attempts
}
