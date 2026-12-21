package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	runtimepkg "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"testing"
	"time"

	genproject "github.com/goadesign/highbay/gen/project"
	goahttp "goa.design/goa/v3/http"

	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/project"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestProjectStartSerializesAndRecovers proves writer-lock and authenticated HTTP attach decisions.
// Ephemeral port selection is a bind/release snapshot; another listener can take it before launch.
func TestProjectStartSerializesAndRecovers(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	var starts atomic.Int32
	var server *http.Server
	var cp *controlplane.ControlPlane
	var active *project.State
	launch := func(ctx context.Context, state *project.State) (string, error) {
		starts.Add(1)
		management, err := project.NewServer(state, func() {}, fixtureTeamDependencies(state))
		if err != nil {
			return "", err
		}
		cp, err = newControlPlaneFixture(fixtureProjectOptions(state, management))
		if err != nil {
			return "", err
		}
		ln, err := net.Listen("tcp", state.Address())
		if err != nil {
			return "", err
		}
		active = state
		_, recordErr := state.ReadRunning()
		assert.ErrorIs(t, recordErr, os.ErrNotExist, "stale record must be removed before launch")
		if err := management.PublishRunning(123, "test"); err != nil {
			return "", err
		}
		server = &http.Server{Handler: management.Handler(controlplane.NewHTTPHandler(cp, management.Authenticate)), ReadHeaderTimeout: time.Second}
		go func() {
			if err := server.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
				assert.NoError(t, err)
			}
		}()
		return "stand-in", nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	first, err := project.Discover(root, dir)
	require.NoError(t, err)
	second, err := project.Discover(root, dir)
	require.NoError(t, err)
	var group sync.WaitGroup
	for _, state := range []*project.State{first, second} {
		group.Go(func() {
			_, _, err := attachOrStartProject(ctx, state, createOrLoadProject, confirmBuild, launch, nil)
			assert.NoError(t, err)
		})
	}
	group.Wait()
	require.EqualValues(t, 1, starts.Load())
	oldPort := active.Record.Port
	require.NoError(t, server.Close())
	require.NoError(t, cp.Close())
	// An abrupt exit leaves running.json; the free store lock is the recovery authority.
	recovered, err := project.Discover(root, dir)
	require.NoError(t, err)
	_, _, err = attachOrStartProject(ctx, recovered, createOrLoadProject, confirmBuild, launch, nil)
	require.NoError(t, err)
	assert.EqualValues(t, 2, starts.Load())
	assert.Equal(t, oldPort, active.Record.Port)
	require.NoError(t, server.Close())
	require.NoError(t, cp.Close())
	require.NoError(t, active.RemoveRunning())
}

// TestProjectStartRefusesTakenPortAndHeldUnansweringStore proves neither case launches another server.
func TestProjectStartRefusesTakenPortAndHeldUnansweringStore(t *testing.T) {
	for _, test := range []string{"taken port", "held store"} {
		t.Run(test, func(t *testing.T) {
			state, err := project.Discover(t.TempDir(), t.TempDir())
			require.NoError(t, err)
			lock, err := state.StartLock(t.Context())
			require.NoError(t, err)
			_, err = state.Initialize("owner")
			require.NoError(t, err)
			require.NoError(t, lock.Close())
			if test == "taken port" {
				ln, err := net.Listen("tcp", state.Address())
				require.NoError(t, err)
				defer func() { require.NoError(t, ln.Close()) }()
			} else {
				cp, err := openFixtureProjectCards(state)
				require.NoError(t, err)
				defer func() { require.NoError(t, cp.Close()) }()
			}
			called := false
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			_, _, err = attachOrStartProject(ctx, state, createOrLoadProject, confirmBuild, func(context.Context, *project.State) (string, error) { called = true; return "stand-in", nil }, nil)
			assert.Error(t, err)
			assert.False(t, called)
		})
	}
}

// TestTakenPortNamesHolderAndStep reports the saved address when another program holds it.
func TestTakenPortNamesHolderAndStep(t *testing.T) {
	state := initializedProject(t, t.TempDir(), t.TempDir())
	ln, err := net.Listen("tcp", state.Address())
	require.NoError(t, err)
	defer func() { assert.NoError(t, ln.Close()) }()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, _, err = attachOrStartProject(ctx, state, createOrLoadProject, confirmBuild, func(context.Context, *project.State) (string, error) {
		t.Error("no server starts on a taken port")
		return "", nil
	}, nil)
	require.ErrorContains(t, err, fmt.Sprintf("another program is listening on 127.0.0.1:%d", state.Record.Port))
	assert.Contains(t, err.Error(), "stop that program, then run highbay")
}

