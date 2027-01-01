//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbaytools "github.com/goadesign/highbay/gen/highbay/toolsets/highbay"
	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// TestStudioThreeServiceJourney has the Guide revise the proposed receipt after
// a user decision, then verifies one public request through three real service
// binaries, tries the assembled candidate without a model, and merges the
// checked implementation and accepted tests. Coding agent calls, Chorus and
// the terminal host are scripted.
func TestStudioThreeServiceJourney(t *testing.T) {
	j := newWholeJourney(t)
	design := j.studioJourneySeed(t)
	runtime := testProjectRuntime()
	runtime.teamDependencies = func(ctx context.Context, _ []string) (project.TeamDependencies, error) {
		deps := fixtureTeam(ctx)
		options := []*genhighbay.InstalledAgentOption{
			{Client: "codex", Program: "/fixture/codex", Title: "Codex",
				Models: []*genhighbay.InstalledAgentModel{}, DefaultEfforts: []string{}, CatalogStatus: "unavailable", SignInStatus: "unknown", LaunchOptionsStatus: "reported"},
			{Client: "claude", Program: "/fixture/claude", Title: "Claude Code",
				Models: []*genhighbay.InstalledAgentModel{}, DefaultEfforts: []string{}, CatalogStatus: "unavailable", SignInStatus: "unknown", LaunchOptionsStatus: "reported"},
		}
		deps.InstalledAgents = func(context.Context) ([]project.InstalledAgent, error) {
			return []project.InstalledAgent{{Option: options[0]}, {Option: options[1]}}, nil
		}
		deps.DiscoverAgents = func(context.Context) ([]*genhighbay.InstalledAgentOption, error) {
			return options, nil
		}
		return deps, nil
	}
	j.serveProjectWithRuntime(t, runtime)
	j.completeBaselineCheck(t)
	j.confirmed = j.agreeStudioJourney(t, design)
	_, err := j.user.AddToBuild(stepContext(t, journeyStepWait), firstBuildAgreement(j.changeID, j.confirmed))
	require.NoError(t, err)
	build := j.awaitBuild(t, j.changeID)
	require.Len(t, build.Slices, 3)
	require.Len(t, build.RequiredTests, 1)
	j.checkStudioJourneySlices(t)
	testsCommit := j.acceptStudioJourneyTests(t, build.RequiredTests[0])
	j.verifyAndMergeStudioJourney(t, testsCommit, build.RequiredTests[0].Scenario)
}

