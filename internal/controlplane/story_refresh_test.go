// This file tests bound-workspace Story refresh operations.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbaytools "github.com/goadesign/highbay/gen/highbay/toolsets/highbay"
	genmcpadapter "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestStoryRefreshDefersSpecificationRequirements tests the unbound result
// alongside the unchanged diagnostics the saved proposal will scope.
func TestStoryRefreshDefersSpecificationRequirements(t *testing.T) {
	t.Parallel()
	spec := &genhighbay.StudioDesignDiagnostic{
		Code: "missing_service_doc", TargetKey: new("orders"), Message: "Orders has no service specification.",
	}
	story := &genhighbay.StudioDesignDiagnostic{
		Code: "unresolved_key", TargetKey: new("submit_order"), Message: "The Story refers to an unknown step.",
	}

	// A successful unbound refresh points the Architect to the saved revision
	// for Agreement requirements. The original evidence remains available there.
	eval := &designeval.SystemEvaluation{
		Outcome: designeval.OutcomeSucceededWithDiagnostics, Diagnostics: []*genhighbay.StudioDesignDiagnostic{spec},
	}
	op := &storyRefreshOp{state: storyRefreshStateSucceeded, systemEval: eval, evalOutcome: eval.Outcome}
	result := storyRefreshResultFromOp(op, t.TempDir())
	assert.Empty(t, result.Diagnostics)
	assert.Equal(t, new(designeval.OutcomeSucceeded), result.EvalOutcome)
	assert.Contains(t, result.Message, "Open the saved revision")
	assert.Equal(t, []*genhighbay.StudioDesignDiagnostic{spec}, eval.Diagnostics)

	// Keep a real Story diagnostic visible both when evaluation completes
	// and when that problem is the cause of a failed refresh.
	eval.Diagnostics = append(eval.Diagnostics, story)
	result = storyRefreshResultFromOp(op, t.TempDir())
	assert.Equal(t, []*genhighbay.StudioDesignDiagnostic{story}, result.Diagnostics)
	assert.Equal(t, new(designeval.OutcomeSucceededWithDiagnostics), result.EvalOutcome)

	op.state, op.evalOutcome = storyRefreshStateFailed, designeval.OutcomeFailed
	op.diagnostic = firstSystemFailure(eval)
	result = storyRefreshResultFromOp(op, t.TempDir())
	assert.Equal(t, []*genhighbay.StudioDesignDiagnostic{story}, result.Diagnostics)
	assert.Equal(t, new(story.Message), result.Diagnostic)
	assert.Equal(t, new(designeval.OutcomeFailed), result.EvalOutcome)
}

