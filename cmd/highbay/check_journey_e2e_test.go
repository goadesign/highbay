//go:build e2e

// This file drives the dependency-repair journey an agent follows on one
// running server: initialize and agree a build, read its builder assignment,
// test that working copy, add a dependency, repair the module files and test
// again, through authenticated MCP/HTTP. The builder's edits remain
// uncommitted and the user's project stays unchanged. It builds with the
// e2e tag: go test -tags e2e.
package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhttpclient "github.com/goadesign/highbay/gen/http/highbay/client"
	genmcpclient "github.com/goadesign/highbay/gen/jsonrpc/mcp_highbay/client"
	genmcphighbay "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
)

const (
	// journeyCallTimeout bounds initialization and output reads, which do not
	// start a Go check.
	journeyCallTimeout = 10 * time.Minute
	// journeyCheckTimeout lets the check stop its Go processes and report a
	// result after its own deadline.
	journeyCheckTimeout = defaultCheckTimeout + 3*time.Minute
)

// The service test adds a dependency absent from the original Studio base.
const (
	regexpModule = "rsc.io/binaryregexp"
	regexpTest   = `package shop

import (
	"testing"

	"rsc.io/binaryregexp"
)

func TestMatch(t *testing.T) {
	if !binaryregexp.MustCompile("a+").MatchString("aa") {
		t.Fatal("no match")
	}
}
`
)