// TestReopenRefusesAProjectReplacedAfterTheSessionReadIt proves that a
// reconnecting session checks its project's identity under the start lock.
// The session read project A; a removal, or a new project for the same
// folder, finished afterwards. Reopening refuses before it creates any state
// or starts a server.
func TestReopenRefusesAProjectReplacedAfterTheSessionReadIt(t *testing.T) {
	for _, change := range []string{"another project", "removed"} {
		t.Run(change, func(t *testing.T) {
			root, dir := t.TempDir(), t.TempDir()
			original := initializedProject(t, root, dir)
			// The session reads its project before the change.
			read, err := project.Discover(root, dir)
			require.NoError(t, err)
			require.Equal(t, original.Record.ID, read.Record.ID)
			require.NoError(t, os.RemoveAll(original.Dir))
			recordFile := filepath.Join(original.Dir, "project.json")
			var replacement []byte
			if change == "another project" {
				other := initializedProject(t, root, dir)
				require.Equal(t, original.Dir, other.Dir)
				require.NotEqual(t, original.Record.ID, other.Record.ID)
				replacement, err = os.ReadFile(recordFile)
				require.NoError(t, err)
			}
			launch := func(context.Context, *project.State) (string, error) {
				return "", errors.New("a reconnecting session starts no server for a replaced project")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, created, err := attachOrStartProject(ctx, read, reopenProject(original.Record.ID), confirmBuild, launch, nil)
			require.ErrorIs(t, err, project.ErrProjectReplaced)
			assert.False(t, created)
			assert.Equal(t, original.Record.ID, read.Record.ID, "the session's state keeps its own project")
			if change == "removed" {
				assert.NoDirExists(t, original.Dir, "reopening creates no state folder")
				return
			}
			unchanged, err := os.ReadFile(recordFile)
			require.NoError(t, err)
			assert.Equal(t, replacement, unchanged, "reopening leaves the other project's record as it was")
		})
	}
}

// initializedProject creates the project for directory under root as highbay does.
func initializedProject(t *testing.T, root, directory string) *project.State {
	t.Helper()
	state, err := project.Discover(root, directory)
	require.NoError(t, err)
	lock, err := state.StartLock(t.Context())
	require.NoError(t, err)
	_, err = state.Initialize("owner")
	require.NoError(t, err)
	require.NoError(t, lock.Close())
	return state
}

// TestSettingsHelpExamplesDecode keeps each example `highbay help <kind>`
// prints accepted by that kind's strict loader, so the help cannot drift from
// the settings format.
func TestSettingsHelpExamplesDecode(t *testing.T) {
	example := func(kind string) []byte {
		text := settingsHelp[kind]
		_, after, found := strings.Cut(text, "Example:")
		require.True(t, found, kind)
		return []byte(strings.TrimSpace(after))
	}
	var verification verificationFile
	require.NoError(t, decodeSettings(example("verification"), &verification))
	_, err := verificationConfig(verification, "", "")
	assert.NoError(t, err)
	var promotion promotionFile
	require.NoError(t, decodeSettings(example("promotion"), &promotion))
	assert.NoError(t, validatePromotionFile(promotion))
}

// TestProjectSettingsPersistAndRejectStorageFields proves stopped-server management and startup snapshot behavior.
func TestProjectSettingsPersistAndRejectStorageFields(t *testing.T) {
	dir := isolateServeWorkspace(t)
	file := filepath.Join(t.TempDir(), "verification.json")
	content := `{"candidate_repo":"/candidate.git","candidate_module":".","binaries":{"app":"./cmd/app"},"suite_repo":"/suite.git","suite_commit":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","suite_module":".","suite_command":"./cmd/eval","timeout":"30m"}`
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	require.NoError(t, runProjectSettings("verification", []string{"show"}, &discardOutput{}))
	unknown, err := discoverProject()
	require.NoError(t, err)
	assert.Empty(t, unknown.Record.ID)
	invalid := filepath.Join(t.TempDir(), "invalid.json")
	require.NoError(t, os.WriteFile(invalid, []byte(`{"runs_dir":"unowned"}`), 0o600))
	assert.Error(t, runProjectSettings("verification", []string{"set", invalid}, &discardOutput{}))
	unknown, err = discoverProject()
	require.NoError(t, err)
	assert.Empty(t, unknown.Record.ID, "invalid settings cannot create project state")
	require.NoError(t, runProjectSettings("verification", []string{"set", file}, &discardOutput{}))
	before, err := configureServeWorkspace()
	require.NoError(t, err)
	require.NotNil(t, before.verification)
	assert.Equal(t, "/candidate.git", before.verification.Plan.CandidateRepo)
	assertOutsideDirectory(t, before.verification.RunsDir, dir)
	require.NoError(t, os.WriteFile(file, []byte(`{"runs_dir":"/unowned"}`), 0o600))
	assert.Error(t, runProjectSettings("verification", []string{"set", file}, &discardOutput{}))
	after, err := configureServeWorkspace()
	require.NoError(t, err)
	require.NotNil(t, after.verification)
	assert.Equal(t, before.verification.Plan, after.verification.Plan)
	require.NoError(t, runProjectSettings("verification", []string{"remove"}, &discardOutput{}))
	current, err := configureServeWorkspace()
	require.NoError(t, err)
	assert.Nil(t, current.verification)
	require.NoError(t, runProjectSettings("verification", []string{"show"}, &discardOutput{}))
}

type discardOutput struct{}

func (*discardOutput) Write(p []byte) (int, error) { return len(p), nil }

// TestPromotionSettingsSurviveRestart proves startup-owned target facts and refusal preserve the prior snapshot.
func TestPromotionSettingsSurviveRestart(t *testing.T) {
	isolateServeWorkspace(t)
	release := t.TempDir()
	commit := strings.Repeat("c", 40)
	publish(t, release, commit, map[string]string{"app": "verified binary"})
	file := filepath.Join(t.TempDir(), "promotion.json")
	raw := fmt.Sprintf(`{"release_dir":%q,"binaries":["app"]}`, release)
	require.NoError(t, os.WriteFile(file, []byte(raw), 0o600))
	var output bytes.Buffer
	require.NoError(t, runProjectSettings("promotion", []string{"set", file}, &output))
	assert.Contains(t, output.String(), "next time")
	load := func() map[string]string {
		state, err := fixtureProjectState("")
		require.NoError(t, err)
		config, err := configureProjectWorkspace(state)
		require.NoError(t, err)
		require.NotNil(t, config.promotionTarget)
		opts := fixtureProjectOptions(state, &workflowTeamFixture{})
		opts.PromotionTarget = config.promotionTarget
		cp, err := newControlPlaneFixture(opts)
		require.NoError(t, err)
		artifacts, err := config.promotionTarget.CurrentArtifacts(t.Context(), commit)
		require.NoError(t, err)
		require.NoError(t, cp.Close())
		return artifacts
	}
	before := load()
	assert.Equal(t, digestOf("verified binary"), before["app"])
	// Both fields removed from settings are rejected; no alternate report store can be introduced.
	require.NoError(t, os.WriteFile(file, []byte(strings.TrimSuffix(raw, "}")+`,"report_dir":"/unowned"}`), 0o600))
	assert.Error(t, runProjectSettings("promotion", []string{"set", file}, &output))
	assert.Equal(t, before, load())
	output.Reset()
	require.NoError(t, runProjectSettings("promotion", []string{"show"}, &output))
	assert.Contains(t, output.String(), `"binaries":["app"]`)
	assert.NotContains(t, output.String(), "report_dir")
	require.NoError(t, runProjectSettings("promotion", []string{"remove"}, &output))
	current, err := configureServeWorkspace()
	require.NoError(t, err)
	assert.Nil(t, current.promotionTarget)
}

// TestServeRefusesInvalidStoredSettingsWithRecoveryStep verifies Proof clause 2:
// when a stored verification.json is invalid at server start,
// runWithRuntime(["serve", "-state", ...]) fails with the underlying cause
// first and ends with the recovery step. (Stored promotion.json snapshots
// carrying removed fields are covered by
// TestStoredPromotionSettingsIgnoreRemovedFields.)
func TestServeRefusesInvalidStoredSettingsWithRecoveryStep(t *testing.T) {
	cases := []struct {
		name     string
		kind     string
		content  string
		wantPart string
		wantStep string
	}{
		{
			name:     "invalid stored verification settings",
			kind:     "verification",
			content:  `{"candidate_repo":"/candidate.git","suite_commit":"not-a-commit"}`,
			wantPart: "verification settings are missing",
			wantStep: storedVerificationSettingsStep,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateServeWorkspace(t)
			state, err := fixtureProjectState("")
			require.NoError(t, err)
			require.NoError(t, state.SaveSettings(tc.kind, []byte(tc.content)))
			err = runWithRuntime([]string{"serve", "-state", state.Dir}, io.Discard, testProjectRuntime())
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantPart)
			assert.True(t, strings.HasSuffix(err.Error(), tc.wantStep), "error %q must end with %q", err.Error(), tc.wantStep)
		})
	}
}

