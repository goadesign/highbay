// This file tests Checkpoint 5 (CP5) promotion approval recording
// (`approve_merge`) and read-time verification of saved approvals against the
// chosen tests' commit and the bound PromotionTarget across Go, HTTP, and MCP.

package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/embedded"
	"go.opentelemetry.io/otel/trace/noop"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genmcpadapter "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/verify/suite"
	"goa.design/goa-ai/eval"
)

type (
	// reportSpec holds the suite and binary fields assembleReport binds into a
	// fixture verification report.
	reportSpec struct {
		SuiteID     string
		SuiteCommit string
		Environment string
		Artifacts   map[string]string
		// PublicScenario names the public case when the report must cover a Story flow.
		PublicScenario string
	}

	// promotionTargetStub is a PromotionTarget serving one report and fixed
	// binary digests. When loading and release are set, LoadReport signals
	// loading and waits for release, so a test can change the card or its
	// accepted tests mid-approval.
	promotionTargetStub struct {
		// report is the only report LoadReport returns, whatever the digest.
		report verify.Report
		// artifacts is what CurrentArtifacts returns.
		artifacts map[string]string
		// loading, when set, is closed when LoadReport starts.
		loading chan struct{}
		// release, when set, is waited on before LoadReport returns.
		release chan struct{}
		// loadErr, when set, is returned by LoadReport.
		loadErr error
		// artifactsErr, when set, is returned by CurrentArtifacts.
		artifactsErr error
		// artifactsReading, when set, is closed when CurrentArtifacts starts.
		artifactsReading chan struct{}
		// artifactsRelease, when set, is waited on before CurrentArtifacts returns.
		artifactsRelease chan struct{}
	}

	// checkedCandidateTree holds a closed fixture's committed repository,
	// cards, and open build. Each consumer restores them into its own paths.
	checkedCandidateTree struct {
		repo  []cachedFixtureTreeEntry
		cards []cachedFixtureTreeEntry
		build buildFile
	}

	// recordingTracerProvider is an OpenTelemetry TracerProvider that captures
	// spans created during a test without importing external SDK packages.
	recordingTracerProvider struct {
		embedded.TracerProvider
		mu    sync.Mutex
		spans []*recordedSpan
	}

	// recordedEvent captures the name and attributes of one span event.
	recordedEvent struct {
		name  string
		attrs []attribute.KeyValue
	}

	// recordedSpan captures the name, attributes, events, recorded errors, and
	// status of one OpenTelemetry span.
	recordedSpan struct {
		trace.Span
		mu         sync.Mutex
		name       string
		attrs      []attribute.KeyValue
		events     []recordedEvent
		errors     []error
		statusCode codes.Code
		statusDesc string
		ended      bool
	}
)

