package controlplane

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMergeReviewOwnerReadsExactOffer exercises the owner entrypoints for
// equivalent inputs, an unchanged path, an agent caller and a stale layout.
func TestMergeReviewOwnerReadsExactOffer(t *testing.T) {
	t.Parallel()
	f := newMergeFixture(t, "written", "")
	p := &genhighbay.PrepareMergeReviewPayload{RunID: f.payload.RunID}
	agent := WithPrincipal(f.ctx, Principal{ID: "alice@example.com", Kind: CallerBuilder})
	_, err := f.cp.PrepareMergeReview(agent, p)
	requireMergeRefusal(t, err, "forbidden", "project owner")

	review, err := f.cp.PrepareMergeReview(f.ctx, p)
	require.NoError(t, err)
	assert.Equal(t, f.branch, review.Destination.Branch)
	assert.Equal(t, f.payload.ExpectedHeadCommit, review.Destination.HeadCommit)
	list := &genhighbay.ListMergeReviewFilesPayload{RunID: p.RunID, ReviewID: review.ID, Query: new("TESTS")}
	page, err := f.cp.ListMergeReviewFiles(f.ctx, list)
	require.NoError(t, err)
	assert.Equal(t, new(1), page.TotalCount)
	require.Len(t, page.Files, 1)
	assert.Equal(t, "tests.txt", page.Files[0].Name)
	_, err = f.cp.ListMergeReviewFiles(agent, list)
	requireMergeRefusal(t, err, "forbidden", "project owner")
	again, err := f.cp.PrepareMergeReview(f.ctx, p)
	require.NoError(t, err)
	assert.Equal(t, review, again)

	read := &genhighbay.GetMergeReviewFilePayload{RunID: p.RunID, ReviewID: review.ID, File: page.Files[0].File}
	detail, err := f.cp.GetMergeReviewFile(f.ctx, read)
	require.NoError(t, err)
	_, absent := detail.Before.Content.AsAbsent()
	assert.True(t, absent)
	text, ok := detail.After.Content.AsText()
	require.True(t, ok)
	assert.NotEmpty(t, text)
	_, patch := detail.Patch.Content.AsPatch()
	assert.True(t, patch)
	_, err = f.cp.GetMergeReviewFile(agent, read)
	requireMergeRefusal(t, err, "forbidden", "project owner")

	unrelated := *read
	unrelated.File = genhighbay.MergeReviewFileKey(workingCopyFileKey("base.txt"))
	_, err = f.cp.GetMergeReviewFile(f.ctx, &unrelated)
	requireMergeRefusal(t, err, "not_found", "does not change")
	unrelated.File = genhighbay.MergeReviewFileKey(workingCopyFileKey("../base.txt"))
	_, err = f.cp.GetMergeReviewFile(f.ctx, &unrelated)
	requireMergeRefusal(t, err, "unprocessable", "Select a file")

	_, err = f.cp.SaveDiagramLayout(f.ctx, &genhighbay.SaveDiagramLayoutPayload{
		ChangeID: &f.payload.ChangeID, ViewKey: "containers", ViewLayoutJSON: `{"orders":{"x":80,"y":120}}`,
	})
	require.NoError(t, err)
	_, err = f.cp.GetMergeReviewFile(f.ctx, read)
	requireMergeRefusal(t, err, "stale_merge_review", "Reopen Review changes")
	_, err = f.cp.ListMergeReviewFiles(f.ctx, list)
	requireMergeRefusal(t, err, "stale_merge_review", "Reopen Review changes")
	revised, err := f.cp.PrepareMergeReview(f.ctx, p)
	require.NoError(t, err)
	assert.NotEqual(t, review.ID, revised.ID)
	assert.Equal(t, f.payload.ExpectedHeadCommit, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
	assert.NoFileExists(t, filepath.Join(f.repo, diagramLayoutPath))
	assert.NoFileExists(t, filepath.Join(f.repo, "tests.txt"))
}

// TestMergeReviewPagesSearchTheWholeComparison checks bounded responses and
// an exact count from the first page, including matches far past that page.
func TestMergeReviewPagesSearchTheWholeComparison(t *testing.T) {
	t.Parallel()
	f := newMergeFixture(t, "written", "")
	base := productionBuildGit(t, f.repo, "rev-parse", "HEAD")
	require.NoError(t, os.Mkdir(filepath.Join(f.repo, "changes"), 0o700))
	require.NoError(t, os.Mkdir(filepath.Join(f.repo, "tail"), 0o700))
	for i := range 203 {
		f.write(t, fmt.Sprintf("changes/file-%03d.txt", i), "Changed\n")
	}
	f.write(t, "tail/file[1].txt", "Only in the last directory\n")
	productionBuildGit(t, f.repo, "add", "--", "changes", "tail")
	productionBuildGit(t, f.repo, "commit", "-m", "Add the changed paths")
	comparison := committedFileComparison{
		repo: f.repo, scratch: t.TempDir(), before: base,
		after: productionBuildGit(t, f.repo, "rev-parse", "HEAD^{tree}"),
	}
	started := time.Now()
	first, err := mergeReviewFilePage(f.ctx, comparison, 0, nil)
	require.NoError(t, err)
	t.Logf("first page and full count: %s", time.Since(started))
	assert.Equal(t, new(204), first.TotalCount)
	assert.Nil(t, first.PreviousOffset)
	require.Len(t, first.Files, mergeReviewPageSize)
	require.NotNil(t, first.NextOffset)
	assert.Equal(t, mergeReviewPageSize, *first.NextOffset)

	seen := map[genhighbay.MergeReviewFileKey]bool{}
	page, offset := first, 0
	for {
		assert.LessOrEqual(t, len(page.Files), mergeReviewPageSize)
		for _, file := range page.Files {
			assert.False(t, seen[file.File], file.Name)
			seen[file.File] = true
		}
		if page.NextOffset == nil {
			break
		}
		previous := offset
		offset = *page.NextOffset
		page, err = mergeReviewFilePage(f.ctx, comparison, offset, nil)
		require.NoError(t, err)
		assert.Nil(t, page.TotalCount)
		assert.Equal(t, &previous, page.PreviousOffset)
	}
	assert.Len(t, seen, 204)
	assert.Len(t, page.Files, 9)

	started = time.Now()
	page, err = mergeReviewFilePage(f.ctx, comparison, 0, nil)
	require.NoError(t, err)
	t.Logf("return to first page and recount: %s", time.Since(started))
	assert.Equal(t, first.TotalCount, page.TotalCount)
	assert.Equal(t, first.Files, page.Files)
	page, err = mergeReviewFilePage(f.ctx, comparison, 0, new("TAIL/file[1]"))
	require.NoError(t, err)
	assert.Equal(t, new(1), page.TotalCount)
	assert.Nil(t, page.NextOffset)
	require.Len(t, page.Files, 1)
	assert.Equal(t, "tail/file[1].txt", page.Files[0].Name)
	page, err = mergeReviewFilePage(f.ctx, comparison, 0, new("no such file"))
	require.NoError(t, err)
	assert.Equal(t, new(0), page.TotalCount)
	assert.Empty(t, page.Files)
}

// TestApproveAndMergeUsesTheReviewedTree refuses the old comparison before
// saving approval. The refreshed tree lands, and retrying the same action
// reads its receipt after the private review objects have been retired.
func TestApproveAndMergeUsesTheReviewedTree(t *testing.T) {
	t.Parallel()
	f := newUnapprovedMergeFixture(t)
	report := f.writeReport(t, passingReport)
	p := &genhighbay.PrepareMergeReviewPayload{RunID: f.payload.RunID}
	first, err := f.cp.PrepareMergeReview(f.ctx, p)
	require.NoError(t, err)
	_, err = f.cp.SaveDiagramLayout(f.ctx, &genhighbay.SaveDiagramLayoutPayload{
		ChangeID: &f.payload.ChangeID, ViewKey: "containers", ViewLayoutJSON: `{"orders":{"x":80,"y":120}}`,
	})
	require.NoError(t, err)
	action := &genhighbay.ApproveAndMergePayload{ChangeID: f.payload.ChangeID, RunID: p.RunID, ReviewID: first.ID}
	_, err = f.cp.ApproveAndMerge(f.ctx, action)
	requireMergeRefusal(t, err, "stale_merge_review", "Reopen Review changes")
	assert.Empty(t, f.savedApprovalDigest(t))
	assert.Equal(t, f.payload.ExpectedHeadCommit, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))

	current, err := f.cp.PrepareMergeReview(f.ctx, p)
	require.NoError(t, err)
	assert.NotEqual(t, first.ID, current.ID)
	// An incomplete attempt may leave the person to restore this exact
	// branch and tip. Reopening must distinguish their fresh decision from
	// the earlier unconfirmed write even when its tree is unchanged.
	saved, err := f.cp.cards.loadProjectBuilds()
	require.NoError(t, err)
	saved.Current.MergeAttempt = &mergeAttempt{
		TargetID: string(f.payload.TargetID), RunID: p.RunID, ReviewID: current.ID,
		Branch: f.branch, BaseCommit: f.payload.ExpectedHeadCommit,
		Tree: productionBuildGit(t, f.repo, "rev-parse", f.payload.CandidateCommit+"^{tree}"), Unconfirmed: true,
	}
	f.cp.mu.Lock()
	err = f.cp.cards.saveProjectBuilds(saved)
	f.cp.mu.Unlock()
	require.NoError(t, err)
	action.ReviewID = current.ID
	_, err = f.cp.ApproveAndMerge(f.ctx, action)
	requireMergeRefusal(t, err, "stale_merge_review", "Reopen Review changes")
	reopened, err := f.cp.PrepareMergeReview(f.ctx, p)
	require.NoError(t, err)
	assert.NotEqual(t, current.ID, reopened.ID)
	action.ReviewID = reopened.ID
	landed, err := f.cp.ApproveAndMerge(f.ctx, action)
	require.NoError(t, err)
	assert.Equal(t, report.Digest, f.savedApprovalDigest(t))
	assert.FileExists(t, filepath.Join(f.repo, diagramLayoutPath))
	assert.Equal(t, landed.HeadCommit, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))
	retired := filepath.Join(f.cp.cards.dir, mergeReviewDirectory, mergeReviewBuildKey(f.build.Number, f.build.StartedAt))
	assert.NoDirExists(t, retired)

	// A process can stop after saving closure and before removing the
	// private objects. Startup uses the finished record to retire them.
	require.NoError(t, os.MkdirAll(retired, 0o700))
	require.NoError(t, f.cp.cards.recoverClosedMergeReviews())
	assert.NoDirExists(t, retired)

	again, err := f.cp.ApproveAndMerge(f.ctx, action)
	require.NoError(t, err)
	assert.Equal(t, landed, again)
}

