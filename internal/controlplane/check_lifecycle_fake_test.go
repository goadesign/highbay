// This file supplies a test process for checks that need a controlled Go
// verdict. Git, operation ownership, and process supervision still run normally.
package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhttpclient "github.com/goadesign/highbay/gen/http/highbay/client"
	genmcpclient "github.com/goadesign/highbay/gen/jsonrpc/mcp_highbay/client"
	genmcphighbay "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
)

type (
	// checkGoCommand is the real invocation observed by the fixture process.
	checkGoCommand struct {
		Args, Env []string
		Dir       string
		// Tmp is where the TMPDIR link pointed while the command ran: the
		// operation's tmp folder, beside its src.
		Tmp string
	}

	// checkGoResult is the result the fixture process writes to its streams.
	checkGoResult struct {
		Stdout, Stderr string
		ExitCode       int
	}

	// fakeCheckGo supplies verdicts while the real helper supervises commands.
	fakeCheckGo struct {
		// command is the script that runs as Go for the helpers checkHelper
		// starts.
		command  string
		mu       sync.Mutex
		commands []checkGoCommand
		onRun    func(*checkGoCommand) (string, string, int)
		// onTelemetry supplies an optional failure for private home setup.
		onTelemetry func(*checkGoCommand) (string, string, int)
		beforeRun   func(context.Context, string)
		stopCh      chan struct{}
	}

	// checkClients bundles a test server's ControlPlane and HTTP/MCP clients.
	checkClients struct {
		cp            *ControlPlane
		workingFolder string
		httpClient    *genhighbay.Client
		mcpClient     *genmcphighbay.Client
	}
)

const testGoExecutableEnv = "HIGHBAY_CHECK_TEST_GO"

// newFakeCheckGo starts a test-only Go command. The check helpers its
// checkHelper starts run it; the developer's Go stays the Go of every other
// helper.
func newFakeCheckGo(t *testing.T) *fakeCheckGo {
	t.Helper()
	state := &fakeCheckGo{stopCh: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(state.handle))
	t.Cleanup(func() {
		close(state.stopCh)
		srv.Close()
	})
	self, err := os.Executable()
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "check-go")
	shellQuote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
	// The fake command completes its response and output before exiting. The
	// helper runs Go with its own environment, so the script sets the race
	// options itself.
	script := "#!/bin/sh\nGORACE=" + shellQuote(raceOptionsWithoutExitPause()) + " exec " +
		shellQuote(self) + " check-go " + shellQuote(srv.URL) + " \"$@\"\n"
	require.NoError(t, os.WriteFile(path, []byte(script), 0o700))
	state.command = path
	return state
}

// handle records the Go command before applying the test's response.
func (f *fakeCheckGo) handle(w http.ResponseWriter, r *http.Request) {
	var command checkGoCommand
	if err := json.NewDecoder(r.Body).Decode(&command); err != nil || len(command.Args) == 0 {
		http.Error(w, "expected a Go command", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.commands = append(f.commands, command)
	before, run := f.beforeRun, f.onRun
	if command.Args[0] == "telemetry" {
		run = f.onTelemetry
	}
	f.mu.Unlock()
	if before != nil {
		before(r.Context(), command.Args[0])
	}
	var result checkGoResult
	if run != nil {
		result.Stdout, result.Stderr, result.ExitCode = run(&command)
	}
	if err := json.NewEncoder(w).Encode(result); err != nil {
		return
	}
}

// runFakeCheckGo reports the child process's argv, environment, and cwd. It
// closes the controller response and writes the output before returning its exit code.
func runFakeCheckGo(endpoint string, args []string) (int, error) {
	dir, err := os.Getwd()
	if err != nil {
		return 0, err
	}
	tmp, err := filepath.EvalSymlinks(os.Getenv("TMPDIR"))
	if err != nil {
		return 0, err
	}
	raw, err := json.Marshal(checkGoCommand{Args: args, Env: os.Environ(), Dir: dir, Tmp: tmp})
	if err != nil {
		return 0, err
	}
	client := &http.Client{Timeout: time.Minute}
	defer client.CloseIdleConnections()
	response, err := client.Post(endpoint, "application/json", bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	var result checkGoResult
	decodeErr := json.NewDecoder(response.Body).Decode(&result)
	if err := errors.Join(decodeErr, response.Body.Close()); err != nil {
		return 0, err
	}
	if _, err := io.WriteString(os.Stderr, result.Stderr); err != nil {
		return 0, err
	}
	if _, err := io.WriteString(os.Stdout, result.Stdout); err != nil {
		return 0, err
	}
	return result.ExitCode, nil
}

// source returns the operation-owned source, even for manifest-only commands.
func (c *checkGoCommand) source() string {
	return filepath.Join(filepath.Dir(c.Tmp), "src")
}

// recorded returns the commands observed so far in request order.
func (f *fakeCheckGo) recorded() []checkGoCommand {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]checkGoCommand(nil), f.commands...)
}

// reset removes the completed commands before the next assertion.
func (f *fakeCheckGo) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commands = nil
}

