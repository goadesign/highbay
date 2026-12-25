// This file tests builds: who may start one and at which revision, what the
// builder's and the test writer's assignments carry and record, the test
// writer's report, and the strict decoding of saved builds.
package controlplane

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/scaffold"
	"github.com/goadesign/highbay/internal/testwriter"
)

// TestStartBuildRefusesUnconfirmedAndStaleRevisions refuses an unknown change,
// another owner's change, an unconfirmed change and a revision that is not in
// force before saving a build.
func TestStartBuildRefusesUnconfirmedAndStaleRevisions(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	user := asCaller("alice@example.com", CallerUser)
	proposed := saveProposedCardFixture(t, cp, "alice@example.com", "chg", "Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant."))
	proposed = attachBuildSnapshot(t, cp, "chg")
	cases := []struct {
		name     string
		ctx      context.Context
		changeID string
		revision string
		refusal  string
	}{
		{name: "unknown change", ctx: user, changeID: "missing", revision: proposed.RequestRevision, refusal: "not_found"},
		{name: "not confirmed", ctx: user, changeID: "chg", revision: proposed.RequestRevision, refusal: "conflict"},
		{name: "not confirmed, no revision", ctx: user, changeID: "chg", revision: "", refusal: "conflict"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := addSingleAgreement(cp, tc.ctx, &genhighbay.BuildAgreement{ChangeID: tc.changeID, RequestRevision: tc.revision})
			assertRefused(t, err, tc.refusal)
			assertNoBuildSaved(t, cp, tc.changeID)
		})
	}

	confirmed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: proposed.RequestRevision, Answers: map[string]string{}, Examples: proposed.Examples,
	})
	require.NoError(t, err)
	require.NotEqual(t, proposed.RequestRevision, confirmed.RequestRevision, "confirming mints the revision in force")
	refused := []struct {
		name     string
		ctx      context.Context
		revision string
		refusal  string
	}{
		{name: "earlier revision", ctx: user, revision: proposed.RequestRevision, refusal: "conflict"},
		{name: "made-up revision", ctx: user, revision: strings.Repeat("0", 64), refusal: "conflict"},
		{name: "another owner", ctx: asCaller("bob@example.com", CallerUser), revision: confirmed.RequestRevision, refusal: "forbidden"},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			_, err := addSingleAgreement(cp, tc.ctx, &genhighbay.BuildAgreement{ChangeID: "chg", RequestRevision: tc.revision})
			assertRefused(t, err, tc.refusal)
			assertNoBuildSaved(t, cp, "chg")
		})
	}

}

// TestAddingAnAgreedRevisionReassignsTheOpenBuild reads both assignments,
// agrees to a reviewed revision that adds an example, and adds it to the same
// numbered build. Retrying Add after the Builder reads the new assignment
// preserves the read.
func TestAddingAnAgreedRevisionReassignsTheOpenBuild(t *testing.T) {
	t.Parallel()
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.Team.Owner = "alice@example.com"
	})
	user := asCaller("alice@example.com", CallerUser)
	guide := asCaller("alice@example.com", CallerGuide)
	skeptic := asCaller("alice@example.com", CallerSkeptic)
	builder := asCaller("alice@example.com", CallerBuilder)
	tests := asCaller("alice@example.com", CallerTestWriter)
	first := confirmTwoServiceBuild(t, cp, repo, "chg")
	opened, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{ChangeID: "chg", RequestRevision: first.RequestRevision})
	require.NoError(t, err)

	full, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	assert.Equal(t, first.RequestRevision, full.RequestRevision)
	assert.True(t, full.InForce)
	assert.True(t, full.Read)
	assert.Equal(t, genhighbay.AcceptedTestSnapshotKindNotYetAccepted, full.WrittenTests.Kind())
	assert.Equal(t, filepath.Join(cp.activeWorkspaceDir, testwriter.BuilderRole.Folder), full.WorkingFolder)
	require.NotNil(t, full.ServiceKey)
	assert.Equal(t, "alpha", *full.ServiceKey)
	build := mustStartedBuild(t, cp, user, "chg")
	assert.True(t, build.Builder.Read, "reading in full records the builder's read")
	assert.False(t, build.TestWriter.Read, "the builder's read is not the test writer's")
	_, err = getTestWriterOutcome(cp, tests)
	require.NoError(t, err)
	// The report wakes the report checker, whose check waits until released.
	release := make(chan struct{})
	checked := &buildCopyFixture{folder: fixtureTestWriterFolder(t, cp), check: func(context.Context, []designeval.StorySummary) (testwriter.Verdict, error) {
		<-release
		return testwriter.Verdict{Findings: []testwriter.Finding{{Kind: testwriter.FindingBuild, Message: "RefundOverLimit is not implemented"}}}, nil
	}}
	cp.buildCopyFactory = func(context.Context, string, scaffold.Layout) (buildCopy, error) { return checked, nil }
	_, err = cp.ReportTestsFinished(tests, &genhighbay.ReportTestsFinishedPayload{ChangeID: "chg", RequestRevision: first.RequestRevision, CoverageStatements: []*genhighbay.TestCoverageStatement{}})
	require.NoError(t, err)
	build = mustStartedBuild(t, cp, user, "chg")
	assert.True(t, build.TestWriter.Read)
	assert.Equal(t, genhighbay.WrittenTestProgressKindReported, build.TestWriter.Tests.Kind())
	close(release)
	waitForTests(t, cp, genhighbay.WrittenTestProgressKindNeedsChanges)

	// The Architect adds an example to the design and proposes it, the
	// Skeptic reviews that proposal, and the owner agrees to it.
	files := studioTwoServiceModule(t)
	const stories = "design/stories/flows.go"
	const basicPing = "\t\tExample(\"basic_ping\""
	require.Contains(t, files[stories], basicPing)
	files[stories] = strings.Replace(files[stories], basicPing, `		Example("second_ping", "A second ping succeeds", func() {
			Input("hello again")
			Expect("Alpha recorded the second item")
			Kind("deterministic")
		})
`+basicPing, 1)
	writeWorkspaceFiles(t, filepath.Join(repo, draftFolderName), files)
	refresh := mustRefreshStory(t, cp, guide)
	analysis := studioCP1RevisionAnalysis(first.Examples)
	analysis.Summary = "Record a second ping."
	analysis.Examples = append(analysis.Examples, &genhighbay.CP1RevisionAnalysisExample{
		Scenario: "A second ping succeeds", InputSummary: "hello again",
		ExpectedOutcome: "Alpha recorded the second item", VerificationKind: "deterministic",
	})
	revised, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: "chg", RequestRevision: first.RequestRevision, Prompt: first.Prompt,
		RevisionNote: analysis.Summary, StoryRefreshOpID: refresh.OpID, Analysis: analysis,
	})
	require.NoError(t, err)
	proposal := revised.ProposedRevision
	require.NotNil(t, proposal)
	_, err = submitDesignReviewFixture(t, cp, skeptic, &genhighbay.SubmitDesignReviewPayload{
		ChangeID: "chg", ReviewedRevision: proposal.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)
	second, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: proposal.RequestRevision, Answers: map[string]string{},
		Examples: proposal.Examples,
	})
	require.NoError(t, err)
	require.NotEqual(t, first.RequestRevision, second.RequestRevision)
	require.Len(t, second.Examples, len(first.Examples)+1)
	build = mustStartedBuild(t, cp, user, "chg")
	assert.Equal(t, first.RequestRevision, build.RequestRevision, "nothing changes the build automatically")
	assert.False(t, build.InForce, "the build read says the build is for an earlier revision")
	base := genhighbay.NewActiveBuildStateCurrentTarget(&genhighbay.ActiveBuildStateBranchCurrentTarget{TargetID: opened.Progress.Target.ID})
	_, err = cp.AddToBuild(user, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: "chg", RequestRevision: first.RequestRevision}}, Base: base,
	})
	assertRefused(t, err, "conflict")

	add := &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: "chg", RequestRevision: second.RequestRevision}}, Base: base,
	}
	target, err := cp.AddToBuild(user, add)
	require.NoError(t, err)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		workspace, err := cp.GetWorkspace(user)
		if !assert.NoError(c, err) || !assert.NotNil(c, workspace.OpenBuild) {
			return
		}
		assert.Equal(c, target.Target, workspace.OpenBuild.TargetProgress.Target)
		assert.Equal(c, genhighbay.BuildSetupStateKindReady, workspace.OpenBuild.TargetProgress.Setup.Progress.Kind())
	}, time.Minute, 100*time.Millisecond)
	updated := mustStartedBuild(t, cp, user, "chg")
	assert.Equal(t, opened.Build.StartedAt, updated.StartedAt)
	assert.Equal(t, second.RequestRevision, updated.RequestRevision)
	assert.True(t, updated.InForce)
	assert.False(t, updated.Builder.Read)
	assert.False(t, updated.TestWriter.Read)
	assert.Equal(t, genhighbay.WrittenTestProgressKindAssigned, updated.TestWriter.Tests.Kind())
	_, err = getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	again, err := cp.AddToBuild(user, add)
	require.NoError(t, err)
	assert.Equal(t, target.Target, again.Target)
	assert.True(t, mustStartedBuild(t, cp, user, "chg").Builder.Read)
}

