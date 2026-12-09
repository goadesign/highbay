// Tests for `highbay down` across running project servers, Highbay-managed
// local Herdr terminals, damaged sibling project records, signal cancellation,
// localhost dual-stack/IPv4-only probing, and shared Chorus and Herdr Core services.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/project"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type (
	// fakeHerdrDownClient records List, Kill, Remove, and Close operations in memory.
	fakeHerdrDownClient struct {
		// terminals holds the current simulated Herdr terminal table.
		terminals []hc.Terminal
		// events appends each observed Herdr operation in order.
		events *[]string
	}
)

// TestDownStopsProjectServersManagedTerminalsAndCompanionsInOrder proves that
// `highbay down` stops a running project server under its lock, ends and
// removes local Highbay-owned terminals (recording their `chorus.swarm` labels
// and removing finished orphaned terminals) while ignoring remote `devbox/t9`
// terminals, queries Chorus `GET /swarms`, stops Chorus and verifies real TCP
// closure via `probeChorusHealthz`, counts local live Herdr terminals right
// before `hc server stop`, and stops Herdr Core.
func TestDownStopsProjectServersManagedTerminalsAndCompanionsInOrder(t *testing.T) {
	isolateServeWorkspace(t)
	isolateProviderFamilies(t)
	state, err := fixtureProjectState("")
	require.NoError(t, err)
	t.Chdir(t.TempDir())

	rt := testProjectRuntime()
	rt.teamDependencies = func(ctx context.Context, _ []string) (project.TeamDependencies, error) {
		return fixtureTeam(ctx), nil
	}

	done := make(chan error, 1)
	go func() { done <- runWithRuntime([]string{"serve", "-state", state.Dir}, io.Discard, rt) }()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err = waitForRunning(ctx, state)
	require.NoError(t, err)

	inUse, err := controlplane.CardStoreInUse(state.CardsDir())
	require.NoError(t, err)
	require.True(t, inUse, "project server must be running before highbay down")

	// Serve Chorus's real GET /swarms endpoint returning both this project's
	// derived team and a finished orphaned Highbay-managed agent's swarm.
	var chorusRequests []string
	chorusSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		chorusRequests = append(chorusRequests, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"swarms": []string{state.TeamName(), "moved-aside-highbay-swarm"},
		}))
	}))
	defer chorusSrv.Close()

	var events []string
	herdrClient := &fakeHerdrDownClient{
		events: &events,
		terminals: []hc.Terminal{
			{
				Address: "t1",
				State:   hc.StateLive,
				Labels:  map[string]string{"highbay.project": state.Record.ID, "highbay.managed": "true"},
			},
			{
				Address: "t2",
				State:   hc.StateFinished,
				Labels: map[string]string{
					"highbay.project": "orphaned-moved-aside-project",
					"highbay.managed": "true",
					"chorus.swarm":    "moved-aside-highbay-swarm",
				},
			},
			{
				Address: "t3",
				State:   hc.StateFinished,
				Labels:  map[string]string{"highbay_project": state.Record.ID},
			},
			{
				Address: "t4",
				State:   hc.StateFinished,
				Labels:  map[string]string{"highbay_project": "orphaned-moved-aside-project"},
			},
			{
				Address: "devbox/t9",
				State:   hc.StateLive,
				Labels:  map[string]string{"highbay.project": state.Record.ID, "highbay.managed": "true"},
			},
		},
	}

	deps := downDependencies{
		findCompanion: func(name string) (string, bool, error) {
			return "/fake/bin/" + name, true, nil
		},
		dialHerdr: func(context.Context, string, []string) (herdrDownClient, error) {
			events = append(events, "hc.dial")
			return herdrClient, nil
		},
		probeChorusStatus: func(_ context.Context, env []string, _ string) ([]byte, string, error) {
			events = append(events, "chorus.status")
			for _, kv := range env {
				assert.False(t, strings.HasPrefix(kv, "ANTHROPIC_"), "Chorus status must strip provider env")
			}
			return []byte(`{"base_url":"` + chorusSrv.URL + `"}`), "launcher debug line on stderr", nil
		},
		probeChorusEndpoint: probeChorusHealthz,
		stopCompanion: func(_ context.Context, program string, env []string, out io.Writer, args ...string) error {
			cmd := filepath.Base(program) + " " + strings.Join(args, " ")
			events = append(events, "stop:"+cmd)
			if filepath.Base(program) == "chorus" {
				for _, kv := range env {
					assert.False(t, strings.HasPrefix(kv, "ANTHROPIC_"), "chorus down must strip provider env")
				}
				chorusSrv.Close()
			}
			_, writeErr := fmt.Fprintf(out, "%s stopped\n", filepath.Base(program))
			return writeErr
		},
		activeExternalSwarms: listActiveExternalChorusSwarms,
	}

	t.Setenv("ANTHROPIC_API_KEY", "secret-sentinel")
	var out bytes.Buffer
	require.NoError(t, rt.downWith(t.Context(), false, &out, deps))

	select {
	case serveErr := <-done:
		require.NoError(t, serveErr)
	case <-ctx.Done():
		t.Fatal("serve did not exit after highbay down")
	}

	heldAfter, err := controlplane.CardStoreInUse(state.CardsDir())
	require.NoError(t, err)
	assert.False(t, heldAfter, "project server store lock must be released by highbay down")

	assert.Equal(t, []string{"GET /swarms"}, chorusRequests, "Chorus check must call only GET /swarms without opening swarm views")
	assert.Equal(t, []hc.Terminal{{
		Address: "devbox/t9",
		State:   hc.StateLive,
		Labels:  map[string]string{"highbay.project": state.Record.ID, "highbay.managed": "true"},
	}}, herdrClient.terminals, "remote machine terminals must remain untouched")
	assert.Contains(t, out.String(), "Stopped Highbay project server for "+state.Record.Directory+".")
	assert.Contains(t, out.String(), "Highbay is down.")
	assert.Equal(t, []string{
		"hc.dial",
		"hc.list:all",
		"hc.kill:t1",
		"hc.rm:t1",
		"hc.rm:t3",
		"hc.rm:t2",
		"hc.rm:t4",
		"chorus.status",
		"stop:chorus down",
		"hc.list:live",
		"hc.close",
		"stop:hc server stop",
	}, events)
}

