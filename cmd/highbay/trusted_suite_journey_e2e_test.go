//go:build e2e

// This file supplies the real verification and check helper subprocess
// entrypoints and the fixtures for the starter's authenticated MCP journey,
// without a second scaffold build.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbaytools "github.com/goadesign/highbay/gen/highbay/toolsets/highbay"
	genmcphighbay "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// journeyOwnerWait bounds each client wait on a server-owned operation in
// these journeys: the owner's own limit, defaultProjectVerifyTimeout, which
// serveOptions gives a live start and writeStarterVerification stores as a
// verification run's timeout, plus the owner's stop path (stop grace 45s,
// group stop 30s, executor wait 5s). The owner therefore reports its own
// timeout or terminal state first when it can; the wait does not guarantee
// the owner finished if its I/O fails.
const journeyOwnerWait = defaultProjectVerifyTimeout + 2*time.Minute

// journeyQuickWait is the upper bound on one step that builds, generates,
// evaluates and starts nothing: a call that reads or writes the server's
// stored state (a proposal, a confirmation, a refusal), a prompt draft sent
// to a running live copy, or a git read. It does not measure speed: it is
// generous enough for a slow machine and exists so that a step that hangs
// fails under its own name.
const journeyQuickWait = 3 * time.Minute

// trustedSuiteCommit commits only the harmless evaluator comment and returns
// the full candidate commit ID. Its git commands run with testGitEnv: no
// inherited GIT_* variable, so they act only on the repository at dir, and
// the fixed test identity.
func trustedSuiteCommit(t *testing.T, dir string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for _, args := range [][]string{
		{"add", "eval/design/design.go"},
		{"commit", "-qm", "Add evaluator design comment"},
	} {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = testGitEnv()
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--verify", "HEAD^{commit}")
	cmd.Dir = dir
	cmd.Env = testGitEnv()
	out, err := cmd.Output()
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}

// trustedSuiteCall returns a successful real MCP tool result. Tool failures
// remain builder-safe; private evaluator logs are never printed by this helper.
func trustedSuiteCall(t *testing.T, ctx context.Context, client *genmcphighbay.Client,
	name string, args []byte,
) json.RawMessage {
	t.Helper()
	result, err := client.ToolsCall(ctx, &genmcphighbay.ToolsCallPayload{Name: name, Arguments: args})
	require.NoError(t, err)
	complete, ok := result.Outcome.AsComplete()
	require.True(t, ok, "%s must complete in this call", name)
	require.False(t, complete.IsError != nil && *complete.IsError, "%s: %s", name, toolErrorText(complete.Content))
	return complete.StructuredContent
}

// trustedSuiteRefresh selects an actual succeeded draft evaluation through
// public MCP before a module-backed proposal. The caller owns the wait limit.
func trustedSuiteRefresh(
	t *testing.T, ctx context.Context, client *genmcphighbay.Client,
) *genhighbay.StoryRefreshResult {
	t.Helper()
	refresh, err := genhighbay.DecodeStoryRefreshResult(trustedSuiteCall(t, ctx, client, "refresh_story", []byte(`{}`)))
	require.NoError(t, err)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for refresh.State == "running" {
		select {
		case <-ctx.Done():
			t.Fatalf("Story refresh did not finish: %v", ctx.Err())
		case <-ticker.C:
		}
		refresh, err = genhighbay.DecodeStoryRefreshResult(trustedSuiteCall(t, ctx, client, "get_story_refresh", []byte(`{}`)))
		require.NoError(t, err)
	}
	if refresh.State != "succeeded" && refresh.Diagnostic != nil {
		t.Fatalf("Story refresh %s: %s", refresh.State, *refresh.Diagnostic)
	}
	require.Equal(t, "succeeded", refresh.State)
	require.NotNil(t, refresh.OpID)
	return refresh
}

// stepContext returns a context that ends after wait, or with the test, for
// one step of a journey. Each step gets its own, created immediately before
// the step, so the time an earlier step took never shortens a later step's
// wait, and a deadline error names the step that outlasted its own wait.
func stepContext(t *testing.T, wait time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), wait)
	t.Cleanup(cancel)
	return ctx
}