// TestAssignmentsSayWhetherTheirBuildIsInForce reads each role's assignment,
// listed and in full, and the test writer's report result, while the build is
// for the revision in force and after the user confirms another revision, and
// checks that each reports the same in_force as the build read.
func TestAssignmentsSayWhetherTheirBuildIsInForce(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	checked := make(chan struct{}, 2)
	copy := &buildCopyFixture{
		folder: fixtureTestWriterFolder(t, cp),
		check: func(context.Context, []designeval.StorySummary) (testwriter.Verdict, error) {
			checked <- struct{}{}
			return testwriter.Verdict{
				Findings: []testwriter.Finding{{Kind: testwriter.FindingBuild, Message: "need one more test"}},
			}, nil
		},
	}
	cp.buildCopyFactory = func(context.Context, string, scaffold.Layout) (buildCopy, error) { return copy, nil }
	user := asCaller("alice@example.com", CallerUser)
	builder := asCaller("alice@example.com", CallerBuilder)
	tests := asCaller("alice@example.com", CallerTestWriter)
	first := buildableChange(t, cp, "chg")
	build := saveAssignedBuildFixture(t, cp, first)
	_, err := testwriter.MakeCopy(t.Context(), cp.currentWorkspaceDir(), testwriter.TestsRole,
		testwriter.TestsRole.Branch(build.Number), build.Base)
	require.NoError(t, err)
	makeBuildFixtureBuilderCopy(t, cp)
	// The work read waits when its outcome is no_work; keep that bound short
	// here, above any plausible first-derivation time on a busy runner.
	cp.assignmentWait, cp.assignmentPoll = 400*time.Millisecond, 20*time.Millisecond
	reads := []struct {
		name string
		read func() (bool, error)
	}{
		{name: "builder full read", read: func() (bool, error) {
			full, err := getBuilderMaterial(cp, builder)
			if err != nil {
				return false, err
			}
			return full.InForce, nil
		}},
		{name: "test writer work read", read: func() (bool, error) {
			outcome, err := getTestWriterOutcome(cp, tests)
			if err != nil {
				return false, err
			}
			if outcome.Work.Kind() != genhighbay.TestWriterWorkKindAssigned {
				return false, nil
			}
			assigned, _ := outcome.Work.AsAssigned()
			return assigned.Assignment.InForce, nil
		}},
		{name: "test writer full read", read: func() (bool, error) {
			full, err := getTestWriterMaterial(cp, tests)
			if err != nil {
				return false, err
			}
			return full.InForce, nil
		}},
		{name: "test writer report", read: func() (bool, error) {
			_, err := cp.ReportTestsFinished(tests, &genhighbay.ReportTestsFinishedPayload{ChangeID: "chg", RequestRevision: first.RequestRevision, CoverageStatements: []*genhighbay.TestCoverageStatement{}})
			if err != nil {
				return false, err
			}
			<-checked
			// Wait for the report checker to release workingCopyTurn after record.
			cp.workingCopyTurn <- struct{}{}
			<-cp.workingCopyTurn
			return mustStartedBuild(t, cp, user, "chg").InForce, nil
		}},
	}
	check := func(want bool) {
		t.Helper()
		assert.Equal(t, want, mustStartedBuild(t, cp, user, "chg").InForce, "the build read")
		for _, r := range reads {
			got, err := r.read()
			if assert.NoError(t, err, r.name) {
				assert.Equal(t, want, got, r.name)
			}
		}
	}
	check(true)
	_, err = cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: "chg", RequestRevision: first.RequestRevision, Answers: map[string]string{},
		Examples: append(first.Examples, &genhighbay.AcceptanceExample{
			ID: "check_02", Scenario: "Refund over the limit", InputSummary: "Order total $50.01",
			ExpectedOutcome: "Waits for a manager", VerificationKind: "deterministic",
		}),
	})
	require.NoError(t, err)
	check(false)
}

