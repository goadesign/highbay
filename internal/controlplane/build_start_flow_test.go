// This file proves ordered build admission and its pre-save/post-save boundary.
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
	"testing/synctest"
	"time"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestMarkingReadPreparesTheAgreedStory verifies the test writer receives
// the saved design and folder and prepares tests from the saved Stories.
func TestMarkingReadPreparesTheAgreedStory(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	saveMarkingReadBuild(t, cp, saveBuildStoryCard(t, cp, "chg", StatusConfirmed, refundStory("Agreed flow")))
	saved := mustOpenBuildFile(t, cp)
	copy := &buildCopyFixture{folder: fixtureTestWriterFolder(t, cp)}
	cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) {
		return copy, nil
	}
	prepared := false
	copy.prepare = func(_ context.Context, stories []designeval.StorySummary) error {
		prepared = true
		assert.NotEmpty(t, stories)
		assert.Equal(t, saved.Stories, stories)
		return nil
	}
	assignment, err := getTestWriterMaterial(cp, asCaller("alice@example.com", CallerTestWriter))
	require.NoError(t, err)
	assert.True(t, prepared)
	expectedDesign, err := encodeDesignSource(authoredDesignFixture(t, cp, saved.DesignCommit))
	require.NoError(t, err)
	assert.Equal(t, expectedDesign, assignment.DesignSource)
	assert.Equal(t, copy.folder, assignment.WorkingFolder)
}

// TestStartBuildKeepsPostSaveOutcomes distinguishes author findings, operational
// failures, premature reports and user drops while the first read prepares
// required tests.
func TestStartBuildKeepsPostSaveOutcomes(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"author", "operational", "report before delivery", "dropped during generation"} {
		t.Run(scenario, func(t *testing.T) {
			cp := newBuildControlPlane(t, Options{})
			card := saveMarkingReadBuild(t, cp, buildableChange(t, cp, "chg"))
			copy := &buildCopyFixture{folder: fixtureTestWriterFolder(t, cp)}
			cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) { return copy, nil }
			copy.prepare = func(context.Context, []designeval.StorySummary) error {
				if scenario == "operational" {
					return errors.New("private setup failure")
				}
				if scenario == "report before delivery" {
					_, err := cp.ReportTestsFinished(asCaller("alice@example.com", CallerTestWriter), &genhighbay.ReportTestsFinishedPayload{ChangeID: "chg", RequestRevision: card.RequestRevision, CoverageStatements: []*genhighbay.TestCoverageStatement{}})
					assertRefused(t, err, "assignment_unread")
					return nil
				}
				if scenario == "dropped during generation" {
					open := mustOpenBuildFile(t, cp)
					_, err := cp.DropBuild(asCaller("alice@example.com", CallerUser), &genhighbay.DropBuildPayload{
						ChangeID:  card.ChangeID,
						StartedAt: open.StartedAt.UTC().Format(time.RFC3339Nano),
					})
					require.NoError(t, err)
				}
				return &testwriter.AuthorError{Finding: testwriter.Finding{Kind: testwriter.FindingGeneration, Message: "The test design does not compile."}}
			}

			outcome, err := cp.GetTestWriterAssignment(asCaller("alice@example.com", CallerTestWriter))
			require.NoError(t, err, "a preparation failure on the marking read never refuses the read")
			saved := mustStartedBuild(t, cp, asCaller("alice@example.com", CallerUser), "chg")
			switch scenario {
			case "author":
				assert.Equal(t, []genhighbay.TestWriterNextAction{"report_tests_finished", "report_progress"}, outcome.NextActions)
				work, ok := outcome.Work.AsFindings()
				require.True(t, ok, "first read returned %s", outcome.Work.Kind())
				assignment := work.Assignment
				assert.Equal(t, saved.TestWriter, assignment.Progress)
				finding, ok := saved.TestWriter.Tests.AsNeedsChanges()
				require.True(t, ok)
				assert.Equal(t, 1, finding.FindingCount)
				assert.NotEmpty(t, finding.CheckedAt)
				require.Len(t, assignment.Findings, 1, "the test writer reads the finding's text")
				assert.True(t, strings.HasSuffix(assignment.Findings[0], "Correct the problem in the test module, then report_tests_finished."))
			case "operational":
				assert.Empty(t, outcome.NextActions)
				work, ok := outcome.Work.AsCouldNotRun()
				require.True(t, ok, "first read returned %s", outcome.Work.Kind())
				failure, ok := saved.TestWriter.Tests.AsCouldNotRun()
				require.True(t, ok)
				assert.Equal(t, failure.CheckedAt, work.CheckedAt)
				assert.Equal(t, failure.Reason, work.Reason)
				assert.Equal(t, failure.Step, work.Step)
				assert.True(t, mustOpenBuildFile(t, cp).TestWriter.OutcomeRead)
				assert.NotEmpty(t, failure.CheckedAt)
				assert.NotContains(t, failure.Reason, "private setup failure")
				assert.NotContains(t, failure.Reason, "Code generation failed", "no generator failed")
				assert.Equal(t, stepPrepareAgain, failure.Step)
			case "report before delivery":
				assert.Equal(t, genhighbay.TestWriterWorkKindAssigned, outcome.Work.Kind())
				assert.True(t, saved.TestWriter.Read)
				assert.Zero(t, saved.TestWriter.Report)
			case "dropped during generation":
				assert.Empty(t, outcome.NextActions)
				saved := mustOpenBuildFile(t, cp)
				assert.Equal(t, testsAssigned, saved.TestWriter.State, "the dropped build keeps its previous state")
				assert.True(t, saved.TestWriter.OutcomeRead)
				work, ok := outcome.Work.AsDropped()
				require.True(t, ok, "first read returned %s", outcome.Work.Kind())
				assert.Equal(t, card.ChangeID, work.ChangeID)
				assert.Equal(t, card.RequestRevision, work.RequestRevision)
			}
		})
	}
}