// TestPrepareMergeReviewRefreshesChangedGitResult proves that a changed Git
// setting still needs a fresh comparison even when the run and branch match.
func TestPrepareMergeReviewRefreshesChangedGitResult(t *testing.T) {
	t.Parallel()
	f := newMergeFixture(t, "evaluator", "")
	writeTree(t, f.repo, map[string]string{"old/notes.txt": "Existing notes.\n"})
	productionBuildGit(t, f.repo, "add", "--", "old/notes.txt")
	productionBuildGit(t, f.repo, "commit", "-m", "Record the shared directory")
	productionBuildGit(t, f.repo, "switch", "-c", "candidate-directory")
	f.write(t, "old/added.txt", "New notes.\n")
	productionBuildGit(t, f.repo, "add", "--", "old/added.txt")
	productionBuildGit(t, f.repo, "commit", "-m", "Add notes to the original directory")
	f.payload.CandidateCommit = productionBuildGit(t, f.repo, "rev-parse", "HEAD")
	productionBuildGit(t, f.repo, "switch", f.branch)
	productionBuildGit(t, f.repo, "mv", "old", "new")
	productionBuildGit(t, f.repo, "commit", "-m", "Rename the directory on the destination")
	base := productionBuildGit(t, f.repo, "rev-parse", "HEAD")
	f.saveApprovedRun(t)
	productionBuildGit(t, f.repo, "config", "merge.renames", "true")
	productionBuildGit(t, f.repo, "config", "merge.directoryRenames", "false")

	p := &genhighbay.PrepareMergeReviewPayload{RunID: f.payload.RunID}
	first, err := f.cp.PrepareMergeReview(f.ctx, p)
	require.NoError(t, err)
	page, err := f.cp.ListMergeReviewFiles(f.ctx, &genhighbay.ListMergeReviewFilesPayload{RunID: p.RunID, ReviewID: first.ID})
	require.NoError(t, err)
	require.Len(t, page.Files, 1)
	assert.Equal(t, "old/added.txt", page.Files[0].Name)

	productionBuildGit(t, f.repo, "config", "merge.directoryRenames", "true")
	refreshed, err := f.cp.PrepareMergeReview(f.ctx, p)
	require.NoError(t, err)
	require.NotEqual(t, first.ID, refreshed.ID, "refresh prepares the new Git result before an attempted merge")
	assert.Equal(t, first.Destination, refreshed.Destination)
	again, err := f.cp.PrepareMergeReview(f.ctx, p)
	require.NoError(t, err)
	assert.Equal(t, refreshed, again, "a second reader can open the same result")
	page, err = f.cp.ListMergeReviewFiles(f.ctx, &genhighbay.ListMergeReviewFilesPayload{RunID: p.RunID, ReviewID: refreshed.ID})
	require.NoError(t, err)
	require.Len(t, page.Files, 1)
	assert.Equal(t, "new/added.txt", page.Files[0].Name)
	file, err := f.cp.GetMergeReviewFile(f.ctx, &genhighbay.GetMergeReviewFilePayload{
		RunID: p.RunID, ReviewID: refreshed.ID, File: page.Files[0].File,
	})
	require.NoError(t, err)
	text, ok := file.After.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, "New notes.\n", string(text))

	productionBuildGit(t, f.repo, "config", "merge.directoryRenames", "false")
	action := &genhighbay.MergeChangePayload{ChangeID: f.payload.ChangeID, RunID: p.RunID, ReviewID: refreshed.ID}
	_, err = f.cp.MergeChange(f.ctx, action)
	requireMergeRefusal(t, err, "stale_merge_review", "Reopen Review changes")
	assert.Equal(t, base, productionBuildGit(t, f.repo, "rev-parse", f.branch))
	assert.Empty(t, productionBuildGit(t, f.repo, "status", "--porcelain"))

	productionBuildGit(t, f.repo, "config", "merge.directoryRenames", "true")
	_, err = f.cp.MergeChange(f.ctx, action)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(f.repo, "new", "added.txt"))
	assert.NoFileExists(t, filepath.Join(f.repo, "old", "added.txt"))
}

