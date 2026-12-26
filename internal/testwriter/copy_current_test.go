// This file tests the read-only checks for a held update whose copy Highbay
// cannot verify: what is at the role's path now, what making the copy again
// would do there, and where a recorded private folder is.
package testwriter

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestInspectCurrentCopyReportsWhatIsThereNow observes the copy's path after
// an update from From to To was recorded, in each state a person can leave
// it in, and checks the state and tip InspectCurrentCopy reports. Only a
// linked checkout on the recorded branch with nothing changed, untracked,
// ignored or hidden by an index flag is clean; it writes nothing.
func TestInspectCurrentCopyReportsWhatIsThereNow(t *testing.T) {
	t.Parallel()
	branch := TestsRole.Branch(1)
	cases := []struct {
		name string
		// leave changes the copy at dir, whose update went from from to to,
		// and returns the tip it leaves, or "" for none.
		leave func(t *testing.T, repo, dir, registration, from, to string) string
		want  CurrentCopyState
	}{
		{
			name:  "at To",
			leave: func(_ *testing.T, _, _, _, _, to string) string { return to },
			want:  CurrentCopyClean,
		},
		{
			name: "at From",
			leave: func(t *testing.T, _, dir, _, from, _ string) string {
				runGit(t, dir, "reset", "--quiet", "--hard", from)
				return from
			},
			want: CurrentCopyClean,
		},
		{
			name: "a commit made after To",
			leave: func(t *testing.T, _, dir, _, _, _ string) string {
				return commitIn(t, dir, "later.txt")
			},
			want: CurrentCopyCleanDescendant,
		},
		{
			name: "a commit made after From",
			leave: func(t *testing.T, _, dir, _, from, _ string) string {
				runGit(t, dir, "reset", "--quiet", "--hard", from)
				return commitIn(t, dir, "instead.txt")
			},
			want: CurrentCopyCleanDescendant,
		},
		{
			name: "a commit descending from neither",
			leave: func(t *testing.T, _, dir, _, _, _ string) string {
				tree := runGit(t, dir, "rev-parse", "HEAD^{tree}")
				unrelated := runGit(t, dir, "commit-tree", tree, "-m", "Unrelated")
				runGit(t, dir, "reset", "--quiet", "--hard", unrelated)
				return unrelated
			},
			want: CurrentCopyChanged,
		},
		{
			name: "another branch",
			leave: func(t *testing.T, _, dir, _, _, to string) string {
				runGit(t, dir, "switch", "--quiet", "-c", "other")
				return to
			},
			want: CurrentCopyChanged,
		},
		{
			name: "a changed tracked file",
			leave: func(t *testing.T, _, dir, _, _, to string) string {
				writeFiles(t, dir, map[string]string{"README.md": "changed\n"})
				return to
			},
			want: CurrentCopyChanged,
		},
		{
			name: "an untracked file",
			leave: func(t *testing.T, _, dir, _, _, to string) string {
				writeFiles(t, dir, map[string]string{"notes.txt": "mine\n"})
				return to
			},
			want: CurrentCopyChanged,
		},
		{
			name: "an ignored file",
			leave: func(t *testing.T, repo, dir, _, _, to string) string {
				exclude := runGit(t, repo, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
				f, err := os.OpenFile(exclude, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
				require.NoError(t, err)
				_, err = f.WriteString("build.log\n")
				require.NoError(t, err)
				require.NoError(t, f.Close())
				writeFiles(t, dir, map[string]string{"build.log": "kept\n"})
				return to
			},
			want: CurrentCopyChanged,
		},
		{
			name: "an entry Git skips comparing",
			leave: func(t *testing.T, _, dir, _, _, to string) string {
				runGit(t, dir, "update-index", "--skip-worktree", "README.md")
				return to
			},
			want: CurrentCopyChanged,
		},
		{
			name: "a locked index",
			leave: func(t *testing.T, _, _, registration, _, _ string) string {
				writeFiles(t, registration, map[string]string{"index.lock": ""})
				return ""
			},
			want: CurrentCopyBusy,
		},
		{
			name: "nothing at the path",
			leave: func(t *testing.T, _, dir, _, _, _ string) string {
				require.NoError(t, os.Rename(dir, filepath.Join(t.TempDir(), "aside")))
				return ""
			},
			want: CurrentCopyMissing,
		},
		{
			name: "a folder not linked to the registration",
			leave: func(t *testing.T, _, dir, _, _, _ string) string {
				require.NoError(t, os.Rename(dir, filepath.Join(t.TempDir(), "aside")))
				writeFiles(t, dir, map[string]string{"notes.txt": "mine\n"})
				return ""
			},
			want: CurrentCopyNotLinked,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
			wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
			require.NoError(t, err)
			from := runGit(t, wc.Dir(), "rev-parse", "HEAD")
			to := commitIn(t, wc.Dir(), "tests.txt")
			update := CopyAdvance{Branch: branch, From: from, To: to}
			tip := tc.leave(t, repo, wc.Dir(), wc.gitDir, from, to)
			before := folderState(t, repo)

			observed, err := InspectCurrentCopy(t.Context(), repo, TestsRole, update)
			require.NoError(t, err)
			assert.Equal(t, CurrentCopyObservation{State: tc.want, Tip: tip}, observed)
			assert.Equal(t, before, folderState(t, repo), "inspecting writes nothing")
		})
	}
}

// commitIn commits a new file name in the checkout at dir and returns the
// commit.
func commitIn(t *testing.T, dir, name string) string {
	t.Helper()
	writeFiles(t, dir, map[string]string{name: name + "\n"})
	runGit(t, dir, "add", name)
	runGit(t, dir, "commit", "--quiet", "-m", "Add "+name)
	return runGit(t, dir, "rev-parse", "HEAD")
}

// TestInspectEmptySlotSaysWhatMakeCopyWouldDo leaves the Tester's path in
// each state InspectEmptySlot reports and checks the state, that it wrote
// nothing, and that MakeCopy then does what the state says.
func TestInspectEmptySlotSaysWhatMakeCopyWouldDo(t *testing.T) {
	t.Parallel()
	branch := TestsRole.Branch(1)
	for _, tc := range []struct {
		name string
		// leave changes the project at repo before the check.
		leave func(t *testing.T, repo string)
		want  EmptySlotState
	}{
		{name: "nothing there or registered", want: EmptySlotFree},
		{
			name: "a deleted copy's registration",
			leave: func(t *testing.T, repo string) {
				wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
				require.NoError(t, err)
				require.NoError(t, os.RemoveAll(wc.Dir()))
			},
			want: EmptySlotRegistered,
		},
		{
			name: "the branch checked out elsewhere",
			leave: func(t *testing.T, repo string) {
				wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
				require.NoError(t, err)
				runGit(t, repo, "worktree", "move", wc.Dir(), filepath.Join(t.TempDir(), "elsewhere"))
			},
			want: EmptySlotBranchElsewhere,
		},
		{
			name: "a deleted copy's registration and the branch checked out elsewhere",
			leave: func(t *testing.T, repo string) {
				wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
				require.NoError(t, err)
				require.NoError(t, os.RemoveAll(wc.Dir()))
				elsewhere := filepath.Join(t.TempDir(), "elsewhere")
				runGit(t, repo, "worktree", "add", "--quiet", "--force", elsewhere, branch)
			},
			want: EmptySlotBranchElsewhere,
		},
		{
			name: "an entry at the path",
			leave: func(t *testing.T, repo string) {
				require.NoError(t, os.Mkdir(filepath.Join(repo, TestsRole.Folder), 0o755))
			},
			want: EmptySlotOccupied,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
			if tc.leave != nil {
				tc.leave(t, repo)
			}
			before := folderState(t, repo)
			state, err := InspectEmptySlot(ctx, repo, TestsRole, branch)
			require.NoError(t, err)
			assert.Equal(t, tc.want, state)
			assert.Equal(t, before, folderState(t, repo), "inspecting writes nothing")

			_, err = MakeCopy(ctx, repo, TestsRole, branch, "HEAD")
			switch tc.want {
			case EmptySlotFree:
				assert.NoError(t, err)
			case EmptySlotRegistered:
				assert.ErrorIs(t, err, ErrFolderInUse)
				assert.ErrorContains(t, err, "Git still holds its registration and any staged changes.")
				assert.Equal(t, before, folderState(t, repo), "setup preserves the existing registration")
			case EmptySlotBranchElsewhere:
				assert.ErrorIs(t, err, ErrBranchInUse)
			case EmptySlotOccupied:
				assert.ErrorIs(t, err, ErrFolderInUse)
			}
		})
	}
}