// TestStartBuildPreparationFailureKeepsALaterTesterReport proves a report from a
// Tester who already has its assignment takes precedence over an older
// preparation result for the same cycle.
func TestStartBuildPreparationFailureKeepsALaterTesterReport(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	card := saveMarkingReadBuild(t, cp, buildableChange(t, cp, "chg"))
	makeBuildFixtureTesterCopy(t, cp)
	writer := asCaller("alice@example.com", CallerTestWriter)
	_, err := getTestWriterMaterial(cp, writer)
	require.NoError(t, err)
	preparing := mustOpenBuildFile(t, cp)
	require.True(t, preparing.TestWriter.Read)
	require.Zero(t, preparing.ReportNumber)

	report, err := cp.ReportTestsFinished(writer, &genhighbay.ReportTestsFinishedPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		CoverageStatements: []*genhighbay.TestCoverageStatement{},
	})
	require.NoError(t, err)
	require.Equal(t, genhighbay.TestWriterWorkKindReported, report.Work.Kind())
	_, current, err := cp.saveBuildPreparation(
		t.Context(), preparing, errors.New("generation stopped"), &testerCheckOperation{ID: newOperationID()},
	)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindReported, current.kind)
	assert.Equal(t, 1, current.cycle.report)
	assert.Equal(t, testsReported, mustOpenBuildFile(t, cp).TestWriter.State)
}

