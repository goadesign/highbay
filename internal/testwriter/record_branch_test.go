package testwriter

// Tests that Record commits only files the check staged while the copy was on
// its branch: a branch switch the copy starts during the check, or one it
// started just before, never puts another branch's files on the tests branch.

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fixturePaths are the eval/ paths in which switchFixture's other branch
// differs from the copy's tip: one file's content, one file's mode, one file
// it deletes and one it adds.
var fixturePaths = []string{"eval/added.txt", "eval/fixture.txt", "eval/gone.txt", "eval/run.sh"}

// TestRecordAfterASwitchDuringTheSnapshot switches the copy to another
// branch as the check starts to stage its files, and back before Record. The
// check holds the copy's index lock while it reads the files, so Git refuses
// the switch, and Record commits the branch's own files with the tester's new
// one. It sets PATH, so it cannot run in parallel.
func TestRecordAfterASwitchDuringTheSnapshot(t *testing.T) {
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)
	repo, wc, branch, tip := switchFixture(t)
	// The shim switches the copy once, from the first git add --all on a
	// private index: the check's staging of the copy's files.
	const shim = `#!/bin/sh
case "$*" in
  *"add --all"*)
    if [ -n "$GIT_INDEX_FILE" ] && mkdir "$HIGHBAY_TEST_SWITCH" 2>/dev/null; then
        (unset GIT_INDEX_FILE
         "$HIGHBAY_TEST_GIT" -C "$HIGHBAY_TEST_GIT_WC" -c core.hooksPath=/dev/null switch --quiet other \
             2>"$HIGHBAY_TEST_SWITCH/stderr"
         echo $? >"$HIGHBAY_TEST_SWITCH/exit")
    fi ;;
esac
exec "$HIGHBAY_TEST_GIT" "$@"
`
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(shim), 0o700))
	attempt := filepath.Join(t.TempDir(), "switch")
	t.Setenv("HIGHBAY_TEST_GIT", realGit)
	t.Setenv("HIGHBAY_TEST_GIT_WC", wc.Dir())
	t.Setenv("HIGHBAY_TEST_SWITCH", attempt)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	verdict := snapshotVerdict(t, wc)
	exit, err := os.ReadFile(filepath.Join(attempt, "exit"))
	require.NoError(t, err, "the shim tried the switch")
	stderr, err := os.ReadFile(filepath.Join(attempt, "stderr"))
	require.NoError(t, err)
	runGit(t, wc.Dir(), "switch", "--quiet", branch)

	commit, err := Record(t.Context(), verdict, branch, tip, "Add the accepted tests")
	require.NoError(t, err)
	assert.Equal(t, "128\n", string(exit), "Git refuses the switch while the check reads the files")
	assert.Contains(t, string(stderr), "index.lock")
	assert.Equal(t, fixtureEntries(t, repo, tip), fixtureEntries(t, repo, commit), "the branch's own files are recorded")
	assert.Contains(t, runGit(t, repo, "ls-tree", "-r", "--name-only", commit), "eval/refund_test.txt")
}

