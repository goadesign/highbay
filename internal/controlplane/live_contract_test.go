// This file exercises live-target entry refusals, model choices and the
// retained observation of an unexpectedly ended target through their consumers.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// TestLiveStartRefusesUnauthorizedCardsWithoutWaiting proves entry checks
// precede liveMu: an unrelated start cannot make these callers wait for it.
func TestLiveStartRefusesUnauthorizedCardsWithoutWaiting(t *testing.T) {
	t.Parallel()
	cp, root := newLiveControlPlane(t, "serve")
	saveBuildStoryCard(t, cp, "chg-unconfirmed", StatusNeedsConfirmation, refundStory("Refund waits"))
	cases := []struct {
		name, owner, changeID, refusal string
	}{
		{name: "unknown", owner: "alice@example.com", changeID: "chg-missing", refusal: "not_found"},
		{name: "another owner", owner: "bob@example.com", changeID: liveTestChangeID, refusal: "forbidden"},
		{name: "not confirmed", owner: "alice@example.com", changeID: "chg-unconfirmed", refusal: "conflict"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cp.liveMu.Lock()
			defer cp.liveMu.Unlock()
			result := make(chan error, 1)
			go func() {
				_, err := cp.StartLiveTarget(asCaller(tc.owner, CallerBuilder), &genhighbay.StartLiveTargetPayload{
					ChangeID: tc.changeID, CandidateCommit: strings.Repeat("a", 40),
				})
				result <- err
			}()
			select {
			case err := <-result:
				assert.Equal(t, tc.refusal, goaErrorName(err))
			case <-time.After(2 * time.Second):
				t.Fatal("card refusal waited for a live start's lock")
			}
			dirs, err := verifyrun.LeftoverLiveDirs(root)
			require.NoError(t, err)
			assert.Empty(t, dirs, "a refused start creates no live directory")
		})
	}
}

// TestLiveStartRefusalsPreserveTheRunningTarget checks a failed caller cannot
// unbind the target or discard the drafts already applied to it.
func TestLiveStartRefusalsPreserveTheRunningTarget(t *testing.T) {
	t.Parallel()
	cp, root := newLiveControlPlane(t, "serve")
	builder := asCaller("alice@example.com", CallerBuilder)
	started, err := cp.StartLiveTarget(builder, &genhighbay.StartLiveTargetPayload{
		ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40),
	})
	require.NoError(t, err)
	_, err = draft(builder, cp, fakePromptID, "Keep this draft.")
	require.NoError(t, err)
	before := readRunning(t, cp)
	owned := boundTargetForTest(cp)
	saveBuildStoryCard(t, cp, "chg-unconfirmed", StatusNeedsConfirmation, refundStory("Refund waits"))
	for _, tc := range []struct {
		owner, changeID, refusal string
	}{
		{owner: "alice@example.com", changeID: "chg-missing", refusal: "not_found"},
		{owner: "bob@example.com", changeID: liveTestChangeID, refusal: "forbidden"},
		{owner: "alice@example.com", changeID: "chg-unconfirmed", refusal: "conflict"},
	} {
		_, err := cp.StartLiveTarget(asCaller(tc.owner, CallerBuilder), &genhighbay.StartLiveTargetPayload{
			ChangeID: tc.changeID, CandidateCommit: strings.Repeat("b", 40),
		})
		assert.Equal(t, tc.refusal, goaErrorName(err))
		assert.Same(t, owned, boundTargetForTest(cp))
		assert.Equal(t, before, readRunning(t, cp))
		assert.Equal(t, "Keep this draft.", lastText(t, started.URL))
		dirs, err := verifyrun.LeftoverLiveDirs(root)
		require.NoError(t, err)
		require.Len(t, dirs, 1)
		resolved, err := filepath.EvalSymlinks(dirs[0])
		require.NoError(t, err)
		assert.Equal(t, owned.proc.Dir(), resolved)
	}
}

