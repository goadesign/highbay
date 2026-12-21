//go:build herdr

// This file proves the project server's and managed terminals' real Herdr lifetimes.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	herdr "github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/project"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// init enables production launch effects only in the explicitly tagged test binary.
// TestMain still requires the isolated configuration root before starting its helper.
func init() {
	herdrTestRuntime = func() projectRuntime {
		runtime := productionProjectRuntime()
		runtime.configRoot = testProjectRuntime().configRoot
		bindFixtureTeamEffects(&runtime)
		return runtime
	}
}

// TestHC isolates Herdr Core and uses inert programs to check which terminals
// stop, survive a server crash, or remain outside the project's ownership.
func TestHC(t *testing.T) {
	if testing.Short() {
		t.Skip("real isolated Herdr server lifecycle")
	}
	hc, err := exec.LookPath("hc")
	if err != nil {
		home, homeErr := os.UserHomeDir()
		require.NoError(t, homeErr)
		hc = filepath.Join(home, ".local", "bin", "hc")
		if _, err := os.Stat(hc); err != nil {
			t.Skip("Herdr hc executable unavailable")
		}
	}
	scratch := t.TempDir()
	session := fmt.Sprintf("highbay-lifecycle-%d-%d", os.Getpid(), time.Now().UnixNano())
	t.Setenv("HC_SESSION", session)
	t.Setenv("HC_SOCKET", filepath.Join(scratch, "s"))
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR"} {
		dir := filepath.Join(scratch, key)
		require.NoError(t, os.Mkdir(dir, 0o700))
		t.Setenv(key, dir)
	}
	t.Setenv("HC_TERMINAL_ID", "")
	bin := filepath.Join(scratch, "bin")
	require.NoError(t, os.Mkdir(bin, 0o700))
	for _, name := range []string{"open", "xdg-open"} {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o700))
	}
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	fakeOpen := filepath.Join(bin, opener)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	config := filepath.Join(scratch, "highbay-config")
	require.NoError(t, os.Mkdir(config, 0o700))
	t.Setenv("HIGHBAY_TEST_USER_CONFIG_DIR", config)

	workspace := filepath.Join(scratch, "workspace")
	require.NoError(t, os.Mkdir(workspace, 0o700))
	t.Chdir(workspace)
	var terminals []string
	var fixtureTerminals []string
	var current *project.State
	callerTerminal := ""
	coreStarted := false
	// Cleanup remains confined to this unique session and the terminal IDs recorded below.
	t.Cleanup(func() {
		if !coreStarted {
			return
		}
		if current != nil {
			client := projectClient(current)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			stopErr := client.Stop(ctx)
			cancel()
			if stopErr != nil {
				held, probeErr := controlplane.CardStoreInUse(current.CardsDir())
				if probeErr == nil && held {
					t.Log("server stop needed terminal cleanup")
				}
			}
		}
		if callerTerminal != "" {
			_, killErr := isolatedHerdr(hc, "kill", "--json", callerTerminal)
			if killErr != nil {
				t.Log("caller terminal already exited")
			}
			_, removeErr := isolatedHerdr(hc, "rm", "--json", callerTerminal)
			assert.NoError(t, removeErr)
		}
		for _, id := range terminals {
			_, killErr := isolatedHerdr(hc, "kill", "--json", id)
			if killErr != nil {
				raw, getErr := isolatedHerdr(hc, "get", "--json", id)
				assert.NoError(t, getErr)
				assert.True(t, strings.Contains(string(raw), `"finished"`), "owned terminal must have ended")
			}
			_, removeErr := isolatedHerdr(hc, "rm", "--json", id)
			assert.NoError(t, removeErr)
		}
		for _, id := range fixtureTerminals {
			raw, getErr := isolatedHerdr(hc, "get", "--json", id)
			if getErr != nil {
				continue
			}
			var terminal herdr.Terminal
			if assert.NoError(t, json.Unmarshal(raw, &terminal)) && terminal.State == herdr.StateLive {
				_, killErr := isolatedHerdr(hc, "kill", "--json", id)
				assert.NoError(t, killErr)
			}
			_, removeErr := isolatedHerdr(hc, "rm", "--json", id)
			assert.NoError(t, removeErr)
		}
		raw, listErr := isolatedHerdr(hc, "ls", "--json", "--all")
		assert.NoError(t, listErr)
		assert.False(t, strings.Contains(string(raw), `"live"`), "isolated session must have no live terminal")
		for _, id := range terminals {
			assert.False(t, strings.Contains(string(raw), id), "removed owned terminal must be absent")
		}
		_, stopErr := isolatedHerdr(hc, "server", "stop", "--json")
		assert.NoError(t, stopErr)
		assert.Eventually(t, func() bool {
			_, socketErr := os.Stat(os.Getenv("HC_SOCKET"))
			return errors.Is(socketErr, os.ErrNotExist)
		}, 5*time.Second, 25*time.Millisecond, "isolated core socket must be removed")
	})
	raw, err := isolatedHerdr(hc, "server", "start", "--json")
	require.NoError(t, err, string(raw))
	coreStarted = true
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	// Verify the isolated core resolves the harmless browser stand-in before invoking the full CLI.
	resolved, err := isolatedHerdr(hc, "exec", "--", "/usr/bin/which", opener)
	require.NoError(t, err)
	require.Equal(t, fakeOpen, strings.TrimSpace(string(resolved)))
	self, err := os.Executable()
	require.NoError(t, err)
	launched, err := isolatedHerdr(hc, "run", "--json", "--no-parent", "--no-notify", "--bg", "--cwd", workspace, "--", self, "test-project-start")
	require.NoError(t, err)
	var caller struct {
		Address string `json:"address"`
	}
	require.NoError(t, json.Unmarshal(launched, &caller))
	require.NotEmpty(t, caller.Address)
	callerTerminal = caller.Address
	waited, err := isolatedHerdr(hc, "wait", "--json", "--timeout", "10", callerTerminal)
	require.NoError(t, err)
	var outcome struct {
		Ended    bool `json:"ended"`
		ExitCode *int `json:"exit_code"`
	}
	require.NoError(t, json.Unmarshal(waited, &outcome))
	require.True(t, outcome.Ended)
	require.NotNil(t, outcome.ExitCode)
	require.Zero(t, *outcome.ExitCode)
	_, err = isolatedHerdr(hc, "rm", "--json", callerTerminal)
	require.NoError(t, err)
	callerTerminal = ""
	state, err := discoverProject()
	require.NoError(t, err)
	client := projectClient(state)
	startFixture := func(labels ...string) string {
		address := startHCShutdownFixture(t, hc, workspace, labels...)
		fixtureTerminals = append(fixtureTerminals, address)
		return address
	}
	launch := func(ctx context.Context, state *project.State) (string, error) {
		terminal, err := startProjectTerminal(ctx, state, func() (string, error) { return hc, nil })
		return "the project server in Herdr terminal " + terminal, err
	}

	current = state
	running, err := state.ReadRunning()
	require.NoError(t, err)
	require.NotEmpty(t, running.Terminal)
	terminals = append(terminals, running.Terminal)
	metadata, err := isolatedHerdr(hc, "get", "--json", running.Terminal)
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(metadata, &fields))
	require.Contains(t, fields, "parent")
	var terminal struct {
		Parent *string `json:"parent"`
	}
	require.NoError(t, json.Unmarshal(metadata, &terminal))
	assert.Nil(t, terminal.Parent)
	management := running.ManagementCredential
	assert.False(t, strings.Contains(string(metadata), management), "management credential must not appear in terminal metadata")
	// An explicit enablement registers the guide after the dialog-free start.
	guide, err := client.AttachGuide(ctx, &genproject.AttachGuidePayload{ProgramID: attachingProgram})
	require.NoError(t, err)
	credential, err := os.ReadFile(state.AgentFile(guide.Handle))
	require.NoError(t, err)
	assert.False(t, strings.Contains(string(metadata), string(credential)), "agent credential must not appear in terminal metadata")
	// Inspect current metadata and server output after agent issuance, never printing credentials.
	issuedMetadata, err := isolatedHerdr(hc, "get", "--json", running.Terminal)
	require.NoError(t, err)
	serverOutput, err := isolatedHerdr(hc, "read", "--json", "--lines", "100", running.Terminal)
	require.NoError(t, err)
	for _, data := range [][]byte{issuedMetadata, serverOutput} {
		assert.False(t, strings.Contains(string(data), management), "management credential must not appear in terminal metadata or output")
		assert.False(t, strings.Contains(string(data), string(credential)), "agent credential must not appear in terminal metadata or output")
	}
	assertAgentGuidance(t, state, string(credential))
	originalPort := state.Record.Port
	// The explicit CLI stop drains the server and ends its managed role, while
	// a user-attached terminal and a different project's role keep running.
	owned := startFixture("highbay.project="+state.Record.ID, "highbay.managed=true")
	attached := startFixture("highbay.project=" + state.Record.ID)
	other := startFixture("highbay.project=another-project", "highbay.managed=true")
	var stopOut bytes.Buffer
	require.NoError(t, runWithRuntime([]string{"stop"}, &stopOut, herdrTestRuntime()))
	assert.Equal(t, "Highbay stopped. Ended 1 agent.\n", stopOut.String())
	assertHCTerminalStates(t, hc, map[string]string{owned: "", attached: herdr.StateLive, other: herdr.StateLive})
	for _, address := range []string{attached, other} {
		_, err := isolatedHerdr(hc, "kill", "--json", address)
		require.NoError(t, err)
		_, err = isolatedHerdr(hc, "rm", "--json", address)
		require.NoError(t, err)
	}
	waitForStoreRelease(t, state)
	_, err = state.ReadRunning()
	assert.ErrorIs(t, err, os.ErrNotExist)
	assertManagementRefused(t, state, management, false)
	second, err := discoverProject()
	require.NoError(t, err)
	client, _, err = attachOrStartProject(ctx, second, createOrLoadProject, launch, nil)
	require.NoError(t, err)
	current = second
	restarted, err := second.ReadRunning()
	require.NoError(t, err)
	terminals = append(terminals, restarted.Terminal)
	assert.True(t, restarted.ManagementCredential != management, "restart must rotate management access")
	assertManagementRefused(t, second, management, true)
	assert.Equal(t, originalPort, second.Record.Port)
	assertAgentGuidance(t, second, string(credential))
	previousManagement := restarted.ManagementCredential
	// Handled HUP attempts the same ordered close as authenticated stop.
	require.NoError(t, syscall.Kill(restarted.PID, syscall.SIGHUP))
	waitForStoreRelease(t, second)
	_, err = second.ReadRunning()
	assert.ErrorIs(t, err, os.ErrNotExist)
	assertManagementRefused(t, second, previousManagement, false)
	client, _, err = attachOrStartProject(ctx, second, createOrLoadProject, launch, nil)
	require.NoError(t, err)
	restarted, err = second.ReadRunning()
	require.NoError(t, err)
	terminals = append(terminals, restarted.Terminal)
	assert.True(t, restarted.ManagementCredential != previousManagement, "signal restart must rotate management access")
	assertManagementRefused(t, second, previousManagement, true)
	assertAgentGuidance(t, second, string(credential))
	// An outright kill is recovery through a free store lock and stale record, never called graceful.
	survivor := startFixture("highbay.project="+state.Record.ID, "highbay.managed=true")
	require.NotEqual(t, os.Getpid(), restarted.PID)
	require.NoError(t, syscall.Kill(restarted.PID, syscall.SIGKILL))
	waitForStoreRelease(t, second)
	third, err := discoverProject()
	require.NoError(t, err)
	client, _, err = attachOrStartProject(ctx, third, createOrLoadProject, launch, nil)
	require.NoError(t, err)
	current = third
	recovered, err := third.ReadRunning()
	require.NoError(t, err)
	terminals = append(terminals, recovered.Terminal)
	assert.True(t, recovered.ManagementCredential != restarted.ManagementCredential, "kill recovery must rotate management access")
	assertManagementRefused(t, third, restarted.ManagementCredential, true)
	assert.Equal(t, originalPort, third.Record.Port)
	assertAgentGuidance(t, third, string(credential))
	assertHCTerminalStates(t, hc, map[string]string{survivor: herdr.StateLive})

	// An explicit CLI stop also reaps a surviving managed agent when there is
	// no project server to contact.
	require.NoError(t, client.Stop(ctx))
	waitForStoreRelease(t, third)
	assertHCUpdateKeepsTerminal(t, ctx, third, hc, survivor)
	stopOut.Reset()
	require.NoError(t, runWithRuntime([]string{"stop"}, &stopOut, herdrTestRuntime()))
	assert.Equal(t, "Highbay is stopped. Ended 1 agent.\n", stopOut.String())
	assertHCTerminalStates(t, hc, map[string]string{survivor: ""})
	_, _, err = attachOrStartProject(ctx, third, createOrLoadProject, launch, nil)
	require.NoError(t, err)
	running, err = third.ReadRunning()
	require.NoError(t, err)
	terminals = append(terminals, running.Terminal)

	// Exercise `highbay down` against the real isolated Herdr Core (omitting host Chorus):
	// it stops the running server in order, removes all Highbay server terminals, and
	// stops the isolated Herdr Core daemon cleanly, remaining idempotent on a second run.
	downDeps := productionDownDependencies()
	downDeps.findCompanion = func(name string) (string, bool, error) {
		if name == "hc" {
			return hc, true, nil
		}
		return "", false, nil
	}
	var downOut bytes.Buffer
	require.NoError(t, herdrTestRuntime().downWith(ctx, false, &downOut, downDeps))
	assert.Contains(t, downOut.String(), "Stopped Highbay project server for "+third.Record.Directory+".")
	assert.Contains(t, downOut.String(), "Highbay is down.")
	waitForStoreRelease(t, third)
	_, err = third.ReadRunning()
	assert.ErrorIs(t, err, os.ErrNotExist)
	require.Eventually(t, func() bool {
		_, socketErr := os.Stat(os.Getenv("HC_SOCKET"))
		return errors.Is(socketErr, os.ErrNotExist)
	}, 5*time.Second, 25*time.Millisecond, "highbay down must stop the isolated Herdr Core")

	downOut.Reset()
	require.NoError(t, herdrTestRuntime().downWith(ctx, false, &downOut, downDeps))
	assert.Contains(t, downOut.String(), "Highbay is down.")
	require.Eventually(t, func() bool {
		_, socketErr := os.Stat(os.Getenv("HC_SOCKET"))
		return errors.Is(socketErr, os.ErrNotExist)
	}, 5*time.Second, 25*time.Millisecond, "second highbay down must leave the isolated Herdr Core stopped")
	coreStarted = false
	current = nil
	terminals = nil
}

