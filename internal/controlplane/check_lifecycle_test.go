// This file checks native Go execution through real isolated working copies
// and the check helper's normal service entrypoints.
package controlplane

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genmcphighbay "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lifecycleWaitTimeout bounds the time one lifecycle fixture waits for a command.
const lifecycleWaitTimeout = 15 * time.Second

// TestStudioToolsReportUnverifiedCleanup checks the MCP response after Go
// exits while the check's temporary files cannot be verified removed.
func TestStudioToolsReportUnverifiedCleanup(t *testing.T) {
	const originalChecksum = "original fixture checksum\n"
	cases := []struct {
		name, fault, tool, report string
		goExit                    int
	}{
		{"missing receipt", checkScratchFaultReceiptRemoved, checkToolProject, "The project check passed.", 0},
		{"moved directory", checkScratchFaultMoved, checkToolProject, "The project check passed.", 0},
		{"replacement directory", checkScratchFaultReplaced, checkToolProject, "The project check did not pass.", 1},
		{"removal refused", checkScratchFaultOwnerRemoved, checkToolProject, "The project check passed.", 0},
		{"Studio proposal", checkScratchFaultMoved, checkToolDependencies, "No Studio dependency changes were applied by this operation.", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkGo := newFakeCheckGo(t)
			checkGo.setOnRun(func(cmd *checkGoCommand) (string, string, int) {
				if cmd.Args[0] == "test" {
					return "finished fixture tests\n", "", tc.goExit
				}
				if tc.tool == checkToolDependencies && len(cmd.Args) > 1 && cmd.Args[0] == "list" && cmd.Args[1] == "-mod=mod" {
					assert.NoError(t, os.WriteFile(filepath.Join(cmd.Dir, "go.sum"), []byte("proposed checksum\n"), 0o600))
					return "resolved fixture manifests\n", "", 0
				}
				return "", "", 0
			})
			start := checkGo.checkHelper(t)
			project := newShopModule(t, map[string]string{"go.sum": originalChecksum})
			clients := newCheckTestServer(t, Options{WorkspaceDir: project}, func() *exec.Cmd {
				cmd := start()
				cmd.Env = append(cmd.Env, checkHelperScratchFaultEnv+"="+tc.fault)
				return cmd
			})
			before := mustOpenBuildFile(t, clients.cp)
			result, err := clients.mcpClient.ToolsCall(t.Context(), &genmcphighbay.ToolsCallPayload{
				Name: tc.tool, Arguments: json.RawMessage(`{}`),
			})
			opDir := onlyOperationDir(t, filepath.Dir(clients.cp.checkWorkDir))
			opID := filepath.Base(opDir)
			commands := checkGo.recorded()
			require.NotEmpty(t, commands)
			scratch := filepath.Dir(commands[0].Tmp)
			if scratch == opDir {
				t.Skip("the test host has no short executable directory on the data volume")
			}
			require.Equal(t, checkScratchLeaf(opID), filepath.Base(scratch))
			t.Cleanup(func() {
				assert.NoError(t, os.RemoveAll(scratch))
				assert.NoError(t, os.RemoveAll(scratch+checkScratchMovedSuffix))
			})

			require.NoError(t, err)
			complete, ok := result.Outcome.AsComplete()
			require.True(t, ok)
			require.NotNil(t, complete.IsError)
			require.True(t, *complete.IsError)
			require.NotEmpty(t, complete.Content)
			require.NotNil(t, complete.Content[0].Text)
			message := *complete.Content[0].Text
			assert.Contains(t, message, tc.report)
			assert.Contains(t, message, "could not verify removal")
			assert.Contains(t, message, fmt.Sprintf("read_check_output(op_id: %q)", opID))
			assert.Contains(t, message, "fresh")
			assert.NotContains(t, message, scratch)
			assert.NotContains(t, message, checkScratchFault)
			assert.Empty(t, complete.StructuredContent)

			after := mustOpenBuildFile(t, clients.cp)
			assert.Equal(t, before.BaseGeneration, after.BaseGeneration)
			assert.Nil(t, after.PendingBaseGen)
			assert.Equal(t, before.Slices, after.Slices)
			assertFileContent(t, filepath.Join(clients.workingFolder, "go.sum"), originalChecksum)
			if tc.fault == checkScratchFaultOwnerRemoved {
				assert.NoFileExists(t, filepath.Join(scratch, checkScratchOwner))
				assert.DirExists(t, filepath.Join(scratch, "src"))
				assert.FileExists(t, filepath.Join(opDir, checkHeldFile))
			}
			output, err := clients.httpClient.ReadCheckOutput(t.Context(), &genhighbay.ReadCheckOutputPayload{OpID: &opID})
			require.NoError(t, err)
			if tc.tool == checkToolDependencies {
				assert.Contains(t, output.Text, "resolved fixture manifests")
			} else {
				assert.Contains(t, output.Text, "finished fixture tests")
			}
		})
	}
}