// TestStartBuildChecksTheChangeAgainAfterPreparing advances the agreed
// revision after admission and before generation, while the old snapshot
// remains usable. The under-lock save check must detect the newer revision.
func TestStartBuildChecksTheChangeAgainAfterPreparing(t *testing.T) {
	t.Parallel()
	for _, status := range []string{StatusNeedsConfirmation, StatusConfirmed} {
		t.Run(status, func(t *testing.T) {
			repo, team, cp := newStudioBuildHarness(t)
			card := confirmTwoServiceBuild(t, cp, repo, "chg")
			cp.buildIdentityCheck = func(context.Context, string) error {
				revised := loadMetadataRecord(t, cp, card.ChangeID)
				revised.card.Status = status
				revised.card.Prompt = "Record the new limit."
				revision, err := computeCanonicalRevisionWithDeps(
					revised.card, revised.owner, revised.designCommit, revised.designDeps,
				)
				require.NoError(t, err)
				require.NotEqual(t, card.RequestRevision, revision)
				revised.card.RequestRevision = revision
				saveMetadataRecord(t, cp, revised)
				return nil
			}
			_, err := addSingleAgreement(cp, asCaller(studioOwner, CallerUser), &genhighbay.BuildAgreement{
				ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
			})
			assertRefused(t, err, "conflict")
			assert.Nil(t, team.lastRegisteredFolders(), "a second-check refusal registers no role")
			assertNoBuildSaved(t, cp, card.ChangeID)
			assert.Empty(t, productionBuildGit(t, repo, "for-each-ref", "refs/heads/highbay/"))
		})
	}
}

// TestTestAssignmentKeepsTheStoryAgreedAtTheBuiltRevision builds a change
// whose Story has one finished and one unfinished flow, revises the change
// to another Story, and checks that the test writer's assignment still
// carries the agreed Story and one required test per finished flow, named as
// the generator names them.
func TestTestAssignmentKeepsTheStoryAgreedAtTheBuiltRevision(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	user := asCaller("alice@example.com", CallerUser)
	tests := asCaller("alice@example.com", CallerTestWriter)
	agreed := refundStory("Refund over the limit")
	card := saveBuildStoryCard(t, cp, "chg", StatusConfirmed, agreed)
	saveMarkingReadBuild(t, cp, card)

	revised := refundStory("Refund over the new limit")
	revised[0].Flows = append(revised[0].Flows, designeval.StoryFlow{Key: "store-credit", Title: "Store credit", Complete: true})
	saveBuildStoryCard(t, cp, "chg", StatusNeedsConfirmation, revised)

	assignment, err := getTestWriterMaterial(cp, tests)
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, assignment.RequestRevision)
	assert.Equal(t, storySummaryItems(agreed), assignment.Stories, "the Story as agreed at the built revision")
	assert.Equal(t, []*genhighbay.RequiredTest{{
		Story: "Refunds", FlowKey: "refund-over-limit", Scenario: "refund_over_limit", Hook: "RefundOverLimit",
		TouchingAgreements: []*genhighbay.BuildAgreement{},
	}}, assignment.RequiredTests, "one test per finished flow, named by the generator's rule")
	assert.NotEmpty(t, assignment.WorkingFolder, "the build has its own test-writer project folder")
	assert.True(t, assignment.Progress.Read)
	build := mustStartedBuild(t, cp, user, "chg")
	assert.False(t, build.InForce, "a revision awaiting confirmation leaves the build for an earlier revision")
	assert.Equal(t, assignment.RequiredTests, build.RequiredTests, "the build read retains the saved required tests after the card changes")
}

// TestStartBuildRefusesAStoryWhoseTestsCannotBeNamed refuses a Story with two
// finished flows that the generator would give the same test name, and saves
// nothing.
func TestStartBuildRefusesAStoryWhoseTestsCannotBeNamed(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	stories := refundStory("Refund over the limit")
	stories[0].Flows = append(stories[0].Flows, designeval.StoryFlow{Key: "refund_over_limit", Title: "Same name", Complete: true})
	card := saveBuildStoryCard(t, cp, "chg", StatusConfirmed, stories)
	_, err := addSingleAgreement(cp, asCaller("alice@example.com", CallerUser), &genhighbay.BuildAgreement{ChangeID: "chg", RequestRevision: card.RequestRevision})
	assertRefused(t, err, "unprocessable")
	assert.ErrorContains(t, err, "refund_over_limit")
	assertNoBuildSaved(t, cp, "chg")
}