// agreeStudioJourney submits the owner's repository request for a new service,
// has the Guide open that brief and draft the three-service design, and
// applies the user's revision-specific decision after Skeptic review.
func (j *wholeJourney) agreeStudioJourney(t *testing.T, design map[string]string) string {
	t.Helper()
	const words = "Route support tickets to a queue and return a receipt."
	strategy := genhighbay.RepositoryStrategy("adopt_with_request")
	j.changeID = j.startRepositoryRequest(t, genhighbay.StartRepositoryBriefPayload{
		SubmissionKey: "11111111-1111-4111-8111-111111111111",
		Brief:         words,
		Service:       genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{}),
		Strategy:      &strategy,
	})
	brief := j.readJourneyBrief(t, j.changeID)
	require.NotNil(t, brief.RepositoryScope)
	assert.Equal(t, genhighbay.RepositoryCommit(j.projectCommit), brief.RepositoryScope.Commit)
	assert.Equal(t, genhighbay.AdoptionServiceKindNewService, brief.RepositoryScope.Service.Kind())
	ctx := stepContext(t, journeyStepWait)
	draft, err := genhighbay.DecodeDraftUpdateResult(
		trustedSuiteCall(t, ctx, j.guide, "update_draft", []byte("{}")))
	require.NoError(t, err)
	for name, content := range design {
		writeJourneyFile(t, filepath.Join(draft.DraftFolder, name), content)
	}
	refresh := trustedSuiteRefresh(t, stepContext(t, journeyStepWait), j.guide)
	for _, diagnostic := range refresh.Diagnostics {
		t.Logf("Design check %s: %s", diagnostic.Code, diagnostic.Message)
	}
	require.Empty(t, refresh.Diagnostics, "the initial three-service design must be ready for Skeptic review")
	args, err := genhighbay.EncodeProposeChangePayload(&genhighbay.ProposeChangePayload{
		ChangeID:         j.changeID,
		OutcomesRevision: brief.Revision,
		StoryRefreshOpID: refresh.OpID,
		Analysis: &genhighbay.CP1Analysis{
			Summary:            "Submit a support ticket, assign its queue, and record the routing outcome.",
			Ambiguities:        []*genhighbay.CP1AnalysisAmbiguity{},
			Examples:           []*genhighbay.CP1AnalysisExample{},
			PreservedBehaviors: []string{},
		},
	})
	require.NoError(t, err)
	card, err := testchange.OpenedDesignCard(genhighbay.DecodeSavedDesign(
		trustedSuiteCall(t, stepContext(t, journeyQuickWait), j.guide, "propose_change", args)))
	require.NoError(t, err)
	j.reviewStudioJourney(t, card.RequestRevision)
	ctx = stepContext(t, journeyQuickWait)
	change, revision := j.changeID, card.RequestRevision
	snapshot, err := j.user.GetStudioSnapshot(ctx, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &change, RequestRevision: &revision,
	})
	require.NoError(t, err)
	require.NotEmpty(t, snapshot.ModelJSON)
	require.Len(t, snapshot.Decisions, 1)
	answer, err := j.user.AnswerDecisions(ctx, &genhighbay.AnswerDecisionsPayload{
		ChangeID: change, RequestRevision: revision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: snapshot.Decisions[0].Key,
			Answer:      genhighbay.NewDecisionChoiceSelectedOption("Routed"),
		}},
	})
	require.NoError(t, err)

	require.Len(t, answer.Receipts, 1)
	queued, ok := answer.Receipts[0].Destination.AsQueued()
	require.True(t, ok, "the draft option needs work from the Architect")

	// The Guide opens the saved answer and works from its prepared source.
	takeArgs, err := genhighbaytools.MarshalTakeDesignUpdatePayload(&genhighbaytools.TakeDesignUpdatePayload{
		ChangeID: change,
	})
	require.NoError(t, err)
	assignment, err := genhighbay.DecodeDesignUpdateAssignment(
		trustedSuiteCall(t, stepContext(t, journeyStepWait), j.guide, "take_design_update", takeArgs))
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok, "the Guide took the waiting answer")
	require.Equal(t, queued.UpdateID, work.UpdateID)
	require.Equal(t, revision, work.RequestRevision)
	require.Equal(t, "refresh_design_update_then_revise_change", work.ApplyWith)

	story := filepath.Join(work.InputDirectory, "design/stories/routing.go")
	replaceOnce(t, story, `DraftOption("Routed")`, `Option("Routed", func() {
		Commitment("The receipt says the request was routed.")
		NoStructuralChange()
	})`)
	replaceOnce(t, story, "tracked/queued/recorded", "routed/queued/recorded")
	refreshArgs, err := genhighbaytools.MarshalRefreshDesignUpdatePayload(&genhighbaytools.RefreshDesignUpdatePayload{
		ChangeID: change, UpdateID: work.UpdateID, RequestRevision: work.RequestRevision,
	})
	require.NoError(t, err)
	refreshCtx := stepContext(t, journeyStepWait)
	for {
		refresh, err = genhighbay.DecodeStoryRefresh(trustedSuiteCall(t, refreshCtx, j.guide, "refresh_design_update", refreshArgs))
		require.NoError(t, err)
		if refresh.State != "running" {
			break
		}
	}
	require.Equal(t, "succeeded", refresh.State, "%+v", refresh.Diagnostic)
	args, err = genhighbay.EncodeReviseChangePayload(&genhighbay.ReviseChangePayload{
		ChangeID: change, RequestRevision: revision,
		Prompt:           "Route support tickets to a queue and return a receipt starting with routed.",
		RevisionNote:     "The user chose Routed for the receipt.",
		StoryRefreshOpID: refresh.OpID,
		DesignUpdateID:   &work.UpdateID,
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary:            "Assign the submitted ticket to its queue and return a routed receipt after audit records it.",
			QuestionEdits:      []*genhighbay.AmbiguityEdit{},
			Examples:           []*genhighbay.CP1RevisionAnalysisExample{},
			RemovedExampleIds:  []string{},
			PreservedBehaviors: []string{},
		},
	})
	require.NoError(t, err)
	revised, err := testchange.OpenedDesignCard(genhighbay.DecodeSavedDesign(
		trustedSuiteCall(t, stepContext(t, journeyQuickWait), j.guide, "revise_change", args)))
	require.NoError(t, err)
	require.NotEqual(t, revision, revised.RequestRevision)
	// Reopen the person's saved answer before agreeing to the design it produced.
	savedDetail, err := j.user.GetChange(stepContext(t, journeyQuickWait), &genhighbay.GetChangePayload{ChangeID: change})
	require.NoError(t, err)
	saved := savedDetail.Card
	require.NotNil(t, saved.DesignUpdates)
	require.Len(t, saved.DesignUpdates.Items, 1)
	update := saved.DesignUpdates.Items[0]
	require.Equal(t, queued.UpdateID, update.UpdateID)
	applied, ok := update.Status.AsApplied()
	require.True(t, ok, "the same answer receipt must show the applied design")
	require.Equal(t, revised.RequestRevision, applied.RequestRevision)
	require.Zero(t, saved.DesignUpdates.PendingCount)

	// The exploratory answer had no promise. The Architect finalized the same
	// option with its commitment, so the person's choice is settled in this
	// draft: the saved answer is untouched and the question is not asked again.
	modeled, err := j.user.GetStudioSnapshot(stepContext(t, journeyQuickWait), &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &change, RequestRevision: &revised.RequestRevision,
	})
	require.NoError(t, err)
	require.Len(t, modeled.DecisionAnswers, 1)
	earlier := modeled.DecisionAnswers[0]
	require.Equal(t, "draft", earlier.Status)
	require.Equal(t, "Routed", earlier.Answer)
	require.Nil(t, earlier.Commitment)
	require.Len(t, modeled.Decisions, 1)
	require.Equal(t, genhighbay.DecisionStandingKindRecordedHere, modeled.Decisions[0].Assessment.Standing.Kind())
	require.Len(t, modeled.Decisions[0].Options, 2)
	for _, option := range modeled.Decisions[0].Options {
		assert.True(t, option.NoStructuralChange, option.Label)
		assert.Equal(t, option.Label == "Routed", option.InDraft, option.Label)
	}

	j.reviewStudioJourney(t, revised.RequestRevision)
	confirmed, err := j.user.ConfirmIntent(stepContext(t, journeyQuickWait), &genhighbay.ConfirmIntentPayload{
		ChangeID: change, RequestRevision: revised.RequestRevision,
		ReviewedPredecessors: modeled.Agreement.Review.Predecessors,
		ReviewedChoices:      modeled.Agreement.Review.Choices, ReviewedRemovals: modeled.Agreement.Review.Removals,
		Answers: map[string]string{}, Examples: []*genhighbay.AcceptanceExample{},
	})
	require.NoError(t, err)

	// Confirming intent records the finalized promise on the saved answer.
	agreed, err := j.user.GetStudioSnapshot(stepContext(t, journeyQuickWait), &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &change, RequestRevision: &confirmed.RequestRevision,
	})
	require.NoError(t, err)
	require.Len(t, agreed.DecisionAnswers, 1)
	require.Equal(t, "confirmed", agreed.DecisionAnswers[0].Status)
	require.Equal(t, new("The receipt says the request was routed."), agreed.DecisionAnswers[0].Commitment)
	return confirmed.RequestRevision
}