// TestWrittenLiveStartNeedsAModelBeforeLaunching proves accepted tests alone
// cannot trigger compilation without a usable model; stored fixtures above
// continue to start without a model choice, using their builder-only build.
func TestWrittenLiveStartNeedsAModelBeforeLaunching(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	require.NoError(t, err)
	root := realTempDir(t)
	repo := newLayoutRepo(t, filepath.Join(root, "repo"))
	cp := newBuildControlPlane(t, Options{BuildCacheDir: testmodule.CompilerCache(t),
		WorkspaceDir: repo.workspace,
		RunsDir:      filepath.Join(root, "runs"),
		WrittenTestRuns: &WrittenTestRuns{
			ReportDir: filepath.Join(root, "reports"),
			Command:   []string{"/bin/sh", "-c", "exit 0", "sh"},
			Timeout:   time.Minute,
		},
		Live: &LiveConfig{Command: []string{self}, Env: append(os.Environ(), liveTargetModeEnv+"=serve")},
	})
	card := buildableChange(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, card)
	acceptTests(t, cp, "chg", repo.tests)
	_, err = cp.StartLiveTarget(asCaller("alice@example.com", CallerBuilder), &genhighbay.StartLiveTargetPayload{
		ChangeID: "chg", CandidateCommit: repo.candidate,
	})
	assert.Equal(t, "live_model_required", goaErrorName(err))
	assert.EqualError(t, err, msgLiveModelRequired)
	assert.Equal(t, genhighbay.LiveTargetLifecycleKindNone, cp.liveTargetState().Kind(),
		"a start refused before it was accepted is not shown as a failed start")
	dirs, err := verifyrun.LeftoverLiveDirs(cp.liveRoot)
	require.NoError(t, err)
	assert.Empty(t, dirs)
	assert.Nil(t, boundTargetForTest(cp))
}

// TestWrittenLiveStartWithoutAModel uses the accepted evaluator's declaration
// and checks the launched target over loopback with no model configured.
func TestWrittenLiveStartWithoutAModel(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	require.NoError(t, err)
	root := realTempDir(t)
	repo := newLayoutRepo(t, filepath.Join(root, "repo"))
	withoutModel := commitLiveModelRequirement(t, repo, designeval.SuiteModelGatewayNone, "")
	cp := newBuildControlPlane(t, Options{
		BuildCacheDir: testmodule.CompilerCache(t),
		WorkspaceDir:  repo.workspace,
		RunsDir:       filepath.Join(root, "runs"),
		WrittenTestRuns: &WrittenTestRuns{
			ReportDir: filepath.Join(root, "reports"),
			Command:   []string{"/bin/sh", "-c", "exit 0", "sh"},
			Timeout:   time.Minute,
		},
		Live: &LiveConfig{Command: []string{self}, Env: append(os.Environ(), liveTargetModeEnv+"=serve")},
	})
	card := buildableChange(t, cp, "chg")
	saveAssignedBuildFixture(t, cp, card)
	builder := asCaller("alice@example.com", CallerBuilder)
	payload := &genhighbay.StartLiveTargetPayload{ChangeID: "chg", CandidateCommit: repo.candidate}
	acceptTests(t, cp, "chg", withoutModel)
	started, err := cp.StartLiveTarget(builder, payload)
	require.NoError(t, err)
	status, model := getWithToken(t, started.URL+"/model", "")
	assert.Equal(t, http.StatusOK, status)
	assert.Empty(t, model, "the suite received no model gateway")

	stopped, err := cp.StopLiveTarget(builder, &genhighbay.StopLiveTargetPayload{CandidateCommit: repo.candidate})
	require.NoError(t, err)
	assert.True(t, stopped.Stopped)
	assert.Nil(t, boundTargetForTest(cp))
	dirs, err := verifyrun.LeftoverLiveDirs(cp.liveRoot)
	require.NoError(t, err)
	assert.Empty(t, dirs)
}

// TestAcceptedLiveModelDeclaration checks that only matching generated output
// in the selected commit can supply model requirements.
func TestAcceptedLiveModelDeclaration(t *testing.T) {
	t.Parallel()
	root := filepath.Join(realTempDir(t), "repo")
	repo := newLayoutRepo(t, root)
	withModel := commitLiveModelRequirement(t, repo, designeval.SuiteModelGatewayRequired, "")
	stale := commitLiveModelRequirement(t, repo, designeval.SuiteModelGatewayNone, strings.Repeat("0", 64))
	large := commitLiveModelRequirement(t, repo, designeval.SuiteModelGatewayNone, strings.Repeat("0", maxSuiteLiveDeclarationBytes))
	plan := verify.Plan{
		Tests: verify.TestsWritten, SuiteRepo: root, SuiteModule: "services/shop/eval",
		SuiteCommand: "./gen/cmd/shop-evals", SuiteCommit: withModel,
	}
	use, err := liveModelUseForPlan(t.Context(), plan)
	require.NoError(t, err)
	assert.Equal(t, liveModelRequired, use)
	for _, tc := range []struct{ commit, message string }{
		{stale, "not a matching generator output"},
		{large, "the declaration exceeds its size limit"},
	} {
		plan.SuiteCommit = tc.commit
		use, err := liveModelUseForPlan(t.Context(), plan)
		assert.Equal(t, liveModelRequired, use)
		assert.Equal(t, "live_target_unavailable", goaErrorName(err))
		assert.ErrorContains(t, err, tc.message)
	}
}