// TestReportForAnotherRevisionIsRefused records a report at the build's
// revision and refuses one for another revision, or for a change that has no
// build, leaving the saved build byte for byte as it was.
func TestReportForAnotherRevisionIsRefused(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	user := asCaller("alice@example.com", CallerUser)
	tests := asCaller("alice@example.com", CallerTestWriter)
	card := buildableChange(t, cp, "chg")
	buildableChange(t, cp, "unbuilt")
	saveAssignedBuildFixture(t, cp, card)
	_, err := getTestWriterOutcome(cp, tests)
	require.NoError(t, err)
	before := readBuildFile(t, cp, "chg")
	cases := []struct {
		name     string
		changeID string
		revision string
		refusal  string
	}{
		{name: "another revision", changeID: "chg", revision: strings.Repeat("0", 64), refusal: "conflict"},
		{name: "a change without a build", changeID: "unbuilt", revision: card.RequestRevision, refusal: "not_found"},
		{name: "another owner", changeID: "chg", revision: card.RequestRevision, refusal: "forbidden"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := tests
			if tc.refusal == "forbidden" {
				ctx = asCaller("bob@example.com", CallerTestWriter)
			}
			_, err := cp.ReportTestsFinished(ctx, &genhighbay.ReportTestsFinishedPayload{ChangeID: tc.changeID, RequestRevision: tc.revision, CoverageStatements: []*genhighbay.TestCoverageStatement{}})
			assertRefused(t, err, tc.refusal)
			assert.Equal(t, before, readBuildFile(t, cp, "chg"), "a refused report changes nothing")
		})
	}
	for report := 1; report <= 2; report++ {
		reported, err := cp.ReportTestsFinished(tests, &genhighbay.ReportTestsFinishedPayload{ChangeID: "chg", RequestRevision: card.RequestRevision, CoverageStatements: []*genhighbay.TestCoverageStatement{}})
		require.NoError(t, err)
		assert.Equal(t, genhighbay.TestWriterWorkKindReported, reported.Work.Kind())
		reportedWork, _ := reported.Work.AsReported()
		assert.Equal(t, report, reportedWork.Report, "every report is counted, even when already reported")
		saved := mustStartedBuild(t, cp, user, "chg").TestWriter
		assert.Equal(t, genhighbay.WrittenTestProgressKindReported, saved.Tests.Kind(), "the report is saved")
		assert.Equal(t, report, saved.Report)
	}
}

// TestAssignmentsListOnlyTheCallersOwnChanges lists only the project's open
// build and gives another owner's agents none of it.
func TestAssignmentsListOnlyTheCallersOwnChanges(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	// The other owner's read returns the waiting no-work outcome; keep
	// its bound short, above any plausible first-derivation time.
	cp.assignmentWait, cp.assignmentPoll = 400*time.Millisecond, 20*time.Millisecond
	user := asCaller("alice@example.com", CallerUser)
	older := buildableChange(t, cp, "older")
	newer := buildableChange(t, cp, "newer")
	saveAssignedBuildFixture(t, cp, older)
	_, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{ChangeID: "newer", RequestRevision: newer.RequestRevision})
	var refusal *genhighbay.BuildTargetChanged
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, "target_changed", refusal.Name)

	makeBuildFixtureBuilderCopy(t, cp)
	builderWork, err := getBuilderMaterial(cp, asCaller("alice@example.com", CallerBuilder))
	require.NoError(t, err)
	assert.Equal(t, "older", builderWork.ChangeID)
	tests, err := getTestWriterOutcome(cp, asCaller("alice@example.com", CallerTestWriter))
	require.NoError(t, err)
	assigned, ok := tests.Work.AsAssigned()
	require.True(t, ok, "alice's test writer has the older build's work, got %q", tests.Work.Kind())
	assert.Equal(t, "older", assigned.Assignment.ChangeID)

	otherBuilder := asCaller("bob@example.com", CallerBuilder)
	otherTests := asCaller("bob@example.com", CallerTestWriter)
	none, err := builderStateForTest(cp, otherBuilder)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuilderWorkKindNoWork, none.kind)
	noTests, err := getTestWriterOutcome(cp, otherTests)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindNoWork, noTests.Work.Kind(), "another owner's builds are not bob's test work")
}