// TestDownPreservesSharedChorusAndHerdrUntilForced verifies that external
// Chorus swarms, local unmanaged terminals (including ones opened while Chorus
// is being checked), and live server or agent terminals from another operator
// root keep Herdr Core and Chorus running unless `-force` is passed, while
// remote `devbox/t9` terminals never keep local Herdr Core running.
func TestDownPreservesSharedChorusAndHerdrUntilForced(t *testing.T) {
	for _, tc := range []struct {
		name              string
		force             bool
		externalSwarms    []string
		terminals         []hc.Terminal
		spawnDuringChorus []hc.Terminal
		wantStopped       []string
		wantOutput        []string
		forbidOutput      []string
	}{
		{
			name:           "leaves shared daemons running for external swarms and other-root live projects",
			force:          false,
			externalSwarms: []string{"other-home-swarm"},
			terminals: []hc.Terminal{
				{Address: "t7", State: hc.StateLive, Labels: map[string]string{"highbay.project": "p1"}},
				{Address: "t8", State: hc.StateLive, Labels: map[string]string{"highbay_project": "other-home-project"}},
				{
					Address: "t8-builder",
					State:   hc.StateLive,
					Labels: map[string]string{
						"highbay.project": "other-home-project",
						"highbay.managed": "true",
						"chorus.swarm":    "other-home-swarm",
					},
				},
				{Address: "devbox/t9", State: hc.StateLive},
			},
			wantStopped: nil,
			wantOutput: []string{
				"Left Chorus running for active non-Highbay swarm(s): other-home-swarm (pass -force to stop Chorus too).",
				"Left Herdr Core running for 3 active terminal(s) Highbay does not manage (pass -force to stop Herdr Core too).",
			},
			forbidOutput: []string{"Highbay is down."},
		},
		{
			name:           "observes local terminal started during Chorus step before deciding hc server stop",
			force:          false,
			externalSwarms: nil,
			spawnDuringChorus: []hc.Terminal{
				{Address: "t-late", State: hc.StateLive},
			},
			wantStopped: []string{"chorus down"},
			wantOutput: []string{
				"Left Herdr Core running for 1 active terminal(s) Highbay does not manage (pass -force to stop Herdr Core too).",
			},
			forbidOutput: []string{"Highbay is down."},
		},
		{
			name:           "remote terminals alone do not keep local Herdr Core running",
			force:          false,
			externalSwarms: nil,
			terminals: []hc.Terminal{
				{Address: "devbox/t9", State: hc.StateLive},
			},
			wantStopped: []string{"chorus down", "hc server stop"},
			wantOutput:  []string{"Highbay is down."},
		},
		{
			name:           "force stops shared daemons even with active unmanaged work",
			force:          true,
			externalSwarms: []string{"other-repo"},
			terminals: []hc.Terminal{
				{Address: "t7", State: hc.StateLive, Labels: map[string]string{"highbay.project": "p1"}},
			},
			wantStopped: []string{"chorus down", "hc server stop"},
			wantOutput:  []string{"Highbay is down."},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := testProjectRuntimeAt(physicalDownTestDir(t))
			var events, stopped []string
			client := &fakeHerdrDownClient{
				events:    &events,
				terminals: slices.Clone(tc.terminals),
			}
			deps := downDependencies{
				findCompanion: func(name string) (string, bool, error) { return "/fake/bin/" + name, true, nil },
				dialHerdr: func(context.Context, string, []string) (herdrDownClient, error) {
					return client, nil
				},
				probeChorusStatus: func(context.Context, []string, string) ([]byte, string, error) {
					client.terminals = append(client.terminals, tc.spawnDuringChorus...)
					return []byte(`{"base_url":"http://127.0.0.1:9440"}`), "", nil
				},
				probeChorusEndpoint: alwaysAbsentChorusEndpoint,
				stopCompanion: func(_ context.Context, program string, _ []string, _ io.Writer, args ...string) error {
					stopped = append(stopped, filepath.Base(program)+" "+strings.Join(args, " "))
					return nil
				},
				activeExternalSwarms: func(_ context.Context, _ string, highbayTeams map[string]bool) ([]string, error) {
					var remaining []string
					for _, s := range tc.externalSwarms {
						if !highbayTeams[s] {
							remaining = append(remaining, s)
						}
					}
					return remaining, nil
				},
			}
			var out bytes.Buffer
			require.NoError(t, rt.downWith(t.Context(), tc.force, &out, deps))
			assert.Equal(t, tc.wantStopped, stopped)
			wantRemaining := append(slices.Clone(tc.terminals), tc.spawnDuringChorus...)
			assert.Equal(t, wantRemaining, client.terminals, "unmanaged, other-root live, and remote terminals must not be removed")
			for _, line := range tc.wantOutput {
				assert.Contains(t, out.String(), line)
			}
			for _, line := range tc.forbidOutput {
				assert.NotContains(t, out.String(), line)
			}
		})
	}
}

