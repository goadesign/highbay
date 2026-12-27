// These tests bind recording to a checked parent using real Git and snapshots,
// without generating or executing candidate programs.
package testwriter

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRecordV1RefusesAMovedCheckedTip covers changed and equal trees: neither
// path may accept the newer parent, including a retry after an index lock.
// The refusal is a BranchMovedError, never the author's finding, and a move
// made while the index is still locked, as a commit in the copy makes it, is
// a move rather than a lock to remove.
func TestRecordV1RefusesAMovedCheckedTip(t *testing.T) {
	for _, scenario := range []string{"changed tree", "equal tree", "lock retry", "moved while locked"} {
		t.Run(scenario, func(t *testing.T) {
			repo, _ := newProject(t, map[string]string{"eval/hooks.txt": "original\n"})
			branch := TestsRole.Branch(1)
			wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
			require.NoError(t, err)
			tip := runGit(t, repo, "rev-parse", branch)
			if scenario != "equal tree" {
				writeFiles(t, wc.Project(), map[string]string{"eval/hooks.txt": "judged\n"})
			}
			verdict := snapshotVerdict(t, wc)
			before, err := os.ReadFile(filepath.Join(wc.gitDir, "index"))
			require.NoError(t, err)
			if scenario == "lock retry" {
				writeFiles(t, wc.gitDir, map[string]string{"index.lock": "held by another Git command\n"})
				_, err := Record(t.Context(), verdict, branch, tip, "Accept tests")
				var locked *IndexLockError
				require.ErrorAs(t, err, &locked)
				require.NoError(t, os.Remove(filepath.Join(wc.gitDir, "index.lock")))
			}
			foreign := runGit(t, repo, "commit-tree", "--no-gpg-sign", tip+"^{tree}", "-p", tip, "-m", "Other build work")
			runGit(t, repo, "update-ref", "refs/heads/highbay/build-2", foreign)
			runGit(t, repo, "update-ref", "refs/heads/"+branch, foreign, tip)
			if scenario == "moved while locked" {
				writeFiles(t, wc.gitDir, map[string]string{"index.lock": "held by the commit that moved the branch\n"})
			}
			commit, err := Record(t.Context(), verdict, branch, tip, "Accept tests")
			var moved *BranchMovedError
			require.ErrorAs(t, err, &moved)
			assert.Equal(t, BranchMovedError{Branch: branch, From: tip, To: foreign}, *moved)
			assert.Contains(t, moved.Error(), "moved from checked commit "+tip+" to "+foreign)
			assert.False(t, errors.As(err, new(*AuthorError)), "the tests may be sound")
			assert.Empty(t, commit)
			assert.Equal(t, foreign, runGit(t, repo, "rev-parse", branch))
			after, err := os.ReadFile(filepath.Join(wc.gitDir, "index"))
			require.NoError(t, err)
			assert.Equal(t, before, after, "rejection preserves the original index")
			want := "original\n"
			if scenario != "equal tree" {
				want = "judged\n"
			}
			file, err := os.ReadFile(filepath.Join(wc.Project(), "eval/hooks.txt"))
			require.NoError(t, err)
			assert.Equal(t, want, string(file))
		})
	}
}

// TestRecordV1CASRejectionPreservesTheIndex makes the expected-tip CAS fail
// after Record's first read, without touching user data. A ref advanced
// meanwhile is a BranchMovedError; a ref Git cannot lock, still at the checked
// tip, keeps its operational error.
func TestRecordV1CASRejectionPreservesTheIndex(t *testing.T) {
	for _, moved := range []bool{true, false} {
		name := "ref advanced"
		if !moved {
			name = "ref locked"
		}
		t.Run(name, func(t *testing.T) {
			repo, _ := newProject(t, map[string]string{"eval/hooks.txt": "original\n"})
			branch := TestsRole.Branch(1)
			wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
			require.NoError(t, err)
			tip := runGit(t, repo, "rev-parse", branch)
			writeFiles(t, wc.Project(), map[string]string{"eval/hooks.txt": "judged\n"})
			verdict := snapshotVerdict(t, wc)
			index := filepath.Join(wc.gitDir, "index")
			before, err := os.ReadFile(index)
			require.NoError(t, err)
			want := tip
			if moved {
				want = runGit(t, repo, "commit-tree", "--no-gpg-sign", tip+"^{tree}", "-p", tip, "-m", "Concurrent parent")
				armGitMutation(t, "update-ref", repo, "refs/heads/"+branch, tip, want, "")
			} else {
				writeFiles(t, filepath.Join(repo, ".git", "refs", "heads"), map[string]string{branch + ".lock": ""})
			}
			commit, err := Record(t.Context(), verdict, branch, tip, "Accept tests")
			require.Error(t, err)
			assert.False(t, errors.As(err, new(*AuthorError)))
			var refused *BranchMovedError
			var exit *exec.ExitError
			if moved {
				require.ErrorAs(t, err, &refused)
				assert.Equal(t, BranchMovedError{Branch: branch, From: tip, To: want}, *refused)
			} else {
				assert.False(t, errors.As(err, &refused), "a ref still at the checked tip did not move")
				assert.ErrorAs(t, err, &exit, "a genuine CAS failure preserves its operational error")
			}
			assert.Empty(t, commit)
			assert.Equal(t, want, runGit(t, repo, "rev-parse", branch), "the concurrent ref is never rolled back")
			after, err := os.ReadFile(index)
			require.NoError(t, err)
			assert.Equal(t, before, after)
			file, err := os.ReadFile(filepath.Join(wc.Project(), "eval/hooks.txt"))
			require.NoError(t, err)
			assert.Equal(t, "judged\n", string(file))
			assert.NoFileExists(t, filepath.Join(wc.gitDir, "index.lock"))
			left, err := filepath.Glob(filepath.Join(wc.gitDir, "highbay-index-*"))
			require.NoError(t, err)
			assert.Empty(t, left)
		})
	}
}

