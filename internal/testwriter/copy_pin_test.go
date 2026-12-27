package testwriter

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCopyPinChecksTheFoldersItHolds pins a copy, changes what is at its
// path or its registration's path, and checks what Check reports: nothing
// for the same folders, ErrCopyTemporarilyMissing while the folder is away
// and its registration is not, and ErrCopyReplaced for anything else at
// either path, including a full copy of the folder with its .git file. The
// pinned copy's Git commands and Prepare's opening of its folder are refused
// the same way, and a closed pin refuses everything.
func TestCopyPinChecksTheFoldersItHolds(t *testing.T) {
	t.Parallel()
	branch := TestsRole.Branch(1)
	cases := []struct {
		name string
		// change alters the copy at dir, with registration as its
		// registration folder, aside being a free path outside the project.
		change func(t *testing.T, repo, dir, registration, aside string)
		want   error
	}{
		{name: "nothing changed", change: func(*testing.T, string, string, string, string) {}},
		{
			name: "the folder moved away",
			change: func(t *testing.T, _, dir, _, aside string) {
				require.NoError(t, os.Rename(dir, aside))
			},
			want: ErrCopyTemporarilyMissing,
		},
		{
			name: "the folder moved away by git worktree move",
			change: func(t *testing.T, repo, dir, _, aside string) {
				runGit(t, repo, "worktree", "move", dir, aside)
			},
			want: ErrCopyTemporarilyMissing,
		},
		{
			name: "the folder moved away and back",
			change: func(t *testing.T, _, dir, _, aside string) {
				require.NoError(t, os.Rename(dir, aside))
				require.NoError(t, os.Rename(aside, dir))
			},
		},
		{
			name: "moved by git worktree move, then back without Git",
			change: func(t *testing.T, repo, dir, _, aside string) {
				runGit(t, repo, "worktree", "move", dir, aside)
				require.NoError(t, os.Rename(aside, dir))
			},
			want: ErrCopyReplaced,
		},
		{
			name: "the folder's .git rewritten to name another registration",
			change: func(t *testing.T, _, dir, _, aside string) {
				writeFiles(t, dir, map[string]string{".git": "gitdir: " + aside + "\n"})
			},
			want: ErrCopyReplaced,
		},
		{
			name: "a copy of the folder, with its .git file, at its path",
			change: func(t *testing.T, _, dir, _, aside string) {
				require.NoError(t, os.Rename(dir, aside))
				out, err := exec.CommandContext(t.Context(), "cp", "-Rp", aside, dir).CombinedOutput()
				require.NoError(t, err, "%s", out)
			},
			want: ErrCopyReplaced,
		},
		{
			name: "the person's own folder at its path",
			change: func(t *testing.T, _, dir, _, aside string) {
				require.NoError(t, os.Rename(dir, aside))
				writeFiles(t, dir, map[string]string{"notes.txt": "mine\n"})
			},
			want: ErrCopyReplaced,
		},
		{
			name: "the registration pruned and added again at the same path",
			change: func(t *testing.T, repo, dir, _, aside string) {
				require.NoError(t, os.Rename(dir, aside))
				runGit(t, repo, "worktree", "prune")
				runGit(t, repo, "worktree", "add", "--quiet", dir, branch)
			},
			want: ErrCopyReplaced,
		},
		{
			name: "a copy of the registration folder in its place",
			change: func(t *testing.T, _, _, registration, aside string) {
				require.NoError(t, os.Rename(registration, aside))
				out, err := exec.CommandContext(t.Context(), "cp", "-Rp", aside, registration).CombinedOutput()
				require.NoError(t, err, "%s", out)
			},
			want: ErrCopyReplaced,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
			wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
			require.NoError(t, err)
			pin, err := wc.Pin()
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, pin.Close()) })
			parent, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)

			tc.change(t, repo, wc.Dir(), wc.gitDir, filepath.Join(parent, "aside"))
			if tc.want == nil {
				require.NoError(t, pin.Check())
				_, err := pin.Copy().Facts(t.Context())
				require.NoError(t, err)
				root, err := openModule(pin.Copy(), filepath.Dir(wc.Dir()), filepath.Base(wc.Dir()), ".")
				require.NoError(t, err)
				assert.NoError(t, root.Close())
				return
			}
			require.ErrorIs(t, pin.Check(), tc.want)
			_, err = pin.Copy().Facts(t.Context())
			require.ErrorIs(t, err, tc.want, "the pinned copy runs no Git command")
		})
	}
	t.Run("a closed pin", func(t *testing.T) {
		t.Parallel()
		repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
		wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
		require.NoError(t, err)
		pin, err := wc.Pin()
		require.NoError(t, err)
		require.NoError(t, pin.Close())
		require.NoError(t, pin.Close(), "closing again does nothing")
		require.ErrorIs(t, pin.Check(), errPinClosed)
		_, err = pin.Copy().Facts(t.Context())
		require.ErrorIs(t, err, errPinClosed)
	})
	t.Run("a pinned copy's module opened from a folder put at its path", func(t *testing.T) {
		t.Parallel()
		repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
		wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
		require.NoError(t, err)
		pin, err := wc.Pin()
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, pin.Close()) })
		parent, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		require.NoError(t, os.Rename(wc.Dir(), filepath.Join(parent, "aside")))
		out, err := exec.CommandContext(t.Context(), "cp", "-Rp", filepath.Join(parent, "aside"), wc.Dir()).CombinedOutput()
		require.NoError(t, err, "%s", out)
		_, err = openModule(pin.Copy(), filepath.Dir(wc.Dir()), filepath.Base(wc.Dir()), ".")
		require.ErrorIs(t, err, ErrCopyReplaced)
		root, err := openModule(wc, filepath.Dir(wc.Dir()), filepath.Base(wc.Dir()), ".")
		require.NoError(t, err, "an unpinned copy opens whatever is at its path, as before")
		assert.NoError(t, root.Close())
	})
	t.Run("a pinned copy's module opened while its folder is away", func(t *testing.T) {
		t.Parallel()
		repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
		wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
		require.NoError(t, err)
		pin, err := wc.Pin()
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, pin.Close()) })
		top, copyDir := filepath.Dir(wc.Dir()), filepath.Base(wc.Dir())

		// A module missing inside the copy stays the author's to fix.
		_, err = openModule(pin.Copy(), top, copyDir, "eval")
		require.ErrorIs(t, err, fs.ErrNotExist)
		assert.NotErrorIs(t, err, ErrCopyInterrupted)

		// The copy's own folder away says so, never as a missing module.
		parent, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		aside := filepath.Join(parent, "aside")
		require.NoError(t, os.Rename(wc.Dir(), aside))
		_, err = openModule(pin.Copy(), top, copyDir, ".")
		require.ErrorIs(t, err, ErrCopyTemporarilyMissing)

		// An opening that failed while the folder was away, with the
		// folder back by the time the pin is checked, was interrupted.
		require.NoError(t, os.Rename(aside, wc.Dir()))
		err = pin.openFailure(&fs.PathError{Op: "openat", Path: copyDir, Err: fs.ErrNotExist})
		require.ErrorIs(t, err, ErrCopyInterrupted)
		assert.ErrorIs(t, err, fs.ErrNotExist, "the opening's own error is kept")
	})
}

