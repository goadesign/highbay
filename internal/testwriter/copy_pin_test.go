package testwriter

import (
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