// TestViewsPageRecoversOriginalMergeLanding uses only the run ID after an
// interrupted merge. The original receipt survives later work, a switched
// checkout, and a second browser asking about a newer verification.
func TestViewsPageRecoversOriginalMergeLanding(t *testing.T) {
	t.Parallel()
	f := newMergeFixture(t, "evaluator", "")
	const designPath = "docs/design/index.md"
	writeTree(t, f.repo, map[string]string{designPath: "# Orders\n\nExisting design.\n"})
	productionBuildGit(t, f.repo, "add", "--", designPath)
	productionBuildGit(t, f.repo, "commit", "-m", "Save the project design")
	base := productionBuildGit(t, f.repo, "rev-parse", "HEAD")
	productionBuildGit(t, f.repo, "switch", "-c", "candidate-with-destination", f.payload.CandidateCommit)
	productionBuildGit(t, f.repo, "merge", "--no-ff", "-m", "Bring the design to the candidate", f.branch)
	f.payload.CandidateCommit = productionBuildGit(t, f.repo, "rev-parse", "HEAD")
	assert.Equal(t, base, productionBuildGit(t, f.repo, "rev-parse", "HEAD^2"))
	productionBuildGit(t, f.repo, "switch", f.branch)
	f.saveApprovedRun(t)
	evidence := comparisonFixtureEvidence(t, f)
	approval := f.savedApprovalDigest(t)
	p := &genhighbay.PrepareMergeReviewPayload{RunID: f.payload.RunID}
	review, err := f.cp.PrepareMergeReview(f.ctx, p)
	require.NoError(t, err)
	comparison, err := prepareMergeComparison(f.ctx, f.repo, "", f.branch, base, t.TempDir(), evidence, nil)
	require.NoError(t, err)
	assert.Equal(t, designPath, comparison.designPath)
	f.build.MergeAttempt = &mergeAttempt{
		TargetID: string(f.payload.TargetID), RunID: p.RunID, ReviewID: review.ID,
		Branch: f.branch, BaseCommit: base, Tree: comparison.tree, DesignDocPath: comparison.designPath,
	}
	f.cp.mu.Lock()
	err = f.cp.cards.saveOpenBuild(f.build)
	f.cp.mu.Unlock()
	require.NoError(t, err)
	retry, err := f.cp.PrepareMergeReview(f.ctx, p)
	require.NoError(t, err)
	assert.Equal(t, review, retry, "the recorded attempt had made no Git write yet")
	assert.Equal(t, base, productionBuildGit(t, f.repo, "rev-parse", "HEAD"))

	// Native Git can integrate the candidate before Highbay generates the
	// reviewed design record. That partial result must leave the build open.
	ref := "refs/heads/" + f.branch
	partial := f.payload.CandidateCommit
	require.NotEqual(t, comparison.tree, productionBuildGit(t, f.repo, "rev-parse", partial+"^{tree}"))
	productionBuildGit(t, f.repo, "update-ref", ref, partial, base)
	incomplete, err := f.cp.PrepareMergeReview(f.ctx, p)
	require.NoError(t, err)
	assert.Equal(t, partial, incomplete.Destination.HeadCommit)
	assert.NotEqual(t, review.ID, incomplete.ID)
	stillOpen, err := f.cp.GetWorkspace(f.ctx)
	require.NoError(t, err)
	assert.NotNil(t, stillOpen.OpenBuild)
	assert.Empty(t, stillOpen.Merged)
	assert.Equal(t, partial, productionBuildGit(t, f.repo, "rev-parse", ref))
	productionBuildGit(t, f.repo, "update-ref", ref, base, partial)

	hooks := t.TempDir()
	productionBuildGit(t, f.repo, "config", "core.hooksPath", hooks)
	require.NoError(t, os.WriteFile(filepath.Join(hooks, "post-merge"),
		[]byte("#!/bin/sh\nprintf 'ran\\n' >> recovery-hooks.txt\n"), 0o700))
	landing, err := f.cp.mergeIntoCurrentBranch(f.ctx, f.repo, "", f.branch, base, evidence, nil,
		func(prepared mergeComparison) error {
			assert.Equal(t, comparison.tree, prepared.tree)
			return nil
		})
	require.NoError(t, err)
	assert.Equal(t, new(designPath), landing.DesignDocPath)
	hookCalls, err := os.ReadFile(filepath.Join(f.repo, "recovery-hooks.txt"))
	require.NoError(t, err)

	// A branch with the same tree but independent history is not the landing.
	unrelated := productionBuildGit(t, f.repo, "commit-tree", comparison.tree, "-p", base, "-m", "Independent tree")
	productionBuildGit(t, f.repo, "update-ref", ref, unrelated, landing.HeadCommit)
	before, err := f.cp.PrepareMergeReview(f.ctx, p)
	require.NoError(t, err)
	assert.Equal(t, unrelated, before.Destination.HeadCommit)
	assert.NotEqual(t, review.ID, before.ID)
	assert.Equal(t, unrelated, productionBuildGit(t, f.repo, "rev-parse", ref))
	productionBuildGit(t, f.repo, "update-ref", ref, landing.HeadCommit, unrelated)

	f.write(t, "later.txt", "Work after the original landing.\n")
	productionBuildGit(t, f.repo, "add", "--", "later.txt")
	productionBuildGit(t, f.repo, "commit", "-m", "Keep working after the landing")
	later := productionBuildGit(t, f.repo, "rev-parse", ref)
	productionBuildGit(t, f.repo, "switch", "-c", "another-checkout", base)
	cleanup := make(chan struct{}, 1)
	f.team.onStop = func(context.Context) error {
		select {
		case cleanup <- struct{}{}:
		default:
		}
		return nil
	}
	ps := startPageServer(t, f.cp)
	runPageScript(t, ps, map[string]any{
		"change": f.payload.ChangeID, "run": p.RunID, "branch": f.branch,
	}, `
const search = "?change=" + input.change + "&verdict=" + input.run;
const route = "/verifications/" + input.run + "/merge-review";
const pages = await Promise.all([
  openPage(origin, {link: input.link, search}),
  openPage(origin, {link: input.link + "-1", search}),
]);
try {
  await until(() => pages.some(page => page.sent("POST", route).length === 1),
    "neither fresh Validate session asked to prepare the interrupted result");
  for (const page of pages) {
    await until(() => page.text("main h1") === "Merged into " + input.branch,
      "the fresh Validate session did not read the original merge receipt");
    expect(!page.$$("main button").some(button =>
      ["Merge", "Approve and merge", "Retry comparison", "Refresh comparison"].includes(button.textContent.trim())),
      "a settled merge still presents a merge or comparison action");
  }
} finally {
  for (const page of pages) page.close();
}
`)
	offer := writeTargetVerificationFixture(t, f.cp, f.build, evidence.run.State.Report)
	require.NotEqual(t, p.RunID, offer.RunID)

	for _, runID := range []string{p.RunID, offer.RunID} {
		_, err := f.cp.PrepareMergeReview(f.ctx, &genhighbay.PrepareMergeReviewPayload{RunID: runID})
		requireMergeRefusal(t, err, "merge_already_recorded", f.branch)
	}
	workspace, err := f.cp.GetWorkspace(f.ctx)
	require.NoError(t, err)
	assert.Nil(t, workspace.OpenBuild)
	require.Len(t, workspace.Merged, 1)
	assert.Equal(t, p.RunID, workspace.Merged[0].RunID)
	assert.Equal(t, &genhighbay.BranchCommit{Branch: f.branch, HeadCommit: landing.HeadCommit}, workspace.Merged[0].Landing)
	assert.Equal(t, approval, f.savedApprovalDigest(t))
	assert.Equal(t, later, productionBuildGit(t, f.repo, "rev-parse", ref))
	assert.Equal(t, "another-checkout", productionBuildGit(t, f.repo, "branch", "--show-current"))
	select {
	case <-cleanup:
	case <-time.After(time.Second):
		t.Fatal("recovery did not request worker cleanup")
	}
	assert.Equal(t, []BuildIdentity{f.identity()}, f.team.stopped, "fresh preparations close the build once")
	result, err := f.cp.ApproveAndMerge(f.ctx, &genhighbay.ApproveAndMergePayload{
		ChangeID: f.payload.ChangeID, RunID: p.RunID, ReviewID: review.ID,
	})
	require.NoError(t, err)
	assert.Equal(t, new(designPath), result.DesignDocPath)
	assert.Equal(t, landing.HeadCommit, result.HeadCommit)
	currentCalls, err := os.ReadFile(filepath.Join(f.repo, "recovery-hooks.txt"))
	require.NoError(t, err)
	assert.Equal(t, hookCalls, currentCalls, "recovery and retry cannot run Git hooks")
}