// TestStoredPromotionSettingsIgnoreRemovedFields proves a stored
// promotion.json carrying fields a later build removed (suite_id,
// suite_commit) still configures the serve workspace: the snapshot is
// written only by the server into the private state folder. Restoring
// DisallowUnknownFields in decodeStoredSettings makes this fail. The same
// fields in an operator `promotion set` file remain refused.
func TestStoredPromotionSettingsIgnoreRemovedFields(t *testing.T) {
	isolateServeWorkspace(t)
	state, err := fixtureProjectState("")
	require.NoError(t, err)
	content := `{"release_dir":"/rel","suite_id":"orders","suite_commit":"` + strings.Repeat("b", 40) + `","environment":"sim","binaries":["orders"]}`
	require.NoError(t, state.SaveSettings("promotion", []byte(content)))
	ws, err := configureProjectWorkspace(state)
	require.NoError(t, err)
	require.NotNil(t, ws.promotionTarget)
	target, ok := ws.promotionTarget.(*releaseTarget)
	require.True(t, ok)
	assert.Equal(t, "/rel", target.cfg.ReleaseDir)
	assert.Equal(t, []string{"orders"}, target.cfg.Binaries)
}

// TestProjectSettingsRejectsWorkspaceAndRepositoryPaths proves management cannot
// publish builder-editable settings or release inputs, including physical aliases.
func TestProjectSettingsRejectsWorkspaceAndRepositoryPaths(t *testing.T) {
	for _, kind := range []string{"verification", "promotion"} {
		for _, location := range []string{"workspace file", "repository file", "symlink file", "workspace release", "repository release", "symlink release"} {
			if kind == "verification" && strings.HasSuffix(location, "release") {
				continue
			}
			t.Run(kind+"/"+location, func(t *testing.T) {
				isolateServeWorkspace(t)
				repo := newGitRepo(t)
				workspace := filepath.Join(repo, "services", "app")
				require.NoError(t, os.MkdirAll(workspace, 0o700))
				t.Chdir(workspace)
				outside := t.TempDir()
				path := filepath.Join(outside, "settings.json")
				release := filepath.Join(outside, "release")
				switch location {
				case "workspace file":
					path = filepath.Join(workspace, "settings.json")
				case "repository file":
					path = filepath.Join(repo, "settings.json")
				case "symlink file":
					actual := filepath.Join(workspace, "settings.json")
					require.NoError(t, os.Symlink(actual, path))
				case "workspace release":
					release = filepath.Join(workspace, "release")
				case "repository release":
					release = filepath.Join(repo, "release")
				case "symlink release":
					alias := filepath.Join(outside, "alias")
					require.NoError(t, os.Symlink(workspace, alias))
					release = filepath.Join(alias, "release")
				}
				content := `{"candidate_repo":"/c.git","candidate_module":".","binaries":{"app":"./cmd/app"},"suite_repo":"/s.git","suite_commit":"` + strings.Repeat("b", 40) + `","suite_module":".","suite_command":"./cmd/evals","timeout":"30m"}`
				if kind == "promotion" {
					content = `{"release_dir":"` + release + `","binaries":["app"]}`
				}
				require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
				err := runProjectSettings(kind, []string{"set", path}, io.Discard)
				require.ErrorContains(t, err, "must be outside the workspace")
				state, err := discoverProject()
				require.NoError(t, err)
				assert.Empty(t, state.Record.ID, "rejected setup creates no project record")
				_, err = state.ReadSettings(kind)
				assert.ErrorIs(t, err, os.ErrNotExist)
			})
		}
	}
}