// TestBuildFileDecode reads saved build records through GetBuild, the read
// every caller uses. It checks that each Tester outcome a later check writes,
// and a record carrying fields a later build removed, reach the build view and
// the Tester's work as saved, and that the read refuses a damaged record for
// that damage's own reason.
func TestBuildFileDecode(t *testing.T) {
	t.Parallel()
	const changeID = "chg"
	user := asCaller("alice@example.com", CallerUser)
	writer := asCaller("alice@example.com", CallerTestWriter)
	at := time.Date(2026, 11, 13, 9, 30, 0, 0, time.UTC)
	commit := strings.Repeat("c", 40)
	needsChanges := testWriterAssignment{
		State: testsNeedChanges, Findings: []string{"RefundOverLimit is not implemented"}, CheckedAt: at,
	}
	couldNotRun := testWriterAssignment{
		State: testsCouldNotRun, Reason: "git could not write the tests branch",
		Step: "Free disk space, then report again.", CheckedAt: at,
	}
	atLimit := couldNotRun
	atLimit.Reason, atLimit.Step = strings.Repeat("é", maxCheckReason), strings.Repeat("s", maxCheckStep)
	assigned := testWriterAssignment{State: testsAssigned}

	// Each case saves its own build, then edit, when set, rewrites the saved
	// record as an earlier Highbay version left it.
	cases := []struct {
		name    string
		writer  testWriterAssignment
		report  int
		atStart bool
		edit    func(map[string]any) map[string]any
	}{
		{name: "removed top-level field ignored", writer: assigned, edit: func(f map[string]any) map[string]any {
			f["extra"] = true
			return f
		}},
		{name: "removed assignment field ignored", writer: assigned, edit: func(f map[string]any) map[string]any {
			f["builder"].(map[string]any)["extra"] = true
			return f
		}},
		{name: "removed builder state field ignored", writer: assigned, edit: func(f map[string]any) map[string]any {
			f["builder"].(map[string]any)["state"] = "assigned"
			return f
		}},
		{name: "reported with counted reports", writer: testWriterAssignment{State: testsReported}, report: 3},
		{name: "needs changes", writer: needsChanges, report: 1},
		// A verdict saved before any report was counted keeps report 0.
		{name: "a verdict given as the build started", writer: needsChanges, atStart: true},
		{name: "accepted", writer: testWriterAssignment{
			State: testsAccepted, Commit: commit, CheckedAt: at,
		}, report: 1},
		{name: "could not run", writer: couldNotRun, report: 1},
		{name: "could not run, reason at its limit", writer: atLimit, report: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cp := newBuildControlPlane(t, Options{})
			card := buildableChange(t, cp, changeID)
			saved := saveAssignedBuildFixture(t, cp, card)
			saved.TestWriter, saved.ReportNumber = tc.writer, tc.report
			if tc.atStart {
				saved.TestWriter.CheckedAt = saved.StartedAt
			}
			cp.mu.Lock()
			err := cp.cards.saveOpenBuild(saved)
			cp.mu.Unlock()
			require.NoError(t, err)
			if tc.edit != nil {
				editBuildFile(t, cp, changeID, tc.edit)
			}

			progress := mustStartedBuild(t, cp, user, changeID).TestWriter
			assert.Equal(t, saved.ReportNumber, progress.Report)
			assert.Equal(t, saved.TestWriter.State, string(progress.Tests.Kind()))
			outcome := testWriterOutcome(t, cp, writer)
			checkedAt := saved.TestWriter.CheckedAt.Format(time.RFC3339Nano)
			switch saved.TestWriter.State {
			case testsAssigned:
				assigned, ok := outcome.Work.AsAssigned()
				require.True(t, ok)
				assert.Equal(t, card.RequestRevision, assigned.Assignment.RequestRevision)
				assert.Empty(t, assigned.Assignment.Findings)
			case testsReported:
				reported, ok := outcome.Work.AsReported()
				require.True(t, ok)
				assert.Equal(t, &genhighbay.TestWriterReported{
					ChangeID: changeID, RequestRevision: card.RequestRevision, Report: saved.ReportNumber,
				}, reported)
			case testsNeedChanges:
				needs, ok := progress.Tests.AsNeedsChanges()
				require.True(t, ok)
				assert.Equal(t, &genhighbay.TestsNeedChanges{
					FindingCount: len(saved.TestWriter.Findings), CheckedAt: checkedAt,
				}, needs)
				findings, ok := outcome.Work.AsFindings()
				require.True(t, ok)
				assert.Equal(t, card.RequestRevision, findings.Assignment.RequestRevision)
				assert.Equal(t, saved.ReportNumber, findings.Assignment.Progress.Report)
				assert.Equal(t, saved.TestWriter.Findings, findings.Assignment.Findings)
			case testsAccepted:
				accepted, ok := progress.Tests.AsAccepted()
				require.True(t, ok)
				assert.Equal(t, &genhighbay.TestsAccepted{
					Commit: saved.TestWriter.Commit, CheckedAt: checkedAt, NotJudged: testsNotJudged,
				}, accepted)
				result, ok := outcome.Work.AsAccepted()
				require.True(t, ok)
				assert.Equal(t, &genhighbay.TestWriterAccepted{
					ChangeID: changeID, RequestRevision: card.RequestRevision, Report: saved.ReportNumber,
					Commit: saved.TestWriter.Commit, CheckedAt: checkedAt,
				}, result)
			case testsCouldNotRun:
				stopped, ok := progress.Tests.AsCouldNotRun()
				require.True(t, ok)
				assert.Equal(t, &genhighbay.TestsCouldNotRun{
					Reason: saved.TestWriter.Reason, Step: saved.TestWriter.Step, CheckedAt: checkedAt,
				}, stopped)
				result, ok := outcome.Work.AsCouldNotRun()
				require.True(t, ok)
				assert.Equal(t, &genhighbay.TestWriterCouldNotRun{
					ChangeID: changeID, RequestRevision: card.RequestRevision, Report: saved.ReportNumber,
					Reason: saved.TestWriter.Reason, Step: saved.TestWriter.Step, CheckedAt: checkedAt,
				}, result)
			}
		})
	}

	// Each refusal damages one rule of an otherwise valid saved record, so a
	// case passes only when GetBuild validates what it decoded and refuses it
	// for that rule's own reason. The cases rewrite one store's record in turn.
	verdictAt, finding := at.Format(time.RFC3339), needsChanges.Findings
	refusals := []struct {
		name, refusal string
		edit          func(map[string]any) map[string]any
	}{
		{name: "unknown test writer state", edit: func(f map[string]any) map[string]any {
			f["test_writer"].(map[string]any)["state"] = "approved"
			return f
		}, refusal: "unknown test-writer state"},
		{name: "needs changes without findings", edit: savedTestWriter(map[string]any{
			"state": "needs_changes", "findings": []string{}, "checked_at": verdictAt,
		}), refusal: "do not match its state"},
		{name: "assigned with a commit", edit: savedTestWriter(map[string]any{"state": "assigned", "commit": commit}),
			refusal: "do not match its state"},
		{name: "accepted without a commit", edit: savedTestWriter(map[string]any{"state": "accepted", "checked_at": verdictAt}),
			refusal: "do not match its state"},
		{name: "not used is never saved", edit: savedTestWriter(map[string]any{"state": "not_used"}),
			refusal: "unknown test-writer state"},
		{name: "needs changes with a commit", edit: savedTestWriter(map[string]any{
			"state": "needs_changes", "findings": finding, "commit": commit, "checked_at": verdictAt,
		}), refusal: "do not match its state"},
		{name: "needs changes with a reason", edit: savedTestWriter(map[string]any{
			"state": "needs_changes", "findings": finding, "reason": "git failed", "checked_at": verdictAt,
		}), refusal: "do not match its state"},
		{name: "accepted with findings", edit: savedTestWriter(map[string]any{
			"state": "accepted", "commit": commit, "findings": finding, "checked_at": verdictAt,
		}), refusal: "do not match its state"},
		{name: "accepted with a step", edit: savedTestWriter(map[string]any{
			"state": "accepted", "commit": commit, "step": "Report again.", "checked_at": verdictAt,
		}), refusal: "do not match its state"},
		{name: "could not run with findings", edit: savedTestWriter(map[string]any{
			"state": "could_not_run", "reason": "git failed", "step": "Report again.", "findings": finding,
			"checked_at": verdictAt,
		}), refusal: "do not match its state"},
		{name: "could not run with a commit", edit: savedTestWriter(map[string]any{
			"state": "could_not_run", "reason": "git failed", "step": "Report again.", "commit": commit,
			"checked_at": verdictAt,
		}), refusal: "do not match its state"},
		{name: "could not run, reason over its limit", edit: savedTestWriter(map[string]any{
			"state": "could_not_run", "reason": strings.Repeat("é", maxCheckReason+1), "step": "Report again.",
			"checked_at": verdictAt,
		}), refusal: "do not match its state"},
		{name: "could not run, step over its limit", edit: savedTestWriter(map[string]any{
			"state": "could_not_run", "reason": "git failed", "step": strings.Repeat("s", maxCheckStep+1),
			"checked_at": verdictAt,
		}), refusal: "do not match its state"},
		{name: "could not run without a step", edit: savedTestWriter(map[string]any{
			"state": "could_not_run", "reason": "git failed", "checked_at": verdictAt,
		}), refusal: "do not match its state"},
		{name: "needs changes without its time", edit: savedTestWriter(map[string]any{
			"state": "needs_changes", "findings": finding,
		}), refusal: "verdict time"},
		{name: "accepted without its time", edit: savedTestWriter(map[string]any{"state": "accepted", "commit": commit}),
			refusal: "verdict time"},
		{name: "could not run without its time", edit: savedTestWriter(map[string]any{
			"state": "could_not_run", "reason": "git failed", "step": "Report again.",
		}), refusal: "verdict time"},
		{name: "assigned with a verdict time", edit: savedTestWriter(map[string]any{"state": "assigned", "checked_at": verdictAt}),
			refusal: "verdict time"},
		{name: "reported with a reason", edit: savedTestWriter(map[string]any{"state": "reported", "reason": "git failed"}),
			refusal: "do not match its state"},
		{name: "assigned with a counted report", edit: func(f map[string]any) map[string]any {
			f["report_number"] = 3
			return f
		}, refusal: "report number does not match"},
		{name: "reported without a counted report", edit: func(f map[string]any) map[string]any {
			f["test_writer"].(map[string]any)["state"] = "reported"
			return f
		}, refusal: "report number does not match"},
		// Needs changes accepts any counted report, so only the negative
		// number refuses this record.
		{name: "negative report number", edit: func(f map[string]any) map[string]any {
			f = savedTestWriter(map[string]any{"state": "needs_changes", "findings": finding, "checked_at": verdictAt})(f)
			f["report_number"] = -1
			return f
		}, refusal: "negative report number"},
	}
	refusing := newBuildControlPlane(t, Options{})
	saveAssignedBuildFixture(t, refusing, buildableChange(t, refusing, changeID))
	baseline := readBuildFile(t, refusing, changeID)
	record := filepath.Join(refusing.cards.dir, openBuildRecordFile)
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(record, editCurrentBuildJSON(t, baseline, tc.edit), 0o600))
			_, err := refusing.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: changeID})
			assert.ErrorContains(t, err, tc.refusal)
		})
	}

	t.Run("another change's build", func(t *testing.T) {
		cp := newBuildControlPlane(t, Options{})
		buildableChange(t, cp, changeID)
		other := buildableChange(t, cp, "other")
		saveAssignedBuildFixture(t, cp, other)
		read, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: changeID})
		require.NoError(t, err)
		assert.Equal(t, genhighbay.ChangeBuildStateKindNotStarted, read.Build.Kind())
	})

	t.Run("trailing data", func(t *testing.T) {
		cp := newBuildControlPlane(t, Options{})
		card := buildableChange(t, cp, changeID)
		saveAssignedBuildFixture(t, cp, card)
		raw := readBuildFile(t, cp, changeID)
		path := filepath.Join(cp.cards.dir, openBuildRecordFile)
		require.NoError(t, os.WriteFile(path, append(raw, []byte("{}")...), 0o600))
		_, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: changeID})
		assert.ErrorContains(t, err, "decode project builds: trailing data")
	})
}

