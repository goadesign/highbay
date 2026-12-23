// This file exercises one working copy review through the worker and owner APIs.
package controlplane

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBuilderCopyReviewKeepsChangesAndRenewsNotice proves that one observed
// conflict survives re-reads and accepts an owner recheck without rewriting Git.
func TestBuilderCopyReviewKeepsChangesAndRenewsNotice(t *testing.T) {
	t.Parallel()
	opts := Options{
		WorkspaceDir: t.TempDir(), CardsDir: t.TempDir(),
		CheckHelper: testCheckHelper(t), CheckTimeout: time.Minute,
	}
	cp := newBuildControlPlane(t, opts)
	owner := "alice@example.com"
	user := asCaller(owner, CallerUser)
	builder := asCaller(owner, CallerBuilder)
	card := buildableChange(t, cp, "refunds")
	saved := numberedTargetFixture(t, cp, card, 1)
	generatedBase := writeAssignmentInventoryFixture(t, cp, saved.Base, shopInventoryFixture)
	saved.BaseCommits[0], saved.Targets[0].BaseCommit = generatedBase, generatedBase
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	targetID := genhighbay.BuildTargetID(saved.AttemptID)
	branch := testwriter.SliceBranch(1, "shop")
	copy, err := testwriter.MakeCopy(user, cp.currentWorkspaceDir(), testwriter.BuilderSlotRole(0), branch, generatedBase)
	require.NoError(t, err)
	dir := copy.Project()
	productionBuildGit(t, dir, "switch", "-c", "keep-local-work")
	writeWorkspaceFiles(t, dir, map[string]string{"staged.txt": "staged version\n"})
	productionBuildGit(t, dir, "add", "staged.txt")
	writeWorkspaceFiles(t, dir, map[string]string{
		"staged.txt": "unstaged version\n", "untracked.txt": "untracked work\n",
	})
	staged := productionBuildGit(t, dir, "show", ":staged.txt")
	dirty := productionBuildGit(t, dir, "status", "--porcelain=v1")
	original, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)

	mcp := httptest.NewServer(NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
		return Principal{ID: owner, CallerID: "builder", Kind: CallerBuilder}, nil
	}))
	defer mcp.Close()
	message, result := mcpToolCall(t, mcp.URL, "fixture", "get_builder_assignment", `{}`)
	assert.Empty(t, result)
	assert.Contains(t, message, "Affected paths (2)")
	assert.Contains(t, message, branch)
	assert.Contains(t, message, generatedBase)
	assert.Contains(t, message, "Highbay kept the copy and asked the person")
	assert.False(t, listToolNames(t, mcp.URL, "fixture")["check_build_working_copy"])
	mcp.Close()
	require.NoError(t, cp.Close())
	cp = newBuildControlPlane(t, opts)

	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, workspace.OpenBuild)
	require.Len(t, workspace.OpenBuild.TargetProgress.WorkerBlockers, 1)
	block, ok := workspace.OpenBuild.TargetProgress.WorkerBlockers[0].Blocker.AsWorkingCopyReview()
	require.True(t, ok)
	require.Len(t, workspace.Waiting, 1)
	request, ok := workspace.Waiting[0].Request.AsWorkingCopyReview()
	require.True(t, ok)
	assert.Equal(t, targetID, request.TargetID)
	assert.Equal(t, block.ID, request.ReviewID)
	assert.Equal(t, 2, block.PathCount)
	assert.Equal(t, []string{"staged.txt", "untracked.txt"}, block.Paths)

	detail, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	started, ok := detail.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, workspace.OpenBuild.TargetProgress.WorkerBlockers, started.TargetProgress.WorkerBlockers)

	recheck := &genhighbay.CheckBuildWorkingCopyPayload{TargetID: targetID, ReviewID: block.ID}
	before := readBuildFile(t, cp, card.ChangeID)
	_, err = getBuilderMaterial(cp, builder)
	assertRefused(t, err, "working_copy_busy")
	assert.ErrorContains(t, err, "asked the person to review the changes")
	_, err = cp.CheckProject(builder)
	assertRefused(t, err, "working_copy_busy")
	assert.ErrorContains(t, err, "asked the person to review the changes")
	assert.Equal(t, before, readBuildFile(t, cp, card.ChangeID))
	assert.Equal(t, staged, productionBuildGit(t, dir, "show", ":staged.txt"))
	assert.Equal(t, dirty, productionBuildGit(t, dir, "status", "--porcelain=v1"))

	stale := *recheck
	stale.TargetID = genhighbay.BuildTargetID("ffffffffffffffffffffffffffffffff")
	_, err = cp.CheckBuildWorkingCopy(user, &stale)
	var changed *genhighbay.BuildTargetChanged
	require.ErrorAs(t, err, &changed)
	assert.Equal(t, targetID, changed.Target.ID)
	blocked, err := cp.CheckBuildWorkingCopy(user, recheck)
	require.NoError(t, err)
	assert.Equal(t, workspace.OpenBuild.TargetProgress.WorkerBlockers, blocked.WorkerBlockers)
	assert.Equal(t, before, readBuildFile(t, cp, card.ChangeID))
	assert.Equal(t, staged, productionBuildGit(t, dir, "show", ":staged.txt"))
	assert.Equal(t, dirty, productionBuildGit(t, dir, "status", "--porcelain=v1"))
	assert.Equal(t, "keep-local-work", productionBuildGit(t, dir, "branch", "--show-current"))

	// A completed observation refreshes the existing review when new work appears.
	writeWorkspaceFiles(t, dir, map[string]string{"later.txt": "preserve this work too\n"})
	updated, err := cp.CheckBuildWorkingCopy(user, recheck)
	require.NoError(t, err)
	require.Len(t, updated.WorkerBlockers, 1)
	latest, ok := updated.WorkerBlockers[0].Blocker.AsWorkingCopyReview()
	require.True(t, ok)
	assert.Equal(t, block.ID, latest.ID)
	assert.Equal(t, []string{"later.txt", "staged.txt", "untracked.txt"}, latest.Paths)
	assert.Equal(t, 3, latest.PathCount)
	beforeBusy := readBuildFile(t, cp, card.ChangeID)
	beforeNotices, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)

	// The person keeps their changes on the chosen branch. A recheck leaves
	// that branch in place and the Builder later joins the assigned branch.
	productionBuildGit(t, dir, "add", "staged.txt", "untracked.txt", "later.txt")
	productionBuildGit(t, dir, "commit", "-m", "Preserve the person's changes")
	preserved := productionBuildGit(t, dir, "rev-parse", "HEAD")
	productionBuildGit(t, dir, "switch", branch)
	base := productionBuildGit(t, dir, "rev-parse", "HEAD")
	gitDir := productionBuildGit(t, dir, "rev-parse", "--path-format=absolute", "--git-dir")
	lock := filepath.Join(gitDir, "index.lock")
	require.NoError(t, os.WriteFile(lock, nil, 0o600))
	t.Cleanup(func() {
		if err := os.Remove(lock); err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
	})
	_, err = cp.CheckBuildWorkingCopy(user, &stale)
	require.ErrorAs(t, err, &changed, "a stale target takes precedence over a busy copy")
	_, err = cp.CheckBuildWorkingCopy(user, recheck)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, "index lock")
	assert.True(t, bytes.Equal(beforeBusy, readBuildFile(t, cp, card.ChangeID)), "a busy check preserves the saved record")
	assert.Equal(t, base, productionBuildGit(t, dir, "rev-parse", "HEAD"))
	_, err = os.Stat(lock)
	require.NoError(t, err, "the recheck leaves the lock in place")
	require.NoError(t, os.Remove(lock))

	// A merge stopped before committing remains a Git operation even after
	// its command exits. The owner can recover it and retry the same review.
	productionBuildGit(t, dir, "merge", "--no-ff", "--no-commit", "keep-local-work")
	_, err = cp.CheckBuildWorkingCopy(user, recheck)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, "unfinished Git merge")
	assert.True(t, bytes.Equal(beforeBusy, readBuildFile(t, cp, card.ChangeID)), "a busy check preserves the saved record")
	assert.Equal(t, preserved, productionBuildGit(t, dir, "rev-parse", "MERGE_HEAD"))
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Equal(t, updated.WorkerBlockers, workspace.OpenBuild.TargetProgress.WorkerBlockers)
	waiting, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.Equal(t, beforeNotices.Unread, waiting.Unread, "a busy recheck does not notify the Builder")
	productionBuildGit(t, dir, "merge", "--abort")
	productionBuildGit(t, dir, "switch", "keep-local-work")
	progress, err := cp.CheckBuildWorkingCopy(user, recheck)
	require.NoError(t, err)
	assert.Empty(t, progress.WorkerBlockers)
	assert.Equal(t, preserved, productionBuildGit(t, dir, "rev-parse", "HEAD"))
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, workspace.Waiting)

	resumed, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.Len(t, resumed.Unread, len(original.Unread))
	assert.Contains(t, resumed.Unread, AssignmentGeneration{
		Role: "builder", Handle: "builder", ChangeID: card.ChangeID,
		Generation: "copy-review-" + string(block.ID), NoticeKind: NoticeBuilderCopyReady,
		Delivery: AssignmentUnreadWork,
	})
	_, err = cp.CheckBuildWorkingCopy(user, recheck)
	require.NoError(t, err)
	replay, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.Equal(t, resumed.Unread, replay.Unread)

	assigned, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	assert.True(t, assigned.Read)
	assert.Equal(t, branch, productionBuildGit(t, dir, "branch", "--show-current"))
	assert.Equal(t, preserved, productionBuildGit(t, dir, "rev-parse", "keep-local-work"))
	assert.Empty(t, mustOpenBuildFile(t, cp).CopyReviews)
}