// TestRecordedStageFindsAFolderByName claims a private folder for a deleted
// copy and checks that RecordedStage finds it by name in today's
// registration without writing, finds nothing for a file of such a name,
// a name nothing has, or a pruned registration, and refuses a name Highbay
// never gives a private folder.
func TestRecordedStageFindsAFolderByName(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newRecreationFixture(t, false, nil)
	f.deleteCopy(t)
	recreation, err := ClaimCopyRecreation(ctx, f.repo, TestsRole, f.update)
	require.NoError(t, err)
	before := folderState(t, f.repo)
	path, found, err := RecordedStage(ctx, f.repo, TestsRole, recreation.Stage)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, filepath.Join(f.wc.gitDir, recreation.Stage), path)
	assert.Equal(t, before, folderState(t, f.repo), "finding writes nothing")

	writeFiles(t, f.wc.gitDir, map[string]string{stagePrefix + "file": "not a folder\n"})
	for _, stage := range []string{stagePrefix + "file", stagePrefix + "absent"} {
		_, found, err = RecordedStage(ctx, f.repo, TestsRole, stage)
		require.NoError(t, err)
		assert.False(t, found, stage)
	}
	_, _, err = RecordedStage(ctx, f.repo, TestsRole, "../"+recreation.Stage)
	assert.Error(t, err)
	runGit(t, f.repo, "worktree", "prune")
	_, found, err = RecordedStage(ctx, f.repo, TestsRole, recreation.Stage)
	require.NoError(t, err)
	assert.False(t, found, "no registration names the path")
}
