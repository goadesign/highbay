package testwriter

// Tests that the tests the Story requires go into the working copy only while
// the copy holds what they were generated from: its branch, the branch's
// commit and the entries its index staged when the module was read.

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/designeval"
)

// TestPublishOnBranchWritesOnlyWhileTheCopyHoldsWhatWasRead reads the copy's
// branch, tip and staged entries, changes the copy, then writes a Story table
// and a generated file into it. Staged work kept as it was, or a refresh of
// the index's file data, gets them. A branch switch, a path staged or
// unstaged, a moved branch or an index lock another Git command holds writes
// nothing.
func TestPublishOnBranchWritesOnlyWhileTheCopyHoldsWhatWasRead(t *testing.T) {
	t.Parallel()
	stageTests := func(t *testing.T, wc WorkingCopy) { runGit(t, wc.Dir(), "add", "--", "eval/refund_test.txt") }
	for _, tc := range []struct {
		name string
		// before prepares the copy's index before the read; nil leaves it.
		before func(t *testing.T, wc WorkingCopy)
		// change changes the copy between the read and the write.
		change func(t *testing.T, repo string, wc WorkingCopy, branch string)
		// refused checks the error of a write that writes nothing; nil when
		// the files are written.
		refused func(t *testing.T, err error)
	}{
		{
			name:   "staged work kept as it was",
			before: stageTests,
			change: func(*testing.T, string, WorkingCopy, string) {},
		},
		{
			name:   "a refresh of the index's file data",
			before: stageTests,
			change: func(t *testing.T, _ string, wc WorkingCopy, _ string) {
				later := time.Now().Add(time.Hour)
				require.NoError(t, os.Chtimes(filepath.Join(wc.Project(), "eval", "refund_test.txt"), later, later))
				runGit(t, wc.Dir(), "update-index", "-q", "--refresh")
			},
		},
		{
			name: "a branch switch",
			change: func(t *testing.T, _ string, wc WorkingCopy, _ string) {
				runGit(t, wc.Dir(), "switch", "--quiet", "other")
			},
			refused: func(t *testing.T, err error) {
				var author *AuthorError
				require.ErrorAs(t, err, &author)
				assert.Equal(t, FindingWorkingCopy, author.Finding.Kind)
				assert.Contains(t, author.Finding.Message, "other")
			},
		},
		{
			name:   "a path staged",
			change: func(t *testing.T, _ string, wc WorkingCopy, _ string) { stageTests(t, wc) },
			refused: func(t *testing.T, err error) {
				var author *AuthorError
				require.ErrorAs(t, err, &author)
				assert.Equal(t, FindingWorkingCopy, author.Finding.Kind)
				assert.Contains(t, author.Finding.Message, "stages other entries than when Highbay read your files")
			},
		},
		{
			name:   "a path unstaged",
			before: stageTests,
			change: func(t *testing.T, _ string, wc WorkingCopy, _ string) {
				runGit(t, wc.Dir(), "rm", "--cached", "--quiet", "--", "eval/refund_test.txt")
			},
			refused: func(t *testing.T, err error) {
				var author *AuthorError
				require.ErrorAs(t, err, &author)
				assert.Contains(t, author.Finding.Message, "stages other entries than when Highbay read your files")
			},
		},
		{
			name: "the branch moved",
			change: func(t *testing.T, repo string, _ WorkingCopy, branch string) {
				tip := runGit(t, repo, "rev-parse", branch)
				newer := runGit(t, repo, "commit-tree", "-p", tip, "-m", "Move the branch", tip+"^{tree}")
				runGit(t, repo, "update-ref", "refs/heads/"+branch, newer)
			},
			refused: func(t *testing.T, err error) {
				var moved *BranchMovedError
				require.ErrorAs(t, err, &moved)
				assert.NotEqual(t, moved.From, moved.To)
			},
		},
		{
			name: "an index lock another Git command holds",
			change: func(t *testing.T, _ string, wc WorkingCopy, _ string) {
				lock := filepath.Join(wc.gitDir, "index.lock")
				require.NoError(t, os.WriteFile(lock, nil, 0o600))
				t.Cleanup(func() { assert.NoError(t, os.Remove(lock)) })
			},
			refused: func(t *testing.T, err error) {
				var busy *IndexLockError
				require.ErrorAs(t, err, &busy)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, wc, branch, _ := switchFixture(t)
			if tc.before != nil {
				tc.before(t, wc)
			}
			var (
				tip    string
				staged stagedEntries
			)
			require.NoError(t, holdOnBranch(t.Context(), wc, branch, func(heldTip string, heldStaged stagedEntries) error {
				tip, staged = heldTip, heldStaged
				return nil
			}))
			tc.change(t, repo, wc, branch)
			index, err := os.ReadFile(filepath.Join(wc.gitDir, "index"))
			require.NoError(t, err)
			out := suiteOutput{modulePath: "eval", generated: map[string][]byte{
				designeval.StoryTestsPath: []byte("package design\n"),
				"gen/marker.go":           []byte("package gen\n"),
			}}

			err = publishOnBranch(t.Context(), wc, branch, tip, staged, out)
			after, readErr := os.ReadFile(filepath.Join(wc.gitDir, "index"))
			require.NoError(t, readErr)
			assert.Equal(t, index, after, "the index stays as it was")
			table := filepath.Join(wc.Project(), "eval", filepath.FromSlash(designeval.StoryTestsPath))
			if tc.refused != nil {
				tc.refused(t, err)
				assert.NoFileExists(t, table, "nothing is written")
				assert.NoDirExists(t, filepath.Join(wc.Project(), "eval", "gen"), "nothing is written")
				return
			}
			require.NoError(t, err)
			assert.FileExists(t, table)
			assert.FileExists(t, filepath.Join(wc.Project(), "eval", "gen", "marker.go"))
		})
	}
}