// TestBuilderResolvesConflictsOnAssignedBranch checks that a failed automatic
// rebase reports the Builder's recovery step and leaves its copy untouched.
func TestBuilderResolvesConflictsOnAssignedBranch(t *testing.T) {
	t.Parallel()
	cp := newBuildControlPlane(t, Options{CardsDir: t.TempDir()})
	workspace := cp.currentWorkspaceDir()
	const path = "services/shop/conflict.go"
	writeWorkspaceFiles(t, workspace, map[string]string{path: "package shop\nconst Version = 0\n"})
	commitAllForLayoutTest(t, workspace)
	card := buildableChange(t, cp, "refunds")
	saved := numberedTargetFixture(t, cp, card, 1)
	branch := testwriter.SliceBranch(saved.Number, "shop")
	copy, err := testwriter.MakeCopy(t.Context(), workspace, testwriter.BuilderSlotRole(0), branch, saved.Base)
	require.NoError(t, err)
	const authored = "package shop\nconst Version = 1\n"
	writeWorkspaceFiles(t, copy.Project(), map[string]string{path: authored})
	builderHead := commitAllForLayoutTest(t, copy.Project())

	baseCopy := t.TempDir()
	baseBranch := testwriter.BaseBranch(saved.Number, 1)
	productionBuildGit(t, workspace, "worktree", "add", "--quiet", "-b", baseBranch, baseCopy, saved.Base)
	writeWorkspaceFiles(t, baseCopy, map[string]string{
		path: "package shop\nconst Version = 2\n", "gen/highbay_imports.json": shopInventoryFixture,
	})
	newBase := commitAllForLayoutTest(t, baseCopy)
	saved.BaseGeneration = 1
	saved.BaseCommits[1] = newBase
	saved.Slices[0].PendingBaseGen = &saved.BaseGeneration
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})

	builder := asCaller("alice@example.com", CallerBuilder)
	_, err = getBuilderMaterial(cp, builder)
	var refusal *genhighbay.CopyOffBranch
	require.ErrorAs(t, err, &refusal)
	assert.Contains(t, refusal.Message, baseBranch+" ("+newBase+")")
	assert.Contains(t, refusal.Message, testwriter.ShownName(path))
	assert.Contains(t, refusal.Message, "Highbay kept the copy")
	assert.Contains(t, refusal.Message, "resolve conflicts within your handwritten files under services/shop/")
	assert.Contains(t, refusal.Message, "call get_builder_assignment again")
	assert.Equal(t, builderHead, productionBuildGit(t, copy.Project(), "rev-parse", "HEAD"))
	assert.Empty(t, productionBuildGit(t, copy.Project(), "status", "--porcelain=v1"))
	assertFileContent(t, filepath.Join(copy.Project(), path), authored)
	current := mustOpenBuildFile(t, cp)
	assert.Empty(t, current.CopyReviews)
	assert.Equal(t, []string{path}, current.Slices[0].ConflictPaths)
}