// TestStudioCheckWithoutHelperResultReportsNoVerdict covers a helper that
// exits before reporting any conclusion about the assigned Go module.
func TestStudioCheckWithoutHelperResultReportsNoVerdict(t *testing.T) {
	clients := newCheckTestServer(t, Options{WorkspaceDir: newShopModule(t, nil)}, func() *exec.Cmd {
		return exec.Command("true")
	})
	before := mustOpenBuildFile(t, clients.cp)
	result, err := clients.mcpClient.ToolsCall(t.Context(), &genmcphighbay.ToolsCallPayload{
		Name: checkToolProject, Arguments: json.RawMessage(`{}`),
	})
	require.NoError(t, err)
	complete, ok := result.Outcome.AsComplete()
	require.True(t, ok)
	require.NotNil(t, complete.IsError)
	require.True(t, *complete.IsError)
	require.NotEmpty(t, complete.Content)
	require.NotNil(t, complete.Content[0].Text)
	assert.Contains(t, *complete.Content[0].Text, "ended without a result")
	assert.NotContains(t, *complete.Content[0].Text, "passed")
	assert.Empty(t, complete.StructuredContent)
	assert.Equal(t, before.Slices, mustOpenBuildFile(t, clients.cp).Slices)
}

// TestCheckProjectLifecycle checks that Go runs on private files. The owner can
// read the saved failure output and a test's writes do not reach its working copy.
func TestCheckProjectLifecycle(t *testing.T) {
	goFixture := newFakeCheckGo(t)
	t.Setenv("HIGHBAY_OPERATOR_SECRET", "private operator value")
	t.Setenv("GOPROXY", "file:///private-test-proxy")
	moduleCache, buildCache := t.TempDir(), t.TempDir()
	t.Setenv("GOMODCACHE", moduleCache)
	t.Setenv("GOCACHE", buildCache)
	project := newShopModule(t, nil)
	clients := newCheckTestServer(t, Options{WorkspaceDir: project}, goFixture.checkHelper(t))
	const failure = "first failure line\n"
	const ending = "last failure line\n"
	goFixture.setOnRun(func(cmd *checkGoCommand) (string, string, int) {
		assert.Contains(t, cmd.Env, "GOMODCACHE="+moduleCache)
		assert.Contains(t, cmd.Env, "GOCACHE="+buildCache)
		if cmd.Args[0] != "test" {
			assert.Contains(t, cmd.Env, "GOPROXY=file:///private-test-proxy")
			return "", "", 0
		}
		assert.Contains(t, cmd.Env, "GOPROXY=off")
		assert.NotContains(t, cmd.Env, "HIGHBAY_OPERATOR_SECRET=private operator value")
		assert.Equal(t, cmd.source(), cmd.Dir)
		assert.NoError(t, os.WriteFile(filepath.Join(cmd.Dir, "scratch-test-write"), []byte("test"), 0o600))
		return failure + strings.Repeat("x\n", maxCheckMessageBytes) + ending, "", 1
	})
	result, err := clients.httpClient.CheckProject(t.Context())
	require.NoError(t, err)
	assert.False(t, requireCheckCompleted(t, result).Passed)
	var output strings.Builder
	input := &genhighbay.ReadCheckOutputPayload{OpID: &result.OpID}
	for range 4 {
		page, err := clients.httpClient.ReadCheckOutput(t.Context(), input)
		require.NoError(t, err)
		output.WriteString(page.Text)
		if page.NextCursor == nil {
			break
		}
		input = &genhighbay.ReadCheckOutputPayload{Cursor: page.NextCursor}
	}
	assert.Contains(t, output.String(), failure)
	assert.Contains(t, output.String(), ending)
	assert.NoFileExists(t, filepath.Join(clients.workingFolder, "scratch-test-write"))
	assert.NoFileExists(t, filepath.Join(project, "scratch-test-write"))
	commands := goFixture.recorded()
	require.Len(t, commands, 3)
	assert.NoDirExists(t, commands[0].source())
	assert.Equal(t, []string{"telemetry", "off"}, commands[0].Args)
	assert.Equal(t, []string{"list", "test"}, []string{commands[1].Args[0], commands[2].Args[0]})
}

