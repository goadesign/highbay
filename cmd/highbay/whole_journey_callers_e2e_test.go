//go:build e2e

// This file holds how the whole-journey test's callers act: the credential
// each one presents on its requests, the launcher roster a scripted agent
// connects from, the in-process project server's lifetime, and the calls and
// reads the journey's legs share.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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
	genhighbaytools "github.com/goadesign/highbay/gen/highbay/toolsets/highbay"
	genmcpclient "github.com/goadesign/highbay/gen/jsonrpc/mcp_highbay/client"
	genmcphighbay "github.com/goadesign/highbay/gen/mcp_highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// credentialDoer sends every request with exactly one caller's headers: a
	// scripted agent's bearer credential, the user's page session with the
	// same-origin headers a browser adds to the page's own requests, or the
	// management credential the CLI presents.
	credentialDoer struct {
		// client sends the requests; contexts bound each call.
		client *http.Client
		// header sets one value for each of its names on every request.
		header http.Header
	}
)

// Do sends r with the caller's headers.
func (d credentialDoer) Do(r *http.Request) (*http.Response, error) {
	for name := range d.header {
		r.Header.Set(name, d.header.Get(name))
	}
	return d.client.Do(r)
}

// journeyChangeArgs returns the tool arguments naming change, which
// get_build, list_verifications and each worker's get_*_assignment take.
func journeyChangeArgs(change string) []byte {
	return []byte(`{"change_id":"` + change + `"}`)
}

// journeyReportArgs returns report_tests_finished's arguments for revision
// of change.
func (j *wholeJourney) journeyReportArgs(t *testing.T, change, revision string) []byte {
	t.Helper()
	coverage := make([]*genhighbaytools.TestCoverageStatement, 0, len(j.required))
	for _, required := range j.required {
		ids := make([]genhighbaytools.TestCoverageReference, 0, len(required.ExampleIds))
		for _, id := range required.ExampleIds {
			ids = append(ids, genhighbaytools.TestCoverageReference(id))
		}
		coverage = append(coverage, &genhighbaytools.TestCoverageStatement{
			Scenario:    genhighbaytools.TestCoverageReference(required.Scenario),
			QuestionIds: []genhighbaytools.TestCoverageReference{}, ExampleIds: ids,
			Explanation: "Ask the shop for the item in the example and check the catalog price.",
		})
	}
	raw, err := genhighbaytools.MarshalReportTestsFinishedPayload(&genhighbaytools.ReportTestsFinishedPayload{
		ChangeID: change, RequestRevision: revision, CoverageStatements: coverage,
	})
	require.NoError(t, err)
	return raw
}

// journeyRefusal calls the tool name and returns the text of the refusal it
// must answer with: a refused operation reaches an agent as a failed tool
// result, not as a transport error.
func journeyRefusal(t *testing.T, ctx context.Context, client *genmcphighbay.Client,
	name string, args []byte,
) string {
	t.Helper()
	result, err := client.ToolsCall(ctx, &genmcphighbay.ToolsCallPayload{Name: name, Arguments: args})
	require.NoError(t, err)
	complete, ok := result.Outcome.AsComplete()
	require.True(t, ok, "%s completes in the same call", name)
	require.True(t, complete.IsError != nil && *complete.IsError,
		"%s must be refused; it returned %s", name, complete.StructuredContent)
	return toolErrorText(complete.Content)
}

// readBuild has client read change's build with get_build, which every role
// may call, and returns the started build.
func readBuild(
	t *testing.T, ctx context.Context, client *genmcphighbay.Client, change string,
) *genhighbay.StartedBuild {
	t.Helper()
	read, err := genhighbay.DecodeChangeBuild(
		trustedSuiteCall(t, ctx, client, "get_build", journeyChangeArgs(change)))
	require.NoError(t, err)
	started, ok := read.Build.AsStarted()
	require.True(t, ok, "the change has a build: %s", read.Build.Kind())
	return started
}