// TestAPinnedCopyWritesItsIndexInTheFolderItHolds takes the index lock and
// publishes a private index for a pinned copy, which leaves neither behind,
// and refuses both once a copy of the registration folder is at its path,
// writing nothing in that copy.
func TestAPinnedCopyWritesItsIndexInTheFolderItHolds(t *testing.T) {
	t.Parallel()
	repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
	wc, err := MakeCopy(t.Context(), repo, TestsRole, TestsRole.Branch(1), "HEAD")
	require.NoError(t, err)
	pin, err := wc.Pin()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, pin.Close()) })
	pinned := pin.Copy()

	err = reserveIndex(pinned, func() error {
		assert.FileExists(t, filepath.Join(wc.gitDir, "index.lock"))
		return publishIndex(t.Context(), pinned, true, []string{"read-tree", "HEAD"}, func() error { return nil })
	})
	require.NoError(t, err)
	for _, name := range registrationEntries(t, wc.gitDir) {
		assert.NotEqual(t, "index.lock", name)
		assert.False(t, strings.HasPrefix(name, "highbay-index-"), "%s is left behind", name)
	}

	parent, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	aside := filepath.Join(parent, "aside")
	require.NoError(t, os.Rename(wc.gitDir, aside))
	out, err := exec.CommandContext(t.Context(), "cp", "-Rp", aside, wc.gitDir).CombinedOutput()
	require.NoError(t, err, "%s", out)
	before := registrationEntries(t, wc.gitDir)
	err = reserveIndex(pinned, func() error {
		t.Error("the index lock was taken in the copy of the registration")
		return nil
	})
	require.ErrorIs(t, err, ErrCopyReplaced)
	assert.Equal(t, before, registrationEntries(t, wc.gitDir), "nothing is written in the copy")
}