// TestRecordV1RecordsOnlyOnTheTipItChecked passes Record a tip other than the
// one Check staged the copy's files on, as a commit made on the branch while
// the check ran makes it, moves the branch after Record's first read of an
// unchanged tree, and commits in the copy after Record's first read of a
// changed one, which leaves the index holding that commit's files. Each
// refuses with BranchMovedError, writing nothing: the newer commit stays the
// branch's tip and keeps its files.
func TestRecordV1RecordsOnlyOnTheTipItChecked(t *testing.T) {
	t.Run("a commit made during the check", func(t *testing.T) {
		repo, _ := newProject(t, map[string]string{"eval/hooks.txt": "original\n"})
		branch := TestsRole.Branch(1)
		wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
		require.NoError(t, err)
		tip := runGit(t, repo, "rev-parse", branch)
		writeFiles(t, wc.Project(), map[string]string{"eval/hooks.txt": "judged\n"})
		verdict := snapshotVerdict(t, wc)
		writeFiles(t, wc.Project(), map[string]string{"eval/newer.txt": "committed by the person\n"})
		runGit(t, wc.Dir(), "add", "eval/newer.txt")
		runGit(t, wc.Dir(), "-c", "core.hooksPath=/dev/null", "commit", "-q", "--no-gpg-sign", "-m", "Newer work")
		newer := runGit(t, repo, "rev-parse", branch)
		index, err := os.ReadFile(filepath.Join(wc.gitDir, "index"))
		require.NoError(t, err)

		commit, err := Record(t.Context(), verdict, branch, newer, "Accept tests")
		var moved *BranchMovedError
		require.ErrorAs(t, err, &moved)
		assert.Equal(t, BranchMovedError{Branch: branch, From: tip, To: newer}, *moved)
		assert.Empty(t, commit)
		assert.Equal(t, newer, runGit(t, repo, "rev-parse", branch))
		assert.Equal(t, "committed by the person", runGit(t, repo, "show", branch+":eval/newer.txt"))
		after, err := os.ReadFile(filepath.Join(wc.gitDir, "index"))
		require.NoError(t, err)
		assert.Equal(t, index, after)
	})
	t.Run("a move before the unchanged tree is returned", func(t *testing.T) {
		repo, _ := newProject(t, map[string]string{"eval/hooks.txt": "original\n"})
		branch := TestsRole.Branch(1)
		wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
		require.NoError(t, err)
		tip := runGit(t, repo, "rev-parse", branch)
		verdict := snapshotVerdict(t, wc)
		newer := runGit(t, repo, "commit-tree", "--no-gpg-sign", tip+"^{tree}", "-p", tip, "-m", "Newer work")
		// Record's first read sees tip; the branch moves when Record reads
		// tip's tree, before the unchanged tree would be returned.
		armGitMutation(t, tip+"^{tree}", repo, "refs/heads/"+branch, tip, newer, "")

		commit, err := Record(t.Context(), verdict, branch, tip, "Accept tests")
		var moved *BranchMovedError
		require.ErrorAs(t, err, &moved)
		assert.Equal(t, BranchMovedError{Branch: branch, From: tip, To: newer}, *moved)
		assert.Empty(t, commit)
		assert.Equal(t, newer, runGit(t, repo, "rev-parse", branch))
	})
	t.Run("a commit in the copy while Record runs", func(t *testing.T) {
		repo, _ := newProject(t, map[string]string{"eval/hooks.txt": "original\n"})
		branch := TestsRole.Branch(1)
		wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
		require.NoError(t, err)
		tip := runGit(t, repo, "rev-parse", branch)
		writeFiles(t, wc.Project(), map[string]string{"eval/hooks.txt": "judged\n"})
		verdict := snapshotVerdict(t, wc)
		realGit, err := exec.LookPath("git")
		require.NoError(t, err)
		bin := t.TempDir()
		// Before Record's commit-tree, after its first read, the person
		// commits a new file in the copy.
		script := "#!/bin/sh\nfor arg do\n" +
			"if [ \"$arg\" = commit-tree ] && mkdir \"$HIGHBAY_COMMIT_DIR/claimed\" 2>/dev/null; then\n" +
			"printf 'committed by the person\\n' > \"$HIGHBAY_COMMIT_WC/eval/newer.txt\" || exit $?\n" +
			"\"$HIGHBAY_COMMIT_GIT\" -C \"$HIGHBAY_COMMIT_WC\" add eval/newer.txt || exit $?\n" +
			"\"$HIGHBAY_COMMIT_GIT\" -C \"$HIGHBAY_COMMIT_WC\" -c core.hooksPath=/dev/null commit -q --no-gpg-sign -m 'Newer work' || exit $?\n" +
			"fi\ndone\nexec \"$HIGHBAY_COMMIT_GIT\" \"$@\"\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700))
		t.Setenv("HIGHBAY_COMMIT_GIT", realGit)
		t.Setenv("HIGHBAY_COMMIT_WC", wc.Dir())
		t.Setenv("HIGHBAY_COMMIT_DIR", bin)
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

		commit, err := Record(t.Context(), verdict, branch, tip, "Accept tests")
		require.DirExists(t, filepath.Join(bin, "claimed"), "the person committed during Record")
		newer := runGit(t, repo, "rev-parse", branch)
		require.NotEqual(t, tip, newer)
		var moved *BranchMovedError
		require.ErrorAs(t, err, &moved, "a commit is a move, never staged work")
		assert.Equal(t, BranchMovedError{Branch: branch, From: tip, To: newer}, *moved)
		assert.Empty(t, commit)
		assert.Equal(t, "committed by the person", runGit(t, repo, "show", branch+":eval/newer.txt"))
		assert.NotEmpty(t, runGit(t, wc.Dir(), "ls-files", "--", "eval/newer.txt"), "the index keeps the person's commit")
		assert.NoFileExists(t, filepath.Join(wc.gitDir, "index.lock"))
	})
}