// TestStoryRefreshChecksCommittedServiceImports follows the Architect from
// new service-design imports through correction in a later project commit.
// One reaches a package that is not shared constants, the other a package of
// another service, which Build would refuse after Agreement. A later syntax
// error in a platform-specific file gives only the Architect its exact cause.
// The committed sibling can still lack a specification when the proposal
// changes only the service that owns the corrected imports.
func TestStoryRefreshChecksCommittedServiceImports(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	files := studioTwoServiceModule(t)
	delete(files, "docs/design/beta.md")
	for _, key := range []string{"alpha", "beta"} {
		files["services/"+key+"/service.go"] = "package " + key + "\nimport _ \"example.com/studiobuild/gen/" + key + "\"\n"
	}
	const variant = "status/state_plan9.go"
	const design = "services/alpha/design/status.go"
	const shared = "example.com/studiobuild/status"
	const storage = "example.com/studiobuild/services/beta/storage"
	files["status/values.go"] = "package status\nconst Ready = 1\n"
	files["services/beta/storage/limits.go"] = "package storage\nconst Limit = 3\n"
	files[variant] = "package status\nvar Current int\n"
	writeWorkspaceFiles(t, repo, files)
	require.NoError(t, initCommittedFixtureGit(repo))
	cp := newControlPlane(t, Options{WorkspaceDir: repo})
	guide := asCaller(studioOwner, CallerGuide)
	readDraftForTest(t, cp)
	draft := filepath.Join(repo, draftFolderName)
	writeWorkspaceFiles(t, draft, map[string]string{
		design: "package design\nimport (\n\t\"" + shared + "\"\n\t\"" + storage + "\"\n)\n" +
			"const InitialStatus = status.Ready\nconst Limit = storage.Limit\n",
	})
	// The working copy is already fixed. Only the committed copy counts.
	writeWorkspaceFiles(t, repo, map[string]string{variant: "package status\nconst Busy = 2\n"})
	_, err := cp.RefreshStory(guide)
	require.NoError(t, err)
	cp.work.wait(storyRefreshWork)
	failed, err := cp.GetStoryRefresh(guide)
	require.NoError(t, err)
	require.Equal(t, storyRefreshStateFailed, failed.State, "%+v", failed)
	require.NotNil(t, failed.Diagnostic)
	assert.Contains(t, *failed.Diagnostic, design)
	assert.Contains(t, *failed.Diagnostic, shared)
	assert.Contains(t, *failed.Diagnostic, storage+" from another service. A design can import another service's design package")
	assert.Contains(t, *failed.Diagnostic, "shared constants rules.\n")
	assert.Contains(t, *failed.Diagnostic, "refresh_story")
	_, err = cp.adoptStoryRefresh(Principal{ID: studioOwner}, *failed.OpID)
	assert.ErrorContains(t, err, "failed")

	// The new name also proves the compiler uses the reconciled commit.
	writeWorkspaceFiles(t, repo, map[string]string{"status/values.go": "package status\nconst Accepted = 1\n"})
	productionBuildGit(t, repo, "commit", "-m", "Keep only constants", "--", variant, "status/values.go")
	_, err = cp.UpdateDraft(guide)
	require.NoError(t, err)
	writeWorkspaceFiles(t, draft, map[string]string{
		design: "package design\nimport \"" + shared + "\"\nconst InitialStatus = status.Accepted\n",
	})
	retried := mustRefreshStory(t, cp, guide)
	assert.NotEqual(t, *failed.OpID, *retried.OpID)
	assert.Len(t, retried.ServicePlacements, 2)

	// Save the successful proposal before breaking a variant the compiler skips.
	card, err := proposeWithBriefFixture(t, cp, guide, "Read the current status", &genhighbay.ProposeChangePayload{
		ChangeID: "read-status", StoryRefreshOpID: retried.OpID, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	saved := loadMetadataRecord(t, cp, card.ChangeID)
	require.Len(t, saved.systemEval.Diagnostics, 1)
	assert.True(t, isServiceSpecificationDiagnostic(saved.systemEval.Diagnostics[0]))
	assert.Equal(t, "beta", derefStr(saved.systemEval.Diagnostics[0].TargetKey))
	assert.False(t, saved.evaluation.reviewable(saved.systemEval), "the complete evaluation keeps the finding for Beta")
	assert.True(t, saved.latest().reviewableForSkeptic(), "the proposal affects Alpha and can start review")
	ready, err := cp.GetStudioSnapshot(guide, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &card.ChangeID, RequestRevision: &card.RequestRevision,
	})
	require.NoError(t, err)
	require.NotNil(t, ready.Agreement)
	assert.Equal(t, storyRefreshStateSucceeded, ready.RefreshState)
	assert.Empty(t, ready.Diagnostics)
	for _, blocker := range ready.Agreement.Blockers {
		assert.NotEqual(t, "missing_specification", blocker.Kind)
	}
	const invalidSyntax = "rawSyntaxMarker"
	writeWorkspaceFiles(t, repo, map[string]string{variant: "package status\nconst " + invalidSyntax + " = )\n"})
	productionBuildGit(t, repo, "commit", "-m", "Break the platform variant", "--", variant)
	_, err = cp.UpdateDraft(guide)
	require.NoError(t, err)
	started, err := cp.RefreshStory(guide)
	require.NoError(t, err)
	cp.work.wait(storyRefreshWork)
	inspection, err := cp.GetStoryRefresh(guide)
	require.NoError(t, err)
	assert.Equal(t, started.OpID, inspection.OpID)
	assert.Equal(t, storyRefreshStateFailed, inspection.State)
	require.NotNil(t, inspection.Diagnostic)
	assert.Contains(t, *inspection.Diagnostic, variant+" contains invalid Go syntax.")
	assert.Contains(t, *inspection.Diagnostic, "call update_draft")
	assert.Contains(t, *inspection.Diagnostic, "refresh_story again")
	assert.NotContains(t, *inspection.Diagnostic, repo)
	assert.NotContains(t, *inspection.Diagnostic, invalidSyntax)

	snapshot, err := cp.GetStudioSnapshot(asCaller(studioOwner, CallerUser),
		&genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
	require.NoError(t, err)
	assert.True(t, snapshot.Stale)
	assert.Equal(t, storyRefreshStateFailed, snapshot.RefreshState)
	require.NotEmpty(t, snapshot.Diagnostics)
	assert.Equal(t, studioRefreshError, snapshot.Diagnostics[0].Code)
	message := snapshot.Diagnostics[0].Message
	assert.Contains(t, message, "Could not inspect service design imports in the project commit.")
	assert.NotContains(t, message, variant)
	assert.NotContains(t, message, repo)
	require.NotNil(t, snapshot.Agreement)
	assert.Contains(t, snapshot.Agreement.Blockers, &genhighbay.StudioAgreementBlocker{
		Kind: "evaluation_failed", Message: "system design evaluation failed: " + message,
	})
}

// TestStoryRefreshNamesServicePlacementFailure refreshes a valid system
// design with an invalid committed service inventory. The refresh, previously
// evaluated proposal, Agreement and trace retain the safe cause.
func TestStoryRefreshNamesServicePlacementFailure(t *testing.T) {
	t.Parallel()
	const invalidField = "invalid_inventory_field"
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, studioTwoServiceModule(t))
	require.NoError(t, initCommittedFixtureGit(repo))

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	cp := newControlPlane(t, Options{WorkspaceDir: repo, TracerProvider: provider})
	guide := asCaller(studioOwner, CallerGuide)
	person := asCaller(studioOwner, CallerUser)
	files, _ := readDraftForTest(t, cp)
	previous := seedStudioAuthoredRefreshOp(t, cp, studioOwner, strings.Repeat("a", 32), "previous", baseStudioSystemEval(), files)
	card, err := proposeWithBriefFixture(t, cp, guide, "Record incident reports", &genhighbay.ProposeChangePayload{
		ChangeID: "incident-reports", StoryRefreshOpID: &previous, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	target := &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID}
	before, err := cp.GetStudioSnapshot(person, target)
	require.NoError(t, err)
	require.NotEmpty(t, before.Flows)

	writeWorkspaceFiles(t, repo, map[string]string{
		importguard.InventoryPath: `{"alpha":{"` + invalidField + `":true}}`,
	})
	productionBuildGit(t, repo, "add", "--", importguard.InventoryPath)
	productionBuildGit(t, repo, "commit", "-m", "Commit an invalid inventory")
	updated, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	require.Empty(t, updated.ToCorrect)

	started, err := cp.RefreshStory(guide)
	require.NoError(t, err)
	cp.work.wait(storyRefreshWork)
	failed, err := cp.GetStoryRefresh(guide)
	require.NoError(t, err)
	assert.Equal(t, started.OpID, failed.OpID)
	assert.Equal(t, storyRefreshStateFailed, failed.State)
	require.NotNil(t, failed.Diagnostic)
	assert.Contains(t, *failed.Diagnostic, "Story refresh failed while resolving service locations.")
	assert.Contains(t, *failed.Diagnostic, "The committed "+importguard.InventoryPath+" is invalid.")
	assert.Contains(t, *failed.Diagnostic, "regenerate the project's code")
	assert.NotContains(t, *failed.Diagnostic, invalidField)
	assert.NotContains(t, *failed.Diagnostic, repo)

	after, err := cp.GetStudioSnapshot(person, target)
	require.NoError(t, err)
	assert.True(t, after.Stale)
	assert.Equal(t, storyRefreshStateFailed, after.RefreshState)
	assert.Equal(t, before.Flows, after.Flows)
	require.NotEmpty(t, after.Diagnostics)
	assert.Equal(t, studioRefreshError, after.Diagnostics[0].Code)
	assert.Contains(t, *failed.Diagnostic, after.Diagnostics[0].Message)
	require.NotNil(t, after.Agreement)
	assert.Contains(t, after.Agreement.Blockers, &genhighbay.StudioAgreementBlocker{
		Kind: "evaluation_failed", Message: "system design evaluation failed: " + after.Diagnostics[0].Message,
	})

	var refreshSpan sdktrace.ReadOnlySpan
	for _, span := range recorder.Ended() {
		if span.Name() == "highbay.controlplane.run_story_refresh" {
			refreshSpan = span
			break
		}
	}
	require.NotNil(t, refreshSpan)
	assert.Equal(t, codes.Error, refreshSpan.Status().Code)
	assert.Equal(t, "resolving service locations", refreshSpan.Status().Description)
	require.Len(t, refreshSpan.Events(), 1)
	assert.Equal(t, "exception", refreshSpan.Events()[0].Name)
	var cause string
	for _, attr := range refreshSpan.Events()[0].Attributes {
		assert.NotContains(t, attr.Value.Emit(), invalidField)
		if attr.Key == "highbay.refresh.cause" {
			cause = attr.Value.AsString()
		}
	}
	assert.Equal(t, proposalInventoryInvalid, cause)

	// Committing the restored generated inventory advances the same draft.
	// The reevaluation succeeds without replacing the visible proposal.
	productionBuildGit(t, repo, "rm", "--", importguard.InventoryPath)
	productionBuildGit(t, repo, "commit", "-m", "Restore the project before generation")
	updated, err = cp.UpdateDraft(guide)
	require.NoError(t, err)
	require.Empty(t, updated.ToCorrect)
	retried := mustRefreshStory(t, cp, guide)
	assert.NotEqual(t, failed.OpID, retried.OpID)
	reopened, err := cp.GetStudioSnapshot(person, target)
	require.NoError(t, err)
	assert.False(t, reopened.Stale)
	assert.Equal(t, before.Flows, reopened.Flows)
}

// TestStoryRefreshDoesNotSuggestRegenerationForUnreadableCommit checks the
// placement owner's repair advice when a pinned Git commit is unavailable.
func TestStoryRefreshDoesNotSuggestRegenerationForUnreadableCommit(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": "module example.com/design\n"})
	require.NoError(t, initCommittedFixtureGit(repo))
	cp := newControlPlane(t, Options{WorkspaceDir: repo})
	commit := strings.Repeat("f", 40)
	_, err := cp.readCommittedServicePackages(t.Context(), repo, "", commit, "design", &designeval.SystemEvaluation{})
	require.Error(t, err)

	diagnostic, _ := storyRefreshDiagnostic(err, "resolving service locations", time.Minute, false, nil)
	assert.Equal(t, studioRefreshError, diagnostic.Code)
	assert.Contains(t, diagnostic.Message, "Git could not read the project commit.")
	assert.Contains(t, diagnostic.Message, "available in the local repository")
	assert.NotContains(t, diagnostic.Message, "regenerate")
	assert.NotContains(t, diagnostic.Message, commit)
	assert.NotContains(t, diagnostic.Message, repo)
}

// TestStoryRefreshNamesGoCommandsThatMayStillRun checks that a refresh whose
// Go commands were not confirmed stopped says so, even when its time limit
// ended it, instead of offering an ordinary check of the design.
func TestStoryRefreshNamesGoCommandsThatMayStillRun(t *testing.T) {
	t.Parallel()
	stuck := fmt.Errorf("list packages: %w", &procgroup.StopError{PGID: 4242, Err: errors.New("the group did not empty")})

	diagnostic, _ := storyRefreshDiagnostic(stuck, "resolving service locations", time.Minute, true, nil)

	assert.Equal(t, "Story refresh timed out after 1m0s while resolving service locations. "+
		"Highbay could not confirm that the refresh's Go commands stopped, so it kept their files. "+
		"Make sure none of them is still running, then retry the refresh.", diagnostic.Message)
}

// TestStoryRefreshRecordsFailureAfterReplacement proves a superseded worker
// still reports a failed project read without publishing to the current slot.
func TestStoryRefreshRecordsFailureAfterReplacement(t *testing.T) {
	t.Parallel()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	cp := newControlPlane(t, Options{TracerProvider: provider})
	key := storyRefreshKey{owner: studioOwner, workspaceDir: filepath.Join(t.TempDir(), "missing")}
	old := &storyRefreshOp{
		state:    storyRefreshStateRunning,
		done:     make(chan struct{}),
		madeFrom: &madeFromSnapshot{ProjectCommit: strings.Repeat("a", 40)},
	}
	current := &storyRefreshOp{state: storyRefreshStateRunning}
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes = map[storyRefreshKey]*storyRefreshOp{key: current}
	cp.storyRefreshMu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	cp.work.begin(storyRefreshWork)
	cp.runStoryRefresh(ctx, cancel, time.Minute, key, old, false)
	cp.storyRefreshMu.Lock()
	observed, diagnostic := cp.storyRefreshes[key], old.diagnostic
	cp.storyRefreshMu.Unlock()
	assert.Same(t, current, observed)
	assert.Nil(t, diagnostic)
	for _, span := range recorder.Ended() {
		if span.Name() == "highbay.controlplane.run_story_refresh" {
			assert.Equal(t, codes.Error, span.Status().Code)
			assert.Equal(t, "opening the project commit", span.Status().Description)
			require.Len(t, span.Events(), 1)
			assert.Equal(t, "exception", span.Events()[0].Name)
			return
		}
	}
	t.Fatal("Story refresh span did not end")
}

// TestStoryRefreshPreconditionsAndExpectedAbsence verifies authentication,
// missing-go.mod errors without "pass design in the request" advice, expected
// absence ("none") before any refresh and after a server restart, and
// replaced-workspace rejection.
func TestStoryRefreshPreconditionsAndExpectedAbsence(t *testing.T) {
	t.Parallel()
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})

	t.Run("unauthenticated callers are rejected", func(t *testing.T) {
		cp := newControlPlane(t, Options{})
		_, err := cp.RefreshStory(context.Background())
		require.ErrorContains(t, err, "authenticated principal is required")
		_, err = cp.GetStoryRefresh(context.Background())
		require.ErrorContains(t, err, "authenticated principal is required")
	})

	t.Run("workspace without go.mod returns none on get and unprocessable on refresh", func(t *testing.T) {
		wsDir := t.TempDir()
		cp := newControlPlane(t, Options{WorkspaceDir: wsDir})
		srv := httptest.NewServer(NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{
			"alice-token": {ID: "alice@example.com"},
		})))
		t.Cleanup(srv.Close)

		noneRes, err := cp.GetStoryRefresh(alice)
		require.NoError(t, err)
		assert.Equal(t, storyRefreshStateNone, noneRes.State)
		assert.Equal(t, filepath.Join(cp.activeWorkspaceDir, draftFolderName), noneRes.DraftFolder, "none names the intended draft without requiring go.mod")
		assert.Nil(t, noneRes.OpID)
		assert.Nil(t, noneRes.SnapshotDigest)
		assert.Empty(t, noneRes.Stories)
		assert.Nil(t, noneRes.Diagnostic)
		assert.Contains(t, noneRes.Message, "refresh_story")

		req, err := http.NewRequestWithContext(alice, http.MethodGet, srv.URL+"/workspace/story/refresh", nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer alice-token")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusOK, resp.StatusCode)

		_, err = cp.RefreshStory(alice)
		assertServiceError(t, err, "unprocessable")
		assert.ErrorContains(t, err, "go.mod")
		assert.ErrorContains(t, err, "init_project")
		assert.NotContains(t, err.Error(), "pass design in the request")

		status, body := postJSON(t, srv.URL+"/workspace/story/refresh", "alice-token", "")
		assert.Equal(t, http.StatusUnprocessableEntity, status, body)
		assert.Contains(t, body, "go.mod")
		assert.NotContains(t, body, "pass design in the request")
	})

	t.Run("invalid UTF-8 and replaced workspace directory are rejected as unprocessable", func(t *testing.T) {
		wsRoot := t.TempDir()
		wsDir := filepath.Join(wsRoot, "project")
		require.NoError(t, os.MkdirAll(filepath.Join(wsDir, "design"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(wsDir, "go.mod"), []byte("module example.com/orders\n\ngo 1.24\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(wsDir, "design", "design.go"), []byte("package design\n// \xff\n"), 0o600))

		cp := newControlPlane(t, Options{WorkspaceDir: wsDir})
		_, err := cp.RefreshStory(alice)
		assertServiceError(t, err, "unprocessable")
		assert.ErrorContains(t, err, "not valid UTF-8")

		// Keep the original directory alive so its inode cannot be reused.
		_, oldDev, oldIno, _, err := openWorkspaceRootAndStat(wsDir)
		require.NoError(t, err)
		require.NoError(t, os.Rename(wsDir, wsDir+"-original"))
		require.NoError(t, os.MkdirAll(wsDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(wsDir, "go.mod"), []byte("module example.com/orders\n\ngo 1.24\n"), 0o600))

		_, newDev, newIno, _, err := openWorkspaceRootAndStat(wsDir)
		require.NoError(t, err)
		require.True(t, oldDev != newDev || oldIno != newIno, "replacement has a distinct device/inode identity")

		_, err = cp.RefreshStory(alice)
		assertServiceError(t, err, "unprocessable")
		assert.ErrorContains(t, err, "was replaced or removed after startup")
	})

	t.Run("restart reports expected absence and writes nothing to disk", func(t *testing.T) {
		wsDir := t.TempDir()
		cardsDir := filepath.Join(t.TempDir(), "cards")
		writeWorkspaceFiles(t, wsDir, map[string]string{
			"go.mod": "module example.com/orders\n\ngo 1.24\n",
		})
		cp1, err := newControlPlaneFixture(Options{Team: testTeamBinding(), CardsDir: cardsDir, WorkspaceDir: wsDir})
		require.NoError(t, err)
		started, err := cp1.RefreshStory(alice)
		require.NoError(t, err)
		require.NotNil(t, started.OpID)
		require.Eventually(t, func() bool {
			cur, getErr := cp1.GetStoryRefresh(alice)
			return getErr == nil && cur.State == storyRefreshStateFailed
		}, 5*time.Second, 10*time.Millisecond)
		require.NoError(t, cp1.Close())

		entries, err := os.ReadDir(cardsDir)
		require.NoError(t, err)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		assert.Equal(t, []string{"designeval", "lock", madeFromFileName}, names, "Story refresh persists provenance but no operation or card")
		evalEntries, err := os.ReadDir(filepath.Join(cardsDir, "designeval"))
		require.NoError(t, err)
		assert.Empty(t, evalEntries, "Close removes the designeval build workspace")

		cp2, err := newControlPlaneFixture(Options{Team: testTeamBinding(), CardsDir: cardsDir, WorkspaceDir: wsDir})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, cp2.Close()) })
		afterRestart, err := cp2.GetStoryRefresh(alice)
		require.NoError(t, err)
		assert.Equal(t, storyRefreshStateNone, afterRestart.State)
		assert.Contains(t, afterRestart.Message, "refresh_story")
	})
}