// TestRecordKeepsWhatTheCheckSawStaged prepares the copy's index before the
// check's snapshot and changes it after, then records. A switch that wrote
// its index and files but had not yet moved HEAD when the check took the
// lock leaves its entries staged at the snapshot; returning to the branch
// puts the tip's entries back, so Record refuses, naming each path that reads
// at the tip again, whether its content, its mode, its deletion or its
// addition was staged. Staging the checked versions again, keeping staged
// work as it was, or a refresh of the index's file data records the checked
// files. Unstaging a path during the check is refused too: the index alone
// cannot tell it from the return.
func TestRecordKeepsWhatTheCheckSawStaged(t *testing.T) {
	t.Parallel()
	// away completes a switch to other that had written its index and files
	// before the snapshot, then switches back.
	away := func(t *testing.T, wc WorkingCopy, branch string) {
		runGit(t, wc.Dir(), "symbolic-ref", "HEAD", "refs/heads/other")
		runGit(t, wc.Dir(), "switch", "--quiet", branch)
	}
	for _, tc := range []struct {
		name string
		// before prepares the copy's index before the snapshot.
		before func(t *testing.T, wc WorkingCopy)
		// after changes the copy once the check has its verdict.
		after func(t *testing.T, wc WorkingCopy, branch string)
		// refused is the start of the paths the refusal names; empty when
		// Record records.
		refused string
		// recordsOther reports that the recorded files are the other
		// branch's rather than the tip's.
		recordsOther bool
	}{
		{
			name:    "a switch past its index write, then back",
			before:  func(t *testing.T, wc WorkingCopy) { runGit(t, wc.Dir(), "read-tree", "-m", "-u", "other") },
			after:   away,
			refused: "'eval/added.txt' and 3 other paths",
		},
		{
			name:   "two of the four versions staged again on the branch",
			before: func(t *testing.T, wc WorkingCopy) { runGit(t, wc.Dir(), "read-tree", "-m", "-u", "other") },
			after: func(t *testing.T, wc WorkingCopy, branch string) {
				away(t, wc, branch)
				runGit(t, wc.Dir(), "checkout", "other", "--", "eval/added.txt", "eval/fixture.txt")
			},
			refused: "'eval/gone.txt' and 1 other path",
		},
		{
			name:   "the checked versions staged again on the branch",
			before: func(t *testing.T, wc WorkingCopy) { runGit(t, wc.Dir(), "read-tree", "-m", "-u", "other") },
			after: func(t *testing.T, wc WorkingCopy, branch string) {
				away(t, wc, branch)
				runGit(t, wc.Dir(), "read-tree", "-m", "-u", "other")
			},
			recordsOther: true,
		},
		{
			name:         "staged work kept as it was",
			before:       func(t *testing.T, wc WorkingCopy) { runGit(t, wc.Dir(), "read-tree", "-m", "-u", "other") },
			after:        func(*testing.T, WorkingCopy, string) {},
			recordsOther: true,
		},
		{
			name:   "a refresh of the index's file data",
			before: func(t *testing.T, wc WorkingCopy) { runGit(t, wc.Dir(), "add", "--", "eval/refund_test.txt") },
			after: func(t *testing.T, wc WorkingCopy, _ string) {
				index := filepath.Join(wc.gitDir, "index")
				before, err := os.ReadFile(index)
				require.NoError(t, err)
				later := time.Now().Add(time.Hour)
				require.NoError(t, os.Chtimes(filepath.Join(wc.Project(), "eval", "refund_test.txt"), later, later))
				runGit(t, wc.Dir(), "update-index", "-q", "--refresh")
				after, err := os.ReadFile(index)
				require.NoError(t, err)
				require.NotEqual(t, before, after, "the refresh rewrote the index")
			},
		},
		{
			name:   "a path unstaged during the check",
			before: func(t *testing.T, wc WorkingCopy) { runGit(t, wc.Dir(), "add", "--", "eval/refund_test.txt") },
			after: func(t *testing.T, wc WorkingCopy, _ string) {
				runGit(t, wc.Dir(), "rm", "--cached", "--quiet", "--", "eval/refund_test.txt")
			},
			refused: "'eval/refund_test.txt'",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, wc, branch, tip := switchFixture(t)
			other := runGit(t, repo, "rev-parse", "other")
			tc.before(t, wc)
			verdict := snapshotVerdict(t, wc)
			tc.after(t, wc, branch)
			index, err := os.ReadFile(filepath.Join(wc.gitDir, "index"))
			require.NoError(t, err)

			commit, err := Record(t.Context(), verdict, branch, tip, "Add the accepted tests")
			if tc.refused != "" {
				var refusal *AuthorError
				require.ErrorAs(t, err, &refusal)
				assert.Contains(t, refusal.Finding.Message, "no longer stages "+tc.refused+",")
				assert.Equal(t, tip, runGit(t, repo, "rev-parse", branch), "nothing is recorded")
				after, err := os.ReadFile(filepath.Join(wc.gitDir, "index"))
				require.NoError(t, err)
				assert.Equal(t, index, after, "the index stays as it was")
				assert.NoFileExists(t, filepath.Join(wc.gitDir, "index.lock"))
				return
			}
			require.NoError(t, err)
			want := tip
			if tc.recordsOther {
				want = other
			}
			assert.Equal(t, fixtureEntries(t, repo, want), fixtureEntries(t, repo, commit))
			assert.Contains(t, runGit(t, repo, "ls-tree", "-r", "--name-only", commit), "eval/refund_test.txt")
		})
	}
}

// switchFixture makes a project whose branch other differs from main in
// fixturePaths, and the tests copy on its branch at main with the tester's
// new, untracked eval/refund_test.txt. It returns the repository, the copy,
// the copy's branch and its tip.
func switchFixture(t *testing.T) (repo string, wc WorkingCopy, branch, tip string) {
	t.Helper()
	repo, _ = newProject(t, map[string]string{
		"eval/go.mod":      "module example.com/shop/eval\n",
		"eval/fixture.txt": "the branch's fixture\n",
		"eval/gone.txt":    "only on the branch\n",
		"eval/run.sh":      "#!/bin/sh\n",
	})
	runGit(t, repo, "switch", "--quiet", "-c", "other")
	writeFiles(t, repo, map[string]string{
		"eval/fixture.txt": "the other branch's fixture\n",
		"eval/added.txt":   "only on the other branch\n",
	})
	require.NoError(t, os.Chmod(filepath.Join(repo, "eval", "run.sh"), 0o700))
	runGit(t, repo, "rm", "--quiet", "--", "eval/gone.txt")
	runGit(t, repo, "add", "--all")
	runGit(t, repo, "commit", "--quiet", "-m", "Change the fixture on another branch")
	runGit(t, repo, "switch", "--quiet", "main")
	branch = TestsRole.Branch(1)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
	require.NoError(t, err)
	tip = runGit(t, repo, "rev-parse", branch)
	writeFiles(t, wc.Project(), map[string]string{"eval/refund_test.txt": "the tester's tests\n"})
	return repo, wc, branch, tip
}

// fixtureEntries lists the mode, object and path of each of fixturePaths
// that rev holds.
func fixtureEntries(t *testing.T, repo, rev string) string {
	t.Helper()
	return runGit(t, repo, append([]string{"ls-tree", "--full-tree", rev, "--"}, fixturePaths...)...)
}