// toolErrorText joins the text items of an MCP tool result, the
// builder-safe message a failing tool returns, so a test failure shows it.
func toolErrorText(content []*genmcphighbay.ContentItem) string {
	var texts []string
	for _, item := range content {
		if item != nil && item.Text != nil {
			texts = append(texts, *item.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// writeStarterVerification stores, through CLI management before the next
// server start, the operator's verification settings for the starter at dir:
// its service and test modules, with the tests at suiteCommit run by their
// generated entry point. With them, the project verifies every
// change with that evaluator after its builder has read the open build.
func writeStarterVerification(t *testing.T, workspace, dir, modulePath, suiteCommit string) {
	t.Helper()
	t.Chdir(workspace)
	layout, err := scaffold.LayoutForModule(modulePath)
	require.NoError(t, err)
	settings, err := json.Marshal(map[string]any{
		"candidate_repo":   dir,
		"candidate_module": ".",
		"binaries":         map[string]string{layout.Service: layout.CandidatePackage},
		"suite_repo":       dir,
		"suite_commit":     suiteCommit,
		"suite_module":     scaffold.SuiteDir,
		"suite_command":    layout.GeneratedSuiteCommand(),
		"timeout":          defaultProjectVerifyTimeout.String(),
	})
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "verification.json")
	require.NoError(t, os.WriteFile(path, settings, 0o600))
	require.NoError(t, runProjectSettings("verification", []string{"set", path}, io.Discard))
}

// assertVerifyRefusedWithoutBuild proposes and confirms changeID through MCP
// on a server without stored verification settings, and checks that
// verify_change of candidateCommit is refused, naming the build the user
// starts, and that runsDir holds no run of changeID for owner. The Story
// refresh waits within journeyStepWait, which outlasts the server's own limit
// on a Story evaluation; each later call waits within journeyQuickWait.
func assertVerifyRefusedWithoutBuild(t *testing.T, client *genmcphighbay.Client, runsDir, owner, changeID, candidateCommit string) {
	t.Helper()
	draft, err := genhighbay.DecodeDraftUpdateResult(trustedSuiteCall(
		t, stepContext(t, journeyQuickWait), client, "update_draft", []byte(`{}`)))
	require.NoError(t, err)
	path := filepath.Join(draft.DraftFolder, "design", "stories", "prices.go")
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	const old = "The helper answers $1.25 from the catalog."
	require.Contains(t, string(body), old)
	updated := strings.Replace(string(body), old, "The helper states the price in dollars: $1.25.", 1)
	require.NoError(t, os.WriteFile(path, []byte(updated), 0o600))
	refresh := trustedSuiteRefresh(t, stepContext(t, journeyStepWait), client)
	args, err := genhighbay.EncodeProposeChangePayload(&genhighbay.ProposeChangePayload{
		ChangeID: changeID, Prompt: "Keep answering price questions.", StoryRefreshOpID: refresh.OpID,
		Analysis: &genhighbay.CP1Analysis{
			Summary:     "The helper keeps answering price questions through the price API.",
			Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
			Examples: []*genhighbay.CP1AnalysisExample{{
				Scenario: "Price question", InputSummary: "Ask for an item's price.",
				ExpectedOutcome: "Return its price.", VerificationKind: "deterministic",
			}},
			PreservedBehaviors: []string{"The price API remains available."},
		},
	})
	require.NoError(t, err)
	proposed, err := genhighbay.DecodeChangeCardResult(trustedSuiteCall(t, stepContext(t, journeyQuickWait), client, "propose_change", args))
	require.NoError(t, err)
	args, err = genhighbay.EncodeConfirmIntentPayload(&genhighbay.ConfirmIntentPayload{
		ChangeID: changeID, RequestRevision: proposed.RequestRevision, Answers: map[string]string{}, Examples: proposed.Examples,
		WaiveSkeptic: true, // This fixture exercises build admission without a Skeptic agent.
	})
	require.NoError(t, err)
	card, err := genhighbay.DecodeChangeCardResult(trustedSuiteCall(t, stepContext(t, journeyQuickWait), client, "confirm_intent", args))
	require.NoError(t, err)
	args, err = genhighbay.EncodeVerifyChangePayload(&genhighbay.VerifyChangePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, CandidateCommit: candidateCommit,
	})
	require.NoError(t, err)
	result, err := client.ToolsCall(stepContext(t, journeyQuickWait), &genmcphighbay.ToolsCallPayload{Name: "verify_change", Arguments: args})
	require.NoError(t, err)
	complete, ok := result.Outcome.AsComplete()
	require.True(t, ok)
	require.True(t, complete.IsError != nil && *complete.IsError, "verify_change without a build is refused")
	assert.Contains(t, toolErrorText(complete.Content), "change \""+changeID+"\" has no build with a test writer")
	assert.Contains(t, toolErrorText(complete.Content), "the user starts a build on the views page")
	runs, err := verifyrun.List(runsDir, owner, changeID)
	require.NoError(t, err)
	assert.Empty(t, runs, "no run is accepted")
}

// writeStarterPromotion stores promotion settings through CLI management before the
// next server start. Reports use project-owned storage and staged releases remain
// outside the workspace.
func writeStarterPromotion(t *testing.T, workspace, service string) promotionFile {
	t.Helper()
	t.Chdir(workspace)
	state, err := fixtureProjectState(workspace)
	require.NoError(t, err)
	promotion := promotionFile{
		ReportDir:  filepath.Join(state.Dir, "reports"),
		ReleaseDir: filepath.Join(t.TempDir(), "releases"),
		Binaries:   []string{service},
	}
	require.NoError(t, os.Mkdir(promotion.ReleaseDir, 0o700))
	raw, err := json.Marshal(map[string]any{
		"release_dir": promotion.ReleaseDir,
		"binaries":    promotion.Binaries,
	})
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "promotion.json")
	require.NoError(t, os.WriteFile(path, raw, 0o600))
	require.NoError(t, runProjectSettings("promotion", []string{"set", path}, io.Discard))
	return promotion
}

// assertTrustedSuiteJourney walks the Change Card journey a coding agent
// follows through MCP on a server with no model provider key: propose_change
// with the agent's own analysis (one open question), confirm_intent with the
// answer, start and stop a real live candidate for that confirmed change,
// preview_architecture of the workspace design, verify_change of the
// candidate, and approve_merge of the
// passed report against the operator's promotion configuration. It checks the
// saved plan and full report retain the operator's suite commit and the
// confirmed revision. The operator stages the binaries that verification
// built and measured for the candidate commit, copied from the run's retained
// work directory into a complete <release_dir>/<commit>/ published by one
// rename; nothing is rebuilt, and no suite payload is replaced or executed
// again.
func assertTrustedSuiteJourney(t *testing.T, client *genmcphighbay.Client, user *genhighbay.Client,
	projectDir, cardsDir, runsDir, suiteCommit, changeID string, promotion promotionFile,
) {
	t.Helper()
	setupCtx, cancelSetup := context.WithTimeout(t.Context(), journeyOwnerWait)
	defer cancelSetup()
	// This journey starts its build itself, so it holds the build queue first:
	// agreeing would otherwise start the build.
	_, err := user.SetBuildPaused(setupCtx, &genhighbay.SetBuildPausedPayload{Paused: true})
	require.NoError(t, err)
	phaseStart := time.Now()
	refresh := trustedSuiteRefresh(t, setupCtx, client)
	t.Logf("refresh: %s", time.Since(phaseStart))
	args, err := genhighbay.EncodeProposeChangePayload(&genhighbay.ProposeChangePayload{
		ChangeID: changeID, Prompt: "Keep answering price questions.", StoryRefreshOpID: refresh.OpID,
		Analysis: &genhighbay.CP1Analysis{
			Summary: "The helper keeps answering price questions through the price API.",
			Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{{
				Question: "Should the helper quote prices for items that are out of stock?",
				Options:  []string{"Quote the price", "Say the item is unavailable"},
			}},
			Examples: []*genhighbay.CP1AnalysisExample{{
				Scenario: "Price question", InputSummary: "Ask for an item's price.",
				ExpectedOutcome: "Return its price.", VerificationKind: "deterministic",
			}},
			PreservedBehaviors: []string{"The price API remains available."},
		},
	})
	require.NoError(t, err)
	proposed, err := genhighbay.DecodeChangeCardResult(trustedSuiteCall(t, setupCtx, client, "propose_change", args))
	require.NoError(t, err)
	require.Equal(t, controlplane.StatusNeedsConfirmation, proposed.Status)
	require.Len(t, proposed.Ambiguities, 1)
	require.Len(t, proposed.Examples, 1)
	assert.Equal(t, "check_01", proposed.Examples[0].ID, "Highbay assigns the example ID")
	args, err = genhighbay.EncodeConfirmIntentPayload(&genhighbay.ConfirmIntentPayload{
		ChangeID: changeID, RequestRevision: proposed.RequestRevision,
		Answers:  map[string]string{proposed.Ambiguities[0].ID: "Quote the price"},
		Examples: proposed.Examples,
	})
	require.NoError(t, err)
	card, err := genhighbay.DecodeChangeCardResult(trustedSuiteCall(t, setupCtx, client, "confirm_intent", args))
	require.NoError(t, err)
	require.Equal(t, controlplane.StatusConfirmed, card.Status)
	phaseStart = time.Now()
	startedBuild, err := user.StartBuild(setupCtx, &genhighbay.StartBuildPayload{
		ChangeID: changeID, RequestRevision: card.RequestRevision,
	})
	t.Logf("start build: %s", time.Since(phaseStart))
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, startedBuild.Build.RequestRevision)
	args, err = genhighbaytools.MarshalGetBuilderAssignmentPayload(&genhighbaytools.GetBuilderAssignmentPayload{ChangeID: changeID})
	require.NoError(t, err)
	assignment, err := genhighbay.DecodeBuilderAssignment(trustedSuiteCall(t, setupCtx, client, "get_builder_assignment", args))
	require.NoError(t, err)
	require.True(t, assignment.Read)
	require.NotEqual(t, projectDir, assignment.WorkingFolder)
	// The stored evaluator stays at suiteCommit. The builder authors a distinct
	// candidate on its numbered branch without changing the user's project.
	projectDesignPath := filepath.Join(projectDir, "eval", "design", "design.go")
	projectDesign, err := os.ReadFile(projectDesignPath)
	require.NoError(t, err)
	designPath := filepath.Join(assignment.WorkingFolder, "eval", "design", "design.go")
	design, err := os.ReadFile(designPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(designPath, append(design, []byte("\n// Candidate authored in the builder's working copy.\n")...), 0o644))
	candidateCommit := trustedSuiteCommit(t, assignment.WorkingFolder)
	assert.NotEqual(t, suiteCommit, candidateCommit)
	unchanged, err := os.ReadFile(projectDesignPath)
	require.NoError(t, err)
	assert.Equal(t, string(projectDesign), string(unchanged), "the builder leaves the user's evaluator design untouched")

	liveCtx, cancelLive := context.WithTimeout(t.Context(), journeyOwnerWait)
	defer cancelLive()
	args, err = genhighbay.EncodeStartLiveTargetPayload(&genhighbay.StartLiveTargetPayload{
		ChangeID: card.ChangeID, CandidateCommit: candidateCommit,
	})
	require.NoError(t, err)
	phaseStart = time.Now()
	started, err := genhighbay.DecodeLiveTargetResult(trustedSuiteCall(t, liveCtx, client, "start_live_target", args))
	t.Logf("start live target: %s", time.Since(phaseStart))
	require.NoError(t, err)
	assert.Equal(t, candidateCommit, started.CandidateCommit)
	assert.NotEmpty(t, started.URL)
	liveDirs, err := verifyrun.LeftoverLiveDirs(filepath.Join(cardsDir, "live"))
	require.NoError(t, err)
	require.Len(t, liveDirs, 1)
	planJSON, err := os.ReadFile(filepath.Join(liveDirs[0], "live.json"))
	require.NoError(t, err)
	var live verifyrun.LiveRequest
	require.NoError(t, json.Unmarshal(planJSON, &live))
	assert.Equal(t, candidateCommit, live.Plan.CandidateCommit)
	assert.Equal(t, suiteCommit, live.Plan.SuiteCommit)
	stopCtx, cancelStop := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancelStop()
	phaseStart = time.Now()
	stopped, err := genhighbay.DecodeStopLiveTargetResult(trustedSuiteCall(t, stopCtx, client, "stop_live_target", []byte(`{}`)))
	t.Logf("stop live target: %s", time.Since(phaseStart))
	require.NoError(t, err)
	assert.True(t, stopped.Stopped)
	liveDirs, err = verifyrun.LeftoverLiveDirs(filepath.Join(cardsDir, "live"))
	require.NoError(t, err)
	assert.Empty(t, liveDirs, "stopping the live target removes its processes and directory")

	args, err = genhighbay.EncodePreviewArchitecturePayload(&genhighbay.PreviewArchitecturePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	previewCtx, cancelPreview := context.WithTimeout(t.Context(), journeyOwnerWait)
	defer cancelPreview()
	phaseStart = time.Now()
	preview, err := genhighbay.DecodeArchitecturePreviewResult(trustedSuiteCall(t, previewCtx, client, "preview_architecture", args))
	t.Logf("preview architecture: %s", time.Since(phaseStart))
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, preview.RequestRevision)
	assert.NotEmpty(t, preview.Containers, "the starter's design declares its service")
	args, err = genhighbay.EncodeVerifyChangePayload(&genhighbay.VerifyChangePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, CandidateCommit: candidateCommit,
	})
	require.NoError(t, err)
	// Verification owns a fresh allowance; live startup and architecture
	// evaluation above must not consume the run's observation budget.
	verificationCtx, cancelVerification := context.WithTimeout(t.Context(), journeyOwnerWait)
	defer cancelVerification()
	phaseStart = time.Now()
	run, err := genhighbay.DecodeVerificationStatusResult(trustedSuiteCall(t, verificationCtx, client, "verify_change", args))
	require.NoError(t, err)
	require.NotEmpty(t, run.RunID)
	runID := run.RunID
	// A failed assertion must not remove t.TempDir while a detached run is
	// still writing; the run's own saved timeout stops it.
	defer drainTrustedSuiteRun(runsDir, runID, cardsDir, runsDir)
	args, err = genhighbay.EncodeGetVerificationPayload(&genhighbay.GetVerificationPayload{RunID: runID})
	require.NoError(t, err)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	var done *genhighbay.VerificationCompleted
	for {
		require.Equal(t, runID, run.RunID)
		assert.Equal(t, card.ChangeID, run.ChangeID)
		assert.Equal(t, card.RequestRevision, run.RequestRevision)
		assert.Equal(t, candidateCommit, run.CandidateCommit)
		assert.Equal(t, suiteCommit, run.SuiteCommit)
		assert.Equal(t, genhighbay.NewTestSourceEvaluator(&genhighbay.OperatorEvaluatorTests{}), run.TestSource, "the operator's evaluator runs")
		if completed, ok := run.State.AsCompleted(); ok {
			done = completed
			break
		}
		if failed, ok := run.State.AsNotCompleted(); ok {
			t.Fatalf("verification ended without a report: %+v", failed)
		}
		_, running := run.State.AsRunning()
		require.True(t, running, "unexpected verification state")
		select {
		case <-verificationCtx.Done():
			t.Fatalf("verification phase did not finish: %v", verificationCtx.Err())
		case <-ticker.C:
		}
		run, err = genhighbay.DecodeVerificationStatusResult(trustedSuiteCall(t, verificationCtx, client, "get_verification", args))
		require.NoError(t, err)
	}
	t.Logf("verify change: %s", time.Since(phaseStart))
	require.NotNil(t, done.Report)
	require.True(t, done.Report.Passed, "starter's scripted evaluator must pass")
	req, saved, err := verifyrun.Read(runsDir, run.RunID)
	require.NoError(t, err)
	require.Equal(t, verifyrun.StateCompleted, saved.Kind)
	assert.Equal(t, "operator@example.com", req.Owner)
	assert.Equal(t, card.ChangeID, req.ChangeID)
	assert.Equal(t, candidateCommit, req.Plan.CandidateCommit)
	assert.Equal(t, suiteCommit, req.Plan.SuiteCommit)
	assert.Equal(t, card.RequestRevision, req.Plan.RequestRevision)
	assert.Equal(t, promotion.ReportDir, req.Plan.ReportDir, "verification writes reports where the promotion target reads them")
	assert.Equal(t, candidateCommit, saved.Report.Binding.CandidateCommit)
	assert.Equal(t, suiteCommit, saved.Report.Binding.SuiteCommit)
	assert.Equal(t, card.RequestRevision, saved.Report.Binding.RequestRevision)
	assert.Equal(t, saved.Report.Digest, done.Report.ReportDigest)

	// The operator stages the binaries this verification built and measured
	// for the candidate commit, from the run's retained work directory, as one
	// complete <release_dir>/<commit>/ directory.
	staged := make(map[string]string, len(promotion.Binaries))
	for _, name := range promotion.Binaries {
		built, err := os.ReadFile(filepath.Join(req.Plan.WorkDir, "candidate-bin", name))
		require.NoError(t, err)
		require.Equal(t, saved.Report.Binding.Artifacts[name], digestOf(string(built)),
			"the staged %s is the binary the report measured", name)
		staged[name] = string(built)
	}
	publish(t, promotion.ReleaseDir, candidateCommit, staged)

	args, err = genhighbay.EncodeApproveMergePayload(&genhighbay.ApproveMergePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		CandidateCommit: candidateCommit, ReportDigest: done.Report.ReportDigest,
	})
	require.NoError(t, err)
	approvalCtx, cancelApproval := context.WithTimeout(t.Context(), journeyOwnerWait)
	defer cancelApproval()
	approved, err := genhighbay.DecodeChangeCardResult(trustedSuiteCall(t, approvalCtx, client, "approve_merge", args))
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, approved.RequestRevision, "approval does not change the card's revision")
	suiteID := promotion.Binaries[0] + "_acceptance"
	const environment = "scripted-model"
	want := &genhighbay.ApprovalItem{
		ApprovedBy:      "operator@example.com",
		ReportDigest:    done.Report.ReportDigest,
		CandidateCommit: candidateCommit,
		SuiteID:         suiteID,
		SuiteCommit:     suiteCommit,
		Environment:     environment,
		Artifacts:       saved.Report.Binding.Artifacts,
		ScenarioCount:   saved.Report.Counts.Required,
		TestSource:      genhighbay.NewApprovalTestSourceEvaluator(&genhighbay.OperatorEvaluatorTests{}),
	}
	assert.Equal(t, want, approved.Approval)
	assert.Nil(t, approved.UnverifiedApproval)
	assert.Equal(t, suiteID, saved.Report.Binding.SuiteID)
	assert.Equal(t, environment, saved.Report.Binding.Environment)

	args, err = genhighbay.EncodeGetChangePayload(&genhighbay.GetChangePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	read, err := genhighbay.DecodeChangeCardResult(trustedSuiteCall(t, approvalCtx, client, "get_change", args))
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, read.RequestRevision)
	assert.Equal(t, want, read.Approval, "the saved approval still matches the staged release")
	assert.Nil(t, read.UnverifiedApproval)
}

