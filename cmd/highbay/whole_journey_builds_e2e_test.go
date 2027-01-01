//go:build e2e

// This file holds the whole-journey test's changes and the legs that follow
// the first approval: a second verification after later tests, a second change
// refused its build while build 1 is open, the user's merge, the second
// change's build from the merged branch, its drop, and a third change's build
// after the drop.
package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// journeyProposal is one change as the guide drafts and proposes it: the
	// finished flow it adds to its draft's Story and the analysis it sends.
	journeyProposal struct {
		// after is the Story text the guide adds flow right after; flow is the
		// finished flow's declaration.
		after, flow string
		// flows are the keys of the Story's finished flows once flow is added,
		// in declaration order.
		flows []string
		// prompt is the user's request. summary, scenario, input and outcome
		// are the guide's analysis of it with its one confirmation example.
		prompt, summary, scenario, input, outcome string
		// preserved is the existing behavior the change keeps.
		preserved string
	}

	// journeyCopy is where a worker's working copy stands, as git reports it
	// there.
	journeyCopy struct {
		// branch is the branch checked out in the copy.
		branch string
		// commit is the commit that branch points to.
		commit string
		// status is git status --porcelain --untracked-files=all: one line per
		// uncommitted or untracked path, empty when the copy is clean.
		status string
	}
)

const (
	// journeyMuffinFlow is the finished flow the guide adds for the second
	// change, after the scone's.
	journeyMuffinFlow = `	Flow("prices-muffin", "Price a muffin", func() {
		Trigger("ask_muffin_price", "price_customer", "The customer asks how much a muffin costs", func() {
			InArea("pricing")
			Calls("shop", "ask")
		})
		Happens("muffin_priced", "The helper answers that a muffin costs $3.00", func() {
			After("ask_muffin_price")
			InArea("pricing")
			AsOutcome()
		})
		Example("muffin_price", "A muffin in the catalog", func() {
			Input("How much is a muffin?")
			Expect("The helper answers $3.00 from the catalog.")
			Kind("deterministic")
		})
	})
`
	// journeyBagelFlow is the finished flow the guide adds for the third
	// change, after the scone's in the draft Highbay made again.
	journeyBagelFlow = `	Flow("prices-bagel", "Price a bagel", func() {
		Trigger("ask_bagel_price", "price_customer", "The customer asks how much a bagel costs", func() {
			InArea("pricing")
			Calls("shop", "ask")
		})
		Happens("bagel_priced", "The helper answers that a bagel costs $2.25", func() {
			After("ask_bagel_price")
			InArea("pricing")
			AsOutcome()
		})
		Example("bagel_price", "A bagel in the catalog", func() {
			Input("How much is a bagel?")
			Expect("The helper answers $2.25 from the catalog.")
			Kind("deterministic")
		})
	})
`
	// journeySconePrice is the catalog line the builder adds for the first
	// change, which the merge brings into the project's branch.
	journeySconePrice = "\t\"scone\":  275,\n"
	// journeyMuffinPrice is the catalog line the builder leaves uncommitted in
	// its copy when the user drops build 2.
	journeyMuffinPrice = "\t\"muffin\": 300,\n"
	// journeyLeftoverFile is the file the builder leaves untracked at the top
	// of its copy when the user drops build 2, and journeyLeftoverNotes its
	// text.
	journeyLeftoverFile  = "MUFFIN_NOTES.md"
	journeyLeftoverNotes = "Muffins: the price is in the catalog; the helper's answer is not written yet.\n"
	// journeyDroppedText is what every builder and test-writer tool answers
	// for a change whose build the user dropped (workerOwnedBuild and
	// builderCopyReady in internal/controlplane), with the change's id.
	journeyDroppedText = "The user dropped change %s: stop work on it; make no more edits or commits for it. " +
		"The user starts builds on the views page."
)

