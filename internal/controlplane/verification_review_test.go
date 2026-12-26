// This file tests user review evidence through the real run and approval owners.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// reviewFixture binds a real build/candidate and saved run to a promotion stub.
type reviewFixture struct {
	cp     *ControlPlane
	card   *genhighbay.ChangeCard
	cfg    *VerificationConfig
	req    verifyrun.Request
	report verify.Report
	target *promotionTargetStub
}

// TestRunStoryEvidenceUsesRecordedFlows checks exact generation mapping and the
// distinction between excluded drafts, no recorded context and evaluator unknowns.
func TestRunStoryEvidenceUsesRecordedFlows(t *testing.T) {
	t.Parallel()
	stories := []designeval.StorySummary{{Name: "Orders", Actors: []designeval.StoryActor{{Key: "buyer", Title: "Buyer"}}}}
	for _, key := range []string{"place-order", "cancel-order", "draft-return"} {
		flow := designeval.StoryFlow{Key: key, Title: key, Complete: key != "draft-return",
			Steps: []designeval.StoryStep{{Key: "request", ActorKey: "buyer", Summary: "Buyer requests the action", Kind: "start"}}}
		if flow.Complete {
			flow.Steps = append(flow.Steps, designeval.StoryStep{Key: "result", ActorKey: "buyer", Summary: "Buyer sees the result", Kind: "outcome"})
		}
		stories[0].Flows = append(stories[0].Flows, flow)
	}
	req := verifyrun.Request{Plan: verify.Plan{Tests: verify.TestsWritten}, StoryContext: verifyrun.StoryContext{
		State: verifyrun.StoryRecorded, BuildNumber: 3, BuildStartedAt: time.Now().UTC(), Stories: stories,
	}}
	context, err := runStoryContext(req)
	require.NoError(t, err)
	recorded, ok := context.AsRecorded()
	require.True(t, ok)
	require.Len(t, recorded.Stories, 1)
	assert.Len(t, recorded.Stories[0].Flows, 3, "the draft stays visible")
	mapping, ok := recorded.Mapping.AsMapped()
	require.True(t, ok)
	require.Len(t, mapping.RequiredTests, 2)
	assert.Equal(t, "place_order", mapping.RequiredTests[0].Scenario)
	assert.Equal(t, "cancel_order", mapping.RequiredTests[1].Scenario)
	assert.Equal(t, "place-order", mapping.RequiredTests[0].FlowKey)
	req.Plan.Tests = verify.TestsEvaluator
	context, err = runStoryContext(req)
	require.NoError(t, err)
	recorded, ok = context.AsRecorded()
	require.True(t, ok)
	_, unknown := recorded.Mapping.AsNotRecordedForEvaluator()
	assert.True(t, unknown)
	req.StoryContext = verifyrun.StoryContext{}
	context, err = runStoryContext(req)
	require.NoError(t, err)
	_, missing := context.AsNotRecorded()
	assert.True(t, missing)
}