// TestDownFailsLoudlyOnCompanionProbeErrorsAndCancellation verifies that
// permission errors, HTTP 503 unhealthy Chorus listeners, post-down lingering
// Chorus listeners, unresolved corrupt-flag exits (even under `-force`), and
// signal cancellations never falsely claim "Highbay is down.".
func TestDownFailsLoudlyOnCompanionProbeErrorsAndCancellation(t *testing.T) {
	exitOne := syntheticExitError(t)
	absentPort := closedLoopbackPort(t)

	for _, tc := range []struct {
		name               string
		force              bool
		herdrErr           error
		chorusErr          error
		chorusStderr       string
		spawn503Server     bool
		stopCloses503      bool
		realChorusProbe    bool
		cancelDuringSwarms bool
		wantErr            string
		wantStopped        []string
	}{
		{
			name:        "Herdr Core permission error fails loudly while still stopping idle Chorus",
			force:       false,
			herdrErr:    fmt.Errorf("hc connect: %w", os.ErrPermission),
			wantErr:     "connect to Herdr Core",
			wantStopped: []string{"chorus down"},
		},
		{
			name:        "Chorus permission error fails loudly while still stopping idle Herdr Core",
			force:       false,
			chorusErr:   fmt.Errorf("fork/exec chorus: %w", os.ErrPermission),
			wantErr:     "check Chorus status",
			wantStopped: []string{"hc server stop"},
		},
		{
			name:        "Chorus permission error still fails under force without claiming down",
			force:       true,
			chorusErr:   fmt.Errorf("fork/exec chorus: %w", os.ErrPermission),
			wantErr:     "check Chorus status",
			wantStopped: []string{"hc server stop"},
		},
		{
			name:            "Chorus HTTP 503 unhealthy listener fails loudly without force",
			force:           false,
			chorusErr:       exitOne,
			spawn503Server:  true,
			realChorusProbe: true,
			wantErr:         "answered HTTP 503 on /healthz",
			wantStopped:     []string{"hc server stop"},
		},
		{
			name:            "Chorus HTTP 503 listener still answering after chorus down fails under force",
			force:           true,
			chorusErr:       exitOne,
			spawn503Server:  true,
			stopCloses503:   false,
			realChorusProbe: true,
			wantErr:         "still answered HTTP 503 after chorus down",
			wantStopped:     []string{"chorus down", "hc server stop"},
		},
		{
			name:            "Chorus HTTP 503 listener stopped by chorus down succeeds under force",
			force:           true,
			chorusErr:       exitOne,
			spawn503Server:  true,
			stopCloses503:   true,
			realChorusProbe: true,
			wantErr:         "",
			wantStopped:     []string{"chorus down", "hc server stop"},
		},
		{
			name:         "Chorus non-not-running exit fails without force",
			force:        false,
			chorusErr:    exitOne,
			chorusStderr: "chorus: read saved server flags: unexpected EOF (run 'chorus down' to clear them)",
			wantErr:      "unexpected EOF",
			wantStopped:  []string{"hc server stop"},
		},
		{
			name:         "Chorus unresolved exit attempts chorus down under force and preserves status error",
			force:        true,
			chorusErr:    exitOne,
			chorusStderr: "chorus: read saved server flags: unexpected EOF (run 'chorus down' to clear them)",
			wantErr:      "unexpected EOF",
			wantStopped:  []string{"chorus down", "hc server stop"},
		},
		{
			name:            "Chorus confirmed absent localhost listener succeeds without calling chorus down",
			force:           false,
			chorusErr:       exitOne,
			chorusStderr:    fmt.Sprintf("chorus: chorus is not running at http://localhost:%d", absentPort),
			realChorusProbe: true,
			wantErr:         "",
			wantStopped:     []string{"hc server stop"},
		},
		{
			name:               "cancellation during activeExternalSwarms aborts before stopping either companion",
			force:              false,
			cancelDuringSwarms: true,
			wantErr:            context.Canceled.Error(),
			wantStopped:        nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := testProjectRuntimeAt(physicalDownTestDir(t))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			var server503 *httptest.Server
			stderr := tc.chorusStderr
			if tc.spawn503Server {
				server503 = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusServiceUnavailable)
				}))
				defer server503.Close()
				stderr = "chorus: chorus is not running at " + server503.URL
			}

			var events, stopped []string
			deps := downDependencies{
				findCompanion: func(name string) (string, bool, error) { return "/fake/bin/" + name, true, nil },
				dialHerdr: func(context.Context, string, []string) (herdrDownClient, error) {
					if tc.herdrErr != nil {
						return nil, tc.herdrErr
					}
					return &fakeHerdrDownClient{events: &events}, nil
				},
				probeChorusStatus: func(context.Context, []string, string) ([]byte, string, error) {
					if tc.chorusErr != nil {
						return nil, stderr, tc.chorusErr
					}
					return []byte(`{"base_url":"http://127.0.0.1:9440"}`), "", nil
				},
				probeChorusEndpoint: func(epCtx context.Context, host string) (int, bool, error) {
					if !tc.realChorusProbe {
						return 0, true, nil
					}
					return probeChorusHealthz(epCtx, host)
				},
				stopCompanion: func(stopCtx context.Context, program string, _ []string, _ io.Writer, args ...string) error {
					if err := stopCtx.Err(); err != nil {
						return err
					}
					stopped = append(stopped, filepath.Base(program)+" "+strings.Join(args, " "))
					if filepath.Base(program) == "chorus" && tc.stopCloses503 && server503 != nil {
						server503.Close()
					}
					return nil
				},
				activeExternalSwarms: func(context.Context, string, map[string]bool) ([]string, error) {
					if tc.cancelDuringSwarms {
						cancel()
					}
					return nil, nil
				},
			}

			var out bytes.Buffer
			err := rt.downWith(ctx, tc.force, &out, deps)
			assert.Equal(t, tc.wantStopped, stopped)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				assert.NotContains(t, out.String(), "Highbay is down.")
			} else {
				require.NoError(t, err)
				assert.Contains(t, out.String(), "Highbay is down.")
			}
		})
	}
}