// journeySconeProposal, journeyMuffinProposal and journeyBagelProposal are the
// journey's three changes, each one more priced item with its finished flow.
var (
	journeySconeProposal = journeyProposal{
		after: journeyCookieFlow, flow: journeySconeFlow,
		flows:  []string{"prices-cookie", "prices-scone"},
		prompt: "Sell scones for $2.75 and let the helper answer their price.",
		summary: "The shop sells scones at $2.75, and the helper answers a scone's price " +
			"as it answers a cookie's.",
		scenario: "Scone price", input: "Ask how much a scone is.",
		outcome:   "The helper answers that a scone costs $2.75.",
		preserved: "Tea costs $3.50 and a cookie $1.25.",
	}
	journeyMuffinProposal = journeyProposal{
		after: journeySconeFlow, flow: journeyMuffinFlow,
		flows:  []string{"prices-cookie", "prices-scone", "prices-muffin"},
		prompt: "Sell muffins for $3.00 and let the helper answer their price.",
		summary: "The shop sells muffins at $3.00, and the helper answers a muffin's price " +
			"as it answers a scone's.",
		scenario: "Muffin price", input: "Ask how much a muffin is.",
		outcome:   "The helper answers that a muffin costs $3.00.",
		preserved: "A cookie costs $1.25 and a scone $2.75.",
	}
	journeyBagelProposal = journeyProposal{
		after: journeySconeFlow, flow: journeyBagelFlow,
		flows:  []string{"prices-cookie", "prices-scone", "prices-bagel"},
		prompt: "Sell bagels for $2.25 and let the helper answer their price.",
		summary: "The shop sells bagels at $2.25, and the helper answers a bagel's price " +
			"as it answers a scone's.",
		scenario: "Bagel price", input: "Ask how much a bagel is.",
		outcome:   "The helper answers that a bagel costs $2.25.",
		preserved: "A cookie costs $1.25 and a scone $2.75.",
	}
)

// verifyLaterTests observes the server verify the same candidate with the
// later suite. The change list shows the new run as current, the build names
// the later tests to merge, and the user approves that run.
func (j *wholeJourney) verifyLaterTests(t *testing.T) {
	earlier := j.passed
	run := j.passAutomaticRun(t, stepContext(t, journeyOwnerWait))
	assert.NotEqual(t, earlier.RunID, run.RunID, "the later suite starts a new run")
	assert.Equal(t, earlier.CandidateCommit, run.CandidateCommit)
	require.NotEqual(t, earlier.SuiteCommit, run.SuiteCommit)
	ctx := stepContext(t, journeyQuickWait)
	for who, latest := range j.latestVerifications(t, ctx, j.changeID) {
		assert.Equal(t, &genhighbay.VerificationRunSummary{
			RunID: run.RunID, State: "passed", InputsCurrent: true, AcceptedAt: run.AcceptedAt,
		}, latest, "the %s sees the new run passed, for the tests selected now", who)
	}
	j.passed = run
	j.assertPassedTaking(t, ctx)
	assert.Equal(t, genhighbay.BuilderWorkKindWaiting, j.builderOutcome(t, ctx).Work.Kind())
	j.approvePassedRun(t)
}

// refuseSecondBuild agrees to a change while another target is open. A
// stale start from a page that saw no open build returns that target's
// exact membership and leaves both the agreement and current work intact.
func (j *wholeJourney) refuseSecondBuild(t *testing.T) {
	j.muffinID = j.startRepositoryRequest(t, genhighbay.StartRepositoryBriefPayload{
		SubmissionKey: "22222222-2222-4222-8222-222222222222",
		Brief:         journeyMuffinProposal.prompt,
	})
	_, j.muffin = j.agreeChange(t, j.muffinID, journeyMuffinProposal)
	workspace, err := j.user.GetWorkspace(stepContext(t, journeyQuickWait))
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.BuildAgreement{{ChangeID: j.muffinID, RequestRevision: j.muffin}}, workspace.WaitingAgreements)
	require.NotNil(t, workspace.OpenBuild)
	require.NotNil(t, workspace.OpenBuild.TargetProgress)
	assert.Equal(t, j.changeID, workspace.OpenBuild.ChangeID)
	_, err = j.user.AddToBuild(stepContext(t, journeyStepWait), firstBuildAgreement(j.muffinID, j.muffin))
	var refused *genhighbay.BuildTargetChanged
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, workspace.OpenBuild.TargetProgress.Target, refused.Target)

	ctx := stepContext(t, journeyQuickWait)
	second, err := j.user.GetBuild(ctx, &genhighbay.GetBuildPayload{ChangeID: j.muffinID})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.ChangeBuildStateKindNotStarted, second.Build.Kind(), "a refused start saves no build")
	for who, build := range j.buildReads(t, ctx, j.changeID) {
		assert.Equal(t, j.startedAt, build.StartedAt, "the %s still reads build 1 as the user started it", who)
		assert.Equal(t, j.passedTaking(), build.Taking, "the %s", who)
	}
}

