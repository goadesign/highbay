// This file exercises the end-to-end check_project, update_dependencies, and
// read_check_output lifecycle through the public ControlPlane service and
// generated HTTP/MCP handlers using the scripted fake docker executable in
// check_lifecycle_fake_test.go.
package controlplane

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genmcphighbay "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
)

// pinnedCheck holds the retained state from a CheckProject call whose rm failed.
type pinnedCheck struct {
	// cp is the open ControlPlane that ran the pinned check.
	cp *ControlPlane
	// name and opDir identify the unremoved container and retained directory.
	name, opDir string
}

// lifecycleWaitTimeout bounds synchronization waits in concurrent lifecycle tests
// so a regression that ends a request early fails promptly instead of hanging.
const lifecycleWaitTimeout = 15 * time.Second

// TestCheckFailuresReturnReadableOutput verifies that both tools expose their
// saved output ID through HTTP and MCP on engine and cleanup failures, while
// preserving named HTTP statuses and directories pinned by containers.
func TestCheckFailuresReturnReadableOutput(t *testing.T) {
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	idPattern := regexp.MustCompile(`read_check_output\(op_id: "([0-9a-f]{32})"\)`)
	output := "output before cleanup failed\n" + strings.Repeat("x", maxCheckMessageBytes) + "\nlast saved output\n"
	for _, tool := range []string{"check_project", "update_dependencies"} {
		for _, transport := range []string{"http", "mcp"} {
			for _, failure := range []struct {
				name, message string
				status        int
			}{
				{"container_cleanup", "daemon blocked removal", http.StatusInternalServerError},
				{"unavailable", "needs a local Docker engine", http.StatusServiceUnavailable},
				{"unprocessable", "no Go module", http.StatusUnprocessableEntity},
			} {
				t.Run(tool+"/"+transport+"/"+failure.name, func(t *testing.T) {
					t.Setenv("DOCKER_HOST", daemon.hostURI)
					workspace := newShopModule(t, nil)
					clients := newCheckTestServer(t, Options{WorkspaceDir: workspace})
					if failure.name == "unprocessable" {
						require.NoError(t, os.Remove(filepath.Join(clients.workingFolder, "go.mod")))
						require.NoError(t, os.Remove(filepath.Join(clients.workingFolder, "eval", "go.mod")))
					}
					if failure.name == "unavailable" {
						t.Setenv("DOCKER_HOST", "tcp://remote.example.test:2375")
					}
					var pinned atomic.Value
					daemon.setOnStart(func(c *recordedContainer) (string, string, int) {
						pinned.Store(c.Name)
						daemon.setFailRemove(c.Name, true)
						return output, "", 0
					})
					// Let the server's existing shutdown recovery remove a pinned
					// container after the assertions finish.
					t.Cleanup(func() {
						if name, ok := pinned.Load().(string); ok {
							daemon.setFailRemove(name, false)
						}
					})
					var message string
					if transport == "http" {
						route := "/workspace/check"
						if tool == "update_dependencies" {
							route = "/workspace/dependencies"
						}
						req := httptest.NewRequest(http.MethodPost, route, nil)
						req.Header.Set("Authorization", "Bearer generation-token-builder")
						response := httptest.NewRecorder()
						NewHTTPHandler(clients.cp, workflowAuthenticator(map[string]Principal{
							"generation-token": {ID: "alice@example.com"},
						})).ServeHTTP(response, req)
						require.Equal(t, failure.status, response.Code)
						var body goahttp.ErrorResponse
						require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
						message = body.Message
						if failure.name != "container_cleanup" {
							assert.Equal(t, failure.name, body.Name)
							assert.False(t, body.Fault)
						}
					} else {
						call, err := clients.mcpClient.ToolsCall(t.Context(), &genmcphighbay.ToolsCallPayload{
							Name: tool, Arguments: json.RawMessage(`{}`),
						})
						require.NoError(t, err)
						complete, ok := call.Outcome.AsComplete()
						require.True(t, ok)
						require.NotNil(t, complete.IsError)
						require.True(t, *complete.IsError)
						require.Len(t, complete.Content, 1)
						require.NotNil(t, complete.Content[0].Text)
						message = *complete.Content[0].Text
					}
					assert.Contains(t, message, failure.message)
					assert.Contains(t, message, "output may be incomplete")
					match := idPattern.FindStringSubmatch(message)
					require.Len(t, match, 2, message)
					opID := match[1]
					var saved strings.Builder
					payload := &genhighbay.ReadCheckOutputPayload{OpID: new(opID)}
					for pages := 0; ; pages++ {
						require.Less(t, pages, 3, "saved output must finish within three pages")
						var page *genhighbay.CheckOutputPage
						if transport == "http" {
							var err error
							page, err = clients.httpClient.ReadCheckOutput(t.Context(), payload)
							require.NoError(t, err)
						} else {
							args, err := genhighbay.EncodeReadCheckOutputPayload(payload)
							require.NoError(t, err)
							page = callMCPTool(t, clients.mcpClient, "read_check_output", string(args), genhighbay.DecodeCheckOutputPage)
						}
						saved.WriteString(page.Text)
						if page.NextCursor == nil {
							break
						}
						payload = &genhighbay.ReadCheckOutputPayload{Cursor: page.NextCursor}
					}
					assert.Contains(t, saved.String(), "==> modules:")
					opDir := filepath.Join(clients.cp.checkWorkDir, opID)
					if failure.name == "container_cleanup" {
						name, ok := pinned.Load().(string)
						require.True(t, ok)
						assert.Contains(t, saved.String(), output)
						assert.DirExists(t, filepath.Join(opDir, "src"))
						assert.Equal(t, []ownedContainer{{Name: name, State: stateCreationAnswered}}, readOwnerRecord(t, opDir).Containers)
						assert.Equal(t, 1, daemon.removeCount(name))
					} else {
						assert.NoDirExists(t, filepath.Join(opDir, "src"))
					}
				})
			}
		}
	}
}