// TestSlowStoryRefreshDoesNotBlockGetChangeVerifyChangeOrProposeChange verifies
// that a slow Story evaluation holds no control-plane lock and blocks neither
// propose_change, get_change, nor verify_change, and that refreshing an
// unchanged snapshot while running reuses the running operation.
func TestSlowStoryRefreshDoesNotBlockGetChangeVerifyChangeOrProposeChange(t *testing.T) {
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	wsDir := t.TempDir()
	files := validWorkspaceStub("package design\n")
	writeWorkspaceFiles(t, wsDir, files)
	wantDigest := designeval.SnapshotDigest(files)

	markerDir := t.TempDir()
	startedFile := filepath.Join(markerDir, "started")
	installFakeGo(t, "#!/bin/sh\n: > "+startedFile+"\nexec sleep 600\n")

	cp := newControlPlane(t, Options{WorkspaceDir: wsDir})
	cp.storyRefreshWait = 50 * time.Millisecond
	existing := saveProposedCardFixture(t, cp, "alice@example.com", "existing", "Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant."))

	first, err := cp.RefreshStory(alice)
	require.NoError(t, err)
	require.NotNil(t, first.OpID)
	require.NotNil(t, first.SnapshotDigest)
	assert.Equal(t, storyRefreshStateRunning, first.State)
	assert.Equal(t, wantDigest, *first.SnapshotDigest)
	assert.Empty(t, first.Stories)

	require.Eventually(t, func() bool {
		_, statErr := os.Stat(startedFile)
		return statErr == nil
	}, 5*time.Second, 10*time.Millisecond)

	// Refreshing an unchanged snapshot while running returns the same operation.
	reused, err := cp.RefreshStory(alice)
	require.NoError(t, err)
	require.NotNil(t, reused.OpID)
	assert.Equal(t, *first.OpID, *reused.OpID)
	assert.Equal(t, storyRefreshStateRunning, reused.State)

	// propose_change, get_change, and verify_change do not block on the running evaluation.
	var (
		propErr error
		gotCard *genhighbay.ChangeDetail
		getErr  error
		verErr  error
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, propErr = proposeWithBriefFixture(t, cp, alice, "Refunds up to $50 are instant.", &genhighbay.ProposeChangePayload{
			ChangeID: "chg-unblocked",
			Analysis: refundAnalysis("Refunds up to $50 are instant."),
		})
		gotCard, getErr = cp.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: existing.ChangeID})
		_, verErr = cp.VerifyChange(alice, &genhighbay.VerifyChangePayload{
			ChangeID:        existing.ChangeID,
			CandidateCommit: strings.Repeat("a", 40),
		})
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("propose_change, get_change, or verify_change blocked on a slow Story refresh")
	}
	assertServiceError(t, propErr, "unprocessable")
	assert.ErrorContains(t, propErr, "story_refresh_op_id is required")
	require.NoError(t, getErr)
	assert.Equal(t, existing.RequestRevision, gotCard.Card.RequestRevision)
	assertServiceError(t, verErr, "not_implemented")

	status, err := cp.GetStoryRefresh(alice)
	require.NoError(t, err)
	require.NotNil(t, status.OpID)
	assert.Equal(t, *first.OpID, *status.OpID)
	assert.Equal(t, storyRefreshStateRunning, status.State)
}