// reviewStudioJourney records a review from the team's distinct Skeptic agent.
func (j *wholeJourney) reviewStudioJourney(t *testing.T, revision string) {
	t.Helper()
	var handle string
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		team, err := j.user.GetTeam(stepContext(t, journeyQuickWait))
		if !assert.NoError(c, err) {
			return
		}
		for _, role := range team.Roles {
			if role.Role == "skeptic" {
				handle = role.Handle
			}
		}
		assert.NotEmpty(c, handle)
	}, journeyStepWait, 100*time.Millisecond)
	state, err := project.Discover(filepath.Dir(j.state.Dir), j.dir)
	require.NoError(t, err)
	skeptic, _ := journeyAgentByHandle(t, state, handle)
	assignment, err := genhighbay.DecodeSkepticAssignmentOutcome(
		trustedSuiteCall(t, stepContext(t, journeyQuickWait), skeptic, "get_skeptic_assignment", []byte(`{}`)))
	require.NoError(t, err)
	review, ok := assignment.Work.AsReviewOwed()
	require.True(t, ok, "the Skeptic owes a review for this proposal")
	require.Equal(t, j.changeID, review.ChangeID)
	require.Equal(t, revision, review.ReviewedRevision)
	args, err := genhighbay.EncodeSubmitDesignReviewPayload(&genhighbay.SubmitDesignReviewPayload{
		ChangeID:         review.ChangeID,
		ReviewedRevision: review.ReviewedRevision,
		ReviewID:         review.ReviewID,
		Findings:         []*genhighbay.ReportedSkepticFinding{},
		Rechecks:         []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)
	outcome, err := genhighbay.DecodeSkepticAssignmentOutcome(
		trustedSuiteCall(t, stepContext(t, journeyQuickWait), skeptic, "submit_design_review", args))
	require.NoError(t, err)
	_, noWork := outcome.Work.AsNoWork()
	require.True(t, noWork, "the submitted empty review completes the owed work")
}