// setOnRun supplies the result for commands started after this call.
func (f *fakeCheckGo) setOnRun(run func(*checkGoCommand) (string, string, int)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onRun = run
}

// setBeforeRun lets a test hold one Go step until cancellation is observed.
func (f *fakeCheckGo) setBeforeRun(before func(context.Context, string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.beforeRun = before
}

// checkHelper starts check helpers that run f as their Go, with env added to
// each helper's own environment, as testCheckHelper does.
func (f *fakeCheckGo) checkHelper(t testing.TB, env ...string) CheckHelper {
	t.Helper()
	return goCheckHelper(t, f.command, env...)
}

// testGoToolchain uses the developer's Go for real local tests and a
// controlled command only when the helper's environment names one, as
// goCheckHelper's helpers do. It reads the settings with ReadGoEnv, as the
// command's resolver does, so a read the operation's end stopped wraps its
// cause.
func testGoToolchain(ctx context.Context) (CheckGo, error) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		return CheckGo{}, err
	}
	keys := []string{"GOCACHE", "GOMODCACHE", "GOPROXY", "GOSUMDB", "GOPRIVATE", "GONOPROXY", "GONOSUMDB"}
	values, err := ReadGoEnv(ctx, os.Environ(), keys)
	if err != nil {
		return CheckGo{}, err
	}
	if fake := os.Getenv(testGoExecutableEnv); fake != "" {
		goBin = fake
	}
	env := []string{"GOENV=off", "GOWORK=off", "GOTOOLCHAIN=local"}
	for _, key := range keys[:2] {
		env = append(env, key+"="+values[key])
	}
	var resolve []string
	for _, key := range keys[2:] {
		resolve = append(resolve, key+"="+values[key])
	}
	return CheckGo{Executable: goBin, Path: os.Getenv("PATH"), Env: env, ResolveEnv: resolve}, nil
}

// testCheckHelper starts this test binary in TestMain's check-run role, the
// check helper highbay serve would start as `highbay check-run`. env holds
// KEY=value settings added to each helper's own environment, such as the
// check-run role's test settings, so tests that run in parallel never share
// one.
func testCheckHelper(t testing.TB, env ...string) CheckHelper {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	reports := checkHelperRaceReports(t)
	return func() *exec.Cmd {
		cmd := checkRunCommand(self, checkRaceOptions(reports))
		cmd.Env = append(cmd.Env, env...)
		return cmd
	}
}

// goCheckHelper starts testCheckHelper's helpers with goCommand as their Go,
// named in each helper's own environment beside env.
func goCheckHelper(t testing.TB, goCommand string, env ...string) CheckHelper {
	t.Helper()
	return testCheckHelper(t, append([]string{testGoExecutableEnv + "=" + goCommand}, env...)...)
}

// checkRunCommand starts the test binary at self in TestMain's check-run role.
// The helper writes its result and finishes its cleanup before it exits, and
// the server waits for that exit, so the helper skips the race detector's
// pause after a successful exit.
func checkRunCommand(self, raceOptions string) *exec.Cmd {
	cmd := exec.Command(self, "check-run")
	cmd.Env = append(os.Environ(), "GORACE="+raceOptions)
	return cmd
}