// journeyVerifyArgs returns verify_change's arguments for candidateCommit at
// revision of change.
func journeyVerifyArgs(t *testing.T, change, revision, candidateCommit string) []byte {
	t.Helper()
	raw, err := genhighbay.EncodeVerifyChangePayload(&genhighbay.VerifyChangePayload{
		ChangeID: change, RequestRevision: revision, CandidateCommit: candidateCommit,
	})
	require.NoError(t, err)
	return raw
}

// listRuns has client list the verification runs of change.
func listRuns(
	t *testing.T, ctx context.Context, client *genmcphighbay.Client, change string,
) []*genhighbay.VerificationRun {
	t.Helper()
	listed, err := genhighbay.DecodeVerificationListResult(
		trustedSuiteCall(t, ctx, client, "list_verifications", journeyChangeArgs(change)))
	require.NoError(t, err)
	return listed.Runs
}

// journeyFile returns the text of the file at path, which must exist.
func journeyFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(raw)
}

// journeyBranchTip returns the commit branch points to in the repository of
// the folder dir.
func journeyBranchTip(t *testing.T, dir, branch string) string {
	t.Helper()
	return strings.TrimSpace(runTestGit(t, dir, "rev-parse", "refs/heads/"+branch))
}

// journeyCommitAll commits everything in the working copy at dir the way the
// journey's builder commits its work, git add -A then git commit with
// message, checks that this leaves nothing uncommitted or untracked there,
// and returns the new commit.
func journeyCommitAll(t *testing.T, dir, message string) string {
	t.Helper()
	runTestGit(t, dir, "add", "-A")
	runTestGit(t, dir, "commit", "-q", "-m", message)
	assert.Empty(t, runTestGit(t, dir, "status", "--porcelain", "--untracked-files=all"),
		"git add -A and the commit leave the copy clean")
	return strings.TrimSpace(runTestGit(t, dir, "rev-parse", "HEAD"))
}

// replaceOnce edits the file at path the way an agent edits a file in its
// own folder: old must occur in it exactly once and becomes replacement.
func replaceOnce(t *testing.T, path, old, replacement string) {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(raw), old),
		"%s holds the text to replace once", filepath.Base(path))
	edited := strings.Replace(string(raw), old, replacement, 1)
	require.NoError(t, os.WriteFile(path, []byte(edited), info.Mode().Perm()))
}

// approvePayload returns what the page's Approve control sends for the first
// change's newest passing run: the change and its agreed revision, and the
// run's candidate commit and report digest.
func (j *wholeJourney) approvePayload(t *testing.T) *genhighbay.ApproveMergePayload {
	t.Helper()
	completed, ok := j.passed.State.AsCompleted()
	require.True(t, ok, "only a finished run is approved")
	return &genhighbay.ApproveMergePayload{
		ChangeID:        j.changeID,
		RequestRevision: j.confirmed,
		CandidateCommit: j.passed.CandidateCommit,
		ReportDigest:    completed.Report.ReportDigest,
		TargetID:        j.passed.TargetID,
		RunID:           j.passed.RunID,
	}
}

// awaitAutomaticRun reads the user's build and verification history until
// the server records the run for the checked assembly and accepted suite.
// A saved start failure ends the wait and names the cause.
func (j *wholeJourney) awaitAutomaticRun(
	t *testing.T, ctx context.Context,
) *genhighbay.VerificationRun {
	t.Helper()
	startCtx, cancel := context.WithTimeout(ctx, journeyQuickWait)
	defer cancel()
	for {
		workspace, err := j.user.GetWorkspace(startCtx)
		require.NoError(t, err)
		require.NotNil(t, workspace.OpenBuild)
		progress := workspace.OpenBuild.TargetProgress
		require.NotNil(t, progress)
		require.NotNil(t, progress.Target)
		require.Equal(t, j.targetID, progress.Target.ID)
		require.Equal(t, &j.assembled, progress.AssembledCommit)
		if failure := progress.AutoVerifyFailure; failure != nil {
			t.Fatalf("automatic verification of %s with tests %s did not start: %s",
				j.assembled, j.testsCommit, failure.Reason)
		}

		history, err := j.user.ListTargetVerifications(startCtx,
			&genhighbay.ListTargetVerificationsPayload{TargetID: j.targetID})
		require.NoError(t, err)
		var selected *genhighbay.VerificationRun
		for _, run := range history.Runs {
			if run.TargetID == j.targetID && run.CandidateCommit == j.assembled &&
				run.SuiteCommit == j.testsCommit && run.RequestRevision == j.confirmed {
				require.Nil(t, selected, "the server accepts one run for the selected inputs")
				selected = run
			}
		}
		if selected != nil {
			return selected
		}
		_, err = j.user.WaitForChanges(startCtx, &genhighbay.WaitForChangesPayload{Since: workspace.Version})
		require.NoError(t, err, "wait for automatic verification of %s with tests %s", j.assembled, j.testsCommit)
	}
}