// commitLiveModelRequirement publishes the test suite's exact command and
// model requirement to the otherwise unchanged layout fixture.
func commitLiveModelRequirement(t *testing.T, repo layoutRepo, requirement designeval.SuiteModelGateway, digest string) string {
	t.Helper()
	const command = "gen/cmd/shop-evals/main.go"
	const declaration = "gen/cmd/shop-evals/highbay-live.json"
	evalDir := filepath.Join(repo.workspace, "eval")
	program, err := os.ReadFile(filepath.Join(evalDir, command))
	require.NoError(t, err)
	if digest == "" {
		digest = fmt.Sprintf("%x", sha256.Sum256(program))
	}
	metadata, err := json.Marshal(designeval.SuiteLiveLaunch{ModelGateway: requirement, CommandSHA256: digest})
	require.NoError(t, err)
	root, err := os.OpenRoot(evalDir)
	require.NoError(t, err)
	_, err = genpublish.Publish(t.Context(), root, map[string][]byte{
		command: program, declaration: append(metadata, '\n'),
	})
	assert.NoError(t, root.Close())
	require.NoError(t, err)
	gitForLayoutTest(t, evalDir, "add", "--", declaration, genpublish.OutputsPath)
	gitForLayoutTest(t, evalDir, "commit", "-qm", "Record the fixture's live model requirement")
	return strings.TrimSpace(gitForLayoutTest(t, evalDir, "rev-parse", "HEAD"))
}

// TestAQueuedLiveStartUsesTheCurrentAcceptedTestsAndModel observes the first
// plan read before changing the accepted tests and model while liveMu is held.
// The queued start must reread both when it can finally accept the launch.
func TestAQueuedLiveStartUsesTheCurrentAcceptedTestsAndModel(t *testing.T) {
	for _, requirement := range []designeval.SuiteModelGateway{
		designeval.SuiteModelGatewayRequired, designeval.SuiteModelGatewayNone,
	} {
		t.Run(string(requirement), func(t *testing.T) { checkQueuedLiveStart(t, requirement) })
	}
}