// assertHCUpdateKeepsTerminal sends an update through the management client.
// It tests the old server's actual shutdown and substitutes only the install
// and exec, so the isolated Core still holds the real managed terminal.
func assertHCUpdateKeepsTerminal(
	t *testing.T, ctx context.Context, state *project.State, program, address string,
) {
	t.Helper()
	replacing := errors.New("fixture reached the replacement process")
	rt := herdrTestRuntime()
	rt.updates = func(string) (project.UpdateDependencies, error) {
		return project.UpdateDependencies{
			Version:       "v0.5.0",
			CanAutoUpdate: func() (bool, string) { return true, "" },
			Install: func(context.Context, string) (string, func() error, error) {
				return "/path/to/fixture-highbay", func() error { return nil }, nil
			},
			Prepare: func(context.Context, string) error { return nil },
		}, nil
	}
	rt.replaceProcess = func(string, []string, []string) error { return replacing }
	// This server serves inside the test process, which it must not replace.
	rt.pinExecutable = func(string, []string, []string) error { return nil }
	done := make(chan error, 1)
	go func() { done <- rt.serve(state.Dir) }()
	_, err := waitForRunning(ctx, state)
	require.NoError(t, err)
	client := projectClient(state)
	result, err := client.ApplyUpdate(ctx, &genproject.ApplyUpdatePayload{Version: "v0.5.1"})
	if err != nil {
		err = errors.Join(err, client.Stop(ctx))
	}
	select {
	case stopped := <-done:
		require.ErrorIs(t, stopped, replacing)
	case <-ctx.Done():
		t.Fatal("the updating server did not finish shutdown", err)
	}
	require.NoError(t, err)
	assert.Equal(t, "restarting", result.Status)
	assertHCTerminalStates(t, program, map[string]string{address: herdr.StateLive})
}