// TestStoryRefreshSurvivesClientDisconnect verifies that canceling the caller's
// request context after RefreshStory returns does not cancel the background
// Story evaluation.
func TestStoryRefreshSurvivesClientDisconnect(t *testing.T) {
	wsDir := t.TempDir()
	writeWorkspaceFiles(t, wsDir, validWorkspaceStub("package design\n"))

	gateDir := t.TempDir()
	startedFile := filepath.Join(gateDir, "started")
	releaseFile := filepath.Join(gateDir, "release")
	installFakeGo(t, "#!/bin/sh\n: > "+startedFile+"\nwhile [ ! -f "+releaseFile+" ]; do sleep 0.02; done\necho 'reached after client disconnect' >&2\nexit 1\n")

	cp := newControlPlane(t, Options{WorkspaceDir: wsDir})
	cp.storyRefreshWait = 50 * time.Millisecond
	reqCtx, reqCancel := context.WithCancel(WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser}))

	started, err := cp.RefreshStory(reqCtx)
	require.NoError(t, err)
	require.NotNil(t, started.OpID)
	assert.Equal(t, storyRefreshStateRunning, started.State)

	require.Eventually(t, func() bool {
		_, statErr := os.Stat(startedFile)
		return statErr == nil
	}, 5*time.Second, 10*time.Millisecond)

	// Simulate client disconnect by canceling the request context.
	reqCancel()

	readCtx := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	stillRunning, err := cp.GetStoryRefresh(readCtx)
	require.NoError(t, err)
	assert.Equal(t, storyRefreshStateRunning, stillRunning.State)

	// Let the background command finish and verify it was not canceled by reqCancel.
	require.NoError(t, os.WriteFile(releaseFile, []byte("ok\n"), 0o600))
	require.Eventually(t, func() bool {
		cur, getErr := cp.GetStoryRefresh(readCtx)
		return getErr == nil && cur.State == storyRefreshStateFailed
	}, 5*time.Second, 10*time.Millisecond)
}