// TestProbeLocalhostChorusHealthzAndRunCompanionCancellation verifies localhost
// dual-stack / IPv6-disabled probing and `runCompanion` parent cancellation and
// discarded-stderr preservation.
func TestProbeLocalhostChorusHealthzAndRunCompanionCancellation(t *testing.T) {
	t.Run("disabled IPv6 stack alongside ECONNREFUSED on IPv4 counts as absent", func(t *testing.T) {
		code, absent, err := probeLocalhostChorusHealthz(
			t.Context(),
			"9440",
			"localhost:9440",
			func(_ context.Context, target, _ string) (int, bool, error) {
				if target == "127.0.0.1:9440" {
					return 0, true, nil
				}
				return 0, false, syscall.EADDRNOTAVAIL
			},
		)
		require.NoError(t, err)
		assert.Zero(t, code)
		assert.True(t, absent)
	})

	t.Run("active IPv6 listener is detected even when IPv4 is refused", func(t *testing.T) {
		code, absent, err := probeLocalhostChorusHealthz(
			t.Context(),
			"9440",
			"localhost:9440",
			func(_ context.Context, target, _ string) (int, bool, error) {
				if target == "127.0.0.1:9440" {
					return 0, true, nil
				}
				return http.StatusServiceUnavailable, false, nil
			},
		)
		require.NoError(t, err)
		assert.Equal(t, http.StatusServiceUnavailable, code)
		assert.False(t, absent)
	})

	t.Run("runCompanion honors canceled parent without starting child and preserves discarded stderr", func(t *testing.T) {
		dir := physicalDownTestDir(t)
		marker := filepath.Join(dir, "ran")
		script := filepath.Join(dir, "companion.sh")
		require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\necho boom >&2\ntouch "+strconv.Quote(marker)+"\nexit 1\n"), 0o700))

		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		err := runCompanion(canceled, script, os.Environ(), io.Discard, "down")
		require.ErrorIs(t, err, context.Canceled)
		_, statErr := os.Stat(marker)
		assert.ErrorIs(t, statErr, os.ErrNotExist, "canceled runCompanion must not start child")

		err = runCompanion(t.Context(), script, os.Environ(), io.Discard, "down")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "boom")
	})
}