// TestAPreparationThatCouldNotRunSaysWhatFailed makes the preparation of a
// saved build fail on the marking read for causes the test writer cannot fix.
// Only a failure of the generator is worded as one. A generated folder that
// could not be written says so, with the cause and a typed repair; a failure
// no case names gives no private text, and its cause is on the read's span.
// Each reason holds no absolute path and each step fits the contract. Every
// step but an unconfirmed stop's puts any repair first and then offers to
// prepare the tests again; an unconfirmed stop keeps its operation for the
// owner to confirm, whichever other failure came with it.
func TestAPreparationThatCouldNotRunSaysWhatFailed(t *testing.T) {
	t.Parallel()
	stop := &procgroup.StopError{PGID: 4242, Err: errors.New("process group 4242 remains")}
	kept := errors.New("the scratch folder /private/kept-preparation is still in use")
	stopReason := "Highbay could not confirm that the Go commands preparing the required tests stopped, so it kept their files."
	cases := []struct {
		name string
		// prepareErr is what the preparation returns.
		prepareErr error
		cancelWork bool
		// wantReason and notReason are fragments the saved reason holds and
		// does not hold.
		wantReason, notReason []string
		wantStep              string
		// wantRepair and wantNext are the kinds of the typed repair and next
		// action get_build returns.
		wantRepair genhighbay.TestPreparationRepairKind
		wantNext   genhighbay.TestPreparationNextKind
	}{
		{
			name: "the generated folder cannot be written",
			prepareErr: fmt.Errorf("%w: create staging directory: mkdirat /Users/someone/shop/.highbay-tests/eval/.highbay-gen-abc: no space left on device",
				testwriter.ErrWriteGenerated),
			wantReason: []string{"could not write them into the test writer's working copy", "create staging directory", "no space left on device"},
			notReason:  []string{"Code generation failed", "/Users/someone"},
			wantStep:   stepWriteCopy + ". " + stepPrepareAgain,
			wantRepair: genhighbay.TestPreparationRepairKindWorkingCopy,
			wantNext:   genhighbay.TestPreparationNextKindPrepareAgain,
		},
		{
			name: "the dependencies cannot be downloaded where Highbay runs",
			prepareErr: fmt.Errorf("%w, and its go.mod and go.sum are those of the project's commit %s, so the cause is not in the test writer's changes",
				testwriter.ErrDependencies, strings.Repeat("b", 40)),
			wantReason: []string{"could not prepare the required tests", "dependencies could not be downloaded where Highbay runs", "commit " + strings.Repeat("b", 40)},
			notReason:  []string{"Code generation failed"},
			wantStep:   stepDependencies + ". " + stepPrepareAgain,
			wantRepair: genhighbay.TestPreparationRepairKindDependencyDownload,
			wantNext:   genhighbay.TestPreparationNextKindPrepareAgain,
		},
		{
			name:       "the generator fails before it reaches the module",
			prepareErr: fmt.Errorf("%w: create design evaluator workspace: mkdir /private/var/highbay: permission denied", testwriter.ErrGeneration),
			wantReason: []string{"Code generation failed while starting the design compiler."},
			notReason:  []string{"/private/var"},
			wantStep:   stepPrepareAgain,
			wantRepair: genhighbay.TestPreparationRepairKindNone,
			wantNext:   genhighbay.TestPreparationNextKindPrepareAgain,
		},
		{
			name:       "a failure no case names",
			prepareErr: errors.New("private setup failure in /Users/someone/shop"),
			wantReason: []string{"could not prepare the required tests", "server trace of the test writer's assignment read"},
			notReason:  []string{"Code generation failed", "private setup failure", "/Users/someone"},
			wantStep:   stepPrepareAgain,
			wantRepair: genhighbay.TestPreparationRepairKindNone,
			wantNext:   genhighbay.TestPreparationNextKindPrepareAgain,
		},
		{
			name:       "generation's unconfirmed stop takes precedence over cleanup",
			prepareErr: fmt.Errorf("%w: %w", testwriter.ErrGeneration, errors.Join(stop, kept)),
			wantReason: []string{stopReason},
			notReason:  []string{"Code generation failed", "4242", "/private/kept-preparation"},
			wantStep:   stepConfirmTesterCheckStop,
			wantRepair: genhighbay.TestPreparationRepairKindNone,
			wantNext:   genhighbay.TestPreparationNextKindConfirmStopped,
		},
		{
			name:       "dependency comparison's unconfirmed stop takes precedence over cancellation",
			prepareErr: errors.Join(errors.New("could not load the suite's modules"), stop, kept, context.Canceled),
			cancelWork: true,
			wantReason: []string{stopReason},
			notReason:  []string{"server stopped before", "4242", "/private/kept-preparation"},
			wantStep:   stepConfirmTesterCheckStop,
			wantRepair: genhighbay.TestPreparationRepairKindNone,
			wantNext:   genhighbay.TestPreparationNextKindConfirmStopped,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exporter := tracetest.NewInMemoryExporter()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
			t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
			cp := newBuildControlPlane(t, Options{TracerProvider: provider})
			saveMarkingReadBuild(t, cp, buildableChange(t, cp, "chg"))
			copy := &buildCopyFixture{folder: fixtureTestWriterFolder(t, cp)}
			cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) { return copy, nil }
			var cancelWork context.CancelFunc
			if tc.cancelWork {
				cp.buildStartWithTimeout = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
					work, cancel := context.WithCancel(ctx)
					cancelWork = cancel
					return work, cancel
				}
			}
			copy.prepare = func(context.Context, []designeval.StorySummary) error {
				if tc.cancelWork {
					cancelWork()
				}
				return tc.prepareErr
			}

			outcome, err := cp.GetTestWriterAssignment(asCaller("alice@example.com", CallerTestWriter))
			require.NoError(t, err, "a failed preparation never refuses the marking read")
			failure, ok := outcome.Work.AsCouldNotRun()
			require.True(t, ok)
			for _, want := range tc.wantReason {
				assert.Contains(t, failure.Reason, want)
			}
			for _, not := range tc.notReason {
				assert.NotContains(t, failure.Reason, not)
			}
			assert.LessOrEqual(t, utf8.RuneCountInString(failure.Reason), maxCheckReason)
			assert.Equal(t, tc.wantStep, failure.Step)
			assert.True(t, boundedText(failure.Step, maxCheckStep), "the step fits the contract")
			build := mustStartedBuild(t, cp, asCaller("alice@example.com", CallerUser), "chg")
			persisted, ok := build.TestWriter.Tests.AsCouldNotRun()
			require.True(t, ok)
			assert.Equal(t, failure.Reason, persisted.Reason)
			assert.Equal(t, failure.Step, persisted.Step)
			require.NotNil(t, persisted.Preparation)
			assert.Equal(t, tc.wantRepair, persisted.Preparation.Repair.Kind())
			assert.Equal(t, tc.wantNext, persisted.Preparation.Next.Kind())
			if download, ok := persisted.Preparation.Repair.AsDependencyDownload(); ok {
				assert.Equal(t, &genhighbay.DependencyDownloadCheck{
					Folder: "eval", Command: "GOTOOLCHAIN=local GOWORK=off GOFLAGS= go mod download",
				}, download)
			}
			if copy, ok := persisted.Preparation.Repair.AsWorkingCopy(); ok {
				assert.Equal(t, ".highbay-tests", copy.Folder)
			}
			span := waitForSpan(t, exporter, "highbay.controlplane.get_test_writer_assignment")
			assert.Equal(t, codes.Error, span.Status.Code, "the failure is an error on the read's span")
			require.NotEmpty(t, span.Events)
			var recorded string
			for _, event := range span.Events {
				for _, attr := range event.Attributes {
					if attr.Key == "exception.message" {
						recorded = attr.Value.AsString()
					}
				}
			}
			assert.Equal(t, tc.prepareErr.Error(), recorded, "the trace keeps the cause as it was")
		})
	}
}