// TestFindingsFromAPinnedCopyNameOnlyTheFoldersItHolds puts a copy of the
// pinned copy's folder, or of its registration folder, at its path just as
// Git starts the read whose paths a finding quotes: the status that Facts
// reads last, and the last index listing that stagedOnlyPaths reads. Git
// reads the copy at the path, and both readers refuse with ErrCopyReplaced
// rather than return what it holds. It sets PATH, so it cannot run in
// parallel.
func TestFindingsFromAPinnedCopyNameOnlyTheFoldersItHolds(t *testing.T) {
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)
	const shim = `#!/bin/sh
case "$*" in
  *"$HIGHBAY_TEST_GIT_SWAP_AT"*)
    if mkdir "$HIGHBAY_TEST_GIT_SWAPPED" 2>/dev/null; then
        mv "$HIGHBAY_TEST_GIT_FOLDER" "$HIGHBAY_TEST_GIT_ASIDE" &&
            cp -Rp "$HIGHBAY_TEST_GIT_ASIDE" "$HIGHBAY_TEST_GIT_FOLDER" &&
            : > "$HIGHBAY_TEST_GIT_FOLDER/replacement-only.txt" || exit 2
    fi ;;
esac
exec "$HIGHBAY_TEST_GIT" "$@"
`
	for _, tc := range []struct {
		name string
		// swapAt is part of the one Git command before which the shim swaps
		// the folder.
		swapAt string
		// registration swaps the registration folder rather than the copy's.
		registration bool
		// read reads the evidence from pinned, whose HEAD is head.
		read func(t *testing.T, pinned WorkingCopy, head string) error
	}{
		{
			name:   "the status of a detached copy",
			swapAt: strings.Join(copyStatusArgs, " "),
			read: func(t *testing.T, pinned WorkingCopy, _ string) error {
				_, err := pinned.Facts(t.Context())
				return err
			},
		},
		{
			name:         "the staged entries recording would drop",
			swapAt:       "-z HEAD^{tree} --",
			registration: true,
			read: func(t *testing.T, pinned WorkingCopy, head string) error {
				_, err := stagedOnlyPaths(t.Context(), pinned, head, "HEAD^{tree}")
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
			wc, err := MakeCopy(t.Context(), repo, TestsRole, TestsRole.Branch(1), "HEAD")
			require.NoError(t, err)
			head := runGit(t, wc.Dir(), "rev-parse", "HEAD")
			writeFiles(t, wc.Dir(), map[string]string{"staged.txt": "staged\n"})
			runGit(t, wc.Dir(), "add", "--", "staged.txt")
			runGit(t, wc.Dir(), "checkout", "--quiet", "--detach")
			pin, err := wc.Pin()
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, pin.Close()) })

			folder := wc.Dir()
			if tc.registration {
				folder = wc.gitDir
			}
			parent, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			bin := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(shim), 0o700))
			swapped := filepath.Join(parent, "swapped")
			t.Setenv("HIGHBAY_TEST_GIT", realGit)
			t.Setenv("HIGHBAY_TEST_GIT_SWAP_AT", tc.swapAt)
			t.Setenv("HIGHBAY_TEST_GIT_SWAPPED", swapped)
			t.Setenv("HIGHBAY_TEST_GIT_FOLDER", folder)
			t.Setenv("HIGHBAY_TEST_GIT_ASIDE", filepath.Join(parent, "aside"))
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

			require.ErrorIs(t, tc.read(t, pin.Copy(), head), ErrCopyReplaced)
			assert.DirExists(t, swapped, "Git started on the copy put at the path")
		})
	}
}