// TestDownContinuesAcrossProjectsAndWithholdsSharedStopOnDamagedProject proves
// that when one running project's record becomes unreadable, `highbay down`
// still stops healthy sibling projects and their terminals, reports the
// damaged project, withholds stopping shared Chorus and Herdr Core underneath
// the still-live server, and never prints "Highbay is down.".
func TestDownContinuesAcrossProjectsAndWithholdsSharedStopOnDamagedProject(t *testing.T) {
	isolateServeWorkspace(t)
	isolateProviderFamilies(t)

	configDir := physicalDownTestDir(t)
	rt := testProjectRuntimeAt(configDir)
	rt.teamDependencies = func(ctx context.Context, _ []string) (project.TeamDependencies, error) {
		return fixtureTeam(ctx), nil
	}

	startIsolatedServer := func(name string) (*project.State, chan error) {
		projectDir := filepath.Join(physicalDownTestDir(t), name)
		require.NoError(t, os.MkdirAll(projectDir, 0o700))
		root, err := rt.operatorRoot(projectDir)
		require.NoError(t, err)
		st, err := project.Discover(root, projectDir)
		require.NoError(t, err)
		lock, err := st.StartLock(t.Context())
		require.NoError(t, err)
		_, err = st.Initialize("uid:test")
		require.NoError(t, err)
		require.NoError(t, lock.Close())

		done := make(chan error, 1)
		go func() { done <- runWithRuntime([]string{"serve", "-state", st.Dir}, io.Discard, rt) }()
		waitCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		_, err = waitForRunning(waitCtx, st)
		require.NoError(t, err)
		return st, done
	}

	stateA, doneA := startIsolatedServer("alpha")
	stateB, doneB := startIsolatedServer("beta")
	t.Cleanup(func() {
		assert.NoError(t, os.Chmod(filepath.Join(stateA.Dir, "project.json"), 0o600))
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, errA := rt.stopState(stopCtx, stateA)
		assert.NoError(t, errA)
		_, errB := rt.stopState(stopCtx, stateB)
		assert.NoError(t, errB)
	})

	// Also place an uninitialized start-lock-only folder beside them; it must be ignored cleanly.
	uninitDir := filepath.Join(filepath.Dir(stateA.Dir), "project-0000000000000000000000000000000000000000000000000000000000000000")
	require.NoError(t, os.MkdirAll(uninitDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(uninitDir, "start.lock"), nil, 0o600))

	// Make alpha's project.json unreadable while its server still holds cards/lock.
	recordPathA := filepath.Join(stateA.Dir, "project.json")
	require.NoError(t, os.Chmod(recordPathA, 0o000))

	var events, stoppedCompanions []string
	herdrClient := &fakeHerdrDownClient{
		events: &events,
		terminals: []hc.Terminal{
			{
				Address: "t-alpha",
				State:   hc.StateLive,
				Labels:  map[string]string{"highbay.project": stateA.Record.ID, "highbay.managed": "true"},
			},
			{
				Address: "t-beta",
				State:   hc.StateLive,
				Labels:  map[string]string{"highbay.project": stateB.Record.ID, "highbay.managed": "true"},
			},
		},
	}
	deps := downDependencies{
		findCompanion: func(name string) (string, bool, error) { return "/fake/bin/" + name, true, nil },
		dialHerdr: func(context.Context, string, []string) (herdrDownClient, error) {
			return herdrClient, nil
		},
		probeChorusStatus: func(context.Context, []string, string) ([]byte, string, error) {
			return []byte(`{"base_url":"http://127.0.0.1:9440"}`), "", nil
		},
		probeChorusEndpoint: alwaysAbsentChorusEndpoint,
		stopCompanion: func(_ context.Context, program string, _ []string, _ io.Writer, args ...string) error {
			stoppedCompanions = append(stoppedCompanions, filepath.Base(program)+" "+strings.Join(args, " "))
			return nil
		},
		activeExternalSwarms: func(context.Context, string, map[string]bool) ([]string, error) {
			return nil, nil
		},
	}

	var out bytes.Buffer
	err := rt.downWith(t.Context(), false, &out, deps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), recordPathA)
	assert.NotContains(t, out.String(), "Highbay is down.")

	// Healthy beta stopped cleanly and its managed terminal was removed.
	select {
	case serveErr := <-doneB:
		require.NoError(t, serveErr)
	case <-time.After(5 * time.Second):
		t.Fatal("healthy sibling server beta did not exit")
	}
	assert.Contains(t, out.String(), "Stopped Highbay project server for "+stateB.Record.Directory+".")
	heldB, err := controlplane.CardStoreInUse(stateB.CardsDir())
	require.NoError(t, err)
	assert.False(t, heldB)

	// Unreadable alpha's server and managed terminal stay untouched, and shared companions were NOT stopped.
	heldA, err := controlplane.CardStoreInUse(stateA.CardsDir())
	require.NoError(t, err)
	assert.True(t, heldA, "alpha server is still alive until its record is repaired")
	assert.Equal(t, []hc.Terminal{{
		Address: "t-alpha",
		State:   hc.StateLive,
		Labels:  map[string]string{"highbay.project": stateA.Record.ID, "highbay.managed": "true"},
	}}, herdrClient.terminals, "unstopped project's managed terminals must not be killed")
	assert.Empty(t, stoppedCompanions, "shared Chorus and Herdr Core must not be stopped while a project remains unstopped")

	// Repairing alpha's record lets stopState shut it down cleanly.
	require.NoError(t, os.Chmod(recordPathA, 0o600))
	stopCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stoppedA, err := rt.stopState(stopCtx, stateA)
	require.NoError(t, err)
	assert.True(t, stoppedA)
	require.NoError(t, <-doneA)
}

