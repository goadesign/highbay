//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genmcpclient "github.com/goadesign/highbay/gen/jsonrpc/mcp_highbay/client"
	genmcphighbay "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/internal/verify"
)

// starterHighbayVersion is a published Highbay version the starter's evaluator
// module requires, as the scaffold tests use.
const starterHighbayVersion = testmodule.StudioHighbayVersion

// starterInitWait bounds the init_project call that creates the starter. The
// server sets no limit of its own on that call: it generates, builds, tests
// and commits the starter for as long as the caller waits.
const starterInitWait = 10 * time.Minute

// headerCommand matches the command line Goa writes in generated file
// headers, which names the program that generated them.
var headerCommand = regexp.MustCompile(`(?m)^// \$ .*$`)

// TestGenMatchesGoaGenByteForByte compares highbay gen with the module-pinned
// host goa gen on Highbay's own trusted test design: every path and byte must
// match, apart from the header's command line.
func TestGenMatchesGoaGenByteForByte(t *testing.T) {
	snapshot := testmodule.Snapshot(t, completeSourcesGoa, genDesign)
	hostDir := writeModule(t, snapshot)
	cmd := exec.CommandContext(t.Context(), "go", "run", "goa.design/goa/v3/cmd/goa", "gen", "example.com/design/design")
	cmd.Dir = hostDir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))

	highbayDir := writeModule(t, snapshot)
	require.NoError(t, runGen([]string{"-dir", highbayDir}, io.Discard, io.Discard))

	want, got := normalized(t, hostDir), normalized(t, highbayDir)
	assert.Equal(t, keys(want), keys(got), "the same paths")
	for p, w := range want {
		assert.Equal(t, w, got[p], p)
	}
}

// TestHighbayInitBlankProjectCommitsAndRegeneratesUnchanged runs the default
// start a user follows from a terminal: highbay init without -example creates
// the blank project, the commands it prints commit every file the project
// has, and highbay gen on each module then changes no byte. It needs the
// network, and costs one real project and two generations; no cheaper layer
// runs the printed commands against what the real generator wrote.
func TestHighbayInitBlankProjectCommitsAndRegeneratesUnchanged(t *testing.T) {
	isolateLocalWork(t)
	workspace := t.TempDir()
	dir := filepath.Join(workspace, "index")
	var printed strings.Builder
	require.NoError(t, runInit([]string{
		"-dir", dir, "-module", "example.com/index", "-highbay-version", testmodule.StudioHighbayVersion,
	}, &printed))
	assert.Contains(t, printed.String(), "Created the index service as a blank project")
	commands := printedFirstCommit(t, printed.String())
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	shell := exec.CommandContext(ctx, "/bin/sh", "-c", strings.Join(commands[:len(commands)-1], " && "))
	shell.Dir = workspace
	shell.Env = testGitEnv()
	out, err := shell.CombinedOutput()
	require.NoError(t, err, "the printed commands %q: %s", commands, out)
	assert.Empty(t, runTestGit(t, dir, "status", "--porcelain", "--untracked-files=all"),
		"the printed commands commit every file the blank project has")

	require.FileExists(t, filepath.Join(dir, "services", "index", "cmd", "index", "main.go"))
	require.FileExists(t, filepath.Join(dir, "eval", "gen", "topology", "cluster_gen.go"))
	created := files(t, dir, ".")
	assert.NotContains(t, created, quickstartGuide, "the blank design declares no agent, so goa-ai writes no guide")
	assert.NotContains(t, created, "internal/service/service.go", "nothing of the worked example is written by default")
	assert.Contains(t, created["eval/gen/evals/index_acceptance/suite.go"], "StartsAndListens(context.Context) (eval.Result, error)",
		"the blank project's suite has the one test that the program starts")
	for _, module := range []string{dir, filepath.Join(dir, "eval")} {
		var out bytes.Buffer
		require.NoError(t, runGen([]string{"-dir", module}, &out, io.Discard))
		assert.Contains(t, out.String(), "added: 0\nchanged: 0\nremoved: 0\n", module)
	}
	assert.Equal(t, created, files(t, dir, "."), "regenerating an untouched blank project changes no byte")

	t.Run("one generation upgrades the manifest and inventory", func(t *testing.T) {
		const (
			manifest = "gen/highbay_manifest.json"
			main     = "services/index/cmd/index/main.go"
			deps     = "services/index/dependencies_gen.go"
		)
		manifestPath := filepath.Join(dir, manifest)
		// These files come from the released v0.4.0 binary running
		// `highbay init -dir index -module example.com/index`.
		legacyDir := filepath.Join("testdata", "v0.4.0")
		legacy, err := os.ReadFile(filepath.Join(legacyDir, filepath.Base(manifest)))
		require.NoError(t, err)
		legacyInventory, err := os.ReadFile(filepath.Join(legacyDir, filepath.Base(importguard.InventoryPath)))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(manifestPath, legacy, 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dir, importguard.InventoryPath), legacyInventory, 0o644))
		archive := filepath.Join(dir, genpublish.LegacyManifestArchivePath)
		require.NoError(t, os.WriteFile(archive, []byte("another file"), 0o600))
		before := files(t, dir, ".")
		require.Contains(t, before, main)
		require.Contains(t, before, deps)

		err = runGen([]string{"-dir", dir}, io.Discard, io.Discard)
		require.ErrorContains(t, err, "manifest archive "+genpublish.LegacyManifestArchivePath+" has different contents")
		assert.Equal(t, before, files(t, dir, "."), "the refusal leaves the entire project intact")
		require.NoError(t, os.Remove(archive))

		var report bytes.Buffer
		require.NoError(t, runGen([]string{"-dir", dir}, &report, io.Discard))
		assert.Contains(t, report.String(), "Your service commands are now your project's code.")
		assert.Contains(t, report.String(), "Commit these files, then tell the Architect the project is updated.")
		after := files(t, dir, ".")
		assert.Equal(t, before[main], after[main])
		assert.Equal(t, before[deps], after[deps])
		archived, err := os.ReadFile(archive)
		require.NoError(t, err)
		assert.Equal(t, legacy, archived)
		outputs, err := genpublish.ReadManifest(strings.NewReader(after[manifest]))
		require.NoError(t, err)
		assert.NotContains(t, outputs, main)
		assert.NotContains(t, outputs, deps)
		inventory, err := importguard.ParseInventory([]byte(after[importguard.InventoryPath]))
		require.NoError(t, err)
		assert.Equal(t, importguard.ProjectComposition, inventory["index"].Composition)
		assert.Equal(t, "services/index/cmd/index", inventory["index"].Command)
		report.Reset()
		require.NoError(t, runGen([]string{"-dir", dir}, &report, io.Discard))
		assert.NotContains(t, report.String(), "Your service commands are now your project's code.")
		assert.Equal(t, after, files(t, dir, "."), "ordinary regeneration carries the archive forward")
	})
}