// checkQueuedLiveStart observes the exact program and gateway that reached
// the live suite after the queued request acquired the launch lock.
func checkQueuedLiveStart(t *testing.T, requirement designeval.SuiteModelGateway) {
	self, err := os.Executable()
	require.NoError(t, err)
	root := realTempDir(t)
	repo := newLayoutRepo(t, filepath.Join(root, "repo"))
	updatedSuite := commitLiveModelRequirement(t, repo, requirement, "")
	cp := newBuildControlPlane(t, Options{BuildCacheDir: testmodule.CompilerCache(t),
		WorkspaceDir: repo.workspace,
		RunsDir:      filepath.Join(root, "runs"),
		WrittenTestRuns: &WrittenTestRuns{
			ReportDir: filepath.Join(root, "reports"),
			Command:   []string{"/bin/sh", "-c", "exit 0", "sh"},
			Timeout:   time.Minute,
		},
		Live: &LiveConfig{Command: []string{self}, Env: append(os.Environ(), liveTargetModeEnv+"=serve")},
	})
	card := buildableChange(t, cp, "chg")
	user := asCaller("alice@example.com", CallerUser)
	builder := asCaller("alice@example.com", CallerBuilder)
	saveAssignedBuildFixture(t, cp, card)
	acceptTests(t, cp, "chg", repo.tests)
	firstGateway := "127.0.0.1:9090"
	_, err = cp.ConfigureModel(user, &genhighbay.ConfigureModelPayload{GatewayAddr: &firstGateway})
	require.NoError(t, err)

	// The real read-only Git invocation is a synchronization point: plan
	// selection already captured T before its first Git query. This wrapper
	// only marks that observation and forwards the exact arguments unchanged.
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)
	bin := t.TempDir()
	marker := filepath.Join(bin, "read-started")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(
		"#!/bin/sh\n: > \"$HIGHBAY_LIVE_READ_MARKER\"\nexec \"$HIGHBAY_LIVE_REAL_GIT\" \"$@\"\n"), 0o700))
	t.Setenv("HIGHBAY_LIVE_READ_MARKER", marker)
	t.Setenv("HIGHBAY_LIVE_REAL_GIT", realGit)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cp.liveMu.Lock()
	locked := true
	defer func() {
		if locked {
			cp.liveMu.Unlock()
		}
	}()
	type result struct {
		target *genhighbay.LiveTargetRecord
		err    error
	}
	started := make(chan result, 1)
	startCtx, cancel := context.WithTimeout(builder, 90*time.Second)
	defer cancel()
	go func() {
		target, err := cp.StartLiveTarget(startCtx, &genhighbay.StartLiveTargetPayload{
			ChangeID: "chg", CandidateCommit: repo.candidate,
		})
		started <- result{target: target, err: err}
	}()
	require.Eventually(t, func() bool {
		_, err := os.Stat(marker)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond, "the queued caller has selected the earlier accepted tests")
	acceptTests(t, cp, "chg", updatedSuite)
	secondGateway := "127.0.0.1:9191"
	_, err = cp.ConfigureModel(user, &genhighbay.ConfigureModelPayload{GatewayAddr: &secondGateway})
	require.NoError(t, err)
	cp.liveMu.Unlock()
	locked = false
	var launched result
	select {
	case launched = <-started:
		require.NoError(t, launched.err)
	case <-startCtx.Done():
		t.Fatal("the queued start did not finish after releasing liveMu")
	}
	dirs, err := verifyrun.LeftoverLiveDirs(cp.liveRoot)
	require.NoError(t, err)
	require.Len(t, dirs, 1)
	var live verifyrun.LiveRequest
	readJSONFile(t, filepath.Join(dirs[0], "live.json"), &live)
	assert.Equal(t, updatedSuite, live.Plan.SuiteCommit, "the plan captured before waiting is not launched")
	status, body := getWithToken(t, launched.target.URL+"/model", "")
	assert.Equal(t, http.StatusOK, status)
	wantGateway := secondGateway
	if requirement == designeval.SuiteModelGatewayNone {
		wantGateway = ""
	}
	assert.Equal(t, wantGateway, body, "the launch uses the selected suite's requirement and the current model")

	owned := boundTargetForTest(cp)
	running := readRunning(t, cp)
	for _, transition := range []struct {
		name  string
		apply func(*testing.T)
		who   string
	}{
		{name: "test writer reported again", who: "Highbay is checking the Tester's report.", apply: func(t *testing.T) {
			saveTestWriter(t, cp, "chg", testWriterAssignment{State: testsReported, Read: true, Findings: []string{}})
		}},
		{name: "user built the same revision again", who: "The Tester writes the required tests and reports them finished.", apply: func(t *testing.T) {
			acceptTests(t, cp, "chg", repo.candidate)
			saveAssignedBuildFixture(t, cp, card)
		}},
	} {
		t.Run(transition.name, func(t *testing.T) {
			transition.apply(t)
			_, err := cp.StartLiveTarget(builder, &genhighbay.StartLiveTargetPayload{
				ChangeID: "chg", CandidateCommit: repo.candidate,
			})
			assert.Equal(t, "tests_not_accepted", goaErrorName(err))
			assert.ErrorContains(t, err, "This build's tests aren't accepted yet. "+transition.who)
			assert.Same(t, owned, boundTargetForTest(cp), "leaving Accepted does not stop an existing target")
			assert.Equal(t, running, readRunning(t, cp))
		})
	}
}

