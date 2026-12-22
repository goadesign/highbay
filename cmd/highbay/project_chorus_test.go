// This file checks Chorus's status result before it becomes a client, and that
// the client reaches Chorus's generated server.
package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	genchorusserver "github.com/goadesign/chorus/gen/http/view/server"
	genchorus "github.com/goadesign/chorus/gen/view"
	"github.com/goadesign/highbay/internal/depinstall"
	"github.com/goadesign/highbay/internal/project"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
)

// TestChorusManagedAddressRefusals keeps malformed output and command failures
// from becoming a client.
func TestChorusManagedAddressRefusals(t *testing.T) {
	program := writeChorusStatusProgram(t)
	for _, test := range []struct {
		name, raw string
		exit      string
	}{
		{name: "command failure", exit: "2"},
		{name: "invalid JSON", raw: "private invalid reply"},
		{name: "null", raw: "null"},
		{name: "missing origin", raw: `{}`},
		{name: "second value", raw: `{"base_url":"http://localhost:9550"} {}`},
		{name: "invalid host", raw: `{"base_url":"http://["}`},
		{name: "credential", raw: `{"base_url":"http://private:secret@localhost:9550"}`},
		{name: "path", raw: `{"base_url":"http://localhost:9550/mcp"}`},
		{name: "empty query", raw: `{"base_url":"http://localhost:9550?"}`},
		{name: "empty fragment", raw: `{"base_url":"http://localhost:9550#"}`},
		{name: "missing version", raw: `{"base_url":"http://localhost:9550"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			status, err := readRunningChorus(t.Context(), []string{
				"TEST_CHORUS_STATUS=" + test.raw, "TEST_CHORUS_EXIT=" + test.exit,
			}, program)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "private")
			assert.Zero(t, status)
			assert.NotErrorIs(t, err, errChorusStopped)
		})
	}
}

// TestChorusFailedStatusDoesNotMeanStopped keeps an answering listener safe
// even when the compatible CLI failed to identify it as healthy Chorus.
func TestChorusFailedStatusDoesNotMeanStopped(t *testing.T) {
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(listener.Close)
	env := []string{
		"TEST_CHORUS_EXIT=1", "TEST_CHORUS_STDERR=chorus: chorus is not running at " + listener.URL,
	}
	program := writeChorusStatusProgram(t)
	_, err := readRunningChorus(t.Context(), env, program)
	require.ErrorContains(t, err, "status is unavailable")
	assert.NotErrorIs(t, err, errChorusStopped)

	listener.Close()
	_, err = readRunningChorus(t.Context(), env, program)
	assert.ErrorIs(t, err, errChorusStopped)
}

// TestChorusRejectsAnOldRunningServer checks the daemon version even when the
// installed CLI supports machine-readable version output. Connecting cannot
// restart a server that other local projects may be using.
func TestChorusRejectsAnOldRunningServer(t *testing.T) {
	commands := teamCommands{
		resolveChorus: fakeChorusExecutable,
		chorusStatus: func(context.Context, []string, string) (runningChorus, error) {
			return runningChorus{host: "localhost:9550", version: "v1.16.0"}, nil
		},
		run: func(context.Context, []string, string, string, ...string) ([]byte, error) {
			t.Fatal("connecting attempted to replace a running Chorus")
			return nil, nil
		},
	}
	client, err := commands.connectChorus(t.Context())
	require.EqualError(t, err,
		"Highbay needs Chorus "+depinstall.ChorusMinimum+" or later. Run highbay up, then try again")
	assert.Nil(t, client)
}

// TestChorusConnectAcceptsMinimumDaemon connects to a supported daemon even
// when the installed command is newer.
func TestChorusConnectAcceptsMinimumDaemon(t *testing.T) {
	commands := teamCommands{
		resolveChorus: fakeChorusExecutable,
		chorusStatus: func(_ context.Context, _ []string, path string) (runningChorus, error) {
			assert.Equal(t, "/bin/chorus", path)
			return runningChorus{host: "localhost:9550", version: depinstall.ChorusMinimum}, nil
		},
	}
	connection, err := commands.connectChorus(t.Context())
	require.NoError(t, err)
	assert.NotNil(t, connection)
}

// TestChorusManagedAddressAutoStartsWhenStopped starts Chorus with
// a guarded executable after status confirms the daemon is absent.
func TestChorusManagedAddressAutoStartsWhenStopped(t *testing.T) {
	var seen [][]string
	var envs [][]string
	running := false
	commands := teamCommands{
		resolveChorus: fakeChorusExecutable,
		chorusEnv:     []string{"PATH=/usr/bin", "CHORUS_NO_SETUP=0"},
		chorusStatus: func(_ context.Context, env []string, program string) (runningChorus, error) {
			envs = append(envs, env)
			seen = append(seen, []string{program, "status", "-json"})
			if !running {
				return runningChorus{}, errChorusStopped
			}
			return runningChorus{host: "localhost:9550", version: depinstall.ChorusMinimum}, nil
		},
		run: func(_ context.Context, env []string, _ string, program string, args ...string) ([]byte, error) {
			envs = append(envs, append([]string(nil), env...))
			seen = append(seen, append([]string{program}, args...))
			running = true
			return nil, nil
		},
	}
	connection, err := commands.connectChorus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, [][]string{
		{"/bin/chorus", "status", "-json"},
		{"/bin/chorus", "up"},
		{"/bin/chorus", "status", "-json"},
	}, seen)
	assert.Equal(t, [][]string{
		{"PATH=/usr/bin", "CHORUS_NO_SETUP=0"},
		{"PATH=/usr/bin", "CHORUS_NO_SETUP=1"},
		{"PATH=/usr/bin", "CHORUS_NO_SETUP=0"},
	}, envs)
	assert.NotNil(t, connection)
}

// TestChorusRequiresACompatibleInstalledClient refuses to use a launcher that
// cannot meet Highbay's Chorus prerequisite.
func TestChorusRequiresACompatibleInstalledClient(t *testing.T) {
	installDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(installDir, "chorus"),
		[]byte("#!/bin/sh\nprintf 'chorus v1.16.0\\n'\n"), 0o755))
	commands := teamCommands{
		resolveChorus: func(ctx context.Context) (depinstall.Executable, error) {
			return depinstall.ResolveChorus(ctx, []string{"PATH=" + installDir}, installDir)
		},
		chorusStatus: func(context.Context, []string, string) (runningChorus, error) {
			t.Fatal("an incompatible executable was selected for status")
			return runningChorus{}, nil
		},
	}
	connection, err := commands.connectChorus(t.Context())
	require.ErrorContains(t, err, "needs an installed Chorus v1.17.0 or later. Run highbay up")
	assert.Nil(t, connection)
}

// TestChorusAutoStartAndServerCompanionFallbackUseLocalBin verifies that a
// project server started with a stripped GUI PATH still finds standalone chorus
// in ~/.local/bin and passes ~/.local/bin on PATH when auto-starting Chorus so
// Chorus's Herdr Core driver finds hc.
func TestChorusAutoStartAndServerCompanionFallbackUseLocalBin(t *testing.T) {
	home := t.TempDir()
	localBin := filepath.Join(home, ".local", "bin")
	require.NoError(t, os.MkdirAll(localBin, 0o755))
	chorusPath := filepath.Join(localBin, "chorus")
	hcPath := filepath.Join(localBin, "hc")
	require.NoError(t, os.WriteFile(chorusPath,
		[]byte("#!/bin/sh\nprintf 'chorus "+depinstall.ChorusMinimum+"\\n'\n"), 0o755))
	require.NoError(t, os.WriteFile(hcPath, []byte("#!/bin/sh\nexit 0\n"), 0o755))

	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin")

	executable, err := depinstall.ResolveChorus(t.Context(), []string{"PATH=/usr/bin"}, localBin)
	require.NoError(t, err)
	assert.Equal(t, chorusPath, executable.Path)

	var upEnv []string
	running := false
	commands := teamCommands{
		resolveChorus: func(context.Context) (depinstall.Executable, error) { return executable, nil },
		resolveHC:     projectHerdrProgram,
		chorusEnv:     []string{"PATH=/usr/bin"},
		chorusStatus: func(context.Context, []string, string) (runningChorus, error) {
			if !running {
				return runningChorus{}, errChorusStopped
			}
			return runningChorus{host: "localhost:9550", version: depinstall.ChorusMinimum}, nil
		},
		run: func(_ context.Context, env []string, _, program string, _ ...string) ([]byte, error) {
			assert.Equal(t, chorusPath, program)
			upEnv = append([]string(nil), env...)
			running = true
			return nil, nil
		},
	}
	connection, err := commands.connectChorus(t.Context())
	require.NoError(t, err)
	assert.NotNil(t, connection)
	assert.Equal(t, []string{
		"PATH=" + localBin + string(os.PathListSeparator) + "/usr/bin",
		"CHORUS_NO_SETUP=1",
	}, upEnv)
}

// TestManagedAgentUsesCompatibleChorusWithoutShadowingOtherCommands verifies
// the environment consumed by a launched shell. It also verifies that a
// later server process can refresh the one binding without recreating state.
func TestManagedAgentUsesCompatibleChorusWithoutShadowingOtherCommands(t *testing.T) {
	isolateServeWorkspace(t)
	state, err := fixtureProjectState(t.TempDir())
	require.NoError(t, err)
	oldBin, localBin, updatedBin := t.TempDir(), t.TempDir(), t.TempDir()
	for _, fixture := range []struct{ dir, version, output string }{
		{oldBin, "v1.3.3", "old"},
		{localBin, "v1.17.0", "compatible"},
		{updatedBin, "v1.18.0", "updated"},
	} {
		script := "#!/bin/sh\nif [ \"$1\" = version ]; then printf 'chorus " + fixture.version +
			"\\n'; else printf '" + fixture.output + "\\n'; fi\n"
		require.NoError(t, os.WriteFile(filepath.Join(fixture.dir, "chorus"), []byte(script), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(fixture.dir, "helper"),
			[]byte("#!/bin/sh\nprintf '"+fixture.output+" helper\\n'\n"), 0o755))
	}
	t.Setenv("HIGHBAY_INSTALL_DIR", localBin)
	loginEnv := []string{"PATH=" + oldBin, "OPENAI_API_KEY=sentinel"}
	dependencies, err := projectTeamDependencies(t.Context(), loginEnv)
	require.NoError(t, err)
	env, err := dependencies.AgentEnv(t.Context(), state)
	require.NoError(t, err)
	assert.Equal(t, "sentinel", env["OPENAI_API_KEY"])
	assert.Equal(t, []string{"PATH=" + oldBin, "OPENAI_API_KEY=sentinel"}, loginEnv)
	assert.Equal(t, "compatible\nold helper\n", runManagedChorusProbe(t, env["PATH"]))

	// The old terminal's PATH keeps working when the reopened server binds a new target.
	t.Setenv("HIGHBAY_INSTALL_DIR", updatedBin)
	reopened, err := project.Open(state.Dir)
	require.NoError(t, err)
	dependencies, err = projectTeamDependencies(t.Context(), loginEnv)
	require.NoError(t, err)
	refreshed, err := dependencies.AgentEnv(t.Context(), reopened)
	require.NoError(t, err)
	assert.Equal(t, env["PATH"], refreshed["PATH"])
	assert.Equal(t, "updated\nold helper\n", runManagedChorusProbe(t, env["PATH"]))
}

// runManagedChorusProbe asks a child process to resolve two bare commands.
func runManagedChorusProbe(t *testing.T, searchPath string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "chorus watch test-agent && helper")
	cmd.Env = []string{"PATH=" + searchPath}
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
	return string(output)
}

// fakeChorusExecutable supplies an already verified path without launching Chorus.
func fakeChorusExecutable(context.Context) (depinstall.Executable, error) {
	return depinstall.Executable{Path: "/bin/chorus", Version: "v1.18.0"}, nil
}

// writeChorusStatusProgram returns a process whose status is controlled by the test.
func writeChorusStatusProgram(t *testing.T) string {
	t.Helper()
	program := filepath.Join(t.TempDir(), "chorus")
	require.NoError(t, os.WriteFile(program, []byte(`#!/bin/sh
printf '%s' "$TEST_CHORUS_STATUS"
printf '%s' "$TEST_CHORUS_STDERR" >&2
exit "${TEST_CHORUS_EXIT:-0}"
`), 0o755))
	return program
}

// chorusService stands in for Chorus behind its own generated server.
type chorusService struct {
	// Service supplies the interface for routes outside this HTTP fixture.
	genchorus.Service
	// posted records the last message posted.
	posted *genchorus.PostMessagePayload
	// viewed records the last view request.
	viewed *genchorus.ViewPayload
}

func (c *chorusService) Swarms(context.Context) (*genchorus.SwarmsResult, error) {
	return &genchorus.SwarmsResult{Swarms: []string{}}, nil
}

// View answers "not_modified" to a caller that already has snapshot "e1".
func (c *chorusService) View(_ context.Context, p *genchorus.ViewPayload) (*genchorus.SwarmView, error) {
	c.viewed = p
	if p.IfNoneMatch != nil && *p.IfNoneMatch == "e1" {
		return nil, genchorus.MakeNotModified(errors.New("not modified"))
	}
	watching := "claude-opus"
	return &genchorus.SwarmView{
		Swarm: p.Swarm, Etag: "e1",
		Agents:   []*genchorus.Agent{{Handle: "guide-1", Model: &watching, LastSeenUnix: 7, Channels: []string{"#refunds"}, WatchingOnThisServer: true}},
		Departed: []*genchorus.Departed{},
		Channels: []*genchorus.Channel{{
			Name: "#refunds", Generation: new("1"), HeadSeq: 1, Positions: []*genchorus.Position{},
			Departures: []*genchorus.DepartureRequest{},
			Lifecycle:  genchorus.NewChannelPhaseOpen(&genchorus.OpenChannel{Revision: "1"}),
			Messages: []*genchorus.Message{{
				Seq: 1, Sender: "guide-1", Text: "Hello", SentAtMs: 9,
				Position: &genchorus.MessagePosition{Generation: "1", Anchor: "9-0"},
			}},
		}},
		Inboxes: []*genchorus.Inbox{},
	}, nil
}

func (c *chorusService) PostMessage(_ context.Context, p *genchorus.PostMessagePayload) (*genchorus.PostMessageResult, error) {
	c.posted = p
	if p.Sender == "taken" {
		return nil, genchorus.MakeHandleInUse(errors.New("handle is bound to another swarm"))
	}
	human := true
	return &genchorus.PostMessageResult{Target: p.To, Message: &genchorus.Message{
		Seq: 2, Sender: p.Sender, Text: p.Text, ReplyTo: p.ReplyTo, SentAtMs: 10, Human: &human, Model: &p.Kind,
		Position: &genchorus.MessagePosition{Generation: "1", Anchor: "10-0"},
	}}, nil
}

// TestChorusClientSpeaksChorusContract runs Highbay's Chorus client against
// Chorus's own generated server, so both ends use Chorus's codecs: reading a
// swarm, waiting on an unchanged one, posting a message, and a refused post.
func TestChorusClientSpeaksChorusContract(t *testing.T) {
	service := &chorusService{}
	mux := goahttp.NewMuxer()
	handlers := genchorusserver.New(
		genchorus.NewEndpoints(service), mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil, nil, nil,
	)
	genchorusserver.MountSwarmsHandler(mux, handlers.Swarms)
	genchorusserver.MountViewHandler(mux, handlers.View)
	genchorusserver.MountPostMessageHandler(mux, handlers.PostMessage)
	server := httptest.NewServer(mux)
	defer server.Close()
	client := chorusClient(server.Listener.Addr().String())

	view, err := client.View(t.Context(), &genchorus.ViewPayload{Swarm: "refunds", Wait: 60})
	require.NoError(t, err)
	assert.Equal(t, "e1", view.Etag)
	require.Len(t, view.Agents, 1)
	assert.True(t, view.Agents[0].WatchingOnThisServer)
	require.Len(t, view.Channels, 1)
	assert.Equal(t, "Hello", view.Channels[0].Messages[0].Text)
	assert.Equal(t, 60, service.viewed.Wait)

	etag := "e1"
	_, err = client.View(t.Context(), &genchorus.ViewPayload{Swarm: "refunds", IfNoneMatch: &etag, Wait: 60})
	var refusal *goa.ServiceError
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, "not_modified", refusal.Name, "an unchanged swarm is told apart from a failure")

	role, reply := "You", 1
	posted, err := client.PostMessage(t.Context(), &genchorus.PostMessagePayload{
		Swarm: "refunds", Sender: "you-1", Kind: "human", Role: &role, To: "#refunds", Text: "@guide-1 Build refunds", ReplyTo: &reply,
	})
	require.NoError(t, err)
	assert.Equal(t, "#refunds", posted.Target)
	assert.Equal(t, 2, posted.Message.Seq)
	assert.Equal(t, &genchorus.PostMessagePayload{
		Swarm: "refunds", Sender: "you-1", Kind: "human", Role: &role, To: "#refunds", Text: "@guide-1 Build refunds", ReplyTo: &reply,
	}, service.posted)

	_, err = client.PostMessage(t.Context(), &genchorus.PostMessagePayload{Swarm: "refunds", Sender: "taken", Kind: "human", To: "#refunds", Text: "Hello"})
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, "handle_in_use", refusal.Name)
}