// TestCheckProjectLifecycle follows a Builder's check from Docker context
// resolution through dependency preparation, offline testing, and output
// pagination. It verifies that the check leaves live files untouched and that
// a restarted server reuses the saved assignment and retained module cache.
func TestCheckProjectLifecycle(t *testing.T) {
	ctx := t.Context()
	dockerBin := installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(dockerBin), "context_endpoint.txt"), []byte(daemon.serverURL+"\n"), 0o600))
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("HIGHBAY_OPERATOR_SECRET", "must-not-leak-to-docker")

	project := newShopModule(t, map[string]string{
		".gitignore":                  "/.highbay/\n",
		"services/shop/shop.go":       "package shop\n",
		"eval/eval_test.go":           "package eval\n",
		"eval/go.sum":                 "test-writer-checksums\n",
		"reports/public-fixture.json": "public fixture\n",
	})
	moduleCache := newCheckModuleCache(t)
	runsDir := realTempDir(t)
	proxyDir := newCheckModuleCache(t)
	require.NoError(t, os.Chmod(proxyDir, 0o755))
	goProxy := []string{
		"GOPROXY=file://" + proxyDir + "|https://proxy.example.test,direct",
		"GOPRIVATE=example.com/*", "GONOPROXY=none", "GONOSUMDB=example.com/*",
	}
	containerProxy := slices.Clone(goProxy)
	containerProxy[0] = "GOPROXY=file:///highbay-goproxy/0|https://proxy.example.test,direct"
	clients := newCheckTestServer(t, Options{
		WorkspaceDir: project, CheckModuleCacheDir: moduleCache, GoProxyEnv: goProxy, RunsDir: runsDir,
		WrittenTestRuns: &WrittenTestRuns{ReportDir: realTempDir(t), Timeout: time.Minute},
	})
	workspace := clients.workingFolder
	// Keep the slice open across repeated working-tree checks.
	const liveService = "package shop\n\nconst Version = 2\n"
	writeTree(t, workspace, map[string]string{
		"services/shop/shop.go":  liveService,
		".highbay/cards/c1.json": "{}\n",
	})

	tools, err := clients.mcpClient.ToolsList(ctx, &genmcphighbay.ToolsListPayload{})
	require.NoError(t, err)
	for _, want := range []string{"check_project", "update_dependencies", "read_check_output"} {
		assert.True(t, slices.ContainsFunc(tools.Tools, func(ti *genmcphighbay.ToolInfo) bool {
			return ti.Name == want
		}), want)
	}

	// The server and Builder tools stay available with a misconfigured
	// proxy. Even a pipe fallback cannot send the module name elsewhere.
	_, err = clients.httpClient.CheckProject(ctx)
	require.ErrorContains(t, err, "GOPROXY file entry")
	assert.ErrorContains(t, err, "0700 or 0500")
	assert.NotContains(t, err.Error(), proxyDir)
	assert.NotContains(t, err.Error(), "proxy.example.test")
	assert.Empty(t, daemon.createdContainers())
	require.NoError(t, os.Chmod(proxyDir, 0o700))

	targets := []string{".", "./services/shop/..."}
	downloadArgs := append([]string{"list", "-deps", "-test", `-f={{""}}`}, targets...)
	hostArgs := append([]string{"list", "-mod=readonly", "-deps", "-test", `-f={{""}}`}, targets...)
	resolveArgs := append([]string{"list", "-mod=mod", "-deps", "-test", `-f={{""}}`}, targets...)
	testArgs := append([]string{"test"}, targets...)
	marker := "shop-cached"
	var failDownload, failTest atomic.Bool
	daemon.setOnStart(func(c *recordedContainer) (string, string, int) {
		srcMount, modMount := findMount(t, c, c.WorkDir), findMount(t, c, containerModCache)
		assert.Equal(t, moduleCache, modMount.Source)
		work := findMount(t, c, containerWork).Source
		assert.Equal(t, filepath.Dir(srcMount.Source), filepath.Dir(work))
		assert.Subset(t, c.Env, []string{"HOME=/work", "TMPDIR=/work/tmp", "GOCACHE=/work/gocache", "GOPATH=/work/gopath"})
		assert.False(t, findMount(t, c, containerWork).ReadOnly)
		assert.NoFileExists(t, filepath.Join(srcMount.Source, ".git", "HEAD"))
		assert.NoFileExists(t, filepath.Join(srcMount.Source, ".highbay", "cards", "c1.json"))
		assert.FileExists(t, filepath.Join(srcMount.Source, "shop_test.go"))
		assert.Equal(t, "/src", c.WorkDir)

		assert.NotContains(t, c.Env, goProxy[0])
		if c.Network == "bridge" {
			local := findMount(t, c, "/highbay-goproxy/0")
			assert.Equal(t, proxyDir, local.Source)
			assert.True(t, local.ReadOnly)
			assert.True(t, local.NonRecursive)
			assert.Subset(t, c.Env, containerProxy)
		} else {
			for _, mount := range c.Mounts {
				assert.NotEqual(t, proxyDir, mount.Source)
			}
		}
		switch {
		case slices.Equal(c.Args, resolveArgs):
			assert.Equal(t, "bridge", c.Network)
			assert.False(t, srcMount.ReadOnly)
			failDownload.Store(false)
			return "dependencies resolved\n", "", 0
		case len(c.Args) > 0 && c.Args[0] == "list":
			assert.Equal(t, "bridge", c.Network)
			assert.True(t, srcMount.ReadOnly)
			assert.False(t, modMount.ReadOnly)
			if failDownload.Load() {
				// An empty template prevents package names from displacing
				// the earlier dependency diagnostic in the bounded message.
				stdout := ""
				if !slices.Contains(c.Args, `-f={{""}}`) {
					stdout = strings.Repeat("example.com/shop/dependency\n", 1500)
				}
				return stdout, "go: updates to go.mod needed; to update it:\n\tgo mod tidy\n", 1
			}
			assert.NoError(t, os.WriteFile(filepath.Join(modMount.Source, marker), []byte("ok"), 0o600))
			return "prepared " + marker + "\n", "", 0
		default:
			assert.Equal(t, testArgs, c.Args)
			assert.Equal(t, "none", c.Network)
			assert.False(t, srcMount.ReadOnly)
			assert.True(t, modMount.ReadOnly)
			assert.Contains(t, c.Env, "GOPROXY=off")
			assert.NotContains(t, c.Env, "GOPRIVATE=example.com/*")
			assert.FileExists(t, filepath.Join(modMount.Source, marker))
			assertFileContent(t, filepath.Join(srcMount.Source, "reports", "public-fixture.json"), "public fixture\n")
			assertFileContent(t, filepath.Join(srcMount.Source, "services", "shop", "shop.go"), liveService)
			assert.NoError(t, os.WriteFile(filepath.Join(srcMount.Source, "test_scratch.tmp"), []byte("ephemeral"), 0o600))
			assert.NoError(t, os.WriteFile(filepath.Join(srcMount.Source, "reports", "public-fixture.json"), []byte("mutated\n"), 0o600))
			if failTest.Load() {
				return strings.Repeat("log-✓-", 3200) + strings.Repeat("\xff", 6000) + "\n--- FAIL: TestShopScenario (0.01s)\n", "", 1
			}
			return "ok  \t" + c.WorkDir + "\n", "", 0
		}
	})

	// 1. Check the assigned service and shared package on both build targets,
	// then run tests offline in scratch without modifying either live tree.
	res := callMCPTool(t, clients.mcpClient, "check_project", `{}`, genhighbay.DecodeCheckProjectResult)
	completed := requireCheckCompleted(t, res)
	require.True(t, completed.Passed, completed.Message)
	assert.Contains(t, completed.Message, "tested 1 module(s): .. Left test module eval out")
	assert.Equal(t, int64(1), daemon.pulls.Load())
	assert.GreaterOrEqual(t, daemon.contextInspects.Load(), int64(1))
	created := daemon.createdContainers()
	require.Len(t, created, 3)
	for i, want := range [][]string{downloadArgs, hostArgs, testArgs} {
		assert.Equal(t, want, created[i].Args)
		assert.True(t, created[i].Removed)
	}
	assert.NoFileExists(t, filepath.Join(workspace, "test_scratch.tmp"))
	assertFileContent(t, filepath.Join(workspace, "reports", "public-fixture.json"), "public fixture\n")
	assertFileContent(t, filepath.Join(project, "reports", "public-fixture.json"), "public fixture\n")
	assert.ElementsMatch(t, []string{outputFile, outputMetaFile, ownerFile}, dirEntryNames(t, filepath.Join(clients.cp.checkWorkDir, res.OpID)))
	assert.FileExists(t, filepath.Join(moduleCache, marker))
	assert.NotEqual(t, findMount(t, &created[0], containerWork).Source, findMount(t, &created[2], containerWork).Source)
	saved, err := clients.httpClient.ReadCheckOutput(ctx, &genhighbay.ReadCheckOutputPayload{OpID: new(res.OpID)})
	require.NoError(t, err)
	assert.Contains(t, saved.Text, "note: Left test module eval out (tests belong to the test writer)\n")

	// 2. A dependency preparation failure skips testing. The Builder can
	// resolve dependencies and check again on the same server.
	daemon.resetContainers()
	failDownload.Store(true)
	resDownloadFail, err := clients.httpClient.CheckProject(ctx)
	require.NoError(t, err)
	failedDownload := requireCheckCompleted(t, resDownloadFail)
	assert.False(t, failedDownload.Passed)
	assert.Contains(t, failedDownload.Message, "Dependencies for . could not be prepared (go list exited 1)")
	assert.Contains(t, failedDownload.Message, "call update_dependencies and check again")
	assert.Contains(t, failedDownload.Message, "go: updates to go.mod needed; to update it:")
	assert.NotContains(t, failedDownload.Message, "example.com/shop/dependency")
	assert.Equal(t, int64(1), daemon.pulls.Load())
	assert.GreaterOrEqual(t, daemon.contextInspects.Load(), int64(2))
	require.Len(t, daemon.createdContainers(), 1)

	repair := callMCPTool(t, clients.mcpClient, "update_dependencies", `{}`, genhighbay.DecodeUpdateDependenciesResult)
	assert.Empty(t, repair.FilesWritten)
	assert.False(t, failDownload.Load())
	created = daemon.createdContainers()
	require.Len(t, created, 3)
	assert.Equal(t, resolveArgs, created[1].Args)
	assert.Equal(t, resolveArgs, created[2].Args)
	assertFileContent(t, filepath.Join(workspace, "eval", "go.sum"), "test-writer-checksums\n")

	// 3. A long test failure stays within the tool message and page limits,
	// preserving valid runes and replacing invalid bytes.
	daemon.resetContainers()
	failTest.Store(true)
	resTestFail := callMCPTool(t, clients.mcpClient, "check_project", `{}`, genhighbay.DecodeCheckProjectResult)
	failedTest := requireCheckCompleted(t, resTestFail)
	assert.False(t, failedTest.Passed)
	assert.LessOrEqual(t, len(failedTest.Message), maxCheckMessageBytes)
	assert.True(t, utf8.ValidString(failedTest.Message))
	assert.Contains(t, failedTest.Message, ". failed: go test exited 1.")
	assert.Contains(t, failedTest.Message, "\uFFFD")
	assert.Contains(t, failedTest.Message, "--- FAIL: TestShopScenario")

	var combined strings.Builder
	payload := &genhighbay.ReadCheckOutputPayload{OpID: new(resTestFail.OpID)}
	for pages := 1; ; pages++ {
		require.LessOrEqual(t, pages, 4, "saved output must finish within four pages")
		args, err := genhighbay.EncodeReadCheckOutputPayload(payload)
		require.NoError(t, err)
		page := callMCPTool(t, clients.mcpClient, "read_check_output", string(args), genhighbay.DecodeCheckOutputPage)
		assert.LessOrEqual(t, len(page.Text), maxCheckMessageBytes)
		assert.True(t, utf8.ValidString(page.Text))
		combined.WriteString(page.Text)
		assert.Zero(t, page.DroppedBytes)
		if page.NextCursor == nil {
			assert.GreaterOrEqual(t, pages, 3)
			assert.Equal(t, int64(combined.Len()-2*6000), page.CapturedBytes)
			break
		}
		if payload.Cursor != nil {
			require.NotEqual(t, *payload.Cursor, *page.NextCursor)
		}
		payload = &genhighbay.ReadCheckOutputPayload{Cursor: page.NextCursor}
	}
	assert.Contains(t, combined.String(), "==> modules: ., eval")
	assert.Contains(t, combined.String(), strings.Repeat("log-✓-", 3200))
	assert.Contains(t, combined.String(), "--- FAIL: TestShopScenario (0.01s)")

	httpPage, err := clients.httpClient.ReadCheckOutput(ctx, &genhighbay.ReadCheckOutputPayload{OpID: new(resTestFail.OpID)})
	require.NoError(t, err)
	assert.LessOrEqual(t, len(httpPage.Text), maxCheckMessageBytes)
	assert.NotEmpty(t, httpPage.Text)

	// 4. Reopen the same assignment and rerun using the retained module cache.
	require.NoError(t, clients.cp.Close())
	assert.FileExists(t, filepath.Join(moduleCache, marker))
	reopened, err := newControlPlaneFixture(Options{
		Team: testTeamBinding(), CardsDir: clients.cp.cards.dir,
		WorkspaceDir: project, CheckModuleCacheDir: moduleCache, GoProxyEnv: goProxy, RunsDir: runsDir,
		Checker: clients.cp.checker, CheckHelper: testCheckHelper(t), CheckTimeout: 30 * time.Second,
		WrittenTestRuns: &WrittenTestRuns{ReportDir: realTempDir(t), Timeout: time.Minute},
		BuildCacheDir:   clients.cp.buildCacheDir,
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
	failTest.Store(false)
	restarted, err := reopened.CheckProject(WithPrincipal(ctx, Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder}))
	require.NoError(t, err)
	restartedCheck := requireCheckCompleted(t, restarted)
	assert.True(t, restartedCheck.Passed, restartedCheck.Message)
	assert.DirExists(t, moduleCache)
}

