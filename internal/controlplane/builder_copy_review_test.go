// This file exercises one working copy review through the worker and owner APIs.
package controlplane

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
	assert.Nil(t, block.IgnoredPathCount, "an ordinary-only saved review reopens without an ignored finding")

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
	// The passing check's save publishes the resumed review; a failed flush
	// after it is a fault, never the unavailable that says nothing changed.
	failNextBuildFlush(cp)
	_, err = cp.CheckBuildWorkingCopy(user, recheck)
	assertRefusalSays(t, err, "fault", "a disk error means restarting this computer can undo it")
	assert.Equal(t, preserved, productionBuildGit(t, dir, "rev-parse", "HEAD"))
	workspace, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.Empty(t, workspace.OpenBuild.TargetProgress.WorkerBlockers)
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

// TestBuilderCopyReviewChecksIgnoredFilesAtTheAssignedTip verifies mixed
// findings, read-only pagination, and an owner recheck after the branch moves.
func TestBuilderCopyReviewChecksIgnoredFilesAtTheAssignedTip(t *testing.T) {
	t.Parallel()

	const initialCount = 17
	const laterCount = 52
	const work = "builder-notes.txt"
	const disjoint = "eval/gen/shop/assets/local-notes"
	const local = "keep this local evaluator work\n"
	cp := newBuildControlPlane(t, Options{CardsDir: t.TempDir()})
	workspace := cp.currentWorkspaceDir()
	writeWorkspaceFiles(t, workspace, map[string]string{".gitignore": "/eval/gen/\n"})
	commitAllForLayoutTest(t, workspace)
	user := asCaller("alice@example.com", CallerUser)
	builder := asCaller("alice@example.com", CallerBuilder)
	card := buildableChange(t, cp, "refunds")
	saved := numberedTargetFixture(t, cp, card, 1)
	base := writeAssignmentInventoryFixture(t, cp, saved.Base, shopInventoryFixture)
	saved.BaseCommits[0], saved.Targets[0].BaseCommit = base, base
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})

	branch := testwriter.SliceBranch(1, "shop")
	copy, err := testwriter.MakeCopy(t.Context(), workspace, testwriter.BuilderSlotRole(0), branch, base)
	require.NoError(t, err)
	dir := copy.Project()
	paths := make([]string, laterCount)
	for i := range paths {
		paths[i] = fmt.Sprintf("eval/gen/shop/assets/input-%02d", i)
	}
	addIncoming := func(paths []string) string {
		t.Helper()
		incoming := make(map[string]string, len(paths))
		for _, path := range paths {
			incoming[path] = "incoming file\n"
		}
		writeWorkspaceFiles(t, dir, incoming)
		productionBuildGit(t, dir, "add", "-f", "--", "eval/gen")
		return commitAllForLayoutTest(t, dir)
	}
	first := addIncoming(paths[:initialCount])
	productionBuildGit(t, dir, "switch", "-c", "updated-assignment")
	updated := addIncoming(paths[initialCount:])
	productionBuildGit(t, dir, "switch", "-c", "keep-local-work", base)
	localFiles := map[string]string{work: "ordinary notes\n", disjoint: local}
	for _, path := range paths {
		localFiles[path] = local
	}
	writeWorkspaceFiles(t, dir, localFiles)
	require.Equal(t, "?? "+work, productionBuildGit(t, dir, "status", "--porcelain=v1"))

	// An interrupted switch can install an incoming index entry before moving
	// HEAD. A Git lock can delay the review without exposing the local path.
	incoming := productionBuildGit(t, dir, "rev-parse", first+":"+paths[0])
	productionBuildGit(t, dir, "update-index", "--add", "--cacheinfo", "100644,"+incoming+","+paths[0])
	index := productionBuildGit(t, dir, "rev-parse", "--path-format=absolute", "--git-path", "index")
	lock := index + ".lock"
	require.NoError(t, os.WriteFile(lock, nil, 0o600))
	t.Cleanup(func() {
		if err := os.Remove(lock); err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
	})
	_, err = getBuilderMaterial(cp, builder)
	var refusal *genhighbay.CopyOffBranch
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, 1, refusal.UncommittedCount)
	assert.Equal(t, []string{work}, refusal.Uncommitted)
	assert.Contains(t, refusal.Message, "index lock")
	assert.NotContains(t, refusal.Message, paths[0])
	assert.FileExists(t, lock)
	assert.Empty(t, mustOpenBuildFile(t, cp).CopyReviews)
	require.NoError(t, os.Remove(lock))
	productionBuildGit(t, dir, "update-index", "--force-remove", "--", paths[0])

	_, err = getBuilderMaterial(cp, builder)
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, 1, refusal.UncommittedCount)
	assert.Equal(t, []string{work}, refusal.Uncommitted)
	assert.NotContains(t, refusal.Message, paths[0])
	assert.NotContains(t, refusal.Message, local)

	state, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, state.OpenBuild)
	require.Len(t, state.OpenBuild.TargetProgress.WorkerBlockers, 1)
	review, ok := state.OpenBuild.TargetProgress.WorkerBlockers[0].Blocker.AsWorkingCopyReview()
	require.True(t, ok)
	assert.Equal(t, []string{work}, review.Paths)
	require.NotNil(t, review.IgnoredPathCount)
	assert.Equal(t, initialCount, *review.IgnoredPathCount)

	targetID := genhighbay.BuildTargetID(saved.AttemptID)
	list := &genhighbay.ListBuildIgnoredCollisionPathsPayload{TargetID: targetID, ReviewID: review.ID}
	recheck := &genhighbay.CheckBuildWorkingCopyPayload{TargetID: targetID, ReviewID: review.ID}
	t.Run("stale target", func(t *testing.T) {
		request := *list
		request.TargetID = genhighbay.BuildTargetID(strings.Repeat("0", 32))
		_, err := cp.ListBuildIgnoredCollisionPaths(user, &request)
		var changed *genhighbay.BuildTargetChanged
		require.ErrorAs(t, err, &changed)
		require.NotNil(t, changed.Target)
		assert.Equal(t, targetID, changed.Target.ID)
	})
	for _, invalid := range []struct {
		name   string
		modify func(*genhighbay.ListBuildIgnoredCollisionPathsPayload)
		want   string
	}{
		{"closed review", func(p *genhighbay.ListBuildIgnoredCollisionPathsPayload) {
			p.ReviewID = genhighbay.WorkingCopyReviewID(strings.Repeat("0", 32))
		}, "not_found"},
		{"invalid cursor", func(p *genhighbay.ListBuildIgnoredCollisionPathsPayload) {
			p.Cursor = new("invalid")
		}, "unprocessable"},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			request := *list
			invalid.modify(&request)
			_, err := cp.ListBuildIgnoredCollisionPaths(user, &request)
			assertRefused(t, err, invalid.want)
		})
	}
	t.Run("copy in use", func(t *testing.T) {
		cp.builderSlotTurns[0] <- struct{}{}
		defer func() { <-cp.builderSlotTurns[0] }()
		_, err := cp.ListBuildIgnoredCollisionPaths(user, list)
		assertRefused(t, err, "conflict")
		assert.NotContains(t, strings.ToLower(err.Error()), "check")
	})
	t.Run("copy unavailable", func(t *testing.T) {
		asRemoved := filepath.Join(t.TempDir(), "copy")
		require.NoError(t, os.Rename(copy.Dir(), asRemoved))
		t.Cleanup(func() { require.NoError(t, os.Rename(asRemoved, copy.Dir())) })
		_, err := cp.ListBuildIgnoredCollisionPaths(user, list)
		assertRefused(t, err, "unavailable")
		assert.NotContains(t, strings.ToLower(err.Error()), "check")
	})
	page, err := cp.ListBuildIgnoredCollisionPaths(user, list)
	require.NoError(t, err)
	assert.Equal(t, paths[:initialCount], page.Paths)
	assert.Equal(t, initialCount, page.Total)
	assert.Nil(t, page.NextCursor)

	// The incoming index entry still cannot make the local file previewable
	// when the owner checks the working copy again.
	productionBuildGit(t, dir, "update-index", "--add", "--cacheinfo", "100644,"+incoming+","+paths[0])
	mixedIndex, err := os.ReadFile(index)
	require.NoError(t, err)
	progress, err := cp.CheckBuildWorkingCopy(user, recheck)
	require.NoError(t, err)
	require.Len(t, progress.WorkerBlockers, 1)
	mixed, ok := progress.WorkerBlockers[0].Blocker.AsWorkingCopyReview()
	require.True(t, ok)
	assert.Equal(t, []string{work}, mixed.Paths)
	assert.Equal(t, 1, mixed.PathCount)
	assert.NotContains(t, builderCopyReviewMessage(*mixed), paths[0])

	// Pausing keeps the saved review and the same Needs you entry. Reading
	// either kind of file evidence during the pause never renews the assignment.
	paused, err := cp.PauseBuild(user, &genhighbay.PauseBuildPayload{TargetID: targetID})
	require.NoError(t, err)
	require.True(t, paused.Paused)
	require.Equal(t, progress.WorkerBlockers, paused.WorkerBlockers)
	state, err = cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, state.OpenBuild)
	assert.Equal(t, paused.WorkerBlockers, state.OpenBuild.TargetProgress.WorkerBlockers)
	require.Len(t, state.Waiting, 1)
	request, ok := state.Waiting[0].Request.AsWorkingCopyReview()
	require.True(t, ok)
	assert.Equal(t, targetID, request.TargetID)
	assert.Equal(t, mixed.ID, request.ReviewID)
	detail, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	started, ok := detail.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, paused.WorkerBlockers, started.TargetProgress.WorkerBlockers)
	pausedBuild := readBuildFile(t, cp, card.ChangeID)
	_, err = cp.CheckBuildWorkingCopy(user, recheck)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, "Resume the build")
	// The saved pause already determines the reason the Builder receives.
	cp.assignmentWait, cp.assignmentPoll = 400*time.Millisecond, 20*time.Millisecond
	waiting, err := cp.GetBuilderAssignment(builder)
	cp.assignmentWait, cp.assignmentPoll = 0, 0
	require.NoError(t, err)
	worker, ok := waiting.Work.AsWaiting()
	require.True(t, ok)
	assert.Equal(t, workerWaitOwner, worker.Reason)
	for _, caller := range []context.Context{builder, asCaller("bob@example.com", CallerUser)} {
		_, err = cp.ListBuildIgnoredCollisionPaths(caller, list)
		assertRefused(t, err, "forbidden")
	}
	// While paused, read-only path refusals report the Git or lock reason without
	// suggesting Check again or Resume.
	require.NoError(t, os.WriteFile(lock, nil, 0o600))
	_, err = cp.ListBuildIgnoredCollisionPaths(user, list)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, "Wait for the lock to clear.")
	assert.NotContains(t, strings.ToLower(err.Error()), "check")
	assert.NotContains(t, strings.ToLower(err.Error()), "resume")
	require.NoError(t, os.Remove(lock))

	gitDir := productionBuildGit(t, dir, "rev-parse", "--path-format=absolute", "--git-dir")
	mergeHead := filepath.Join(gitDir, "MERGE_HEAD")
	require.NoError(t, os.WriteFile(mergeHead, []byte(incoming+"\n"), 0o600))
	t.Cleanup(func() {
		if err := os.Remove(mergeHead); err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
	})
	_, err = cp.ListBuildIgnoredCollisionPaths(user, list)
	assertRefused(t, err, "conflict")
	assert.ErrorContains(t, err, "unfinished Git merge. Resolve it in Git before retrying.")
	assert.NotContains(t, strings.ToLower(err.Error()), "check")
	assert.NotContains(t, strings.ToLower(err.Error()), "resume")
	require.NoError(t, os.Remove(mergeHead))

	page, err = cp.ListBuildIgnoredCollisionPaths(user, list)
	require.NoError(t, err)
	assert.Equal(t, initialCount-1, page.Total)
	assert.Equal(t, paths[1:initialCount], page.Paths)

	files, err := cp.ListBuildWorkingCopyFiles(user, &genhighbay.ListBuildWorkingCopyFilesPayload{
		TargetID: targetID, ServiceKey: "shop",
	})
	require.NoError(t, err)
	require.Len(t, files.Files, 1)
	assert.Equal(t, work, files.Files[0].Name)
	require.Len(t, files.LastCheckMatches, 1)
	assert.Equal(t, work, files.LastCheckMatches[0].Name)
	private, err := cp.GetBuildWorkingCopyFile(user, &genhighbay.GetBuildWorkingCopyFilePayload{
		TargetID: targetID, ServiceKey: "shop", File: gitPathKey(paths[0]), Revision: files.Revision,
	})
	assertRefused(t, err, "working_copy_file_missing")
	assert.Nil(t, private)
	ordinary, err := cp.GetBuildWorkingCopyFile(user, &genhighbay.GetBuildWorkingCopyFilePayload{
		TargetID: targetID, ServiceKey: "shop", File: gitPathKey(work), Revision: files.Revision,
	})
	require.NoError(t, err)
	text, ok := ordinary.Current.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, "ordinary notes\n", string(text))
	afterRead, err := os.ReadFile(index)
	require.NoError(t, err)
	assert.Equal(t, mixedIndex, afterRead)
	assert.Equal(t, base, productionBuildGit(t, dir, "rev-parse", "HEAD"))
	assertFileContent(t, filepath.Join(dir, paths[0]), local)
	assert.Equal(t, pausedBuild, readBuildFile(t, cp, card.ChangeID))
	resumed, err := cp.ResumeBuild(user, &genhighbay.ResumeBuildPayload{TargetID: targetID})
	require.NoError(t, err)
	assert.False(t, resumed.Paused)
	assert.Equal(t, targetID, resumed.Target.ID)
	assert.Equal(t, paused.WorkerBlockers, resumed.WorkerBlockers)
	productionBuildGit(t, dir, "update-index", "--force-remove", "--", paths[0])
	_, err = cp.CheckBuildWorkingCopy(user, recheck)
	require.NoError(t, err)

	// The live GET sees the new assigned tip immediately and leaves the
	// 17-path review and its assignment notice exactly as last checked.
	before := readBuildFile(t, cp, card.ChangeID)
	productionBuildGit(t, dir, "update-ref", "refs/heads/"+branch, updated, first)
	page, err = cp.ListBuildIgnoredCollisionPaths(user, list)
	require.NoError(t, err)
	assert.Equal(t, laterCount, page.Total)
	assert.Equal(t, paths[:filePageSize], page.Paths)
	require.NotNil(t, page.NextCursor)
	continuation := *list
	continuation.Cursor = page.NextCursor
	tail, err := cp.ListBuildIgnoredCollisionPaths(user, &continuation)
	require.NoError(t, err)
	assert.Equal(t, paths[filePageSize:], tail.Paths)
	assert.Nil(t, tail.NextCursor)

	backup := t.TempDir()
	moveOut := func(path string) {
		t.Helper()
		require.NoError(t, os.Rename(filepath.Join(dir, path), filepath.Join(backup, filepath.Base(path))))
	}
	moveOut(paths[0])
	_, err = cp.ListBuildIgnoredCollisionPaths(user, &continuation)
	assertRefused(t, err, "conflict")
	page, err = cp.ListBuildIgnoredCollisionPaths(user, list)
	require.NoError(t, err)
	assert.Equal(t, laterCount-1, page.Total)
	assert.Equal(t, paths[1:filePageSize+1], page.Paths)
	assert.Equal(t, before, readBuildFile(t, cp, card.ChangeID))
	assert.Equal(t, base, productionBuildGit(t, dir, "rev-parse", "HEAD"))

	progress, err = cp.CheckBuildWorkingCopy(user, recheck)
	require.NoError(t, err)
	require.Len(t, progress.WorkerBlockers, 1)
	current, ok := progress.WorkerBlockers[0].Blocker.AsWorkingCopyReview()
	require.True(t, ok)
	assert.Equal(t, review.ID, current.ID)
	assert.Equal(t, []string{work}, current.Paths)
	require.NotNil(t, current.IgnoredPathCount)
	assert.Equal(t, laterCount-1, *current.IgnoredPathCount)
	productionBuildGit(t, dir, "add", "--", work)
	preserved := commitAllForLayoutTest(t, dir)
	progress, err = cp.CheckBuildWorkingCopy(user, recheck)
	require.NoError(t, err)
	require.Len(t, progress.WorkerBlockers, 1)
	current, ok = progress.WorkerBlockers[0].Blocker.AsWorkingCopyReview()
	require.True(t, ok)
	assert.Equal(t, review.ID, current.ID)
	assert.Empty(t, current.Paths)
	require.NotNil(t, current.IgnoredPathCount)

	for _, path := range paths[1:] {
		moveOut(path)
	}
	page, err = cp.ListBuildIgnoredCollisionPaths(user, list)
	require.NoError(t, err)
	assert.Zero(t, page.Total)
	_, err = getBuilderMaterial(cp, builder)
	assertRefused(t, err, "working_copy_busy")

	progress, err = cp.CheckBuildWorkingCopy(user, recheck)
	require.NoError(t, err)
	assert.Empty(t, progress.WorkerBlockers)
	_, err = cp.ListBuildIgnoredCollisionPaths(user, list)
	assertRefused(t, err, "not_found")
	repeated, err := cp.CheckBuildWorkingCopy(user, recheck)
	require.NoError(t, err)
	assert.Empty(t, repeated.WorkerBlockers)
	assert.Equal(t, "keep-local-work", productionBuildGit(t, dir, "branch", "--show-current"))
	_, err = getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	assert.Equal(t, updated, productionBuildGit(t, dir, "rev-parse", "HEAD"))
	assert.Equal(t, preserved, productionBuildGit(t, dir, "rev-parse", "keep-local-work"))
	assert.Empty(t, mustOpenBuildFile(t, cp).CopyReviews)
	assertFileContent(t, filepath.Join(dir, disjoint), local)
	assertFileContent(t, filepath.Join(backup, filepath.Base(paths[0])), local)
	// Once the Builder is on the assigned branch the incoming file belongs
	// to the assignment and the same ordinary preview may show it.
	files, err = cp.ListBuildWorkingCopyFiles(user, &genhighbay.ListBuildWorkingCopyFilesPayload{
		TargetID: targetID, ServiceKey: "shop", Query: new(paths[0]),
	})
	require.NoError(t, err)
	require.Len(t, files.Files, 1)
	assigned, err := cp.GetBuildWorkingCopyFile(user, &genhighbay.GetBuildWorkingCopyFilePayload{
		TargetID: targetID, ServiceKey: "shop", File: gitPathKey(paths[0]), Revision: files.Revision,
	})
	require.NoError(t, err)
	text, ok = assigned.Current.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, "incoming file\n", string(text))
}