// mergePassedRun has the user merge the verified assembly and accepted tests
// through the page's action. The project history contains both commits, the
// workspace and build detail report the same landing. Neither worker keeps
// an assignment from build 1.
func (j *wholeJourney) mergePassedRun(t *testing.T) {
	page, err := j.user.GetBuild(stepContext(t, journeyQuickWait),
		&genhighbay.GetBuildPayload{ChangeID: j.changeID})
	require.NoError(t, err)
	started, ok := page.Build.AsStarted()
	require.True(t, ok)
	passed, ok := started.Taking.AsPassed()
	require.True(t, ok, "the page shows the commits to merge: %s", started.Taking.Kind())
	tests, ok := passed.Tests.AsWrittenTests()
	require.True(t, ok, "the passed run used written tests: %s", passed.Tests.Kind())
	target := strings.TrimSpace(runTestGit(t, j.dir, "branch", "--show-current"))
	ctx := stepContext(t, journeyStepWait)
	review, err := j.user.PrepareMergeReview(ctx, &genhighbay.PrepareMergeReviewPayload{RunID: j.passed.RunID})
	require.NoError(t, err)
	assert.Equal(t, &genhighbay.BranchCommit{Branch: target, HeadCommit: journeyBranchTip(t, j.dir, target)}, review.Destination)
	merged, err := j.user.ApproveAndMerge(ctx, &genhighbay.ApproveAndMergePayload{
		ChangeID: j.changeID, RunID: j.passed.RunID, ReviewID: review.ID,
	})
	require.NoError(t, err)
	j.merged = strings.TrimSpace(runTestGit(t, j.dir, "rev-parse", "HEAD"))
	require.NotEqual(t, j.projectCommit, j.merged)
	assert.Equal(t, target, merged.Branch)
	assert.Equal(t, j.merged, merged.HeadCommit)
	assert.Equal(t, j.passed.TargetID, merged.TargetID)
	assert.Equal(t, j.passed.RunID, merged.RunID)
	history := runTestGit(t, j.dir, "rev-list", j.merged)
	assert.Contains(t, history, passed.CandidateCommit, "the project's branch holds the builder's commit")
	assert.Contains(t, history, tests.Commit, "the project's branch holds the tests' commit")
	assert.Empty(t, runTestGit(t, j.dir, "status", "--porcelain", "--untracked-files=all"),
		"the two merges leave the project's git status empty")
	assert.Contains(t, journeyFile(t, filepath.Join(j.dir, journeyStoryPath)), journeySconeFlow,
		"the merge brings the agreed design into the project folder")

	ctx = stepContext(t, journeyQuickWait)
	workspace, err := j.user.GetWorkspace(ctx)
	require.NoError(t, err)
	require.Len(t, workspace.Merged, 1, "the workspace lists the closed merged build")
	assert.Equal(t, j.changeID, workspace.Merged[0].ChangeID)
	assert.Equal(t, j.passed.TargetID, workspace.Merged[0].TargetID)
	assert.Equal(t, j.passed.RunID, workspace.Merged[0].RunID)
	assert.Equal(t, &genhighbay.BranchCommit{Branch: target, HeadCommit: j.merged}, workspace.Merged[0].Landing)
	closed, err := j.user.GetBuild(ctx, &genhighbay.GetBuildPayload{ChangeID: j.changeID})
	require.NoError(t, err)
	landing, ok := closed.Build.AsMerged()
	require.True(t, ok, "the completed build shows its recorded landing")
	assert.Equal(t, j.confirmed, landing.RequestRevision)
	assert.Equal(t, workspace.Merged[0], landing, "the build and workspace show the same recorded landing")
	// continueAfterMerge starts the waiting second agreement asynchronously, so
	// each worker has either no assignment yet or only (j.muffinID, j.muffin).
	outcome := j.builderOutcome(t, ctx)
	if assigned, ok := outcome.Work.AsAssigned(); ok {
		assert.Equal(t, j.muffinID, assigned.Assignment.ChangeID)
		assert.Equal(t, j.muffin, assigned.Assignment.RequestRevision)
	} else if waiting, ok := outcome.Work.AsWaiting(); ok {
		assert.Equal(t, j.muffinID, waiting.ChangeID)
		assert.Equal(t, "target_setup", waiting.Reason)
	} else {
		assert.Equal(t, genhighbay.BuilderWorkKindNoWork, outcome.Work.Kind())
	}
	testWriterOutcome := j.testWriterOutcome(t, ctx)
	if testWriterOutcome.Work.Kind() == genhighbay.TestWriterWorkKindAssigned {
		assigned, ok := testWriterOutcome.Work.AsAssigned()
		require.True(t, ok)
		assert.Equal(t, j.muffinID, assigned.Assignment.ChangeID)
		assert.Equal(t, j.muffin, assigned.Assignment.RequestRevision)
	} else {
		assert.Equal(t, genhighbay.TestWriterWorkKindNoWork, testWriterOutcome.Work.Kind(),
			"the test writer waits for the second agreement to start its build")
	}
}