// checkHelperRaceReports gives the launching test its own diagnostic
// directory. Go writes a report there even if the helper returns a result
// that the project server can use.
func checkHelperRaceReports(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() {
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Errorf("read check helper race directory: %v", err)
			return
		}
		for _, file := range files {
			report, err := os.ReadFile(filepath.Join(dir, file.Name()))
			if err != nil {
				t.Errorf("read check helper race report %s: %v", file.Name(), err)
				continue
			}
			t.Errorf("check helper race report %s:\n%s", file.Name(), report)
		}
	})
	return dir
}

// checkRaceOptions keeps the caller's settings and puts the check child's
// race output in the launching test's directory.
func checkRaceOptions(dir string) string {
	return raceOptionsWithoutExitPause() + " log_path=" + strconv.Quote(filepath.Join(dir, "race"))
}

// raceOptionsWithoutExitPause returns the test's GORACE options with
// atexit_sleep_ms=0 added, for test-binary children that finish their work
// before exiting. A race-built binary otherwise sleeps one second when it
// exits with status 0. A detected race is still reported with the caller's
// configured exit behavior.
func raceOptionsWithoutExitPause() string {
	return strings.TrimSpace(os.Getenv("GORACE") + " atexit_sleep_ms=0")
}

// newCheckTestServer mounts NewHTTPHandler with helper and bearer auth.
func newCheckTestServer(t *testing.T, opts Options, helper CheckHelper) checkClients {
	t.Helper()
	opts.CardsDir = filepath.Join(realTempDir(t), "cards")
	opts.CheckHelper = helper
	opts.CheckTimeout = 30 * time.Second
	cp := newControlPlane(t, opts)
	working := readCheckBuilderFixture(t, cp)
	srv := httptest.NewServer(NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{
		"generation-token": {ID: "alice@example.com"},
	})))
	t.Cleanup(srv.Close)
	origin, err := url.Parse(srv.URL)
	require.NoError(t, err)
	doer := generationDoer{client: srv.Client()}
	httpT := genhttpclient.NewClient(origin.Scheme, origin.Host, doer, goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	mcpT := genmcpclient.NewClient(origin.Scheme, origin.Host, doer, goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	httpC := &genhighbay.Client{
		CheckProjectEndpoint:       httpT.CheckProject(),
		UpdateDependenciesEndpoint: httpT.UpdateDependencies(),
		ReadCheckOutputEndpoint:    httpT.ReadCheckOutput(),
	}
	mcpC := &genmcphighbay.Client{ToolsCallEndpoint: mcpT.ToolsCall(), ToolsListEndpoint: mcpT.ToolsList()}
	return checkClients{cp: cp, workingFolder: working, httpClient: httpC, mcpClient: mcpC}
}

// readCheckBuilderFixture seeds a saved open build, creates its real numbered
// builder copy, and reads the assignment through the production GetBuilderAssignment
// owner. Recovery-only fixtures do not call it.
func readCheckBuilderFixture(t *testing.T, cp *ControlPlane) string {
	t.Helper()
	workspace := cp.currentWorkspaceDir()
	prepareCheckProjectFixture(t, workspace)
	card := buildableChange(t, cp, "check-builder")
	roles := buildRolesBuilderAndTestWriter
	if cp.storedEvaluator() {
		roles = buildRolesBuilderOnly
	}
	saved := fixtureOpenBuild(t, cp, card, roles)
	cp.mu.Lock()
	err := cp.cards.saveOpenBuild(saved)
	cp.mu.Unlock()
	require.NoError(t, err)
	makeBuildFixtureBuilderCopy(t, cp)
	assignment, err := getBuilderMaterial(cp, asCaller("alice@example.com", CallerBuilder))
	require.NoError(t, err)
	return assignment.WorkingFolder
}

// prepareCheckProjectFixture commits the trusted fixture tree before Build
// makes its copy. The minimal eval module supplies the real starter layout for
// written-test fixtures; stored-evaluator tests retain their existing modules.
func prepareCheckProjectFixture(t *testing.T, workspace string) {
	t.Helper()
	if !hasEnclosingGitMarker(workspace) {
		if _, err := os.Stat(filepath.Join(workspace, "eval", "go.mod")); os.IsNotExist(err) {
			writeTree(t, workspace, map[string]string{
				"eval/go.mod": "module example.com/shop/eval\n\ngo 1.24\n",
			})
		} else {
			require.NoError(t, err)
		}
		ensureBuildFixtureRepository(t, workspace)
		return
	}
	repo := productionBuildGit(t, workspace, "rev-parse", "--show-toplevel")
	for _, setting := range []struct{ name, value string }{
		{"user.name", "Build Tester"}, {"user.email", "build@example.com"},
		{"commit.gpgsign", "false"}, {"core.hooksPath", "/dev/null"}, {"core.fsmonitor", "false"},
	} {
		runGitForTest(t, repo, "config", setting.name, setting.value)
	}
	if _, err := os.Stat(filepath.Join(workspace, "eval", "go.mod")); os.IsNotExist(err) {
		writeTree(t, workspace, map[string]string{
			"eval/go.mod": "module example.com/shop/eval\n\ngo 1.24\n",
		})
	} else {
		require.NoError(t, err)
	}
	var files []string
	err := filepath.WalkDir(repo, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == repo {
			return nil
		}
		if entry.IsDir() {
			if entry.Name() == ".git" || strings.HasPrefix(entry.Name(), ".highbay") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(repo, name)
		if err != nil {
			return err
		}
		files = append(files, rel)
		return nil
	})
	require.NoError(t, err)
	runGitForTest(t, repo, append([]string{"add", "--"}, files...)...)
	staged := exec.CommandContext(t.Context(), "git", "-C", repo, "diff", "--cached", "--quiet")
	if err := staged.Run(); err != nil {
		var exit *exec.ExitError
		require.ErrorAs(t, err, &exit)
		require.Equal(t, 1, exit.ExitCode())
		runGitForTest(t, repo, "commit", "--quiet", "-m", "Save the check fixture")
	}
}

// openCheckCP opens a server using helper without registering cleanup.
func openCheckCP(t *testing.T, cardsDir, workspace string, helper CheckHelper) *ControlPlane {
	t.Helper()
	cp, err := newControlPlaneFixture(Options{
		CardsDir: cardsDir, WorkspaceDir: workspace, Team: testTeamBinding(),
		CheckHelper: helper, CheckTimeout: 30 * time.Second,
	})
	require.NoError(t, err)
	return cp
}

// newShopModule creates a single-module Go workspace in a symlink-resolved TempDir.
func newShopModule(t *testing.T, extra map[string]string) string {
	t.Helper()
	workspace := realTempDir(t)
	files := map[string]string{
		"go.mod":       "module example.com/shop\n\ngo 1.24\n",
		"shop_test.go": "package shop\n",
	}
	for k, v := range extra {
		files[k] = v
	}
	writeTree(t, workspace, files)
	return workspace
}

// callMCPTool invokes name over MCP JSON-RPC and decodes its structured result.
func callMCPTool[T any](
	t *testing.T, mcpClient *genmcphighbay.Client, name, args string, decode func([]byte) (T, error),
) T {
	t.Helper()
	call, err := mcpClient.ToolsCall(t.Context(), &genmcphighbay.ToolsCallPayload{
		Name:      name,
		Arguments: json.RawMessage(args),
	})
	require.NoError(t, err)
	complete, ok := call.Outcome.AsComplete()
	require.True(t, ok)
	require.False(t, complete.IsError != nil && *complete.IsError, "%+v", complete.Content)
	res, err := decode(complete.StructuredContent)
	require.NoError(t, err)
	return res
}

// assertFileContent asserts that path exists and holds want.
func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if assert.NoError(t, err) {
		assert.Equal(t, want, string(got))
	}
}

// dirEntryNames returns the entry names inside dir.
func dirEntryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}