// TestProjectStartPreflightPrecedesState proves unavailable platform effects do not create a project.
func TestProjectStartPreflightPrecedesState(t *testing.T) {
	runtime := testProjectRuntime()
	runtime.preflight = func(bool) error { return errors.New("install required platform program") }
	runtime.configRoot = func() (string, error) { t.Fatal("state reached before preflight"); return "", nil }
	assert.ErrorContains(t, runWithRuntime(nil, io.Discard, runtime), "install required platform program")
}

// TestProjectStartPortTakeoverRemovesOnlyFailedTerminal proves the actual bind owns
// availability and a post-check takeover never changes the saved project or port.
func TestProjectStartPortTakeoverRemovesOnlyFailedTerminal(t *testing.T) {
	isolateServeWorkspace(t)
	state, err := fixtureProjectState("")
	require.NoError(t, err)
	port := state.Record.Port
	identity := state.Record.ID
	runtime := testProjectRuntime()
	runtime.preflight = func(bool) error { return nil }
	runtime.startTerminal = func(ctx context.Context, state *project.State) (string, error) {
		// attachOrStartProject's precheck already closed its socket. Another owner now takes it.
		listener, err := net.Listen("tcp", state.Address())
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, listener.Close()) })
		_, err = net.Listen("tcp", state.Address())
		require.Error(t, err, "the server's actual bind fails")
		return "owned-failed-terminal", nil
	}
	runtime.waitTerminal = func(context.Context, string) (bool, error) { return true, nil }
	removed := ""
	runtime.removeTerminal = func(ctx context.Context, id string) error { removed = id; return nil }
	err = runWithRuntime(nil, io.Discard, runtime)
	require.ErrorContains(t, err, "owned-failed-terminal")
	assert.Equal(t, "owned-failed-terminal", removed)
	after, err := discoverProject()
	require.NoError(t, err)
	assert.Equal(t, port, after.Record.Port)
	assert.Equal(t, identity, after.Record.ID)
	_, err = after.ReadRunning()
	assert.ErrorIs(t, err, os.ErrNotExist)
}