// TestApproveMergeRecordsApprovalForTheCheckedTarget checks that approval
// belongs to the passed target and its agreed revision. An earlier revision
// can still be approved while its accepted target is eligible. Replacing
// the build while the report loads prevents saving its approval.
func TestApproveMergeRecordsApprovalForTheCheckedTarget(t *testing.T) {
	t.Parallel()
	aliceCtx := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	bobCtx := WithPrincipal(context.Background(), Principal{ID: "bob@example.com", CallerID: "bob@example.com", Kind: CallerUser})
	var commit string
	analysis := &genhighbay.CP1Analysis{
		Summary:     "Refunds up to $50 are instant.",
		Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
		Examples: []*genhighbay.CP1AnalysisExample{{
			Scenario: "Refund at the limit", InputSummary: "Order total $50.00",
			ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
		}},
		PreservedBehaviors: []string{},
	}
	spec := reportSpec{
		SuiteID: "orders_acceptance", SuiteCommit: "suite-1", Environment: "sim",
		Artifacts: map[string]string{"orders": "d1"},
	}

	seedCfg := verificationConfig(t)
	seedCfg.Plan.SuiteCommit = spec.SuiteCommit
	seedWorkspace := realTempDir(t)
	seedCards := filepath.Join(realTempDir(t), "cards")
	seedCP := newControlPlane(t, buildFixtureOptions(t, Options{
		WorkspaceDir:  seedWorkspace,
		CardsDir:      seedCards,
		BuildCacheDir: t.TempDir(),
		Verification:  seedCfg,
	}))
	seedCard := saveProposedCardFixture(t, seedCP, "alice@example.com", "chg", "Refunds up to $50 are instant.", analysis)
	seedCard = attachBuildSnapshot(t, seedCP, seedCard.ChangeID)
	seedCard = mustConfirmNoop(t, seedCP, aliceCtx, seedCard)
	saveStoredBuildFixture(t, seedCP, seedCard)
	require.Equal(t, StatusConfirmed, seedCard.Status)
	commit = commitBuilderCandidateFixture(t, seedCP, seedCard)
	seed := snapshotCheckedCandidate(t, seedCP)
	baseReport := passingReport(t, seedCard.RequestRevision, commit, spec)

	seeded := map[*ControlPlane]*genhighbay.ApproveMergePayload{}
	// setup materializes the pre-built confirmed card and candidate commit in
	// fresh temporary directories and binds a passing report for spec.
	setup := func(t *testing.T) (*ControlPlane, *promotionTargetStub, *genhighbay.ChangeCard) {
		t.Helper()
		cfg := verificationConfig(t)
		cfg.Plan.SuiteCommit = spec.SuiteCommit
		target := &promotionTargetStub{artifacts: maps.Clone(spec.Artifacts), report: baseReport}
		cp := seed.open(t, Options{
			BuildCacheDir:   t.TempDir(),
			Verification:    cfg,
			PromotionTarget: target,
		})
		cardCopy := *seedCard
		seeded[cp] = approveTargetFixture(t, cp, baseReport)
		return cp, target, &cardCopy
	}
	approveAt := func(ctx context.Context, cp *ControlPlane, revision, candidate, digest string) (*genhighbay.ChangeCard, error) {
		payload := genhighbay.ApproveMergePayload{
			ChangeID: "chg", RequestRevision: revision, CandidateCommit: candidate, ReportDigest: digest,
		}
		if seed := seeded[cp]; seed != nil {
			payload.TargetID, payload.RunID = seed.TargetID, seed.RunID
		}
		return cp.ApproveMerge(ctx, &payload)
	}
	approve := func(ctx context.Context, cp *ControlPlane, card *genhighbay.ChangeCard, digest string) (*genhighbay.ChangeCard, error) {
		return approveAt(ctx, cp, card.RequestRevision, commit, digest)
	}
	reconfirm := func(cp *ControlPlane, card *genhighbay.ChangeCard, outcome string) (*genhighbay.ChangeCard, error) {
		ex := *card.Examples[0]
		ex.ExpectedOutcome = outcome
		return cp.ConfirmIntent(aliceCtx, &genhighbay.ConfirmIntentPayload{
			ChangeID: "chg", RequestRevision: card.RequestRevision, Answers: map[string]string{}, Examples: []*genhighbay.AcceptanceExample{&ex},
		})
	}

	t.Run("approval is recorded and survives a no-op confirmation", func(t *testing.T) {
		cp, target, card := setup(t)
		approved, err := approve(aliceCtx, cp, card, target.report.Digest)
		require.NoError(t, err)
		assert.Equal(t, &genhighbay.PromotionApproval{
			ApprovedBy: "alice@example.com", ReportDigest: target.report.Digest, CandidateCommit: commit,
			SuiteID: "orders_acceptance", SuiteCommit: "suite-1", Environment: "sim",
			TargetID: seeded[cp].TargetID, RunID: seeded[cp].RunID,
			Agreements: []*genhighbay.AgreedChangeSummary{{ChangeID: "chg", RequestRevision: seedCard.RequestRevision, Summary: seedCard.Summary}},
			Artifacts:  map[string]string{"orders": "d1"}, ScenarioCount: 2,
			TestSource: genhighbay.NewVerificationTestSourceEvaluator(&genhighbay.OperatorEvaluatorTests{}),
		}, approved.Approval)
		assert.Nil(t, approved.UnverifiedApproval)
		assert.Equal(t, card.RequestRevision, approved.RequestRevision, "approval is not part of the revision")
		assert.Nil(t, card.Approval, "the card returned before approval is not changed")

		read := mustGetChange(t, cp, aliceCtx, "chg")
		assert.Equal(t, approved.Approval, read.Approval)
		assert.Nil(t, read.UnverifiedApproval)

		same, err := reconfirm(cp, card, card.Examples[0].ExpectedOutcome)
		require.NoError(t, err)
		assert.Equal(t, approved.Approval, same.Approval)
		assert.Nil(t, same.UnverifiedApproval)

		changed, err := reconfirm(cp, card, "Manager approval")
		require.NoError(t, err)
		assert.NotEqual(t, card.RequestRevision, changed.RequestRevision)
		assert.Nil(t, changed.Approval, "a new revision drops the approval")
		assert.Nil(t, changed.UnverifiedApproval)
	})

	t.Run("approval without promotion settings loads the report from the verifier and records empty artifacts", func(t *testing.T) {
		cfg := verificationConfig(t)
		cfg.Plan.SuiteCommit = spec.SuiteCommit
		cp := seed.open(t, Options{
			BuildCacheDir: t.TempDir(),
			Verification:  cfg,
		})
		card := *seedCard
		seeded[cp] = approveTargetFixture(t, cp, baseReport)

		approved, err := approve(aliceCtx, cp, &card, baseReport.Digest)
		require.NoError(t, err)
		assert.Equal(t, &genhighbay.PromotionApproval{
			ApprovedBy: "alice@example.com", ReportDigest: baseReport.Digest, CandidateCommit: commit,
			SuiteID: "orders_acceptance", SuiteCommit: "suite-1", Environment: "sim",
			TargetID: seeded[cp].TargetID, RunID: seeded[cp].RunID,
			Agreements: []*genhighbay.AgreedChangeSummary{{ChangeID: "chg", RequestRevision: seedCard.RequestRevision, Summary: seedCard.Summary}},
			Artifacts:  map[string]string{}, ScenarioCount: 2,
			TestSource: genhighbay.NewVerificationTestSourceEvaluator(&genhighbay.OperatorEvaluatorTests{}),
		}, approved.Approval)
		assert.Nil(t, approved.UnverifiedApproval)

		read := mustGetChange(t, cp, aliceCtx, "chg")
		assert.Equal(t, approved.Approval, read.Approval)
		assert.Nil(t, read.UnverifiedApproval)
	})

	t.Run("a saved approval is current only while the chosen tests and target artifacts match", func(t *testing.T) {
		changes := []struct {
			name    string
			change  func(*ControlPlane, *promotionTargetStub)
			restore func(*ControlPlane, *promotionTargetStub)
		}{
			{
				name: "suite commit",
				change: func(cp *ControlPlane, _ *promotionTargetStub) {
					cp.mu.Lock()
					cp.verifier.(storedVerification).cfg.Plan.SuiteCommit = "suite-2"
					cp.mu.Unlock()
				},
				restore: func(cp *ControlPlane, _ *promotionTargetStub) {
					cp.mu.Lock()
					cp.verifier.(storedVerification).cfg.Plan.SuiteCommit = spec.SuiteCommit
					cp.mu.Unlock()
				},
			},
			{
				name: "binary digest",
				change: func(_ *ControlPlane, target *promotionTargetStub) {
					target.artifacts = map[string]string{"orders": "d2"}
				},
				restore: func(_ *ControlPlane, target *promotionTargetStub) {
					target.artifacts = maps.Clone(spec.Artifacts)
				},
			},
			{
				name: "extra binary",
				change: func(_ *ControlPlane, target *promotionTargetStub) {
					target.artifacts = map[string]string{"orders": "d1", "worker": "d3"}
				},
				restore: func(_ *ControlPlane, target *promotionTargetStub) {
					target.artifacts = maps.Clone(spec.Artifacts)
				},
			},
		}
		for _, tc := range changes {
			t.Run(tc.name, func(t *testing.T) {
				cp, target, card := setup(t)
				approved, err := approve(aliceCtx, cp, card, target.report.Digest)
				require.NoError(t, err)
				saved := *approved.Approval

				tc.change(cp, target)

				read := mustGetChange(t, cp, aliceCtx, "chg")
				assert.Nil(t, read.Approval, "get_change does not present a stale approval")
				assert.Nil(t, read.UnverifiedApproval, "changed inputs are stale, not unverified")
				assert.Equal(t, card.RequestRevision, read.RequestRevision)
				same, err := reconfirm(cp, card, card.Examples[0].ExpectedOutcome)
				require.NoError(t, err)
				assert.Nil(t, same.Approval, "an unchanged confirm_intent does not either")
				assert.Nil(t, same.UnverifiedApproval)
				assert.Equal(t, card.RequestRevision, same.RequestRevision)
				assert.Equal(t, saved, *approved.Approval, "the returned approval record is not changed")

				// Restoring the approved inputs presents the saved approval again.
				tc.restore(cp, target)
				read = mustGetChange(t, cp, aliceCtx, "chg")
				assert.Equal(t, &saved, read.Approval)
				assert.Nil(t, read.UnverifiedApproval)
			})
		}
	})

	t.Run("an approval is returned as unverified when current inputs cannot be read", func(t *testing.T) {
		cp, target, card := setup(t)
		approved, err := approve(aliceCtx, cp, card, target.report.Digest)
		require.NoError(t, err)
		target.artifactsErr = errors.New("target runs prompt overrides no report covers")
		read := mustGetChange(t, cp, aliceCtx, "chg")
		assert.Nil(t, read.Approval)
		require.NotNil(t, read.UnverifiedApproval)
		assert.Equal(t, approved.Approval, read.UnverifiedApproval.Approval)
		assert.Contains(t, read.UnverifiedApproval.Reason, "because the release binaries could not be read")
		assert.Contains(t, read.UnverifiedApproval.Reason, "in a folder named after the commit")
		assert.Contains(t, read.UnverifiedApproval.Reason, "read the approval again")
		assert.Contains(t, read.UnverifiedApproval.Reason, "Check again in Evidence & runs")
		assert.NotContains(t, read.UnverifiedApproval.Reason, "/")
		assert.NotContains(t, read.UnverifiedApproval.Reason, "get_change")
		assert.NotContains(t, read.UnverifiedApproval.Reason, "approve_merge")

		same, err := reconfirm(cp, card, card.Examples[0].ExpectedOutcome)
		require.NoError(t, err)
		assert.Nil(t, same.Approval)
		require.NotNil(t, same.UnverifiedApproval)
		assert.Equal(t, approved.Approval, same.UnverifiedApproval.Approval)
		assert.Contains(t, same.UnverifiedApproval.Reason, "because the release binaries could not be read")
	})

	t.Run("a card without an approval never reads the target", func(t *testing.T) {
		cp, target, _ := setup(t)
		target.artifactsErr = errors.New("must not be called")
		read := mustGetChange(t, cp, aliceCtx, "chg")
		assert.Nil(t, read.Approval)
		assert.Nil(t, read.UnverifiedApproval)
	})

	t.Run("checking an approval does not hold the card lock", func(t *testing.T) {
		cp, target, card := setup(t)
		_, err := approve(aliceCtx, cp, card, target.report.Digest)
		require.NoError(t, err)
		reading, release := make(chan struct{}), make(chan struct{})
		target.artifactsReading, target.artifactsRelease = reading, release
		got := make(chan *genhighbay.ChangeCard, 1)
		go func() {
			detail, err := cp.GetChange(aliceCtx, &genhighbay.GetChangePayload{ChangeID: "chg"})
			if !assert.NoError(t, err) {
				got <- nil
				return
			}
			got <- detail.Card
		}()
		<-reading
		// While get_change waits on the target, a confirmation that takes
		// the lock completes.
		changed, err := reconfirm(cp, card, "Manager approval")
		require.NoError(t, err)
		assert.Nil(t, changed.Approval)
		close(release)
		read := <-got
		assert.Equal(t, card.RequestRevision, read.RequestRevision, "get_change answers for the card it read")
	})

	t.Run("an unchanged confirmation checking the approval does not hold the card lock", func(t *testing.T) {
		cp, target, card := setup(t)
		_, err := approve(aliceCtx, cp, card, target.report.Digest)
		require.NoError(t, err)
		reading, release := make(chan struct{}), make(chan struct{})
		target.artifactsReading, target.artifactsRelease = reading, release
		got := make(chan *genhighbay.ChangeCard, 1)
		go func() {
			same, err := reconfirm(cp, card, card.Examples[0].ExpectedOutcome)
			assert.NoError(t, err)
			got <- same
		}()
		<-reading
		changed, err := reconfirm(cp, card, "Manager approval")
		require.NoError(t, err, "a second confirmation takes the lock while the first waits on the target")
		assert.NotEqual(t, card.RequestRevision, changed.RequestRevision)
		close(release)
		same := <-got
		assert.Equal(t, card.RequestRevision, same.RequestRevision)
	})

	t.Run("an approval recorded from inputs measured before the target changed is not presented", func(t *testing.T) {
		cp, target, card := setup(t)
		reading, release := make(chan struct{}), make(chan struct{})
		target.artifactsReading, target.artifactsRelease = reading, release
		errc := make(chan error, 1)
		go func() {
			_, err := approve(aliceCtx, cp, card, target.report.Digest)
			errc <- err
		}()
		<-reading
		// approve_merge has measured the old artifacts; the target now changes.
		target.artifacts = map[string]string{"orders": "d2"}
		close(release)
		require.NoError(t, <-errc, "the approval matched what was measured")

		read := mustGetChange(t, cp, aliceCtx, "chg")
		assert.Nil(t, read.Approval, "a fresh read checks the changed target")
	})

	t.Run("replacing the build while the report loads refuses approval", func(t *testing.T) {
		cp, target, card := setup(t)
		target.loading = make(chan struct{})
		target.release = make(chan struct{})
		releaseReport := sync.OnceFunc(func() { close(target.release) })
		defer releaseReport()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		user := WithPrincipal(ctx, Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
		errc := make(chan error, 1)
		go func() {
			_, err := approve(user, cp, card, target.report.Digest)
			errc <- err
		}()
		select {
		case <-target.loading:
		case <-ctx.Done():
			t.Fatal("approval did not reach the report read")
		}
		saveAssignedBuildFixture(t, cp, card)
		releaseReport()
		select {
		case err := <-errc:
			assertRefusalSays(t, err, "conflict", "This run's build is closed. Its evidence remains available.")
		case <-ctx.Done():
			t.Fatal("approval did not finish after reading the report")
		}

		saved, found, err := cp.cards.load(card.ChangeID)
		require.NoError(t, err)
		require.True(t, found)
		assert.Nil(t, saved.card.Approval)
	})

	t.Run("candidate commit other than the report's is stale", func(t *testing.T) {
		cp, target, card := setup(t)
		_, err := approveAt(aliceCtx, cp, card.RequestRevision, strings.Repeat("f", 40), target.report.Digest)
		require.ErrorIs(t, err, verify.ErrStaleReport)
		assert.ErrorContains(t, err, "candidate commit")
	})

	t.Run("an earlier revision can be approved while its accepted target stays open", func(t *testing.T) {
		cp, target, card := setup(t)
		current, err := reconfirm(cp, card, "Manager approval")
		require.NoError(t, err)
		require.NotEqual(t, card.RequestRevision, current.RequestRevision)
		approved, err := approve(aliceCtx, cp, card, target.report.Digest)
		require.NoError(t, err)
		require.NotNil(t, approved.Approval)
		assert.Equal(t, card.RequestRevision, approved.RequestRevision)
		assert.Equal(t, seeded[cp].TargetID, approved.Approval.TargetID)
		read := mustGetChange(t, cp, aliceCtx, card.ChangeID)
		assert.Equal(t, current.RequestRevision, read.RequestRevision)
		assert.Nil(t, read.Approval)
	})

	t.Run("card still needs confirmation", func(t *testing.T) {
		ambiguous := &genhighbay.CP1Analysis{
			Summary:     "Refunds up to $50 are instant.",
			Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{{Question: "Is $50.00 itself instant?", Options: []string{"instant", "manager"}}},
			Examples: []*genhighbay.CP1AnalysisExample{{
				Scenario: "Refund at the limit", InputSummary: "Order total $50.00",
				ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
			}},
			PreservedBehaviors: []string{},
		}
		cfg := verificationConfig(t)
		cfg.Plan.SuiteCommit = spec.SuiteCommit
		cp := newControlPlane(t, buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(),
			Verification:    cfg,
			PromotionTarget: &promotionTargetStub{artifacts: maps.Clone(spec.Artifacts)},
		}))
		card := saveProposedCardFixture(t, cp, "alice@example.com", "chg", "Refunds up to $50 are instant.", ambiguous)
		_, err := approve(aliceCtx, cp, card, strings.Repeat("0", 64))
		assert.ErrorContains(t, err, "must be confirmed")
	})

	rejections := []struct {
		name           string
		ctx            context.Context
		token          string
		change         func(cp *ControlPlane, target *promotionTargetStub, card *genhighbay.ChangeCard) string
		wantErr        string
		isStale        bool
		wantHTTPStatus int
	}{
		{"caller does not own the card", bobCtx, "bob-token", func(_ *ControlPlane, target *promotionTargetStub, _ *genhighbay.ChangeCard) string {
			return target.report.Digest
		}, "is not the owner", false, http.StatusForbidden},
		{"target returns a different report", aliceCtx, "alice-token", func(_ *ControlPlane, target *promotionTargetStub, card *genhighbay.ChangeCard) string {
			digest := target.report.Digest
			target.report = failingReport(t, card.RequestRevision, commit, spec)
			return digest
		}, "returned report", false, http.StatusInternalServerError},
		{"measured binary differs", aliceCtx, "alice-token", func(_ *ControlPlane, target *promotionTargetStub, _ *genhighbay.ChangeCard) string {
			target.artifacts = map[string]string{"orders": "rebuilt"}
			return target.report.Digest
		}, "find the built binaries in the verification result. Publish them in the release folder named by the promotion settings, in a folder named after the commit, or remove the promotion settings", true, http.StatusUnprocessableEntity},
		{"report cannot be loaded", aliceCtx, "alice-token", func(_ *ControlPlane, target *promotionTargetStub, _ *genhighbay.ChangeCard) string {
			target.loadErr = errors.New("no report under that digest")
			return target.report.Digest
		}, "no report under that digest", false, http.StatusInternalServerError},
		{"current artifacts cannot be measured", aliceCtx, "alice-token", func(_ *ControlPlane, target *promotionTargetStub, _ *genhighbay.ChangeCard) string {
			target.artifactsErr = errors.New("open release directory for commit " + commit + ": no such file or directory: find the built binaries in the verification result. Publish them in the release folder named by the promotion settings, in a folder named after the commit, or remove the promotion settings")
			return target.report.Digest
		}, "find the built binaries in the verification result. Publish them in the release folder named by the promotion settings, in a folder named after the commit, or remove the promotion settings", false, http.StatusUnprocessableEntity},
		{"chosen suite commit differs from report", aliceCtx, "alice-token", func(cp *ControlPlane, target *promotionTargetStub, _ *genhighbay.ChangeCard) string {
			cp.mu.Lock()
			cp.verifier.(storedVerification).cfg.Plan.SuiteCommit = "suite-2"
			cp.mu.Unlock()
			return target.report.Digest
		}, "The verification used tests at suite-1. This project's configured suite is at suite-2. Highbay starts verification when the current build is ready. Approve that run once it passes.", false, http.StatusUnprocessableEntity},
		{"report did not pass", aliceCtx, "alice-token", func(cp *ControlPlane, target *promotionTargetStub, card *genhighbay.ChangeCard) string {
			target.report = failingReport(t, card.RequestRevision, commit, spec)
			seeded[cp] = approveTargetFixture(t, cp, target.report)
			return target.report.Digest
		}, "did not pass", false, http.StatusUnprocessableEntity},
	}
	for _, c := range rejections {
		t.Run(c.name, func(t *testing.T) {
			cp, target, card := setup(t)
			digest := c.change(cp, target, card)
			_, err := approve(c.ctx, cp, card, digest)
			require.ErrorContains(t, err, c.wantErr)
			assert.NotContains(t, err.Error(), "/var/lib/highbay/secret")
			assert.Equal(t, c.isStale, errors.Is(err, verify.ErrStaleReport))

			handler := NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{
				"alice-token": {ID: "alice@example.com"},
				"bob-token":   {ID: "bob@example.com"},
			}))
			body, err := json.Marshal(map[string]any{
				"change_id":        card.ChangeID,
				"request_revision": card.RequestRevision,
				"candidate_commit": commit,
				"report_digest":    digest,
				"target_id":        seeded[cp].TargetID,
				"run_id":           seeded[cp].RunID,
			})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/changes/approve", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+c.token)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(BrowserBuildHeader, ViewsPageScriptSHA256)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			assert.Equal(t, c.wantHTTPStatus, rec.Code)
			assert.NotContains(t, rec.Body.String(), "/var/lib/highbay/secret")

			read := mustGetChange(t, cp, aliceCtx, "chg")
			assert.Nil(t, read.Approval)
		})
	}
}