// TestBuildOperationsFollowTheRoleTable calls every build operation as each
// caller over HTTP and over MCP, and lists each caller's tools: only the user
// reaches build admission, every caller with a role reads builds, each agent reaches
// only its own assignments, refused calls change nothing, and a tool is
// listed exactly for the callers the table allows.
func TestBuildOperationsFollowTheRoleTable(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{})
	card := saveBuildStoryCard(t, cp, "chg", StatusConfirmed, refundStory("Refund over the limit"))
	tokens := map[string]CallerKind{"user": CallerUser, "guide": CallerGuide, "builder": CallerBuilder, "tests": CallerTestWriter}
	credentials := map[string]Principal{}
	for token, kind := range tokens {
		credentials[token] = Principal{ID: "alice@example.com", CallerID: token, Kind: kind}
	}
	srv := httptest.NewServer(NewHTTPHandler(cp, fixtureCredentials(credentials)))
	t.Cleanup(srv.Close)
	add := fmt.Sprintf(`{"agreements":[{"change_id":"chg","request_revision":%q}],"base":{"kind":"no_open_build"}}`, card.RequestRevision)

	notStarted := `{"change_id":"chg","drafted_before_drop":false,"build":{"state":"not_started"}}`
	readStatus, readBody := httpCall(t, srv.URL, "user", http.MethodGet, "/changes/chg/build", "")
	require.Equal(t, http.StatusOK, readStatus, "a never-built change is a value, not an error: "+readBody)
	assert.JSONEq(t, notStarted, readBody)
	failure, result := mcpToolCall(t, srv.URL, "guide", "get_build", `{"change_id":"chg"}`)
	require.Empty(t, failure, "a never-built change is a value, not a tool error")
	assert.JSONEq(t, notStarted, string(result))

	for _, token := range []string{"guide", "builder", "tests"} {
		status, _ := httpCall(t, srv.URL, token, http.MethodPost, "/build/target", add)
		assert.Equal(t, http.StatusForbidden, status, token)
	}
	assertNoBuildSaved(t, cp, "chg")
	status, body := httpCall(t, srv.URL, "user", http.MethodPost, "/build/target", add)
	require.Equal(t, http.StatusUnprocessableEntity, status, body)
	assert.Contains(t, body, "The agreed revision has no evaluated system services")
	assertNoBuildSaved(t, cp, "chg")

	saveAssignedBuildFixture(t, cp, card)
	makeBuildFixtureBuilderCopy(t, cp)
	// callers lists the fixture tokens the contract allows, independently of
	// the policy table under test.
	operations := []struct {
		name, method, path, body string
		arguments                string
		callers                  []string
	}{
		{name: "get_build", method: http.MethodGet, path: "/changes/chg/build", arguments: `{"change_id":"chg"}`,
			callers: []string{"user", "guide", "builder", "tests"}},
		{name: "get_builder_assignment", method: http.MethodGet, path: "/assignments/builder", arguments: `{}`, callers: []string{"builder"}},
		{name: "get_test_writer_assignment", method: http.MethodGet, path: "/assignments/test-writer", arguments: `{}`, callers: []string{"tests"}},
		{name: "report_tests_finished", method: http.MethodPost, path: "/assignments/test-writer/chg/finished", body: fmt.Sprintf(`{"request_revision":%q,"coverage_statements":[]}`, card.RequestRevision),
			arguments: `{"change_id":"chg","request_revision":"` + card.RequestRevision + `","coverage_statements":[]}`, callers: []string{"tests"}},
	}
	for _, token := range []string{"user", "guide", "builder", "tests"} {
		t.Run(token, func(t *testing.T) {
			listed := listToolNames(t, srv.URL, token)
			assert.False(t, listed["add_to_build"], "starting a build is the views page's HTTP operation, never a tool")
			for _, op := range operations {
				allowed := slices.Contains(op.callers, token)
				assert.Equal(t, allowed, listed[op.name], "%s is listed exactly for the callers allowed", op.name)
				before := readBuildFile(t, cp, "chg")
				status, body := httpCall(t, srv.URL, token, op.method, op.path, op.body)
				failure, result := mcpToolCall(t, srv.URL, token, op.name, op.arguments)
				if !allowed {
					assert.Equal(t, http.StatusForbidden, status, op.name)
					assert.Contains(t, body, "may not call "+op.name)
					assert.Contains(t, failure, "may not call "+op.name)
					assert.Equal(t, before, readBuildFile(t, cp, "chg"), "a refused %s changes nothing", op.name)
					continue
				}
				assert.Equal(t, http.StatusOK, status, op.name+": "+body)
				assert.Empty(t, failure, op.name)
				assert.Contains(t, string(result), `"chg"`, op.name)
				if op.name == "get_build" {
					for _, raw := range [][]byte{[]byte(body), result} {
						read, err := genhighbay.DecodeChangeBuild(raw)
						require.NoError(t, err)
						started, ok := read.Build.AsStarted()
						require.True(t, ok)
						assert.NotNil(t, started.RequiredTests, token)
						assert.Equal(t, started.RequiredTestCount, len(started.RequiredTests), token)
						assert.Equal(t, "refund_over_limit", started.RequiredTests[0].Scenario, token)
					}
					assert.Equal(t, before, readBuildFile(t, cp, "chg"), "build reads remain read-only for every caller")
				}
			}
		})
	}
	assert.False(t, OperationAllowed(CallerManagement, "add_to_build"))
	build := mustStartedBuild(t, cp, asCaller("alice@example.com", CallerUser), "chg")
	assert.True(t, build.Builder.Read, "the builder read its assignment over both interfaces")
	assert.True(t, build.TestWriter.Read)
	assert.Equal(t, genhighbay.WrittenTestProgressKindReported, build.TestWriter.Tests.Kind())
}