// passAutomaticRun follows the run accepted by the server until it passes
// every scenario of the selected suite. The journey drains the run during
// cleanup if an assertion fails before it ends.
func (j *wholeJourney) passAutomaticRun(
	t *testing.T, ctx context.Context,
) *genhighbay.VerificationRun {
	t.Helper()
	run := j.awaitAutomaticRun(t, ctx)
	require.NotEmpty(t, run.RunID)
	runID := run.RunID
	// configureProjectWorkspace keeps the project's runs in its state folder.
	runsDir := filepath.Join(j.state.Dir, "runs")
	j.t.Cleanup(func() { drainTrustedSuiteRun(runsDir, runID, j.state.Dir, j.dir) })
	args, err := genhighbay.EncodeGetVerificationPayload(&genhighbay.GetVerificationPayload{RunID: runID})
	require.NoError(t, err)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for run.State.Kind() == genhighbay.VerificationRunStateKindRunning {
		select {
		case <-ctx.Done():
			t.Fatalf("the verification run did not finish: %v", ctx.Err())
		case <-ticker.C:
		}
		run, err = genhighbay.DecodeVerificationRun(
			trustedSuiteCall(t, ctx, j.builder, "get_verification", args))
		require.NoError(t, err)
		require.Equal(t, runID, run.RunID)
	}
	if stopped, ended := run.State.AsNotCompleted(); ended {
		t.Fatalf("the run ended without a report: %s at stage %s: %s", stopped.Kind, stopped.Stage, stopped.Summary)
	}
	completed, ok := run.State.AsCompleted()
	require.True(t, ok, "the run ends with a report: %s", run.State.Kind())
	require.True(t, completed.Report.Passed,
		"the builder's commit passes the accepted tests: %+v", completed.Report)
	scenarios := make([]string, 0, len(completed.Report.Scenarios))
	for _, s := range completed.Report.Scenarios {
		scenarios = append(scenarios, s.ID)
		assert.Equal(t, "passed", s.Outcome, "scenario %s", s.ID)
	}
	assert.ElementsMatch(t, journeyScenarios, scenarios, "the starter's scenarios and one per finished flow")
	assert.Equal(t, j.targetID, run.TargetID)
	assert.Equal(t, j.assembled, run.CandidateCommit)
	assert.Equal(t, j.confirmed, run.RequestRevision)
	assert.Equal(t, j.testsCommit, run.SuiteCommit, "the run uses the accepted tests")
	assert.True(t, run.InputsCurrent)
	written, ok := run.TestSource.AsWrittenTests()
	require.True(t, ok, "the run's tests are the written ones: %s", run.TestSource.Kind())
	assert.Equal(t, j.testsCommit, written.Commit)
	assert.Equal(t, journeyWrittenTestsNotice, written.Notice)
	return run
}

