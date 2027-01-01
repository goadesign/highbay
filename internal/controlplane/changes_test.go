// This file tests the change list, its waiting read, and the saved time the
// card store keeps outside request_revision.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genmcpadapter "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// TestVerificationInterruptedBeforeAReport distinguishes an interrupted run
// from a running one without starting a verifier or waiting on its process.
func TestVerificationInterruptedBeforeAReport(t *testing.T) {
	t.Parallel()
	cp := &ControlPlane{}
	record := storedChangeCard{card: &genhighbay.ChangeCard{ChangeID: "chg"}}
	run := verifyrun.Run{
		Request: verifyrun.Request{ChangeID: record.card.ChangeID, RunID: strings.Repeat("1", 32)},
		State:   verifyrun.State{Kind: verifyrun.StateRunning},
	}
	running := cp.latestVerification(CallerBuilder, record, buildFile{}, false, run)
	assert.Nil(t, running.GetVerification)
	run.State.Kind = verifyrun.StateNotCompleted
	interrupted := cp.latestVerification(CallerBuilder, record, buildFile{}, false, run)
	assert.Equal(t, &genhighbay.GetVerificationPayload{RunID: run.Request.RunID}, interrupted.GetVerification)
}

// TestListChangesKeepsBriefOrder lists only the owner's cards in original
// submission order, including after the older card is saved again.
func TestListChangesKeepsBriefOrder(t *testing.T) {
	t.Parallel()
	runsDir := t.TempDir()
	cp := newControlPlane(t, Options{RunsDir: runsDir})
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "guide", Kind: CallerGuide})
	bob := WithPrincipal(context.Background(), Principal{ID: "bob@example.com", CallerID: "guide", Kind: CallerGuide})

	empty, err := cp.ListChanges(alice)
	require.NoError(t, err)
	assert.Empty(t, empty.Changes, "a project without cards lists none")
	assert.NotEmpty(t, empty.Version)

	first := mustPropose(t, cp, alice, "chg-a", "Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant."))
	mustPropose(t, cp, bob, "chg-bob", "Bob's change.", refundAnalysis("Bob's change."))
	second := mustPropose(t, cp, alice, "chg-b", "Refunds over $50 wait for a manager.", refundAnalysis("Refunds over $50 wait for a manager."))
	writeListedRun(t, runsDir, "alice@example.com", second, "11111111111111111111111111111111", time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC), true)
	writeListedRun(t, runsDir, "alice@example.com", second, "22222222222222222222222222222222", time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC), false)

	list, err := cp.ListChanges(alice)
	require.NoError(t, err)
	require.Len(t, list.Changes, 2, "another owner's cards are not listed")
	assert.Equal(t, "chg-b", list.Changes[0].ChangeID, "newest original brief first")
	assert.Equal(t, "chg-a", list.Changes[1].ChangeID)
	assert.Equal(t, second.Summary, list.Changes[0].Summary)
	assert.Equal(t, StatusNeedsConfirmation, list.Changes[0].Status)
	assert.Equal(t, second.RequestRevision, list.Changes[0].RequestRevision)
	require.NotNil(t, list.Changes[0].LatestVerification, "the newest run is reported")
	assert.Equal(t, "22222222222222222222222222222222", list.Changes[0].LatestVerification.RunID)
	assert.Equal(t, "failed", list.Changes[0].LatestVerification.State)
	assert.Nil(t, list.Changes[1].LatestVerification, "a card without runs reports none")
	assert.NotEqual(t, empty.Version, list.Version)

	// The Architect can open precisely the failure shown, from either reply.
	get := &genhighbay.GetChangePayload{ChangeID: second.ChangeID}
	detail, err := cp.GetChange(alice, get)
	require.NoError(t, err)
	require.NotNil(t, detail.Verification)
	require.Equal(t, list.Changes[0].LatestVerification, detail.Verification.LatestVerification)
	failed := detail.Verification.LatestVerification
	require.NotNil(t, failed.GetVerification)
	run, err := cp.GetVerification(alice, failed.GetVerification)
	require.NoError(t, err)
	assert.Equal(t, failed.RunID, run.RunID)

	skeptic := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "skeptic", Kind: CallerSkeptic})
	review, err := cp.GetChange(skeptic, get)
	require.NoError(t, err)
	require.NotNil(t, review.Verification)
	require.NotNil(t, review.Verification.LatestVerification)
	assert.Equal(t, failed.RunID, review.Verification.LatestVerification.RunID)
	assert.Nil(t, review.Verification.LatestVerification.GetVerification)
	reviewList, err := cp.ListChanges(skeptic)
	require.NoError(t, err)
	require.Len(t, reviewList.Changes, 2)
	assert.Equal(t, review.Verification.LatestVerification, reviewList.Changes[0].LatestVerification)

	user := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "user-1", Kind: CallerUser})
	page, err := cp.GetChange(user, get)
	require.NoError(t, err)
	assert.Nil(t, page.Verification, "loading a card in the browser needs no run history")
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, workspace.Designing, 2)
	assert.Equal(t, "chg-b", workspace.Designing[0].ChangeID)
	// Saving the older proposal again changes its save time without changing its identity.
	func() {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		record, found, err := cp.cards.load(first.ChangeID)
		require.NoError(t, err)
		require.True(t, found)
		require.NoError(t, cp.cards.save(record))
	}()
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, workspace.Designing, 2)
	assert.Equal(t, "chg-b", workspace.Designing[0].ChangeID)
	assert.Equal(t, "chg-a", workspace.Designing[1].ChangeID)

	_, err = cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision,
		Answers: map[string]string{}, Examples: first.Examples,
	})
	require.NoError(t, err)
	relisted, err := cp.ListChanges(alice)
	require.NoError(t, err)
	require.Len(t, relisted.Changes, 2)
	assert.Equal(t, "chg-b", relisted.Changes[0].ChangeID, "saving another card leaves the newest brief first")
	assert.Equal(t, "chg-a", relisted.Changes[1].ChangeID)
	assert.Equal(t, StatusConfirmed, relisted.Changes[1].Status)
	assert.NotEqual(t, list.Version, relisted.Version, "a save changes the version")
	again, err := cp.ListChanges(alice)
	require.NoError(t, err)
	assert.Equal(t, relisted.Version, again.Version, "an unchanged list keeps its version")
}