// TestApproveMergeWithoutVerification exercises the refusal on a control
// plane started without a verifier and confirms that it leaves the card intact.
func TestApproveMergeWithoutVerification(t *testing.T) {
	t.Parallel()
	cp := newControlPlane(t, Options{})
	card := saveCard(t, cp, nil)
	alice := asCaller("alice@example.com", CallerUser)
	payload := &genhighbay.ApproveMergePayload{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
		CandidateCommit: strings.Repeat("a", 40),
		ReportDigest:    strings.Repeat("0", 64),
		TargetID:        genhighbay.BuildTargetID(strings.Repeat("a", 32)), RunID: strings.Repeat("b", 32),
	}
	_, err := cp.ApproveMerge(alice, payload)
	assertServiceError(t, err, "not_implemented")
	require.ErrorContains(t, err, "verification is not configured")

	handler := NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{"alice-token": {ID: "alice@example.com"}}))
	body, err := json.Marshal(map[string]string{
		"change_id":        payload.ChangeID,
		"request_revision": payload.RequestRevision,
		"candidate_commit": payload.CandidateCommit,
		"report_digest":    payload.ReportDigest,
		"target_id":        string(payload.TargetID), "run_id": payload.RunID,
	})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/changes/approve", bytes.NewReader(body))
	workflowAuthorization(req, "alice-token")
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	assert.Equal(t, http.StatusNotImplemented, response.Code)
	assert.Contains(t, response.Body.String(), "verification is not configured")

	read := mustGetChange(t, cp, alice, card.ChangeID)
	assert.Nil(t, read.Approval)
}