// passedTaking returns how build 1 reads once the run in j.passed passed and
// before the user merges it: the two commits the user merges, the builder's
// and the tests at j.testsCommit, each with build 1's branch it was verified
// on, and the build's base still in the project's branch.
func (j *wholeJourney) passedTaking() genhighbay.BuildDisposition {
	return genhighbay.NewBuildDispositionPassed(&genhighbay.BuildPassed{
		RunID:           j.passed.RunID,
		CandidateCommit: j.passed.CandidateCommit,
		CandidateBranch: testwriter.BuilderRole.Branch(1),
		Tests: genhighbay.NewMergeableTestSuiteWrittenTests(&genhighbay.BuildPassedTests{
			Commit: j.testsCommit, Branch: testwriter.TestsRole.Branch(1),
		}),
		BaseInBranch: true,
	})
}

// assertPassedTaking checks that the user's page and an agent both read build
// 1 as passedTaking describes it.
func (j *wholeJourney) assertPassedTaking(t *testing.T, ctx context.Context) {
	t.Helper()
	for who, build := range j.buildReads(t, ctx, j.changeID) {
		assert.Equal(t, j.passedTaking(), build.Taking,
			"the %s reads the passed run's commits to merge and their branches", who)
	}
}

// buildReads reads change's build as the user's page does and as an agent
// does, the guide through get_build, and returns the started build each sees.
func (j *wholeJourney) buildReads(
	t *testing.T, ctx context.Context, change string,
) map[string]*genhighbay.StartedBuild {
	t.Helper()
	page, err := j.user.GetBuild(ctx, &genhighbay.GetBuildPayload{ChangeID: change})
	require.NoError(t, err)
	shown, ok := page.Build.AsStarted()
	require.True(t, ok, "the user's page reads a build of %s: %s", change, page.Build.Kind())
	return map[string]*genhighbay.StartedBuild{"user": shown, "guide": readBuild(t, ctx, j.guide, change)}
}

// builderOutcome reads this Builder's work through the MCP role credential.
func (j *wholeJourney) builderOutcome(t *testing.T, ctx context.Context) *genhighbay.BuilderAssignmentOutcome {
	t.Helper()
	out, err := genhighbay.DecodeBuilderAssignmentOutcome(
		trustedSuiteCall(t, ctx, j.builder, "get_builder_assignment", []byte(`{}`)))
	require.NoError(t, err)
	return out
}

// assertBuilderWaits asserts that this Builder has no next action, because
// Highbay owns verification of the checked candidate. When it has one,
// logLatestAttempt records what the build reads next.
func (j *wholeJourney) assertBuilderWaits(t *testing.T, ctx context.Context, why string) {
	t.Helper()
	out := j.builderOutcome(t, ctx)
	if !assert.Empty(t, out.NextActions, why) {
		j.logLatestAttempt(t, ctx, out.Work.Kind())
	}
}

// logLatestAttempt logs what the build reads after the Builder read returned
// work of kind: the current target's latest verification attempt and, when
// that attempt failed or stopped with current inputs, its run's typed result.
// This later read can differ from what the Builder read saw. It logs no
// summaries, findings or error text, and a failed read never ends the test.
func (j *wholeJourney) logLatestAttempt(t *testing.T, ctx context.Context, kind genhighbay.BuilderWorkKind) {
	t.Helper()
	page, err := j.user.GetBuild(ctx, &genhighbay.GetBuildPayload{ChangeID: j.changeID})
	if err != nil {
		t.Logf("Builder work %s; then the build could not be read", kind)
		return
	}
	var attempt *genhighbay.VerificationAttempt
	if started, ok := page.Build.AsStarted(); ok && started.TargetProgress != nil &&
		started.TargetProgress.Verification != nil {
		attempt = started.TargetProgress.Verification.LatestAttempt
	}
	if attempt == nil {
		t.Logf("Builder work %s; then the current target had no verification attempt", kind)
		return
	}
	t.Logf("Builder work %s; then the latest attempt %d of target %s was run %s, %s, inputs current %t",
		kind, attempt.Number, attempt.TargetID, attempt.RunID, attempt.State, attempt.InputsCurrent)
	if !attempt.InputsCurrent || attempt.State != "failed" && attempt.State != "not_completed" {
		return
	}
	run, err := j.user.GetVerification(ctx, &genhighbay.GetVerificationPayload{RunID: attempt.RunID})
	if err != nil {
		t.Logf("run %s could not be read", attempt.RunID)
		return
	}
	if stopped, ok := run.State.AsNotCompleted(); ok {
		t.Logf("run %s did not complete: %s at stage %s", run.RunID, stopped.Kind, stopped.Stage)
	}
	if completed, ok := run.State.AsCompleted(); ok {
		counts := completed.Report.Counts
		t.Logf("run %s completed: suite failed %t, %d required, %d passed, %d failed, %d not run, %d harness errors",
			run.RunID, completed.Report.SuiteFailed, counts.Required, counts.Passed, counts.Failed, counts.NotRun,
			counts.HarnessError)
	}
}