// closeRetaining closes the server, which stops its live target and removes
// its check containers. If Close fails or does not return within 45 seconds,
// a process may still use dirs, so it keeps them by exiting the test binary
// before t.TempDir cleanup.
func closeRetaining(cp *controlplane.ControlPlane, dirs ...string) {
	done := make(chan error, 1)
	go func() { done <- cp.Close() }()
	select {
	case err := <-done:
		if err != nil {
			retainAndExit(fmt.Errorf("close the server: %w", err), dirs...)
		}
	case <-time.After(45 * time.Second):
		retainAndExit(errors.New("the server did not close within 45s"), dirs...)
	}
}

// retainAndExit prints the kept directories and the reason, then exits the
// test binary so t.TempDir cleanup cannot delete what a still-running process
// may use.
func retainAndExit(reason error, dirs ...string) {
	fmt.Fprintf(os.Stderr, "e2e: kept %s: %v\n", strings.Join(dirs, ", "), reason)
	os.Exit(2)
}

// drainTrustedSuiteRun waits, even after an assertion failed, until the run
// has a saved report, the only terminal state that shows its supervisor
// finished and cleaned up, so t.TempDir cleanup never removes directories a
// detached run still uses. A run without a report may also be a supervisor
// that exited before writing its result, so its cleanup is uncertain; that,
// an unreadable or unexpected state, or no report within journeyOwnerWait
// keeps dirs by exiting the test binary before that cleanup.
func drainTrustedSuiteRun(runsDir, runID string, dirs ...string) {
	deadline := time.NewTimer(journeyOwnerWait)
	defer deadline.Stop()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		_, state, err := verifyrun.Read(runsDir, runID)
		if err != nil {
			retainAndExit(fmt.Errorf("read verification run %s: %w", runID, err), dirs...)
		}
		switch state.Kind {
		case verifyrun.StateCompleted:
			return
		case verifyrun.StateNotCompleted:
			retainAndExit(fmt.Errorf("verification run %s ended without a report, so its process cleanup is unconfirmed: %s", runID, state.Result.Summary), dirs...)
		case verifyrun.StateRunning:
		default:
			retainAndExit(fmt.Errorf("verification run %s is in unexpected state %s", runID, state.Kind), dirs...)
		}
		select {
		case <-deadline.C:
			retainAndExit(fmt.Errorf("verification run %s did not finish within %s", runID, journeyOwnerWait), dirs...)
		case <-ticker.C:
		}
	}
}