// TestBuildStartErrorKeepsUnconfirmedStop preserves the error classification
// for the endpoint when the build-start context also ended.
func TestBuildStartErrorKeepsUnconfirmedStop(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	stop := &procgroup.StopError{PGID: 4242, Err: errors.New("process group 4242 remains")}
	raw := errors.Join(stop, context.Canceled, errors.New("scratch folder could not be closed"))
	assert.ErrorIs(t, buildStartError(ctx, "/private/project", raw), stop)
	assertRefused(t, buildStartError(ctx, "/private/project", context.Canceled), "unavailable")
}

// TestStartBuildRefusalsReachTheHTTPConsumer exercises named preflight
// errors through generated HTTP. Copy inspection refusals have their own test.
func TestStartBuildRefusalsReachTheHTTPConsumer(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"not_repository", "no_commit", "no_test_layout", "git_identity_missing", "working_copy_busy"} {
		t.Run(name, func(t *testing.T) {
			cp := newBuildControlPlane(t, Options{})
			card := buildableChange(t, cp, "chg")
			workspace, _, _ := cp.currentWorkspaceTarget()
			step := ""
			switch name {
			case "not_repository", "no_commit":
				require.NoError(t, os.Rename(filepath.Join(workspace, ".git"), filepath.Join(t.TempDir(), "original.git")))
				if name == "no_commit" {
					productionBuildGit(t, workspace, "init", "--quiet")
					step = "commit the project's files, then try again"
				} else {
					step = "run git init in the project folder and commit its files, then try again"
				}
			case "no_test_layout":
				rel := filepath.Join(scaffold.SuiteDir, "go.mod")
				require.NoError(t, os.Remove(filepath.Join(workspace, rel)))
				productionBuildGit(t, workspace, "commit", "-m", "Remove the test module", "--", rel)
				step = "configure an evaluator with highbay verification set, then build again."
			case "git_identity_missing":
				cp.buildIdentityCheck = func(context.Context, string) error { return testwriter.ErrIdentityMissing }
				step = "configure Git's name and address, then try again"
			case "working_copy_busy":
				cp.workingCopyTurn <- struct{}{}
				defer func() { <-cp.workingCopyTurn }()
				step = "Start the build again when that has ended."
			}
			cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) {
				t.Fatal("a refused preflight opened the working copy")
				return nil, errors.New("unexpected copy")
			}
			server := httptest.NewServer(NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
				return Principal{ID: "alice@example.com", Kind: CallerUser}, nil
			}))
			defer server.Close()
			status, body := httpCall(t, server.URL, "fixture", http.MethodPost, "/build/target", `{"base":{"kind":"no_open_build"},"agreements":[{"change_id":"chg","request_revision":"`+card.RequestRevision+`"}]}`)
			assert.Equal(t, http.StatusConflict, status, body)
			var refusal struct{ Name, Message string }
			require.NoError(t, json.Unmarshal([]byte(body), &refusal))
			assert.Equal(t, name, refusal.Name)
			assert.True(t, strings.HasSuffix(refusal.Message, step), refusal.Message)
			assertNoBuildSaved(t, cp, "chg")
			assert.Empty(t, cp.team.Service.(*teamServiceFixture).calls)
		})
	}
}