// checkStudioJourneySlices binds each client to its own Builder and performs
// the three containerized checks in parallel, as independent worker calls.
func (j *wholeJourney) checkStudioJourneySlices(t *testing.T) {
	t.Helper()
	handles := map[string]string{}
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		team, err := j.user.GetTeam(stepContext(t, journeyQuickWait))
		if !assert.NoError(c, err) {
			return
		}
		for _, role := range team.Roles {
			if role.ServiceKey != nil && strings.HasPrefix(role.Role, "builder") {
				handles[*role.ServiceKey] = role.Handle
			}
		}
		assert.Len(c, handles, len(studioJourneyServices))
	}, journeyStepWait, 100*time.Millisecond)
	state, err := project.Discover(filepath.Dir(j.state.Dir), j.dir)
	require.NoError(t, err)
	j.builder, _ = journeyAgentByHandle(t, state, handles["intake"])
	if !t.Run("Builders", func(t *testing.T) {
		for _, service := range studioJourneyServices {
			t.Run(service, func(t *testing.T) {
				t.Parallel()
				client, _ := journeyAgentByHandle(t, state, handles[service])
				assignment := decodeJourneyBuilderMaterial(t, trustedSuiteCall(
					t, stepContext(t, journeyQuickWait), client, "get_builder_assignment", []byte(`{}`),
				))
				require.NotNil(t, assignment.ServiceKey)
				require.Equal(t, service, *assignment.ServiceKey)
				implementation := filepath.Join("services", service, "service.go")
				path := filepath.Join(assignment.WorkingFolder, implementation)
				writeJourneyFile(t, path, studioJourneyImplementation(service))
				if service == "intake" {
					// A direct peer implementation import compiles, but violates
					// the Model relationship enforced by the import guard.
					bad := filepath.Join(filepath.Dir(path), "peer.go")
					writeJourneyFile(t, bad, "package intake\nimport _ \""+studioJourneyModule+"/services/triage\"\n")
					result := journeyCheck(t, client)
					require.False(t, result.Passed)
					output := journeyOutput(t, client, result.OpID)
					assert.Contains(t, output, "<== importguard .: exit 1")
					assert.Contains(t, output, "services/triage")
					require.NoError(t, os.Remove(bad))
				}
				// Checking a clean commit gives Studio the immutable slice it
				// will assemble once every Builder's check is recorded.
				runTestGit(t, assignment.WorkingFolder, "add", "--", implementation)
				runTestGit(t, assignment.WorkingFolder, "commit", "-qm", "Implement "+service+" routing")
				checked := journeyCheck(t, client)
				require.True(t, checked.Passed, "%s", checked.Message)
			})
		}
	}) {
		t.FailNow()
	}
}