// TestStoryRefreshCloseCancelsWaitsAndWritesNothingAfterwards verifies that
// Close during a running Story refresh cancels the evaluation, waits for it to
// exit before returning, leaves no operation running or published, and writes
// nothing to disk afterwards.
func TestStoryRefreshCloseCancelsWaitsAndWritesNothingAfterwards(t *testing.T) {
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	wsDir := t.TempDir()
	cardsDir := filepath.Join(t.TempDir(), "cards")
	writeWorkspaceFiles(t, wsDir, validWorkspaceStub("package design\n"))

	markerDir := t.TempDir()
	startedFile := filepath.Join(markerDir, "started")
	installFakeGo(t, "#!/bin/sh\n: > "+startedFile+"\nexec sleep 600\n")

	cp, err := newControlPlaneFixture(Options{Team: testTeamBinding(), CardsDir: cardsDir, WorkspaceDir: wsDir})
	require.NoError(t, err)
	cp.storyRefreshWait = 50 * time.Millisecond

	res, err := cp.RefreshStory(alice)
	require.NoError(t, err)
	require.NotNil(t, res.OpID)
	assert.Equal(t, storyRefreshStateRunning, res.State)

	require.Eventually(t, func() bool {
		_, statErr := os.Stat(startedFile)
		return statErr == nil
	}, 5*time.Second, 10*time.Millisecond)

	provenancePath := filepath.Join(cardsDir, madeFromFileName)
	provenance, err := os.ReadFile(provenancePath)
	require.NoError(t, err)
	require.NoError(t, cp.Close())

	// After Close returns, no Story refresh operation remains running or published.
	afterClose, err := cp.GetStoryRefresh(alice)
	require.NoError(t, err)
	assert.Equal(t, storyRefreshStateNone, afterClose.State)

	// Starting a new refresh after Close is refused as unavailable.
	_, err = cp.RefreshStory(alice)
	assertServiceError(t, err, "unavailable")

	// Refresh persisted its draft provenance before evaluation started. Close
	// preserves it, and the canceled evaluator publishes no later card write.
	entries, err := os.ReadDir(cardsDir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.Equal(t, []string{"designeval", "lock", "made-from", "made-from.json"}, names)
	afterProvenance, err := os.ReadFile(provenancePath)
	require.NoError(t, err)
	assert.Equal(t, provenance, afterProvenance)
	evalEntries, err := os.ReadDir(filepath.Join(cardsDir, "designeval"))
	require.NoError(t, err)
	assert.Empty(t, evalEntries)
}

// TestStoryRefreshReplacementFailureRetryAndExpiry verifies that:
//  1. refreshing a changed snapshot cancels and replaces the prior operation, and
//     the replaced or late evaluation publishes nothing;
//  2. the same snapshot after a failed run evaluates again (and withholds
//     operator proxy credentials from module commands);
//  3. the same snapshot after an expired run reads failed with a diagnostic
//     naming the deadline and evaluates again on the next refresh.
func TestStoryRefreshReplacementFailureRetryAndExpiry(t *testing.T) {
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})

	t.Run("changed snapshot replaces running operation and replaced evaluation publishes nothing", func(t *testing.T) {
		wsDir := t.TempDir()
		v1Files := validWorkspaceStub("package design\n\n// v1\n")
		writeWorkspaceFiles(t, wsDir, v1Files)
		v1Digest := designeval.SnapshotDigest(v1Files)

		gateDir := t.TempDir()
		started1 := filepath.Join(gateDir, "started1")
		started2 := filepath.Join(gateDir, "started2")
		release2 := filepath.Join(gateDir, "release2")
		installFakeGo(t, "#!/bin/sh\nif [ ! -f "+started1+" ]; then\n  : > "+started1+"\n  exec sleep 600\nfi\n: > "+started2+"\nwhile [ ! -f "+release2+" ]; do sleep 0.02; done\nexit 1\n")

		cp := newControlPlane(t, Options{WorkspaceDir: wsDir})
		cp.storyRefreshWait = 50 * time.Millisecond
		op1, err := cp.RefreshStory(alice)
		require.NoError(t, err)
		require.NotNil(t, op1.OpID)
		assert.Equal(t, v1Digest, *op1.SnapshotDigest)

		require.Eventually(t, func() bool {
			_, statErr := os.Stat(started1)
			return statErr == nil
		}, 5*time.Second, 10*time.Millisecond)

		// Change the draft snapshot and refresh again.
		v2Files := validWorkspaceStub("package design\n\n// v2\n")
		writeWorkspaceFiles(t, filepath.Join(wsDir, draftFolderName), v2Files)
		v2Digest := designeval.SnapshotDigest(v2Files)
		require.NotEqual(t, v1Digest, v2Digest)

		op2, err := cp.RefreshStory(alice)
		require.NoError(t, err)
		require.NotNil(t, op2.OpID)
		assert.NotEqual(t, *op1.OpID, *op2.OpID)
		assert.Equal(t, v2Digest, *op2.SnapshotDigest)
		assert.Equal(t, storyRefreshStateRunning, op2.State)

		require.Eventually(t, func() bool {
			_, statErr := os.Stat(started2)
			return statErr == nil
		}, 5*time.Second, 10*time.Millisecond)

		// While op2 is still running, op1 (canceled on replacement) has not
		// overwritten op2 in the map.
		cur, err := cp.GetStoryRefresh(alice)
		require.NoError(t, err)
		require.NotNil(t, cur.OpID)
		assert.Equal(t, *op2.OpID, *cur.OpID)
		assert.Equal(t, storyRefreshStateRunning, cur.State)

		require.NoError(t, os.WriteFile(release2, []byte("ok\n"), 0o600))
		require.Eventually(t, func() bool {
			got, getErr := cp.GetStoryRefresh(alice)
			return getErr == nil && got.State == storyRefreshStateFailed && got.OpID != nil && *got.OpID == *op2.OpID
		}, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("same snapshot after a failed run evaluates again", func(t *testing.T) {
		wsDir := t.TempDir()
		files := validWorkspaceStub("package design\n")
		writeWorkspaceFiles(t, wsDir, files)

		countDir := t.TempDir()
		run1 := filepath.Join(countDir, "run1")
		run2 := filepath.Join(countDir, "run2")
		installFakeGo(t, "#!/bin/sh\nif [ ! -f "+run1+" ]; then\n  : > "+run1+"\n  echo 'https://user:secret-token@proxy.internal.example/mod' >&2\n  exit 1\nfi\n: > "+run2+"\nexit 1\n")

		cp := newControlPlane(t, Options{WorkspaceDir: wsDir})
		first, err := cp.RefreshStory(alice)
		require.NoError(t, err)
		require.NotNil(t, first.OpID)

		var failed *genhighbay.StoryRefresh
		require.Eventually(t, func() bool {
			cur, getErr := cp.GetStoryRefresh(alice)
			if getErr != nil {
				return false
			}
			failed = cur
			return cur.State == storyRefreshStateFailed
		}, 5*time.Second, 10*time.Millisecond)
		require.NotNil(t, failed.Diagnostic)
		assert.Contains(t, *failed.Diagnostic, "Story evaluation failed while")
		assert.NotContains(t, *failed.Diagnostic, "secret-token")
		assert.NotContains(t, *failed.Diagnostic, "proxy.internal.example")

		// Refreshing the exact same snapshot after failure starts a new evaluation.
		second, err := cp.RefreshStory(alice)
		require.NoError(t, err)
		require.NotNil(t, second.OpID)
		assert.NotEqual(t, *first.OpID, *second.OpID)

		require.Eventually(t, func() bool {
			_, statErr := os.Stat(run2)
			return statErr == nil
		}, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("expired refresh reports deadline in diagnostic and re-evaluates on next refresh", func(t *testing.T) {
		wsDir := t.TempDir()
		writeWorkspaceFiles(t, wsDir, validWorkspaceStub("package design\n"))

		countDir := t.TempDir()
		run1 := filepath.Join(countDir, "run1")
		run2 := filepath.Join(countDir, "run2")
		installFakeGo(t, "#!/bin/sh\nif [ ! -f "+run1+" ]; then\n  : > "+run1+"\n  exec sleep 600\nfi\n: > "+run2+"\nexec sleep 600\n")

		var (
			deadlineCalls int
			expireFirst   context.CancelCauseFunc
		)
		cp := newControlPlane(t, Options{WorkspaceDir: wsDir})
		cp.storyRefreshWait = 50 * time.Millisecond
		cp.storyRefreshWithTimeout = func(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
			assert.Equal(t, defaultStoryRefreshTimeout, limit)
			deadlineCalls++
			if deadlineCalls == 1 {
				evalCtx, cancelCause := context.WithCancelCause(ctx)
				expireFirst = cancelCause
				return evalCtx, func() { cancelCause(nil) }
			}
			return context.WithTimeout(ctx, limit)
		}

		first, err := cp.RefreshStory(alice)
		require.NoError(t, err)
		require.NotNil(t, first.OpID)

		require.Eventually(t, func() bool {
			_, statErr := os.Stat(run1)
			return statErr == nil
		}, 5*time.Second, 10*time.Millisecond)
		require.NotNil(t, expireFirst)
		expireFirst(context.DeadlineExceeded)

		var expired *genhighbay.StoryRefresh
		require.Eventually(t, func() bool {
			cur, getErr := cp.GetStoryRefresh(alice)
			if getErr != nil {
				return false
			}
			expired = cur
			return cur.State == storyRefreshStateFailed
		}, 5*time.Second, 10*time.Millisecond)
		require.NotNil(t, expired.Diagnostic)
		assert.Contains(t, *expired.Diagnostic, "Story refresh timed out after 5m0s")

		// Refreshing the same snapshot after expiry starts a fresh evaluation.
		second, err := cp.RefreshStory(alice)
		require.NoError(t, err)
		require.NotNil(t, second.OpID)
		assert.NotEqual(t, *first.OpID, *second.OpID)

		require.Eventually(t, func() bool {
			_, statErr := os.Stat(run2)
			return statErr == nil
		}, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("real context.WithTimeout expiry reports timed out diagnostic", func(t *testing.T) {
		wsDir := t.TempDir()
		writeWorkspaceFiles(t, wsDir, validWorkspaceStub("package design\n"))
		installFakeGo(t, "#!/bin/sh\nexec sleep 600\n")

		cp := newControlPlane(t, Options{WorkspaceDir: wsDir})
		cp.storyRefreshWait = 50 * time.Millisecond
		cp.storyRefreshWithTimeout = func(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
			assert.Equal(t, defaultStoryRefreshTimeout, limit)
			return context.WithTimeout(ctx, 20*time.Millisecond)
		}

		started, err := cp.RefreshStory(alice)
		require.NoError(t, err)
		require.NotNil(t, started.OpID)

		var expired *genhighbay.StoryRefresh
		require.Eventually(t, func() bool {
			cur, getErr := cp.GetStoryRefresh(alice)
			if getErr != nil {
				return false
			}
			expired = cur
			return cur.State == storyRefreshStateFailed
		}, 5*time.Second, 10*time.Millisecond)
		require.NotNil(t, expired.Diagnostic)
		assert.Contains(t, *expired.Diagnostic, "Story refresh timed out after 5m0s")
	})
}

// TestDesignCheckStepFollowsOnlyTheRunningCheck proves that the workspace
// read sees the stage of the running check, that a replaced check cannot move
// it, and that a check that ended reports no stage.
func TestDesignCheckStepFollowsOnlyTheRunningCheck(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
	key := storyRefreshKey{owner: "alice", workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}
	replaced := &storyRefreshOp{id: "replaced", state: storyRefreshStateRunning, step: designCheckReadingDraft}
	running := &storyRefreshOp{id: "running", state: storyRefreshStateRunning, step: designCheckReadingDraft}
	cp.storyRefreshes = map[storyRefreshKey]*storyRefreshOp{key: running}

	cp.enterDesignCheckStep(key, running, designCheckCompiling)
	cp.enterDesignCheckStep(key, replaced, designCheckFinishing)
	version, _ := cp.storyEvaluation("alice", madeFromRecord{}, false)
	assert.Equal(t, designCheckCompiling, version.Step)
	assert.Equal(t, designCheckReadingDraft, replaced.step)

	running.state = storyRefreshStateFailed
	cp.enterDesignCheckStep(key, running, designCheckFinishing)
	version, _ = cp.storyEvaluation("alice", madeFromRecord{}, false)
	assert.Equal(t, storyRefreshStateFailed, version.State)
	assert.Empty(t, version.Step)

	// Calls still reading the draft show reading_draft without making an
	// operation active, and a running check keeps its own stage.
	cp.storyRefreshMu.Lock()
	cp.beginStoryRefreshAdmissionLocked(key)
	cp.beginStoryRefreshAdmissionLocked(key)
	cp.storyRefreshMu.Unlock()
	version, _ = cp.storyEvaluation("alice", madeFromRecord{}, false)
	assert.Equal(t, storyRefreshStateFailed, version.State)
	assert.Equal(t, designCheckReadingDraft, version.Step)
	next := &storyRefreshOp{id: "next", state: storyRefreshStateRunning, step: designCheckGenerating}
	cp.storyRefreshes[key] = next
	version, _ = cp.storyEvaluation("alice", madeFromRecord{}, false)
	assert.Equal(t, designCheckGenerating, version.Step)
	next.state = storyRefreshStateSucceeded
	cp.storyRefreshMu.Lock()
	cp.endStoryRefreshAdmissionLocked(key)
	cp.storyRefreshMu.Unlock()
	version, _ = cp.storyEvaluation("alice", madeFromRecord{}, false)
	assert.Equal(t, storyRefreshStateSucceeded, version.State)
	assert.Equal(t, designCheckReadingDraft, version.Step, "the other call is still reading the draft")
	cp.storyRefreshMu.Lock()
	cp.endStoryRefreshAdmissionLocked(key)
	cp.storyRefreshMu.Unlock()
	version, _ = cp.storyEvaluation("alice", madeFromRecord{}, false)
	assert.Empty(t, version.Step)
	assert.Empty(t, cp.storyRefreshAdmissions)

	// A first call shows reading_draft before any operation exists.
	first := storyRefreshKey{owner: "bob", workspaceDir: wsDir, workspaceDev: wsDev, workspaceIno: wsIno}
	cp.storyRefreshMu.Lock()
	cp.beginStoryRefreshAdmissionLocked(first)
	cp.storyRefreshMu.Unlock()
	version, _ = cp.storyEvaluation("bob", madeFromRecord{}, false)
	assert.Equal(t, storyEvaluationVersion{State: storyRefreshStateNone, Step: designCheckReadingDraft}, version)
}

// TestStoryRefreshEndsItsReadingStepBeforeWaiting verifies that a
// refresh_story call stops showing reading_draft once it starts or reuses the
// check, before it waits for the result, and when it fails before starting it.
func TestStoryRefreshEndsItsReadingStepBeforeWaiting(t *testing.T) {
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})

	t.Run("a starting call and a concurrent reusing call", func(t *testing.T) {
		wsDir := t.TempDir()
		writeWorkspaceFiles(t, wsDir, validWorkspaceStub("package design\n"))
		gateDir := t.TempDir()
		started := filepath.Join(gateDir, "started")
		release := filepath.Join(gateDir, "release")
		// The fake compiler waits for release, or ends when a failed test
		// removes its gate folder.
		installFakeGo(t, "#!/bin/sh\n: > "+shellQuoteForTest(started)+"\n"+
			"while [ ! -f "+shellQuoteForTest(release)+" ] && [ -d "+shellQuoteForTest(gateDir)+" ]; do "+
			"sleep 0.02; done\nexit 1\n")
		cp := newControlPlane(t, Options{WorkspaceDir: wsDir})
		cp.storyRefreshWait = time.Minute
		results := make(chan *genhighbay.StoryRefresh, 2)
		call := func() {
			result, err := cp.RefreshStory(alice)
			assert.NoError(t, err)
			results <- result
		}
		// reading counts the calls still reading the draft; alice is the only caller.
		reading := func() int {
			cp.storyRefreshMu.Lock()
			defer cp.storyRefreshMu.Unlock()
			calls := 0
			for _, count := range cp.storyRefreshAdmissions {
				calls += count
			}
			return calls
		}

		// The first call starts the check and stops counting before it waits.
		go call()
		require.Eventually(t, func() bool {
			_, statErr := os.Stat(started)
			return statErr == nil
		}, 5*time.Second, 10*time.Millisecond)
		assert.Zero(t, reading(), "the starting call stops reading before it waits")

		// The second call counts while it reads the draft. Holding the draft
		// lock keeps it reading, before the running check it will reuse.
		cp.draftMu.Lock()
		go call()
		counted := assert.Eventually(t, func() bool { return reading() == 1 }, 5*time.Second, 10*time.Millisecond)
		cp.draftMu.Unlock()
		require.True(t, counted, "the second call never counted as reading the draft")

		// Released, it reuses the running check and stops counting before it
		// waits; the check cannot finish until release.
		require.Eventually(t, func() bool { return reading() == 0 }, 5*time.Second, 10*time.Millisecond,
			"the reusing call stops reading before it waits")
		version, _ := cp.storyEvaluation("alice@example.com", madeFromRecord{}, false)
		assert.Equal(t, storyRefreshStateRunning, version.State)
		assert.Len(t, results, 0, "both calls are still waiting for the check")

		require.NoError(t, os.WriteFile(release, []byte("ok\n"), 0o600))
		firstResult, secondResult := <-results, <-results
		require.NotNil(t, firstResult.OpID)
		require.NotNil(t, secondResult.OpID)
		assert.Equal(t, *firstResult.OpID, *secondResult.OpID, "the second call reused the running check")
		version, _ = cp.storyEvaluation("alice@example.com", madeFromRecord{}, false)
		assert.Empty(t, version.Step)
	})

	t.Run("a call that fails before starting the check", func(t *testing.T) {
		wsDir := t.TempDir()
		files := validWorkspaceStub("package design\n// \xff\n")
		writeWorkspaceFiles(t, wsDir, files)
		cp := newControlPlane(t, Options{WorkspaceDir: wsDir})
		_, err := cp.RefreshStory(alice)
		assertServiceError(t, err, "unprocessable")
		assert.ErrorContains(t, err, "not valid UTF-8")
		assert.Empty(t, cp.storyRefreshAdmissions)
		version, _ := cp.storyEvaluation("alice@example.com", madeFromRecord{}, false)
		assert.Equal(t, storyEvaluationVersion{State: storyRefreshStateNone}, version)
	})
}

// TestStoryRefreshNamesTheStepThatRequiresTheStoryLanguage verifies that a
// refresh of a design that imports the Story language, in a project whose
// go.mod does not require the Story module, fails with a diagnostic naming
// the go get command at the Story version Highbay's own go.mod requires.
func TestStoryRefreshNamesTheStepThatRequiresTheStoryLanguage(t *testing.T) {
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	wsDir := t.TempDir()
	writeWorkspaceFiles(t, wsDir, validWorkspaceStub(
		"package design\n\nimport . \"github.com/goadesign/highbay/story/dsl\"\n\nvar _ = Story(\"Orders\", func() {})\n",
	))

	// The toolchain's go fails to load the design's dependencies, as Go
	// does when no required module provides an import. Its output stays
	// withheld from callers.
	goroot := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(goroot, "bin"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(goroot, "bin", "go"), []byte("#!/bin/sh\n"+
		"echo 'no required module provides package github.com/goadesign/highbay/story/dsl' >&2\nexit 1\n"), 0o700))
	// The go on PATH answers go env GOROOT GOMODCACHE with that toolchain.
	installFakeGo(t, "#!/bin/sh\nprintf '%s\\n' '"+goroot+"' '"+filepath.Join(goroot, "modcache")+"'\n")

	cp := newControlPlane(t, Options{WorkspaceDir: wsDir})
	started, err := cp.RefreshStory(alice)
	require.NoError(t, err)
	require.NotNil(t, started.OpID)

	var failed *genhighbay.StoryRefresh
	require.Eventually(t, func() bool {
		cur, getErr := cp.GetStoryRefresh(alice)
		if getErr != nil {
			return false
		}
		failed = cur
		return cur.State == storyRefreshStateFailed
	}, 5*time.Second, 10*time.Millisecond)
	require.NotNil(t, failed.Diagnostic)
	assert.Equal(t, "Story evaluation failed while loading the design module dependencies.\n"+
		"The design imports the Story language, but its module's go.mod does not require it. "+
		"In the folder that holds that go.mod, run: go get github.com/goadesign/highbay/story@"+
		testmodule.HighbayVersion(t, "github.com/goadesign/highbay/story")+
		", then try again.", *failed.Diagnostic)
	assert.Equal(t, "Story refresh "+*started.OpID+" failed for workspace snapshot "+*started.SnapshotDigest+".", failed.Message)
}

// TestStoryRefreshOwnerIsolation verifies that callers acting for another
// project owner cannot read or replace this owner's Story refresh operation.
func TestStoryRefreshOwnerIsolation(t *testing.T) {
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	bob := WithPrincipal(context.Background(), Principal{ID: "bob@example.com", CallerID: "bob@example.com", Kind: CallerUser})
	wsDir := t.TempDir()
	writeWorkspaceFiles(t, wsDir, validWorkspaceStub("package design\n"))

	markerDir := t.TempDir()
	startedFile := filepath.Join(markerDir, "started")
	installFakeGo(t, "#!/bin/sh\n: > "+startedFile+"\nexec sleep 600\n")

	cp := newControlPlane(t, Options{WorkspaceDir: wsDir})
	cp.storyRefreshWait = 50 * time.Millisecond
	aliceOp, err := cp.RefreshStory(alice)
	require.NoError(t, err)
	require.NotNil(t, aliceOp.OpID)
	assert.Equal(t, storyRefreshStateRunning, aliceOp.State)

	// Bob sees expected absence ("none"), not Alice's operation.
	bobStatus, err := cp.GetStoryRefresh(bob)
	require.NoError(t, err)
	assert.Equal(t, storyRefreshStateNone, bobStatus.State)
	assert.Nil(t, bobStatus.OpID)

	// Bob starting a refresh gets his own operation ID and leaves Alice's untouched.
	bobOp, err := cp.RefreshStory(bob)
	require.NoError(t, err)
	require.NotNil(t, bobOp.OpID)
	assert.NotEqual(t, *aliceOp.OpID, *bobOp.OpID)

	aliceStatus, err := cp.GetStoryRefresh(alice)
	require.NoError(t, err)
	require.NotNil(t, aliceStatus.OpID)
	assert.Equal(t, *aliceOp.OpID, *aliceStatus.OpID)
}

// TestStoryRefreshAdoptsStoryOnlyAndNonStorySnapshotsWhilePreviewRejectsStoryOnly
// preserves MCP refresh reuse and adoption from verified saved evaluation facts.
func TestStoryRefreshAdoptsStoryOnlyAndNonStorySnapshotsWhilePreviewRejectsStoryOnly(t *testing.T) {
	t.Parallel()
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	wsDir := t.TempDir()

	storySnapshot, stories := refundStoryFixtureForTest(t)
	require.Equal(t, sampleAdoptedStories(), stories, "the seeded Story fixture matches the real owner-verified result")
	writeWorkspaceFiles(t, wsDir, storySnapshot)
	wantStoryDigest := designeval.SnapshotDigest(storySnapshot)

	cp := newControlPlane(t, Options{WorkspaceDir: wsDir})
	endpoints := genhighbay.NewEndpoints(cp)
	applyOperationPolicy(endpoints, cp.tracer("test/requests"), cp.beginOperationActivity, cp.BeginOperation)
	adapter := genmcpadapter.NewMCPAdapter(endpoints, nil)
	guide := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "guide", Kind: CallerGuide})

	callMCP := func(toolName string) *genhighbaytools.RefreshStoryResult {
		t.Helper()
		caller := alice
		if toolName == "refresh_story" {
			caller = guide
		}
		res, callErr := adapter.ToolsCall(caller, &genmcpadapter.ToolsCallPayload{
			Name:      toolName,
			Arguments: json.RawMessage(`{}`),
		})
		require.NoError(t, callErr)
		complete, ok := res.Outcome.AsComplete()
		require.True(t, ok)
		require.False(t, complete.IsError != nil && *complete.IsError, "unexpected MCP tool error: %+v", complete.Content)
		require.NotEmpty(t, complete.StructuredContent)
		out, decErr := genhighbaytools.UnmarshalRefreshStoryResult(complete.StructuredContent)
		require.NoError(t, decErr)
		return out
	}

	// Observe each operation through the owner's deadline and bounded cleanup,
	// keeping the final state and diagnostic if the operation never finishes.
	awaitRefresh := func() *genhighbaytools.RefreshStoryResult {
		t.Helper()
		var last *genhighbaytools.RefreshStoryResult
		var diagnostic string
		require.EventuallyWithT(t, func(collect *assert.CollectT) {
			last = callMCP("get_story_refresh")
			diagnostic = ""
			if last.Diagnostic != nil {
				diagnostic = *last.Diagnostic
			}
			assert.Contains(collect, []string{storyRefreshStateSucceeded, storyRefreshStateFailed},
				last.State, "last refresh state: %s; diagnostic: %s", last.State, diagnostic)
		}, defaultStoryRefreshTimeout+30*time.Second, 50*time.Millisecond)
		require.Equal(t, storyRefreshStateSucceeded, last.State, "unexpected diagnostic: %s", diagnostic)
		return last
	}

	storyOp := seedStoryRefreshForTest(t, cp, "alice@example.com", storyRefreshStateSucceeded, stories, "")
	started := callMCP("refresh_story")
	require.NotNil(t, started.OpID)
	assert.Equal(t, storyOp, *started.OpID, "MCP refresh reuses the verified saved result")
	require.NotNil(t, started.SnapshotDigest)
	assert.Equal(t, wantStoryDigest, *started.SnapshotDigest)

	succeeded := awaitRefresh()

	require.NotNil(t, succeeded.OpID)
	assert.Equal(t, *started.OpID, *succeeded.OpID)
	assert.Equal(t, wantStoryDigest, *succeeded.SnapshotDigest)
	assert.Nil(t, succeeded.Diagnostic)
	require.Len(t, succeeded.Stories, 1)

	story := succeeded.Stories[0]
	assert.Equal(t, "Order Refunds", story.Name)
	require.NotNil(t, story.Description)
	assert.Equal(t, "Domain timeline for customer refund requests.", *story.Description)
	require.Len(t, story.Actors, 2)
	assert.Equal(t, "customer", story.Actors[0].Key)
	assert.Equal(t, "Customer", story.Actors[0].Title)
	require.NotNil(t, story.Actors[0].Description)
	assert.Equal(t, "Places orders and requests refunds.", *story.Actors[0].Description)
	assert.Equal(t, "manager", story.Actors[1].Key)
	assert.Nil(t, story.Actors[1].Description)

	require.Len(t, story.Flows, 2)
	assert.Equal(t, "instant-refund", story.Flows[0].Key)
	assert.True(t, story.Flows[0].Complete)
	require.Len(t, story.Flows[0].Steps, 2)
	assert.Equal(t, "start", story.Flows[0].Steps[0].Kind)
	assert.Equal(t, "outcome", story.Flows[0].Steps[1].Kind)

	assert.Equal(t, "high-value-refund", story.Flows[1].Key)
	assert.False(t, story.Flows[1].Complete)
	require.Len(t, story.Flows[1].Steps, 2)

	// Refreshing the unchanged succeeded snapshot returns the same operation immediately.
	reused := callMCP("refresh_story")
	require.NotNil(t, reused.OpID)
	assert.Equal(t, *succeeded.OpID, *reused.OpID)
	assert.Equal(t, storyRefreshStateSucceeded, reused.State)
	require.Len(t, reused.Stories, 1)

	// Adopting the succeeded Story refresh into a Change Card saves the
	// evaluated Stories and hashes them into request_revision; preview_architecture
	// still rejects a Story-only design.
	cardWithStory, err := proposeWithBriefFixture(t, cp, alice, "Refunds up to $50 are instant.", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-story-adopted",
		StoryRefreshOpID: succeeded.OpID,
		Analysis:         refundAnalysis("Refunds up to $50 are instant."),
	})
	require.NoError(t, err)
	require.Len(t, cardWithStory.Stories, 1)
	assert.Equal(t, "Order Refunds", cardWithStory.Stories[0].Name)
	withoutStory := *cardWithStory
	withoutStory.Stories = nil
	savedStory := loadMetadataRecord(t, cp, cardWithStory.ChangeID)
	withoutStoryRevision, err := computeCanonicalRevision(&withoutStory, savedStory.owner, savedStory.designCommit)
	require.NoError(t, err)
	assert.NotEqual(t, withoutStoryRevision, cardWithStory.RequestRevision)

	_, err = cp.PreviewArchitecture(alice, &genhighbay.PreviewArchitecturePayload{
		ChangeID:        cardWithStory.ChangeID,
		RequestRevision: cardWithStory.RequestRevision,
	})
	assertServiceError(t, err, "unprocessable")
	assert.ErrorContains(t, err, "design must declare at least one Goa API or Service container")

	// A design that does not load the Story module succeeds with no Stories.
	nonStoryDesign := `package design

import . "goa.design/goa/v3/dsl"

var _ = API("orders", func() {})

var _ = Service("orders", func() {
	Method("health", func() {
		Result(String)
		HTTP(func() {
			GET("/health")
		})
	})
})
`
	nonStorySnapshot := goaGoaAIDSLFixture(t, nonStoryDesign)
	writeWorkspaceFiles(t, filepath.Join(wsDir, draftFolderName), nonStorySnapshot)
	wantNonStoryDigest := designeval.SnapshotDigest(nonStorySnapshot)

	nonStoryOp := seedStoryRefreshForTest(t, cp, "alice@example.com", storyRefreshStateSucceeded, nil, "")
	// A finished refresh records the designs saved before it, here the Story
	// change's, and is reused only while they stay the same.
	require.Len(t, cp.storyRefreshes, 1)
	for _, op := range cp.storyRefreshes {
		op.revisions, err = cp.draftRevisionOrder(t.Context(), "alice@example.com",
			madeFromRecord{Write: op.listWrite, Start: op.madeFrom.Start, Entries: op.madeFrom.Entries})
		require.NoError(t, err)
	}
	nonStoryStarted := callMCP("refresh_story")
	require.NotNil(t, nonStoryStarted.OpID)
	assert.Equal(t, nonStoryOp, *nonStoryStarted.OpID, "MCP refresh reuses the saved no-Story result")
	assert.NotEqual(t, *succeeded.OpID, *nonStoryStarted.OpID)
	assert.Equal(t, wantNonStoryDigest, *nonStoryStarted.SnapshotDigest)

	nonStorySucceeded := awaitRefresh()

	assert.Empty(t, nonStorySucceeded.Stories)
	assert.Contains(t, nonStorySucceeded.Message, "the design declares no Stories")

	// With the same canonical design input, adopting a refresh with zero
	// Stories has the same canonical content as an empty Story list. Module
	// proposals always select a refresh; no live-folder comparison is needed.
	adoptedZero, err := proposeWithBriefFixture(t, cp, alice, "Refunds up to $50 are instant.", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-zero-stories",
		StoryRefreshOpID: nonStorySucceeded.OpID,
		Analysis:         refundAnalysis("Refunds up to $50 are instant."),
	})
	require.NoError(t, err)
	assert.Nil(t, adoptedZero.Stories)
	emptyStories := *adoptedZero
	emptyStories.Stories = []*genhighbay.StorySummary{}
	savedZero := loadMetadataRecord(t, cp, adoptedZero.ChangeID)
	emptyRevision, err := computeCanonicalRevisionWithEvidence(
		&emptyStories, savedZero.owner, savedZero.designCommit, nil,
		canonicalStorySummariesFromItems(emptyStories.Stories), nil, nil, savedZero.dependencyReview, nil, nil,
	)
	require.NoError(t, err)
	assert.Equal(t, emptyRevision, adoptedZero.RequestRevision)
}

// writeWorkspaceFiles writes files into dir, creating parent directories.
func writeWorkspaceFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
}

