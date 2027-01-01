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
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/goadesign/highbay/internal/testchange"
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

// beginJourneyChange asks the authenticated Architect tool for the change
// identity the rest of a journey uses.
func beginJourneyChange(t *testing.T, ctx context.Context, client *genmcphighbay.Client, words string) string {
	t.Helper()
	raw, err := genhighbaytools.MarshalBeginChangePayload(&genhighbaytools.BeginChangePayload{Brief: words})
	require.NoError(t, err)
	brief, err := testchange.OpenedRequest(genhighbay.DecodeBegunChange(trustedSuiteCall(t, ctx, client, "begin_change", raw)))
	require.NoError(t, err)
	return brief.ChangeID
}

// studioWaiverAgreement opens the owner's proposal and returns what the
// Agreement control shows: the review it offers to waive and the choices that
// agreeing saves or ends.
func studioWaiverAgreement(
	t *testing.T, ctx context.Context,
	readStudio func(context.Context, *genhighbay.GetStudioSnapshotPayload) (*genhighbay.StudioSnapshot, error),
	proposal *genhighbay.ChangeCard,
) *genhighbay.StudioAgreementReadiness {
	t.Helper()
	snapshot, err := readStudio(ctx, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &proposal.ChangeID, RequestRevision: &proposal.RequestRevision,
	})
	require.NoError(t, err)
	require.NotNil(t, snapshot.Agreement)
	require.NotNil(t, snapshot.Agreement.Review)
	require.Equal(t, "skeptic_running", snapshot.Agreement.State)
	require.NotNil(t, snapshot.Agreement.ReviewID)
	require.NotEmpty(t, *snapshot.Agreement.ReviewID)
	return snapshot.Agreement
}

// trustedSuiteRefresh selects an actual succeeded draft evaluation through
// public MCP before a module-backed proposal. The caller owns the wait limit.
func trustedSuiteRefresh(
	t *testing.T, ctx context.Context, client *genmcphighbay.Client,
) *genhighbay.StoryRefresh {
	t.Helper()
	refresh, err := genhighbay.DecodeStoryRefresh(trustedSuiteCall(t, ctx, client, "refresh_story", []byte(`{}`)))
	require.NoError(t, err)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for refresh.State == "running" {
		select {
		case <-ctx.Done():
			t.Fatalf("Story refresh did not finish: %v", ctx.Err())
		case <-ticker.C:
		}
		refresh, err = genhighbay.DecodeStoryRefresh(trustedSuiteCall(t, ctx, client, "get_story_refresh", []byte(`{}`)))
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
		"suite_command":    designeval.SuiteCommandPackage(modulePath),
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
func assertVerifyRefusedWithoutBuild(
	t *testing.T, client *genmcphighbay.Client, cp *controlplane.ControlPlane,
	runsDir, owner, candidateCommit string,
) {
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
	changeID := beginJourneyChange(t, stepContext(t, journeyQuickWait), client, "Keep answering price questions.")
	args, err := genhighbay.EncodeProposeChangePayload(&genhighbay.ProposeChangePayload{
		ChangeID: changeID, StoryRefreshOpID: refresh.OpID,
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
	proposed, err := testchange.OpenedDesignCard(genhighbay.DecodeSavedDesign(trustedSuiteCall(t, stepContext(t, journeyQuickWait), client, "propose_change", args)))
	require.NoError(t, err)
	ownerCtx := controlplane.WithPrincipal(stepContext(t, journeyQuickWait), controlplane.Principal{
		ID: owner, CallerID: "user", Kind: controlplane.CallerUser,
	})
	agreement := studioWaiverAgreement(t, ownerCtx, cp.GetStudioSnapshot, proposed)
	// This fixture exercises build admission without a Skeptic agent.
	args, err = genhighbay.EncodeConfirmIntentPayload(&genhighbay.ConfirmIntentPayload{
		ChangeID:             changeID,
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
	card, err := genhighbay.DecodeChangeCard(trustedSuiteCall(t, stepContext(t, journeyQuickWait), client, "confirm_intent", args))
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
	runs, _, err := verifyrun.List(runsDir, owner, changeID)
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