// acceptStudioJourneyTests has the assigned Tester implement the required flow
// through its generated topology and submit coverage of the Flow Example.
func (j *wholeJourney) acceptStudioJourneyTests(t *testing.T, required *genhighbay.RequiredTest) string {
	t.Helper()
	j.testWriter, _ = j.scriptedAgent(t, "test_writer")
	ctx := stepContext(t, journeyStepWait)
	assignment := j.readTestWriterAssignment(t, ctx, j.changeID)
	require.Len(t, required.ExampleIds, 1)
	eval := filepath.Join(assignment.WorkingFolder, "eval")
	writeJourneyFile(t, filepath.Join(assignment.WorkingFolder, "eval/acceptance/hooks.go"),
		fmt.Sprintf(studioJourneyHooks, required.Hook))
	require.NoError(t, runGen([]string{"-dir", eval}, io.Discard, io.Discard),
		"the Tester regenerates its evaluator before reporting it finished")
	args, err := genhighbaytools.MarshalReportTestsFinishedPayload(&genhighbaytools.ReportTestsFinishedPayload{
		ChangeID: j.changeID, RequestRevision: j.confirmed,
		CoverageStatements: []*genhighbaytools.TestCoverageStatement{{
			Scenario:    genhighbaytools.TestCoverageReference(required.Scenario),
			QuestionIds: []genhighbaytools.TestCoverageReference{},
			ExampleIds:  []genhighbaytools.TestCoverageReference{genhighbaytools.TestCoverageReference(required.ExampleIds[0])},
			Explanation: "Call the intake API and check the receipt from all three services.",
		}},
	})
	require.NoError(t, err)
	outcome, err := genhighbay.DecodeTestWriterAssignmentOutcome(
		trustedSuiteCall(t, ctx, j.testWriter, "report_tests_finished", args))
	require.NoError(t, err)
	require.Equal(t, genhighbay.TestWriterWorkKindReported, outcome.Work.Kind())
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		build := readBuild(t, ctx, j.testWriter, j.changeID)
		if accepted, ok := build.TestWriter.Tests.AsAccepted(); ok {
			assert.Contains(t, runTestGit(t, assignment.WorkingFolder,
				"show", accepted.Commit+":eval/design/story_tests.go"), required.Scenario,
				"the accepted tests retain the Story table published by the CLI")
			return accepted.Commit
		}
		if _, needsChanges := build.TestWriter.Tests.AsNeedsChanges(); needsChanges {
			findings, err := j.user.GetTestFindings(ctx, &genhighbay.GetTestFindingsPayload{ChangeID: j.changeID})
			require.NoError(t, err)
			t.Fatalf("the Tester's report needs changes: %s", strings.Join(findings.Findings, "\n"))
		}
		if couldNotRun, stopped := build.TestWriter.Tests.AsCouldNotRun(); stopped {
			t.Fatalf("the Tester's report could not run: %s. %s", couldNotRun.Reason, couldNotRun.Step)
		}
		require.Equal(t, genhighbay.WrittenTestProgressKindReported, build.TestWriter.Tests.Kind(), "%+v", build.TestWriter.Tests)
		select {
		case <-ctx.Done():
			t.Fatalf("the Tester's report did not get a verdict: %v", ctx.Err())
		case <-ticker.C:
		}
	}
}