// TestUpdateDependenciesLifecycle verifies additive resolution in the assigned
// module, isolation from the test writer's manifests and an enclosing go.work,
// and the required empty result when there is nothing safe to publish.
func TestUpdateDependenciesLifecycle(t *testing.T) {
	ctx := t.Context()
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)

	t.Run("failed_slice_resolution_leaves_every_manifest_untouched", func(t *testing.T) {
		project := newShopModule(t, map[string]string{
			"go.sum":        "root-checksums\n",
			"eval/go.sum":   "test-writer-checksums\n",
			"nested/go.mod": "module example.com/shop/nested\n\ngo 1.24\n",
			"nested/go.sum": "nested-checksums\n",
		})
		clients := newCheckTestServer(t, Options{
			WorkspaceDir:    project,
			RunsDir:         realTempDir(t),
			WrittenTestRuns: &WrittenTestRuns{ReportDir: realTempDir(t), Timeout: time.Minute},
			GoProxyEnv:      []string{"GOPROXY=https://proxy.example.test"},
		})
		workspace := clients.workingFolder
		daemon.resetContainers()
		daemon.setOnStart(func(c *recordedContainer) (string, string, int) {
			srcMount := findMount(t, c, "/src")
			assert.Equal(t, "/src", c.WorkDir)
			assert.Equal(t, "bridge", c.Network)
			assert.False(t, srcMount.ReadOnly)
			assert.False(t, findMount(t, c, containerModCache).ReadOnly)
			assert.Contains(t, c.Env, "GOPROXY=https://proxy.example.test")
			assert.Equal(t, []string{"list", "-mod=mod", "-deps", "-test", `-f={{""}}`, ".", "./services/shop/..."}, c.Args)
			assert.NoError(t, os.WriteFile(filepath.Join(srcMount.Source, "go.sum"), []byte("partial-resolution\n"), 0o644))
			assert.NoError(t, os.WriteFile(filepath.Join(srcMount.Source, "eval", "go.sum"), []byte("changed-in-scratch\n"), 0o644))
			return "", "example.com/shop/dependency: missing package\n", 1
		})

		res := callMCPTool(t, clients.mcpClient, "update_dependencies", `{}`, genhighbay.DecodeUpdateDependenciesResult)
		assert.Empty(t, res.FilesWritten)
		assert.Contains(t, res.Message, "go resolve failed for . (exit 1); its files were not written.")
		assert.Contains(t, res.Message, "example.com/shop/dependency: missing package")
		assert.Contains(t, res.Message, "Left test module eval out (tests belong to the test writer).")
		assert.Len(t, daemon.createdContainers(), 1)
		for _, folder := range []string{workspace, project} {
			assertFileContent(t, filepath.Join(folder, "go.sum"), "root-checksums\n")
			assertFileContent(t, filepath.Join(folder, "eval", "go.sum"), "test-writer-checksums\n")
			assertFileContent(t, filepath.Join(folder, "nested", "go.sum"), "nested-checksums\n")
		}
	})

	t.Run("enclosing_grant_with_gowork_resolves_only_the_slice_module", func(t *testing.T) {
		projectGrant := filepath.Join(realTempDir(t), "shared checkout")
		require.NoError(t, os.Mkdir(projectGrant, 0o700))
		runGitForTest(t, projectGrant, "init", "-q")
		project := filepath.Join(projectGrant, "services", "shop")
		const workFile = "go 1.24\n\nuse ./services/shop\n"
		const sibling = "module example.com/shared\n\ngo 1.24\n"
		writeTree(t, projectGrant, map[string]string{
			"go.work":                workFile,
			"services/shared/go.mod": sibling,
			"services/shop/go.mod":   "module example.com/shop\n\ngo 1.24\n",
			"services/shop/go.sum":   "initial-checksums\n",
			"services/shop/main.go":  "package main\n",
		})
		clients := newCheckTestServer(t, Options{WorkspaceDir: project})
		_, workspace, grant, err := builderSlotCopyFolder(ctx, project, 0)
		require.NoError(t, err)
		daemon.resetContainers()
		daemon.setOnStart(func(c *recordedContainer) (string, string, int) {
			srcMount := findMount(t, c, "/src")
			assert.Equal(t, "bridge", c.Network)
			assert.False(t, srcMount.ReadOnly)
			assert.Equal(t, "/src/services/shop", c.WorkDir)
			assert.Contains(t, c.Env, "GOWORK=off")
			assert.Equal(t, []string{"list", "-mod=mod", "-deps", "-test", `-f={{""}}`, ".", "./services/shop/..."}, c.Args)
			assertFileContent(t, filepath.Join(srcMount.Source, "services", "shop", "go.sum"), "initial-checksums\n")
			assertFileContent(t, filepath.Join(srcMount.Source, "services", "shared", "go.mod"), sibling)
			assert.NoError(t, os.WriteFile(filepath.Join(srcMount.Source, "go.work.sum"), []byte("scratch-work-sum\n"), 0o644))
			return "", "", 0
		})

		res, err := clients.httpClient.UpdateDependencies(ctx)
		require.NoError(t, err)
		assert.Empty(t, res.FilesWritten)
		assert.Contains(t, res.Message, "No go.mod or go.sum needed changes.")
		assert.Len(t, daemon.createdContainers(), 2, "only the slice module runs on Linux and the verification host target")
		assertFileContent(t, filepath.Join(workspace, "go.sum"), "initial-checksums\n")
		assertFileContent(t, filepath.Join(project, "go.sum"), "initial-checksums\n")
		for _, root := range []string{grant, projectGrant} {
			assertFileContent(t, filepath.Join(root, "go.work"), workFile)
			assert.NoFileExists(t, filepath.Join(root, "go.work.sum"))
		}
	})

	// Direct callers use the same required-array contract as the generated
	// codecs when resolution changes nothing or an editor wins a write.
	for _, tc := range []struct {
		name string
		edit bool
	}{
		{name: "direct_no_change"},
		{name: "direct_refused_write", edit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder})
			project := newShopModule(t, nil)
			clients := newCheckTestServer(t, Options{WorkspaceDir: project})
			workspace := clients.workingFolder
			liveManifest := filepath.Join(workspace, "go.mod")
			before, err := os.ReadFile(liveManifest)
			require.NoError(t, err)
			daemon.setOnStart(func(c *recordedContainer) (string, string, int) {
				if tc.edit {
					copied := findMount(t, c, "/src")
					assert.NoError(t, os.WriteFile(filepath.Join(copied.Source, "go.mod"),
						[]byte(string(before)+"\n// resolved\n"), 0o600))
					assert.NoError(t, os.WriteFile(liveManifest,
						[]byte(string(before)+"\n// editor\n"), 0o600))
				}
				return "resolved\n", "", 0
			})
			result, err := clients.cp.UpdateDependencies(ctx)
			require.NoError(t, err)
			assert.NotNil(t, result.FilesWritten)
			assert.Empty(t, result.FilesWritten)
			assert.NoError(t, genhighbay.ValidateUpdateDependenciesResultValue(result))
			encoded, err := genhighbay.EncodeUpdateDependenciesResult(result)
			require.NoError(t, err)
			assert.Contains(t, string(encoded), `"files_written":[]`)
			if tc.edit {
				assert.Contains(t, result.Message, "go.mod changed during update_dependencies")
				assertFileContent(t, liveManifest, string(before)+"\n// editor\n")
			} else {
				assertFileContent(t, liveManifest, string(before))
			}
			assertFileContent(t, filepath.Join(project, "go.mod"), string(before))
		})
	}
}