// TestReviewVerificationObservesApprovalWithoutWriting exercises the shared
// preflight, safe report projection and persisted approval states on real builds.
func TestReviewVerificationObservesApprovalWithoutWriting(t *testing.T) {
	t.Parallel()
	newCase := repeatReviewFixture(t)
	for _, tc := range []struct {
		name   string
		change func(*testing.T, reviewFixture)
		want   genhighbay.RunApprovalObservationKind
	}{
		{name: "passed and current", want: genhighbay.RunApprovalObservationKindAvailable},
		{name: "tests changed", want: genhighbay.RunApprovalObservationKindBlocked, change: func(t *testing.T, f reviewFixture) {
			f.cp.mu.Lock()
			f.cp.verifier.(storedVerification).cfg.Plan.SuiteCommit = strings.Repeat("c", 40)
			f.cp.mu.Unlock()
		}},
		{name: "build replaced", want: genhighbay.RunApprovalObservationKindBlocked, change: func(t *testing.T, f reviewFixture) {
			saveAssignedBuildFixture(t, f.cp, f.card)
		}},
		{name: "artifacts changed", want: genhighbay.RunApprovalObservationKindBlocked, change: func(t *testing.T, f reviewFixture) {
			f.target.artifacts = map[string]string{"orders": "other"}
		}},
		{name: "target report unreadable", want: genhighbay.RunApprovalObservationKindBlocked, change: func(t *testing.T, f reviewFixture) {
			f.target.loadErr = errors.New("promotion report could not be read")
		}},
		{name: "approved", want: genhighbay.RunApprovalObservationKindRecorded, change: func(t *testing.T, f reviewFixture) {
			_, err := f.cp.ApproveMerge(asCaller("alice@example.com", CallerUser), reviewApprovalPayload(f))
			require.NoError(t, err)
		}},
		{name: "saved approval unreadable artifacts", want: genhighbay.RunApprovalObservationKindUnverified, change: func(t *testing.T, f reviewFixture) {
			_, err := f.cp.ApproveMerge(asCaller("alice@example.com", CallerUser), reviewApprovalPayload(f))
			require.NoError(t, err)
			f.target.artifactsErr = errors.New("release binaries could not be read")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCase(t)
			if tc.change != nil {
				tc.change(t, f)
			}
			before := savedProjectFiles(t, f.cp.cards.dir, f.cp.currentWorkspaceDir())
			got, err := f.cp.ReviewVerification(asCaller("alice@example.com", CallerUser), &genhighbay.ReviewVerificationPayload{RunID: f.req.RunID})
			require.NoError(t, err)
			assert.Equal(t, tc.want, got.Review.Approval.Kind())
			assert.Equal(t, before, savedProjectFiles(t, f.cp.cards.dir, f.cp.currentWorkspaceDir()), "review writes no workflow state")
			completed, ok := got.State.AsCompleted()
			require.True(t, ok)
			assert.Equal(t, "holdout-1", completed.Report.Scenarios[1].ID)
			assert.Empty(t, completed.Report.Scenarios[1].Checks)
			context, ok := got.Review.StoryContext.AsRecorded()
			require.True(t, ok)
			assert.Empty(t, context.Stories, "recorded empty is distinct from not recorded")
			if blocked, ok := got.Review.Approval.AsBlocked(); ok {
				assert.NotEmpty(t, blocked.Reason)
			}
		})
	}
}

// TestReviewVerificationRechecksTargetDuringArtifacts verifies that replacing
// the build during an artifact read blocks approval of the original run.
func TestReviewVerificationRechecksTargetDuringArtifacts(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	reading, release := make(chan struct{}), make(chan struct{})
	releaseArtifacts := sync.OnceFunc(func() { close(release) })
	defer releaseArtifacts()
	f.target.artifactsReading, f.target.artifactsRelease = reading, release
	result := make(chan *genhighbay.VerificationReviewResult, 1)
	resultErrors := make(chan error, 1)
	go func() {
		got, err := f.cp.ReviewVerification(asCaller("alice@example.com", CallerUser), &genhighbay.ReviewVerificationPayload{RunID: f.req.RunID})
		result <- got
		resultErrors <- err
	}()
	select {
	case <-reading:
	case <-time.After(10 * time.Second):
		releaseArtifacts()
		t.Fatal("review never reached artifact read")
	}
	saveAssignedBuildFixture(t, f.cp, f.card)
	releaseArtifacts()
	select {
	case got := <-result:
		require.NoError(t, <-resultErrors)
		blocked, ok := got.Review.Approval.AsBlocked()
		require.True(t, ok, "approval kind = %s", got.Review.Approval.Kind())
		assert.Contains(t, blocked.Reason, "This run's build is closed. Its evidence remains available.")
	case <-time.After(10 * time.Second):
		t.Fatal("review did not finish after artifact read")
	}
}