// TestListChangesRecordsWhyARunCouldNotBeRead damages one change's saved run
// and checks that the list still returns every change: the damaged change is
// marked verification_unreadable with no latest_verification, the healthy
// change keeps its latest run, and the span keeps why the record could not
// be read.
func TestListChangesRecordsWhyARunCouldNotBeRead(t *testing.T) {
	t.Parallel()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	runsDir := t.TempDir()
	cp := newControlPlane(t, Options{TracerProvider: provider, RunsDir: runsDir})
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "guide", Kind: CallerGuide})
	mustPropose(t, cp, alice, "chg-a", "Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant."))
	second := mustPropose(t, cp, alice, "chg-b", "Refunds over $50 wait for a manager.", refundAnalysis("Refunds over $50 wait for a manager."))
	writeListedRun(t, runsDir, "alice@example.com", second, "22222222222222222222222222222222", time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC), true)
	// chg-a's saved run names another run ID than its folder: damaged, but
	// still attributable to chg-a from its partially decoded request.
	damaged := filepath.Join(runsDir, "33333333333333333333333333333333")
	require.NoError(t, os.MkdirAll(damaged, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(damaged, "request.json"),
		[]byte(`{"run_id":"44444444444444444444444444444444","owner":"alice@example.com","change_id":"chg-a","accepted_at":"2026-10-03T09:00:00Z"}`), 0o600))

	list, err := cp.ListChanges(alice)
	require.NoError(t, err, "one damaged run no longer refuses the whole list")
	require.Len(t, list.Changes, 2)
	healthy := list.Changes[0]
	require.Equal(t, "chg-b", healthy.ChangeID)
	require.NotNil(t, healthy.LatestVerification, "the healthy change keeps its latest run")
	assert.Equal(t, "22222222222222222222222222222222", healthy.LatestVerification.RunID)
	assert.False(t, healthy.VerificationUnreadable)
	marked := list.Changes[1]
	require.Equal(t, "chg-a", marked.ChangeID)
	assert.True(t, marked.VerificationUnreadable, "the damaged change is marked")
	assert.Nil(t, marked.LatestVerification, "no latest run is claimed from a damaged record")
	assert.Nil(t, healthy.LatestVerification.GetVerification, "a passing run needs no investigation")
	for _, change := range list.Changes {
		detail, err := cp.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: change.ChangeID})
		require.NoError(t, err)
		require.NotNil(t, detail.Verification)
		assert.Equal(t, change.VerificationUnreadable, detail.Verification.VerificationUnreadable)
		assert.Equal(t, change.LatestVerification, detail.Verification.LatestVerification)
	}

	var listed []sdktrace.ReadOnlySpan
	for _, span := range exporter.GetSpans().Snapshots() {
		if span.Name() == "highbay.controlplane.list_changes" {
			listed = append(listed, span)
		}
	}
	require.Len(t, listed, 1)
	assert.Equal(t, codes.Error, listed[0].Status().Code)
	require.Len(t, listed[0].Events(), 1)
	var cause string
	for _, attr := range listed[0].Events()[0].Attributes {
		if attr.Key == "exception.message" {
			cause = attr.Value.AsString()
		}
	}
	assert.Contains(t, cause, "does not match directory", "the span keeps why the record could not be read")
}