// TestCheckProjectRepairsDependenciesOnOneServer starts a Studio build through
// the HTTP and MCP APIs. A missing service test dependency fails the read-only
// Go check. The dependency update commits repaired manifests on the next
// shared base and rebases the caller's clean service slice. It also leaves the
// user's project and the test writer's evaluator alone.
func TestCheckProjectRepairsDependenciesOnOneServer(t *testing.T) {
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
	gatewayAddr := startModelGateway(t, &scriptedModelProvider{})
	workspace := t.TempDir()
	project := filepath.Join(workspace, "shop")
	initStudioStarter(t, project, true)
	opts, err := serveOptions(os.Environ(), project)
	require.NoError(t, err)
	// A test executable has no released module version in its build info.
	opts.HighbayVersion = starterHighbayVersion
	opts.BuildCacheDir = testmodule.CompilerCache(t)
	team := &workflowTeamFixture{}
	opts.Team = &controlplane.TeamBinding{Owner: "operator@example.com", Service: team}
	cp, err := newControlPlaneFixture(opts)
	require.NoError(t, err)
	// Registered after the temporary directories, so it runs before they
	// are removed.
	t.Cleanup(func() { closeRetaining(cp, workspace, opts.CardsDir) })
	_, err = cp.ConfigureModel(controlplane.WithPrincipal(t.Context(), controlplane.Principal{ID: "operator@example.com", CallerID: "user", Kind: controlplane.CallerUser}), &genhighbay.ConfigureModelPayload{GatewayAddr: &gatewayAddr})
	require.NoError(t, err)
	srv := httptest.NewServer(controlplane.NewHTTPHandler(cp, workflowAuthenticator(map[string]controlplane.Principal{
		"test-token": {ID: "operator@example.com"},
	})))
	t.Cleanup(srv.Close)
	serverURL, err := url.Parse(srv.URL)
	require.NoError(t, err)
	transport := genmcpclient.NewClient(serverURL.Scheme, serverURL.Host, &bearerDoer{client: srv.Client(), token: "test-token"},
		goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	client := &genmcphighbay.Client{ToolsCallEndpoint: transport.ToolsCall()}
	userTransport := genhttpclient.NewClient(serverURL.Scheme, serverURL.Host,
		&bearerDoer{client: srv.Client(), token: "test-token"},
		goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	user := &genhighbay.Client{
		ConfirmIntentEndpoint:     userTransport.ConfirmIntent(),
		AddToBuildEndpoint:        userTransport.AddToBuild(),
		GetBuildEndpoint:          userTransport.GetBuild(),
		GetStudioSnapshotEndpoint: userTransport.GetStudioSnapshot(),
	}

	assignment := journeyBuild(t, client, user)
	dir := assignment.WorkingFolder
	require.NotEqual(t, project, dir, "the builder acts in its assignment, not the user's project")
	require.True(t, team.registered.Load(), "StartBuild registered the real worker folders")
	require.True(t, assignment.Read)
	originalManifests := map[string]string{}
	for _, name := range []string{"go.mod", "go.sum", "eval/go.mod", "eval/go.sum"} {
		originalManifests[name] = readJourneyFile(t, filepath.Join(project, filepath.FromSlash(name)))
	}
	// This untracked file is outside the builder's grant. A check that reads
	// the original project or lets Go search above the copy cannot pass.
	const outsideWork = "the enclosing project's go.work must never be read\n"
	writeJourneyFile(t, filepath.Join(project, "go.work"), outsideWork)
	copyEvalMod := readJourneyFile(t, filepath.Join(dir, "eval", "go.mod"))
	copyEvalSum := readJourneyFile(t, filepath.Join(dir, "eval", "go.sum"))

	t.Run("a missing dependency advances the Studio base", func(t *testing.T) {
		require.NotNil(t, assignment.BaseGeneration)
		require.Zero(t, *assignment.BaseGeneration)
		require.Equal(t, testwriter.SliceBranch(1, "shop"), assignment.Branch)
		base0 := testwriter.BaseBranch(1, 0)
		base1 := testwriter.BaseBranch(1, 1)
		initial := strings.TrimSpace(runTestGit(t, project, "rev-parse", base0))
		goSumBefore := readJourneyFile(t, filepath.Join(dir, "go.sum"))
		require.NotContains(t, goSumBefore, regexpModule)
		path := filepath.Join("services", "shop", "match_test.go")
		writeJourneyFile(t, filepath.Join(dir, path), regexpTest)
		runTestGit(t, dir, "add", "--", path)
		runTestGit(t, dir, "commit", "-qm", "Exercise an added service dependency")

		failed := journeyCheck(t, client)
		require.False(t, failed.Passed, failed.Message)
		assert.Contains(t, failed.Message, "call update_dependencies")
		assert.Contains(t, journeyOutput(t, client, failed.OpID), regexpModule)
		assert.Equal(t, goSumBefore, readJourneyFile(t, filepath.Join(dir, "go.sum")))

		repaired := journeyUpdate(t, client)
		require.Contains(t, repaired.Message, base1)
		assert.ElementsMatch(t, []string{"go.mod", "go.sum"}, repaired.FilesWritten)
		assert.Equal(t, initial, strings.TrimSpace(runTestGit(t, project, "rev-parse", base0)))
		assert.Equal(t, initial, strings.TrimSpace(runTestGit(t, project, "rev-parse", base1+"^")))
		checksum := regexpModule + " " + testmodule.BinaryRegexpVersion + " h1:"
		assert.Contains(t, runTestGit(t, project, "show", base1+":go.sum"), checksum)
		assert.Contains(t, readJourneyFile(t, filepath.Join(dir, "go.sum")), checksum)
		assert.Empty(t, runTestGit(t, dir, "status", "--porcelain", "--untracked-files=all"))
		assert.FileExists(t, filepath.Join(dir, path))

		current := decodeJourneyBuilderMaterial(t,
			journeyCall(t, client, "get_builder_assignment", []byte(`{}`), journeyCallTimeout))
		require.NotNil(t, current.BaseGeneration)
		assert.Equal(t, 1, *current.BaseGeneration)
		passed := journeyCheck(t, client)
		assert.True(t, passed.Passed, passed.Message)
	})
	for name, want := range originalManifests {
		assert.Equal(t, want, readJourneyFile(t, filepath.Join(project, filepath.FromSlash(name))), name)
	}
	assert.Equal(t, outsideWork, readJourneyFile(t, filepath.Join(project, "go.work")))
	assert.NoFileExists(t, filepath.Join(project, "go.work.sum"))
	assert.Equal(t, copyEvalMod, readJourneyFile(t, filepath.Join(dir, "eval", "go.mod")))
	assert.Equal(t, copyEvalSum, readJourneyFile(t, filepath.Join(dir, "eval", "go.sum")))
}

// journeyBuild adopts the guide's real evaluated snapshot, starts the user's
// build through its generated HTTP endpoint, then reads the builder assignment
// through MCP. It seeds no stored operation, revision, or working-copy state.
func journeyBuild(
	t *testing.T, client *genmcphighbay.Client, user *genhighbay.Client,
) *genhighbay.BuilderAssignment {
	t.Helper()
	refreshCtx, cancelRefresh := context.WithTimeout(t.Context(), journeyCallTimeout)
	defer cancelRefresh()
	draft, err := genhighbay.DecodeDraftUpdateResult(journeyCall(t, client, "update_draft", []byte(`{}`), journeyCallTimeout))
	require.NoError(t, err)
	specPath := filepath.Join(draft.DraftFolder, "docs", "design", "shop.md")
	spec := readJourneyFile(t, specPath)
	writeJourneyFile(t, specPath, spec+"\nThe shop checks each service dependency with its tests.\n")
	replaceOnce(t, filepath.Join(draft.DraftFolder, "design", "stories", "prices.go"),
		"The helper answers $1.25 from the catalog.", "The helper still answers $1.25 with the new dependency.")
	refresh := trustedSuiteRefresh(t, refreshCtx, client)
	const words = "Keep the shop working while checking new Go dependencies."
	changeID := beginJourneyChange(t, stepContext(t, journeyQuickWait), client, words)
	args, err := genhighbay.EncodeProposeChangePayload(&genhighbay.ProposeChangePayload{
		ChangeID:         changeID,
		StoryRefreshOpID: refresh.OpID,
		Analysis: &genhighbay.CP1Analysis{
			Summary:     "Preserve the shop's behavior while building and testing with new Go dependencies.",
			Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
			Examples: []*genhighbay.CP1AnalysisExample{{
				Scenario: "Existing shop behavior", InputSummary: "Run the shop's existing tests.",
				ExpectedOutcome: "Every existing test passes.", VerificationKind: "deterministic",
			}},
			PreservedBehaviors: []string{"The initialized shop's existing API and tests keep working."},
		},
	})
	require.NoError(t, err)
	proposed, err := testchange.OpenedDesignCard(genhighbay.DecodeSavedDesign(journeyCall(t, client, "propose_change", args, journeyCallTimeout)))
	require.NoError(t, err)
	confirmCtx, cancelConfirm := context.WithTimeout(t.Context(), journeyCallTimeout)
	defer cancelConfirm()
	agreement := studioWaiverAgreement(t, confirmCtx, user.GetStudioSnapshot, proposed)
	confirmed, err := user.ConfirmIntent(confirmCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:             proposed.ChangeID,
		RequestRevision:      proposed.RequestRevision,
		ReviewedPredecessors: agreement.Review.Predecessors,
		Answers:              map[string]string{},
		Examples:             proposed.Examples,
		WaiveSkeptic:         true,
		WaiveReviewID:        agreement.ReviewID,
		ReviewedChoices:      agreement.Review.Choices,
		ReviewedRemovals:     agreement.Review.Removals,
	})
	require.NoError(t, err)
	buildCtx, cancelBuild := context.WithTimeout(t.Context(), journeyCallTimeout)
	defer cancelBuild()
	started, err := user.AddToBuild(buildCtx, firstBuildAgreement(confirmed.ChangeID, confirmed.RequestRevision))
	require.NoError(t, err)
	require.Equal(t, confirmed.RequestRevision, started.Target.Agreements[0].RequestRevision)
	require.Eventually(t, func() bool {
		read, getErr := user.GetBuild(buildCtx, &genhighbay.GetBuildPayload{ChangeID: confirmed.ChangeID})
		if getErr != nil {
			return false
		}
		s, ok := read.Build.AsStarted()
		return ok && s.TargetProgress != nil && s.TargetProgress.Setup.Progress.Kind() == genhighbay.BuildSetupStateKindReady
	}, journeyCallTimeout, 50*time.Millisecond)
	assignment := decodeJourneyBuilderMaterial(t,
		journeyCall(t, client, "get_builder_assignment", []byte(`{}`), journeyCallTimeout))
	require.Equal(t, confirmed.RequestRevision, assignment.RequestRevision)
	return assignment
}

// journeyCall runs one MCP tool call within the caller's owner allowance and
// returns its structured result only when the call completes without an error.
func journeyCall(
	t *testing.T, client *genmcphighbay.Client, name string, args []byte, timeout time.Duration,
) json.RawMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	result, err := client.ToolsCall(ctx, &genmcphighbay.ToolsCallPayload{Name: name, Arguments: args})
	require.NoError(t, err)
	complete, ok := result.Outcome.AsComplete()
	require.True(t, ok, "%s completes in the same MCP call", name)
	require.False(t, complete.IsError != nil && *complete.IsError, "%s: %s", name, toolErrorText(complete.Content))
	return complete.StructuredContent
}