// verifyAndMergeStudioJourney follows the durable run through its user review,
// checks the saved evidence for all three binaries, then verifies the merge.
func (j *wholeJourney) verifyAndMergeStudioJourney(t *testing.T, testsCommit, scenario string) {
	t.Helper()
	ctx := stepContext(t, journeyStepWait)
	read, err := j.user.GetBuild(ctx, &genhighbay.GetBuildPayload{ChangeID: j.changeID})
	require.NoError(t, err)
	build, ok := read.Build.AsStarted()
	require.True(t, ok)
	require.NotNil(t, build.TargetProgress)
	require.NotNil(t, build.TargetProgress.AssembledCommit)
	candidate := *build.TargetProgress.AssembledCommit
	j.assembled = candidate
	j.testsCommit = testsCommit
	j.targetID = build.TargetProgress.Target.ID
	run := j.awaitAutomaticRun(t, ctx)
	require.NotEmpty(t, run.RunID)
	runsDir := filepath.Join(j.state.Dir, "runs")
	t.Cleanup(func() { drainTrustedSuiteRun(runsDir, run.RunID, j.state.Dir, j.dir) })
	req := &genhighbay.ReviewVerificationPayload{RunID: run.RunID}
	var review *genhighbay.VerificationReviewResult
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var err error
		review, err = j.user.ReviewVerification(ctx, req)
		if assert.NoError(c, err) {
			assert.NotEqual(c, genhighbay.VerificationRunStateKindRunning, review.State.Kind())
		}
	}, journeyStepWait, 200*time.Millisecond)
	if stopped, ended := review.State.AsNotCompleted(); ended {
		t.Fatalf("verification stopped at %s: %s", stopped.Stage, stopped.Summary)
	}
	completed, ok := review.State.AsCompleted()
	require.True(t, ok, "%+v", review.State)
	require.True(t, completed.Report.Passed, "%+v", completed.Report)
	require.Len(t, completed.Report.Scenarios, 1)
	assert.Equal(t, scenario, completed.Report.Scenarios[0].ID)
	assert.Equal(t, "passed", completed.Report.Scenarios[0].Outcome)
	assert.Equal(t, candidate, review.CandidateCommit)
	assert.Equal(t, testsCommit, review.SuiteCommit)
	// The user-facing report omits per-scenario artifacts. The durable run
	// keeps the binary digests returned by the supervised evaluator.
	studioJourneyArtifacts(t, filepath.Join(j.state.Dir, "reports"), completed.Report.ReportDigest)
	j.tryStudioJourneyLive(t, review)

	mergeContext := stepContext(t, journeyStepWait)
	comparison, err := j.user.PrepareMergeReview(mergeContext, &genhighbay.PrepareMergeReviewPayload{RunID: run.RunID})
	require.NoError(t, err)
	assert.Equal(t, &genhighbay.BranchCommit{Branch: "main", HeadCommit: journeyBranchTip(t, j.dir, "main")}, comparison.Destination)
	merged, err := j.user.ApproveAndMerge(mergeContext, &genhighbay.ApproveAndMergePayload{
		ChangeID: j.changeID, RunID: run.RunID, ReviewID: comparison.ID,
	})
	require.NoError(t, err)
	assert.Equal(t, review.TargetID, merged.TargetID)
	assert.Equal(t, run.RunID, merged.RunID)
	require.Equal(t, merged.HeadCommit, journeyBranchTip(t, j.dir, "main"))
	for _, service := range studioJourneyServices {
		assert.Equal(t, studioJourneyImplementation(service),
			readJourneyFile(t, filepath.Join(j.dir, "services", service, "service.go")))
	}
	assert.Contains(t, readJourneyFile(t, filepath.Join(j.dir, "eval/acceptance/hooks.go")), "routed/queued/recorded")
	assert.Empty(t, runTestGit(t, j.dir, "status", "--porcelain", "--untracked-files=all"))
}

