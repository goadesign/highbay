// This file supplies a test process for checks that need a controlled Go
// verdict. Git, operation ownership, and process supervision still run normally.
package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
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

// newFakeCheckGo installs a test-only Go command for this test's check helper.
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
	script := "#!/bin/sh\nexec " + shellQuote(self) + " check-go " + shellQuote(srv.URL) + " \"$@\"\n"
	require.NoError(t, os.WriteFile(path, []byte(script), 0o700))
	t.Setenv(testGoExecutableEnv, path)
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

// runFakeCheckGo observes a real child process's argv, environment, and cwd.
func runFakeCheckGo(endpoint string, args []string) error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	tmp, err := os.Readlink(os.Getenv("TMPDIR"))
	if err != nil {
		return err
	}
	raw, err := json.Marshal(checkGoCommand{Args: args, Env: os.Environ(), Dir: dir, Tmp: tmp})
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: time.Minute}
	response, err := client.Post(endpoint, "application/json", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	defer response.Body.Close()
	var result checkGoResult
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return err
	}
	if _, err := io.WriteString(os.Stderr, result.Stderr); err != nil {
		return err
	}
	if _, err := io.WriteString(os.Stdout, result.Stdout); err != nil {
		return err
	}
	os.Exit(result.ExitCode)
	return nil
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

// testGoToolchain uses the developer's Go for real local tests and a
// controlled command only when the test explicitly installed that fixture.
// Like the command's resolver, it reports a go env read the operation's end
// stopped by wrapping ctx.Err(), as RunCheckHelper requires; a failure go env
// reports itself stays that failure.
func testGoToolchain(ctx context.Context) (CheckGo, error) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		return CheckGo{}, err
	}
	var values map[string]string
	keys := []string{"GOCACHE", "GOMODCACHE", "GOPROXY", "GOSUMDB", "GOPRIVATE", "GONOPROXY", "GONOSUMDB"}
	cmd := exec.CommandContext(ctx, goBin, append([]string{"env", "-json"}, keys...)...)
	// os/exec reports a kill by the context as "signal: killed", not as
	// ctx.Err(), so killed records it. Wait returns only after Cancel does.
	killed := false
	cmd.Cancel = func() error {
		err := cmd.Process.Kill()
		killed = err == nil
		return err
	}
	output, err := cmd.Output()
	if err != nil {
		// os/exec returns the context's error itself when it ended before Start.
		if killed || errors.Is(err, context.Canceled) {
			return CheckGo{}, fmt.Errorf("read the local Go settings: %w", ctx.Err())
		}
		return CheckGo{}, err
	}
	if err := json.Unmarshal(output, &values); err != nil {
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
// check helper highbay serve would start as `highbay check-run`.
func testCheckHelper(t testing.TB) CheckHelper {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	return func() *exec.Cmd { return exec.Command(self, "check-run") }
}

// newCheckTestServer mounts NewHTTPHandler with the check helper and bearer auth.
func newCheckTestServer(t *testing.T, opts Options) checkClients {
	t.Helper()
	opts.CardsDir = filepath.Join(realTempDir(t), "cards")
	opts.CheckHelper = testCheckHelper(t)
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

// openCheckCP opens a server using the check helper without registering cleanup.
func openCheckCP(t *testing.T, cardsDir, workspace string) *ControlPlane {
	t.Helper()
	cp, err := newControlPlaneFixture(Options{
		CardsDir: cardsDir, WorkspaceDir: workspace, Team: testTeamBinding(),
		CheckHelper: testCheckHelper(t), CheckTimeout: 30 * time.Second,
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