// journeyCheckOutcome holds the completed verdict and op_id from check_project.
type journeyCheckOutcome struct {
	OpID        string
	Passed      bool
	Message     string
	NextActions []genhighbay.BuilderNextAction
}

// journeyCheck calls check_project, reattaching while the server-owned check
// reports state="running".
func journeyCheck(t *testing.T, client *genmcphighbay.Client) journeyCheckOutcome {
	t.Helper()
	started := time.Now()
	var opID string
	for {
		next, err := genhighbay.DecodeCheckProjectResult(journeyCall(t, client, "check_project", []byte("{}"), journeyCheckTimeout))
		require.NoError(t, err)
		if opID != "" {
			require.Equal(t, opID, next.OpID, "reattaching check_project must preserve op_id")
		}
		opID = next.OpID
		if completed, ok := next.Outcome.AsCompleted(); ok {
			t.Logf("check_project op_id=%s state=completed passed=%t elapsed=%s", next.OpID, completed.Passed, time.Since(started))
			return journeyCheckOutcome{
				OpID: next.OpID, Passed: completed.Passed, Message: completed.Message,
				NextActions: completed.NextActions,
			}
		}
		_, running := next.Outcome.AsRunning()
		require.True(t, running, "check_project returned unexpected outcome kind %q", next.Outcome.Kind())
	}
}