// TestListChangesDegradesHeldBuildDamagePerChange checks that damage to the
// only result marks the change without hiding its open target or approval.
func TestListChangesDegradesHeldBuildDamagePerChange(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	user := asCaller("alice@example.com", CallerUser)
	readBuild := func() *genhighbay.StartedBuild {
		t.Helper()
		got, err := f.cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: f.card.ChangeID})
		require.NoError(t, err)
		started, ok := got.Build.AsStarted()
		require.True(t, ok)
		return started
	}
	assert.Equal(t, "none", readBuild().Approval)
	approved, err := f.cp.ApproveMerge(user, reviewApprovalPayload(f))
	require.NoError(t, err)
	require.NotNil(t, approved.Approval)
	assert.Equal(t, "verified", readBuild().Approval)
	before, err := f.cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, before.OpenBuild)
	require.NotNil(t, before.OpenBuild.TargetProgress)
	targetID := before.OpenBuild.TargetProgress.Target.ID
	require.NoError(t, os.WriteFile(filepath.Join(f.cfg.RunsDir, f.req.RunID, "result.json"), []byte("{"), 0o600))

	list, err := f.cp.ListChanges(user)
	require.NoError(t, err, "held build damage degrades this change instead of refusing the whole list")
	require.Len(t, list.Changes, 1)
	assert.Equal(t, f.card.ChangeID, list.Changes[0].ChangeID)
	assert.True(t, list.Changes[0].VerificationUnreadable)
	assert.Nil(t, list.Changes[0].LatestVerification)

	workspace, err := f.cp.GetWorkspace(user)
	require.NoError(t, err)
	if assert.NotNil(t, workspace.OpenBuild, "the browser needs the same open target to offer verification again") {
		if assert.NotNil(t, workspace.OpenBuild.TargetProgress) {
			assert.Equal(t, targetID, workspace.OpenBuild.TargetProgress.Target.ID)
			assert.Equal(t, "verification_unreadable", workspace.OpenBuild.TargetProgress.Phase)
		}
	}
	started := readBuild()
	assert.Equal(t, genhighbay.BuildDispositionKindVerificationUnreadable, started.Taking.Kind())
	require.NotNil(t, started.TargetProgress)
	assert.Equal(t, "verification_unreadable", started.TargetProgress.Phase)
	assert.Equal(t, "evidence_unreadable", started.Approval)

	newRun := writeTargetVerificationFixture(t, f.cp, mustOpenBuildFile(t, f.cp), f.report)
	assert.Equal(t, "evidence_unreadable", readBuild().Approval, "the new run cannot replace the recorded approval")
	request := reviewApprovalPayload(f)
	request.RunID = newRun.RunID
	reapproved, err := f.cp.ApproveMerge(user, request)
	require.NoError(t, err)
	require.NotNil(t, reapproved.Approval)
	assert.Equal(t, newRun.RunID, reapproved.Approval.RunID)
	assert.Equal(t, "verified", readBuild().Approval)

	// The open build keeps its own version's approval after a newer agreement.
	agreeNewerFixture(t, f.cp, buildAgreement{ChangeID: f.card.ChangeID, RequestRevision: f.card.RequestRevision})
	assert.Equal(t, "verified", readBuild().Approval, "the newer agreement has no approval of its own")
	lastRun := writeTargetVerificationFixture(t, f.cp, mustOpenBuildFile(t, f.cp), f.report)
	request.RunID = lastRun.RunID
	reapproved, err = f.cp.ApproveMerge(user, request)
	require.NoError(t, err)
	require.NotNil(t, reapproved.Approval)
	assert.Equal(t, lastRun.RunID, reapproved.Approval.RunID)
	assert.Equal(t, "verified", readBuild().Approval)
	require.NoError(t, os.WriteFile(filepath.Join(f.cfg.RunsDir, lastRun.RunID, "result.json"), []byte("{"), 0o600))
	assert.Equal(t, "evidence_unreadable", readBuild().Approval)
}

// TestOpenBuildRemainsVisibleWhenRunsCannotBeListed uses a file where the
// runs directory belongs, so there is a portable read failure even as root.
func TestOpenBuildRemainsVisibleWhenRunsCannotBeListed(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	user := asCaller("alice@example.com", CallerUser)
	keptRuns := filepath.Join(t.TempDir(), "runs")
	require.NoError(t, os.Rename(f.cfg.RunsDir, keptRuns))
	require.NoError(t, os.WriteFile(f.cfg.RunsDir, []byte("not a directory"), 0o600))

	workspace, err := f.cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.OpenBuild)
	require.NotNil(t, workspace.OpenBuild.TargetProgress)
	assert.Equal(t, f.req.StoryContext.TargetID, string(workspace.OpenBuild.TargetProgress.Target.ID))
	assert.Equal(t, "verification_unreadable", workspace.OpenBuild.TargetProgress.Phase)
	built, err := f.cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: f.card.ChangeID})
	require.NoError(t, err)
	started, ok := built.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, genhighbay.BuildDispositionKindVerificationUnreadable, started.Taking.Kind())
	_, err = f.cp.RunChecksAgain(user, &genhighbay.RunChecksAgainPayload{TargetID: genhighbay.BuildTargetID(f.req.StoryContext.TargetID)})
	assert.ErrorContains(t, err, unreadableVerificationRecovery)
}