// startHCShutdownFixture runs an inert program in the isolated Core and
// returns the address the caller checks and cleans up.
func startHCShutdownFixture(t *testing.T, program, folder string, labels ...string) string {
	t.Helper()
	args := []string{"run", "--json", "--no-parent", "--no-notify", "--bg", "--cwd", folder}
	for _, label := range labels {
		args = append(args, "--label", label)
	}
	raw, err := isolatedHerdr(program, append(args, "--", "/bin/sleep", "120")...)
	require.NoError(t, err)
	var terminal herdr.Terminal
	require.NoError(t, json.Unmarshal(raw, &terminal))
	require.NotEmpty(t, terminal.Address)
	return terminal.Address
}

// assertHCTerminalStates checks which fixture terminals still exist and run.
// An empty wanted state requires the address to be absent.
func assertHCTerminalStates(t *testing.T, program string, want map[string]string) {
	t.Helper()
	raw, err := isolatedHerdr(program, "ls", "--json", "--all")
	require.NoError(t, err)
	var listed struct {
		Terminals []herdr.Terminal `json:"terminals"`
	}
	require.NoError(t, json.Unmarshal(raw, &listed))
	states := make(map[string]string, len(listed.Terminals))
	for _, terminal := range listed.Terminals {
		states[terminal.Address] = terminal.State
	}
	for address, state := range want {
		assert.Equal(t, state, states[address], address)
	}
}