// TestCheckProjectKeepsPrivateGoSetupFailure proves an initialization error
// stops module work and leaves the server's saved output readable.
func TestCheckProjectKeepsPrivateGoSetupFailure(t *testing.T) {
	goFixture := newFakeCheckGo(t)
	const diagnostic = "Go could not write the telemetry setting"
	goFixture.mu.Lock()
	goFixture.onTelemetry = func(*checkGoCommand) (string, string, int) {
		return "", diagnostic, 1
	}
	goFixture.mu.Unlock()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GOPROXY", "file:///developer-module-proxy")
	clients := newCheckTestServer(t, Options{WorkspaceDir: newShopModule(t, nil)}, goFixture.checkHelper(t))

	_, err := clients.httpClient.CheckProject(t.Context())
	require.ErrorContains(t, err, "disable Go telemetry in the check's private home")
	dir := onlyOperationDir(t, filepath.Dir(clients.cp.checkWorkDir))
	commands := goFixture.recorded()
	require.Len(t, commands, 1)
	setup := commands[0]
	privateHome := filepath.Join(filepath.Dir(setup.Tmp), "home")
	assert.Equal(t, []string{"telemetry", "off"}, setup.Args)
	assert.Equal(t, filepath.Dir(setup.Tmp), setup.Dir)
	assert.Contains(t, setup.Env, "HOME="+privateHome)
	assert.Contains(t, setup.Env, "GOPROXY=off")
	assert.NotContains(t, setup.Env, "XDG_CONFIG_HOME="+os.Getenv("XDG_CONFIG_HOME"))
	assert.NoDirExists(t, privateHome)
	output, err := clients.httpClient.ReadCheckOutput(t.Context(), &genhighbay.ReadCheckOutputPayload{
		OpID: new(filepath.Base(dir)),
	})
	require.NoError(t, err)
	assert.Contains(t, output.Text, diagnostic)
}

// TestUpdateDependenciesLifecycle keeps partial changes in the disposable
// source when Go cannot resolve a Studio slice's dependencies.
func TestUpdateDependenciesLifecycle(t *testing.T) {
	t.Parallel()
	goFixture := newFakeCheckGo(t)
	const before = "existing-checksum\n"
	project := newShopModule(t, map[string]string{"go.sum": before})
	clients := newCheckTestServer(t, Options{WorkspaceDir: project}, goFixture.checkHelper(t))
	manifest, err := os.ReadFile(filepath.Join(clients.workingFolder, "go.mod"))
	require.NoError(t, err)
	goFixture.setOnRun(func(cmd *checkGoCommand) (string, string, int) {
		assert.Equal(t, []string{"list", "-mod=mod", "-deps", "-test", `-f={{""}}`, ".", "./services/shop/..."}, cmd.Args)
		assert.Equal(t, cmd.source(), cmd.Dir)
		assert.NoError(t, os.WriteFile(filepath.Join(cmd.Dir, "go.mod"), []byte("module example.com/partial\n"), 0o600))
		assert.NoError(t, os.WriteFile(filepath.Join(cmd.Dir, "go.sum"), []byte("partial-checksum\n"), 0o600))
		return "", "example.com/shop/dependency: missing package\n", 1
	})
	result, err := clients.httpClient.UpdateDependencies(t.Context())
	require.NoError(t, err)
	assert.Empty(t, result.FilesWritten)
	assert.Contains(t, result.Message, "example.com/shop/dependency: missing package")
	for _, folder := range []string{clients.workingFolder, project} {
		assertFileContent(t, filepath.Join(folder, "go.mod"), string(manifest))
		assertFileContent(t, filepath.Join(folder, "go.sum"), before)
	}
}