// TestRecordV1IndexPublicationFailureNamesTheDurableCommit distinguishes
// successful ref publication from a later index error without rolling it back.
func TestRecordV1IndexPublicationFailureNamesTheDurableCommit(t *testing.T) {
	repo, _ := newProject(t, map[string]string{"eval/hooks.txt": "original\n"})
	branch := TestsRole.Branch(1)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
	require.NoError(t, err)
	tip := runGit(t, repo, "rev-parse", branch)
	writeFiles(t, wc.Project(), map[string]string{"eval/hooks.txt": "judged\n"})
	verdict := snapshotVerdict(t, wc)
	index := filepath.Join(wc.gitDir, "index")
	before, err := os.ReadFile(index)
	require.NoError(t, err)
	armGitMutation(t, "update-ref", repo, "refs/heads/"+branch, tip, "", index)
	commit, err := Record(t.Context(), verdict, branch, tip, "Accept tests")
	require.Error(t, err)
	require.NotEmpty(t, commit)
	assert.Contains(t, err.Error(), "recorded tests as commit "+commit+" on "+branch)
	var rename *os.LinkError
	assert.ErrorAs(t, err, &rename)
	assert.Equal(t, commit, runGit(t, repo, "rev-parse", branch))
	assert.Equal(t, tip, runGit(t, repo, "rev-parse", commit+"^"))
	assert.Equal(t, "judged", runGit(t, repo, "show", commit+":eval/hooks.txt"))
	preserved, readErr := os.ReadFile(index + ".before")
	require.NoError(t, readErr)
	assert.Equal(t, before, preserved)
	assert.DirExists(t, index, "Record leaves the obstructing replacement alone")
	assert.NoFileExists(t, filepath.Join(wc.gitDir, "index.lock"))
}