// TestGenOnAFreshStarterChangesNothingAndKeepsModulesApart creates a
// starter through one running server's authenticated MCP endpoint, checks
// that the server adopts its default child directory and highbay gen in either
// module of the untouched project changes no byte anywhere in it, and that
// regenerating after a design edit in one module leaves the other module
// byte-for-byte unchanged.
func TestGenOnAFreshStarterChangesNothingAndKeepsModulesApart(t *testing.T) {
	isolateLocalWork(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Highbay Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Highbay Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
	for _, name := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", verify.LiveModelGatewayEnv, verify.LiveModelProviderEnv, verify.LiveModelNameEnv} {
		t.Setenv(name, "")
	}
	provider := &scriptedModelProvider{}
	gatewayAddr := startModelGateway(t, provider)
	workspace := t.TempDir()
	buildCache := testmodule.CompilerCache(t)
	opts, err := serveOptions(os.Environ(), workspace)
	require.NoError(t, err)
	opts.BuildCacheDir = buildCache
	// A test executable has no released module version in its build info.
	opts.HighbayVersion = starterHighbayVersion
	opts.Team = fixtureWorkflowTeam("operator@example.com")
	cp, err := newControlPlaneFixture(opts)
	require.NoError(t, err)
	_, err = cp.ConfigureModel(controlplane.WithPrincipal(t.Context(), controlplane.Principal{ID: "operator@example.com", CallerID: "user", Kind: controlplane.CallerUser}), &genhighbay.ConfigureModelPayload{GatewayAddr: &gatewayAddr})
	require.NoError(t, err)
	// Registered after the temporary directories, so it runs before they
	// are removed.
	t.Cleanup(func() { closeRetaining(cp, workspace, opts.CardsDir, opts.RunsDir) })
	auth := workflowAuthenticator(map[string]controlplane.Principal{
		"test-token": {ID: "operator@example.com"},
	})
	srv := httptest.NewServer(controlplane.NewHTTPHandler(cp, auth))
	t.Cleanup(srv.Close)
	serverURL, err := url.Parse(srv.URL)
	require.NoError(t, err)
	transport := genmcpclient.NewClient(serverURL.Scheme, serverURL.Host,
		&bearerDoer{client: srv.Client(), token: "test-token"},
		goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	client := &genmcphighbay.Client{ToolsCallEndpoint: transport.ToolsCall()}
	shopModule := "example.com/shop"
	// The journey below needs the worked example: its helper agent, its
	// live copy and its descriptions. TestHighbayInitBlankProjectCommitsAndRegeneratesUnchanged
	// owns the default, blank project.
	args, err := genhighbay.EncodeInitProjectPayload(&genhighbay.InitProjectPayload{
		ModulePath: &shopModule, WorkedExample: true,
	})
	require.NoError(t, err)
	call := &genmcphighbay.ToolsCallPayload{Name: "init_project", Arguments: args}
	phaseStart := time.Now()
	result, err := client.ToolsCall(stepContext(t, starterInitWait), call)
	t.Logf("init_project: %s", time.Since(phaseStart))
	require.NoError(t, err)
	complete, ok := result.Outcome.AsComplete()
	require.True(t, ok, "initialization completes in the same MCP call")
	contentJSON, err := json.Marshal(complete.Content)
	require.NoError(t, err)
	require.False(t, complete.IsError != nil && *complete.IsError, "%s", contentJSON)
	initialized, err := genhighbay.DecodeInitProjectResult(complete.StructuredContent)
	require.NoError(t, err)
	physicalWorkspace, err := filepath.EvalSymlinks(workspace)
	require.NoError(t, err)
	dir := filepath.Join(physicalWorkspace, "shop")
	assert.Equal(t, dir, initialized.Dir, "omitting dir uses the module's service name")
	assert.Equal(t, "example.com/shop", initialized.ModulePath)
	assert.Equal(t, "shop", initialized.ServiceName)
	assert.Regexp(t, "^([0-9a-f]{40}|[0-9a-f]{64})$", initialized.Commit)
	headCmd := exec.CommandContext(stepContext(t, journeyQuickWait), "git", "-C", dir, "rev-parse", "--verify", "HEAD^{commit}")
	headOut, err := headCmd.CombinedOutput()
	require.NoError(t, err, string(headOut))
	assert.Equal(t, initialized.Commit, strings.TrimSpace(string(headOut)))
	entries, err := os.ReadDir(workspace)
	require.NoError(t, err)
	require.Len(t, entries, 1, "server state and compiler work stay outside the builder workspace")
	assert.Equal(t, "shop", entries[0].Name())

	// A second call must observe the first call's active workspace without
	// restarting the server or running another starter build.
	result, err = client.ToolsCall(stepContext(t, journeyQuickWait), call)
	require.NoError(t, err)
	complete, ok = result.Outcome.AsComplete()
	require.True(t, ok)
	require.NotNil(t, complete.IsError)
	require.True(t, *complete.IsError)
	require.Len(t, complete.Content, 1)
	require.NotNil(t, complete.Content[0].Text)
	assert.Contains(t, *complete.Content[0].Text, "already initialized at "+dir)
	evalDir := filepath.Join(dir, "eval")
	created := files(t, dir, ".")
	require.Contains(t, created, quickstartGuide, "the product design declares an agent, so goa-ai writes its guide")
	assert.Contains(t, created["gen/shop/service.go"], "// $ highbay gen", "highbay init generates with the same generator")
	require.Contains(t, created, "eval/design/story_tests.go", "the starter's test module holds its Story table")
	assert.Contains(t, created["eval/gen/evals/shop_acceptance/suite.go"], "PricesCookie(context.Context) (eval.Result, error)",
		"init_project with worked_example creates the example, whose suite requires the test of its Story's finished flow")

	for _, module := range []string{dir, evalDir} {
		var out bytes.Buffer
		phaseStart = time.Now()
		require.NoError(t, runGen([]string{"-dir", module}, &out, io.Discard))
		t.Logf("gen unchanged %s: %s", module, time.Since(phaseStart))
		assert.Contains(t, out.String(), "added: 0\nchanged: 0\nremoved: 0\n", module)
	}
	assert.Equal(t, created, files(t, dir, "."), "regenerating an untouched starter changes no byte")

	// Without stored verification settings, the initializing server verifies
	// only a change whose build has accepted tests, so a change nobody built
	// is refused. TestStudioStoredEvaluatorJourney covers verification with
	// operator settings after a Studio build.
	commentPath := filepath.Join(evalDir, "design", "design.go")
	source, err := os.ReadFile(commentPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(commentPath, append(source, []byte("\n// Builder-only comment; evaluator behavior stays unchanged.\n")...), 0o644))
	runTestGit(t, dir, "add", "--", "eval/design/design.go")
	runTestGit(t, dir, "commit", "-qm", "Add evaluator design comment")
	candidateCommit := strings.TrimSpace(runTestGit(t, dir, "rev-parse", "HEAD"))
	require.NotEqual(t, initialized.Commit, candidateCommit)
	phaseStart = time.Now()
	assertVerifyRefusedWithoutBuild(t, client, opts.RunsDir, "operator@example.com", candidateCommit)
	t.Logf("initial refresh and refused verification: %s", time.Since(phaseStart))

	// Restart the same server to prove its adopted workspace survives.
	state, err := fixtureProjectState(workspace)
	require.NoError(t, err)
	// init_project's real published child and its descendants find this same project record.
	for _, folder := range []string{dir, filepath.Join(dir, "services", "shop", "internal")} {
		found, err := project.Discover(filepath.Dir(state.Dir), folder)
		require.NoError(t, err)
		assert.Equal(t, state.Record.ID, found.Record.ID)
		assert.Equal(t, state.Dir, found.Dir)
	}
	srv.Close()
	require.NoError(t, cp.Close())
	opts, err = serveOptions(os.Environ(), dir)
	require.NoError(t, err)
	opts.BuildCacheDir = buildCache
	assert.Equal(t, state.CardsDir(), opts.CardsDir)
	opts.HighbayVersion = starterHighbayVersion
	opts.Team = fixtureWorkflowTeam("operator@example.com")
	cp, err = newControlPlaneFixture(opts)
	require.NoError(t, err)
	_, err = cp.ConfigureModel(controlplane.WithPrincipal(t.Context(), controlplane.Principal{ID: "operator@example.com", CallerID: "user", Kind: controlplane.CallerUser}), &genhighbay.ConfigureModelPayload{GatewayAddr: &gatewayAddr})
	require.NoError(t, err)
	srv = httptest.NewServer(controlplane.NewHTTPHandler(cp, auth))
	t.Cleanup(srv.Close)
	serverURL, err = url.Parse(srv.URL)
	require.NoError(t, err)
	transport = genmcpclient.NewClient(serverURL.Scheme, serverURL.Host, &bearerDoer{client: srv.Client(), token: "test-token"}, goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	client = &genmcphighbay.Client{ToolsCallEndpoint: transport.ToolsCall()}
	// The control-plane owner reloads the actual initialized child from workspace.json.
	result, err = client.ToolsCall(stepContext(t, journeyQuickWait), call)
	require.NoError(t, err)
	complete, ok = result.Outcome.AsComplete()
	require.True(t, ok)
	require.NotNil(t, complete.IsError)
	require.True(t, *complete.IsError)
	require.NotEmpty(t, complete.Content)
	require.NotNil(t, complete.Content[0].Text)
	assert.Contains(t, *complete.Content[0].Text, "already initialized at "+dir)

	edits := []struct {
		// module is the module directory highbay gen runs in.
		module string
		// design is the edited design file, relative to dir.
		design string
		// old and new are the replaced description text.
		old, new string
		// other is the other module's directory, relative to dir, which
		// must not change.
		other string
	}{
		{module: dir, design: "design/design.go", old: "Answers price questions", new: "Answers every price question", other: "eval"},
		{module: evalDir, design: "eval/design/design.go", old: "Checks that the helper answers price questions", new: "Proves that the helper answers price questions", other: "gen"},
	}
	for _, e := range edits {
		before := files(t, dir, e.other)
		path := filepath.Join(dir, filepath.FromSlash(e.design))
		src, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Contains(t, string(src), e.old)
		require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(src), e.old, e.new, 1)), 0o644))
		var out bytes.Buffer
		phaseStart = time.Now()
		require.NoError(t, runGen([]string{"-dir", e.module}, &out, io.Discard))
		t.Logf("gen edited %s: %s", e.module, time.Since(phaseStart))
		assert.NotContains(t, out.String(), "changed: 0\n", "the edit changes generated files in %s", e.module)
		assert.Equal(t, before, files(t, dir, e.other), "regenerating %s leaves %s unchanged", e.module, e.other)
	}

}

// normalized returns every file under gen/ and the agent guide, with header
// command lines replaced by a placeholder.
func normalized(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := files(t, dir, "gen")
	if guide, err := os.ReadFile(dir + "/" + quickstartGuide); err == nil {
		out[quickstartGuide] = string(guide)
	}
	for p, content := range out {
		out[p] = headerCommand.ReplaceAllString(content, "// $ <command>")
	}
	return out
}

// keys returns m's keys, sorted.
func keys(m map[string]string) []string {
	return slices.Sorted(maps.Keys(m))
}
