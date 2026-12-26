// This file tests the registration ID: BeginCopyAdvance gives a copy's
// registration one ID and refuses anything else at the ID's name, and a held
// update's checks match only the registration holding the recorded ID,
// without ever writing one.
package testwriter

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/shquote"
)

// TestBeginCopyAdvanceGivesTheRegistrationOneID admits updates of one copy
// and checks the ID file: the first admission writes one ID whole, later and
// concurrent admissions keep it, and anything else at its name, or a folder
// Highbay cannot write, refuses the update before anything is saved and is
// left as it was.
func TestBeginCopyAdvanceGivesTheRegistrationOneID(t *testing.T) {
	t.Parallel()
	branch := TestsRole.Branch(1)
	// newCopy makes a copy whose registration has no ID yet and returns it
	// with its HEAD.
	newCopy := func(t *testing.T) (WorkingCopy, string) {
		t.Helper()
		repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
		wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
		require.NoError(t, err)
		return wc, runGit(t, wc.Dir(), "rev-parse", "HEAD")
	}
	// leftovers lists the temporary files admissions left in the registration.
	leftovers := func(t *testing.T, wc WorkingCopy) []string {
		t.Helper()
		left, err := filepath.Glob(filepath.Join(wc.gitDir, registrationIDFile+".*"))
		require.NoError(t, err)
		return left
	}

	t.Run("the first admission writes it and later ones keep it", func(t *testing.T) {
		t.Parallel()
		wc, head := newCopy(t)
		path := filepath.Join(wc.gitDir, registrationIDFile)
		require.NoFileExists(t, path)
		journal := &testAdvanceJournal{}
		first, err := wc.BeginCopyAdvance(t.Context(), branch, head, head, journal)
		require.NoError(t, err)
		assert.True(t, validRegistrationID(first.RegistrationID), first.RegistrationID)
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, first.RegistrationID, string(raw))
		require.NotNil(t, journal.active)
		assert.Equal(t, first, *journal.active)
		second, err := wc.BeginCopyAdvance(t.Context(), branch, head, head, journal)
		require.NoError(t, err)
		assert.Equal(t, first, second)
		assert.Empty(t, leftovers(t, wc))
	})
	t.Run("concurrent admissions agree on one ID", func(t *testing.T) {
		t.Parallel()
		wc, head := newCopy(t)
		ids := make([]string, 8)
		var wg sync.WaitGroup
		for i := range ids {
			wg.Go(func() {
				update, err := wc.BeginCopyAdvance(t.Context(), branch, head, head, &testAdvanceJournal{})
				assert.NoError(t, err)
				ids[i] = update.RegistrationID
			})
		}
		wg.Wait()
		assert.True(t, validRegistrationID(ids[0]), ids[0])
		for _, id := range ids {
			assert.Equal(t, ids[0], id)
		}
		assert.Empty(t, leftovers(t, wc))
	})
	t.Run("an ID published first wins over a new one", func(t *testing.T) {
		t.Parallel()
		wc, _ := newCopy(t)
		const published = "0123456789abcdef0123456789abcdef"
		dir, _, err := openRegistration(wc.gitDir)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, dir.Close()) })
		// A read that finds no ID fails, so a winner's ID removed before the
		// loser reads it back refuses the loser's update.
		_, err = readRegistrationID(dir)
		require.ErrorIs(t, err, errNoRegistrationID)
		require.NoError(t, os.WriteFile(filepath.Join(wc.gitDir, registrationIDFile), []byte(published), 0o644))
		id, err := publishRegistrationID(dir)
		require.NoError(t, err)
		assert.Equal(t, published, id)
		assert.Empty(t, leftovers(t, wc))
	})
	for _, tc := range []struct {
		name string
		// put puts an entry at path, the ID's name.
		put func(t *testing.T, path string)
	}{
		{
			name: "a file of another size",
			put: func(t *testing.T, path string) {
				require.NoError(t, os.WriteFile(path, []byte("not an ID\n"), 0o644))
			},
		},
		{
			name: "a file of an ID's size that is not one",
			put: func(t *testing.T, path string) {
				require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("Z", registrationIDSize)), 0o644))
			},
		},
		{
			name: "a link to an ID",
			put: func(t *testing.T, path string) {
				target := filepath.Join(t.TempDir(), "id")
				require.NoError(t, os.WriteFile(target, []byte("0123456789abcdef0123456789abcdef"), 0o644))
				require.NoError(t, os.Symlink(target, path))
			},
		},
		{
			name: "a folder",
			put:  func(t *testing.T, path string) { require.NoError(t, os.Mkdir(path, 0o755)) },
		},
		{
			name: "a FIFO",
			put:  func(t *testing.T, path string) { require.NoError(t, unix.Mkfifo(path, 0o600)) },
		},
	} {
		t.Run(tc.name+" refuses the update", func(t *testing.T) {
			t.Parallel()
			wc, head := newCopy(t)
			path := filepath.Join(wc.gitDir, registrationIDFile)
			tc.put(t, path)
			before := entryState(t, path)
			journal := &testAdvanceJournal{}
			_, err := wc.BeginCopyAdvance(t.Context(), branch, head, head, journal)
			require.ErrorIs(t, err, errRegistrationIDForeign)
			assert.ErrorContains(t, err, shquote.Quote(path)+
				" is not a file Highbay wrote; move it out of that folder, then try again")
			assert.Nil(t, journal.active, "nothing is saved")
			assert.Equal(t, before, entryState(t, path), "the entry is left as it was")
			assert.Empty(t, leftovers(t, wc))
		})
	}
	for _, tc := range []struct {
		name string
		// unlink breaks the link between wc and its registration.
		unlink func(t *testing.T, wc WorkingCopy)
	}{
		{
			name: "an unrelated folder at the registration's path",
			unlink: func(t *testing.T, wc WorkingCopy) {
				require.NoError(t, os.Rename(wc.gitDir, filepath.Join(filepath.Dir(wc.gitDir), "moved")))
				require.NoError(t, os.Mkdir(wc.gitDir, 0o755))
			},
		},
		{
			name: "another copy's registration at the registration's path",
			unlink: func(t *testing.T, wc WorkingCopy) {
				require.NoError(t, os.Rename(wc.gitDir, filepath.Join(filepath.Dir(wc.gitDir), "moved")))
				other := filepath.Join(t.TempDir(), "other", ".git")
				writeFiles(t, wc.gitDir, map[string]string{"gitdir": other + "\n"})
			},
		},
		{
			name: "a copy that names another registration",
			unlink: func(t *testing.T, wc WorkingCopy) {
				other := filepath.Join(t.TempDir(), "registration")
				writeFiles(t, wc.Dir(), map[string]string{".git": "gitdir: " + other + "\n"})
			},
		},
	} {
		t.Run(tc.name+" refuses the update", func(t *testing.T) {
			t.Parallel()
			wc, head := newCopy(t)
			tc.unlink(t, wc)
			journal := &testAdvanceJournal{}
			_, err := wc.BeginCopyAdvance(t.Context(), branch, head, head, journal)
			require.ErrorIs(t, err, errRegistrationNotTheCopys)
			assert.Nil(t, journal.active, "nothing is saved")
			written, err := filepath.Glob(filepath.Join(filepath.Dir(wc.gitDir), "*", registrationIDFile+"*"))
			require.NoError(t, err)
			assert.Empty(t, written, "no folder gets an ID")
		})
	}
	t.Run("a registration Highbay cannot write to refuses the update", func(t *testing.T) {
		t.Parallel()
		wc, head := newCopy(t)
		require.NoError(t, os.Chmod(wc.gitDir, 0o500))
		t.Cleanup(func() { assert.NoError(t, os.Chmod(wc.gitDir, 0o755)) })
		journal := &testAdvanceJournal{}
		_, err := wc.BeginCopyAdvance(t.Context(), branch, head, head, journal)
		require.ErrorIs(t, err, fs.ErrPermission)
		assert.Nil(t, journal.active, "nothing is saved")
		assert.NoFileExists(t, filepath.Join(wc.gitDir, registrationIDFile))
		assert.Empty(t, leftovers(t, wc))
	})
}