// journeyUpdate calls update_dependencies.
func journeyUpdate(t *testing.T, client *genmcphighbay.Client) *genhighbay.UpdateDependenciesResult {
	t.Helper()
	res, err := genhighbay.DecodeUpdateDependenciesResult(journeyCall(t, client, "update_dependencies", []byte("{}"), journeyCheckTimeout))
	require.NoError(t, err)
	return res
}

// journeyOutput reads every page of an operation's output.
func journeyOutput(t *testing.T, client *genmcphighbay.Client, opID string) string {
	t.Helper()
	var out strings.Builder
	payload := &genhighbay.ReadCheckOutputPayload{OpID: new(opID)}
	for {
		args, err := genhighbay.EncodeReadCheckOutputPayload(payload)
		require.NoError(t, err)
		page, err := genhighbay.DecodeCheckOutputPage(journeyCall(t, client, "read_check_output", args, journeyCallTimeout))
		require.NoError(t, err)
		out.WriteString(page.Text)
		if page.NextCursor == nil {
			return out.String()
		}
		payload = &genhighbay.ReadCheckOutputPayload{Cursor: page.NextCursor}
	}
}

// writeJourneyFile writes one fixture and creates its parent directory.
func writeJourneyFile(t *testing.T, p, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
}

// readJourneyFile returns the content of p.
func readJourneyFile(t *testing.T, p string) string {
	t.Helper()
	raw, err := os.ReadFile(p)
	require.NoError(t, err)
	return string(raw)
}
