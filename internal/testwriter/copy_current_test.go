// This file tests the read-only checks for a hold whose copy Highbay cannot
// verify: what is at the role's path now and how its tip relates to a
// recorded update, what making the copy again would do there, and where a
// recorded private folder is.
package testwriter

import (
	"cmp"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestInspectCurrentCopyReportsWhatIsThereNow observes the copy's path after
// an update from From to To was recorded, in each state a person can leave
// it in. It checks the whole observation, including the first reason and
// path behind a change, and for a clean checkout how RelateCopyTip relates
// its tip to the update. Rows with two changes pin the order of the checks.
// Nothing is written.
func TestInspectCurrentCopyReportsWhatIsThereNow(t *testing.T) {
	t.Parallel()
	branch := TestsRole.Branch(1)
	ignore := func(t *testing.T, repo, dir, name string) {
		t.Helper()
		exclude := runGit(t, repo, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
		f, err := os.OpenFile(exclude, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		require.NoError(t, err)
		_, err = f.WriteString(name + "\n")
		require.NoError(t, err)
		require.NoError(t, f.Close())
		writeFiles(t, dir, map[string]string{name: "kept\n"})
	}
	cases := []struct {
		name string
		// leave changes the copy at dir, whose update went from from to to,
		// and returns the tip it leaves, or "" when none is observed.
		leave func(t *testing.T, repo, dir, from, to string) string
		want  CurrentCopyState
		// branch is the branch observed when it is not the recorded one;
		// detached says no branch is.
		branch   string
		detached bool
		reason   CopyChange
		example  string
		relation CopyTipRelation
	}{
		{
			name:     "at To",
			leave:    func(_ *testing.T, _, _, _, to string) string { return to },
			want:     CurrentCopyClean,
			relation: CopyTipAtRecorded,
		},
		{
			name: "at From",
			leave: func(t *testing.T, _, dir, from, _ string) string {
				runGit(t, dir, "reset", "--quiet", "--hard", from)
				return from
			},
			want:     CurrentCopyClean,
			relation: CopyTipAtRecorded,
		},
		{
			name:     "a commit made after To",
			leave:    func(t *testing.T, _, dir, _, _ string) string { return commitIn(t, dir, "later.txt") },
			want:     CurrentCopyClean,
			relation: CopyTipAfterRecorded,
		},
		{
			name: "a commit made after From",
			leave: func(t *testing.T, _, dir, from, _ string) string {
				runGit(t, dir, "reset", "--quiet", "--hard", from)
				return commitIn(t, dir, "instead.txt")
			},
			want:     CurrentCopyClean,
			relation: CopyTipAfterRecorded,
		},
		{
			name: "a commit descending from neither",
			leave: func(t *testing.T, _, dir, _, _ string) string {
				tree := runGit(t, dir, "rev-parse", "HEAD^{tree}")
				unrelated := runGit(t, dir, "commit-tree", tree, "-m", "Unrelated")
				runGit(t, dir, "reset", "--quiet", "--hard", unrelated)
				return unrelated
			},
			want:     CurrentCopyClean,
			relation: CopyTipUnrelated,
		},
		{
			name: "another branch",
			leave: func(t *testing.T, _, dir, _, to string) string {
				runGit(t, dir, "switch", "--quiet", "-c", "other")
				return to
			},
			want:     CurrentCopyClean,
			branch:   "other",
			relation: CopyTipAtRecorded,
		},
		{
			name: "a detached HEAD",
			leave: func(t *testing.T, _, dir, _, to string) string {
				runGit(t, dir, "switch", "--quiet", "--detach")
				return to
			},
			want:     CurrentCopyChanged,
			detached: true,
			reason:   CopyChangeDetached,
		},
		{
			name: "a detached HEAD with a changed file",
			leave: func(t *testing.T, _, dir, _, to string) string {
				runGit(t, dir, "switch", "--quiet", "--detach")
				writeFiles(t, dir, map[string]string{"README.md": "changed\n"})
				return to
			},
			want:     CurrentCopyChanged,
			detached: true,
			reason:   CopyChangeDetached,
		},
		{
			name: "a changed tracked file",
			leave: func(t *testing.T, _, dir, _, to string) string {
				writeFiles(t, dir, map[string]string{"README.md": "changed\n"})
				return to
			},
			want:    CurrentCopyChanged,
			reason:  CopyChangeFiles,
			example: "README.md",
		},
		{
			name: "an untracked file",
			leave: func(t *testing.T, _, dir, _, to string) string {
				writeFiles(t, dir, map[string]string{"notes.txt": "mine\n"})
				return to
			},
			want:    CurrentCopyChanged,
			reason:  CopyChangeFiles,
			example: "notes.txt",
		},
		{
			name: "an ignored file",
			leave: func(t *testing.T, repo, dir, _, to string) string {
				ignore(t, repo, dir, "build.log")
				return to
			},
			want:    CurrentCopyChanged,
			reason:  CopyChangeIgnored,
			example: "build.log",
		},
		{
			name: "an ignored file, an untracked one and a changed one",
			leave: func(t *testing.T, repo, dir, _, to string) string {
				ignore(t, repo, dir, "build.log")
				writeFiles(t, dir, map[string]string{"README.md": "changed\n", "notes.txt": "mine\n"})
				return to
			},
			want:    CurrentCopyChanged,
			reason:  CopyChangeFiles,
			example: "README.md",
		},
		{
			name: "an entry Git skips comparing",
			leave: func(t *testing.T, _, dir, _, to string) string {
				runGit(t, dir, "update-index", "--skip-worktree", "README.md")
				return to
			},
			want:    CurrentCopyChanged,
			reason:  CopyChangeUnchecked,
			example: "README.md",
		},
		{
			name: "an entry Git skips comparing and an ignored file",
			leave: func(t *testing.T, repo, dir, _, to string) string {
				runGit(t, dir, "update-index", "--skip-worktree", "README.md")
				ignore(t, repo, dir, "build.log")
				return to
			},
			want:    CurrentCopyChanged,
			reason:  CopyChangeIgnored,
			example: "build.log",
		},
		{
			name: "a locked registration",
			leave: func(t *testing.T, repo, dir, _, _ string) string {
				runGit(t, repo, "worktree", "lock", dir)
				return ""
			},
			want: CurrentCopyLocked,
		},
		{
			name: "a locked index",
			leave: func(t *testing.T, _, dir, _, _ string) string {
				writeFiles(t, runGit(t, dir, "rev-parse", "--absolute-git-dir"), map[string]string{"index.lock": ""})
				return ""
			},
			want: CurrentCopyBusy,
		},
		{
			name: "nothing at the path",
			leave: func(t *testing.T, _, dir, _, _ string) string {
				require.NoError(t, os.Rename(dir, filepath.Join(t.TempDir(), "aside")))
				return ""
			},
			want: CurrentCopyMissing,
		},
		{
			name: "a folder not linked to the registration",
			leave: func(t *testing.T, _, dir, _, _ string) string {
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
			ctx := t.Context()
			repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
			wc, err := MakeCopy(ctx, repo, TestsRole, branch, "HEAD")
			require.NoError(t, err)
			from := runGit(t, wc.Dir(), "rev-parse", "HEAD")
			to := commitIn(t, wc.Dir(), "tests.txt")
			update := CopyAdvance{Branch: branch, From: from, To: to}
			want := CurrentCopyObservation{
				State: tc.want, Tip: tc.leave(t, repo, wc.Dir(), from, to), Reason: tc.reason, ExamplePath: tc.example,
			}
			if want.Tip != "" && !tc.detached {
				want.Branch = cmp.Or(tc.branch, branch)
			}
			before := folderState(t, repo)

			observed, err := InspectCurrentCopy(ctx, repo, TestsRole)
			require.NoError(t, err)
			assert.Equal(t, want, observed)
			if observed.State == CurrentCopyClean {
				relation, err := RelateCopyTip(ctx, repo, observed.Tip, update)
				require.NoError(t, err)
				assert.Equal(t, tc.relation, relation)
			}
			assert.Equal(t, before, folderState(t, repo), "inspecting writes nothing")
		})
	}
}

// TestInspectCurrentCopyTellsAnIncompleteInspectionFromAChange damages the
// copy's index so git status cannot finish, and checks that
// InspectCurrentCopy returns ErrCopyInspectionIncomplete instead of calling
// the copy changed or clean.
func TestInspectCurrentCopyTellsAnIncompleteInspectionFromAChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
	wc, err := MakeCopy(ctx, repo, TestsRole, TestsRole.Branch(1), "HEAD")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(wc.gitDir, "index"), []byte("not an index"), 0o644))

	observed, err := InspectCurrentCopy(ctx, repo, TestsRole)
	require.ErrorIs(t, err, ErrCopyInspectionIncomplete)
	assert.Equal(t, CurrentCopyObservation{}, observed)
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
// nothing, that a second reading is equal, and that MakeCopy then does what
// the state says, refusing with the observation's own Refusal.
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
			observed, err := InspectEmptySlot(ctx, repo, TestsRole, branch)
			require.NoError(t, err)
			assert.Equal(t, tc.want, observed.State)
			assert.Equal(t, before, folderState(t, repo), "inspecting writes nothing")
			again, err := InspectEmptySlot(ctx, repo, TestsRole, branch)
			require.NoError(t, err)
			assert.Equal(t, observed, again, "two readings of an unchanged repository are equal")

			_, err = MakeCopy(ctx, repo, TestsRole, branch, "HEAD")
			switch tc.want {
			case EmptySlotFree:
				assert.NoError(t, err)
				assert.NoError(t, observed.Refusal())
			case EmptySlotRegistered:
				assert.ErrorIs(t, err, ErrFolderInUse)
				assert.ErrorContains(t, err, "Git still holds its registration and any staged changes.")
				assert.Equal(t, before, folderState(t, repo), "setup preserves the existing registration")
				require.Error(t, observed.Refusal())
				assert.Equal(t, err.Error(), observed.Refusal().Error(), "review and setup say the same")
			case EmptySlotBranchElsewhere:
				assert.ErrorIs(t, err, ErrBranchInUse)
				require.ErrorIs(t, observed.Refusal(), ErrBranchInUse)
				assert.Equal(t, err.Error(), observed.Refusal().Error(), "review and setup say the same")
			case EmptySlotOccupied:
				assert.ErrorIs(t, err, ErrFolderInUse)
				assert.NoError(t, observed.Refusal())
			}
		})
	}
}