// testApplyMerge drives the transaction owner with the exact fixture inputs.
// Public authorization and review binding are covered by the owner tests.
func testApplyMerge(
	t *testing.T, c *ControlPlane, ctx context.Context, request *mergeSelection,
) (*genhighbay.MergedBranch, error) {
	t.Helper()
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	owner, _ := PrincipalFromContext(ctx)
	selection := testReviewedSelection(t, c, ctx, owner, request)
	return c.mergeAndFinish(ctx, team, owner, &selection)
}

// testApproveMerge calls the approval and integration owners with fixed
// fixture inputs, including cases the public prepare action would refuse.
func testApproveMerge(
	t *testing.T, c *ControlPlane, ctx context.Context, request *mergeSelection,
) (*genhighbay.MergedBranch, error) {
	t.Helper()
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	owner, _ := PrincipalFromContext(ctx)
	selection := testReviewedSelection(t, c, ctx, owner, request)
	return c.approveSelectedAndMerge(ctx, team, owner, &selection)
}

// testReviewedSelection creates the expected Git tree for a selection the
// fixture can prepare. Invalid or deliberately busy inputs are left for the
// transaction's earlier admission checks, before it can attempt a write.
func testReviewedSelection(
	t *testing.T, c *ControlPlane, ctx context.Context, owner Principal, request *mergeSelection,
) mergeSelection {
	t.Helper()
	p := *request
	p.ReviewID = genhighbay.MergeReviewID(mergeReviewID(p.RunID, p.TargetBranch+"\x00"+p.ExpectedHeadCommit))
	if !c.workspaceMu.TryRLock() {
		return p
	}
	defer c.workspaceMu.RUnlock()
	if !c.mu.TryRLock() {
		return p
	}
	defer c.mu.RUnlock()
	req, observed, err := verifyrun.Read(c.runsDir, p.RunID)
	if err != nil {
		return p
	}
	inputs, _, err := c.selectMergeReview(ctx, owner, verifyrun.Run{Request: req, State: observed})
	if err != nil || inputs.branch != p.TargetBranch || inputs.base != p.ExpectedHeadCommit {
		return p
	}
	comparison, err := prepareMergeComparison(ctx, inputs.repo, inputs.prefix, inputs.branch, inputs.base,
		t.TempDir(), inputs.evidence, inputs.layouts)
	if err == nil {
		p.ExpectedTree = comparison.tree
	}
	return p
}