// TestCheckOperationsConcurrentIsolation verifies same-builder exclusion,
// distinct operation snapshots/cursors, and concurrent independent servers.
func TestCheckOperationsConcurrentIsolation(t *testing.T) {
	installFakeDocker(t)
	daemon := newFakeDockerDaemon(t)
	t.Setenv("DOCKER_HOST", daemon.hostURI)
	t.Run("same_builder_waits_for_its_active_helper", func(t *testing.T) {
		testConcurrentCheckAndUpdate(t, daemon)
	})
	t.Run("independent_servers_keep_their_own_copies", func(t *testing.T) {
		testIndependentServerUpdates(t, daemon)
	})
}

// TestCheckOperationsRecoveryAndRetainedOwner verifies retained-owner scratch
// preservation on container-removal failure, exact recorded-endpoint retry on
// Close and next startup, unavailable refusal after Close, non-interference
// across distinct CardsDir servers on the same workspace, and startup cleanup
// of ownerless pre-container scratch.
func TestCheckOperationsRecoveryAndRetainedOwner(t *testing.T) {
	authCtx := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder})
	dockerBin := installFakeDocker(t)

	t.Run("failed_close_isolates_peer_server_and_recovers_on_restart", func(t *testing.T) {
		recordedDaemon, otherDaemon := newFakeDockerDaemon(t), newFakeDockerDaemon(t)
		// Both servers must seed their assignment from the same committed
		// base because they open the same slice branch in this workspace.
		workspace := newShopModule(t, map[string]string{
			"gen/highbay_imports.json": shopInventoryFixture,
		})
		cardsA, cardsB := filepath.Join(realTempDir(t), "cards-a"), filepath.Join(realTempDir(t), "cards-b")
		moduleCache := newCheckModuleCache(t)
		assert.NoError(t, os.WriteFile(filepath.Join(moduleCache, "retained"), []byte("input"), 0o600))
		cachedModule := filepath.Join(moduleCache, "example.com", "module@v1.0.0")
		require.NoError(t, os.MkdirAll(cachedModule, 0o700))
		require.NoError(t, os.Chmod(cachedModule, 0o555))
		t.Cleanup(func() { assert.NoError(t, os.Chmod(cachedModule, 0o700)) })

		t.Setenv("DOCKER_HOST", recordedDaemon.hostURI)
		pA := runPinned(t, workspace, cardsA, recordedDaemon, moduleCache)
		opID := filepath.Base(pA.opDir)
		for _, sub := range []string{"src", "work-0", "docker-config"} {
			assert.DirExists(t, filepath.Join(pA.opDir, sub))
		}
		assert.Equal(t, checkOwner{Version: ownerVersion, Docker: dockerBin, Host: recordedDaemon.hostURI, Containers: []ownedContainer{{Name: pA.name, State: stateCreationAnswered}}}, readOwnerRecord(t, pA.opDir))

		// A separate server on cardsB sharing workspace never retries pA.cp's container.
		cpB := openCheckCP(t, cardsB, workspace)
		readCheckBuilderFixture(t, cpB)
		resB, err := cpB.CheckProject(authCtx)
		require.NoError(t, err)
		peerCheck := requireCheckCompleted(t, resB)
		assert.True(t, peerCheck.Passed, peerCheck.Message)
		require.NoError(t, cpB.Close())
		assert.Equal(t, 1, recordedDaemon.removeCount(pA.name))

		// Switch DOCKER_HOST to otherDaemon while recordedDaemon still blocks rm:
		// Close retries recordedDaemon, returns the cleanup error, keeps scratch,
		// and refuses subsequent check_project and update_dependencies calls.
		t.Setenv("DOCKER_HOST", otherDaemon.hostURI)
		closeErr := pA.cp.Close()
		require.Error(t, closeErr)
		assert.Contains(t, closeErr.Error(), pA.name)
		assert.Zero(t, otherDaemon.removes.Load())
		assert.Equal(t, 2, recordedDaemon.removeCount(pA.name))
		assert.DirExists(t, filepath.Join(pA.opDir, "src"))
		assertFileContent(t, filepath.Join(moduleCache, "retained"), "input")
		cacheInfo, err := os.Stat(cachedModule)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o555), cacheInfo.Mode().Perm(), "cleanup never chmods retained inputs")

		_, err = pA.cp.CheckProject(authCtx)
		assertServiceError(t, err, "unavailable")
		_, err = pA.cp.UpdateDependencies(authCtx)
		assertServiceError(t, err, "unavailable")
		assert.Equal(t, []string{opID}, dirEntryNames(t, filepath.Join(cardsA, "check-work")))

		// Unblock recordedDaemon and start cpA2 with DOCKER_HOST still on
		// otherDaemon: startup recovery contacts recordedDaemon, cleans scratch,
		// clears owner.Containers, and preserves ReadCheckOutput.
		recordedDaemon.setFailRemove(pA.name, false)
		cpA2 := openCheckCP(t, cardsA, workspace, moduleCache)
		defer func() { assert.NoError(t, cpA2.Close()) }()
		assert.Zero(t, otherDaemon.removes.Load())
		assert.Equal(t, 3, recordedDaemon.removeCount(pA.name))
		assert.ElementsMatch(t, []string{outputFile, outputMetaFile, ownerFile}, dirEntryNames(t, pA.opDir))
		assert.Empty(t, readOwnerRecord(t, pA.opDir).Containers)
		assertFileContent(t, filepath.Join(moduleCache, "retained"), "input")

		page, err := cpA2.ReadCheckOutput(authCtx, &genhighbay.ReadCheckOutputPayload{OpID: new(opID)})
		require.NoError(t, err)
		assert.Contains(t, page.Text, "pinned check output")
	})

	t.Run("close_cleans_scratch_via_recorded_endpoint", func(t *testing.T) {
		recordedDaemon, otherDaemon := newFakeDockerDaemon(t), newFakeDockerDaemon(t)
		t.Setenv("DOCKER_HOST", recordedDaemon.hostURI)
		p := runPinned(t, newShopModule(t, nil), filepath.Join(realTempDir(t), "cards"), recordedDaemon)
		recordedDaemon.setFailRemove(p.name, false)
		t.Setenv("DOCKER_HOST", otherDaemon.hostURI)
		require.NoError(t, p.cp.Close())
		assert.Zero(t, otherDaemon.removes.Load())
		assert.ElementsMatch(t, []string{outputFile, outputMetaFile, ownerFile}, dirEntryNames(t, p.opDir))
		assert.Empty(t, readOwnerRecord(t, p.opDir).Containers)
	})

	t.Run("ownerless_pre_container_operation_cleans_scratch_and_keeps_output", func(t *testing.T) {
		daemon := newFakeDockerDaemon(t)
		t.Setenv("DOCKER_HOST", daemon.hostURI)
		cardsDir := filepath.Join(realTempDir(t), "cards")
		opID := strings.Repeat("cd", 16)
		opDir := filepath.Join(cardsDir, "check-work", opID)
		const savedText = "note: socket skipped before crash\n"
		writeTree(t, opDir, map[string]string{
			"src/main.go":                          "package main\n",
			"modcache/example.com/mod@v1.0.0/m.go": "package mod\n",
			outputFile:                             savedText,
			outputMetaFile:                         fmt.Sprintf(`{"captured":%d,"dropped":0}`, len(savedText)),
		})
		require.NoError(t, os.Chmod(filepath.Join(opDir, "modcache/example.com/mod@v1.0.0"), 0o500))

		cp := openCheckCP(t, cardsDir, newShopModule(t, nil))
		defer func() { assert.NoError(t, cp.Close()) }()
		assert.Zero(t, daemon.removes.Load())
		assert.ElementsMatch(t, []string{outputFile, outputMetaFile}, dirEntryNames(t, opDir))

		page, err := cp.ReadCheckOutput(authCtx, &genhighbay.ReadCheckOutputPayload{OpID: new(opID)})
		require.NoError(t, err)
		assert.Equal(t, savedText, page.Text)
	})
}

