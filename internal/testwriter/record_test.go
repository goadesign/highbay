package testwriter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRecordCommitsTheCheckedTreeOnce records a verdict made from the copy's
// snapshot. It makes one commit on the copy's branch, with the user's own
// identity and no hook run, holding the files as they were judged: an edit
// made after the verdict stays an uncommitted change in the copy. Recording
// the unchanged copy again returns the same commit.
func TestRecordCommitsTheCheckedTreeOnce(t *testing.T) {
	t.Parallel()
	repo, markers := newProject(t, map[string]string{"eval/go.mod": "module example.com/shop/eval\n"})
	branch := TestsRole.Branch(1)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
	require.NoError(t, err)
	start := runGit(t, repo, "rev-parse", branch)
	writeFiles(t, wc.Project(), map[string]string{"eval/refund_test.txt": "judged\n"})
	judged := snapshotVerdict(t, wc)
	writeFiles(t, wc.Project(), map[string]string{"eval/refund_test.txt": "edited after the check\n"})

	commit, err := Record(t.Context(), judged, branch, runGit(t, repo, "rev-parse", branch), "Add the accepted tests")
	require.NoError(t, err)
	assert.Equal(t, commit, runGit(t, repo, "rev-parse", branch))
	assert.Equal(t, start, runGit(t, repo, "rev-parse", commit+"^"), "one commit on top of the branch")
	assert.Equal(t, "judged", runGit(t, repo, "show", commit+":eval/refund_test.txt"))
	assert.Equal(t, "Test User <test@example.com> Test User <test@example.com> Add the accepted tests",
		runGit(t, repo, "log", "-1", "--format=%an <%ae> %cn <%ce> %B", commit))
	assert.Equal(t, "M eval/refund_test.txt", runGit(t, wc.Dir(), "status", "--porcelain"),
		"the copy shows only the edit made after the check")
	assert.Empty(t, runGit(t, repo, "status", "--porcelain", "--untracked-files=all"))
	assert.Empty(t, ranHooks(t, markers), "no hook runs, including the copy's own")

	writeFiles(t, wc.Project(), map[string]string{"eval/refund_test.txt": "judged\n"})
	again, err := Record(t.Context(), snapshotVerdict(t, wc), branch, runGit(t, repo, "rev-parse", branch), "Add the accepted tests")
	require.NoError(t, err)
	assert.Equal(t, commit, again, "an unchanged copy returns the existing commit")
	assert.Equal(t, commit, runGit(t, repo, "rev-parse", branch))
	assert.Empty(t, runGit(t, wc.Dir(), "status", "--porcelain"))

	// A version staged apart from the checked files matches neither the tip
	// nor the recorded tree. Record refuses before writing: the branch does
	// not move and the index keeps that staged version.
	writeFiles(t, wc.Project(), map[string]string{"eval/staged_test.txt": "staged before the check\n"})
	runGit(t, wc.Dir(), "add", "eval/staged_test.txt")
	staged := runGit(t, wc.Dir(), "rev-parse", ":eval/staged_test.txt")
	writeFiles(t, wc.Project(), map[string]string{"eval/staged_test.txt": "checked\n"})
	checked := snapshotVerdict(t, wc)
	_, err = Record(t.Context(), checked, branch, commit, "Add the accepted tests")
	var refused *AuthorError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, FindingWorkingCopy, refused.Finding.Kind)
	assert.Contains(t, refused.Finding.Message, "stages entries for 'eval/staged_test.txt' that match neither the last commit on "+branch)
	assert.Equal(t, commit, runGit(t, repo, "rev-parse", branch), "nothing is recorded")
	assert.Equal(t, staged, runGit(t, wc.Dir(), "rev-parse", ":eval/staged_test.txt"), "the staged version stays")
	assert.NoFileExists(t, filepath.Join(wc.gitDir, "index.lock"))

	// Staging exactly the checked version is allowed.
	runGit(t, wc.Dir(), "add", "eval/staged_test.txt")
	recorded, err := Record(t.Context(), checked, branch, commit, "Add the accepted tests")
	require.NoError(t, err)
	assert.Equal(t, "checked", runGit(t, repo, "show", recorded+":eval/staged_test.txt"))

	// A staged submodule revision still counts when the working copy asks
	// Git to omit the submodule from diffs.
	writeFiles(t, wc.Dir(), map[string]string{
		".gitmodules": "[submodule \"lib\"]\n\tpath = eval/lib\n\tignore = all\n",
	})
	runGit(t, wc.Dir(), "update-index", "--add", "--cacheinfo", "160000,"+start+",eval/lib")
	_, err = Record(t.Context(), snapshotVerdict(t, wc), branch, recorded, "Add the accepted tests")
	require.ErrorAs(t, err, &refused)
	assert.Contains(t, refused.Finding.Message, "'eval/lib'")
	assert.Equal(t, start, runGit(t, wc.Dir(), "rev-parse", ":eval/lib"))
	assert.Equal(t, recorded, runGit(t, repo, "rev-parse", branch))

	// An unmerged entry counts alongside the staged revision.
	writeFiles(t, wc.Project(), map[string]string{"eval/conflict_test.txt": "theirs\n"})
	blob := runGit(t, repo, "hash-object", "-w", filepath.Join(wc.Dir(), "eval/conflict_test.txt"))
	runGitStdin(t, wc.Dir(), fmt.Sprintf("100644 %s 2\teval/conflict_test.txt\n100644 %s 3\teval/conflict_test.txt\n", blob, blob),
		"update-index", "--index-info")
	_, err = Record(t.Context(), snapshotVerdict(t, wc), branch, recorded, "Add the accepted tests")
	require.ErrorAs(t, err, &refused)
	assert.Contains(t, refused.Finding.Message, "'eval/conflict_test.txt' and 1 other path")
	assert.Equal(t, recorded, runGit(t, repo, "rev-parse", branch))
}