// TestGatewayAddressValidationPreservesThePreviousChoice validates syntax at
// Apply, without resolving names or sending traffic to the chosen gateway.
func TestGatewayAddressValidationPreservesThePreviousChoice(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	user := asCaller("alice@example.com", CallerUser)
	for _, address := range []string{"model.local:1", "127.0.0.1:65535", "[::1]:9090"} {
		_, err := cp.ConfigureModel(user, &genhighbay.ConfigureModelPayload{GatewayAddr: &address})
		require.NoError(t, err, address)
		read, err := cp.GetModelConnection(user)
		require.NoError(t, err)
		gateway, ok := read.Connection.AsGateway()
		require.True(t, ok)
		assert.Equal(t, address, gateway.GatewayAddr, "accepted addresses retain their exact text")
	}
	before, err := cp.GetModelConnection(user)
	require.NoError(t, err)
	for _, address := range []string{
		":9090", "model.local", "model.local:", "https://model.local:9090", "model.local/path:9090",
		"model.local:0", "model.local:65536", "model.local:-1", "model.local:+1", "model.local:9e3",
		" model.local:9090", "model.local:9090 ", "model .local:9090", "model.local:\t9090", "model\u2003.local:9090",
	} {
		t.Run(address, func(t *testing.T) {
			_, err := cp.ConfigureModel(user, &genhighbay.ConfigureModelPayload{GatewayAddr: &address})
			assert.Equal(t, "unprocessable", goaErrorName(err))
			assert.NotContains(t, err.Error(), address, "refusals do not echo a submitted address")
			after, err := cp.GetModelConnection(user)
			require.NoError(t, err)
			assert.Equal(t, before, after)
		})
	}
	handler := NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{"tok": {ID: "alice@example.com"}}))
	body := `{"gateway_addr":"https://secret-address.invalid:9090"}`
	req := httptest.NewRequest(http.MethodPost, "/cp1/model", strings.NewReader(body))
	workflowAuthorization(req, "tok")
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	assert.Equal(t, http.StatusUnprocessableEntity, response.Code)
	assert.NotContains(t, response.Body.String(), "secret-address")
	after, err := cp.GetModelConnection(user)
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