// TestStartBuildOwnerPrecedesTheTurn denies another owner even while the owner
// is busy, without saving a build.
func TestStartBuildOwnerPrecedesTheTurn(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	card := buildableChange(t, cp, "chg")
	cp.workingCopyTurn <- struct{}{}
	_, err := addSingleAgreement(cp, asCaller("bob@example.com", CallerUser), &genhighbay.BuildAgreement{ChangeID: "chg", RequestRevision: card.RequestRevision})
	assertRefused(t, err, "forbidden")
	<-cp.workingCopyTurn
	assertNoBuildSaved(t, cp, "chg")
}

// TestStartBuildStoredEvaluatorBypassesWriterPrerequisites starts with only the
// builder even when the test-writer copy prerequisites would fail, checks Git
// identity (which every build needs for its builder copy), and takes both copy
// turns.
func TestStartBuildStoredEvaluatorBypassesWriterPrerequisites(t *testing.T) {
	t.Parallel()
	repo, team, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.Verification = &VerificationConfig{RunsDir: t.TempDir()}
		if opts.BuildCacheDir == "" {
			opts.BuildCacheDir = t.TempDir()
		}
	})
	card := confirmTwoServiceBuild(t, cp, repo, "chg")
	user := asCaller(studioOwner, CallerUser)
	payload := &genhighbay.BuildAgreement{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}
	// An invalid test-writer copy must neither be inspected nor replaced.
	writerFolder := filepath.Join(repo, testwriter.TestsRole.Folder)
	require.NoError(t, os.WriteFile(writerFolder, []byte("keep this file"), 0o600))
	cp.buildIdentityCheck = func(context.Context, string) error {
		return testwriter.ErrIdentityMissing
	}
	_, err := addSingleAgreement(cp, user, payload)
	assertRefused(t, err, "git_identity_missing")
	assertNoBuildSaved(t, cp, "chg")
	cp.buildIdentityCheck = func(context.Context, string) error { return nil }

	cp.builderCopyTurn <- struct{}{}
	_, err = addSingleAgreement(cp, user, payload)
	assertRefused(t, err, "working_copy_busy")
	assert.ErrorContains(t, err, "builder is reading its assignment")
	assertNoBuildSaved(t, cp, "chg")
	<-cp.builderCopyTurn

	cp.workingCopyTurn <- struct{}{}
	_, err = addSingleAgreement(cp, user, payload)
	assertRefused(t, err, "working_copy_busy")
	assert.NotContains(t, err.Error(), "test check")
	assertNoBuildSaved(t, cp, "chg")
	<-cp.workingCopyTurn
	result, err := addSingleAgreement(cp, user, payload)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.WrittenTestProgressKindNotUsed, result.Build.TestWriter.Tests.Kind())
	folders, ok := team.lastRegisteredFolders().(SliceBuilders)
	require.True(t, ok)
	require.Len(t, folders.Builders, 1)
	assert.Empty(t, folders.TestWriterFolder)
	assert.Equal(t, testwriter.SliceBranch(1, "alpha"),
		productionBuildGit(t, folders.Builders[0].Folder, "symbolic-ref", "--short", "HEAD"))
	assert.Equal(t, buildRolesBuilderOnly, mustOpenBuildFile(t, cp).Roles)
	content, err := os.ReadFile(writerFolder)
	require.NoError(t, err)
	assert.Equal(t, "keep this file", string(content))
}