// tryStudioJourneyLive starts the accepted suite through the Builder tool and
// sends a ticket to the running candidate. That app is the one the check ran,
// so the user stops it from the check's result as Try it live does, with the
// changed prompt wording that page listed.
func (j *wholeJourney) tryStudioJourneyLive(t *testing.T, checked *genhighbay.VerificationReviewResult) {
	t.Helper()
	candidate := checked.CandidateCommit
	args, err := genhighbay.EncodeStartLiveTargetPayload(&genhighbay.StartLiveTargetPayload{
		ChangeID: j.changeID, CandidateCommit: candidate,
	})
	require.NoError(t, err)
	started, err := genhighbay.DecodeLiveTargetRecord(trustedSuiteCall(t,
		stepContext(t, journeyOwnerWait), j.builder, "start_live_target", args))
	require.NoError(t, err)
	assert.Equal(t, candidate, started.CandidateCommit)

	status, err := j.user.GetLiveTarget(stepContext(t, journeyQuickWait))
	require.NoError(t, err)
	running, ok := status.LiveTarget.AsRunning()
	require.True(t, ok)
	require.NotNil(t, running.ActiveModel)
	assert.Equal(t, genhighbay.ModelEndpointKindNone, running.ActiveModel.Connection.Kind())
	assert.Equal(t, candidate, running.CandidateCommit)
	require.Empty(t, running.Prompts, "these services have no prompts to reword")
	assert.Equal(t, checked.AppID, running.AppID, "the Builder started what the check ran")

	var intakeURL string
	for _, service := range running.Services {
		if service.ServiceKey == "intake" {
			intakeURL = service.URL
			break
		}
	}
	require.NotEmpty(t, intakeURL)
	req, err := http.NewRequestWithContext(stepContext(t, journeyQuickWait), http.MethodPost, intakeURL+"/tickets", nil)
	require.NoError(t, err)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, res.Body.Close()) }()
	require.Equal(t, http.StatusOK, res.StatusCode)
	var receipt string
	require.NoError(t, json.NewDecoder(res.Body).Decode(&receipt))
	assert.Equal(t, "routed/queued/recorded", receipt)

	stopped, err := j.user.StopResult(stepContext(t, journeyOwnerWait), &genhighbay.StopResultPayload{
		AppID: checked.AppID, DiscardPrompts: []*genhighbay.PromptVersion{},
	})
	require.NoError(t, err)
	assert.True(t, stopped.Stopped)
	status, err = j.user.GetLiveTarget(stepContext(t, journeyQuickWait))
	require.NoError(t, err)
	assert.Equal(t, genhighbay.LiveTargetLifecycleKindNone, status.LiveTarget.Kind())
}

// studioJourneyArtifacts checks that the saved evaluator output names each
// candidate binary it actually launched and reports a content digest for it.
func studioJourneyArtifacts(t *testing.T, reportDir, digest string) {
	t.Helper()
	report, err := verifyrun.LoadReport(reportDir, digest)
	require.NoError(t, err)
	require.Len(t, report.Scenarios, 1)
	require.NotNil(t, report.Scenarios[0].Detail)
	artifacts := report.Scenarios[0].Detail.Result.Artifacts
	names := make([]string, 0, len(artifacts))
	for _, artifact := range artifacts {
		name := strings.TrimPrefix(artifact.Name, "candidate:")
		names = append(names, name)
		assert.Equal(t, "candidate:"+name, artifact.Name)
		assert.Equal(t, "sha256:"+report.Binding.Artifacts[name], artifact.URI)
		assert.Regexp(t, "^sha256:[0-9a-f]{64}$", artifact.URI)
	}
	assert.ElementsMatch(t, studioJourneyServices, names)
}