// TestApproveMergeChecksTheChosenTestsCommit verifies Proof clause 1 across
// HTTP (POST /changes/approve) and the MCP tool (approve_merge) as the user:
// only a report that ran the chooser's tests commit is approved; a report at
// another commit is refused as unprocessable with the recovery step; a
// written-tests change with no build or whose tests are not accepted is
// refused with no_build or tests_not_accepted; and a run from before the user
// approved another service startup is refused with conflict.
func TestApproveMergeChecksTheChosenTestsCommit(t *testing.T) {
	t.Parallel()
	const (
		commitT = "1111111111111111111111111111111111111111"
		commitU = "2222222222222222222222222222222222222222"
	)
	artifacts := map[string]string{"shop": strings.Repeat("a", 64)}

	cases := []struct {
		name           string
		stored         bool
		startBuild     bool
		tw             *testWriterAssignment
		startupChanged bool
		reportCommit   string
		wantRefusal    string
		wantHTTPStatus int
		wantStep       func(revision string) string
		wantSource     genhighbay.VerificationTestSource
	}{
		{
			name:         "written tests at accepted commit approves",
			startBuild:   true,
			tw:           &testWriterAssignment{State: testsAccepted, Read: true, Findings: []string{}, Commit: commitT, CheckedAt: time.Now()},
			reportCommit: commitT,
			wantSource:   genhighbay.NewVerificationTestSourceWrittenTests(&genhighbay.AgentWrittenTests{Commit: commitT, Notice: writtenTestsNotice}),
		},
		{
			name:           "written tests report at another commit is refused",
			startBuild:     true,
			tw:             &testWriterAssignment{State: testsAccepted, Read: true, Findings: []string{}, Commit: commitT, CheckedAt: time.Now()},
			reportCommit:   commitU,
			wantRefusal:    "unprocessable",
			wantHTTPStatus: http.StatusUnprocessableEntity,
			wantStep: func(revision string) string {
				return "The verification used tests at " + commitU + ". The tests accepted for revision " + revision + " are at " + commitT + ". Highbay starts verification when the current build is ready. Approve that run once it passes."
			},
		},
		{
			name:           "service startup approved after the run is refused",
			startBuild:     true,
			tw:             &testWriterAssignment{State: testsAccepted, Read: true, Findings: []string{}, Commit: commitT, CheckedAt: time.Now()},
			startupChanged: true,
			reportCommit:   commitT,
			wantRefusal:    "conflict",
			wantHTTPStatus: http.StatusConflict,
			wantStep: func(string) string {
				return "The approved service startup changed after this verification run. Run a new check of the current build before approving it."
			},
		},
		{
			name:           "written tests without a build is refused",
			reportCommit:   commitT,
			wantRefusal:    "no_build",
			wantHTTPStatus: http.StatusConflict,
			wantStep: func(string) string {
				return `change "chg" has no build with a test writer, so no tests are accepted: the user starts a build on the views page`
			},
		},
		{
			name:           "written tests assigned is refused",
			startBuild:     true,
			reportCommit:   commitT,
			wantRefusal:    "tests_not_accepted",
			wantHTTPStatus: http.StatusConflict,
			wantStep: func(string) string {
				return "This build's tests aren't accepted yet. The Tester writes the required tests and reports them finished. Highbay starts verification automatically when the build is ready."
			},
		},
		{
			name:           "written tests reported is refused",
			startBuild:     true,
			tw:             &testWriterAssignment{State: testsReported, Findings: []string{}},
			reportCommit:   commitT,
			wantRefusal:    "tests_not_accepted",
			wantHTTPStatus: http.StatusConflict,
			wantStep: func(string) string {
				return "This build's tests aren't accepted yet. Highbay is checking the Tester's report. Highbay starts verification automatically when the build is ready."
			},
		},
		{
			name:           "written tests needs changes is refused",
			startBuild:     true,
			tw:             &testWriterAssignment{State: testsNeedChanges, Findings: []string{"refund_over_limit is missing"}, CheckedAt: time.Now()},
			reportCommit:   commitT,
			wantRefusal:    "tests_not_accepted",
			wantHTTPStatus: http.StatusConflict,
			wantStep: func(string) string {
				return "This build's tests aren't accepted yet. The Tester fixes Highbay's findings and reports again. Highbay starts verification automatically when the build is ready."
			},
		},
		{
			name:       "written tests could not run is refused",
			startBuild: true,
			tw: &testWriterAssignment{
				State: testsCouldNotRun, Findings: []string{}, Reason: "git could not write the tests branch",
				Step: "Free disk space, then report again.", CheckedAt: time.Now(),
			},
			reportCommit:   commitT,
			wantRefusal:    "tests_not_accepted",
			wantHTTPStatus: http.StatusConflict,
			wantStep: func(string) string {
				return "This build's tests aren't accepted yet. Highbay's check could not run (git could not write the tests branch). Build shows who acts next."
			},
		},
		{
			name:         "stored evaluator at configured commit approves",
			stored:       true,
			reportCommit: commitT,
			wantSource:   genhighbay.NewVerificationTestSourceEvaluator(&genhighbay.OperatorEvaluatorTests{}),
		},
		{
			name:           "stored evaluator report at another commit is refused",
			stored:         true,
			reportCommit:   commitU,
			wantRefusal:    "unprocessable",
			wantHTTPStatus: http.StatusUnprocessableEntity,
			wantStep: func(string) string {
				return "The verification used tests at " + commitU + ". This project's configured suite is at " + commitT + ". Highbay starts verification when the current build is ready. Approve that run once it passes."
			},
		},
	}

	for _, tc := range cases {
		for _, transport := range []string{"http", "mcp"} {
			t.Run(tc.name+"/"+transport, func(t *testing.T) {
				t.Parallel()
				target := &promotionTargetStub{artifacts: maps.Clone(artifacts)}
				opts := Options{
					WorkspaceDir:    t.TempDir(),
					RunsDir:         t.TempDir(),
					HighbayVersion:  testHighbayVersion,
					PromotionTarget: target,
				}
				if tc.stored {
					cfg := verificationConfig(t)
					cfg.Plan.SuiteCommit = commitT
					opts.BuildCacheDir = t.TempDir()
					opts.Verification = cfg
				} else {
					opts.BuildCacheDir = t.TempDir()
					opts.WrittenTestRuns = &WrittenTestRuns{
						ReportDir: t.TempDir(),
						Command:   []string{"/bin/sh", "-c", "exit 0", "sh"},
						Timeout:   time.Hour,
					}
				}
				cp := newBuildControlPlane(t, opts)
				card := saveBuildStoryCard(t, cp, "chg", StatusConfirmed, refundStory("Refund over the limit waits"))
				if tc.stored {
					saveStoredBuildFixture(t, cp, card)
				}
				if tc.startBuild {
					saveAssignedBuildFixture(t, cp, card)
				}
				if tc.tw != nil {
					saveTestWriter(t, cp, "chg", *tc.tw)
				}
				// The no-build rejection never reads a candidate; every execution
				// with a build uses authored work on its numbered builder branch.
				candidate := strings.Repeat("f", 40)
				if tc.stored || tc.startBuild {
					candidate = commitBuilderCandidateFixture(t, cp, card)
				}
				spec := reportSpec{
					SuiteID: "shop_acceptance", SuiteCommit: tc.reportCommit,
					Environment: "written-env", Artifacts: maps.Clone(artifacts),
				}
				target.report = passingReport(t, card.RequestRevision, candidate, spec)
				if !tc.stored && tc.startBuild {
					target.report = coveringRefundReport(t, target.report)
				}
				srv := roleServer(t, cp)
				payload := &genhighbay.ApproveMergePayload{
					ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, CandidateCommit: candidate,
					ReportDigest: target.report.Digest, TargetID: genhighbay.BuildTargetID(strings.Repeat("0", 32)),
					RunID: strings.Repeat("1", 32),
				}
				if tc.stored || tc.startBuild {
					payload = approveTargetFixture(t, cp, target.report)
				}
				if tc.startupChanged {
					require.NoError(t, cp.cards.saveServiceStartup(serviceStartupRecord{Approved: &startupApproval{
						startupProposal: startupProposal{TargetID: string(payload.TargetID), Setup: verify.ServiceStartup{
							ID: strings.Repeat("2", 32), SourceCommit: candidate,
							SourceBlobs: map[string]string{"shop.env": strings.Repeat("2", 40)},
							Commands:    map[string]string{"shop": "cmd/shop"},
							Launch: suite.LaunchSetup{Services: map[string]suite.ServiceLaunch{"shop": {
								Listeners: []suite.ListenerKind{suite.HTTPListener},
								Readiness: suite.LaunchReadiness{Listener: suite.HTTPListener, Probe: suite.ProbeTCP},
								Sources:   []suite.StartupCitation{{File: "shop.env", Section: "development"}},
							}}},
						}},
						ApprovedAt: time.Now().UTC(),
					}}))
				}
				args, err := genhighbay.EncodeApproveMergePayload(payload)
				require.NoError(t, err)
				reqBody := string(args)

				if tc.wantRefusal != "" {
					wantMsg := tc.wantStep(card.RequestRevision)
					if transport == "http" {
						status, raw := httpCall(t, srv.URL, "user", http.MethodPost, "/changes/approve", reqBody)
						assert.Equal(t, tc.wantHTTPStatus, status, raw)
						var refused struct {
							Name    string `json:"name"`
							Message string `json:"message"`
						}
						require.NoError(t, json.Unmarshal([]byte(raw), &refused), raw)
						assert.Equal(t, tc.wantRefusal, refused.Name)
						assert.Equal(t, wantMsg, refused.Message)
					} else {
						failure, _ := mcpToolCall(t, srv.URL, "user", "approve_merge", reqBody)
						assert.Contains(t, failure, wantMsg)
					}
					saved, ok, err := cp.cards.load("chg")
					require.NoError(t, err)
					require.True(t, ok)
					assert.Nil(t, saved.card.Approval)
					return
				}

				if transport == "http" {
					status, raw := httpCall(t, srv.URL, "user", http.MethodPost, "/changes/approve", reqBody)
					require.Equal(t, http.StatusOK, status, raw)
					decoded, err := genhighbay.DecodeChangeCard([]byte(raw))
					require.NoError(t, err)
					assert.Equal(t, &genhighbay.PromotionApproval{
						ApprovedBy: "alice@example.com", ReportDigest: target.report.Digest,
						CandidateCommit: candidate, SuiteID: "shop_acceptance",
						TargetID: payload.TargetID, RunID: payload.RunID,
						Agreements:  []*genhighbay.AgreedChangeSummary{{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Summary: card.Summary}},
						SuiteCommit: commitT, Environment: "written-env",
						Artifacts: maps.Clone(artifacts), ScenarioCount: 2,
						TestSource: tc.wantSource,
					}, decoded.Approval)
				} else {
					failure, structured := mcpToolCall(t, srv.URL, "user", "approve_merge", reqBody)
					require.Empty(t, failure)
					decoded, err := genhighbay.DecodeChangeCard(structured)
					require.NoError(t, err)
					assert.Equal(t, &genhighbay.PromotionApproval{
						ApprovedBy: "alice@example.com", ReportDigest: target.report.Digest,
						CandidateCommit: candidate, SuiteID: "shop_acceptance",
						TargetID: payload.TargetID, RunID: payload.RunID,
						Agreements:  []*genhighbay.AgreedChangeSummary{{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Summary: card.Summary}},
						SuiteCommit: commitT, Environment: "written-env",
						Artifacts: maps.Clone(artifacts), ScenarioCount: 2,
						TestSource: tc.wantSource,
					}, decoded.Approval)
				}
			})
		}
	}
}