// TestProjectStartShowsEndedServerOutput proves a server whose terminal ends while starting
// reports its own last lines, bounded and printable, read before its terminal is removed.
func TestProjectStartShowsEndedServerOutput(t *testing.T) {
	// numbered returns lines "line <n>", filled with dots to width bytes when width is set.
	numbered := func(first, last, width int) []string {
		var lines []string
		for index := first; index <= last; index++ {
			line := fmt.Sprintf("line %d", index)
			lines = append(lines, line+strings.Repeat(".", max(0, width-len(line))))
		}
		return lines
	}
	indent := func(lines []string) string { return "  " + strings.Join(lines, "\n  ") }
	const stopped = "the project server stopped while starting, and its last lines were:\n"
	const fallback = "the project server in Herdr terminal t7 did not start answering: "
	const remedy = " run highbay verification set <file>."
	// The byte cap applies before the ellipsis and indentation are added.
	const keptAccents = (startOutputBytes - len(remedy)) / len("é")
	for _, tc := range []struct {
		name    string
		output  string
		readErr error
		// want is the exact error; wantParts are required parts when the cause varies.
		want      string
		wantParts []string
	}{
		{
			name:   "final error",
			output: "highbay: serving on http://127.0.0.1:1\nhighbay: decode verification settings: unexpected end of JSON input;" + remedy + "\n\n   \n",
			want:   stopped + "  highbay: serving on http://127.0.0.1:1\n  highbay: decode verification settings: unexpected end of JSON input;" + remedy,
		},
		{
			name:   "escape sequences and control characters",
			output: "\x1b[1;31mhighbay:\x1b[0m bad\tsettings\r\n\x1b]0;title\x07\a\x00\x7f\u009b\u202eok\xff\x1b(B\n",
			want:   stopped + "  highbay: bad settings\n  ok",
		},
		{
			name:   "many lines keep the end",
			output: strings.Join(numbered(1, 30, 0), "\n") + "\n",
			want:   stopped + indent(numbered(11, 30, 0)),
		},
		{
			name:   "many long lines keep whole lines at the end",
			output: strings.Join(numbered(1, 25, 250), "\n"),
			want:   stopped + indent(numbered(10, 25, 250)),
		},
		{
			name:   "one long line keeps its end",
			output: strings.Repeat("é", 3000) + remedy,
			want:   stopped + "  …" + strings.Repeat("é", keptAccents) + remedy,
		},
		{
			name:      "unreadable output",
			readErr:   errors.New("read Herdr terminal t7: exit status 1"),
			wantParts: []string{fallback, "\nthe project server's terminal output could not be read: read Herdr terminal t7: exit status 1"},
		},
		{
			name:      "no printable output",
			output:    "\x1b[0m\n \n\t\n",
			wantParts: []string{fallback, "\nthe project server's terminal output could not be read: it showed no printable text"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateServeWorkspace(t)
			runtime := testProjectRuntime()
			runtime.preflight = func(bool) error { return nil }
			runtime.startTerminal = func(context.Context, *project.State) (string, error) { return "t7", nil }
			runtime.waitTerminal = func(context.Context, string) (bool, error) { return true, nil }
			var effects []string
			var readCtx context.Context
			runtime.readTerminal = func(ctx context.Context, id string) (string, error) {
				assert.NoError(t, ctx.Err(), "the read has its own cleanup deadline")
				readCtx = ctx
				effects = append(effects, "read "+id)
				return tc.output, tc.readErr
			}
			runtime.removeTerminal = func(ctx context.Context, id string) error {
				// A read that used up its deadline must not leave the removal without one:
				// the read's context has ended by now and the removal's has not.
				require.NotNil(t, readCtx, "the read comes first")
				assert.Error(t, readCtx.Err(), "the read's deadline ends with the read")
				assert.NoError(t, ctx.Err(), "the removal has its own deadline")
				effects = append(effects, "remove "+id)
				return nil
			}
			err := runWithRuntime(nil, io.Discard, runtime)
			require.Error(t, err)
			if tc.want != "" {
				assert.Equal(t, tc.want, err.Error())
				assert.Less(t, len(err.Error()), len(stopped)+startOutputBytes+startOutputLines*3, "shown lines stay within the bound")
			}
			for _, part := range tc.wantParts {
				assert.Contains(t, err.Error(), part)
			}
			assert.Equal(t, []string{"read t7", "remove t7"}, effects, "read before removal, exactly once")
		})
	}
}

// TestProjectStartLeavesLiveTerminalUnread proves a server that never answered but whose
// terminal is still running is neither read nor removed, and the error names its terminal.
func TestProjectStartLeavesLiveTerminalUnread(t *testing.T) {
	isolateServeWorkspace(t)
	runtime := testProjectRuntime()
	runtime.preflight = func(bool) error { return nil }
	runtime.startTerminal = func(_ context.Context, state *project.State) (string, error) {
		// Published access with no listener makes the readiness probe fail at once.
		return "t7", state.SaveRunning(project.Running{ManagementCredential: strings.Repeat("a", 64)})
	}
	runtime.waitTerminal = func(ctx context.Context, _ string) (bool, error) { <-ctx.Done(); return false, nil }
	runtime.readTerminal = func(context.Context, string) (string, error) {
		t.Error("a live terminal must not be read")
		return "", nil
	}
	runtime.removeTerminal = func(context.Context, string) error {
		t.Error("a live terminal must stay for the user to look at")
		return nil
	}
	err := runWithRuntime(nil, io.Discard, runtime)
	require.ErrorContains(t, err, "the project server in Herdr terminal t7 did not start answering: ")
	assert.NotContains(t, err.Error(), "stopped while starting")
}