// TestReviewVerificationHTTPPolicy proves required review on the user wire and
// rejects all agent roles at the same boundary that governs MCP discovery.
func TestReviewVerificationHTTPPolicy(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	credentials := map[string]Principal{}
	for _, kind := range []CallerKind{CallerUser, CallerGuide, CallerBuilder, CallerTestWriter} {
		credentials[string(kind)] = Principal{ID: "alice@example.com", CallerID: string(kind), Kind: kind}
	}
	srv := httptest.NewServer(NewHTTPHandler(f.cp, fixtureCredentials(credentials)))
	t.Cleanup(srv.Close)
	for token := range credentials {
		status, body := httpCall(t, srv.URL, token, http.MethodGet, "/verifications/"+f.req.RunID+"/review", "")
		if token != string(CallerUser) {
			assert.Equal(t, http.StatusForbidden, status, body)
			continue
		}
		require.Equal(t, http.StatusOK, status, body)
		var wire struct {
			Review struct {
				StoryContext struct {
					State string `json:"state"`
				} `json:"story_context"`
				Approval struct {
					State string `json:"state"`
				} `json:"approval"`
			} `json:"review"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &wire))
		assert.Equal(t, "recorded", wire.Review.StoryContext.State)
		assert.Equal(t, "available", wire.Review.Approval.State)
		assert.Contains(t, body, `"holdout-1"`)
		assert.NotContains(t, body, `"id":"h"`)
	}
}

// TestReviewVerificationKeepsHistoricalStory reads accepted evidence after a
// real agreement revision and restart, and distinguishes explicitly unrecorded context.
func TestReviewVerificationKeepsHistoricalStory(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	f.req.StoryContext.Stories = sampleAdoptedStories()
	f.req.StoryContext.Stories[0].Flows[0].ExampleIDs = []string{f.card.Examples[0].ID}
	adoptedScenarios, _, err := designeval.StoryScenarios(f.req.StoryContext.Stories)
	require.NoError(t, err)
	require.NotEmpty(t, adoptedScenarios)
	// A historical written-test record keeps the coverage accepted for its
	// flow even when the current server uses a configured evaluator.
	f.req.Plan.Tests = verify.TestsWritten
	f.req.StoryContext.TestCoverage = &verifyrun.TestCoverageSnapshot{
		Report: 1, Answers: []*genhighbay.ConfirmedAnswer{}, Examples: f.card.Examples,
		CoverageStatements: []*genhighbay.TestCoverageStatement{{
			Scenario:    genhighbay.TestCoverageReference(adoptedScenarios[0].Scenario),
			QuestionIds: []genhighbay.TestCoverageReference{},
			ExampleIds:  []genhighbay.TestCoverageReference{genhighbay.TestCoverageReference(f.card.Examples[0].ID)},
			Explanation: "Checks the original refund outcome.",
		}},
	}
	raw, err := json.Marshal(f.req)
	require.NoError(t, err)
	requestFile := filepath.Join(f.cfg.RunsDir, f.req.RunID, "request.json")
	require.NoError(t, os.WriteFile(requestFile, raw, 0o600))
	changeReviewAgreement(t, f)
	require.NoError(t, f.cp.Close())
	f.cp = newControlPlane(t, Options{
		CardsDir: f.cp.cards.dir, WorkspaceDir: f.cp.currentWorkspaceDir(),
		BuildCacheDir: f.cp.buildCacheDir, Verification: f.cfg,
	})
	got, err := f.cp.ReviewVerification(asCaller("alice@example.com", CallerUser), &genhighbay.ReviewVerificationPayload{RunID: f.req.RunID})
	require.NoError(t, err)
	recorded, ok := got.Review.StoryContext.AsRecorded()
	require.True(t, ok)
	assert.Equal(t, storySummaryItems(f.req.StoryContext.Stories), recorded.Stories)
	coverage, ok := recorded.TestCoverage.AsRecorded()
	require.True(t, ok)
	assert.Equal(t, f.req.StoryContext.TestCoverage.Examples, coverage.Examples)
	assert.Equal(t, f.req.StoryContext.TestCoverage.CoverageStatements, coverage.CoverageStatements)
	assert.Equal(t, 1, coverage.Report)
	assert.Equal(t, f.req.Plan.RequestRevision, got.RequestRevision)
	assert.Equal(t, genhighbay.RunApprovalObservationKindBlocked, got.Review.Approval.Kind())

	// Older Story snapshots without this new field remain explicitly unknown.
	f.req.StoryContext.TestCoverage = nil
	oldCoverage, err := json.Marshal(f.req)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(requestFile, oldCoverage, 0o600))
	got, err = f.cp.ReviewVerification(asCaller("alice@example.com", CallerUser), &genhighbay.ReviewVerificationPayload{RunID: f.req.RunID})
	require.NoError(t, err)
	recorded, ok = got.Review.StoryContext.AsRecorded()
	require.True(t, ok)
	_, missingCoverage := recorded.TestCoverage.AsNotRecorded()
	assert.True(t, missingCoverage)

	// A request can explicitly record that the run had no Story evidence.
	f.req.StoryContext = verifyrun.StoryContext{State: verifyrun.StoryNotRecorded}
	raw, err = json.Marshal(f.req)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(requestFile, raw, 0o600))
	got, err = f.cp.ReviewVerification(asCaller("alice@example.com", CallerUser), &genhighbay.ReviewVerificationPayload{RunID: f.req.RunID})
	require.NoError(t, err)
	_, missing := got.Review.StoryContext.AsNotRecorded()
	assert.True(t, missing)
}

// TestReviewVerificationUsesCurrentApprovalReportStore preserves historical
// evidence across a restart while requiring the write owner's current lookup.
func TestReviewVerificationUsesCurrentApprovalReportStore(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	require.NoError(t, f.cp.Close())
	current := *f.cfg
	current.Plan.ReportDir = t.TempDir()
	cp := newControlPlane(t, Options{
		CardsDir: f.cp.cards.dir, WorkspaceDir: f.cp.currentWorkspaceDir(),
		BuildCacheDir: f.cp.buildCacheDir, Verification: &current,
	})
	user := asCaller("alice@example.com", CallerUser)
	get := &genhighbay.GetVerificationPayload{RunID: f.req.RunID}
	reviewReq := &genhighbay.ReviewVerificationPayload{RunID: f.req.RunID}
	evidence, err := cp.GetVerification(user, get)
	require.NoError(t, err, "the run's own saved report remains readable")
	completed, ok := evidence.State.AsCompleted()
	require.True(t, ok)
	assert.Equal(t, f.report.Digest, completed.Report.ReportDigest)
	reviewed, err := cp.ReviewVerification(user, reviewReq)
	require.NoError(t, err)
	assert.Equal(t, evidence.State, reviewed.State, "approval lookup must not replace historical evidence")
	assert.Equal(t, genhighbay.RunApprovalObservationKindBlocked, reviewed.Review.Approval.Kind())
	_, err = cp.ApproveMerge(user, reviewApprovalPayload(f))
	assert.ErrorIs(t, err, fs.ErrNotExist)
	assert.ErrorContains(t, err, "load verification report "+f.report.Digest)
	card, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: f.card.ChangeID})
	require.NoError(t, err)
	assert.Nil(t, card.Approval)

	// Making that exact report available to the configured owner restores both
	// operations; an older run is not globally disqualified by its saved folder.
	raw, err := json.Marshal(f.report)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(current.Plan.ReportDir, f.report.Digest+".json"), raw, 0o600))
	reviewed, err = cp.ReviewVerification(user, reviewReq)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.RunApprovalObservationKindAvailable, reviewed.Review.Approval.Kind())
	approved, err := cp.ApproveMerge(user, reviewApprovalPayload(f))
	require.NoError(t, err)
	require.NotNil(t, approved.Approval)
	assert.Equal(t, f.report.Digest, approved.Approval.ReportDigest)
}

// TestReviewVerificationDoesNotOfferFailedOrIncompleteRuns keeps a completed
// failure distinct from execution failure and interruption in the real read.
func TestReviewVerificationDoesNotOfferFailedOrIncompleteRuns(t *testing.T) {
	t.Parallel()
	newCase := repeatReviewFixture(t)
	for _, kind := range []string{"failed", "execution_failed", "interrupted"} {
		t.Run(kind, func(t *testing.T) {
			f := newCase(t)
			result := verifyrun.Result{Kind: verifyrun.ResultNoReport, Failure: verifyrun.FailureKind(kind),
				Stage: "build", Summary: "Verification stopped before producing a report"}
			if kind == "failed" {
				report := failingReport(t, f.req.Plan.RequestRevision, f.req.Plan.CandidateCommit, reportSpec{
					SuiteID: f.report.Binding.SuiteID, SuiteCommit: f.report.Binding.SuiteCommit,
					Environment: f.report.Binding.Environment, Artifacts: f.target.artifacts,
				})
				raw, err := json.Marshal(report)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(f.cfg.Plan.ReportDir, report.Digest+".json"), raw, 0o600))
				result = verifyrun.Result{Kind: verifyrun.ResultReport, ReportDigest: report.Digest}
			}
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(f.cfg.RunsDir, f.req.RunID, "result.json"), raw, 0o600))
			got, err := f.cp.ReviewVerification(asCaller("alice@example.com", CallerUser), &genhighbay.ReviewVerificationPayload{RunID: f.req.RunID})
			require.NoError(t, err)
			assert.Equal(t, genhighbay.RunApprovalObservationKindBlocked, got.Review.Approval.Kind())
			if kind == "failed" {
				completed, ok := got.State.AsCompleted()
				require.True(t, ok)
				assert.False(t, completed.Report.Passed)
			} else {
				stopped, ok := got.State.AsNotCompleted()
				require.True(t, ok)
				assert.Equal(t, kind, stopped.Kind)
				assert.Equal(t, genhighbay.VerificationStage("build"), stopped.Stage)
			}
		})
	}
}

// newReviewFixture persists a passed run as the supervisor would, with a real
// candidate belonging to the current build and a recorded empty Story.
func newReviewFixture(t *testing.T) reviewFixture {
	t.Helper()
	cfg := verificationConfig(t)
	target := &promotionTargetStub{artifacts: map[string]string{"orders": "d1"}}
	cp, card := verificationSetupWithOptions(t, Options{
		BuildCacheDir: testmodule.CompilerCache(t), Verification: cfg, PromotionTarget: target,
	})
	commit := commitBuilderCandidateFixture(t, cp, card)
	report := passingReport(t, card.RequestRevision, commit, reportSpec{
		SuiteID: "orders_acceptance", SuiteCommit: cfg.Plan.SuiteCommit, Environment: "sim", Artifacts: target.artifacts,
	})
	target.report = report
	cp.mu.RLock()
	build, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	req := writeTargetVerificationFixture(t, cp, build, report)
	return reviewFixture{cp: cp, card: card, cfg: cfg, req: req, report: report, target: target}
}

// repeatReviewFixture builds the candidate once for a review matrix. Each
// case restores its own Git and cards and writes a new run for that copy.
func repeatReviewFixture(t *testing.T) func(*testing.T) reviewFixture {
	t.Helper()
	fixture := newReviewFixture(t)
	seed := snapshotCheckedCandidate(t, fixture.cp)
	binding := fixture.report.Binding
	return func(t *testing.T) reviewFixture {
		t.Helper()
		cfg := verificationConfig(t)
		artifacts := maps.Clone(binding.Artifacts)
		report := passingReport(t, binding.RequestRevision, binding.CandidateCommit, reportSpec{
			SuiteID: binding.SuiteID, SuiteCommit: binding.SuiteCommit,
			Environment: binding.Environment, Artifacts: artifacts,
		})
		target := &promotionTargetStub{artifacts: artifacts, report: report}
		cp := seed.open(t, Options{
			BuildCacheDir: testmodule.CompilerCache(t), Verification: cfg, PromotionTarget: target,
		})
		card := loadMetadataRecord(t, cp, fixture.card.ChangeID).card
		req := writeTargetVerificationFixture(t, cp, mustOpenBuildFile(t, cp), report)
		require.Equal(t, fixture.req.StoryContext, req.StoryContext, "the copied run names the original build and target")
		return reviewFixture{cp: cp, card: card, cfg: cfg, req: req, report: report, target: target}
	}
}

// reviewApprovalPayload binds approval to the exact saved report in a fixture.
func reviewApprovalPayload(f reviewFixture) *genhighbay.ApproveMergePayload {
	return &genhighbay.ApproveMergePayload{ChangeID: f.req.ChangeID, RequestRevision: f.req.Plan.RequestRevision,
		CandidateCommit: f.req.Plan.CandidateCommit, ReportDigest: f.report.Digest,
		TargetID: genhighbay.BuildTargetID(f.req.StoryContext.TargetID), RunID: f.req.RunID}
}

// TestApproveMergeRefusesWhenNewerRunIsDamaged checks that approval refuses
// rather than falling back to the older readable passed run when a newer
// saved run naming this target cannot be read: the refusal names the change
// and the recovery, and no approval is persisted. A torn record that is not
// valid JSON names no target and never refuses approval.
func TestApproveMergeRefusesWhenNewerRunIsDamaged(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	user := asCaller("alice@example.com", CallerUser)

	damagedID := verifyrun.NewRunID()
	dir := filepath.Join(f.cfg.RunsDir, damagedID)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	raw, err := json.Marshal(map[string]any{
		"run_id":        verifyrun.NewRunID(),
		"owner":         f.req.Owner,
		"change_id":     f.card.ChangeID,
		"accepted_at":   f.req.AcceptedAt.Add(time.Hour).Format(time.RFC3339Nano),
		"story_context": map[string]any{"target_id": f.req.StoryContext.TargetID},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "request.json"), raw, 0o600))

	_, err = f.cp.ApproveMerge(user, reviewApprovalPayload(f))
	require.Error(t, err, "a damaged newer run must refuse approval, not fall back to the older passed run")
	assert.Contains(t, err.Error(), f.card.ChangeID, "the refusal names the change")
	assert.Contains(t, err.Error(), unreadableVerificationRecovery, "the refusal names the recovery")
	card, err := f.cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: f.card.ChangeID})
	require.NoError(t, err)
	assert.Nil(t, card.Approval, "the refused approval persists nothing")

	// Replace the held damage with a torn record: it names no target, so
	// approval of the readable passed run proceeds.
	require.NoError(t, os.RemoveAll(dir))
	tornDir := filepath.Join(f.cfg.RunsDir, verifyrun.NewRunID())
	require.NoError(t, os.MkdirAll(tornDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tornDir, "request.json"), []byte(`{not-json`), 0o600))
	approved, err := f.cp.ApproveMerge(user, reviewApprovalPayload(f))
	require.NoError(t, err, "a torn record must never refuse approval")
	require.NotNil(t, approved.Approval)

	latest := writeTargetVerificationFixture(t, f.cp, mustOpenBuildFile(t, f.cp), f.report)
	require.NoError(t, os.WriteFile(filepath.Join(f.cfg.RunsDir, latest.RunID, "result.json"), []byte("{"), 0o600))
	_, err = f.cp.ApproveMerge(user, reviewApprovalPayload(f))
	assert.ErrorContains(t, err, unreadableVerificationRecovery, "a damaged newer result offers the same recovery as a damaged request")
	request := reviewApprovalPayload(f)
	request.RunID = latest.RunID
	_, err = f.cp.ApproveMerge(user, request)
	assert.ErrorContains(t, err, unreadableVerificationRecovery, "direct approval of the damaged result offers the same recovery")
}

// TestListTargetVerificationsReportsUnreadableHoldsApproval checks that the
// build history's unreadable_holds_approval is derived server-side from the
// same newer-than predicate approval applies: false over a readable history,
// true while a damaged run naming this build is newer than its newest
// readable run. The unreadable run is named with its acceptance time.
func TestListTargetVerificationsReportsUnreadableHoldsApproval(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	user := asCaller("alice@example.com", CallerUser)
	payload := &genhighbay.ListTargetVerificationsPayload{
		TargetID: genhighbay.BuildTargetID(f.req.StoryContext.TargetID),
	}

	history, err := f.cp.ListTargetVerifications(user, payload)
	require.NoError(t, err)
	assert.False(t, history.UnreadableHoldsApproval, "a fully readable history holds no approval")
	assert.Empty(t, history.UnreadableRuns)

	damagedID := verifyrun.NewRunID()
	dir := filepath.Join(f.cfg.RunsDir, damagedID)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	raw, err := json.Marshal(map[string]any{
		"run_id":      verifyrun.NewRunID(),
		"owner":       f.req.Owner,
		"change_id":   f.card.ChangeID,
		"accepted_at": f.req.AcceptedAt.Add(time.Hour).Format(time.RFC3339Nano),
		"story_context": map[string]any{
			"target_id":        f.req.StoryContext.TargetID,
			"build_number":     f.req.StoryContext.BuildNumber,
			"build_started_at": f.req.StoryContext.BuildStartedAt,
		},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "request.json"), raw, 0o600))

	history, err = f.cp.ListTargetVerifications(user, payload)
	require.NoError(t, err)
	require.Len(t, history.UnreadableRuns, 1)
	assert.Equal(t, damagedID, history.UnreadableRuns[0].RunID)
	require.NotNil(t, history.UnreadableRuns[0].AcceptedAt, "the damaged record still names its acceptance time")
	assert.True(t, history.UnreadableHoldsApproval, "the newer damaged run holds approval until verification runs again")
}

// TestUnreadableHoldsApprovalFollowsApprovalsTarget checks that the flag
// follows approval's own scope — the target being listed — not the newest
// readable run of the change across the build's targets: a readable run
// on another target accepted after the damage must not clear the warning
// while approving this target still refuses.
func TestUnreadableHoldsApprovalFollowsApprovalsTarget(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	user := asCaller("alice@example.com", CallerUser)

	// Another target of the same change is verified again after the damage.
	other := f.req
	other.RunID = verifyrun.NewRunID()
	other.AcceptedAt = f.req.AcceptedAt.Add(2 * time.Hour)
	other.StoryContext.TargetID = strings.Repeat("b", 32)
	other.Plan.ReportDir = filepath.Join(f.cfg.RunsDir, other.RunID, "work")
	require.NoError(t, os.MkdirAll(other.Plan.ReportDir, 0o700))
	writeStudioRunOnDisk(t, f.cp.runsDir, other.Plan.ReportDir, verifyrun.Run{
		Request: other, State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: f.report},
	})

	// A damaged run naming this target sits between the two readable runs.
	damagedID := verifyrun.NewRunID()
	dir := filepath.Join(f.cfg.RunsDir, damagedID)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	raw, err := json.Marshal(map[string]any{
		"run_id":      verifyrun.NewRunID(),
		"owner":       f.req.Owner,
		"change_id":   f.card.ChangeID,
		"accepted_at": f.req.AcceptedAt.Add(time.Hour).Format(time.RFC3339Nano),
		"story_context": map[string]any{
			"target_id":        f.req.StoryContext.TargetID,
			"build_number":     f.req.StoryContext.BuildNumber,
			"build_started_at": f.req.StoryContext.BuildStartedAt,
		},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "request.json"), raw, 0o600))

	history, err := f.cp.ListTargetVerifications(user, &genhighbay.ListTargetVerificationsPayload{
		TargetID: genhighbay.BuildTargetID(f.req.StoryContext.TargetID),
	})
	require.NoError(t, err)
	assert.True(t, history.UnreadableHoldsApproval,
		"damage holding this target warns even though another target was verified later")

	_, err = f.cp.ApproveMerge(user, reviewApprovalPayload(f))
	assert.ErrorContains(t, err, unreadableVerificationRecovery,
		"approving this target gives the recovery for the same damage the flag reports")
}

// TestListTargetVerificationsKeepsCurrentVerdictWhenEarlierTargetIsDamaged
// checks on one three-target build (T0, T1, T2) that a damaged newer run on
// earlier target T1 never hides current target T2's history or undamaged
// earlier prefix target T0, keeps T1 unapprovable, keeps unreadable_runs
// owned strictly by ListBuild, and never omits another target's telemetry or
// a genuine read failure when T1's damage is already listed.
func TestListTargetVerificationsKeepsCurrentVerdictWhenEarlierTargetIsDamaged(t *testing.T) {
	t.Parallel()
	f := newUnapprovedMergeFixture(t)
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	f.cp.traceProvider = provider

	publishTarget := func(assemble func(*testing.T, string, string, reportSpec) verify.Report) mergeSelection {
		t.Helper()
		target := f.build.Targets[0]
		targetID, err := newStudioAttemptID()
		require.NoError(t, err)
		target.ID, target.Cause = targetID, buildTargetDependencies
		f.build.Targets = append(f.build.Targets, target)
		f.build.AttemptID = targetID
		f.cp.mu.Lock()
		err = f.cp.cards.saveOpenBuild(f.build)
		f.cp.mu.Unlock()
		require.NoError(t, err)
		f.writeReport(t, assemble)
		return f.payload
	}

	// T0: undamaged prefix target; T1: earlier passed target held by damage; T2: current target.
	t0Run := f.payload
	t1Run := publishTarget(passingReport)
	t2Run := publishTarget(failingReport)

	writeDamaged := func(targetID genhighbay.BuildTargetID, withBuildIdentity, retiredPlan bool) (string, string) {
		t.Helper()
		damagedID := verifyrun.NewRunID()
		dir := filepath.Join(f.cp.runsDir, damagedID)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		story := map[string]any{"target_id": string(targetID)}
		if withBuildIdentity {
			story["build_number"] = f.build.Number
			story["build_started_at"] = f.build.StartedAt.UTC().Format(time.RFC3339Nano)
		}
		doc := map[string]any{
			"run_id":        verifyrun.NewRunID(),
			"owner":         f.cp.team.Owner,
			"change_id":     f.payload.ChangeID,
			"accepted_at":   time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano),
			"story_context": story,
		}
		if retiredPlan {
			doc["run_id"] = damagedID
			doc["plan"] = "retired-shape"
		}
		raw, err := json.Marshal(doc)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "request.json"), raw, 0o600))
		return damagedID, dir
	}

	spanErrorMessages := func() []string {
		var messages []string
		for _, span := range exporter.GetSpans().Snapshots() {
			if span.Name() != "highbay.controlplane.list_target_verifications" || span.Status().Code != codes.Error {
				continue
			}
			for _, event := range span.Events() {
				for _, attr := range event.Attributes {
					if attr.Key == "exception.message" {
						messages = append(messages, attr.Value.AsString())
					}
				}
			}
		}
		return messages
	}

	assertCurrentHistory := func(wantUnreadable []string, wantSpanText string) {
		t.Helper()
		exporter.Reset()
		history, err := f.cp.ListTargetVerifications(f.ctx, &genhighbay.ListTargetVerificationsPayload{
			TargetID: t2Run.TargetID,
		})
		require.NoError(t, err, "damaged earlier target must not fail current target history")
		require.NotNil(t, history.CurrentTargetID)
		assert.Equal(t, t2Run.TargetID, *history.CurrentTargetID)
		assert.False(t, history.UnreadableHoldsApproval, "current target T2 has readable latest evidence")
		require.Len(t, history.Runs, 3)
		assert.Equal(t, t2Run.RunID, history.Runs[0].RunID)
		if len(wantUnreadable) == 0 {
			assert.Empty(t, history.UnreadableRuns, "partial record without build identity must not be misattributed into unreadable_runs")
		} else {
			require.Len(t, history.UnreadableRuns, len(wantUnreadable))
			assert.Equal(t, wantUnreadable[0], history.UnreadableRuns[0].RunID)
		}
		require.NotNil(t, history.MergeablePreviousTarget, "undamaged earlier target T0 remains eligible")
		assert.Equal(t, t0Run.TargetID, history.MergeablePreviousTarget.Target.ID)
		assert.Equal(t, t0Run.RunID, history.MergeablePreviousTarget.RunID)
		assert.Contains(t, strings.Join(spanErrorMessages(), "\n"), wantSpanText,
			"damaged earlier target evidence must be recorded on the span")
	}

	// Variant 1: earlier damage without build identity stays out of unreadable_runs.
	_, partialDir := writeDamaged(t1Run.TargetID, false, false)
	assertCurrentHistory(nil, verifyrun.ErrTargetLatestDamaged.Error())
	t1Partial, err := f.cp.ListTargetVerifications(f.ctx, &genhighbay.ListTargetVerificationsPayload{
		TargetID: t1Run.TargetID,
	})
	require.NoError(t, err)
	assert.True(t, t1Partial.UnreadableHoldsApproval, "listing T1 reports that damage holds T1 approval")
	assert.Empty(t, t1Partial.UnreadableRuns, "listing T1 also keeps partial record out of unreadable_runs")
	require.NoError(t, os.RemoveAll(partialDir))

	// Variant 2: earlier damage with build identity appears in unreadable_runs and keeps T1 unapprovable.
	listedID, _ := writeDamaged(t1Run.TargetID, true, false)
	assertCurrentHistory([]string{listedID}, "Story context state is required")
	_, err = f.cp.ApproveMerge(f.ctx, approvalFromMerge(&t1Run))
	assert.ErrorContains(t, err, unreadableVerificationRecovery, "damaged T1 must stay unapprovable")
	t1Review, err := f.cp.ReviewVerification(f.ctx, &genhighbay.ReviewVerificationPayload{RunID: t1Run.RunID})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.RunApprovalObservationKindBlocked, t1Review.Review.Approval.Kind())
	t1Listed, err := f.cp.ListTargetVerifications(f.ctx, &genhighbay.ListTargetVerificationsPayload{
		TargetID: t1Run.TargetID,
	})
	require.NoError(t, err)
	assert.True(t, t1Listed.UnreadableHoldsApproval, "listing T1 reports that listed damage holds T1 approval")
	require.Len(t, t1Listed.UnreadableRuns, 1)
	assert.Equal(t, listedID, t1Listed.UnreadableRuns[0].RunID)

	// With T1's damage already listed in unreadable_runs, separate partial damage
	// on T2 is still recorded on the span without misattributing it into unreadable_runs.
	_, t2PartialDir := writeDamaged(t2Run.TargetID, false, true)
	exporter.Reset()
	bothHistory, err := f.cp.ListTargetVerifications(f.ctx, &genhighbay.ListTargetVerificationsPayload{
		TargetID: t2Run.TargetID,
	})
	require.NoError(t, err)
	assert.True(t, bothHistory.UnreadableHoldsApproval, "T2's own newer partial damage holds T2 approval")
	require.Len(t, bothHistory.UnreadableRuns, 1)
	assert.Equal(t, listedID, bothHistory.UnreadableRuns[0].RunID)
	joined := strings.Join(spanErrorMessages(), "\n")
	assert.Contains(t, joined, "Story context state is required", "listed T1 damage stays on the span")
	assert.Contains(t, joined, "cannot unmarshal string", "T2 damage is not omitted when T1 damage is already listed")
	require.NoError(t, os.RemoveAll(t2PartialDir))

	// With T1's damage already listed, a genuine downstream read failure still refuses unavailable.
	require.NoError(t, os.WriteFile(f.cp.cards.path(f.payload.ChangeID), []byte("{corrupt-card"), 0o600))
	_, err = f.cp.ListTargetVerifications(f.ctx, &genhighbay.ListTargetVerificationsPayload{
		TargetID: t2Run.TargetID,
	})
	assertRefusalSays(t, err, "unavailable", "Highbay could not read or start verification for this build.")
}

// changeReviewAgreement changes a real confirmed example while retaining identity.
func changeReviewAgreement(t *testing.T, f reviewFixture) {
	t.Helper()
	example := *f.card.Examples[0]
	example.ExpectedOutcome = "Manager reviews the refund"
	_, err := f.cp.ConfirmIntent(asCaller("alice@example.com", CallerUser), &genhighbay.ConfirmIntentPayload{
		ChangeID: f.card.ChangeID, RequestRevision: f.card.RequestRevision,
		Answers: map[string]string{}, Examples: []*genhighbay.AcceptanceExample{&example},
	})
	require.NoError(t, err)
}