// journeyBuilderMaterial returns the assignment on an outcome that allows work.
func journeyBuilderMaterial(t *testing.T, out *genhighbay.BuilderAssignmentOutcome) *genhighbay.BuilderAssignment {
	t.Helper()
	if assigned, ok := out.Work.AsAssigned(); ok {
		return assigned.Assignment
	}
	if repair, ok := out.Work.AsRepair(); ok {
		return repair.Assignment
	}
	t.Fatalf("Builder outcome %q has no assignment", out.Work.Kind())
	return nil
}

// decodeJourneyBuilderMaterial decodes a Builder read from either MCP protocol.
func decodeJourneyBuilderMaterial(t *testing.T, raw []byte) *genhighbay.BuilderAssignment {
	t.Helper()
	out, err := genhighbay.DecodeBuilderAssignmentOutcome(raw)
	require.NoError(t, err)
	return journeyBuilderMaterial(t, out)
}

// testWriterOutcome reads the test writer's current work outcome: what
// Highbay needs from the test writer right now, derived server-side. Reading
// an assigned outcome joins the build's branch and marks it read, as the
// assignment read always has.
func (j *wholeJourney) testWriterOutcome(
	t *testing.T, ctx context.Context,
) *genhighbay.TestWriterAssignmentOutcome {
	t.Helper()
	outcome, err := genhighbay.DecodeTestWriterAssignmentOutcome(
		trustedSuiteCall(t, ctx, j.testWriter, "get_test_writer_assignment", []byte(`{}`)))
	require.NoError(t, err)
	return outcome
}