// TestProjectStartThatAnswersReadsNothing proves a normal start never reads its terminal.
func TestProjectStartThatAnswersReadsNothing(t *testing.T) {
	t.Chdir(t.TempDir())
	isolateProviderFamilies(t)
	runtime := projectDispatchRuntime(t)
	runtime.readTerminal = func(context.Context, string) (string, error) {
		t.Error("an answering server's terminal must not be read")
		return "", nil
	}
	runtime.removeTerminal = func(context.Context, string) error {
		t.Error("an answering server's terminal must not be removed")
		return nil
	}
	var output bytes.Buffer
	require.NoError(t, runWithRuntime(nil, &output, runtime))
	assert.Contains(t, output.String(), "Highbay is running for")
}

// TestReadProjectTerminalArguments runs an owned hc stand-in, never the real one, to pin
// the exact read arguments and how its reply and failures reach the start error.
func TestReadProjectTerminalArguments(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reply   string
		exit    int
		want    string
		wantErr string
	}{
		{name: "text", reply: `{"complete":true,"how":"history","text":"highbay: first\nhighbay: second"}`, want: "highbay: first\nhighbay: second"},
		{name: "failure", reply: "", exit: 3, wantErr: "read Herdr terminal t7: exit status 3"},
		{name: "not JSON", reply: "not JSON", wantErr: "decode Herdr terminal t7 output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			arguments := filepath.Join(bin, "arguments")
			script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %q\nprintf '%%s' '%s'\nexit %d\n", arguments, tc.reply, tc.exit)
			hc := filepath.Join(bin, "hc")
			require.NoError(t, os.WriteFile(hc, []byte(script), 0o700))
			text, err := readProjectTerminal(t.Context(), "t7", func() (string, error) { return hc, nil })
			if tc.wantErr != "" {
				assert.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.want, text)
			}
			argv, err := os.ReadFile(arguments)
			require.NoError(t, err)
			assert.Equal(t, "read\n--json\n--lines\n20\nt7\n", string(argv))
		})
	}
}

// TestInternalServerTakesOnlyItsStateFolder keeps all configuration in its owning workflow:
// serve's one input is the state folder its launcher found, and every other option is refused.
func TestInternalServerTakesOnlyItsStateFolder(t *testing.T) {
	stateDir, err := parseServeArgs([]string{"-state", "/owned/project-state"})
	require.NoError(t, err)
	assert.Equal(t, "/owned/project-state", stateDir)
	for _, args := range [][]string{nil, {"-state", ""}} {
		_, err := parseServeArgs(args)
		assert.ErrorContains(t, err, "serve requires -state; start the project with highbay", args)
	}
	for _, option := range []string{"-model-provider", "-model-name", "-model-gateway-addr", "-check-timeout", "-principal", "-token", "-addr", "-cards-dir", "-project", "-verification-config", "-promotion-config"} {
		_, err := parseServeArgs([]string{"-state", "/owned/project-state", option, "value"})
		assert.ErrorContains(t, err, "flag provided but not defined", option)
	}
	_, err = parseServeArgs([]string{"-state", "/owned/project-state", "directory"})
	assert.ErrorContains(t, err, "unexpected arguments")
}

// TestServeReadsOnlyItsStateFolder starts the real serve entry from a working directory that
// belongs to no project, with a runtime whose configuration folder must never be asked for:
// the server publishes its management record in exactly the folder named by -state.
func TestServeReadsOnlyItsStateFolder(t *testing.T) {
	isolateServeWorkspace(t)
	isolateProviderFamilies(t)
	state, err := fixtureProjectState("")
	require.NoError(t, err)
	t.Chdir(t.TempDir())
	runtime := testProjectRuntime()
	// The team stand-ins reach no folder, so the configuration folder stays unreachable.
	runtime.teamDependencies = func(ctx context.Context, _ []string) (project.TeamDependencies, error) {
		return fixtureTeam(ctx), nil
	}
	runtime.configRoot = func() (string, error) {
		t.Error("serve must not resolve a configuration folder")
		return "", errors.New("configuration folder is not available to serve")
	}
	done := make(chan error, 1)
	go func() { done <- runWithRuntime([]string{"serve", "-state", state.Dir}, io.Discard, runtime) }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	running, err := waitForRunning(ctx, state)
	require.NoError(t, err)
	assert.Len(t, running.ManagementCredential, 64)
	require.NoError(t, projectClient(state).Stop(ctx))
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("serve did not stop")
	}
}