// TestDownPreservesAProjectThatRestartsBeforeTerminalCleanup starts a second
// server after down has checked the project, before down looks at Herdr.
func TestDownPreservesAProjectThatRestartsBeforeTerminalCleanup(t *testing.T) {
	isolateServeWorkspace(t)
	isolateProviderFamilies(t)
	state, err := fixtureProjectState("")
	require.NoError(t, err)
	rt := testProjectRuntime()
	bindFixtureTeamEffects(&rt)
	done := make(chan error, 1)
	started := false
	t.Cleanup(func() {
		if !started {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		assert.NoError(t, projectClient(state).Stop(ctx))
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-ctx.Done():
			t.Error("the restarted project did not stop")
		}
	})

	var events []string
	agent := hc.Terminal{
		Address: "t1", State: hc.StateLive,
		Labels: map[string]string{"highbay.project": state.Record.ID, "highbay.managed": "true"},
	}
	core := &fakeHerdrDownClient{events: &events, terminals: []hc.Terminal{agent}}
	deps := downDependencies{
		findCompanion: func(name string) (string, bool, error) { return name, true, nil },
		dialHerdr: func(ctx context.Context, _ string, _ []string) (herdrDownClient, error) {
			started = true
			go func() { done <- rt.serve(state.Dir) }()
			_, err := waitForRunning(ctx, state)
			return core, err
		},
		probeChorusStatus: func(context.Context, []string, string) ([]byte, string, error) {
			return nil, "", errors.New("down checked Chorus after the project restarted")
		},
		stopCompanion: func(context.Context, string, []string, io.Writer, ...string) error {
			t.Error("down stopped a shared service while the project was running")
			return nil
		},
	}
	var stdout bytes.Buffer
	err = rt.downWith(t.Context(), false, &stdout, deps)
	assert.ErrorContains(t, err, "project restarted during shutdown")
	assert.Equal(t, []hc.Terminal{agent}, core.terminals)
	assert.NotContains(t, stdout.String(), "Highbay is down.")
}