// TestBuilderCopyReviewKeepsIncompleteSwitchBlocked proves that an earlier
// checkout cannot clear its review while the same partial files remain.
func TestBuilderCopyReviewKeepsIncompleteSwitchBlocked(t *testing.T) {
	t.Parallel()

	const matched = "services/shop/matched.go"
	const empty = "services/shop/empty.go"
	const targetBytes = "package shop\n"
	const staged = "services/shop/ordinary.go"
	const original = "package shop // earlier version\n"
	const stagedBytes = "package shop // separate staged version\n"
	cp := newBuildControlPlane(t, Options{CardsDir: t.TempDir()})
	workspace := cp.currentWorkspaceDir()
	writeWorkspaceFiles(t, workspace, map[string]string{staged: original})
	commitAllForLayoutTest(t, workspace)
	user := asCaller("alice@example.com", CallerUser)
	builder := asCaller("alice@example.com", CallerBuilder)
	card := buildableChange(t, cp, "refunds")
	saved := numberedTargetFixture(t, cp, card, 2)
	base := writeAssignmentInventoryFixture(t, cp, saved.Base, shopInventoryFixture)
	saved.BaseCommits[0], saved.Targets[0].BaseCommit = base, base
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})

	prior, assigned := testwriter.SliceBranch(1, "shop"), testwriter.SliceBranch(2, "shop")
	copy, err := testwriter.MakeCopy(t.Context(), cp.currentWorkspaceDir(),
		testwriter.BuilderSlotRole(0), prior, saved.Base)
	require.NoError(t, err)
	dir := copy.Project()
	productionBuildGit(t, dir, "switch", "-c", assigned, base)
	writeWorkspaceFiles(t, dir, map[string]string{matched: targetBytes, empty: targetBytes})
	tip := commitAllForLayoutTest(t, dir)
	productionBuildGit(t, dir, "switch", prior)
	writeWorkspaceFiles(t, dir, map[string]string{matched: targetBytes, empty: ""})

	_, err = getBuilderMaterial(cp, builder)
	var refusal *genhighbay.CopyOffBranch
	require.ErrorAs(t, err, &refusal)
	assert.Contains(t, refusal.Message, "contains only part of the assigned checkout")
	state, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.NotNil(t, state.OpenBuild)
	require.Len(t, state.OpenBuild.TargetProgress.WorkerBlockers, 1)
	review, ok := state.OpenBuild.TargetProgress.WorkerBlockers[0].Blocker.AsWorkingCopyReview()
	require.True(t, ok)
	require.NotNil(t, review.Recovery)
	assert.Equal(t, genhighbay.WorkingCopyRecovery("incomplete_checkout"), *review.Recovery)

	recheck := &genhighbay.CheckBuildWorkingCopyPayload{
		TargetID: genhighbay.BuildTargetID(saved.AttemptID), ReviewID: review.ID,
	}
	progress, err := cp.CheckBuildWorkingCopy(user, recheck)
	require.NoError(t, err)
	assert.Equal(t, state.OpenBuild.TargetProgress.WorkerBlockers, progress.WorkerBlockers)
	assert.Equal(t, saved.Base, productionBuildGit(t, dir, "rev-parse", "HEAD"))
	assertFileContent(t, filepath.Join(dir, empty), "")
	_, err = getBuilderMaterial(cp, builder)
	assertRefused(t, err, "working_copy_busy")

	backup := t.TempDir()
	for _, path := range []string{matched, empty} {
		require.NoError(t, os.Rename(filepath.Join(dir, path), filepath.Join(backup, filepath.Base(path))))
	}
	// A distinct staged version survives even though the working file
	// already matches the earlier commit. The same review must keep it held.
	writeWorkspaceFiles(t, dir, map[string]string{staged: stagedBytes})
	productionBuildGit(t, dir, "add", "--", staged)
	writeWorkspaceFiles(t, dir, map[string]string{staged: original})
	progress, err = cp.CheckBuildWorkingCopy(user, recheck)
	require.NoError(t, err)
	require.Len(t, progress.WorkerBlockers, 1)
	current, ok := progress.WorkerBlockers[0].Blocker.AsWorkingCopyReview()
	require.True(t, ok)
	assert.Equal(t, review.ID, current.ID)
	require.NotNil(t, current.Recovery)
	assert.Equal(t, genhighbay.WorkingCopyRecovery("staged_versions"), *current.Recovery)
	assert.Equal(t, []string{staged}, current.Paths)
	assertFileContent(t, filepath.Join(dir, staged), original)
	assert.Equal(t, "package shop // separate staged version", productionBuildGit(t, dir, "show", ":"+staged))
	_, err = getBuilderMaterial(cp, builder)
	assertRefused(t, err, "working_copy_busy")

	// Once the working file agrees with the staged version, the normal
	// earlier-branch carry can preserve it without asking the owner to commit.
	writeWorkspaceFiles(t, dir, map[string]string{staged: stagedBytes})
	progress, err = cp.CheckBuildWorkingCopy(user, recheck)
	require.NoError(t, err)
	assert.Empty(t, progress.WorkerBlockers)
	_, err = getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	assert.Equal(t, tip, productionBuildGit(t, dir, "rev-parse", "HEAD"))
	assert.Equal(t, "package shop // separate staged version", productionBuildGit(t, dir, "show", prior+":"+staged))
	assertFileContent(t, filepath.Join(backup, filepath.Base(empty)), "")
}