// asCaller returns a context for owner's caller of kind.
func asCaller(owner string, kind CallerKind) context.Context {
	return WithPrincipal(context.Background(), Principal{ID: owner, CallerID: string(kind), Kind: kind})
}

// confirmedChange proposes changeID as alice's guide, confirms it as alice's
// user session, and returns the confirmed card.
// confirmedChange constructs an explicit legacy saved-card fixture without
// evaluation metadata, then confirms it through the real owner. It does not
// exercise the public proposal producer; workspace/API tests refresh explicitly.
func confirmedChange(t *testing.T, cp *ControlPlane, changeID string) *genhighbay.ChangeCard {
	t.Helper()
	proposed := saveProposedCardFixture(t, cp, "alice@example.com", changeID, "Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant."))
	confirmed, err := cp.ConfirmIntent(asCaller("alice@example.com", CallerUser), &genhighbay.ConfirmIntentPayload{
		ChangeID: changeID, RequestRevision: proposed.RequestRevision, Answers: map[string]string{}, Examples: proposed.Examples,
	})
	require.NoError(t, err)
	return confirmed
}

// saveStoryCard saves alice's card changeID with status and stories, as
// propose_change, revise_change or confirm_intent would leave it, and returns
// it.
func saveStoryCard(t *testing.T, cp *ControlPlane, changeID, status string, stories []designeval.StorySummary) *genhighbay.ChangeCard {
	t.Helper()
	card := &genhighbay.ChangeCard{
		ChangeID: changeID, Status: status, Prompt: "Refunds up to $50 are instant.",
		Summary: "Refunds up to $50 are instant.", Ambiguities: []*genhighbay.AmbiguityQuestion{},
		Answers: map[string]string{}, PreservedBehaviors: []string{}, Stories: storySummaryItems(stories),
		Examples: []*genhighbay.AcceptanceExample{{
			ID: "check_01", Scenario: "Refund at the limit", InputSummary: "Order total $50.00",
			ExpectedOutcome: "Instant store credit", VerificationKind: "deterministic",
		}},
	}
	if status == StatusConfirmed {
		confirmedBy := "alice@example.com"
		card.ConfirmedBy = &confirmedBy
	}
	rev, err := computeCanonicalRevision(card, "alice@example.com", "")
	require.NoError(t, err)
	card.RequestRevision = rev
	saveBriefFixture(t, cp, "alice@example.com", changeID, card.Prompt)
	cp.mu.Lock()
	defer cp.mu.Unlock()
	require.NoError(t, cp.cards.save(storedChangeCard{card: card, owner: "alice@example.com", stories: stories}))
	return card
}