// TestCopyAdvanceChecksTheRegistrationID changes the copy, its registration
// or the saved update after an update was admitted, and checks that
// InspectCopyAdvance reports the installed update only while the copy's
// registration holds the recorded ID, that FinishCopyAdvance moves the branch
// in no other case, and that neither writes the ID. Git's own moves keep
// the ID with the registration.
func TestCopyAdvanceChecksTheRegistrationID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// change changes the copy or f.update after admission.
		change func(t *testing.T, f *recreationFixture)
		want   CopyAdvanceState
	}{
		{name: "nothing changed", want: CopyAdvanceInstalled},
		{
			name: "copy moved away and back with git worktree move",
			change: func(t *testing.T, f *recreationFixture) {
				aside := filepath.Join(t.TempDir(), "aside")
				runGit(t, f.repo, "worktree", "move", f.wc.Dir(), aside)
				runGit(t, f.repo, "worktree", "move", aside, f.wc.Dir())
			},
			want: CopyAdvanceInstalled,
		},
		{
			name: "copy moved away and back with the file system and repaired",
			change: func(t *testing.T, f *recreationFixture) {
				f.deleteCopy(t)
				runGit(t, f.repo, "worktree", "repair", f.aside)
				require.NoError(t, os.Rename(f.aside, f.wc.Dir()))
				runGit(t, f.repo, "worktree", "repair", f.wc.Dir())
			},
			want: CopyAdvanceInstalled,
		},
		{
			name: "copy replaced by another folder holding its files",
			change: func(t *testing.T, f *recreationFixture) {
				f.deleteCopy(t)
				out, err := exec.Command("cp", "-Rp", f.aside, f.wc.Dir()).CombinedOutput()
				require.NoError(t, err, string(out))
			},
			want: CopyAdvanceDifferentFolder,
		},
		{
			// A file system can give both new folders the old ones' device
			// and inode numbers, as Linux runners' do at times.
			name: "registration replaced under the same name with the same numbers",
			change: func(t *testing.T, f *recreationFixture) {
				f.deleteCopy(t)
				runGit(t, f.repo, "worktree", "prune")
				runGit(t, f.repo, "worktree", "add", "--quiet", f.wc.Dir(), f.update.Branch)
				var err error
				f.update.Folder, err = folderIdentity(f.wc.Dir())
				require.NoError(t, err)
				f.update.Registration, err = folderIdentity(f.wc.gitDir)
				require.NoError(t, err)
			},
			want: CopyAdvanceDifferentFolder,
		},
		{
			name:   "update saved without a registration ID",
			change: func(_ *testing.T, f *recreationFixture) { f.update.RegistrationID = "" },
			want:   CopyAdvanceRegistrationUnverified,
		},
		{
			name: "update saved with another ID",
			change: func(_ *testing.T, f *recreationFixture) {
				f.update.RegistrationID = strings.Repeat("0", registrationIDSize)
			},
			want: CopyAdvanceDifferentFolder,
		},
		{
			name: "ID removed from the registration",
			change: func(t *testing.T, f *recreationFixture) {
				require.NoError(t, os.Remove(filepath.Join(f.wc.gitDir, registrationIDFile)))
			},
			want: CopyAdvanceDifferentFolder,
		},
		{
			name: "something else at the ID's name",
			change: func(t *testing.T, f *recreationFixture) {
				require.NoError(t, os.WriteFile(filepath.Join(f.wc.gitDir, registrationIDFile), []byte("not an ID\n"), 0o644))
			},
			want: CopyAdvanceDifferentFolder,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newRecreationFixture(t, false, nil)
			if tc.change != nil {
				tc.change(t, &f)
			}
			id := filepath.Join(f.wc.gitDir, registrationIDFile)
			before := entryState(t, id)
			review, err := f.wc.InspectCopyAdvance(ctx, f.update)
			require.NoError(t, err)
			assert.Equal(t, tc.want, review.State)
			if tc.want == CopyAdvanceInstalled {
				assert.Equal(t, f.review, review)
			} else {
				assert.ErrorIs(t, f.wc.FinishCopyAdvance(ctx, f.update), errHeadMoved)
				assert.Equal(t, f.update.From, runGit(t, f.wc.Dir(), "rev-parse", "HEAD"), "the branch did not move")
			}
			assert.Equal(t, before, entryState(t, id), "checks never write the ID")
		})
	}
	t.Run("an update saved before registration IDs", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
		branch := TestsRole.Branch(1)
		wc, err := MakeCopy(ctx, repo, TestsRole, branch, "HEAD")
		require.NoError(t, err)
		head := runGit(t, wc.Dir(), "rev-parse", "HEAD")
		folder, err := folderIdentity(wc.Dir())
		require.NoError(t, err)
		registration, err := folderIdentity(wc.gitDir)
		require.NoError(t, err)
		update := CopyAdvance{Folder: folder, Registration: registration, Branch: branch, From: head, To: head}

		review, err := wc.InspectCopyAdvance(ctx, update)
		require.NoError(t, err)
		assert.Equal(t, CopyAdvanceRegistrationUnverified, review.State)
		assert.ErrorIs(t, wc.FinishCopyAdvance(ctx, update), errHeadMoved)
		current, err := InspectCurrentCopy(ctx, repo, TestsRole)
		require.NoError(t, err)
		assert.Equal(t, CurrentCopyObservation{State: CurrentCopyClean, Branch: branch, Tip: head}, current)
		require.NoError(t, os.Rename(wc.Dir(), filepath.Join(t.TempDir(), "aside")))
		state, err := InspectMissingCopy(ctx, repo, TestsRole, update)
		require.NoError(t, err)
		assert.Equal(t, MissingCopyRegistrationUnverified, state)
		var refusal *MissingCopyError
		_, err = ClaimCopyRecreation(ctx, repo, TestsRole, update)
		require.ErrorAs(t, err, &refusal)
		assert.Equal(t, MissingCopyRegistrationUnverified, refusal.State)
		_, err = InspectCopyRecreation(ctx, repo, TestsRole, update, CopyRecreation{Stage: stagePrefix + "recorded"})
		require.ErrorAs(t, err, &refusal)
		assert.Equal(t, MissingCopyRegistrationUnverified, refusal.State)
		slot, err := InspectEmptySlot(ctx, repo, TestsRole, branch)
		require.NoError(t, err)
		assert.Equal(t, EmptySlotRegistered, slot)
		assert.NoFileExists(t, filepath.Join(wc.gitDir, registrationIDFile), "no check gives an ID")
	})
}

// entryState describes the entry at path without following a link or
// opening a FIFO: "absent", "link to" its target, "folder", a regular
// file's content, or the type of anything else.
func entryState(t *testing.T, path string) string {
	t.Helper()
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "absent"
	}
	require.NoError(t, err)
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(path)
		require.NoError(t, err)
		return "link to " + target
	case info.IsDir():
		return "folder"
	case info.Mode().IsRegular():
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		return string(raw)
	}
	return info.Mode().Type().String()
}