// TestBuildWorkerStartFailureKeepsTheSavedTarget proves a worker launch
// failure leaves setup complete and the same target available for retry.
func TestBuildWorkerStartFailureKeepsTheSavedTarget(t *testing.T) {
	t.Parallel()
	repo, team, cp := newStudioBuildHarness(t)
	card := confirmTwoServiceBuild(t, cp, repo, "chg")
	useStudioTwoServiceGeneration(t, cp)
	team.start = func(context.Context) (*genhighbay.ProjectTeam, error) {
		return nil, genhighbay.MakeTeamUnavailable(errors.New("fixture unavailable"))
	}
	user := asCaller(studioOwner, CallerUser)
	result, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuildSetupStateKindReady, result.Progress.Setup.Progress.Kind())
	_, err = cp.StartBuildWorkers(user, &genhighbay.StartBuildWorkersPayload{TargetID: result.Progress.Target.ID})
	assertRefused(t, err, "unavailable")
	assert.Equal(t, result.Progress, mustStartedBuild(t, cp, user, card.ChangeID).TargetProgress)
	team.start = nil
	restarted, err := cp.StartBuildWorkers(user, &genhighbay.StartBuildWorkersPayload{TargetID: result.Progress.Target.ID})
	require.NoError(t, err)
	assert.Equal(t, result.Progress.Target, restarted.Target)
}