// TestBuilderCopyReviewReleasesAnIgnoredAdvance shows the owner review for an
// already assigned Builder branch and resumes the existing assignment.
func TestBuilderCopyReviewReleasesAnIgnoredAdvance(t *testing.T) {
	t.Parallel()
	const shipping = "services/shipping/service.go"
	const draft = "ignored draft\n"
	const owner = "alice@example.com"
	cp := newBuildControlPlane(t, Options{CardsDir: t.TempDir()})
	workspace := cp.currentWorkspaceDir()
	writeWorkspaceFiles(t, workspace, map[string]string{".gitignore": "/" + shipping + "\n"})
	commitAllForLayoutTest(t, workspace)
	card := buildableChange(t, cp, "refunds")
	saved := numberedTargetFixture(t, cp, card, 1)
	branch := testwriter.SliceBranch(saved.Number, "shop")
	copy, err := testwriter.MakeCopy(t.Context(), workspace, testwriter.BuilderSlotRole(0), branch, saved.Base)
	require.NoError(t, err)
	writeWorkspaceFiles(t, copy.Dir(), map[string]string{shipping: draft})

	baseCopy := t.TempDir()
	baseBranch := testwriter.BaseBranch(saved.Number, 1)
	productionBuildGit(t, workspace, "worktree", "add", "--quiet", "-b", baseBranch, baseCopy, saved.Base)
	writeWorkspaceFiles(t, baseCopy, map[string]string{
		shipping: "package shipping\n", "gen/highbay_imports.json": shopInventoryFixture,
	})
	productionBuildGit(t, baseCopy, "add", "-f", "--", shipping)
	newBase := commitAllForLayoutTest(t, baseCopy)
	saved.BaseGeneration, saved.BaseCommits[1] = 1, newBase
	saved.Slices[0].PendingBaseGen = &saved.BaseGeneration
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})

	builder, user := asCaller(owner, CallerBuilder), asCaller(owner, CallerUser)
	_, err = getBuilderMaterial(cp, builder)
	assertRefused(t, err, "working_copy_busy")
	assert.NotContains(t, err.Error(), shipping)
	assert.Equal(t, saved.Base, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
	assertFileContent(t, filepath.Join(copy.Dir(), shipping), draft)
	state, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	require.Len(t, state.OpenBuild.TargetProgress.WorkerBlockers, 1)
	item := state.OpenBuild.TargetProgress.WorkerBlockers[0]
	review, ok := item.Blocker.AsWorkingCopyReview()
	require.True(t, ok)
	assert.Equal(t, "builder", item.Worker.Handle)
	assert.Equal(t, branch, review.ExpectedBranch)
	assert.Equal(t, newBase, string(review.ExpectedBase))
	check := &genhighbay.CheckBuildWorkingCopyPayload{TargetID: state.OpenBuild.TargetProgress.Target.ID, ReviewID: review.ID}
	backup := filepath.Join(t.TempDir(), "shipping.go")
	require.NoError(t, os.Rename(filepath.Join(copy.Dir(), shipping), backup))
	_, err = cp.CheckBuildWorkingCopy(user, check)
	require.NoError(t, err)
	assert.Equal(t, saved.Base, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"), "owner check only observes Git")
	_, err = getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	assert.Equal(t, newBase, productionBuildGit(t, copy.Dir(), "rev-parse", "HEAD"))
	assertFileContent(t, backup, draft)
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