// TestEndedLiveTargetRetainsOnlyItsPublicObservation covers read/reload,
// refusal preservation, successful Stop and server restart lifetimes.
func TestEndedLiveTargetRetainsOnlyItsPublicObservation(t *testing.T) {
	t.Parallel()
	cp, root := newLiveControlPlane(t, "serve-settings")
	const header = "X-Test-Secret: sentinel-ended-header-a71b"
	handOverSettings(t, cp, &genhighbay.HandOverModelSettingsPayload{Anthropic: map[string]string{
		"ANTHROPIC_API_KEY":        sentinelKey,
		"ANTHROPIC_AUTH_TOKEN":     sentinelToken,
		"ANTHROPIC_BASE_URL":       sentinelURL,
		"ANTHROPIC_CUSTOM_HEADERS": header,
	}})
	builder := asCaller("alice@example.com", CallerBuilder)
	commit := strings.Repeat("a", 40)
	started, err := cp.StartLiveTarget(builder, &genhighbay.StartLiveTargetPayload{
		ChangeID: liveTestChangeID, CandidateCommit: commit,
	})
	require.NoError(t, err)
	_, err = draft(builder, cp, fakePromptID, "A private prompt draft.")
	require.NoError(t, err)
	running := readRunning(t, cp)
	target := boundTargetForTest(cp)
	key := target.key
	log, err := os.ReadFile(filepath.Join(target.proc.Dir(), "executor.log"))
	require.NoError(t, err)
	for _, held := range []string{sentinelKey, sentinelToken, sentinelURLCred, header} {
		assert.Contains(t, string(log), held, "the stored evaluator actually printed each held setting")
	}
	if response, err := http.Post(started.URL+"/exit", "text/plain", nil); err == nil {
		require.NoError(t, response.Body.Close())
	}
	require.Eventually(t, func() bool { return cp.liveTargetState().Kind() == genhighbay.LiveTargetLifecycleKindEnded },
		30*time.Second, 20*time.Millisecond)
	read, err := cp.GetLiveTarget(builder)
	require.NoError(t, err)
	ended, ok := read.LiveTarget.AsEnded()
	require.True(t, ok)
	assert.Equal(t, commit, ended.CandidateCommit)
	assert.Equal(t, running.StartedAt, ended.StartedAt)
	assert.False(t, parseLiveTime(t, ended.EndedAt).Before(parseLiveTime(t, ended.StartedAt)))
	assert.Contains(t, ended.Message, "exact cause is unavailable")
	assert.Contains(t, ended.Message, "start")
	assert.Nil(t, boundTargetForTest(cp))
	cp.liveMu.Lock()
	assert.Nil(t, cp.owned, "confirmed cleanup releases the process owner")
	cp.liveMu.Unlock()
	cp.bindMu.RLock()
	assert.Nil(t, cp.shown, "the retained notice must not keep a process/key/settings/draft-bearing target")
	cp.bindMu.RUnlock()
	dirs, err := verifyrun.LeftoverLiveDirs(root)
	require.NoError(t, err)
	assert.Empty(t, dirs)
	_, err = draft(builder, cp, fakePromptID, "A later draft.")
	assert.Equal(t, "live_target_ended", goaErrorName(err))
	_, err = cp.StartLiveTarget(asCaller("bob@example.com", CallerBuilder), &genhighbay.StartLiveTargetPayload{
		ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("b", 40),
	})
	assert.Equal(t, "forbidden", goaErrorName(err))
	again, err := cp.GetLiveTarget(builder)
	require.NoError(t, err)
	assert.Equal(t, read, again, "reads and a refused start keep the original observation")
	server := httptest.NewServer(NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{"tok": {ID: "alice@example.com"}})))
	t.Cleanup(server.Close)
	for range 2 {
		status, body := getWithToken(t, server.URL+"/live-target", "tok-builder")
		require.Equal(t, http.StatusOK, status)
		var result struct {
			LiveTarget map[string]any `json:"live_target"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &result))
		assert.Len(t, result.LiveTarget, 6, "state plus exactly the five public observation fields")
		assert.Equal(t, "ended", result.LiveTarget["state"])
		assert.Equal(t, string(running.AppID), result.LiveTarget["app_id"], "the notice names the app that ran")
		for _, private := range []string{started.URL, key, "A private prompt draft.", fakePromptID, sentinelKey, sentinelToken, sentinelURL, sentinelURLCred, header, "sentinel-ended-header-a71b"} {
			assert.NotContains(t, body, private)
		}
	}
	stopped, err := cp.StopLiveTarget(builder, &genhighbay.StopLiveTargetPayload{CandidateCommit: commit})
	require.NoError(t, err)
	assert.False(t, stopped.Stopped)
	assert.Contains(t, stopped.Message, "cleared")
	assert.Equal(t, genhighbay.LiveTargetLifecycleKindNone, cp.liveTargetState().Kind())
	_, err = draft(builder, cp, fakePromptID, "After clearing.")
	assert.Equal(t, "no_live_target", goaErrorName(err))
	// End another launch and restart while its notice is still present, so
	// the reopened none state proves the notice was not saved to the card store.
	started, err = cp.StartLiveTarget(builder, &genhighbay.StartLiveTargetPayload{
		ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("b", 40),
	})
	require.NoError(t, err)
	if response, err := http.Post(started.URL+"/exit", "text/plain", nil); err == nil {
		require.NoError(t, response.Body.Close())
	}
	require.Eventually(t, func() bool { return cp.liveTargetState().Kind() == genhighbay.LiveTargetLifecycleKindEnded },
		30*time.Second, 20*time.Millisecond)
	require.NoError(t, cp.Close())
	reopened, err := newControlPlaneFixture(Options{CardsDir: filepath.Dir(root), WorkspaceDir: cp.initialWorkspaceRoot, Team: testTeamBinding()})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
	assert.Equal(t, genhighbay.LiveTargetLifecycleKindNone, reopened.liveTargetState().Kind(), "an ended notice is not durable history")
}

// TestEndedPublicationNeverLooksLikeNoTarget coordinates output EOF with
// cleanup and exercises both read consumers throughout the transition.
func TestEndedPublicationNeverLooksLikeNoTarget(t *testing.T) {
	t.Parallel()
	cp, _ := newLiveControlPlane(t, "serve")
	builder := asCaller("alice@example.com", CallerBuilder)
	started, err := cp.StartLiveTarget(builder, &genhighbay.StartLiveTargetPayload{
		ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40),
	})
	require.NoError(t, err)
	target := boundTargetForTest(cp)
	cp.liveMu.Lock()
	locked := true
	defer func() {
		if locked {
			cp.liveMu.Unlock()
		}
	}()
	if response, err := http.Post(started.URL+"/exit", "text/plain", nil); err == nil {
		require.NoError(t, response.Body.Close())
	}
	select {
	case <-target.proc.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the fake target did not close its output")
	}
	read, err := cp.GetLiveTarget(builder)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.LiveTargetLifecycleKindRunning, read.LiveTarget.Kind(), "cleanup is still waiting for liveMu")
	_, err = draft(builder, cp, fakePromptID, "After output ended.")
	assert.Equal(t, "live_target_ended", goaErrorName(err))
	cp.liveMu.Unlock()
	locked = false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		read, err = cp.GetLiveTarget(builder)
		require.NoError(t, err)
		assert.Contains(t, []genhighbay.LiveTargetLifecycleKind{genhighbay.LiveTargetLifecycleKindRunning, genhighbay.LiveTargetLifecycleKindEnded}, read.LiveTarget.Kind(),
			"confirmed cleanup publishes ended atomically, without an intermediate none")
		_, err = draft(builder, cp, fakePromptID, "During cleanup.")
		assert.Equal(t, "live_target_ended", goaErrorName(err), "the end is never mistaken for a target that never ran")
		if read.LiveTarget.Kind() == genhighbay.LiveTargetLifecycleKindEnded {
			return
		}
	}
	t.Fatal("confirmed cleanup did not publish the ended observation")
}

// TestAcceptedReplacementDoesNotReviveTheOlderEnd verifies an accepted new
// attempt owns its failure, even when the executor cannot be launched, and that
// the failure is gone once a later start is accepted.
func TestAcceptedReplacementDoesNotReviveTheOlderEnd(t *testing.T) {
	t.Parallel()
	cp, _ := newLiveControlPlane(t, "serve")
	builder := asCaller("alice@example.com", CallerBuilder)
	started, err := cp.StartLiveTarget(builder, &genhighbay.StartLiveTargetPayload{
		ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("a", 40),
	})
	require.NoError(t, err)
	if response, err := http.Post(started.URL+"/exit", "text/plain", nil); err == nil {
		require.NoError(t, response.Body.Close())
	}
	require.Eventually(t, func() bool { return cp.liveTargetState().Kind() == genhighbay.LiveTargetLifecycleKindEnded },
		30*time.Second, 20*time.Millisecond)
	cp.liveMu.Lock()
	working := cp.liveCommand
	cp.liveCommand = []string{filepath.Join(t.TempDir(), "missing-executor")}
	cp.liveMu.Unlock()
	_, err = cp.StartLiveTarget(builder, &genhighbay.StartLiveTargetPayload{
		ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("b", 40),
	})
	assert.Equal(t, "live_target_failed", goaErrorName(err))
	failed, ok := cp.liveTargetState().AsStartFailed()
	require.True(t, ok, "an older end cannot describe the new failed launch")
	assert.Equal(t, strings.Repeat("b", 40), failed.CandidateCommit)
	assert.Equal(t, err.Error(), failed.Message)
	_, err = draft(builder, cp, fakePromptID, "After a refused launch.")
	assert.Equal(t, "no_live_target", goaErrorName(err))

	cp.liveMu.Lock()
	cp.liveCommand = working
	cp.liveMu.Unlock()
	_, err = cp.StartLiveTarget(builder, &genhighbay.StartLiveTargetPayload{
		ChangeID: liveTestChangeID, CandidateCommit: strings.Repeat("b", 40),
	})
	require.NoError(t, err)
	_, err = cp.StopLiveTarget(builder, &genhighbay.StopLiveTargetPayload{CandidateCommit: strings.Repeat("b", 40)})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.LiveTargetLifecycleKindNone, cp.liveTargetState().Kind(),
		"a failed start that a later start replaced never returns")
}

// TestLiveWithoutVerificationKeepsItsUnavailableRefusal covers an embedding
// that supplies a launch command but no verification profile.
func TestLiveWithoutVerificationKeepsItsUnavailableRefusal(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{Live: &LiveConfig{Command: []string{"unused"}}})
	_, err := cp.StartLiveTarget(asCaller("alice@example.com", CallerBuilder), &genhighbay.StartLiveTargetPayload{
		ChangeID: "unknown", CandidateCommit: strings.Repeat("a", 40),
	})
	assert.Equal(t, "live_target_unavailable", goaErrorName(err))
}