// buildSecondChange has the guide run update_draft against the merged project
// folder—confirming Highbay's generated review record in docs/design/index.md
// does not count as an outside authored change—and verifies build 2 starts
// automatically from the merged branch while retaining build 1's Review and
// verification record. The start moves neither working copy; each joins build
// 2's branch at that base when its worker reads the assignment, with nothing
// committed on build 1's branches; and the builder's next commit has the new
// base as its parent.
func (j *wholeJourney) buildSecondChange(t *testing.T) {
	updated, err := genhighbay.DecodeDraftUpdateResult(
		trustedSuiteCall(t, stepContext(t, journeyQuickWait), j.guide, "update_draft", []byte(`{}`)))
	require.NoError(t, err)
	assert.Equal(t, j.draftFolder, updated.DraftFolder)
	assert.Empty(t, updated.Taken)
	assert.Empty(t, updated.Merged)
	assert.Empty(t, updated.ToCorrect)
	assert.Contains(t, journeyFile(t, filepath.Join(j.dir, "docs/design/index.md")),
		"## Review and verification",
		"merging build 1 appended the generated review record to the project's docs/design/index.md")
	assert.Contains(t, journeyFile(t, filepath.Join(j.draftFolder, journeyStoryPath)), journeyMuffinFlow,
		"the draft keeps the second change's flow")

	builderTip := journeyBranchTip(t, j.dir, testwriter.SliceBranch(1, "shop"))
	testsTip := j.testsBranch(t, 1)
	j.startNextBuild(t, j.muffinID, j.muffin, len(journeyMuffinProposal.flows))
	j.joinBuild(t, j.muffinID, j.muffin, 2, []string{"prices_cookie", "prices_scone", "prices_muffin"})
	assert.Equal(t, builderTip, journeyBranchTip(t, j.dir, testwriter.SliceBranch(1, "shop")),
		"joining build 2 commits nothing on build 1's builder branch")
	assert.Equal(t, testsTip, j.testsBranch(t, 1), "joining build 2 commits nothing on build 1's tests branch")

	service := filepath.Join(j.builderFolder, journeyServicePath)
	const muffinWork = "\n// Extend the shop catalog for the agreed muffin price.\n"
	require.NoError(t, os.WriteFile(service, []byte(journeyFile(t, service)+muffinWork), 0o644))
	runTestGit(t, j.builderFolder, "add", "--", journeyServicePath)
	runTestGit(t, j.builderFolder, "commit", "-qm", "Start work on the muffin price")
	commit := journeyBranchTip(t, j.dir, testwriter.SliceBranch(2, "shop"))
	assert.Equal(t, journeyBranchTip(t, j.dir, testwriter.BaseBranch(2, 0)),
		strings.TrimSpace(runTestGit(t, j.dir, "rev-parse", commit+"^")))
	assert.Contains(t, runTestGit(t, j.dir, "show", commit+":"+journeyStoryPath), journeyMuffinFlow)
	assert.Contains(t, runTestGit(t, j.dir, "show", commit+":docs/design/index.md"), "## Review and verification",
		"build 2 preserves build 1's merged Review and verification record")
	assert.Equal(t, commit, journeyBranchTip(t, j.dir, testwriter.SliceBranch(2, "shop")))
	j.leftBehind = commit
}