// testConcurrentCheckAndUpdate refuses a second operation on the same builder
// until its helper has finished. Subsequent operations use distinct snapshots,
// preserve concurrent editor changes, and keep output cursors operation-bound.
func testConcurrentCheckAndUpdate(t *testing.T, daemon *fakeDockerDaemon) {
	t.Helper()
	const (
		servicePath     = "services/shop/shop.go"
		originalService = "package shop\n"
		editedService   = "package shop\n\nconst Version = 2\n"
	)
	project := newShopModule(t, map[string]string{
		"go.sum": "initial-sum\n", servicePath: originalService,
	})
	clients := newCheckTestServer(t, Options{WorkspaceDir: project})
	workspace, httpClient := clients.workingFolder, clients.httpClient
	ctx, cancel := context.WithTimeout(t.Context(), lifecycleWaitTimeout)
	entered, release := make(chan struct{}), make(chan struct{})
	checkDone := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	var first sync.Once
	var checkRes *genhighbay.CheckProjectResult
	var checkErr error
	var wg sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		releaseOnce()
		wg.Wait()
	})
	daemon.setOnStart(func(c *recordedContainer) (string, string, int) {
		srcMount := findMount(t, c, c.WorkDir)
		first.Do(func() {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
		if slices.Contains(c.Args, "-mod=mod") {
			assertFileContent(t, filepath.Join(srcMount.Source, servicePath), editedService)
			assert.NoError(t, os.WriteFile(filepath.Join(srcMount.Source, "go.sum"), []byte("resolved-staged-sum\n"), 0o644))
			assert.NoError(t, os.WriteFile(filepath.Join(workspace, "go.sum"), []byte("concurrent-editor-edit\n"), 0o644))
			return "resolve output " + strings.Repeat("x", maxCheckMessageBytes) + "\n", "", 0
		}
		assertFileContent(t, filepath.Join(srcMount.Source, servicePath), originalService)
		return "check step " + strings.Join(c.Args, " ") + "\n", "", 0
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(checkDone)
		checkRes, checkErr = httpClient.CheckProject(ctx)
	}()
	select {
	case <-entered:
	case <-checkDone:
		require.FailNowf(t, "check_project exited before entering its copy", "res=%+v err=%v", checkRes, checkErr)
	case <-ctx.Done():
		require.FailNow(t, "timed out waiting for the check helper")
	}
	_, err := httpClient.UpdateDependencies(ctx)
	assertServiceError(t, err, "working_copy_busy")
	require.NoError(t, os.WriteFile(filepath.Join(workspace, servicePath), []byte(editedService), 0o644))
	releaseOnce()
	select {
	case <-checkDone:
	case <-ctx.Done():
		require.FailNow(t, "check helper did not finish")
	}
	require.NoError(t, checkErr)
	completed := requireCheckCompleted(t, checkRes)
	assert.True(t, completed.Passed, completed.Message)
	assert.Contains(t, completed.Message, "changed while check_project ran")
	updateRes, err := httpClient.UpdateDependencies(ctx)
	require.NoError(t, err)
	assert.Empty(t, updateRes.FilesWritten)
	assert.Contains(t, updateRes.Message, "go.sum changed during update_dependencies; call again")
	assertFileContent(t, filepath.Join(workspace, "go.sum"), "concurrent-editor-edit\n")
	assertFileContent(t, filepath.Join(project, "go.sum"), "initial-sum\n")
	assertFileContent(t, filepath.Join(workspace, servicePath), editedService)
	assertFileContent(t, filepath.Join(project, servicePath), originalService)
	created := daemon.createdContainers()
	require.Len(t, created, 5)
	firstCheck, firstUpdate := &created[0], &created[3]
	assert.NotEqual(t, firstCheck.Label, firstUpdate.Label)
	assert.NotEqual(t, firstCheck.DockerConfig, firstUpdate.DockerConfig)
	assert.Equal(t, "/src", firstCheck.WorkDir)
	assert.Equal(t, "/src", firstUpdate.WorkDir)
	for _, target := range []string{"/src", containerModCache, containerWork} {
		assert.NotEqual(t, findMount(t, firstCheck, target).Source, findMount(t, firstUpdate, target).Source)
	}
	checkPage, err := httpClient.ReadCheckOutput(ctx, &genhighbay.ReadCheckOutputPayload{OpID: new(checkRes.OpID)})
	require.NoError(t, err)
	assert.Contains(t, checkPage.Text, "check step test . ./services/shop/...")
	updatePage, err := httpClient.ReadCheckOutput(ctx, &genhighbay.ReadCheckOutputPayload{OpID: new(updateRes.OpID)})
	require.NoError(t, err)
	assert.Contains(t, updatePage.Text, "resolve output")
	require.NotNil(t, updatePage.NextCursor)
	_, err = httpClient.ReadCheckOutput(ctx, &genhighbay.ReadCheckOutputPayload{OpID: new(checkRes.OpID), Cursor: updatePage.NextCursor})
	assertServiceError(t, err, "unprocessable")
}

// testIndependentServerUpdates runs two dependency updates at once. Each
// verification-target resolution must see only its own first container's
// scratch writes. Neither operation may publish a file outside the manifests.
func testIndependentServerUpdates(t *testing.T, daemon *fakeDockerDaemon) {
	t.Helper()
	projectA := newShopModule(t, map[string]string{"project": "from-a\n"})
	projectB := newShopModule(t, map[string]string{"project": "from-b\n"})
	cacheA, cacheB := newCheckModuleCache(t), newCheckModuleCache(t)
	srvA := newCheckTestServer(t, Options{WorkspaceDir: projectA, CheckModuleCacheDir: cacheA})
	srvB := newCheckTestServer(t, Options{WorkspaceDir: projectB, CheckModuleCacheDir: cacheB})
	ctx, cancel := context.WithTimeout(t.Context(), lifecycleWaitTimeout)
	bothResolving := make(chan struct{})
	srvADone, srvBDone := make(chan struct{}), make(chan struct{})

	var entered atomic.Int32
	var resA, resB *genhighbay.UpdateDependenciesResult
	var errA, errB error
	var wg sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})
	daemon.resetContainers()
	daemon.setOnStart(func(c *recordedContainer) (string, string, int) {
		mount := findMount(t, c, "/src")
		project, err := os.ReadFile(filepath.Join(mount.Source, "project"))
		if err != nil {
			return "", err.Error(), 1
		}
		value := string(project)
		cache := map[string]string{"from-a\n": cacheA, "from-b\n": cacheB}[value]
		assert.Contains(t, c.Args, "-mod=mod")
		assert.Equal(t, cache, findMount(t, c, containerModCache).Source)
		marker := filepath.Join(mount.Source, "resolution-marker")
		if slices.Contains(c.Env, "CGO_ENABLED=0") {
			assertFileContent(t, marker, value)
			return "verified " + value, "", 0
		}
		assert.NoFileExists(t, marker)
		assert.NoError(t, os.WriteFile(marker, []byte(value), 0o644))
		if entered.Add(1) == 2 {
			close(bothResolving)
		}
		select {
		case <-bothResolving:
		case <-ctx.Done():
			return "", "context canceled waiting for both dependency updates\n", 1
		}
		return "resolved " + value, "", 0
	})
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer close(srvADone)
		resA, errA = srvA.httpClient.UpdateDependencies(ctx)
	}()
	go func() {
		defer wg.Done()
		defer close(srvBDone)
		resB, errB = srvB.httpClient.UpdateDependencies(ctx)
	}()
	for _, done := range []<-chan struct{}{srvADone, srvBDone} {
		select {
		case <-done:
		case <-ctx.Done():
			require.FailNow(t, "independent update helpers did not finish")
		}
	}
	require.NoError(t, errA)
	require.NoError(t, errB)
	assert.Empty(t, resA.FilesWritten)
	assert.Empty(t, resB.FilesWritten)
	assert.NotEqual(t, resA.OpID, resB.OpID)
	assert.Len(t, daemon.createdContainers(), 4)
	pageA, err := srvA.httpClient.ReadCheckOutput(ctx, &genhighbay.ReadCheckOutputPayload{OpID: new(resA.OpID)})
	require.NoError(t, err)
	pageB, err := srvB.httpClient.ReadCheckOutput(ctx, &genhighbay.ReadCheckOutputPayload{OpID: new(resB.OpID)})
	require.NoError(t, err)
	assert.Contains(t, pageA.Text, "verified from-a")
	assert.NotContains(t, pageA.Text, "from-b")
	assert.Contains(t, pageB.Text, "verified from-b")
	assert.NotContains(t, pageB.Text, "from-a")
	for _, folder := range []string{projectA, projectB, srvA.workingFolder, srvB.workingFolder} {
		assert.NoFileExists(t, filepath.Join(folder, "resolution-marker"))
	}
}

// runPinned starts a ControlPlane at cards and runs one CheckProject call whose
// first container fails docker rm -f, returning the retained pinnedCheck.
func runPinned(t *testing.T, ws, cards string, d *fakeDockerDaemon, moduleCache ...string) pinnedCheck {
	t.Helper()
	cp := openCheckCP(t, cards, ws, moduleCache...)
	readCheckBuilderFixture(t, cp)
	var pinned atomic.Value
	d.setOnStart(func(c *recordedContainer) (string, string, int) {
		if pinned.CompareAndSwap(nil, c.Name) {
			d.setFailRemove(c.Name, true)
		}
		return "pinned check output\n", "", 0
	})
	_, err := cp.CheckProject(WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder}))
	require.Error(t, err)
	name, ok := pinned.Load().(string)
	require.True(t, ok)
	assert.Contains(t, err.Error(), "because container "+name+" may still exist; remove it with docker rm -f "+name)
	names := dirEntryNames(t, filepath.Join(cards, "check-work"))
	require.Len(t, names, 1)
	return pinnedCheck{cp: cp, name: name, opDir: filepath.Join(cards, "check-work", names[0])}
}