// TestStudioApprovalNamesAutomaticVerificationForStaleSuite checks that an
// owner refused for outdated tests gets the Studio recovery step.
func TestStudioApprovalNamesAutomaticVerificationForStaleSuite(t *testing.T) {
	t.Parallel()
	const earlier, selected = "earlier-suite", "selected-suite"
	build := buildFile{
		TestWriter: testWriterAssignment{State: testsAccepted, Commit: selected},
	}
	for _, tc := range []struct {
		name     string
		verifier verifier
		source   verify.TestsSource
	}{
		{"accepted tests", writtenTestVerification{}, verify.TestsWritten},
		{"configured tests", storedVerification{cfg: &VerificationConfig{
			Plan: verify.Plan{SuiteCommit: selected},
		}}, verify.TestsEvaluator},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cp := &ControlPlane{verifier: tc.verifier}
			err := cp.checkApprovalTestBinding(build, publishedBuildTarget{}, true, verify.Plan{
				Tests: tc.source, SuiteCommit: earlier, RequestRevision: "agreed-revision",
			})
			require.ErrorContains(t, err, "Highbay starts verification when the current build is ready. Approve that run once it passes.")
			assert.Equal(t, "unprocessable", goaErrorName(err))
			assert.ErrorContains(t, err, earlier)
			assert.ErrorContains(t, err, selected)
		})
	}
}