// dropSecondBuild has the builder leave an uncommitted edit and an untracked
// file in its copy, and the user drop build 2 on the page, naming the build
// the page showed. The result names the retained Studio refs. The Builder's
// copy and its uncommitted work stay on the dropped slice. The builder's next generate_code is refused with the dropped text
// and writes nothing, neither worker has work, and the guide's next refresh
// says Highbay made the draft again from the project folder, which no longer
// holds the dropped change's flow.
func (j *wholeJourney) dropSecondBuild(t *testing.T) {
	service := filepath.Join(j.builderFolder, journeyServicePath)
	notes := filepath.Join(j.builderFolder, journeyLeftoverFile)
	replaceOnce(t, service, journeySconePrice, journeySconePrice+journeyMuffinPrice)
	require.NoError(t, os.WriteFile(notes, []byte(journeyLeftoverNotes), 0o644))
	left := journeyCopy{
		branch: testwriter.SliceBranch(2, "shop"), commit: j.leftBehind,
		status: " M " + journeyServicePath + "\n?? " + journeyLeftoverFile + "\n",
	}
	require.Equal(t, left, journeyCopyState(t, j.builderFolder))

	page, err := j.user.GetBuild(stepContext(t, journeyQuickWait),
		&genhighbay.GetBuildPayload{ChangeID: j.muffinID})
	require.NoError(t, err)
	shown, ok := page.Build.AsStarted()
	require.True(t, ok)
	dropped, err := j.user.DropBuild(stepContext(t, journeyQuickWait), &genhighbay.DropBuildPayload{
		ChangeID: j.muffinID, StartedAt: shown.StartedAt,
	})
	require.NoError(t, err)
	ctx := stepContext(t, journeyQuickWait)
	assert.Equal(t, j.muffinID, dropped.ChangeID)
	assert.True(t, dropped.DraftedBeforeDrop, "the dropped change's revision was drafted before the drop")
	build, ok := dropped.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, shown.StartedAt, build.StartedAt, "the result is the build the page showed")
	kept := genhighbay.NewBuildDispositionDropped(&genhighbay.BuildDropped{
		KeptBranches: []string{testwriter.BaseBranch(2, 0), testwriter.SliceBranch(2, "shop"), testwriter.TestsRole.Branch(2)},
	})
	assert.Equal(t, kept, build.Taking, "the Studio base, slice and tests refs remain available")
	assert.Equal(t, journeyBranchTip(t, j.dir, testwriter.BaseBranch(2, 0)), j.testsBranch(t, 2),
		"the Test Writer left no additional commit on its branch")
	for who, read := range j.buildReads(t, ctx, j.muffinID) {
		assert.Equal(t, kept, read.Taking, "the %s reads the build dropped", who)
	}
	assert.Equal(t, left, journeyCopyState(t, j.builderFolder),
		"Drop leaves the builder's copy and branch alone")
	assert.Equal(t, journeyLeftoverNotes, journeyFile(t, notes))
	assert.Contains(t, journeyFile(t, service), journeyMuffinPrice)

	// The call is a generation whatever it answers, so it waits as one does.
	refused := journeyRefusal(t, stepContext(t, journeyGenerateWait), j.builder, "generate_code", []byte(`{}`))
	assert.Contains(t, refused, fmt.Sprintf(journeyDroppedText, j.muffinID))
	assert.Equal(t, left, journeyCopyState(t, j.builderFolder), "a refused generation writes nothing")
	ctx = stepContext(t, journeyQuickWait)
	assert.Equal(t, genhighbay.BuilderWorkKindDropped, j.builderOutcome(t, ctx).Work.Kind())
	droppedOutcome := j.testWriterOutcome(t, ctx)
	droppedWork, ok := droppedOutcome.Work.AsDropped()
	require.True(t, ok, "a dropped build tells the test writer its build was dropped, got %q", droppedOutcome.Work.Kind())
	assert.Equal(t, j.muffinID, droppedWork.ChangeID)

	refresh := trustedSuiteRefresh(t, stepContext(t, journeyStepWait), j.guide)
	assert.Equal(t, j.draftFolder, refresh.DraftFolder)
	assert.Contains(t, refresh.Message, fmt.Sprintf(
		" Highbay made this draft again from the project folder when the user dropped change %s; "+
			"edits made before then are gone.", j.muffinID))
	require.Len(t, refresh.Stories, 1)
	keys := make([]string, 0, len(refresh.Stories[0].Flows))
	for _, flow := range refresh.Stories[0].Flows {
		keys = append(keys, flow.Key)
	}
	assert.Equal(t, journeySconeProposal.flows, keys, "the draft made again holds the merged Story only")
	draft := journeyFile(t, filepath.Join(j.draftFolder, journeyStoryPath))
	assert.Contains(t, draft, journeySconeFlow)
	assert.NotContains(t, draft, "muffin", "the dropped change's flow is gone from the draft")
	assert.Equal(t, j.merged, strings.TrimSpace(runTestGit(t, j.dir, "rev-parse", "HEAD")),
		"Drop does not move the project's branch")
	assert.Empty(t, runTestGit(t, j.dir, "status", "--porcelain", "--untracked-files=all"))
}