// TestListVerificationsMarksUnreadableRuns checks that list_verifications
// lists the readable runs of a change beside the IDs of its damaged runs in
// unreadable_run_ids, and reports an empty (non-nil) list when complete.
func TestListVerificationsMarksUnreadableRuns(t *testing.T) {
	t.Parallel()
	runsDir := t.TempDir()
	cp := newControlPlane(t, Options{RunsDir: runsDir})
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "guide", Kind: CallerGuide})
	card := mustPropose(t, cp, alice, "chg-a", "Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant."))
	writeListedRun(t, runsDir, "alice@example.com", card, "22222222222222222222222222222222", time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC), true)

	complete, err := cp.ListVerifications(alice, &genhighbay.ListVerificationsPayload{ChangeID: "chg-a"})
	require.NoError(t, err)
	require.Len(t, complete.Runs, 1)
	assert.NotNil(t, complete.UnreadableRunIds, "a complete listing encodes an empty list, not an absent one")
	assert.Empty(t, complete.UnreadableRunIds)

	damagedID := "33333333333333333333333333333333"
	dir := filepath.Join(runsDir, damagedID)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "request.json"),
		[]byte(`{"run_id":"44444444444444444444444444444444","owner":"alice@example.com","change_id":"chg-a","accepted_at":"2026-10-03T09:00:00Z"}`), 0o600))

	partial, err := cp.ListVerifications(alice, &genhighbay.ListVerificationsPayload{ChangeID: "chg-a"})
	require.NoError(t, err, "one damaged run no longer refuses the whole list")
	require.Len(t, partial.Runs, 1, "the readable run still lists")
	assert.Equal(t, []string{damagedID}, partial.UnreadableRunIds, "the damaged run is named, so the listing reads as partial")
}

// TestListChangesSaysWhetherApprovalIsAvailable lists the same empty project
// across verification and promotion configurations: approval is available
// whenever verification is configured and the resolver does not fail, a
// promotion target without verification leaves it unavailable, as
// approve_merge refuses then, the fact is part of the version, and a failing
// resolver keeps the list working while its span records why.
func TestListChangesSaysWhetherApprovalIsAvailable(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	bound := &pageTarget{artifacts: map[string]string{"orders": strings.Repeat("a", 64)}}
	unreadable := errors.New("read /private/operator/promotion.json: permission denied")
	cases := []struct {
		name      string
		opts      func(*testing.T) Options
		available bool
		wantErr   error
	}{
		{
			name:      "neither verification nor promotion target",
			opts:      func(*testing.T) Options { return Options{WorkspaceDir: ws} },
			available: false,
		},
		{
			name: "stored verification without promotion target",
			opts: func(t *testing.T) Options {
				return Options{BuildCacheDir: t.TempDir(), WorkspaceDir: ws, Verification: verificationConfig(t)}
			},
			available: true,
		},
		{
			name: "written test runs without promotion target",
			opts: func(t *testing.T) Options {
				return Options{BuildCacheDir: t.TempDir(),
					WorkspaceDir:    ws,
					RunsDir:         t.TempDir(),
					WrittenTestRuns: &WrittenTestRuns{ReportDir: t.TempDir(), Command: []string{"/bin/sh", "-c", "exit 0", "sh"}, Timeout: time.Hour},
				}
			},
			available: true,
		},
		{
			name: "promotion target without verification",
			opts: func(*testing.T) Options {
				return Options{WorkspaceDir: ws, ResolvePromotionTarget: bound.resolve}
			},
			available: false,
		},
		{
			name: "stored verification with promotion target",
			opts: func(t *testing.T) Options {
				return Options{BuildCacheDir: t.TempDir(), WorkspaceDir: ws, Verification: verificationConfig(t), ResolvePromotionTarget: bound.resolve}
			},
			available: true,
		},
		{
			name: "resolver fails",
			opts: func(t *testing.T) Options {
				return Options{BuildCacheDir: t.TempDir(),
					WorkspaceDir:           ws,
					Verification:           verificationConfig(t),
					ResolvePromotionTarget: func(context.Context, string) (PromotionTarget, error) { return nil, unreadable },
				}
			},
			available: false,
			wantErr:   unreadable,
		},
	}
	versions := map[bool]string{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exporter := tracetest.NewInMemoryExporter()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
			t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
			opts := tc.opts(t)
			opts.TracerProvider = provider
			cp := newControlPlane(t, opts)
			alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "guide", Kind: CallerGuide})
			list, err := cp.ListChanges(alice)
			require.NoError(t, err, "the list works whatever the promotion target's state")
			assert.Equal(t, tc.available, list.ApprovalAvailable)
			if previous, ok := versions[tc.available]; ok {
				assert.Equal(t, previous, list.Version, "the same list with the same availability has the same version")
			}
			versions[tc.available] = list.Version
			spans := exporter.GetSpans().Snapshots()
			require.Len(t, spans, 1)
			if tc.wantErr == nil {
				assert.NotEqual(t, codes.Error, spans[0].Status().Code)
				assert.Empty(t, spans[0].Events())
				return
			}
			assert.Equal(t, codes.Error, spans[0].Status().Code, "a failing resolver is recorded as an error")
			require.Len(t, spans[0].Events(), 1)
			assert.Contains(t, spans[0].Events()[0].Attributes, attribute.String("exception.message", tc.wantErr.Error()))
		})
	}
	assert.NotEqual(t, versions[true], versions[false], "availability is part of the list's version")
}