// TestRecordRefusesAVerdictWithFindingsOrNoMessage records nothing for a
// copy that was not accepted, a verdict Check did not make, without a
// branch, or without a commit message.
func TestRecordRefusesAVerdictWithFindingsOrNoMessage(t *testing.T) {
	t.Parallel()
	repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
	branch := TestsRole.Branch(1)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
	require.NoError(t, err)
	start := runGit(t, repo, "rev-parse", branch)
	accepted := snapshotVerdict(t, wc)
	cases := []struct {
		name       string
		verdict    Verdict
		branch     string
		checkedTip string
		message    string
		wantErr    string
	}{
		{
			name:    "findings",
			verdict: Verdict{Findings: []Finding{{Kind: FindingBuild, Message: "missing method"}}, copy: wc},
			branch:  branch, checkedTip: start,
			message: "Add the accepted tests",
			wantErr: "only an accepted working copy is recorded",
		},
		{name: "empty branch", verdict: accepted, branch: " ", checkedTip: start, message: "Add the accepted tests", wantErr: "the branch is empty"},
		{name: "empty checked tip", verdict: accepted, branch: branch, checkedTip: " ", message: "Write tests", wantErr: "the checked tip is empty"},
		{name: "symbolic checked tip", verdict: accepted, branch: branch, checkedTip: branch, message: "Write tests", wantErr: "must be a full commit ID"},
		{name: "empty message", verdict: accepted, branch: branch, checkedTip: start, message: " ", wantErr: "the commit message is empty"},
		{name: "a verdict Check did not make", verdict: Verdict{}, branch: branch, checkedTip: start, message: "Add the accepted tests", wantErr: "did not come from Check"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Record(t.Context(), tc.verdict, tc.branch, tc.checkedTip, tc.message)
			require.ErrorContains(t, err, tc.wantErr)
			assert.Equal(t, start, runGit(t, repo, "rev-parse", branch))
		})
	}
}

// TestIdentityCheckMatchesRecord exercises the same Git-resolved identity with
// both repository configuration and explicit author/committer environment.
func TestIdentityCheckMatchesRecord(t *testing.T) {
	repo, _ := newProject(t, map[string]string{"README.md": "original\n"})
	assert.NoError(t, CheckIdentity(t.Context(), repo))
	runGit(t, repo, "config", "user.useConfigOnly", "true")
	for _, key := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(key, "")
	}
	assert.ErrorIs(t, CheckIdentity(t.Context(), repo), ErrIdentityMissing)
	t.Setenv("GIT_AUTHOR_NAME", "Author")
	t.Setenv("GIT_AUTHOR_EMAIL", "author@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Committer")
	t.Setenv("GIT_COMMITTER_EMAIL", "committer@example.com")
	require.NoError(t, CheckIdentity(t.Context(), repo))
	branch := TestsRole.Branch(1)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
	require.NoError(t, err)
	writeFiles(t, wc.Project(), map[string]string{"tests.txt": "accepted\n"})
	commit, err := Record(t.Context(), snapshotVerdict(t, wc), branch, runGit(t, repo, "rev-parse", branch), "Write tests")
	require.NoError(t, err)
	assert.Equal(t, "Author <author@example.com> Committer <committer@example.com>", runGit(t, repo, "log", "-1", "--format=%an <%ae> %cn <%ce>", commit))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assert.ErrorIs(t, CheckIdentity(ctx, repo), context.Canceled)
}