// isolatedHerdr bounds each command and inherits the test's unique session and scratch XDG environment.
func isolatedHerdr(hc string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, hc, args...)
	command.Stdin = nil
	var out, stderr bytes.Buffer
	command.Stdout = &out
	command.Stderr = &stderr
	err := command.Run()
	if err != nil {
		return append(out.Bytes(), stderr.Bytes()...), err
	}
	return out.Bytes(), nil
}

// waitForStoreRelease waits for the owning process's existing writer lock, not its PID record.
func waitForStoreRelease(t *testing.T, state *project.State) {
	t.Helper()
	require.Eventually(t, func() bool { held, err := controlplane.CardStoreInUse(state.CardsDir()); return err == nil && !held }, 10*time.Second, 25*time.Millisecond)
}

// assertAgentGuidance verifies an existing persistent credential through the actual HTTP consumer after each restart.
func assertAgentGuidance(t *testing.T, state *project.State, token string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, state.Origin()+"/golden-path", nil)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: time.Second}
	response, err := client.Do(request)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, response.StatusCode)
	assert.Equal(t, "nosniff", response.Header.Get("X-Content-Type-Options"))
	require.NoError(t, response.Body.Close())
	assert.True(t, strings.HasPrefix(state.Origin(), "http://127.0.0.1:"))
}

// assertManagementRefused checks a dead credential without displaying it on failure.
// A stopped listener refuses the connection; a replacement must answer Unauthorized.
func assertManagementRefused(t *testing.T, state *project.State, token string, listening bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, state.Origin()+"/project/identity", nil)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := projectHTTPClient().Do(request)
	if err != nil {
		assert.False(t, listening, "a replacement must answer the old credential with Unauthorized")
		if !listening {
			assert.True(t, errors.Is(err, syscall.ECONNREFUSED), "a stopped listener must refuse the connection")
		}
		assert.False(t, strings.Contains(err.Error(), token))
		return
	}
	assert.Equal(t, http.StatusUnauthorized, response.StatusCode)
	require.NoError(t, response.Body.Close())
}