// TestStartBuildOwnsItsAcceptedLifetime drives the read of a saved build
// while the client disconnects or the server stops. The read returns the
// caller's context error, while Close drains accepted preparation. A server
// stop saves no failure, so in both cases the assignment stays unread and a
// later live read, after the restart, receives the material.
func TestStartBuildOwnsItsAcceptedLifetime(t *testing.T) {
	t.Parallel()
	for _, stopServer := range []bool{false, true} {
		t.Run(fmt.Sprint("server_stop=", stopServer), func(t *testing.T) {
			cards := t.TempDir()
			cp := newBuildControlPlane(t, Options{CardsDir: cards})
			saveMarkingReadBuild(t, cp, buildableChange(t, cp, "chg"))
			entered := make(chan context.Context, 1)
			release := make(chan struct{})
			copy := &buildCopyFixture{folder: fixtureTestWriterFolder(t, cp), prepare: func(ctx context.Context, _ []designeval.StorySummary) error {
				entered <- ctx
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-release:
					return nil
				case <-time.After(3 * time.Second):
					return errors.New("fixture generation was not released")
				}
			}}
			cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) { return copy, nil }

			writer := asCaller("alice@example.com", CallerTestWriter)
			request, disconnect := context.WithCancel(writer)
			defer disconnect()
			type outcome struct {
				result *genhighbay.TestWriterAssignmentOutcome
				err    error
			}
			finished := make(chan outcome, 1)
			go func() {
				result, err := cp.GetTestWriterAssignment(request)
				finished <- outcome{result: result, err: err}
			}()
			var accepted context.Context
			select {
			case accepted = <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("read did not reach generation")
			}
			disconnect()
			assert.NoError(t, accepted.Err(), "client disconnection does not cancel accepted generation")
			if stopServer {
				require.NoError(t, cp.Close())
			} else {
				close(release)
			}
			select {
			case got := <-finished:
				require.ErrorIs(t, got.err, context.Canceled)
				assert.Nil(t, got.result)
			case <-time.After(3 * time.Second):
				t.Fatal("accepted read did not drain")
			}
			if stopServer {
				cp = newBuildControlPlane(t, Options{CardsDir: cards, WorkspaceDir: cp.currentWorkspaceDir()})
			}
			unread := mustOpenBuildFile(t, cp)
			assert.Equal(t, testsAssigned, unread.TestWriter.State)
			assert.False(t, unread.TestWriter.Read)
			assert.False(t, unread.TestWriter.OutcomeRead)
			assert.True(t, unread.TestWriter.CheckedAt.IsZero(), "nothing failed")
			recovered, err := cp.GetTestWriterAssignment(writer)
			require.NoError(t, err)
			assert.Equal(t, genhighbay.TestWriterWorkKindAssigned, recovered.Work.Kind())
		})
	}
}

// TestStartBuildDeadlineBoundaries advances virtual time one nanosecond below,
// at and above the production five-minute deadline. Real filesystem effects and
// the ordinary context timer still run; no real deadline sleep occurs.
func TestStartBuildDeadlineBoundaries(t *testing.T) {
	t.Parallel()
	for _, elapsed := range []time.Duration{defaultBuildStartTimeout - time.Nanosecond, defaultBuildStartTimeout, defaultBuildStartTimeout + time.Nanosecond} {
		t.Run(elapsed.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cp := newBuildControlPlane(t, Options{})
				cp.buildStartWithTimeout = func(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
					assert.Equal(t, 5*time.Minute, limit)
					return context.WithTimeout(ctx, limit)
				}
				saveMarkingReadBuild(t, cp, buildableChange(t, cp, "chg"))
				copy := &buildCopyFixture{folder: fixtureTestWriterFolder(t, cp)}
				cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) { return copy, nil }
				copy.prepare = func(ctx context.Context, _ []designeval.StorySummary) error {
					time.Sleep(elapsed)
					synctest.Wait()
					if ctx.Err() != nil {
						// A real subprocess may return an opaque exit error. The
						// phase context, rather than that error, owns the reason.
						return errors.New("generation exited")
					}
					return nil
				}

				outcome, err := cp.GetTestWriterAssignment(asCaller("alice@example.com", CallerTestWriter))
				require.NoError(t, err)
				if elapsed < defaultBuildStartTimeout {
					assert.Equal(t, genhighbay.TestWriterWorkKindAssigned, outcome.Work.Kind())
					return
				}
				failure, ok := outcome.Work.AsCouldNotRun()
				require.True(t, ok)
				assert.Equal(t, "The time limit for reading the test writer's assignment ended before the required tests could be prepared.", failure.Reason)
			})
		})
	}
	// A phase that ends before saving is a retryable refusal and leaves nothing.
	cp := newBuildControlPlane(t, Options{})
	cp.buildStartWithTimeout = func(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
		assert.Equal(t, 5*time.Minute, limit)
		ended, cancel := context.WithCancel(ctx)
		cancel()
		return ended, cancel
	}
	card := buildableChange(t, cp, "chg")
	_, err := addSingleAgreement(cp, asCaller("alice@example.com", CallerUser), &genhighbay.BuildAgreement{ChangeID: "chg", RequestRevision: card.RequestRevision})
	assertRefused(t, err, "unavailable")
	assertNoBuildSaved(t, cp, "chg")
}