// TestWaitForChangesReturnsWhenTheStoryEvaluationChanges checks that the
// change list's version covers the owner's Story evaluation: it moves when
// an evaluation starts, finishes, or is replaced on the same snapshot with
// the same state, stays put while nothing changes, ignores another owner's
// evaluation, and ends a waiting read.
func TestWaitForChangesReturnsWhenTheStoryEvaluationChanges(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	writeWorkspaceFiles(t, ws, validWorkspaceStub("package design\n"))
	gitForLayoutTest(t, ws, "init", "-q")
	gitForLayoutTest(t, ws, "add", "go.mod", "go.sum", updateDesignFile)
	gitForLayoutTest(t, ws, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "Initial design")
	cp := newControlPlane(t, Options{WorkspaceDir: ws})
	cp.changesWait = 50 * time.Millisecond
	cp.changesPoll = 10 * time.Millisecond
	user := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "user-1", Kind: CallerUser})
	guide := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "guide", Kind: CallerGuide})
	readList := func() *genhighbay.ChangeList {
		list, err := cp.ListChanges(user)
		require.NoError(t, err)
		return list
	}
	version := func() string { return readList().Version }
	initial := readList()
	none := initial.Version
	assert.Nil(t, initial.DraftState)
	assert.Equal(t, none, version(), "an unchanged project keeps its version")
	seedStoryRefreshForTest(t, cp, "bob@example.com", storyRefreshStateRunning, nil, "")
	assert.Equal(t, none, version(), "another owner's evaluation does not move this owner's version")
	assert.Nil(t, readList().DraftState)

	_, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	afterDraft := readList()
	require.NotNil(t, afterDraft.DraftState)
	assert.Equal(t, "editing", *afterDraft.DraftState)
	assert.NotEqual(t, none, afterDraft.Version, "opening a draft moves the empty list's version")

	seedStoryRefreshForTest(t, cp, "alice@example.com", storyRefreshStateRunning, nil, "")
	runningList := readList()
	running := runningList.Version
	require.NotNil(t, runningList.DraftState)
	assert.Equal(t, "evaluating_story", *runningList.DraftState)
	assert.NotEqual(t, afterDraft.Version, running, "an evaluation that starts moves the version")
	waited, err := cp.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: afterDraft.Version})
	require.NoError(t, err)
	assert.Equal(t, running, waited.Version, "a waiting read ends on the evaluation's start")

	cp.storyRefreshMu.Lock()
	for key, op := range cp.storyRefreshes {
		if key.owner == "alice@example.com" {
			op.state = storyRefreshStateSucceeded
		}
	}
	cp.storyRefreshMu.Unlock()
	finishedList := readList()
	finished := finishedList.Version
	require.NotNil(t, finishedList.DraftState)
	assert.Equal(t, "story_ready", *finishedList.DraftState)
	assert.NotEqual(t, running, finished, "an evaluation that finishes moves the version")

	writeWorkspaceFiles(t, ws, map[string]string{updateDesignFile: "package design\n\nconst Updated = true\n"})
	updated, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	assert.Equal(t, []string{updateDesignFile}, updated.Taken)
	afterTake := readList()
	require.NotNil(t, afterTake.DraftState)
	assert.Equal(t, "editing", *afterTake.DraftState, "taking a changed design drops story_ready back to editing")
	assert.NotEqual(t, finished, afterTake.Version, "invalidating story_ready moves the version")

	seedStoryRefreshForTest(t, cp, "alice@example.com", storyRefreshStateFailed, nil, "failed")
	failedList := readList()
	failed := failedList.Version
	require.NotNil(t, failedList.DraftState)
	assert.Equal(t, "story_failed", *failedList.DraftState)
	seedStoryRefreshForTest(t, cp, "alice@example.com", storyRefreshStateFailed, nil, "failed")
	assert.NotEqual(t, failed, version(), "a replacement with the same snapshot and state moves the version")
	unchanged, err := cp.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: version()})
	require.NoError(t, err)
	assert.Equal(t, version(), unchanged.Version, "a waiting read with nothing changed returns the same version")

	opID := seedStoryRefreshForTest(t, cp, "alice@example.com", storyRefreshStateSucceeded, nil, "")
	_, err = proposeWithBriefFixture(t, cp, guide, "Refunds up to $50 are instant.", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-after-draft",
		StoryRefreshOpID: &opID,
		Analysis:         refundAnalysis("Refunds up to $50 are instant."),
	})
	require.NoError(t, err)
	assert.Nil(t, readList().DraftState, "draft_state is omitted once the project has a Change Card")
}