// startServer runs the real serve composition until the journey's test ends.
// Cleanup stops it through the CLI's management client and waits until it
// has drained its work; a server that does not stop keeps the folders it may
// still use by ending the test binary.
func (j *wholeJourney) startServer(t *testing.T, runtime projectRuntime) {
	served := make(chan error, 1)
	starting, cancelStart := context.WithTimeout(t.Context(), time.Minute)
	defer cancelStart()
	state := j.state
	go func() {
		err := runtime.serve(state.Dir)
		cancelStart()
		served <- err
	}()
	j.t.Cleanup(func() {
		select {
		case err := <-served:
			if err != nil {
				retainAndExit(fmt.Errorf("the project server ended early: %w", err), state.Dir, j.dir)
			}
			return
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		stopErr := projectClient(state).Stop(ctx)
		select {
		case err := <-served:
			if err != nil {
				retainAndExit(fmt.Errorf("the project server stopped with an error: %w", err), state.Dir, j.dir)
			}
		case <-ctx.Done():
			retainAndExit(errors.Join(errors.New("the project server did not stop"), stopErr),
				state.Dir, j.dir)
		}
	})
	_, err := waitForRunning(starting, state)
	require.NoError(t, err, "the project server did not publish its management access")
}

// scriptedAgent binds the registered worker folder and role credential to a
// fixture MCP client, independent of window placement and agent configuration.
func (j *wholeJourney) scriptedAgent(t *testing.T, role string) (*genmcphighbay.Client, string) {
	t.Helper()
	state, err := project.Discover(filepath.Dir(j.state.Dir), j.state.Record.Directory)
	require.NoError(t, err)
	for handle, row := range state.Record.Agents {
		if row.Role != role {
			continue
		}
		return journeyAgentByHandle(t, state, handle)
	}
	t.Fatalf("the project has no registered %s", role)
	return nil, ""
}

// journeyAgentByHandle binds one registered handle's current credential and
// working folder, including when several Builder slots share the same role.
func journeyAgentByHandle(t *testing.T, state *project.State, handle string) (*genmcphighbay.Client, string) {
	t.Helper()
	row, found := state.Record.Agents[handle]
	require.True(t, found, "the project has no registered handle %q", handle)
	address, err := url.Parse(state.Origin())
	require.NoError(t, err)
	path := state.AgentFile(handle)
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "only the owner reads a credential")
	credential, err := os.ReadFile(path)
	require.NoError(t, err)
	doer := credentialDoer{
		client: &http.Client{},
		header: http.Header{"Authorization": {"Bearer " + string(credential)}},
	}
	transport := genmcpclient.NewClient(address.Scheme, address.Host, doer,
		goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	return &genmcphighbay.Client{ToolsCallEndpoint: transport.ToolsCall()}, row.Folder
}

// reportTests has the test writer report its tests finished for change at
// its agreed revision, checks that the report returns at once as reported
// with the number report, and waits, reading get_build as the test writer,
// until Highbay's check replaces reported with its verdict on that report. It
// returns the build with the verdict.
func (j *wholeJourney) reportTests(
	t *testing.T, ctx context.Context, change, revision string, report int,
) *genhighbay.StartedBuild {
	t.Helper()
	outcome, err := genhighbay.DecodeTestWriterAssignmentOutcome(trustedSuiteCall(t, ctx, j.testWriter,
		"report_tests_finished", j.journeyReportArgs(t, change, revision)))
	require.NoError(t, err)
	reported, ok := outcome.Work.AsReported()
	require.True(t, ok, "a report returns at once with its reported outcome, got %q", outcome.Work.Kind())
	require.Equal(t, report, reported.Report)
	require.Empty(t, outcome.NextActions, "the Tester waits for the verdict in Project channel")
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		build := readBuild(t, ctx, j.testWriter, change)
		if build.TestWriter.Tests.Kind() != genhighbay.WrittenTestProgressKindReported {
			require.Equal(t, report, build.TestWriter.Report, "the verdict answers report %d", report)
			return build
		}
		select {
		case <-ctx.Done():
			t.Fatalf("Highbay's check of report %d reached no verdict: %v", report, ctx.Err())
		case <-ticker.C:
		}
	}
}

// latestVerifications reads the change list as the builder, through
// list_changes, and as the user's page does, and returns the latest
// verification each sees for change, which must be the only change listed:
// the journey's first change, until the guide proposes the second.
func (j *wholeJourney) latestVerifications(
	t *testing.T, ctx context.Context, change string,
) map[string]*genhighbay.VerificationRunSummary {
	t.Helper()
	builder, err := genhighbay.DecodeChangeList(
		trustedSuiteCall(t, ctx, j.builder, "list_changes", []byte(`{}`)))
	require.NoError(t, err)
	page, err := j.user.ListChanges(ctx)
	require.NoError(t, err)
	latest := map[string]*genhighbay.VerificationRunSummary{}
	for who, list := range map[string]*genhighbay.ChangeList{"builder": builder, "user": page} {
		require.Len(t, list.Changes, 1)
		require.Equal(t, change, list.Changes[0].ChangeID)
		require.NotNil(t, list.Changes[0].LatestVerification, "the %s sees a latest verification", who)
		latest[who] = list.Changes[0].LatestVerification
	}
	return latest
}

// testsBranch returns the commit the tests branch of the build numbered build
// points to in the project's repository.
func (j *wholeJourney) testsBranch(t *testing.T, build int) string {
	t.Helper()
	return journeyBranchTip(t, j.dir, testwriter.TestsRole.Branch(build))
}