// TestUpdateDependenciesRefusesLocalReplacementOutsideSource verifies that a
// Builder cannot resolve a manifest that reads files outside the copied source.
func TestUpdateDependenciesRefusesLocalReplacementOutsideSource(t *testing.T) {
	t.Parallel()
	goFixture := newFakeCheckGo(t)
	project := newShopModule(t, nil)
	clients := newCheckTestServer(t, Options{WorkspaceDir: project}, goFixture.checkHelper(t))
	base := mustOpenBuildFile(t, clients.cp).CurrentBaseCommit()
	const manifest = "module example.com/shop\n\ngo 1.24\n\nreplace example.com/shared => ../shared\n"
	writeTree(t, clients.workingFolder, map[string]string{"go.mod": manifest})

	result, err := clients.httpClient.UpdateDependencies(t.Context())
	require.NoError(t, err)
	const refusal = "local replacement for example.com/shared points outside the check source"
	assert.Contains(t, result.Message, refusal)
	assert.NotContains(t, result.Message, "Call it again.")
	assert.Empty(t, result.FilesWritten)
	assert.Zero(t, len(goFixture.recorded()), "the refused manifest never reaches module resolution")
	assertFileContent(t, filepath.Join(clients.workingFolder, "go.mod"), manifest)
	assert.Equal(t, base, mustOpenBuildFile(t, clients.cp).CurrentBaseCommit())
	output, err := clients.httpClient.ReadCheckOutput(t.Context(), &genhighbay.ReadCheckOutputPayload{OpID: &result.OpID})
	require.NoError(t, err)
	assert.Contains(t, output.Text, refusal)
}

// TestCheckOperationsConcurrentIsolation gives simultaneous checks separate
// writable sources, even though both commands use the same developer cache.
func TestCheckOperationsConcurrentIsolation(t *testing.T) {
	t.Parallel()
	goFixture := newFakeCheckGo(t)
	first := newCheckTestServer(t, Options{WorkspaceDir: newShopModule(t, nil)}, goFixture.checkHelper(t))
	second := newCheckTestServer(t, Options{WorkspaceDir: newShopModule(t, nil)}, goFixture.checkHelper(t))
	dirs := make(chan string, 2)
	release := make(chan struct{})
	goFixture.setOnRun(func(cmd *checkGoCommand) (string, string, int) {
		if cmd.Args[0] == "test" {
			dirs <- cmd.Dir
			select {
			case <-release:
			case <-goFixture.stopCh:
			}
		}
		return "", "", 0
	})
	ctx, cancel := context.WithTimeout(t.Context(), lifecycleWaitTimeout)
	defer cancel()
	var checks sync.WaitGroup
	for _, clients := range []checkClients{first, second} {
		checks.Go(func() {
			_, err := clients.httpClient.CheckProject(ctx)
			assert.NoError(t, err)
		})
	}
	var sources []string
	for range 2 {
		select {
		case name := <-dirs:
			sources = append(sources, name)
		case <-ctx.Done():
			close(release)
			t.Fatal("both checks did not reach Go")
		}
	}
	close(release)
	checks.Wait()
	assert.NotEqual(t, sources[0], sources[1])
}

// TestNativeCheckRequiresDeclaredTool reports where to install a missing host
// command before running a Go-selected test that requires it.
func TestNativeCheckRequiresDeclaredTool(t *testing.T) {
	t.Parallel()
	goFixture := newFakeCheckGo(t)
	const test = `package shop
import ("os/exec"; "testing")
func TestNeedsTool(t *testing.T) {
 _, err := exec.LookPath("highbay-test-uninstalled-tool")
 if err != nil {
  t.Fatal(err)
 }
}
`
	project := newShopModule(t, map[string]string{"shop_test.go": test})
	clients := newCheckTestServer(t, Options{WorkspaceDir: project}, goFixture.checkHelper(t))
	goFixture.setOnRun(func(cmd *checkGoCommand) (string, string, int) {
		assert.Equal(t, "list", cmd.Args[0], "missing host tool must prevent the test command")
		return fmt.Sprintf("highbay-check-test-file\t%q\t%q\n", cmd.Dir, "shop_test.go"), "", 0
	})
	_, err := clients.httpClient.CheckProject(t.Context())
	require.ErrorContains(t, err, "install highbay-test-uninstalled-tool on the host tool path for shop_test.go")
}