// TestRecordsCheckReadsTheIndexItHolds stages a version of a file that the
// check's snapshot does not hold, in a pinned copy, and records. Just as Git
// starts the last listing of Record's staged-entry check, the registration
// folder is moved aside and a copy of it is put at its path whose index
// stages the snapshot's version instead, and after that listing the folder
// is moved back. Record refuses, naming the staged version the held index
// records: read by its path, the copy's index would let Record replace the
// index and drop it. It sets PATH, so it cannot run in parallel.
func TestRecordsCheckReadsTheIndexItHolds(t *testing.T) {
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)
	repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
	branch := TestsRole.Branch(1)
	wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
	require.NoError(t, err)
	tip := runGit(t, repo, "rev-parse", branch)
	writeFiles(t, wc.Dir(), map[string]string{"staged.txt": "staged before the check\n"})
	runGit(t, wc.Dir(), "add", "--", "staged.txt")
	staged := runGit(t, wc.Dir(), "rev-parse", ":staged.txt")
	writeFiles(t, wc.Dir(), map[string]string{"staged.txt": "checked\n"})
	pin, err := wc.Pin()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, pin.Close()) })
	verdict := snapshotVerdict(t, pin.Copy())
	parent, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	swapped := filepath.Join(parent, "swapped")
	const shim = `#!/bin/sh
case "$*" in
  *"$HIGHBAY_TEST_GIT_SWAP_AT"*)
    if [ -n "$HIGHBAY_TEST_GIT_FOLDER" ] && mkdir "$HIGHBAY_TEST_GIT_SWAPPED" 2>/dev/null; then
        mv "$HIGHBAY_TEST_GIT_FOLDER" "$HIGHBAY_TEST_GIT_ASIDE" &&
            cp -Rp "$HIGHBAY_TEST_GIT_ASIDE" "$HIGHBAY_TEST_GIT_FOLDER" &&
            rm "$HIGHBAY_TEST_GIT_FOLDER/index.lock" &&
            GIT_INDEX_FILE="$HIGHBAY_TEST_GIT_FOLDER/index" "$HIGHBAY_TEST_GIT" --git-dir="$HIGHBAY_TEST_GIT_FOLDER" \
                --work-tree="$HIGHBAY_TEST_GIT_WC" -c core.hooksPath=/dev/null add -- staged.txt || exit 2
        "$HIGHBAY_TEST_GIT" "$@"
        code=$?
        rm -r "$HIGHBAY_TEST_GIT_FOLDER" && mv "$HIGHBAY_TEST_GIT_ASIDE" "$HIGHBAY_TEST_GIT_FOLDER" || exit 2
        exit $code
    fi ;;
esac
exec "$HIGHBAY_TEST_GIT" "$@"
`
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(shim), 0o700))
	t.Setenv("HIGHBAY_TEST_GIT", realGit)
	t.Setenv("HIGHBAY_TEST_GIT_SWAP_AT", "-z "+verdict.tree+" --")
	t.Setenv("HIGHBAY_TEST_GIT_SWAPPED", swapped)
	t.Setenv("HIGHBAY_TEST_GIT_FOLDER", wc.gitDir)
	t.Setenv("HIGHBAY_TEST_GIT_ASIDE", filepath.Join(parent, "aside"))
	t.Setenv("HIGHBAY_TEST_GIT_WC", wc.Dir())
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	_, err = Record(t.Context(), verdict, branch, tip, "Add the accepted tests")
	require.DirExists(t, swapped, "the last listing ran while the copy of the registration was at its path")
	var refused *AuthorError
	require.ErrorAs(t, err, &refused)
	assert.Contains(t, refused.Finding.Message, "stages entries for 'staged.txt' that match neither")
	assert.Equal(t, tip, runGit(t, repo, "rev-parse", branch), "nothing is recorded")
	assert.Equal(t, staged, runGit(t, wc.Dir(), "rev-parse", ":staged.txt"), "the staged version stays")
}

// TestPrepareOfAPinnedCopyWhoseFolderLeavesSaysSo moves a pinned copy's
// folder away just after one Git command of the base contract read, the last
// Git step Prepare takes before it opens the suite module: after its listing
// of the base tree, or after its object read. Both read committed objects
// through the copy's Git registration, which stays in place, so opening the
// module is what fails. Either way Prepare returns
// ErrCopyTemporarilyMissing, the step to return the folder, rather than a
// finding that the author's module could not be opened or a failure with no
// step. It sets PATH, so it cannot run in parallel.
func TestPrepareOfAPinnedCopyWhoseFolderLeavesSaysSo(t *testing.T) {
	skipInShortMode(t)
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)
	const shim = `#!/bin/sh
"$HIGHBAY_TEST_GIT" "$@"
code=$?
case "$*" in
  *"$HIGHBAY_TEST_GIT_MOVE_AFTER"*)
    if mkdir "$HIGHBAY_TEST_GIT_MOVED" 2>/dev/null; then
        mv "$HIGHBAY_TEST_GIT_FOLDER" "$HIGHBAY_TEST_GIT_ASIDE" || exit 2
    fi ;;
esac
exit $code
`
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(shim), 0o700))
	t.Setenv("HIGHBAY_TEST_GIT", realGit)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct {
		name, after string
	}{
		{name: "while the base contract is read", after: "ls-tree -r -z --full-tree"},
		{name: "after the base contract is read", after: "cat-file --batch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, _ := newProject(t, fixtureProject(t))
			branch := TestsRole.Branch(1)
			wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
			require.NoError(t, err)
			pin, err := wc.Pin()
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, pin.Close()) })
			parent, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			moved := filepath.Join(parent, "moved")
			t.Setenv("HIGHBAY_TEST_GIT_MOVE_AFTER", tc.after)
			t.Setenv("HIGHBAY_TEST_GIT_MOVED", moved)
			t.Setenv("HIGHBAY_TEST_GIT_FOLDER", wc.Dir())
			t.Setenv("HIGHBAY_TEST_GIT_ASIDE", filepath.Join(parent, "aside"))

			_, err = testChecker.Prepare(t.Context(), pin.Copy(), fixtureSuite, branch, "HEAD", refundStories)
			require.DirExists(t, moved, "the folder moved during the base contract read")
			require.ErrorIs(t, err, ErrCopyTemporarilyMissing)
			assert.False(t, errors.As(err, new(*AuthorError)), "the author's module is not at fault")
		})
	}
}

// registrationEntries lists the names in the registration folder dir, in
// os.ReadDir's sorted order.
func registrationEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}