// readBuilderAssignment has the builder read its assignment for change in
// full.
func (j *wholeJourney) readBuilderAssignment(
	t *testing.T, ctx context.Context, change string,
) *genhighbay.BuilderAssignment {
	t.Helper()
	out := j.builderOutcome(t, ctx)
	if replaced, ok := out.Work.AsReplaced(); ok {
		require.Equal(t, change, replaced.ReplacementChangeID)
		out = j.builderOutcome(t, ctx)
	}
	assignment := journeyBuilderMaterial(t, out)
	require.Equal(t, change, assignment.ChangeID)
	return assignment
}

// readTestWriterAssignment has the test writer read its assignment for change
// in full. The material rides only in the assigned and findings outcomes;
// any other outcome means the test writer has no material to read.
func (j *wholeJourney) readTestWriterAssignment(
	t *testing.T, ctx context.Context, change string,
) *genhighbay.TestWriterAssignment {
	t.Helper()
	outcome := j.testWriterOutcome(t, ctx)
	switch outcome.Work.Kind() {
	case genhighbay.TestWriterWorkKindAssigned:
		assigned, ok := outcome.Work.AsAssigned()
		require.True(t, ok)
		require.Equal(t, change, assigned.Assignment.ChangeID)
		return assigned.Assignment
	case genhighbay.TestWriterWorkKindFindings:
		findings, ok := outcome.Work.AsFindings()
		require.True(t, ok)
		require.Equal(t, change, findings.Assignment.ChangeID)
		return findings.Assignment
	default:
		t.Fatalf("the test writer's read returned %q work, want assigned or findings material", outcome.Work.Kind())
		return nil
	}
}

// pageHeader returns the headers a browser adds to the views page's own
// requests to the project server.
func (j *wholeJourney) pageHeader() http.Header {
	header := make(http.Header)
	header.Set("Sec-Fetch-Site", "same-origin")
	header.Set("Origin", j.state.Origin())
	header.Set(controlplane.BrowserBuildHeader, controlplane.ViewsPageScriptSHA256)
	return header
}

// firstBuildAgreement selects an exact agreement when the page sees no build.
func firstBuildAgreement(change, revision string) *genhighbay.AddToBuildPayload {
	return &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: change, RequestRevision: revision}},
		Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	}
}

// awaitBuild waits until the agreed target is ready through the project's page read.
func (j *wholeJourney) awaitBuild(t *testing.T, change string) *genhighbay.StartedBuild {
	t.Helper()
	var build *genhighbay.StartedBuild
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		ctx := stepContext(t, journeyQuickWait)
		list, err := j.user.ListChanges(ctx)
		if !assert.NoError(c, err) || !assert.NotNil(c, list.OpenBuild) {
			return
		}
		assert.Equal(c, change, list.OpenBuild.ChangeID)
		page, err := j.user.GetBuild(ctx, &genhighbay.GetBuildPayload{ChangeID: change})
		if !assert.NoError(c, err) {
			return
		}
		started, ok := page.Build.AsStarted()
		if assert.True(c, ok, "Highbay opened the build") && assert.NotNil(c, started.TargetProgress) &&
			assert.Equal(c, genhighbay.BuildSetupStateKindReady, started.TargetProgress.Setup.Progress.Kind()) {
			build = started
		}
	}, journeyStepWait, 50*time.Millisecond)
	return build
}

// awaitTeamHandles waits until the team lists the guide and both workers the
// target setup registered, and returns each role's handle.
func (j *wholeJourney) awaitTeamHandles(t *testing.T) map[string]string {
	t.Helper()
	handles := map[string]string{}
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		team, err := j.user.GetTeam(stepContext(t, journeyQuickWait))
		if !assert.NoError(c, err) {
			return
		}
		clear(handles)
		for _, role := range team.Roles {
			handles[role.Role] = role.Handle
		}
		for _, role := range []string{"guide", "builder", "test_writer"} {
			assert.NotEmpty(c, handles[role], "the team lists the %s", role)
		}
	}, journeyStepWait, 50*time.Millisecond)
	return handles
}
