package testwriter

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestInspectCurrentCopyStagedSaysWhatTheListingCanShow leaves a present copy
// with staged and unstaged edits in each state InspectCurrentCopyStaged
// reports, and checks the state, that only a readable observation names the
// registration and source, that an unreadable one cannot be listed, and that
// neither call writes anything.
func TestInspectCurrentCopyStagedSaysWhatTheListingCanShow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, f recreationFixture)
		want   StagedCopyState
		// edits is the number of staged changes listed when readable.
		edits int
	}{
		{name: "staged edits beside unstaged ones", want: StagedCopyReadable, edits: 4},
		{
			name:   "nothing staged",
			change: func(t *testing.T, f recreationFixture) { runGit(t, f.wc.Dir(), "reset", "--quiet") },
			want:   StagedCopyReadable,
		},
		{
			name: "nothing at the path",
			change: func(t *testing.T, f recreationFixture) {
				require.NoError(t, os.Rename(f.wc.Dir(), filepath.Join(t.TempDir(), "moved")))
			},
			want: StagedCopyNotLinked,
		},
		{
			name: "a folder at the path that is not the project's copy",
			change: func(t *testing.T, f recreationFixture) {
				require.NoError(t, os.Rename(f.wc.Dir(), filepath.Join(t.TempDir(), "moved")))
				require.NoError(t, os.Mkdir(f.wc.Dir(), 0o755))
			},
			want: StagedCopyNotLinked,
		},
		{
			name:   "the registration locked",
			change: func(t *testing.T, f recreationFixture) { runGit(t, f.repo, "worktree", "lock", f.wc.Dir()) },
			want:   StagedCopyRegistrationLocked,
		},
		{
			name: "Git writing the index",
			change: func(t *testing.T, f recreationFixture) {
				require.NoError(t, os.WriteFile(filepath.Join(f.wc.gitDir, "index.lock"), nil, 0o644))
			},
			want: StagedCopyIndexLocked,
		},
		{
			name: "an entry Git does not compare with its file",
			change: func(t *testing.T, f recreationFixture) {
				runGit(t, f.wc.Dir(), "update-index", "--skip-worktree", "service.go")
			},
			want: StagedCopyUnreadable,
		},
		{
			name: "a path only marked to be added",
			change: func(t *testing.T, f recreationFixture) {
				writeFiles(t, f.wc.Dir(), map[string]string{"later.txt": "later\n"})
				runGit(t, f.wc.Dir(), "add", "--intent-to-add", "later.txt")
			},
			want: StagedCopyUnreadable,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newRecreationFixture(t, false, nil)
			if tc.change != nil {
				tc.change(t, f)
			}
			before := folderState(t, f.repo)

			observed, err := InspectCurrentCopyStaged(ctx, f.repo, TestsRole)
			require.NoError(t, err)
			assert.Equal(t, tc.want, observed.State)
			var listed []StagedCopyChange
			err = VisitCurrentCopyStagedChanges(ctx, f.repo, TestsRole, observed, func(change StagedCopyChange) bool {
				listed = append(listed, change)
				return true
			})
			if tc.want == StagedCopyReadable {
				require.NoError(t, err)
				assert.Equal(t, f.update.Registration, observed.Registration)
				assert.Equal(t, f.update.RegistrationID, observed.RegistrationID)
				assert.Equal(t, f.update.Branch, observed.Source.Branch)
				assert.Equal(t, f.update.From, observed.Source.Head)
				assert.Equal(t, tc.edits > 0, observed.Source.StagedEdits)
				assert.Len(t, listed, tc.edits)
			} else {
				assert.Equal(t, StagedCopyObservation{State: tc.want}, observed, "only a readable copy has a source")
				assert.ErrorIs(t, err, errStagedCopyNotReadable)
				assert.Empty(t, listed)
			}
			assert.Equal(t, before, folderState(t, f.repo), "inspecting and listing write nothing")
		})
	}
}

// TestVisitCurrentCopyStagedChangesListsOnlyTheReviewedState changes the
// present copy after the owner's review, or while the listing runs, and
// checks that a change to the registration, its HEAD or its index refuses
// the listing with ErrCopySourceChanged, before it lists anything when the
// change came first, while an edit that is not staged does not.
func TestVisitCurrentCopyStagedChangesListsOnlyTheReviewedState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// after runs between the review and the listing, and during runs
		// once, when the listing passes its first change.
		after, during func(t *testing.T, f recreationFixture)
		// refused is set when the listing must refuse, and listed is the
		// number of changes visit sees.
		refused bool
		listed  int
	}{
		{
			name: "an unstaged edit after the review",
			after: func(t *testing.T, f recreationFixture) {
				writeFiles(t, f.wc.Dir(), map[string]string{"README.md": "edited\n"})
			},
			listed: 4,
		},
		{
			name:    "a file staged after the review",
			after:   func(t *testing.T, f recreationFixture) { stageFile(t, f, "late.txt") },
			refused: true,
		},
		{
			name: "the registration's ID removed after the review",
			after: func(t *testing.T, f recreationFixture) {
				require.NoError(t, os.Remove(filepath.Join(f.wc.gitDir, registrationIDFile)))
			},
			refused: true,
		},
		{name: "the registration replaced with the same files after the review", after: replaceRegistration, refused: true},
		{
			name: "the branch renamed after the review",
			after: func(t *testing.T, f recreationFixture) {
				runGit(t, f.repo, "branch", "--move", TestsRole.Branch(1), "renamed")
			},
			refused: true,
		},
		{
			name:    "a file staged during the listing",
			during:  func(t *testing.T, f recreationFixture) { stageFile(t, f, "late.txt") },
			refused: true,
			listed:  4,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newRecreationFixture(t, false, nil)
			reviewed, err := InspectCurrentCopyStaged(ctx, f.repo, TestsRole)
			require.NoError(t, err)
			require.Equal(t, StagedCopyReadable, reviewed.State)
			if tc.after != nil {
				tc.after(t, f)
			}
			listed := 0
			err = VisitCurrentCopyStagedChanges(ctx, f.repo, TestsRole, reviewed, func(StagedCopyChange) bool {
				if listed == 0 && tc.during != nil {
					tc.during(t, f)
				}
				listed++
				return true
			})
			if tc.refused {
				assert.ErrorIs(t, err, ErrCopySourceChanged)
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, tc.listed, listed)
		})
	}
}