// TestServeStopsIdleAndReopensTheProject runs the real serve command twice
// against the same project state. Idle shutdown withdraws the old credentials
// and releases both the listener and the stored project's writer lock.
func TestServeStopsIdleAndReopensTheProject(t *testing.T) {
	isolateServeWorkspace(t)
	isolateProviderFamilies(t)
	state, err := fixtureProjectState("")
	require.NoError(t, err)
	runtime := testProjectRuntime()
	runtime.idleWindow = time.Second
	runtime.teamDependencies = func(ctx context.Context, _ []string) (project.TeamDependencies, error) {
		return fixtureTeam(ctx), nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()

	start := func() (<-chan error, project.Running) {
		done := make(chan error, 1)
		go func() { done <- runWithRuntime([]string{"serve", "-state", state.Dir}, io.Discard, runtime) }()
		running, err := waitForRunning(ctx, state)
		require.NoError(t, err)
		_, err = confirmProject(ctx, state, projectClient(state))
		require.NoError(t, err)
		return done, running
	}
	done, before := start()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("idle serve did not return")
	}
	_, err = state.ReadRunning()
	require.ErrorIs(t, err, os.ErrNotExist)

	done, after := start()
	assert.NotEqual(t, before.ManagementCredential, after.ManagementCredential)
	link, err := projectClient(state).BrowserLink(ctx)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(link.URL, state.Origin()+"/views#link="))
	require.NoError(t, projectClient(state).Stop(ctx))
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("reopened server did not stop")
	}
}

// TestMissingBrowserOpenerFailsBeforeProjectCreation checks the production preflight
// with an empty owned executable search path, without invoking any program.
func TestMissingBrowserOpenerFailsBeforeProjectCreation(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	runtime := productionProjectRuntime()
	runtime.configRoot = func() (string, error) { t.Fatal("state must remain untouched"); return "", nil }
	var output bytes.Buffer
	err := runWithRuntime(nil, &output, runtime)
	opener := "xdg-open"
	if runtimepkg.GOOS == "darwin" {
		opener = "open"
	}
	require.ErrorContains(t, err, opener+" is required to open Highbay views")
	assert.Empty(t, output.String(), "never print a browser link on setup failure")
}

// TestReadinessStopsOnAnyReceivedHTTPResponse proves credentials are never resent
// after a response, including redirects, refusals, and malformed identity bodies.
func TestReadinessStopsOnAnyReceivedHTTPResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"wrong project", http.StatusOK, `{"project_id":"another-project","directory":"/another","owner":"another","build":"` + strings.Repeat("a", 64) + `","version":"(devel)"}`},
		{"unauthorized", http.StatusUnauthorized, `{"message":"refused"}`},
		{"not found", http.StatusNotFound, "not found"},
		{"non JSON", http.StatusOK, "not JSON"},
		{"redirect", http.StatusFound, "redirect"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateServeWorkspace(t)
			state, err := fixtureProjectState("")
			require.NoError(t, err)
			var probes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				probes.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Location", "/redirected")
				w.WriteHeader(tc.status)
				_, err := io.WriteString(w, tc.body)
				assert.NoError(t, err)
			}))
			t.Cleanup(server.Close)
			state.Record.Port = server.Listener.Addr().(*net.TCPAddr).Port
			require.NoError(t, state.SaveRunning(project.Running{ManagementCredential: strings.Repeat("a", 64)}))
			client := projectClient(state)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, err = confirmProject(ctx, state, client)
			require.Error(t, err)
			assert.EqualValues(t, 1, probes.Load(), "no redirect or retry may resend the credential")
			assert.NoError(t, ctx.Err(), "a reply ends polling before the deadline")
		})
	}
}