// TestStoryRefreshBoundedWaitReturnsSettledResultInOneCall verifies that fast
// Story refreshes settle within storyRefreshWait in a single RefreshStory call
// without polling, while slow evaluations return state="running" without
// canceling and settle on a follow-up RefreshStory once finished.
func TestStoryRefreshBoundedWaitReturnsSettledResultInOneCall(t *testing.T) {
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})

	t.Run("fast evaluation settles in one RefreshStory call", func(t *testing.T) {
		wsDir := t.TempDir()
		writeWorkspaceFiles(t, wsDir, validWorkspaceStub("package design\n"))
		installFakeGo(t, "#!/bin/sh\necho 'fast failure' >&2\nexit 1\n")

		cp := newControlPlane(t, Options{WorkspaceDir: wsDir})
		cp.storyRefreshWait = 5 * time.Second
		res, err := cp.RefreshStory(alice)
		require.NoError(t, err)
		assert.Equal(t, storyRefreshStateFailed, res.State,
			"fast evaluations must return their settled state directly in one RefreshStory call")
		require.NotNil(t, res.Diagnostic)
	})

	t.Run("slow evaluation returns running and follow-up RefreshStory waits to completion", func(t *testing.T) {
		wsDir := t.TempDir()
		writeWorkspaceFiles(t, wsDir, validWorkspaceStub("package design\n"))
		gateDir := t.TempDir()
		startedFile := filepath.Join(gateDir, "started")
		releaseFile := filepath.Join(gateDir, "release")
		installFakeGo(t, "#!/bin/sh\n: > "+startedFile+"\nwhile [ ! -f "+releaseFile+" ]; do sleep 0.02; done\nexit 1\n")

		cp := newControlPlane(t, Options{WorkspaceDir: wsDir})
		cp.storyRefreshWait = 50 * time.Millisecond
		running, err := cp.RefreshStory(alice)
		require.NoError(t, err)
		assert.Equal(t, storyRefreshStateRunning, running.State)
		require.NotNil(t, running.OpID)

		require.Eventually(t, func() bool {
			_, statErr := os.Stat(startedFile)
			return statErr == nil
		}, 5*time.Second, 10*time.Millisecond)

		cp.storyRefreshWait = 5 * time.Second
		go func() {
			time.Sleep(40 * time.Millisecond)
			assert.NoError(t, os.WriteFile(releaseFile, []byte("go\n"), 0o600))
		}()
		settled, err := cp.RefreshStory(alice)
		require.NoError(t, err)
		require.NotNil(t, settled.OpID)
		assert.Equal(t, *running.OpID, *settled.OpID)
		assert.Equal(t, storyRefreshStateFailed, settled.State)
	})
}

// installFakeGo places a shell script named "go" first on PATH for the test.
func installFakeGo(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o700))
	t.Setenv("PATH", bin+":/usr/bin:/bin")
}

// validWorkspaceStub returns a minimal Go module snapshot that passes snapshot
// validation and reaches the toolchain resolution step in designeval.Evaluator.
func validWorkspaceStub(designBody string) map[string]string {
	if designBody == "" {
		designBody = "package design\n"
	}
	return map[string]string{
		"go.mod":           "module example.com/orders\n\ngo 1.24\n",
		"go.sum":           "",
		"design/design.go": designBody,
	}
}