// TestRecordedStageFindsAFolderByName gives a deleted copy's registration
// the private folder an earlier recreation attempt made there, and checks
// that RecordedStage finds it by name in today's registration without
// writing, finds nothing for a file of such a name, a name nothing has, or a
// pruned registration, and refuses a name Highbay never gave such a folder.
func TestRecordedStageFindsAFolderByName(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newRecreationFixture(t, false, nil)
	f.deleteCopy(t)
	stage := recreationPrefix + "recorded"
	require.NoError(t, os.Mkdir(filepath.Join(f.wc.gitDir, stage), 0o755))
	before := folderState(t, f.repo)
	path, found, err := RecordedStage(ctx, f.repo, TestsRole, stage)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, filepath.Join(f.wc.gitDir, stage), path)
	assert.Equal(t, before, folderState(t, f.repo), "finding writes nothing")

	writeFiles(t, f.wc.gitDir, map[string]string{recreationPrefix + "file": "not a folder\n"})
	for _, stage := range []string{recreationPrefix + "file", recreationPrefix + "absent"} {
		_, found, err = RecordedStage(ctx, f.repo, TestsRole, stage)
		require.NoError(t, err)
		assert.False(t, found, stage)
	}
	for _, name := range []string{"../" + stage, preparationPrefix + "recorded"} {
		_, _, err = RecordedStage(ctx, f.repo, TestsRole, name)
		assert.Error(t, err, name)
	}
	runGit(t, f.repo, "worktree", "prune")
	_, found, err = RecordedStage(ctx, f.repo, TestsRole, stage)
	require.NoError(t, err)
	assert.False(t, found, "no registration names the path")
}