// TestStoryEvaluationIsDescribedAsTheOwners checks the model-visible tool
// descriptions and result schemas of the Story evaluation: they describe it
// as the project owner's, never as the calling agent's own.
func TestStoryEvaluationIsDescribedAsTheOwners(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	tools, err := genmcpadapter.NewMCPAdapter(genhighbay.NewEndpoints(cp), nil).ToolsList(t.Context(), &genmcpadapter.ToolsListPayload{})
	require.NoError(t, err)
	seen := 0
	for _, tool := range tools.Tools {
		if tool.Name != "refresh_story" && tool.Name != "get_story_refresh" {
			continue
		}
		seen++
		require.NotNil(t, tool.Description)
		text := *tool.Description + string(tool.OutputSchema)
		assert.NotContains(t, text, "caller's", "%s describes the evaluation as the caller's", tool.Name)
		assert.Contains(t, text, "owner", "%s does not say whose evaluation it is", tool.Name)
	}
	assert.Equal(t, 2, seen)
	openAPI, err := os.ReadFile("../../gen/http/openapi3.json")
	require.NoError(t, err)
	for _, stale := range []string{"authenticated caller and bound workspace", "caller's current Story", "caller's in-memory Story", "caller's current in-memory Story", "caller's succeeded refresh_story"} {
		assert.NotContains(t, string(openAPI), stale, "the HTTP contract still calls the evaluation the caller's")
	}
}

// TestSavedTimeIsOutsideTheRevision saves identical content twice and checks
// that the revision stays while the saved time moves, and that a card file
// without a saved time is refused.
func TestSavedTimeIsOutsideTheRevision(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	card := saveCard(t, cp, nil)
	first, ok, err := cp.cards.load("chg")
	require.NoError(t, err)
	require.True(t, ok)
	require.False(t, first.savedAt.IsZero())
	time.Sleep(2 * time.Millisecond)
	require.NoError(t, cp.cards.save(first))
	second, _, err := cp.cards.load("chg")
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, second.card.RequestRevision, "saving again keeps the revision")
	assert.True(t, second.savedAt.After(first.savedAt), "saving again moves the saved time")

	raw, err := os.ReadFile(cp.cards.path("chg"))
	require.NoError(t, err)
	var file map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &file))
	require.Contains(t, file, "saved_at", "the saved time is a field of the card file, beside the card")
	delete(file, "saved_at")
	stripped, err := json.Marshal(file)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(cp.cards.path("chg"), stripped, 0o600))
	_, err = cp.GetChange(WithPrincipal(context.Background(), Principal{ID: "alice@example.com"}), &genhighbay.GetChangePayload{ChangeID: "chg"})
	assert.ErrorContains(t, err, "has no saved time")
}

// TestWaitForChangesReturnsOnChangeOrAfterItsBound checks the waiting read's
// three endings: at once when the caller's version is old, when a card is
// saved during the wait, and with the same version after the bound.
func TestWaitForChangesReturnsOnChangeOrAfterItsBound(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	cp.changesWait = 300 * time.Millisecond
	cp.changesPoll = 10 * time.Millisecond
	alice := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "guide", Kind: CallerGuide})
	saveBriefFixture(t, cp, "alice@example.com", "chg-new", "Refunds up to $50 are instant.")
	list, err := cp.ListChanges(alice)
	require.NoError(t, err)

	stale, err := cp.WaitForChanges(alice, &genhighbay.WaitForChangesPayload{Since: "older"})
	require.NoError(t, err)
	assert.Equal(t, list.Version, stale.Version, "an old version answers at once with the current one")

	start := time.Now()
	unchanged, err := cp.WaitForChanges(alice, &genhighbay.WaitForChangesPayload{Since: list.Version})
	require.NoError(t, err)
	assert.Equal(t, list.Version, unchanged.Version)
	assert.GreaterOrEqual(t, time.Since(start), 300*time.Millisecond, "nothing changed, so the wait ran to its bound")

	cp.changesWait = 10 * time.Second
	saved := make(chan struct{})
	go func() {
		defer close(saved)
		time.Sleep(50 * time.Millisecond)
		mustPropose(t, cp, alice, "chg-new", "Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant."))
	}()
	start = time.Now()
	changed, err := cp.WaitForChanges(alice, &genhighbay.WaitForChangesPayload{Since: list.Version})
	require.NoError(t, err)
	<-saved
	assert.NotEqual(t, list.Version, changed.Version)
	assert.Less(t, time.Since(start), 5*time.Second, "a save ends the wait")
	current, err := cp.ListChanges(alice)
	require.NoError(t, err)
	assert.Equal(t, current.Version, changed.Version, "the wait names the list list_changes returns")

	ctx, cancel := context.WithTimeout(alice, 50*time.Millisecond)
	defer cancel()
	_, err = cp.WaitForChanges(ctx, &genhighbay.WaitForChangesPayload{Since: current.Version})
	assert.ErrorIs(t, err, context.DeadlineExceeded, "a caller that goes away ends the wait")
}