// buildThirdChange has the guide draft a third change in the draft Highbay made
// again, and the user confirm and build it: build 3, based on the same merged
// project commit. The builder's read commits what its copy left uncommitted
// on build 2's branch, the edit and the untracked file, with Highbay's message
// naming the new change, and puts the copy on build 3's branch at the base,
// clean. The candidate the builder then generates and commits there holds
// neither leftover file nor the dropped change's flow, and the leftover
// commit is not in its history.
func (j *wholeJourney) buildThirdChange(t *testing.T) {
	// The only changes under eval/gen are the files preparation wrote for
	// Build 2. Capture their complete Git patch, including file modes and IDs.
	testsBase := j.testsBranch(t, 2)
	prepared := runTestGit(t, j.testsFolder, "diff", "--binary", "--full-index", testsBase, "--", "eval/gen")
	require.Contains(t, prepared, "PricesMuffin")
	require.Empty(t, runTestGit(t, j.testsFolder, "ls-files", "--others", "--exclude-standard", "--", "eval/gen"))

	j.bagelID = beginJourneyChange(t, stepContext(t, journeyQuickWait), j.guide, journeyBagelProposal.prompt)
	_, j.bagel = j.agreeChange(t, j.bagelID, journeyBagelProposal)
	_, err := j.user.AddToBuild(stepContext(t, journeyStepWait), firstBuildAgreement(j.bagelID, j.bagel))
	require.NoError(t, err)
	j.startNextBuild(t, j.bagelID, j.bagel, len(journeyBagelProposal.flows))
	j.joinBuild(t, j.bagelID, j.bagel, 3, []string{"prices_cookie", "prices_scone", "prices_bagel"})

	leftover := journeyBranchTip(t, j.dir, testwriter.SliceBranch(2, "shop"))
	require.NotEqual(t, j.leftBehind, leftover, "the builder's read commits the leftovers on build 2's branch")
	assert.Equal(t, "Left uncommitted when change "+j.bagelID+" started\n",
		runTestGit(t, j.dir, "log", "-1", "--format=%s", leftover))
	assert.Equal(t, j.leftBehind, strings.TrimSpace(runTestGit(t, j.dir, "rev-parse", leftover+"^")),
		"the leftover commit follows the builder's own commit for the dropped change")
	assert.Equal(t, journeyLeftoverFile+"\n"+journeyServicePath+"\n",
		runTestGit(t, j.dir, "diff-tree", "--no-commit-id", "--name-only", "-r", leftover),
		"the leftover commit holds the untracked file and the uncommitted edit")
	assert.Equal(t, journeyLeftoverNotes, runTestGit(t, j.dir, "show", leftover+":"+journeyLeftoverFile))
	assert.Contains(t, runTestGit(t, j.dir, "show", leftover+":"+journeyServicePath), journeyMuffinPrice)
	_, err = os.Stat(filepath.Join(j.builderFolder, journeyLeftoverFile))
	assert.ErrorIs(t, err, fs.ErrNotExist, "the untracked file stays on build 2's branch, not in the copy")
	assert.NotContains(t, journeyFile(t, filepath.Join(j.builderFolder, journeyServicePath)),
		"muffin", "the uncommitted edit stays on build 2's branch, not in the copy")
	// Join cannot discard a working file based on a writable output record.
	// Only the prepared files belong in the dropped tests branch's new commit.
	savedTests := j.testsBranch(t, 2)
	require.Equal(t, testsBase+"\n", runTestGit(t, j.dir, "show", "-s", "--format=%P", savedTests))
	assert.Equal(t, "Left uncommitted when change "+j.bagelID+" started\n",
		runTestGit(t, j.dir, "show", "-s", "--format=%s", savedTests))
	assert.Equal(t, prepared, runTestGit(t, j.dir, "diff", "--binary", "--full-index", testsBase, savedTests))

	suite := journeyFile(t, filepath.Join(j.testsFolder, "eval/gen/evals/shop_acceptance/suite.go"))
	assert.Contains(t, suite, "PricesBagel")
	assert.NotContains(t, suite, "PricesMuffin")

	commit := journeyBranchTip(t, j.dir, testwriter.BaseBranch(3, 0))
	assert.Equal(t, j.merged, strings.TrimSpace(runTestGit(t, j.dir, "rev-parse", commit+"^")),
		"the third Studio base follows the merged project commit")
	assert.Equal(t, commit, journeyBranchTip(t, j.dir, testwriter.SliceBranch(3, "shop")))
	history := runTestGit(t, j.dir, "rev-list", commit)
	assert.NotContains(t, history, savedTests, "the dropped tests stay on their earlier branch")
	assert.NotContains(t, history, leftover, "the leftover commit is not in the third candidate's history")
	assert.NotContains(t, history, j.leftBehind, "nor is the dropped change's commit")
	assert.NotContains(t, runTestGit(t, j.dir, "ls-tree", "-r", "--name-only", commit), journeyLeftoverFile)
	story := runTestGit(t, j.dir, "show", commit+":"+journeyStoryPath)
	assert.Contains(t, story, journeyBagelFlow)
	assert.NotContains(t, story, "muffin", "the third candidate's design holds no flow of the dropped change")
	assert.NotContains(t, runTestGit(t, j.dir, "show", commit+":"+journeyServicePath), "muffin")
	assert.Equal(t, j.merged, strings.TrimSpace(runTestGit(t, j.dir, "rev-parse", "HEAD")),
		"builds 2 and 3 never move the project's branch")
	assert.Empty(t, runTestGit(t, j.dir, "status", "--porcelain", "--untracked-files=all"))
}