// TestDownCLIUsageAndDeletedProjectDirectory covers CLI flag parsing, relative
// HIGHBAY_INSTALL_DIR rejection, companion lookup permission and relative-PATH
// handling, non-private project folder detection, and deleted workspace folders.
func TestDownCLIUsageAndDeletedProjectDirectory(t *testing.T) {
	rt := testProjectRuntimeAt(filepath.Join(physicalDownTestDir(t), "uncreated-config"))
	var out bytes.Buffer
	require.NoError(t, rt.downWith(t.Context(), false, &out, downDependencies{
		findCompanion: func(string) (string, bool, error) { return "", false, nil },
	}))
	assert.Equal(t, "Highbay is down.\n", out.String())

	out.Reset()
	require.NoError(t, runWithRuntime([]string{"help"}, &out, rt))
	assert.Contains(t, out.String(), "down            stop running Highbay project servers")

	require.NoError(t, runWithRuntime([]string{"down", "-h"}, &out, rt))
	err := runWithRuntime([]string{"down", "extra"}, &out, rt)
	require.EqualError(t, err, `unexpected arguments ["extra"]`)

	t.Run("rejects relative HIGHBAY_INSTALL_DIR", func(t *testing.T) {
		t.Setenv("HIGHBAY_INSTALL_DIR", "relative/bin")
		_, _, findErr := findInstalledCompanion("hc")
		require.EqualError(t, findErr, "HIGHBAY_INSTALL_DIR must be an absolute path")
	})

	t.Run("ignores relative PATH entries and surfaces non-executable companions", func(t *testing.T) {
		cwd := physicalDownTestDir(t)
		t.Chdir(cwd)
		require.NoError(t, os.WriteFile(filepath.Join(cwd, "chorus"), []byte("#!/bin/sh\n"), 0o755))

		realBin := physicalDownTestDir(t)
		wantChorus := filepath.Join(realBin, "chorus")
		require.NoError(t, os.WriteFile(wantChorus, []byte("#!/bin/sh\n"), 0o755))

		installDir := physicalDownTestDir(t)
		brokenHC := filepath.Join(installDir, "hc")
		require.NoError(t, os.WriteFile(brokenHC, []byte("#!/bin/sh\n"), 0o644))

		t.Setenv("PATH", ".:"+realBin)
		t.Setenv("HIGHBAY_INSTALL_DIR", installDir)

		resolved, found, findErr := findInstalledCompanion("chorus")
		require.NoError(t, findErr)
		assert.True(t, found)
		assert.Equal(t, wantChorus, resolved)

		_, found, findErr = findInstalledCompanion("hc")
		require.Error(t, findErr)
		assert.False(t, found)
		assert.True(t, errors.Is(findErr, os.ErrPermission), "expected permission error, got %v", findErr)
	})

	// A deleted project directory on disk does not break project inspection or stopState.
	deletedProject := filepath.Join(physicalDownTestDir(t), "gone")
	require.NoError(t, os.MkdirAll(deletedProject, 0o700))
	root, err := rt.operatorRoot(deletedProject)
	require.NoError(t, err)
	state, err := project.Discover(root, deletedProject)
	require.NoError(t, err)
	lock, err := state.StartLock(t.Context())
	require.NoError(t, err)
	_, err = state.Initialize("uid:test")
	require.NoError(t, err)
	require.NoError(t, lock.Close())
	require.NoError(t, os.RemoveAll(deletedProject))

	// A permissive sibling project-* directory is reported by InspectProjects without hiding state.
	permissiveDir := filepath.Join(root, "project-1111111111111111111111111111111111111111111111111111111111111111")
	require.NoError(t, os.MkdirAll(permissiveDir, 0o755))
	require.NoError(t, os.Chmod(permissiveDir, 0o755))

	states, inspectErrs := project.InspectProjects(root)
	require.Len(t, states, 1)
	assert.Equal(t, state.Record.ID, states[0].Record.ID)
	require.Len(t, inspectErrs, 1)
	assert.Contains(t, inspectErrs[0].Error(), permissiveDir)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	wasStopped, err := rt.stopState(ctx, states[0])
	require.NoError(t, err)
	assert.False(t, wasStopped)
}

// TestDownSweepsExpiredProjectState checks that the shutdown command reports
// removed state and leaves no discoverable record for the deleted workspace.
func TestDownSweepsExpiredProjectState(t *testing.T) {
	rt := testProjectRuntimeAt(physicalDownTestDir(t))
	state := expiredProjectStateFixture(t, rt)
	var out bytes.Buffer
	require.NoError(t, rt.downWith(t.Context(), false, &out, downDependencies{
		findCompanion: func(string) (string, bool, error) { return "", false, nil },
	}))
	assert.Contains(t, out.String(), "Removed stale state for deleted project "+state.Record.Directory+".")
	assert.Contains(t, out.String(), "Highbay is down.")
	assert.NoDirExists(t, state.Dir)
}

// TestDownPreservesExpiredStateWhenTerminalCleanupFails keeps the project ID
// discoverable until a later shutdown can remove its managed Herdr terminals.
func TestDownPreservesExpiredStateWhenTerminalCleanupFails(t *testing.T) {
	rt := testProjectRuntimeAt(physicalDownTestDir(t))
	state := expiredProjectStateFixture(t, rt)
	var out bytes.Buffer
	err := rt.downWith(t.Context(), false, &out, downDependencies{
		findCompanion: func(name string) (string, bool, error) { return "/fake/" + name, name == "hc", nil },
		dialHerdr: func(context.Context, string, []string) (herdrDownClient, error) {
			return nil, os.ErrPermission
		},
	})
	require.ErrorIs(t, err, os.ErrPermission)
	assert.DirExists(t, state.Dir)
	assert.NotContains(t, out.String(), "Removed stale state")
	assert.NotContains(t, out.String(), "Highbay is down.")
}

// TestDownSweepErrorDoesNotReportSuccess keeps the status honest when cleanup
// cannot verify a corrupted timestamp.
func TestDownSweepErrorDoesNotReportSuccess(t *testing.T) {
	rt := testProjectRuntimeAt(physicalDownTestDir(t))
	state := expiredProjectStateFixture(t, rt)
	marker := filepath.Join(state.Dir, "missing_since")
	require.NoError(t, os.WriteFile(marker, []byte("invalid"), 0o600))
	var out bytes.Buffer
	err := rt.downWith(t.Context(), false, &out, downDependencies{
		findCompanion: func(string) (string, bool, error) { return "", false, nil },
	})
	require.ErrorContains(t, err, "invalid project absence time")
	assert.DirExists(t, state.Dir)
	assert.NotContains(t, out.String(), "Highbay is down.")
}

