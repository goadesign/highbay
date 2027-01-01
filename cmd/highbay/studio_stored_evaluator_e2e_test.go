//go:build e2e

// This journey exercises the operator's stored evaluator against an assembled Studio candidate.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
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
	"github.com/goadesign/highbay/internal/verifyrun"
)

// TestStudioStoredEvaluatorJourney checks live startup, verification and
// promotion against an operator's pinned evaluator while a Studio Builder
// produces a separate assembled candidate.
func TestStudioStoredEvaluatorJourney(t *testing.T) {
	isolateLocalWork(t)
	gatewayAddr := startModelGateway(t, &scriptedModelProvider{})
	dir := filepath.Join(t.TempDir(), "shop")
	commit := initStudioStarter(t, dir, true)
	writeStarterVerification(t, dir, dir, "example.com/shop", commit)
	promotion := writeStarterPromotion(t, dir, "shop")
	opts, err := serveOptions(os.Environ(), dir)
	require.NoError(t, err)
	opts.BuildCacheDir = testmodule.CompilerCache(t)
	opts.Team = fixtureWorkflowTeam("operator@example.com")
	cp, err := newControlPlaneFixture(opts)
	require.NoError(t, err)
	t.Cleanup(func() { closeRetaining(cp, dir, opts.CardsDir, opts.RunsDir) })
	operator := controlplane.WithPrincipal(t.Context(), controlplane.Principal{
		ID: "operator@example.com", CallerID: "user", Kind: controlplane.CallerUser,
	})
	_, err = cp.ConfigureModel(operator, &genhighbay.ConfigureModelPayload{GatewayAddr: &gatewayAddr})
	require.NoError(t, err)
	auth := workflowAuthenticator(map[string]controlplane.Principal{
		"test-token": {ID: "operator@example.com"},
	})
	srv := httptest.NewServer(controlplane.NewHTTPHandler(cp, auth))
	t.Cleanup(srv.Close)
	serverURL, err := url.Parse(srv.URL)
	require.NoError(t, err)
	doer := &bearerDoer{client: srv.Client(), token: "test-token"}
	wire := genmcpclient.NewClient(serverURL.Scheme, serverURL.Host, doer, goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	client := &genmcphighbay.Client{ToolsCallEndpoint: wire.ToolsCall()}
	userTransport := genhttpclient.NewClient(serverURL.Scheme, serverURL.Host, doer,
		goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	user := &genhighbay.Client{
		AddToBuildEndpoint:              userTransport.AddToBuild(),
		GetBuildEndpoint:                userTransport.GetBuild(),
		GetStudioSnapshotEndpoint:       userTransport.GetStudioSnapshot(),
		GetWorkspaceEndpoint:            userTransport.GetWorkspace(),
		ListTargetVerificationsEndpoint: userTransport.ListTargetVerifications(),
		WaitForChangesEndpoint:          userTransport.WaitForChanges(),
	}
	assertTrustedSuiteJourney(t, client, user, dir, opts.CardsDir, opts.RunsDir, commit, promotion)
}

// assertTrustedSuiteJourney drives the real MCP and HTTP consumers of the
// operator's verification and promotion settings.
func assertTrustedSuiteJourney(t *testing.T, client *genmcphighbay.Client, user *genhighbay.Client,
	projectDir, cardsDir, runsDir, suiteCommit string, promotion promotionFile,
) {
	t.Helper()
	setupCtx, cancelSetup := context.WithTimeout(t.Context(), journeyOwnerWait)
	defer cancelSetup()
	draft, err := genhighbay.DecodeDraftUpdateResult(trustedSuiteCall(t, setupCtx, client, "update_draft", []byte(`{}`)))
	require.NoError(t, err)
	require.Empty(t, draft.ToCorrect)
	specPath := filepath.Join(draft.DraftFolder, "docs", "design", "shop.md")
	writeJourneyFile(t, specPath, readJourneyFile(t, specPath)+"\nThe helper quotes a catalog price even when the item is out of stock.\n")
	replaceOnce(t, filepath.Join(draft.DraftFolder, journeyStoryPath),
		"The helper answers $1.25 from the catalog.", "The helper answers $1.25 from the catalog even if cookies are out of stock.")
	phaseStart := time.Now()
	refresh := trustedSuiteRefresh(t, setupCtx, client)
	t.Logf("refresh: %s", time.Since(phaseStart))
	changeID := beginJourneyChange(t, setupCtx, client, "Keep answering price questions.")
	args, err := genhighbay.EncodeProposeChangePayload(&genhighbay.ProposeChangePayload{
		ChangeID: changeID, StoryRefreshOpID: refresh.OpID,
		Analysis: &genhighbay.CP1Analysis{
			Summary:     "The helper quotes catalog prices even when an item is out of stock.",
			Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
			Examples: []*genhighbay.CP1AnalysisExample{{
				Scenario: "Price question", InputSummary: "Ask for an item's price.",
				ExpectedOutcome: "Return its price.", VerificationKind: "deterministic",
			}},
			PreservedBehaviors: []string{"The price API remains available."},
		},
	})
	require.NoError(t, err)
	proposed, err := testchange.OpenedDesignCard(genhighbay.DecodeSavedDesign(trustedSuiteCall(t, setupCtx, client, "propose_change", args)))
	require.NoError(t, err)
	require.Equal(t, controlplane.StatusNeedsConfirmation, proposed.Status)
	require.Empty(t, proposed.Ambiguities)
	require.Len(t, proposed.Examples, 1)
	assert.Equal(t, "check_01", proposed.Examples[0].ID, "Highbay assigns the example ID")
	agreement := studioWaiverAgreement(t, setupCtx, user.GetStudioSnapshot, proposed)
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
	card, err := genhighbay.DecodeChangeCard(trustedSuiteCall(t, setupCtx, client, "confirm_intent", args))
	require.NoError(t, err)
	require.Equal(t, controlplane.StatusConfirmed, card.Status)
	phaseStart = time.Now()
	startedBuild, err := user.AddToBuild(setupCtx, firstBuildAgreement(changeID, card.RequestRevision))
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, startedBuild.Target.Agreements[0].RequestRevision)
	require.Eventually(t, func() bool {
		read, getErr := user.GetBuild(setupCtx, &genhighbay.GetBuildPayload{ChangeID: changeID})
		if getErr != nil {
			return false
		}
		s, ok := read.Build.AsStarted()
		return ok && s.TargetProgress != nil && s.TargetProgress.Setup.Progress.Kind() == genhighbay.BuildSetupStateKindReady
	}, journeyOwnerWait, 50*time.Millisecond)
	t.Logf("start build: %s", time.Since(phaseStart))
	assignment := decodeJourneyBuilderMaterial(t,
		trustedSuiteCall(t, setupCtx, client, "get_builder_assignment", []byte(`{}`)))
	require.True(t, assignment.Read)
	require.NotEqual(t, projectDir, assignment.WorkingFolder)
	// The stored evaluator remains pinned while the Builder changes only
	// its assigned pricing service in a separate working copy.
	projectSource := journeyFile(t, filepath.Join(projectDir, journeyServicePath))
	sourcePath := filepath.Join(assignment.WorkingFolder, journeyServicePath)
	writeJourneyFile(t, sourcePath, journeyFile(t, sourcePath)+"\n// Preserve the public price for items out of stock.\n")
	runTestGit(t, assignment.WorkingFolder, "add", "--", journeyServicePath)
	runTestGit(t, assignment.WorkingFolder, "commit", "-qm", "Preserve prices while items are out of stock")
	candidateCommit := strings.TrimSpace(runTestGit(t, assignment.WorkingFolder, "rev-parse", "HEAD"))
	assert.NotEqual(t, suiteCommit, candidateCommit)
	assert.Equal(t, projectSource, journeyFile(t, filepath.Join(projectDir, journeyServicePath)))

	liveCtx, cancelLive := context.WithTimeout(t.Context(), journeyOwnerWait)
	defer cancelLive()
	args, err = genhighbay.EncodeStartLiveTargetPayload(&genhighbay.StartLiveTargetPayload{
		ChangeID: card.ChangeID, CandidateCommit: candidateCommit,
	})
	require.NoError(t, err)
	phaseStart = time.Now()
	started, err := genhighbay.DecodeLiveTargetRecord(trustedSuiteCall(t, liveCtx, client, "start_live_target", args))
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
	stopped, err := genhighbay.DecodeStopLiveTargetResult(trustedSuiteCall(t, stopCtx, client, "stop_live_target", []byte(fmt.Sprintf(`{"candidate_commit":%q}`, candidateCommit))))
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
	preview, err := genhighbay.DecodeArchitectureOverview(trustedSuiteCall(t, previewCtx, client, "preview_architecture", args))
	t.Logf("preview architecture: %s", time.Since(phaseStart))
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, preview.RequestRevision)
	require.NotEmpty(t, preview.DesignDigest)
	var container *genhighbay.DesignEvidenceReference
	for _, ref := range preview.Evidence {
		if ref.Kind == "containers" {
			container = ref
			break
		}
	}
	require.NotNil(t, container, "the starter's design declares its service")
	args, err = genhighbay.EncodeDesignEvidenceQuery(&genhighbay.DesignEvidenceQuery{
		Target: genhighbay.NewStudioSourceTargetRevision(&genhighbay.StudioSourceRevision{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		}),
		Selection: genhighbay.NewDesignEvidenceSelectionItem(&genhighbay.DesignEvidenceItem{
			Kind: container.Kind, Reference: container.Reference,
		}),
	})
	require.NoError(t, err)
	detail, err := genhighbay.DecodeDesignEvidenceResult(trustedSuiteCall(t, previewCtx, client, "read_design_detail", args))
	require.NoError(t, err)
	content, ok := detail.Detail.AsItem()
	require.True(t, ok)
	require.Nil(t, content.NextCursor)
	var record struct {
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	}
	require.NoError(t, json.Unmarshal([]byte(content.Text), &record))
	assert.Equal(t, *container.Key, record.Key)
	node, err := genhighbay.DecodeC4Container(record.Value)
	require.NoError(t, err)
	assert.Equal(t, record.Key, node.ID)
	checked := journeyCheck(t, client)
	require.True(t, checked.Passed, "%s", checked.Message)
	require.Empty(t, checked.NextActions, "Studio owns the next verification step")
	verificationCtx, cancelVerification := context.WithTimeout(t.Context(), journeyOwnerWait)
	defer cancelVerification()
	phaseStart = time.Now()
	buildView, err := user.GetBuild(verificationCtx, &genhighbay.GetBuildPayload{ChangeID: changeID})
	require.NoError(t, err)
	build, ok := buildView.Build.AsStarted()
	require.True(t, ok)
	require.NotNil(t, build.TargetProgress)
	require.NotNil(t, build.TargetProgress.AssembledCommit)
	candidateCommit = *build.TargetProgress.AssembledCommit
	journey := &wholeJourney{
		user: user, targetID: startedBuild.Target.ID, assembled: candidateCommit,
		testsCommit: suiteCommit, confirmed: card.RequestRevision,
	}
	run := journey.awaitAutomaticRun(t, verificationCtx)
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
		assert.Equal(t, genhighbay.NewVerificationTestSourceEvaluator(&genhighbay.OperatorEvaluatorTests{}), run.TestSource, "the operator's evaluator runs")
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
		run, err = genhighbay.DecodeVerificationRun(trustedSuiteCall(t, verificationCtx, client, "get_verification", args))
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

	approveArgs, err := genhighbay.EncodeApproveMergePayload(&genhighbay.ApproveMergePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		CandidateCommit: candidateCommit, ReportDigest: done.Report.ReportDigest,
		TargetID: run.TargetID, RunID: run.RunID,
	})
	require.NoError(t, err)
	approvalCtx, cancelApproval := context.WithTimeout(t.Context(), journeyOwnerWait)
	defer cancelApproval()
	approved, err := genhighbay.DecodeChangeCard(trustedSuiteCall(t, approvalCtx, client, "approve_merge", approveArgs))
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, approved.RequestRevision, "approval does not change the card's revision")
	suiteID := promotion.Binaries[0] + "_acceptance"
	const environment = "scripted-model"
	want := &genhighbay.PromotionApproval{
		ApprovedBy: "operator@example.com",
		TargetID:   run.TargetID, RunID: run.RunID, Agreements: run.Agreements,
		ReportDigest:    done.Report.ReportDigest,
		CandidateCommit: candidateCommit,
		SuiteID:         suiteID,
		SuiteCommit:     suiteCommit,
		Environment:     environment,
		Artifacts:       saved.Report.Binding.Artifacts,
		ScenarioCount:   saved.Report.Counts.Required,
		TestSource:      genhighbay.NewVerificationTestSourceEvaluator(&genhighbay.OperatorEvaluatorTests{}),
	}
	assert.Equal(t, want, approved.Approval)
	assert.Nil(t, approved.UnverifiedApproval)
	assert.Equal(t, suiteID, saved.Report.Binding.SuiteID)
	assert.Equal(t, environment, saved.Report.Binding.Environment)

	changeArgs, err := genhighbay.EncodeGetChangePayload(&genhighbay.GetChangePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	readCard := func() *genhighbay.ChangeCard {
		t.Helper()
		readDetail, err := genhighbay.DecodeChangeDetail(trustedSuiteCall(t, approvalCtx, client, "get_change", changeArgs))
		require.NoError(t, err)
		read := readDetail.Card
		assert.Equal(t, card.RequestRevision, read.RequestRevision)
		return read
	}
	read := readCard()
	assert.Equal(t, want, read.Approval, "the saved approval matches the staged release")
	assert.Nil(t, read.UnverifiedApproval)

	// A replacement with different bytes hides the approval until the
	// operator stages the binaries the run actually measured again.
	replacement := maps.Clone(staged)
	binary := promotion.Binaries[0]
	replacement[binary] = "different release binary"
	publish(t, promotion.ReleaseDir, candidateCommit, replacement)
	read = readCard()
	assert.Nil(t, read.Approval)
	assert.Nil(t, read.UnverifiedApproval)
	publish(t, promotion.ReleaseDir, candidateCommit, staged)
	read = readCard()
	assert.Equal(t, want, read.Approval)
	assert.Nil(t, read.UnverifiedApproval)

	// A missing file or release directory retains the saved approval as
	// unverified and tells the operator how to recover without host paths.
	assertMissingRelease := func() {
		t.Helper()
		read := readCard()
		assert.Nil(t, read.Approval)
		require.NotNil(t, read.UnverifiedApproval)
		assert.Equal(t, want, read.UnverifiedApproval.Approval)
		assert.Contains(t, read.UnverifiedApproval.Reason, "because the release binaries could not be read")
		assert.Contains(t, read.UnverifiedApproval.Reason, "Check again in Evidence & runs")
		assert.NotContains(t, read.UnverifiedApproval.Reason, "/")
		response, err := client.ToolsCall(approvalCtx, &genmcphighbay.ToolsCallPayload{
			Name: "approve_merge", Arguments: approveArgs,
		})
		require.NoError(t, err)
		refusal, ok := response.Outcome.AsComplete()
		require.True(t, ok)
		require.NotNil(t, refusal.IsError)
		require.True(t, *refusal.IsError)
		message := toolErrorText(refusal.Content)
		assert.Contains(t, message, publishReleaseBinariesStep)
		assert.NotContains(t, message, "/")
	}
	release := filepath.Join(promotion.ReleaseDir, candidateCommit)
	require.NoError(t, os.Remove(filepath.Join(release, binary)))
	assertMissingRelease()
	require.NoError(t, os.RemoveAll(release))
	assertMissingRelease()
}