// TestPrepareAndCheckWriteOnlyOnTheBranchTheyRead switches the copy to
// another branch after Prepare or Check generated the required tests and
// before either writes them: a shim runs the switch from the first read of
// the base's record of generated files, which each makes just before the
// write. Git lets the switch run, since no lock is held while the tests are
// generated, and neither puts a file into the other branch's working tree:
// Prepare returns the working-copy finding and Check a verdict holding it. It
// sets PATH, so it cannot run in parallel.
func TestPrepareAndCheckWriteOnlyOnTheBranchTheyRead(t *testing.T) {
	skipInShortMode(t)
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)
	const shim = `#!/bin/sh
case "$*" in
  *" ls-tree -z "*":eval")
    if mkdir "$HIGHBAY_TEST_SWITCH" 2>/dev/null; then
        "$HIGHBAY_TEST_GIT" -C "$HIGHBAY_TEST_GIT_WC" -c core.hooksPath=/dev/null switch --quiet other \
            2>"$HIGHBAY_TEST_SWITCH/stderr"
        echo $? >"$HIGHBAY_TEST_SWITCH/exit"
    fi ;;
esac
exec "$HIGHBAY_TEST_GIT" "$@"
`
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(shim), 0o700))
	t.Setenv("HIGHBAY_TEST_GIT", realGit)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct {
		name string
		// run prepares or checks wc on branch and returns the working-copy
		// finding it gave.
		run func(t *testing.T, wc WorkingCopy, branch string) Finding
	}{
		{name: "Prepare", run: func(t *testing.T, wc WorkingCopy, branch string) Finding {
			_, err := testChecker.Prepare(t.Context(), wc, fixtureSuite, branch, "HEAD", refundStories)
			var author *AuthorError
			require.ErrorAs(t, err, &author)
			return author.Finding
		}},
		{name: "Check", run: func(t *testing.T, wc WorkingCopy, branch string) Finding {
			v, err := testChecker.Check(t.Context(), wc, fixtureSuite, branch, "HEAD", refundStories)
			require.NoError(t, err)
			require.Len(t, v.Findings, 1)
			return v.Findings[0]
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, _ := newProject(t, fixtureProject(t))
			runGit(t, repo, "switch", "--quiet", "-c", "other")
			writeFiles(t, repo, map[string]string{"notes.txt": "only on the other branch\n"})
			runGit(t, repo, "add", "--all")
			runGit(t, repo, "commit", "--quiet", "-m", "Add notes on another branch")
			runGit(t, repo, "switch", "--quiet", "main")
			branch := TestsRole.Branch(1)
			wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
			require.NoError(t, err)
			attempt := filepath.Join(t.TempDir(), "switch")
			t.Setenv("HIGHBAY_TEST_GIT_WC", wc.Dir())
			t.Setenv("HIGHBAY_TEST_SWITCH", attempt)

			finding := tc.run(t, wc, branch)
			exit, err := os.ReadFile(filepath.Join(attempt, "exit"))
			require.NoError(t, err, "the shim switched the copy")
			require.Equal(t, "0\n", string(exit), "no lock is held while the tests are generated")
			assert.Equal(t, FindingWorkingCopy, finding.Kind)
			assert.Contains(t, finding.Message, "other")
			assert.Equal(t, "other", runGit(t, wc.Dir(), "branch", "--show-current"))
			assert.Empty(t, runGit(t, wc.Dir(), "status", "--porcelain", "--untracked-files=all"),
				"the other branch's working tree holds no generated file")
		})
	}
}