// TestSavedApprovalStaysValidOnlyWhileChosenTestsMatch verifies Proof clause 3:
// an approval recorded for written tests at T is returned while T is accepted,
// hidden when the test writer reports again, hidden when Highbay accepts U != T,
// returned again when Highbay accepts T again in the same build, and hidden in
// a replacement build.
func TestSavedApprovalStaysValidOnlyWhileChosenTestsMatch(t *testing.T) {
	prevProvider := otel.GetTracerProvider()
	recorder := &recordingTracerProvider{}
	otel.SetTracerProvider(recorder)
	t.Cleanup(func() { otel.SetTracerProvider(prevProvider) })

	const (
		commitT = "1111111111111111111111111111111111111111"
		commitU = "2222222222222222222222222222222222222222"
	)
	artifacts := map[string]string{"shop": strings.Repeat("a", 64)}
	target := &promotionTargetStub{artifacts: maps.Clone(artifacts)}
	cp := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir(),
		WorkspaceDir:    t.TempDir(),
		RunsDir:         t.TempDir(),
		HighbayVersion:  testHighbayVersion,
		WrittenTestRuns: &WrittenTestRuns{ReportDir: t.TempDir(), Command: []string{"/bin/sh", "-c", "exit 0", "sh"}, Timeout: time.Hour},
		PromotionTarget: target,
	})
	card := saveBuildStoryCard(t, cp, "chg", StatusConfirmed, refundStory("Refund over the limit waits"))
	user := asCaller("alice@example.com", CallerUser)
	saveAssignedBuildFixture(t, cp, card)
	acceptTests(t, cp, "chg", commitT)
	candidate := commitBuilderCandidateFixture(t, cp, card)

	spec := reportSpec{SuiteID: "shop_acceptance", SuiteCommit: commitT, Environment: "sim", Artifacts: maps.Clone(artifacts)}
	target.report = coveringRefundReport(t, passingReport(t, card.RequestRevision, candidate, spec))
	approved, err := cp.ApproveMerge(user, approveTargetFixture(t, cp, target.report))
	require.NoError(t, err)
	require.NotNil(t, approved.Approval)
	assert.Equal(t, genhighbay.NewVerificationTestSourceWrittenTests(&genhighbay.AgentWrittenTests{Commit: commitT, Notice: writtenTestsNotice}), approved.Approval.TestSource)

	// 1. Report again -> hidden.
	recorder.reset()
	saveTestWriter(t, cp, "chg", testWriterAssignment{State: testsReported, Read: true, Findings: []string{}})
	read := mustGetChange(t, cp, user, "chg")
	assert.Nil(t, read.Approval, "reporting again hides the approval until judged")
	assert.Nil(t, read.UnverifiedApproval)
	spans := recorder.matching("controlplane.check_approval")
	require.Len(t, spans, 1)
	require.Len(t, spans[0].events, 1)
	assert.Equal(t, "approval.hidden_tests_changed", spans[0].events[0].name)
	assert.Contains(t, spans[0].events[0].attrs, attribute.String("highbay.change_id", "chg"))
	assert.Contains(t, spans[0].events[0].attrs, attribute.String("highbay.suite_commit", commitT))

	// 2. Accept U -> hidden.
	acceptTests(t, cp, "chg", commitU)
	read = mustGetChange(t, cp, user, "chg")
	assert.Nil(t, read.Approval, "accepting another commit hides the approval")
	assert.Nil(t, read.UnverifiedApproval)

	// Accepting the original tests for the same assembled candidate reveals
	// its approval again. A replacement Build needs its own run and approval.
	acceptTests(t, cp, "chg", commitT)
	read = mustGetChange(t, cp, user, "chg")
	assert.Equal(t, approved.Approval, read.Approval)

	saveAssignedBuildFixture(t, cp, card)
	acceptTests(t, cp, "chg", commitT)
	read = mustGetChange(t, cp, user, "chg")
	assert.Nil(t, read.Approval)
}

// TestApproveMergeRejectsAcceptanceChangedDuringReportLoad verifies Proof
// clause 6: when a new tests commit is accepted while LoadReport is in flight,
// ApproveMerge refuses with conflict ("the accepted tests changed while
// approving: approve again") and saves nothing.
func TestApproveMergeRejectsAcceptanceChangedDuringReportLoad(t *testing.T) {
	t.Parallel()
	const (
		commitT = "1111111111111111111111111111111111111111"
		commitU = "2222222222222222222222222222222222222222"
	)
	artifacts := map[string]string{"shop": strings.Repeat("a", 64)}
	target := &promotionTargetStub{
		artifacts: maps.Clone(artifacts),
		loading:   make(chan struct{}),
		release:   make(chan struct{}),
	}
	cp := newBuildControlPlane(t, Options{BuildCacheDir: t.TempDir(),
		WorkspaceDir:    t.TempDir(),
		RunsDir:         t.TempDir(),
		HighbayVersion:  testHighbayVersion,
		WrittenTestRuns: &WrittenTestRuns{ReportDir: t.TempDir(), Command: []string{"/bin/sh", "-c", "exit 0", "sh"}, Timeout: time.Hour},
		PromotionTarget: target,
	})
	card := saveBuildStoryCard(t, cp, "chg", StatusConfirmed, refundStory("Refund over the limit waits"))
	user := asCaller("alice@example.com", CallerUser)
	saveAssignedBuildFixture(t, cp, card)
	acceptTests(t, cp, "chg", commitT)
	candidate := commitBuilderCandidateFixture(t, cp, card)
	target.report = coveringRefundReport(t, passingReport(t, card.RequestRevision, candidate, reportSpec{
		SuiteID: "shop_acceptance", SuiteCommit: commitT, Environment: "sim", Artifacts: maps.Clone(artifacts),
	}))

	payload := approveTargetFixture(t, cp, target.report)
	errc := make(chan error, 1)
	go func() {
		_, err := cp.ApproveMerge(user, payload)
		errc <- err
	}()
	select {
	case <-target.loading:
	case err := <-errc:
		t.Fatalf("approval returned before loading the report: %v", err)
	}
	acceptTests(t, cp, "chg", commitU)
	close(target.release)

	err := <-errc
	assertRefusalSays(t, err, "conflict", "the accepted tests changed while approving: approve again")
	saved, ok, err := cp.cards.load("chg")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Nil(t, saved.card.Approval, "nothing is saved when the accepted tests changed during approval")
}