// TestRecordReadsTheIndexItHolds checks the staged entries recording would
// drop in two indexes Record reads through its open file: a split index,
// with a staged entry in its shared part and one in the index itself, names
// both, and a copy with no index file reads as an empty index, which drops
// every committed path, so Record refuses as before. An index that is a
// link is not opened: Record fails without a finding. None records.
func TestRecordReadsTheIndexItHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// arrange prepares the copy's index before the check's snapshot.
		arrange func(t *testing.T, wc WorkingCopy)
		// want is the start of the paths the finding names, given the
		// paths committed at the branch's tip.
		want func(committed []string) string
	}{
		{
			name: "a split index with changes in both parts",
			arrange: func(t *testing.T, wc WorkingCopy) {
				writeFiles(t, wc.Project(), map[string]string{"eval/shared_test.txt": "staged before the check\n"})
				runGit(t, wc.Dir(), "add", "eval/shared_test.txt")
				runGit(t, wc.Dir(), "update-index", "--split-index")
				writeFiles(t, wc.Project(), map[string]string{"eval/delta_test.txt": "staged before the check\n"})
				runGit(t, wc.Dir(), "add", "eval/delta_test.txt")
				require.NotEmpty(t, runGit(t, wc.Dir(), "rev-parse", "--shared-index-path"), "the index is split")
				writeFiles(t, wc.Project(), map[string]string{
					"eval/shared_test.txt": "checked\n", "eval/delta_test.txt": "checked\n",
				})
			},
			want: func([]string) string { return "stages entries for 'eval/delta_test.txt' and 1 other path that" },
		},
		{
			name: "no index file",
			arrange: func(t *testing.T, wc WorkingCopy) {
				// A changed file, so the tree differs from the tip's and
				// recording would replace the index.
				writeFiles(t, wc.Project(), map[string]string{"eval/refund_test.txt": "checked\n"})
				require.NoError(t, os.Remove(filepath.Join(wc.gitDir, "index")))
			},
			want: func(committed []string) string {
				return fmt.Sprintf("stages entries for %s and %d other paths that", ShownName(committed[0]), len(committed)-1)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, _ := newProject(t, map[string]string{"eval/go.mod": "module example.com/shop/eval\n"})
			branch := TestsRole.Branch(1)
			wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
			require.NoError(t, err)
			tip := runGit(t, repo, "rev-parse", branch)
			tc.arrange(t, wc)
			verdict := snapshotVerdict(t, wc)
			index, readErr := os.ReadFile(filepath.Join(wc.gitDir, "index"))

			_, err = Record(t.Context(), verdict, branch, tip, "Add the accepted tests")
			var refused *AuthorError
			require.ErrorAs(t, err, &refused)
			committed := strings.Split(runGit(t, repo, "ls-tree", "-r", "--name-only", tip), "\n")
			assert.Contains(t, refused.Finding.Message, tc.want(committed))
			assert.Equal(t, tip, runGit(t, repo, "rev-parse", branch), "nothing is recorded")
			after, afterErr := os.ReadFile(filepath.Join(wc.gitDir, "index"))
			assert.Equal(t, readErr == nil, afterErr == nil, "an index appears or goes only with the copy's own Git commands")
			assert.Equal(t, index, after, "the index stays as it was")
			assert.NoFileExists(t, filepath.Join(wc.gitDir, "index.lock"))
		})
	}
	t.Run("an index that is a link", func(t *testing.T) {
		t.Parallel()
		repo, _ := newProject(t, map[string]string{"eval/go.mod": "module example.com/shop/eval\n"})
		branch := TestsRole.Branch(1)
		wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
		require.NoError(t, err)
		tip := runGit(t, repo, "rev-parse", branch)
		writeFiles(t, wc.Project(), map[string]string{"eval/refund_test.txt": "checked\n"})
		verdict := snapshotVerdict(t, wc)
		index := filepath.Join(wc.gitDir, "index")
		require.NoError(t, os.Rename(index, index+".real"))
		require.NoError(t, os.Symlink("index.real", index))

		_, err = Record(t.Context(), verdict, branch, tip, "Add the accepted tests")
		require.ErrorContains(t, err, "open the working copy's index")
		assert.False(t, errors.As(err, new(*AuthorError)), "nothing the author staged is judged")
		assert.Equal(t, tip, runGit(t, repo, "rev-parse", branch), "nothing is recorded")
		target, err := os.Readlink(index)
		require.NoError(t, err)
		assert.Equal(t, "index.real", target, "the link stays")
		assert.NoFileExists(t, filepath.Join(wc.gitDir, "index.lock"))
	})
}