// TestWaitForChangesEndsWhenTheServerStops checks that an open waiting read
// returns the unchanged version as soon as the host begins to stop, long
// before its own bound, so the views page's open call never holds a stop or
// an update.
func TestWaitForChangesEndsWhenTheServerStops(t *testing.T) {
	t.Parallel()
	stopping, stop := context.WithCancel(context.Background())
	defer stop()
	cp := newControlPlane(t, Options{Stopping: stopping})
	cp.changesWait = time.Minute
	cp.changesPoll = 10 * time.Millisecond
	user := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "session", Kind: CallerUser})
	list, err := cp.ListChanges(user)
	require.NoError(t, err)

	type answer struct {
		version *genhighbay.ChangeListVersion
		err     error
	}
	answered := make(chan answer, 1)
	go func() {
		version, err := cp.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: list.Version})
		answered <- answer{version, err}
	}()
	select {
	case early := <-answered:
		t.Fatalf("the wait ended before the stop: %+v", early)
	case <-time.After(50 * time.Millisecond):
	}
	stop()
	select {
	case got := <-answered:
		require.NoError(t, got.err)
		assert.Equal(t, list.Version, got.version.Version, "the stop is not a change")
	case <-time.After(5 * time.Second):
		t.Fatal("the wait outlived the stop")
	}
}

// TestWaitForChangesFollowsTheWorkspaceBuild covers a visible page opening its
// next successful wait on another build while the saved project is unchanged.
func TestWaitForChangesFollowsTheWorkspaceBuild(t *testing.T) {
	// Keep this test serial while it substitutes the served script's identity.
	initialBuild := ViewsPageScriptSHA256
	t.Cleanup(func() { ViewsPageScriptSHA256 = initialBuild })
	cp := newControlPlane(t, Options{})
	cp.changesWait = 50 * time.Millisecond
	user := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "session", Kind: CallerUser})
	before, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	payload := &genhighbay.WaitForChangesPayload{Since: before.Version}

	unchanged, err := cp.WaitForChanges(user, payload)
	require.NoError(t, err)
	assert.Equal(t, before.Version, unchanged.Version, "the same script and workspace keep their version")

	ViewsPageScriptSHA256 = "replacement-workspace-script"
	updated, err := cp.WaitForChanges(user, payload)
	require.NoError(t, err)
	require.NotEqual(t, before.Version, updated.Version, "a different script wakes the open workspace")

	current, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, current.Version, updated.Version, "the follow-up workspace read acknowledges the new script")
}

// TestWaitForChangesIsTracedButNotSaved checks that the waiting read's span
// is exported while the diagnostics history keeps only other operations.
func TestWaitForChangesIsTracedButNotSaved(t *testing.T) {
	t.Parallel()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	cp := newControlPlane(t, Options{TracerProvider: provider})
	cp.changesWait = 20 * time.Millisecond
	user := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "user-1", Kind: CallerUser})
	list, err := cp.ListChanges(user)
	require.NoError(t, err)
	for range 3 {
		_, err := cp.WaitForChanges(user, &genhighbay.WaitForChangesPayload{Since: list.Version})
		require.NoError(t, err)
	}
	var exported []string
	for _, span := range exporter.GetSpans() {
		exported = append(exported, span.Name)
	}
	assert.Equal(t, []string{"highbay.controlplane.list_changes", waitForChangesSpan, waitForChangesSpan, waitForChangesSpan}, exported)
	history, err := cp.traces.List("alice@example.com", "all", 100, nil)
	require.NoError(t, err)
	require.Len(t, history.Spans, 1, "only list_changes is saved")
	assert.Equal(t, "highbay.controlplane.list_changes", history.Spans[0].Name)
}