// refundStory returns a Story with one finished flow titled title and one
// unfinished flow with an open question.
func refundStory(title string) []designeval.StorySummary {
	return []designeval.StorySummary{{
		Name:   "Refunds",
		Actors: []designeval.StoryActor{{Key: "customer", Title: "Customer"}},
		Flows: []designeval.StoryFlow{
			{Key: "refund-over-limit", Title: title, Complete: true, Steps: []designeval.StoryStep{
				{Key: "ask", ActorKey: "customer", Summary: "Customer asks for a $60 refund", Kind: "start"},
				{Key: "wait", ActorKey: "customer", Summary: "The refund waits for a manager", Kind: "outcome"},
			}},
			{Key: "disputed-chargeback", Title: "Disputed chargeback"},
		},
	}}
}

// savedTestWriter returns an edit that sets each of fields on the saved test
// writer, leaving its other fields as saved, and counts a report as
// reportedOnce does.
func savedTestWriter(fields map[string]any) func(map[string]any) map[string]any {
	return func(f map[string]any) map[string]any {
		tw := f["test_writer"].(map[string]any)
		for key, value := range fields {
			tw[key] = value
		}
		return reportedOnce(f)
	}
}

// reportedOnce sets a saved build's report number to 1 when its test writer
// state is past assigned and no report is counted, as the one report before
// that state would have.
func reportedOnce(f map[string]any) map[string]any {
	if f["test_writer"].(map[string]any)["state"] != testsAssigned && f["report_number"] == float64(0) {
		f["report_number"] = 1
	}
	return f
}

// mustStartedBuild reads changeID's build as ctx and fails the test unless
// one was started.
func mustStartedBuild(t *testing.T, cp *ControlPlane, ctx context.Context, changeID string) *genhighbay.StartedBuild {
	t.Helper()
	read, err := cp.GetBuild(ctx, &genhighbay.GetBuildPayload{ChangeID: changeID})
	require.NoError(t, err)
	build, ok := read.Build.AsStarted()
	require.True(t, ok, "change %q has a build", changeID)
	return build
}

// assertRefused checks that err is the design's refusal named name.
func assertRefused(t *testing.T, err error, name string) {
	t.Helper()
	var refusal *goa.ServiceError
	if assert.ErrorAs(t, err, &refusal) {
		assert.Equal(t, name, refusal.Name)
	}
}

// assertNoBuildSaved checks that the project has no saved build of changeID.
// Another change's one open record is preserved by a refused start.
func assertNoBuildSaved(t *testing.T, cp *ControlPlane, changeID string) {
	t.Helper()
	saved, found, err := cp.cards.loadOpenBuild()
	require.NoError(t, err)
	if found {
		assert.NotEqual(t, changeID, saved.ChangeID, "no build of %q is saved", changeID)
	}
}

// readBuildFile returns the project-wide record while exercising changeID.
func readBuildFile(t *testing.T, cp *ControlPlane, changeID string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(cp.cards.dir, openBuildRecordFile))
	require.NoError(t, err, "read the open build while exercising %q", changeID)
	return raw
}

// httpCall sends method path with body as token's caller and returns the
// status and body.
func httpCall(t *testing.T, base, token, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, base+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode, string(raw)
}

// listToolNames returns the names of the MCP tools token's caller is shown.
func listToolNames(t *testing.T, base, token string) map[string]bool {
	t.Helper()
	raw := mcpRequest(t, base, token, "tools/list", "", `{}`)
	var result struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(raw, &result))
	names := map[string]bool{}
	for _, tool := range result.Tools {
		names[tool.Name] = true
	}
	return names
}

// mcpToolCall calls tool with arguments as token's caller and returns the
// tool error text, empty when the call succeeded, and its structured result.
func mcpToolCall(t *testing.T, base, token, tool, arguments string) (string, json.RawMessage) {
	t.Helper()
	raw := mcpRequest(t, base, token, "tools/call", tool, `{"name":"`+tool+`","arguments":`+arguments+`}`)
	var result struct {
		IsError           bool            `json:"isError"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		Content           []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	require.NoError(t, json.Unmarshal(raw, &result))
	if !result.IsError {
		return "", result.StructuredContent
	}
	var text []string
	for _, c := range result.Content {
		text = append(text, c.Text)
	}
	return strings.Join(text, "\n"), nil
}

// mcpRequest sends one JSON-RPC MCP request with params as token's caller and
// returns its result, reading either a JSON or an event-stream answer.
func mcpRequest(t *testing.T, base, token, method, name, params string) json.RawMessage {
	t.Helper()
	var withMeta map[string]any
	require.NoError(t, json.Unmarshal([]byte(params), &withMeta))
	withMeta["_meta"] = map[string]any{
		"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": withMeta})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/mcp", strings.NewReader(string(body)))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", method)
	if name != "" {
		req.Header.Set("Mcp-Name", name)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { require.NoError(t, resp.Body.Close()) }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	payload, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		scanner := bufio.NewScanner(strings.NewReader(string(payload)))
		scanner.Buffer(make([]byte, 0, 1<<20), 1<<20)
		for scanner.Scan() {
			if data, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
				payload = []byte(data)
			}
		}
	}
	var envelope struct {
		Error  json.RawMessage `json:"error"`
		Result json.RawMessage `json:"result"`
	}
	require.NoError(t, json.Unmarshal(payload, &envelope))
	require.Empty(t, envelope.Error, string(payload))
	return envelope.Result
}