// TestReviewRecordWithAnOnBranchLock verifies that an accepted verdict recorded
// while index.lock exists in the copy (which is on its build's branch) fails
// with *IndexLockError naming the lock file and leaves the branch tip unmoved,
// and succeeds once index.lock is removed.
func TestReviewRecordWithAnOnBranchLock(t *testing.T) {
	t.Parallel()
	repo, _ := newProject(t, map[string]string{"eval/go.mod": "module example.com/shop/eval\n"})
	branch := TestsRole.Branch(1)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
	require.NoError(t, err)
	tip := runGit(t, repo, "rev-parse", branch)
	writeFiles(t, wc.Project(), map[string]string{"eval/refund_test.txt": "judged\n"})
	accepted := snapshotVerdict(t, wc)
	lock := filepath.Join(wc.gitDir, "index.lock")
	writeFiles(t, wc.gitDir, map[string]string{"index.lock": ""})

	commit, err := Record(t.Context(), accepted, branch, tip, "Add the accepted tests")
	var lockErr *IndexLockError
	require.ErrorAs(t, err, &lockErr)
	assert.Equal(t, lock, lockErr.Path)
	assert.Empty(t, commit)
	assert.Equal(t, tip, runGit(t, repo, "rev-parse", branch), "branch tip stays unmoved when index.lock blocks read-tree")

	require.NoError(t, os.Remove(lock))
	commit, err = Record(t.Context(), accepted, branch, tip, "Add the accepted tests")
	require.NoError(t, err)
	assert.Equal(t, commit, runGit(t, repo, "rev-parse", branch))
	assert.Equal(t, tip, runGit(t, repo, "rev-parse", commit+"^"), "one commit on top of the branch")
}

// TestGitEnvSetsEnglishLocale verifies that gitEnv drops inherited LC_ALL and
// LANGUAGE entries and appends LC_ALL=C once so Git's messages stay in English.
func TestGitEnvSetsEnglishLocale(t *testing.T) {
	t.Setenv("LC_ALL", "fr_FR.UTF-8")
	t.Setenv("LANGUAGE", "fr_FR:fr")
	env := gitEnv()
	var lcAllCount int
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		assert.NotEqual(t, "LANGUAGE", name, "inherited LANGUAGE must be removed")
		if name == "LC_ALL" {
			lcAllCount++
			assert.Equal(t, "LC_ALL=C", kv)
		}
	}
	assert.Equal(t, 1, lcAllCount, "LC_ALL=C must appear exactly once")
}

// snapshotVerdict returns an accepted verdict for the copy's current files,
// made by the snapshot steps Check uses, without generating or building.
func snapshotVerdict(t *testing.T, wc WorkingCopy) Verdict {
	t.Helper()
	dir := t.TempDir()
	index, src := filepath.Join(dir, "index"), filepath.Join(dir, "src")
	branch := strings.TrimPrefix(runGit(t, wc.Dir(), "symbolic-ref", "HEAD"), "refs/heads/")
	tip, staged, err := stageOnBranch(t.Context(), wc, branch, index, src)
	require.NoError(t, err)
	tree, err := writeTree(t.Context(), wc, index, src)
	require.NoError(t, err)
	return Verdict{copy: wc, tree: tree, tip: tip, staged: staged.paths()}
}