// armGitMutation moves a test-owned ref before the selected Git command
// or obstructs index publication after a successful update-ref.
func armGitMutation(t *testing.T, command, repo, ref, checkedTip, foreign, index string) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)
	bin := t.TempDir()
	script := "#!/bin/sh\nfor arg do\nif [ \"$arg\" = \"$HIGHBAY_MUTATION_COMMAND\" ]; then\n" +
		"if [ -n \"$HIGHBAY_RECORD_FOREIGN\" ]; then\n" +
		"\"$HIGHBAY_RECORD_GIT\" -C \"$HIGHBAY_RECORD_REPO\" -c core.hooksPath=/dev/null update-ref \"$HIGHBAY_RECORD_REF\" \"$HIGHBAY_RECORD_FOREIGN\" \"$HIGHBAY_RECORD_TIP\" || exit $?\n" +
		"exec \"$HIGHBAY_RECORD_GIT\" \"$@\"\nfi\n" +
		"\"$HIGHBAY_RECORD_GIT\" \"$@\" || exit $?\n" +
		"mv \"$HIGHBAY_RECORD_INDEX\" \"$HIGHBAY_RECORD_INDEX.before\" && mkdir \"$HIGHBAY_RECORD_INDEX\"\nexit $?\nfi\ndone\n" +
		"exec \"$HIGHBAY_RECORD_GIT\" \"$@\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700))
	for key, value := range map[string]string{
		"HIGHBAY_MUTATION_COMMAND": command,
		"HIGHBAY_RECORD_GIT":       realGit, "HIGHBAY_RECORD_REPO": repo, "HIGHBAY_RECORD_REF": ref,
		"HIGHBAY_RECORD_TIP": checkedTip, "HIGHBAY_RECORD_FOREIGN": foreign, "HIGHBAY_RECORD_INDEX": index,
	} {
		t.Setenv(key, value)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestRecordV1SwitchBeforeIndexReservation covers normal Git switching after
// Record's first Facts read, including the equal-tree path that writes no ref.
func TestRecordV1SwitchBeforeIndexReservation(t *testing.T) {
	for _, equal := range []bool{false, true} {
		name := "changed tree"
		if equal {
			name = "equal tree"
		}
		t.Run(name, func(t *testing.T) {
			repo, _ := newProject(t, map[string]string{"eval/hooks.txt": "original\n"})
			branch := TestsRole.Branch(1)
			wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
			require.NoError(t, err)
			tip := runGit(t, repo, "rev-parse", branch)
			if !equal {
				writeFiles(t, wc.Project(), map[string]string{"eval/hooks.txt": "judged\n"})
			}
			verdict := snapshotVerdict(t, wc)
			realGit, err := exec.LookPath("git")
			require.NoError(t, err)
			bin := t.TempDir()
			trigger := "commit-tree"
			if equal {
				trigger = tip + "^{tree}"
			}
			script := "#!/bin/sh\nfor arg do\n" +
				"if [ \"$arg\" = \"$HIGHBAY_SWITCH_TRIGGER\" ] && mkdir \"$HIGHBAY_SWITCH_DIR/claimed\" 2>/dev/null; then\n" +
				"\"$HIGHBAY_SWITCH_GIT\" -C \"$HIGHBAY_SWITCH_WC\" -c core.hooksPath=/dev/null switch -q -c side-work || exit $?\n" +
				"cp \"$HIGHBAY_SWITCH_INDEX\" \"$HIGHBAY_SWITCH_DIR/index\" || exit $?\nfi\ndone\n" +
				"exec \"$HIGHBAY_SWITCH_GIT\" \"$@\"\n"
			require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700))
			for key, value := range map[string]string{
				"HIGHBAY_SWITCH_GIT": realGit, "HIGHBAY_SWITCH_WC": wc.Dir(), "HIGHBAY_SWITCH_TRIGGER": trigger,
				"HIGHBAY_SWITCH_INDEX": filepath.Join(wc.gitDir, "index"), "HIGHBAY_SWITCH_DIR": bin,
			} {
				t.Setenv(key, value)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			commit, err := Record(t.Context(), verdict, branch, tip, "Accept tests")
			var author *AuthorError
			require.ErrorAs(t, err, &author)
			assert.Equal(t, FindingWorkingCopy, author.Finding.Kind)
			assert.Contains(t, author.Finding.Message, "side-work")
			assert.NotContains(t, author.Finding.Message, "index.lock", "our reservation ends before the finding is returned")
			assert.Empty(t, commit)
			assert.Equal(t, tip, runGit(t, repo, "rev-parse", branch))
			assert.Equal(t, "side-work", runGit(t, wc.Dir(), "symbolic-ref", "--short", "HEAD"))
			before, err := os.ReadFile(filepath.Join(bin, "index"))
			require.NoError(t, err)
			after, err := os.ReadFile(filepath.Join(wc.gitDir, "index"))
			require.NoError(t, err)
			assert.Equal(t, before, after, "Record cannot publish its index over the side-work index")
			assert.NoFileExists(t, filepath.Join(wc.gitDir, "index.lock"))
		})
	}
}