// TestCurrentCardAllFiveApprovalStatesAndSpanRecording verifies all 5 approval
// states (`no record`, `current`, `changed inputs`, `unavailable target`, and
// `absent target`) across direct Go (`GetChange` and unchanged `ConfirmIntent`),
// HTTP (`GET /changes/{change_id}` and `POST /changes/confirm`), and MCP
// (`get_change` and `confirm_intent`), and verifies that `unavailable target`
// records the raw error on the `controlplane.check_approval` OpenTelemetry span
// while returning a path-free `UnverifiedApproval.Reason`.
func TestCurrentCardAllFiveApprovalStatesAndSpanRecording(t *testing.T) {
	prevProvider := otel.GetTracerProvider()
	recorder := &recordingTracerProvider{}
	otel.SetTracerProvider(recorder)
	t.Cleanup(func() { otel.SetTracerProvider(prevProvider) })

	aliceCtx := WithPrincipal(context.Background(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	const secretHostPath = "/var/lib/highbay/secret-releases/0123456789abcdef0123456789abcdef01234567/orders"

	analysis := &genhighbay.CP1Analysis{
		Summary:     "Refunds up to $50 are instant.",
		Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
		Examples: []*genhighbay.CP1AnalysisExample{{
			Scenario: "Refund at the limit", InputSummary: "Order total $50.00",
			ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
		}},
		PreservedBehaviors: []string{},
	}
	spec := reportSpec{
		SuiteID: "orders_acceptance", SuiteCommit: "suite-1", Environment: "sim",
		Artifacts: map[string]string{"orders": "d1"},
	}

	cardsDir := t.TempDir()
	cfg := verificationConfig(t)
	cfg.Plan.SuiteCommit = spec.SuiteCommit
	target := &promotionTargetStub{artifacts: maps.Clone(spec.Artifacts)}
	cp := newControlPlane(t, buildFixtureOptions(t, Options{BuildCacheDir: t.TempDir(),
		CardsDir:        cardsDir,
		Verification:    cfg,
		PromotionTarget: target,
	}))
	srv := httptest.NewServer(NewHTTPHandler(cp, workflowAuthenticator(map[string]Principal{"alice-token": {ID: "alice@example.com"}})))
	t.Cleanup(srv.Close)
	adapter := genmcpadapter.NewMCPAdapter(genhighbay.NewEndpoints(cp), nil)

	decodeWireCard := func(t *testing.T, name string, raw []byte) *genhighbay.ChangeCard {
		t.Helper()
		var card *genhighbay.ChangeCard
		switch name {
		case "get_change":
			detail, err := genhighbay.DecodeChangeDetail(raw)
			require.NoError(t, err)
			card = detail.Card
		case "confirm_intent":
			confirmed, err := genhighbay.DecodeChangeCard(raw)
			require.NoError(t, err)
			card = confirmed
		default:
			t.Fatalf("unexpected card operation %q", name)
		}
		return &genhighbay.ChangeCard{
			ChangeID:           card.ChangeID,
			RequestRevision:    card.RequestRevision,
			Approval:           card.Approval,
			UnverifiedApproval: card.UnverifiedApproval,
		}
	}
	wireExamples := func(card *genhighbay.ChangeCard) []map[string]any {
		out := make([]map[string]any, 0, len(card.Examples))
		for _, ex := range card.Examples {
			out = append(out, map[string]any{
				"id":                ex.ID,
				"scenario":          ex.Scenario,
				"input_summary":     ex.InputSummary,
				"expected_outcome":  ex.ExpectedOutcome,
				"verification_kind": ex.VerificationKind,
			})
		}
		return out
	}
	httpGetChange := func(t *testing.T, url string) *genhighbay.ChangeCard {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url+"/changes/chg", nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer alice-token")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		var buf bytes.Buffer
		_, err = buf.ReadFrom(resp.Body)
		require.NoError(t, err)
		return decodeWireCard(t, "get_change", buf.Bytes())
	}
	httpConfirmNoop := func(t *testing.T, url string, card *genhighbay.ChangeCard) *genhighbay.ChangeCard {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"change_id":             "chg",
			"request_revision":      card.RequestRevision,
			"reviewed_predecessors": []any{}, "reviewed_choices": []any{}, "reviewed_removals": []any{},
			"answers":  map[string]string{},
			"examples": wireExamples(card),
		})
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url+"/changes/confirm", bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer alice-token")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(BrowserBuildHeader, ViewsPageScriptSHA256)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		var buf bytes.Buffer
		_, err = buf.ReadFrom(resp.Body)
		require.NoError(t, err)
		return decodeWireCard(t, "confirm_intent", buf.Bytes())
	}
	mcpCallCard := func(t *testing.T, a *genmcpadapter.MCPAdapter, name string, args map[string]any) *genhighbay.ChangeCard {
		t.Helper()
		rawArgs, err := json.Marshal(args)
		require.NoError(t, err)
		res, err := a.ToolsCall(aliceCtx, &genmcpadapter.ToolsCallPayload{Name: name, Arguments: rawArgs})
		require.NoError(t, err)
		complete, ok := res.Outcome.AsComplete()
		require.True(t, ok)
		require.False(t, complete.IsError != nil && *complete.IsError)
		require.NotEmpty(t, complete.StructuredContent)
		return decodeWireCard(t, name, complete.StructuredContent)
	}

	// State 1: no approval record.
	card := saveProposedCardFixture(t, cp, "alice@example.com", "chg", "Refunds up to $50 are instant.", analysis)
	card = attachBuildSnapshot(t, cp, card.ChangeID)
	card = mustConfirmNoop(t, cp, aliceCtx, card)
	saveStoredBuildFixture(t, cp, card)
	for _, got := range []*genhighbay.ChangeCard{
		mustGetChange(t, cp, aliceCtx, "chg"),
		mustConfirmNoop(t, cp, aliceCtx, card),
		httpGetChange(t, srv.URL),
		httpConfirmNoop(t, srv.URL, card),
		mcpCallCard(t, adapter, "get_change", map[string]any{"change_id": "chg"}),
		mcpCallCard(t, adapter, "confirm_intent", map[string]any{"change_id": "chg", "request_revision": card.RequestRevision, "reviewed_predecessors": []any{}, "reviewed_choices": []any{}, "reviewed_removals": []any{}, "answers": map[string]string{}, "examples": wireExamples(card)}),
	} {
		assert.Nil(t, got.Approval)
		assert.Nil(t, got.UnverifiedApproval)
	}

	// State 2: current approval.
	commit := commitBuilderCandidateFixture(t, cp, card)
	target.report = passingReport(t, card.RequestRevision, commit, spec)
	approved, err := cp.ApproveMerge(aliceCtx, approveTargetFixture(t, cp, target.report))
	require.NoError(t, err)
	require.NotNil(t, approved.Approval)
	for _, got := range []*genhighbay.ChangeCard{
		mustGetChange(t, cp, aliceCtx, "chg"),
		mustConfirmNoop(t, cp, aliceCtx, card),
		httpGetChange(t, srv.URL),
		httpConfirmNoop(t, srv.URL, card),
		mcpCallCard(t, adapter, "get_change", map[string]any{"change_id": "chg"}),
		mcpCallCard(t, adapter, "confirm_intent", map[string]any{"change_id": "chg", "request_revision": card.RequestRevision, "reviewed_predecessors": []any{}, "reviewed_choices": []any{}, "reviewed_removals": []any{}, "answers": map[string]string{}, "examples": wireExamples(card)}),
	} {
		assert.Equal(t, approved.Approval, got.Approval)
		assert.Nil(t, got.UnverifiedApproval)
	}

	// State 3: changed inputs.
	target.artifacts = map[string]string{"orders": "d2"}
	for _, got := range []*genhighbay.ChangeCard{
		mustGetChange(t, cp, aliceCtx, "chg"),
		mustConfirmNoop(t, cp, aliceCtx, card),
		httpGetChange(t, srv.URL),
		httpConfirmNoop(t, srv.URL, card),
		mcpCallCard(t, adapter, "get_change", map[string]any{"change_id": "chg"}),
		mcpCallCard(t, adapter, "confirm_intent", map[string]any{"change_id": "chg", "request_revision": card.RequestRevision, "reviewed_predecessors": []any{}, "reviewed_choices": []any{}, "reviewed_removals": []any{}, "answers": map[string]string{}, "examples": wireExamples(card)}),
	} {
		assert.Nil(t, got.Approval)
		assert.Nil(t, got.UnverifiedApproval)
	}

	// State 4: unavailable target (CurrentArtifacts fails with a host path error).
	recorder.reset()
	target.artifacts = maps.Clone(spec.Artifacts)
	target.artifactsErr = errors.New("open " + secretHostPath + ": no such file or directory")
	for _, got := range []*genhighbay.ChangeCard{
		mustGetChange(t, cp, aliceCtx, "chg"),
		mustConfirmNoop(t, cp, aliceCtx, card),
		httpGetChange(t, srv.URL),
		httpConfirmNoop(t, srv.URL, card),
		mcpCallCard(t, adapter, "get_change", map[string]any{"change_id": "chg"}),
		mcpCallCard(t, adapter, "confirm_intent", map[string]any{"change_id": "chg", "request_revision": card.RequestRevision, "reviewed_predecessors": []any{}, "reviewed_choices": []any{}, "reviewed_removals": []any{}, "answers": map[string]string{}, "examples": wireExamples(card)}),
	} {
		assert.Nil(t, got.Approval)
		require.NotNil(t, got.UnverifiedApproval)
		assert.Equal(t, approved.Approval, got.UnverifiedApproval.Approval)
		assert.Contains(t, got.UnverifiedApproval.Reason, "because the release binaries could not be read")
		assert.Contains(t, got.UnverifiedApproval.Reason, "in a folder named after the commit")
		assert.Contains(t, got.UnverifiedApproval.Reason, "read the approval again")
		assert.Contains(t, got.UnverifiedApproval.Reason, "Check again in Evidence & runs")
		assert.NotContains(t, got.UnverifiedApproval.Reason, "get_change")
		assert.NotContains(t, got.UnverifiedApproval.Reason, "approve_merge")
		assert.NotContains(t, got.UnverifiedApproval.Reason, "/")
		assert.NotContains(t, got.UnverifiedApproval.Reason, secretHostPath, "transport response must not leak host filesystem paths")
		assert.NotContains(t, got.UnverifiedApproval.Reason, "/var/lib/highbay")
	}
	spans := recorder.matching("controlplane.check_approval")
	require.Len(t, spans, 6, "each of the 6 reads must emit a controlplane.check_approval span")
	for _, sp := range spans {
		assert.True(t, sp.ended)
		assert.Equal(t, codes.Error, sp.statusCode)
		assert.Contains(t, sp.statusDesc, secretHostPath)
		require.Len(t, sp.errors, 1)
		assert.Contains(t, sp.errors[0].Error(), secretHostPath)
		assert.Contains(t, sp.attrs, attribute.String("highbay.change_id", "chg"))
		assert.Contains(t, sp.attrs, attribute.String("highbay.candidate_commit", commit))
	}

	// State 5: absent target (server restarted after `highbay promotion remove`):
	// without promotion settings, the saved approval remains valid while the
	// chosen tests' commit still matches.
	require.NoError(t, cp.Close())
	cpNoTarget := newControlPlane(t, Options{BuildCacheDir: t.TempDir(),
		CardsDir:     cardsDir,
		Verification: cfg,
	})
	srvNoTarget := httptest.NewServer(NewHTTPHandler(cpNoTarget, workflowAuthenticator(map[string]Principal{"alice-token": {ID: "alice@example.com"}})))
	t.Cleanup(srvNoTarget.Close)
	adapterNoTarget := genmcpadapter.NewMCPAdapter(genhighbay.NewEndpoints(cpNoTarget), nil)
	for _, got := range []*genhighbay.ChangeCard{
		mustGetChange(t, cpNoTarget, aliceCtx, "chg"),
		mustConfirmNoop(t, cpNoTarget, aliceCtx, card),
		httpGetChange(t, srvNoTarget.URL),
		httpConfirmNoop(t, srvNoTarget.URL, card),
		mcpCallCard(t, adapterNoTarget, "get_change", map[string]any{"change_id": "chg"}),
		mcpCallCard(t, adapterNoTarget, "confirm_intent", map[string]any{"change_id": "chg", "request_revision": card.RequestRevision, "reviewed_predecessors": []any{}, "reviewed_choices": []any{}, "reviewed_removals": []any{}, "answers": map[string]string{}, "examples": wireExamples(card)}),
	} {
		assert.Equal(t, approved.Approval, got.Approval)
		assert.Nil(t, got.UnverifiedApproval)
	}
}