// TestChangeListOperationsFollowTheRoleTable checks the two operations over
// HTTP on a server that verifies and has a promotion target: every agent
// role the table names may list changes and sees whether approval is
// available, with no promotion setting or path in the answer, and only the
// user's browser session may wait for them.
func TestChangeListOperationsFollowTheRoleTable(t *testing.T) {
	t.Parallel()
	spec := reportSpec{
		SuiteID: "orders_acceptance", SuiteCommit: strings.Repeat("2", 40),
		Environment: "sim", Artifacts: map[string]string{"orders": strings.Repeat("a", 64)},
	}
	target := &pageTarget{artifacts: spec.Artifacts}
	cp := newControlPlane(t, Options{BuildCacheDir: t.TempDir(), Verification: verificationConfig(t), ResolvePromotionTarget: target.resolve})
	cp.changesWait = 20 * time.Millisecond
	auth := fixtureCredentials(map[string]Principal{
		"user":    {ID: "alice@example.com", CallerID: "user-1", Kind: CallerUser},
		"guide":   {ID: "alice@example.com", CallerID: "guide", Kind: CallerGuide},
		"builder": {ID: "alice@example.com", CallerID: "builder", Kind: CallerBuilder},
		"tests":   {ID: "alice@example.com", CallerID: "tests", Kind: CallerTestWriter},
	})
	srv := httptest.NewServer(NewHTTPHandler(cp, auth))
	t.Cleanup(srv.Close)
	call := func(token, path string) (int, []byte) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode, body
	}
	cases := []struct {
		token      string
		list, wait int
	}{
		{"user", http.StatusOK, http.StatusOK},
		{"guide", http.StatusOK, http.StatusForbidden},
		{"builder", http.StatusOK, http.StatusForbidden},
		{"tests", http.StatusForbidden, http.StatusForbidden},
	}
	listTools := func(token string) map[string]bool {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/mcp",
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{`+
				`"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2026-07-28")
		req.Header.Set("Mcp-Method", "tools/list")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { require.NoError(t, resp.Body.Close()) }()
		var body struct {
			Result struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			} `json:"result"`
		}
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
		names := map[string]bool{}
		for _, tool := range body.Result.Tools {
			names[tool.Name] = true
		}
		return names
	}
	for _, c := range cases {
		t.Run(c.token, func(t *testing.T) {
			listed, body := call(c.token, "/changes")
			assert.Equal(t, c.list, listed)
			if listed == http.StatusOK {
				var fields map[string]any
				require.NoError(t, json.Unmarshal(body, &fields))
				assert.Equal(t, true, fields["approval_available"], "every caller allowed to list sees whether approval is available")
				assert.ElementsMatch(t, []string{"changes", "designing", "unreadable_changes", "version", "approval_available"}, slices.Collect(maps.Keys(fields)))
				assert.Empty(t, fields["unreadable_changes"], "every saved record read, so no change is named unreadable")
				for _, private := range []string{spec.SuiteID, spec.SuiteCommit, spec.Environment, spec.Artifacts["orders"], cp.cards.dir} {
					assert.NotContains(t, string(body), private, "the list reveals no promotion setting or path")
				}
			}
			waited, _ := call(c.token, "/change-updates?since=x")
			assert.Equal(t, c.wait, waited)
			tools := listTools(c.token)
			assert.Equal(t, c.list == http.StatusOK, tools["list_changes"], "list_changes is a tool exactly for the callers allowed to list")
			assert.False(t, tools["wait_for_changes"], "the waiting read is never offered as a tool")
		})
	}
	all, err := genmcpadapter.NewMCPAdapter(genhighbay.NewEndpoints(cp), nil).ToolsList(t.Context(), &genmcpadapter.ToolsListPayload{})
	require.NoError(t, err)
	declared := map[string]bool{}
	for _, tool := range all.Tools {
		declared[tool.Name] = true
	}
	assert.True(t, declared["list_changes"])
	assert.False(t, declared["wait_for_changes"], "the waiting read is HTTP-only: no MCP tool exists for it")
	for _, kind := range []CallerKind{CallerGuide, CallerBuilder, CallerTestWriter, CallerManagement} {
		assert.False(t, OperationAllowed(kind, "wait_for_changes"), "only the user's browser session may wait: %s", kind)
	}
}

// writeListedRun publishes a finished verification run of card for owner
// under runsDir, with its report, as a verify-run supervisor leaves it.
func writeListedRun(t *testing.T, runsDir, owner string, card *genhighbay.ChangeCard, runID string, accepted time.Time, passed bool) {
	t.Helper()
	writeListedRunAt(t, runsDir, owner, card, runID, accepted, passed, strings.Repeat("1", 40), verifyrun.StoryContext{})
}

// writeListedRunAt binds a complete fixture report and request to the supplied
// candidate, including a real commit for public-consumer branch recovery tests.
func writeListedRunAt(
	t *testing.T, runsDir, owner string, card *genhighbay.ChangeCard,
	runID string, accepted time.Time, passed bool, commit string, story verifyrun.StoryContext,
) {
	t.Helper()
	spec := reportSpec{SuiteID: "orders_acceptance", SuiteCommit: strings.Repeat("2", 40), Environment: "sim", Artifacts: map[string]string{"orders": strings.Repeat("a", 64)}}
	report := failingReport(t, card.RequestRevision, commit, spec)
	if passed {
		report = passingReport(t, card.RequestRevision, commit, spec)
	}
	reportDir := filepath.Join(runsDir, "reports")
	require.NoError(t, os.MkdirAll(reportDir, 0o700))
	raw, err := json.Marshal(report)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(reportDir, report.Digest+".json"), raw, 0o600))
	dir := filepath.Join(runsDir, runID)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	req, err := json.Marshal(verifyrun.Request{
		RunID: runID, Owner: owner, ChangeID: card.ChangeID, AcceptedAt: accepted,
		StoryContext: story,
		Plan: verify.Plan{
			CandidateCommit: commit, RequestRevision: card.RequestRevision, SuiteCommit: spec.SuiteCommit, ReportDir: reportDir,
			WorkDir: filepath.Join(dir, "work"),
			Tests:   verify.TestsEvaluator,
		},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "request.json"), req, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "lock"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "result.json"), []byte(`{"kind":"report","report_digest":"`+report.Digest+`"}`), 0o600))
}