// agreeChange has the guide add p's finished flow to the Story in its draft,
// evaluate the draft and propose the change with that evaluation, then the
// user confirm the proposal on the page. It returns the change's revisions
// before and after the confirmation; the confirmed one is its agreed
// revision, the one a build is for.
func (j *wholeJourney) agreeChange(t *testing.T, changeID string, p journeyProposal) (string, string) {
	t.Helper()
	replaceOnce(t, filepath.Join(j.draftFolder, journeyStoryPath), p.after, p.after+p.flow)
	spec := filepath.Join(j.draftFolder, "docs/design/shop.md")
	require.NoError(t, os.WriteFile(spec, []byte(journeyFile(t, spec)+"\n"+p.summary+"\n"), 0o644))
	refresh := trustedSuiteRefresh(t, stepContext(t, journeyStepWait), j.guide)
	require.Len(t, refresh.Stories, 1)
	assert.Equal(t, "Prices", refresh.Stories[0].Name, "the guide extends the Story the starter ships")
	require.Len(t, refresh.Stories[0].Flows, len(p.flows))
	for i, key := range p.flows {
		assert.Equal(t, key, refresh.Stories[0].Flows[i].Key)
		assert.True(t, refresh.Stories[0].Flows[i].Complete, "a flow with a start and an outcome is finished")
	}

	brief := j.readJourneyBrief(t, changeID)
	require.Equal(t, p.prompt, brief.Brief)
	args, err := genhighbay.EncodeProposeChangePayload(&genhighbay.ProposeChangePayload{
		ChangeID:         changeID,
		OutcomesRevision: brief.Revision,
		StoryRefreshOpID: refresh.OpID,
		Analysis: &genhighbay.CP1Analysis{
			Summary:     p.summary,
			Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
			Examples: []*genhighbay.CP1AnalysisExample{{
				Scenario: p.scenario, InputSummary: p.input,
				ExpectedOutcome:  p.outcome,
				VerificationKind: "deterministic",
			}},
			PreservedBehaviors: []string{p.preserved},
		},
	})
	require.NoError(t, err)
	// The evaluation has ended: the proposal and the confirmation save and
	// read stored state, with their own wait.
	ctx := stepContext(t, journeyQuickWait)
	proposed, err := testchange.OpenedDesignCard(genhighbay.DecodeSavedDesign(
		trustedSuiteCall(t, ctx, j.guide, "propose_change", args)))
	require.NoError(t, err)
	assert.Equal(t, controlplane.StatusNeedsConfirmation, proposed.Status)
	assert.Equal(t, refresh.Stories, proposed.Stories, "the card adopts the evaluated Story")

	agreement := studioWaiverAgreement(t, ctx, j.user.GetStudioSnapshot, proposed)
	confirmed, err := j.user.ConfirmIntent(ctx, &genhighbay.ConfirmIntentPayload{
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
	assert.Equal(t, controlplane.StatusConfirmed, confirmed.Status)
	assert.NotEqual(t, proposed.RequestRevision, confirmed.RequestRevision,
		"confirming makes a new revision")
	assert.Equal(t, proposed.Stories, confirmed.Stories)
	if assert.NotNil(t, confirmed.ConfirmedBy) {
		assert.Equal(t, j.state.Record.Owner, *confirmed.ConfirmedBy,
			"the page session acts for the project's owner")
	}
	return proposed.RequestRevision, confirmed.RequestRevision
}

// startNextBuild checks both workers' assignments for the next ready target
// and that the user's project remains at its merged commit.
func (j *wholeJourney) startNextBuild(t *testing.T, change, revision string, flows int) {
	t.Helper()
	started := j.awaitBuild(t, change)
	builder, tests := journeyCopyState(t, j.builderFolder), journeyCopyState(t, j.testsFolder)
	assert.Equal(t, revision, started.RequestRevision)
	assert.True(t, started.InForce)
	assert.Equal(t, flows, started.RequiredTestCount, "one test per finished flow")
	assert.Equal(t, genhighbay.WrittenTestProgressKindAssigned, started.TestWriter.Tests.Kind())
	assert.Equal(t, genhighbay.BuildDispositionKindBuilding, started.Taking.Kind())
	assert.Len(t, j.awaitTeamHandles(t), 4, "the team lists both reviewers and both workers")

	assert.NotEmpty(t, builder.branch)
	assert.NotEmpty(t, tests.branch)
	assert.Equal(t, j.merged, strings.TrimSpace(runTestGit(t, j.dir, "rev-parse", "HEAD")))
	assert.Empty(t, runTestGit(t, j.dir, "status", "--porcelain", "--untracked-files=all"))

	ctx := stepContext(t, journeyQuickWait)
	building := j.readBuilderAssignment(t, ctx, change)
	assert.Equal(t, revision, building.RequestRevision)
	assert.True(t, building.Read)
	writing := j.testWriterOutcome(t, ctx)
	assignedWriting, ok := writing.Work.AsAssigned()
	require.True(t, ok, "the new build needs the test writer, got %q", writing.Work.Kind())
	assert.Equal(t, change, assignedWriting.Assignment.ChangeID)
	assert.Equal(t, revision, assignedWriting.Assignment.RequestRevision)
	assert.True(t, assignedWriting.Assignment.Progress.Read, "reading the assigned outcome is the test writer's first read of the build")
}

// joinBuild has the builder and then the test writer read their assignments
// for change at revision, each the first read of the build numbered number.
// The builder's read puts its copy on that build's builder branch at the
// merged project commit with nothing uncommitted; the test writer's read puts
// its copy on the build's tests branch at the same commit and names required,
// the Story's required tests.
func (j *wholeJourney) joinBuild(
	t *testing.T, change, revision string, number int, scenarios []string,
) {
	t.Helper()
	built := j.readBuilderAssignment(t, stepContext(t, journeyQuickWait), change)
	assert.Equal(t, revision, built.RequestRevision)
	assert.True(t, built.InForce)
	assert.True(t, built.Read)
	assert.Equal(t, j.builderFolder, built.WorkingFolder, "the builder keeps its one working copy")
	assert.Equal(t, genhighbay.AcceptedTestSnapshotKindNotYetAccepted, built.WrittenTests.Kind())
	base := journeyBranchTip(t, j.dir, testwriter.BaseBranch(number, 0))
	assert.Equal(t, journeyCopy{branch: testwriter.SliceBranch(number, "shop"), commit: base},
		journeyCopyState(t, j.builderFolder),
		"the builder's read joins the build's branch at its base with nothing uncommitted")

	assignment := j.readTestWriterAssignment(t, stepContext(t, journeyStepWait), change)
	assert.Equal(t, revision, assignment.RequestRevision)
	assert.Equal(t, j.testsFolder, assignment.WorkingFolder, "the test writer keeps its one working copy")
	actual := make([]string, 0, len(assignment.RequiredTests))
	for _, required := range assignment.RequiredTests {
		actual = append(actual, required.Scenario)
	}
	assert.Equal(t, scenarios, actual, "each finished flow requires one test")
	assert.Equal(t, genhighbay.WrittenTestProgressKindAssigned, assignment.Progress.Tests.Kind())
	assert.True(t, assignment.Progress.Read)
	tests := journeyCopyState(t, j.testsFolder)
	assert.Equal(t, testwriter.TestsRole.Branch(number), tests.branch,
		"the test writer's read joins the build's tests branch")
	assert.Equal(t, base, tests.commit, "the tests branch starts at the Studio build's base")
}

// journeyCopyState reads where the working copy at dir stands.
func journeyCopyState(t *testing.T, dir string) journeyCopy {
	t.Helper()
	return journeyCopy{
		branch: strings.TrimSpace(runTestGit(t, dir, "symbolic-ref", "--short", "HEAD")),
		commit: strings.TrimSpace(runTestGit(t, dir, "rev-parse", "HEAD")),
		status: runTestGit(t, dir, "status", "--porcelain", "--untracked-files=all"),
	}
}