// LoadReport returns s.report, or s.loadErr when set, after the optional
// loading/release handshake.
func (s *promotionTargetStub) LoadReport(context.Context, string) (verify.Report, error) {
	if s.loading != nil {
		close(s.loading)
		<-s.release
	}
	if s.loadErr != nil {
		return verify.Report{}, s.loadErr
	}
	return s.report, nil
}

// CurrentArtifacts returns s.artifacts, or s.artifactsErr when set. When
// artifactsReading is set, the first call closes it and waits on
// artifactsRelease. The snapshot is taken when the call starts, so a test that
// changes s.artifacts while the call is held models a target that changed
// after it was measured.
func (s *promotionTargetStub) CurrentArtifacts(context.Context, string) (map[string]string, error) {
	artifacts, err := s.artifacts, s.artifactsErr
	if s.artifactsReading != nil {
		reading, release := s.artifactsReading, s.artifactsRelease
		s.artifactsReading, s.artifactsRelease = nil, nil
		close(reading)
		<-release
	}
	if err != nil {
		return nil, err
	}
	return artifacts, nil
}

// Tracer returns a trace.Tracer that records started spans into p.
func (p *recordingTracerProvider) Tracer(name string, _ ...trace.TracerOption) trace.Tracer {
	return &recordingTracer{provider: p, name: name}
}

func (p *recordingTracerProvider) reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.spans = nil
}

func (p *recordingTracerProvider) matching(name string) []*recordedSpan {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []*recordedSpan
	for _, s := range p.spans {
		if s.name == name {
			out = append(out, s)
		}
	}
	return out
}

type recordingTracer struct {
	embedded.Tracer
	provider *recordingTracerProvider
	name     string
}

func (t *recordingTracer) Start(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	cfg := trace.NewSpanStartConfig(opts...)
	_, noopSpan := noop.NewTracerProvider().Tracer(t.name).Start(ctx, name, opts...)
	sp := &recordedSpan{
		Span:  noopSpan,
		name:  name,
		attrs: append([]attribute.KeyValue(nil), cfg.Attributes()...),
	}
	t.provider.mu.Lock()
	t.provider.spans = append(t.provider.spans, sp)
	t.provider.mu.Unlock()
	return trace.ContextWithSpan(ctx, sp), sp
}

func (s *recordedSpan) AddEvent(name string, opts ...trace.EventOption) {
	cfg := trace.NewEventConfig(opts...)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, recordedEvent{
		name:  name,
		attrs: append([]attribute.KeyValue(nil), cfg.Attributes()...),
	})
}

func (s *recordedSpan) RecordError(err error, _ ...trace.EventOption) {
	if err == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.errors = append(s.errors, err)
}

func (s *recordedSpan) SetStatus(code codes.Code, desc string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statusCode = code
	s.statusDesc = desc
}

func (s *recordedSpan) End(_ ...trace.SpanEndOption) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended = true
}

// snapshotCheckedCandidate closes a seed fixture before recording its Git
// objects and cards. The linked Builder copy is only needed to make the commit.
func snapshotCheckedCandidate(t *testing.T, cp *ControlPlane) checkedCandidateTree {
	t.Helper()
	workspace, cards := cp.currentWorkspaceDir(), cp.cards.dir
	build := mustOpenBuildFile(t, cp)
	require.NoError(t, cp.Close())
	require.NoError(t, os.RemoveAll(filepath.Join(workspace, testwriter.BuilderRole.Folder)))
	runGitForTest(t, workspace, "worktree", "prune")

	repoTree, err := snapshotFixtureTree(workspace)
	require.NoError(t, err)
	cardTree, err := snapshotFixtureTree(cards)
	require.NoError(t, err)
	// Restore the open build after startup so reconciliation cannot act on
	// the seed's record. Each new card store creates its own lock.
	cardTree = slices.DeleteFunc(cardTree, func(entry cachedFixtureTreeEntry) bool {
		return entry.rel == openBuildRecordFile || entry.rel == "lock"
	})
	return checkedCandidateTree{repo: repoTree, cards: cardTree, build: build}
}

// open restores a checked candidate in a new project and card store, with
// the caller's own verification directories and promotion target.
func (seed checkedCandidateTree) open(t *testing.T, opts Options) *ControlPlane {
	t.Helper()
	opts.WorkspaceDir = realTempDir(t)
	opts.CardsDir = filepath.Join(realTempDir(t), "cards")
	require.NoError(t, materializeFixtureTree(opts.WorkspaceDir, seed.repo))
	require.NoError(t, materializeFixtureTree(opts.CardsDir, seed.cards))
	cp := newControlPlane(t, opts)
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &seed.build})
	return cp
}

func mustGetChange(t *testing.T, cp *ControlPlane, ctx context.Context, changeID string) *genhighbay.ChangeCard {
	t.Helper()
	got, err := cp.GetChange(ctx, &genhighbay.GetChangePayload{ChangeID: changeID})
	require.NoError(t, err)
	return got.Card
}

func mustConfirmNoop(t *testing.T, cp *ControlPlane, ctx context.Context, card *genhighbay.ChangeCard) *genhighbay.ChangeCard {
	t.Helper()
	got, err := cp.ConfirmIntent(ctx, &genhighbay.ConfirmIntentPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
		Answers:         map[string]string{},
		Examples:        card.Examples,
	})
	require.NoError(t, err)
	return got
}

// writeReportFile marshals report and writes it under reportDir/<digest>.json.
func writeReportFile(t *testing.T, reportDir string, report verify.Report) {
	t.Helper()
	require.NoError(t, os.MkdirAll(reportDir, 0o700))
	raw, err := json.Marshal(report)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(reportDir, report.Digest+".json"), raw, 0o600))
}

// passingReport assembles a report in which both declared scenarios passed
// against the binaries in spec.
func passingReport(t *testing.T, revision, commit string, spec reportSpec) verify.Report {
	t.Helper()
	return assembleReport(t, revision, commit, spec, true)
}

// failingReport assembles a report in which the second scenario failed.
func failingReport(t *testing.T, revision, commit string, spec reportSpec) verify.Report {
	t.Helper()
	return assembleReport(t, revision, commit, spec, false)
}

// assembleReport builds a verify.Report for a two-scenario suite (one
// holdout) whose second scenario has outcome secondPassed.
func assembleReport(t *testing.T, revision, commit string, spec reportSpec, secondPassed bool) verify.Report {
	t.Helper()
	binding := verify.Binding{
		CandidateCommit: commit, RequestRevision: revision, SuiteID: spec.SuiteID,
		SuiteCommit: spec.SuiteCommit, Artifacts: spec.Artifacts, Environment: spec.Environment,
	}
	public := spec.PublicScenario
	if public == "" {
		public = "a"
	}
	suite := verify.Suite{ID: spec.SuiteID, Environment: spec.Environment, Scenarios: []verify.Scenario{{ID: public}, {ID: "h", Holdout: true}}}
	var artifacts []eval.Artifact
	for name, digest := range spec.Artifacts {
		artifacts = append(artifacts, eval.Artifact{Name: "candidate:" + name, URI: "sha256:" + digest})
	}
	ran := func(id string, passed bool) eval.ScenarioReport {
		return eval.ScenarioReport{ID: id, StartedAt: time.Now(), Passed: passed,
			Result: &eval.Result{Checks: []eval.Check{{Name: "check", Passed: passed}}, Artifacts: artifacts}}
	}
	r, err := verify.Assemble(binding, suite, eval.Report{SuiteID: spec.SuiteID, Scenarios: []eval.ScenarioReport{
		ran(public, true), ran("h", secondPassed),
	}}, 0)
	require.NoError(t, err)
	return r
}