// TestReadinessDoesNotResendAfterConnectionFailure bounds credential transmission.
func TestReadinessDoesNotResendAfterConnectionFailure(t *testing.T) {
	isolateServeWorkspace(t)
	state, err := fixtureProjectState("")
	require.NoError(t, err)
	probes := 0
	client := &genproject.Client{IdentityEndpoint: func(context.Context, any) (any, error) {
		probes++
		if probes == 1 {
			return nil, goahttp.ErrRequestError("project", "identity", &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED})
		}
		return &genproject.ProjectIdentity{ProjectID: state.Record.ID, Directory: state.Record.Directory, Owner: state.Record.Owner}, nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err = confirmProject(ctx, state, client)
	require.Error(t, err)
	assert.Equal(t, 1, probes)
}

// TestRuntimeRootsAreIndependent verifies local work and project management
// retain each runtime's injected root even when the test environment changes.
func TestRuntimeRootsAreIndependent(t *testing.T) {
	workspace := t.TempDir()
	t.Chdir(workspace)
	firstRoot, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	secondRoot, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	runtimes := []projectRuntime{testProjectRuntimeAt(firstRoot), testProjectRuntimeAt(secondRoot)}
	t.Setenv("HIGHBAY_TEST_USER_CONFIG_DIR", t.TempDir())
	input := filepath.Join(t.TempDir(), "verification.json")
	content := `{"candidate_repo":"/candidate.git","candidate_module":".","binaries":{"app":"./cmd/app"},"suite_repo":"/suite.git","suite_commit":"` + strings.Repeat("b", 40) + `","suite_module":".","suite_command":"./cmd/evals","timeout":"30m"}`
	require.NoError(t, os.WriteFile(input, []byte(content), 0o600))
	var identities []string
	for index, runtime := range runtimes {
		expected := []string{firstRoot, secondRoot}[index]
		evaluation, err := runtime.localEvalWorkDir(workspace)
		require.NoError(t, err)
		staging, err := runtime.localInitWorkDir(workspace)
		require.NoError(t, err)
		for _, work := range []string{evaluation, staging} {
			assert.True(t, strings.HasPrefix(work, expected+string(os.PathSeparator)), work)
		}
		require.NoError(t, runtime.settings("verification", []string{"set", input}, io.Discard))
		state, err := runtime.discover()
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(state.Dir, expected+string(os.PathSeparator)))
		assert.NotEmpty(t, state.Record.ID)
		identities = append(identities, state.Record.ID)
		raw, err := state.ReadSettings("verification")
		require.NoError(t, err)
		assert.Contains(t, string(raw), "/candidate.git")
	}
	assert.NotEqual(t, identities[0], identities[1])
}

// TestServeWrapsReplacedWorkspaceWithNonDestructiveMoveStep proves that when a
// previously initialized workspace no longer matches workspace.json (whether
// recreated empty or on a different filesystem volume), serve fails closed
// without deleting project state and names the exact state folder to move
// aside.
func TestServeWrapsReplacedWorkspaceWithNonDestructiveMoveStep(t *testing.T) {
	cases := []struct {
		name        string
		setup       func(t *testing.T, workspace string, oldDev, oldIno uint64) string
		wantContain string
	}{
		{
			name: "recreated_empty_folder",
			setup: func(t *testing.T, workspace string, oldDev, oldIno uint64) string {
				// Rename the original aside so its inode stays allocated and
				// Linux ext4 cannot reuse it for the newly created folder.
				require.NoError(t, os.Rename(workspace, workspace+"-original"))
				require.NoError(t, os.Mkdir(workspace, 0o700))
				return fmt.Sprintf(
					`{"dir":".","token":"0123456789abcdef0123456789abcdef","in_place":true,"ws_dev":%d,"ws_ino":%d}`,
					oldDev,
					oldIno,
				)
			},
			wantContain: "no longer matches the directory Highbay initialized",
		},
		{
			name: "different_filesystem_volume",
			setup: func(t *testing.T, _ string, oldDev, oldIno uint64) string {
				return fmt.Sprintf(
					`{"dir":".","volume_id":"apfs:ffffffffffffffffffffffffffffffff","token":"0123456789abcdef0123456789abcdef","in_place":true,"ws_dev":%d,"ws_ino":%d}`,
					oldDev,
					oldIno,
				)
			},
			wantContain: "different filesystem volume",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			require.NoError(t, os.Chmod(root, 0o700))
			parent, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			workspace := filepath.Join(parent, "jarvis")
			require.NoError(t, os.Mkdir(workspace, 0o700))

			state := initializedProject(t, root, workspace)
			info, err := os.Lstat(workspace)
			require.NoError(t, err)
			st := info.Sys().(*syscall.Stat_t)
			require.NoError(t, os.MkdirAll(state.CardsDir(), 0o700))
			raw := tc.setup(t, workspace, uint64(st.Dev), st.Ino)
			require.NoError(t, os.WriteFile(filepath.Join(state.CardsDir(), "workspace.json"), []byte(raw), 0o600))

			runtime := testProjectRuntimeAt(root)
			runtime.listen = func(string, string) (net.Listener, error) {
				return nil, errors.New("serveUntilStopped unexpectedly started listening")
			}
			runtime.teamDependencies = func(context.Context, []string) (project.TeamDependencies, error) {
				return fixtureTeamDependencies(state), nil
			}
			_, err = runtime.serveUntilStopped(state, "/installed/highbay", serverHandoff{}, nil, nil)
			require.ErrorIs(t, err, controlplane.ErrWorkspaceReplaced)
			assert.Contains(t, err.Error(), tc.wantContain)
			assert.Contains(t, err.Error(), "restore the original folder")
			assert.Contains(t, err.Error(), fmt.Sprintf("move %q out of %q", state.Dir, filepath.Dir(state.Dir)))
			assert.Contains(t, err.Error(), "run highbay in "+state.Record.Directory+" again to start a fresh project")
			assert.FileExists(t, filepath.Join(state.Dir, "project.json"), "startup must never delete saved state")
		})
	}
}