// TestWaitChorusEndpointAbsentPreservesHTTPStatusWhenDeadlineClipsFinalProbe
// verifies that when earlier probes observed an HTTP error response and the
// shutdown verification deadline clips a later in-flight probe, the returned
// error keeps the last completed HTTP status instead of replacing it with
// context.DeadlineExceeded.
func TestWaitChorusEndpointAbsentPreservesHTTPStatusWhenDeadlineClipsFinalProbe(t *testing.T) {
	t.Parallel()
	started := time.Now()
	err := waitChorusEndpointAbsent(t.Context(), "127.0.0.1:9440", func(epCtx context.Context, _ string) (int, bool, error) {
		// Return 503 until waitCtx has less than chorusHealthProbeTimeout left,
		// so the next probe's deadline is clipped by waitCtx rather than timing
		// out on its own per-probe budget.
		if time.Since(started) < chorusShutdownVerifyTimeout-chorusHealthProbeTimeout+100*time.Millisecond {
			return http.StatusServiceUnavailable, false, nil
		}
		<-epCtx.Done()
		return 0, false, epCtx.Err()
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "still answered HTTP 503 after chorus down")
}

// expiredProjectStateFixture makes a deleted workspace's initialized state
// eligible for removal inside the test runtime's isolated operator root.
func expiredProjectStateFixture(t *testing.T, rt projectRuntime) *project.State {
	t.Helper()
	workspace := filepath.Join(physicalDownTestDir(t), "deleted-project")
	require.NoError(t, os.Mkdir(workspace, 0o700))
	root, err := rt.operatorRoot(workspace)
	require.NoError(t, err)
	state, err := project.Discover(root, workspace)
	require.NoError(t, err)
	lock, err := state.StartLock(t.Context())
	require.NoError(t, err)
	_, initErr := state.Initialize("uid:test")
	require.NoError(t, lock.Close())
	require.NoError(t, initErr)
	require.NoError(t, os.Remove(workspace))
	marker := time.Now().UTC().Add(-2 * project.MissingProjectTTL).Format(time.RFC3339Nano)
	require.NoError(t, os.WriteFile(filepath.Join(state.Dir, "missing_since"), []byte(marker), 0o600))
	return state
}

// List returns matching terminals (live-only unless req.All is true).
func (f *fakeHerdrDownClient) List(_ context.Context, req hc.ListRequest) ([]hc.Terminal, error) {
	if req.All {
		*f.events = append(*f.events, "hc.list:all")
	} else {
		*f.events = append(*f.events, "hc.list:live")
	}
	var out []hc.Terminal
	for _, term := range f.terminals {
		if !req.All && term.State != hc.StateLive {
			continue
		}
		out = append(out, term)
	}
	return out, nil
}

// Get observes the terminal's current state before a conditional removal.
func (f *fakeHerdrDownClient) Get(_ context.Context, address string) (hc.Terminal, error) {
	*f.events = append(*f.events, "hc.get:"+address)
	for _, terminal := range f.terminals {
		if terminal.Address == address {
			return terminal, nil
		}
	}
	return hc.Terminal{}, hc.ErrNotFound
}

// Kill marks a live terminal finished and records the call.
func (f *fakeHerdrDownClient) Kill(_ context.Context, address string) (hc.Terminal, error) {
	*f.events = append(*f.events, "hc.kill:"+address)
	for i := range f.terminals {
		if f.terminals[i].Address == address {
			f.terminals[i].State = hc.StateFinished
			return f.terminals[i], nil
		}
	}
	return hc.Terminal{}, hc.ErrNotFound
}

// Remove deletes a terminal from the table and records the call.
func (f *fakeHerdrDownClient) Remove(_ context.Context, address string) error {
	*f.events = append(*f.events, "hc.rm:"+address)
	before := len(f.terminals)
	f.terminals = slices.DeleteFunc(f.terminals, func(t hc.Terminal) bool { return t.Address == address })
	if len(f.terminals) == before {
		return hc.ErrNotFound
	}
	return nil
}

// Close records closing the framed Herdr client connection.
func (f *fakeHerdrDownClient) Close() error {
	*f.events = append(*f.events, "hc.close")
	return nil
}

// physicalDownTestDir creates a physical 0o700 scratch directory for `down` tests.
func physicalDownTestDir(t *testing.T) string {
	t.Helper()
	dir, err := abspath.Eval(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.Chmod(dir, 0o700))
	return dir
}

// syntheticExitError runs `sh -c "exit 1"` once to construct a real *exec.ExitError.
func syntheticExitError(t *testing.T) error {
	t.Helper()
	err := exec.Command("/bin/sh", "-c", "exit 1").Run()
	require.Error(t, err)
	return err
}

// closedLoopbackPort binds and immediately closes an ephemeral loopback port.
func closedLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	return port
}

// alwaysAbsentChorusEndpoint reports that no Chorus HTTP listener remains.
func alwaysAbsentChorusEndpoint(context.Context, string) (int, bool, error) {
	return 0, true, nil
}
