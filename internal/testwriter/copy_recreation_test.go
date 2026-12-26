// This file tests recreating a deleted working copy from its registration
// while an update holds it: what the registration must still show, claiming
// and publishing the private folder, races at the copy's path and its
// registration, folders an earlier call did not finish, and cleanup.
package testwriter

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recreationFixture is a test writer's copy holding an interrupted update:
// the update's files are installed but the branch did not move, and the copy
// holds staged-only work. It records what Git showed before deleteCopy
// removes the folder from its path.
type recreationFixture struct {
	repo   string
	wc     WorkingCopy
	update CopyAdvance
	// pointer is the .git text Git wrote into the copy.
	pointer string
	// staged is git ls-files -s in the copy.
	staged string
	// mode is the copy folder's permissions as Git created it.
	mode fs.FileMode
	// review is InspectCopyAdvance's result for the held update.
	review CopyAdvanceObservation
	// aside is where deleteCopy moved the original folder.
	aside string
}

// TestRecreateCopyRestoresStagedFiles deletes a copy that holds staged-only
// work and recreates it: the staged entries, contents, modes and links come
// back with the .git text Git wrote, with absolute or relative paths, and
// the held update's review sees the same state it saw before. The
// registration's index and the repository's objects stay byte for byte as
// they were. A second call writes nothing, and an edit right after
// publication is refused by the update's restore like any other edit.
func TestRecreateCopyRestoresStagedFiles(t *testing.T) {
	t.Parallel()
	for _, relative := range []bool{false, true} {
		name := "absolute paths"
		if relative {
			name = "relative paths"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newRecreationFixture(t, relative, nil)
			f.deleteCopy(t)
			index, objects := f.gitState(t)

			state, err := InspectMissingCopy(ctx, f.repo, TestsRole, f.update)
			require.NoError(t, err)
			assert.Equal(t, MissingCopyRecreatable, state)
			recreation, err := ClaimCopyRecreation(ctx, f.repo, TestsRole, f.update)
			require.NoError(t, err)
			assert.True(t, strings.HasPrefix(recreation.Stage, stagePrefix))
			where, err := InspectCopyRecreation(ctx, f.repo, TestsRole, f.update, recreation)
			require.NoError(t, err)
			assert.Equal(t, CopyRecreationObservation{
				State:         CopyRecreationPrivate,
				PrivateFolder: filepath.Join(f.wc.gitDir, recreation.Stage),
			}, where)
			for range 2 {
				state, err := RecreateCopy(ctx, f.repo, TestsRole, f.update, recreation)
				require.NoError(t, err)
				assert.Equal(t, CopyRecreationInstalled, state)
			}
			where, err = InspectCopyRecreation(ctx, f.repo, TestsRole, f.update, recreation)
			require.NoError(t, err)
			assert.Equal(t, CopyRecreationObservation{State: CopyRecreationInstalled}, where)
			afterIndex, afterObjects := f.gitState(t)
			assert.Equal(t, index, afterIndex, "the registration's index is only read")
			assert.Equal(t, objects, afterObjects, "no object is written")

			dir := f.wc.Dir()
			pointer, err := os.ReadFile(filepath.Join(dir, ".git"))
			require.NoError(t, err)
			assert.Equal(t, f.pointer, string(pointer))
			assert.Equal(t, f.staged, runGit(t, dir, "ls-files", "-s"))
			readme, err := os.ReadFile(filepath.Join(dir, "README.md"))
			require.NoError(t, err)
			assert.Equal(t, "shop staged\n", string(readme), "the unstaged edit was never staged")
			script, err := os.Lstat(filepath.Join(dir, "run.sh"))
			require.NoError(t, err)
			assert.NotZero(t, script.Mode().Perm()&0o100, "the staged script stays executable")
			link, err := os.Readlink(filepath.Join(dir, "link"))
			require.NoError(t, err)
			assert.Equal(t, "README.md", link)
			assert.NoFileExists(t, filepath.Join(dir, "notes.txt"), "untracked files were never staged")
			folder, err := os.Lstat(dir)
			require.NoError(t, err)
			assert.Equal(t, f.mode, folder.Mode().Perm())
			left, err := filepath.Glob(filepath.Join(f.wc.gitDir, stagePrefix+"*"))
			require.NoError(t, err)
			assert.Empty(t, left)
			assert.ErrorIs(t, RemoveCopyRecreation(ctx, f.repo, TestsRole, f.update, recreation), errCopyRecreationPublished)

			f.update.Folder = recreation.Folder
			wc, found, err := OpenCopy(ctx, f.repo, TestsRole)
			require.NoError(t, err)
			require.True(t, found)
			review, err := wc.InspectCopyAdvance(ctx, f.update)
			require.NoError(t, err)
			assert.Equal(t, f.review, review)
			writeFiles(t, dir, map[string]string{"service.go": "package service\n// edited after publication\n"})
			review, err = wc.InspectCopyAdvance(ctx, f.update)
			require.NoError(t, err)
			assert.NotEqual(t, CopyAdvanceInstalled, review.State)
			assert.ErrorIs(t, wc.RestoreCopyAdvance(ctx, f.update, review.State), ErrCopyAdvanceChanged)
			edited, err := os.ReadFile(filepath.Join(dir, "service.go"))
			require.NoError(t, err)
			assert.Equal(t, "package service\n// edited after publication\n", string(edited))
		})
	}
}

// TestInspectMissingCopyRefusesWhatItCannotVerify changes one fact the
// recreation relies on, before or after the deletion, and checks the state
// that refuses it. A registration on another file system is not covered: a
// test cannot put one there.
func TestInspectMissingCopyRefusesWhatItCannotVerify(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// before changes the live copy; after changes what the deletion left.
		before, after func(t *testing.T, f *recreationFixture)
		want          MissingCopyState
	}{
		{
			name:  "something at the path",
			after: func(t *testing.T, f *recreationFixture) { require.NoError(t, os.Mkdir(f.wc.Dir(), 0o755)) },
			want:  MissingCopyPresent,
		},
		{
			name:  "registration pruned",
			after: func(t *testing.T, f *recreationFixture) { runGit(t, f.repo, "worktree", "prune") },
			want:  MissingCopyRegistrationGone,
		},
		{
			name: "registration replaced under the same name",
			after: func(t *testing.T, f *recreationFixture) {
				runGit(t, f.repo, "worktree", "prune")
				runGit(t, f.repo, "worktree", "add", "--quiet", f.wc.Dir(), f.update.Branch)
				require.NoError(t, os.RemoveAll(f.wc.Dir()))
			},
			want: MissingCopyRegistrationChanged,
		},
		{
			// A file system can give the new registration the old one's
			// device and inode numbers, as Linux runners' do at times.
			name: "registration replaced under the same name with the same numbers",
			after: func(t *testing.T, f *recreationFixture) {
				runGit(t, f.repo, "worktree", "prune")
				runGit(t, f.repo, "worktree", "add", "--quiet", f.wc.Dir(), f.update.Branch)
				require.NoError(t, os.RemoveAll(f.wc.Dir()))
				replaced, err := folderIdentity(f.wc.gitDir)
				require.NoError(t, err)
				f.update.Registration = replaced
			},
			want: MissingCopyRegistrationChanged,
		},
		{
			name:  "update saved without a registration ID",
			after: func(_ *testing.T, f *recreationFixture) { f.update.RegistrationID = "" },
			want:  MissingCopyRegistrationUnverified,
		},
		{
			name: "copy moved and its registration repaired",
			after: func(t *testing.T, f *recreationFixture) {
				moved := filepath.Join(filepath.Dir(f.aside), "moved", ".git")
				require.NoError(t, os.WriteFile(filepath.Join(f.wc.gitDir, "gitdir"), []byte(moved+"\n"), 0o644))
			},
			want: MissingCopyRegistrationChanged,
		},
		{
			name: "registration locked",
			after: func(t *testing.T, f *recreationFixture) {
				require.NoError(t, os.WriteFile(filepath.Join(f.wc.gitDir, "locked"), []byte("on a removable disk"), 0o644))
			},
			want: MissingCopyRegistrationLocked,
		},
		{
			name: "index locked",
			after: func(t *testing.T, f *recreationFixture) {
				require.NoError(t, os.WriteFile(filepath.Join(f.wc.gitDir, "index.lock"), nil, 0o644))
			},
			want: MissingCopyIndexLocked,
		},
		{
			name: "branch moved",
			after: func(t *testing.T, f *recreationFixture) {
				other := runGit(t, f.repo, "commit-tree", "-m", "Elsewhere", "-p", f.update.From, f.update.From+"^{tree}")
				runGit(t, f.repo, "update-ref", "refs/heads/"+f.update.Branch, other)
			},
			want: MissingCopyBranchChanged,
		},
		{
			name: "index missing",
			after: func(t *testing.T, f *recreationFixture) {
				require.NoError(t, os.Remove(filepath.Join(f.wc.gitDir, "index")))
			},
			want: MissingCopyStagedStateUnavailable,
		},
		{
			name: "index byte changed",
			after: func(t *testing.T, f *recreationFixture) {
				changeIndex(t, *f, func(raw []byte) { raw[len(raw)/2] ^= 1 })
			},
			want: MissingCopyStagedStateUnavailable,
		},
		{
			name: "index without a checksum",
			after: func(t *testing.T, f *recreationFixture) {
				changeIndex(t, *f, func(raw []byte) { clear(raw[len(raw)-20:]) })
			},
			want: MissingCopyStagedStateUnavailable,
		},
		{
			name: "conflicted entry",
			before: func(t *testing.T, f *recreationFixture) {
				blob := runGit(t, f.wc.Dir(), "rev-parse", ":README.md")
				var entries strings.Builder
				for _, stage := range []string{"1", "2", "3"} {
					entries.WriteString("100644 " + blob + " " + stage + "\tconflict.txt\n")
				}
				cmd := exec.Command("git", "-C", f.wc.Dir(), "update-index", "--index-info")
				cmd.Stdin = strings.NewReader(entries.String())
				out, err := cmd.CombinedOutput()
				require.NoError(t, err, string(out))
			},
			want: MissingCopyStagedStateUnavailable,
		},
		{
			name: "path only marked to be added",
			before: func(t *testing.T, f *recreationFixture) {
				writeFiles(t, f.wc.Dir(), map[string]string{"planned.txt": "not staged\n"})
				runGit(t, f.wc.Dir(), "add", "-N", "planned.txt")
			},
			want: MissingCopyStagedStateUnavailable,
		},
		{
			name: "committed path only marked to be added",
			before: func(t *testing.T, f *recreationFixture) {
				runGit(t, f.wc.Dir(), "rm", "--quiet", "--cached", "service.go")
				runGit(t, f.wc.Dir(), "add", "-N", "service.go")
			},
			want: MissingCopyStagedStateUnavailable,
		},
		{
			// Git's comparison would skip the file, so a wrong one could pass.
			name: "entry marked assume-unchanged",
			before: func(t *testing.T, f *recreationFixture) {
				runGit(t, f.wc.Dir(), "update-index", "--assume-unchanged", "README.md")
			},
			want: MissingCopyStagedStateUnavailable,
		},
		{
			name: "entry marked skip-worktree",
			before: func(t *testing.T, f *recreationFixture) {
				runGit(t, f.wc.Dir(), "update-index", "--skip-worktree", "service.go")
			},
			want: MissingCopyStagedStateUnavailable,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRecreationFixture(t, false, nil)
			if tc.before != nil {
				tc.before(t, &f)
			}
			f.deleteCopy(t)
			if tc.after != nil {
				tc.after(t, &f)
			}
			state, err := InspectMissingCopy(t.Context(), f.repo, TestsRole, f.update)
			require.NoError(t, err)
			assert.Equal(t, tc.want, state)
		})
	}
}

// TestRecreateCopyLeavesThePathToWhoeverHoldsIt checks the results when the
// path, its registration or the private folder changes hands: a folder that
// appears just before the rename wins and stays untouched, and moving it
// aside lets the same, complete private folder publish without another
// write; the original coming back keeps its files and lets the private
// folder be removed; a registration replaced under the recreated copy is
// refused, and the held update's review reports a different folder; a
// private folder that disappeared is reported lost.
func TestRecreateCopyLeavesThePathToWhoeverHoldsIt(t *testing.T) {
	t.Parallel()
	t.Run("a replacement wins at publication", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		f := newRecreationFixture(t, false, nil)
		f.deleteCopy(t)
		recreation, err := ClaimCopyRecreation(ctx, f.repo, TestsRole, f.update)
		require.NoError(t, err)
		var replacement WorkingCopyFolder
		// An empty folder, which a plain rename would replace.
		where, err := recreateCopy(ctx, f.repo, TestsRole, f.update, recreation, func() {
			require.NoError(t, os.Mkdir(f.wc.Dir(), 0o755))
			replacement, err = folderIdentity(f.wc.Dir())
			require.NoError(t, err)
		})
		require.NoError(t, err)
		assert.Equal(t, CopyRecreationOccupied, where)
		kept, err := sameFolder(f.wc.Dir(), replacement)
		require.NoError(t, err)
		assert.True(t, kept, "the replacement is untouched")
		private, err := sameFolder(filepath.Join(f.wc.gitDir, recreation.Stage), recreation.Folder)
		require.NoError(t, err)
		assert.True(t, private, "the private folder stays in the registration")

		require.NoError(t, os.Rename(f.wc.Dir(), filepath.Join(t.TempDir(), "replacement")))
		where, err = RecreateCopy(ctx, f.repo, TestsRole, f.update, recreation)
		require.NoError(t, err)
		assert.Equal(t, CopyRecreationInstalled, where)
	})
	t.Run("the original comes back", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		f := newRecreationFixture(t, false, nil)
		f.deleteCopy(t)
		recreation, err := ClaimCopyRecreation(ctx, f.repo, TestsRole, f.update)
		require.NoError(t, err)
		require.NoError(t, os.Rename(f.aside, f.wc.Dir()))
		where, err := RecreateCopy(ctx, f.repo, TestsRole, f.update, recreation)
		require.NoError(t, err)
		assert.Equal(t, CopyRecreationOriginal, where)
		observed, err := InspectCopyRecreation(ctx, f.repo, TestsRole, f.update, recreation)
		require.NoError(t, err)
		assert.Equal(t, CopyRecreationObservation{
			State:         CopyRecreationOriginal,
			PrivateFolder: filepath.Join(f.wc.gitDir, recreation.Stage),
		}, observed)
		notes, err := os.ReadFile(filepath.Join(f.wc.Dir(), "notes.txt"))
		require.NoError(t, err)
		assert.Equal(t, "untracked\n", string(notes), "the original keeps its files")

		require.NoError(t, RemoveCopyRecreation(ctx, f.repo, TestsRole, f.update, recreation))
		assert.NoDirExists(t, filepath.Join(f.wc.gitDir, recreation.Stage))
	})
	t.Run("the private folder is gone", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		f := newRecreationFixture(t, false, nil)
		f.deleteCopy(t)
		recreation, err := ClaimCopyRecreation(ctx, f.repo, TestsRole, f.update)
		require.NoError(t, err)
		require.NoError(t, os.Remove(filepath.Join(f.wc.gitDir, recreation.Stage)))
		observed, err := InspectCopyRecreation(ctx, f.repo, TestsRole, f.update, recreation)
		require.NoError(t, err)
		assert.Equal(t, CopyRecreationObservation{State: CopyRecreationLost}, observed)
		where, err := RecreateCopy(ctx, f.repo, TestsRole, f.update, recreation)
		require.NoError(t, err)
		assert.Equal(t, CopyRecreationLost, where)
		assert.NoFileExists(t, f.wc.Dir())
		require.NoError(t, RemoveCopyRecreation(ctx, f.repo, TestsRole, f.update, recreation))

		outside := recreation
		outside.Stage = "../" + recreation.Stage
		_, err = RecreateCopy(ctx, f.repo, TestsRole, f.update, outside)
		assert.ErrorContains(t, err, "is not one folder Highbay created")
	})
	t.Run("a registration replaced after publication", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		f := newRecreationFixture(t, false, nil)
		f.deleteCopy(t)
		recreation, err := ClaimCopyRecreation(ctx, f.repo, TestsRole, f.update)
		require.NoError(t, err)
		where, err := RecreateCopy(ctx, f.repo, TestsRole, f.update, recreation)
		require.NoError(t, err)
		require.Equal(t, CopyRecreationInstalled, where)
		// The same files under the same name, in another folder.
		saved := filepath.Join(t.TempDir(), "registration")
		require.NoError(t, os.Rename(f.wc.gitDir, saved))
		out, err := exec.Command("cp", "-Rp", saved, f.wc.gitDir).CombinedOutput()
		require.NoError(t, err, string(out))

		var refusal *MissingCopyError
		_, err = InspectCopyRecreation(ctx, f.repo, TestsRole, f.update, recreation)
		require.ErrorAs(t, err, &refusal)
		assert.Equal(t, MissingCopyRegistrationChanged, refusal.State)
		_, err = RecreateCopy(ctx, f.repo, TestsRole, f.update, recreation)
		require.ErrorAs(t, err, &refusal)
		assert.Equal(t, MissingCopyRegistrationChanged, refusal.State)
		f.update.Folder = recreation.Folder
		wc, found, err := OpenCopy(ctx, f.repo, TestsRole)
		require.NoError(t, err)
		require.True(t, found)
		review, err := wc.InspectCopyAdvance(ctx, f.update)
		require.NoError(t, err)
		assert.Equal(t, CopyAdvanceDifferentFolder, review.State)
	})
}

// TestRecreateCopyFinishesAFolderACallLeft prepares the claimed folder as a
// call that stopped while writing it leaves one: some staged files and
// folders, with or without the .git file, each as Git writes it. Recreation
// writes only what is missing, keeps every entry already there, and
// publishes the files an uninterrupted call writes, leaving the
// registration's index and objects as they were. Removal deletes such a
// folder as it deletes an empty one.
func TestRecreateCopyFinishesAFolderACallLeft(t *testing.T) {
	t.Parallel()
	// checkout writes the named staged files into stage as Git does.
	checkout := func(t *testing.T, f recreationFixture, stage string, paths ...string) {
		t.Helper()
		runGit(t, stage, append([]string{"--git-dir=" + f.wc.gitDir, "--work-tree=.", "checkout-index"}, paths...)...)
	}
	// writePointer writes the .git file Git writes.
	writePointer := func(t *testing.T, f recreationFixture, stage string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(stage, ".git"), []byte(f.pointer), 0o666))
	}
	for _, tc := range []struct {
		name string
		// prepare leaves the empty claimed folder as a call that stopped
		// could.
		prepare func(t *testing.T, f recreationFixture, stage string)
	}{
		{
			name:    "only the .git file",
			prepare: writePointer,
		},
		{
			name: "the .git file, some files and a folder Git made for a file",
			prepare: func(t *testing.T, f recreationFixture, stage string) {
				writePointer(t, f, stage)
				checkout(t, f, stage, "README.md", "link")
				require.NoError(t, os.Mkdir(filepath.Join(stage, "docs"), 0o777))
			},
		},
		{
			name: "every file but the .git file",
			prepare: func(t *testing.T, f recreationFixture, stage string) {
				checkout(t, f, stage, "--all")
			},
		},
		{
			name: "some files without the .git file",
			prepare: func(t *testing.T, f recreationFixture, stage string) {
				checkout(t, f, stage, "run.sh", "docs/guide.md")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newRecreationFixture(t, false, map[string]string{"docs/guide.md": "guide\n"})
			f.deleteCopy(t)
			index, objects := f.gitState(t)
			reference := filepath.Join(t.TempDir(), "reference")
			require.NoError(t, os.Mkdir(reference, 0o777))
			writePointer(t, f, reference)
			checkout(t, f, reference, "--all")
			left, err := ClaimCopyRecreation(ctx, f.repo, TestsRole, f.update)
			require.NoError(t, err)
			tc.prepare(t, f, filepath.Join(f.wc.gitDir, left.Stage))
			stopped, err := ClaimCopyRecreation(ctx, f.repo, TestsRole, f.update)
			require.NoError(t, err)
			stage := filepath.Join(f.wc.gitDir, stopped.Stage)
			tc.prepare(t, f, stage)
			kept := map[string]fs.FileInfo{}
			require.NoError(t, filepath.WalkDir(stage, func(name string, _ fs.DirEntry, err error) error {
				if err != nil || name == stage {
					return err
				}
				info, err := os.Lstat(name)
				kept[strings.TrimPrefix(name, stage)] = info
				return err
			}))
			require.NotEmpty(t, kept)

			require.NoError(t, RemoveCopyRecreation(ctx, f.repo, TestsRole, f.update, left))
			assert.NoDirExists(t, filepath.Join(f.wc.gitDir, left.Stage))
			where, err := RecreateCopy(ctx, f.repo, TestsRole, f.update, stopped)
			require.NoError(t, err)
			assert.Equal(t, CopyRecreationInstalled, where)
			dir := f.wc.Dir()
			for name, before := range kept {
				after, err := os.Lstat(dir + name)
				require.NoError(t, err)
				assert.True(t, os.SameFile(before, after), "%s was kept, not written again", name)
			}
			assert.Equal(t, folderContents(t, reference)[1:], relativeContents(t, dir, reference),
				"the copy holds what an uninterrupted call writes")
			assert.Equal(t, f.staged, runGit(t, dir, "ls-files", "-s"))
			afterIndex, afterObjects := f.gitState(t)
			assert.Equal(t, index, afterIndex, "the registration's index is only read")
			assert.Equal(t, objects, afterObjects, "no object is written")
		})
	}
}

// TestCopyRecreationWritesReplaceNothing gives the writing steps a .git file
// and a staged file that something put in the folder after Highbay found
// them absent: each stays as it was, and Git's checkout of the taken path
// fails.
func TestCopyRecreationWritesReplaceNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newRecreationFixture(t, false, nil)
	f.deleteCopy(t)
	recreation, err := ClaimCopyRecreation(ctx, f.repo, TestsRole, f.update)
	require.NoError(t, err)
	stage := filepath.Join(f.wc.gitDir, recreation.Stage)
	state, c, err := inspectMissingCopy(ctx, f.repo, TestsRole, f.update)
	require.NoError(t, err)
	require.Equal(t, MissingCopyRecreatable, state)

	late := "gitdir: " + f.repo + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(stage, ".git"), []byte(late), 0o666))
	require.NoError(t, c.writeMissing(ctx, stage))
	pointer, err := os.ReadFile(filepath.Join(stage, ".git"))
	require.NoError(t, err)
	assert.Equal(t, late, string(pointer), "the late .git file stays as it was")

	writeFiles(t, stage, map[string]string{"service.go": "someone's service\n"})
	before := folderContents(t, stage)
	assert.Error(t, c.checkout(ctx, stage, strings.NewReader("service.go\x00")))
	assert.Equal(t, before, folderContents(t, stage), "the late file stays as it was")
}

// TestRecreateCopyKeepsAFolderItDidNotFinish prepares the claimed folder
// with an entry that differs from what Git writes, as a call that stopped
// mid-file or someone else could leave it, even when Git never wrote other
// staged files. Highbay never writes into such a folder, so each one refuses
// publication with ErrCopyRecreationChanged and stays exactly as it was, and
// removal refuses it too. A fresh claim then recreates the copy, and the
// kept folder stays identifiable. A lock that appears after the claim
// refuses the recreation and any new claim.
func TestRecreateCopyKeepsAFolderItDidNotFinish(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// prepare changes the folder after Git wrote every staged file and
		// the .git file.
		prepare func(t *testing.T, f recreationFixture, stage string)
	}{
		{
			name: "a file stopped mid-write",
			prepare: func(t *testing.T, f recreationFixture, stage string) {
				require.NoError(t, os.WriteFile(filepath.Join(stage, "service.go"), []byte("package serv"), 0o644))
			},
		},
		{
			// Git creates a file before it writes its content.
			name: "an empty file beside files Git never wrote",
			prepare: func(t *testing.T, f recreationFixture, stage string) {
				require.NoError(t, os.Remove(filepath.Join(stage, "README.md")))
				require.NoError(t, os.WriteFile(filepath.Join(stage, "service.go"), nil, 0o644))
			},
		},
		{
			name: "an empty .git file",
			prepare: func(t *testing.T, f recreationFixture, stage string) {
				require.NoError(t, os.WriteFile(filepath.Join(stage, ".git"), nil, 0o666))
			},
		},
		{
			name: "a .git file that names another registration",
			prepare: func(t *testing.T, f recreationFixture, stage string) {
				require.NoError(t, os.WriteFile(filepath.Join(stage, ".git"), []byte("gitdir: "+f.repo+"\n"), 0o644))
			},
		},
		{
			name: "someone's file",
			prepare: func(t *testing.T, f recreationFixture, stage string) {
				writeFiles(t, stage, map[string]string{"drafts/plan.txt": "someone's plan\n"})
			},
		},
		{
			// git status reports no empty folder.
			name: "someone's empty folder",
			prepare: func(t *testing.T, f recreationFixture, stage string) {
				require.NoError(t, os.Mkdir(filepath.Join(stage, "empty"), 0o755))
			},
		},
		{
			name: "an executable bit lost while the repository ignores modes",
			prepare: func(t *testing.T, f recreationFixture, stage string) {
				require.NoError(t, os.Chmod(filepath.Join(stage, "run.sh"), 0o644))
				runGit(t, f.repo, "config", "core.fileMode", "false")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newRecreationFixture(t, false, nil)
			f.deleteCopy(t)
			unfinished, err := ClaimCopyRecreation(ctx, f.repo, TestsRole, f.update)
			require.NoError(t, err)
			stage := filepath.Join(f.wc.gitDir, unfinished.Stage)
			require.NoError(t, os.WriteFile(filepath.Join(stage, ".git"), []byte(f.pointer), 0o666))
			runGit(t, stage, "--git-dir="+f.wc.gitDir, "--work-tree=.", "checkout-index", "--all")
			tc.prepare(t, f, stage)
			before := folderContents(t, stage)

			_, err = RecreateCopy(ctx, f.repo, TestsRole, f.update, unfinished)
			assert.ErrorIs(t, err, ErrCopyRecreationChanged)
			assert.Equal(t, before, folderContents(t, stage), "the folder is kept as it was")
			assert.NoFileExists(t, f.wc.Dir())
			err = RemoveCopyRecreation(ctx, f.repo, TestsRole, f.update, unfinished)
			assert.ErrorIs(t, err, ErrCopyRecreationChanged)
			assert.Equal(t, before, folderContents(t, stage), "removal kept the folder as it was")

			runGit(t, f.repo, "config", "core.fileMode", "true")
			retry, err := ClaimCopyRecreation(ctx, f.repo, TestsRole, f.update)
			require.NoError(t, err)
			where, err := RecreateCopy(ctx, f.repo, TestsRole, f.update, retry)
			require.NoError(t, err)
			assert.Equal(t, CopyRecreationInstalled, where)
			assert.Equal(t, f.staged, runGit(t, f.wc.Dir(), "ls-files", "-s"))
			observed, err := InspectCopyRecreation(ctx, f.repo, TestsRole, f.update, unfinished)
			require.NoError(t, err)
			assert.Equal(t, CopyRecreationObservation{State: CopyRecreationOccupied, PrivateFolder: stage}, observed)
		})
	}
	t.Run("a lock after the claim refuses", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		f := newRecreationFixture(t, false, nil)
		f.deleteCopy(t)
		recreation, err := ClaimCopyRecreation(ctx, f.repo, TestsRole, f.update)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(f.wc.gitDir, "index.lock"), nil, 0o644))
		var refusal *MissingCopyError
		_, err = RecreateCopy(ctx, f.repo, TestsRole, f.update, recreation)
		require.ErrorAs(t, err, &refusal)
		assert.Equal(t, MissingCopyIndexLocked, refusal.State)
		_, err = ClaimCopyRecreation(ctx, f.repo, TestsRole, f.update)
		require.ErrorAs(t, err, &refusal)
		assert.Equal(t, MissingCopyIndexLocked, refusal.State)
		assert.NoFileExists(t, f.wc.Dir())
		left, err := filepath.Glob(filepath.Join(f.wc.gitDir, stagePrefix+"*"))
		require.NoError(t, err)
		assert.Equal(t, []string{filepath.Join(f.wc.gitDir, recreation.Stage)}, left, "the refused claim made no folder")
		written, err := os.ReadDir(left[0])
		require.NoError(t, err)
		assert.Empty(t, written, "nothing was written")
	})
	t.Run("a file Git writes that its comparison does not match", func(t *testing.T) {
		// A filter that changes what Git writes without changing it back
		// for the comparison leaves a folder only the last check refuses.
		t.Parallel()
		ctx := t.Context()
		f := newRecreationFixture(t, false, nil)
		f.deleteCopy(t)
		common := runGit(t, f.repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
		writeFiles(t, common, map[string]string{"info/attributes": "service.go filter=upper\n"})
		runGit(t, f.repo, "config", "filter.upper.smudge", "tr a-z A-Z")
		runGit(t, f.repo, "config", "filter.upper.clean", "cat")
		recreation, err := ClaimCopyRecreation(ctx, f.repo, TestsRole, f.update)
		require.NoError(t, err)

		_, err = RecreateCopy(ctx, f.repo, TestsRole, f.update, recreation)
		assert.ErrorIs(t, err, ErrCopyRecreationChanged)
		assert.NoFileExists(t, f.wc.Dir())
		service, err := os.ReadFile(filepath.Join(f.wc.gitDir, recreation.Stage, "service.go"))
		require.NoError(t, err)
		assert.Equal(t, "PACKAGE SERVICE\n// NEXT\n", string(service), "the folder is kept as Git wrote it")
	})
}

// TestPrivateFolderErrorNamesNoPath checks that a failed file operation or
// git command on a private folder keeps why it failed without the folder's
// path, which only CopyRecreationObservation carries. A git listing read as
// it prints fails with the same error as git's.
func TestPrivateFolderErrorNamesNoPath(t *testing.T) {
	t.Parallel()
	folder := filepath.Join(t.TempDir(), stagePrefix+"gone")
	_, opened := os.Open(folder)
	_, ran := git(t.Context(), folder, nil, "status")
	require.ErrorContains(t, opened, folder)
	require.ErrorContains(t, ran, folder)
	streamed := gitEntries(t.Context(), folder, nil, func(string) error { return nil }, "status")
	require.Error(t, streamed)
	assert.Equal(t, ran.Error(), streamed.Error(), "a streamed listing fails as git does")

	err := privateFolderError("open", opened)
	assert.ErrorIs(t, err, fs.ErrNotExist)
	assert.NotContains(t, err.Error(), folder)
	err = privateFolderError("compare the staged files with", ran)
	var exit *exec.ExitError
	assert.ErrorAs(t, err, &exit)
	assert.NotContains(t, err.Error(), folder)
}

// TestCopyReadersStreamALargeIndex gives a held copy an index whose listings
// are longer than maxGitStdout, the most output git keeps for one command.
// The update's review reads such an index, and finds the update's own file
// once it is marked skip-worktree after every other entry. An update that
// deletes that many files is reviewed once installed: an ignored file at its
// last path, or an ignored folder there holding as many files, blocks
// Restore, and with neither the owner can Restore or Finish it, keeping a
// staged edit, an unstaged edit and an untracked file. With that many
// entries staged instead, written into the index alone, recreation refuses
// a skip-worktree entry early or last and a last entry only marked to be
// added, removes a private folder holding none of the files, and recreates
// the copy.
func TestCopyReadersStreamALargeIndex(t *testing.T) {
	t.Parallel()
	large, last := largeIndexFiles()
	t.Run("update review", func(t *testing.T) {
		t.Parallel()
		// The fixture's own review reads this index as installed.
		f := newRecreationFixture(t, false, large)
		assert.Greater(t, len(runGit(t, f.wc.Dir(), "ls-files", "-v", "-z")), maxGitStdout)
		runGit(t, f.wc.Dir(), "update-index", "--skip-worktree", "service.go")
		review, err := f.wc.InspectCopyAdvance(t.Context(), f.update)
		require.NoError(t, err)
		assert.Equal(t, CopyAdvanceUnverified, review.State)
	})
	t.Run("deletion-heavy update", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		// The base adds the large folder and a retired file through the
		// index alone, and the copy starts with their deletion installed:
		// only Restore writes the large folder.
		repo, _ := newProject(t, map[string]string{"service.go": "package service\n", "README.md": "shop\n"})
		blob := runGit(t, repo, "rev-parse", "HEAD:README.md")
		var entries strings.Builder
		for name := range large {
			fmt.Fprintf(&entries, "100644 %s\t%s\n", blob, name)
		}
		fmt.Fprintf(&entries, "100644 %s\tretired\n", blob)
		runGitStdin(t, repo, entries.String(), "update-index", "--index-info")
		tree := runGit(t, repo, "write-tree")
		runGit(t, repo, "read-tree", "HEAD")
		from := runGit(t, repo, "commit-tree", tree, "-p", "HEAD", "-m", "Add a large folder")
		to := runGit(t, repo, "commit-tree", "HEAD^{tree}", "-p", from, "-m", "Retire the large folder")
		branch := TestsRole.Branch(1)
		wc, err := MakeCopy(ctx, repo, TestsRole, branch, to)
		require.NoError(t, err)
		dir := wc.Dir()
		runGit(t, dir, "reset", "--quiet", "--soft", from)
		writeFiles(t, dir, map[string]string{"README.md": "shop staged\n"})
		runGit(t, dir, "add", "README.md")
		writeFiles(t, dir, map[string]string{"README.md": "shop unstaged\n", "notes.txt": "untracked\n"})
		unrelated := func() {
			t.Helper()
			assert.Equal(t, "shop staged", runGit(t, dir, "show", ":README.md"))
			for name, want := range map[string]string{"README.md": "shop unstaged\n", "notes.txt": "untracked\n"} {
				data, err := os.ReadFile(filepath.Join(dir, name))
				require.NoError(t, err)
				assert.Equal(t, want, string(data), name)
			}
		}
		update, err := wc.BeginCopyAdvance(ctx, branch, from, to, &testAdvanceJournal{})
		require.NoError(t, err)
		// The update's own path list is longer than git keeps, and every
		// other listing of its paths, the copy's status among them, prints
		// more for each path.
		assert.Greater(t, len(runGit(t, dir, "diff-tree", "-r", "-z", "--name-only", from, to)), maxGitStdout)
		review, err := wc.InspectCopyAdvance(ctx, update)
		require.NoError(t, err)
		assert.Equal(t, CopyAdvanceInstalled, review.State)
		assert.Equal(t, len(large)+1, len(review.Paths))

		// The owner's ignored file sits where Restore puts the last path.
		exclude := runGit(t, dir, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
		require.NoError(t, os.MkdirAll(filepath.Dir(exclude), 0o755))
		require.NoError(t, os.WriteFile(exclude, []byte("/retired\n"), 0o600))
		writeFiles(t, dir, map[string]string{"retired": "owner draft\n"})
		review, err = wc.InspectCopyAdvance(ctx, update)
		require.NoError(t, err)
		assert.Equal(t, CopyAdvanceRestoreBlocked, review.State, "an ignored file at the last path")
		assert.ErrorIs(t, wc.RestoreCopyAdvance(ctx, update, review.State), ErrCopyAdvanceChanged)
		data, err := os.ReadFile(filepath.Join(dir, "retired"))
		require.NoError(t, err)
		assert.Equal(t, "owner draft\n", string(data))
		// An ignored folder there makes Git list every file in it.
		require.NoError(t, os.Remove(filepath.Join(dir, "retired")))
		kept := make(map[string]string, len(large))
		for name := range large {
			kept["retired/"+name] = ""
		}
		writeFiles(t, dir, kept)
		var collision *IgnoredAdvanceCollision
		require.ErrorAs(t, wc.refuseIgnoredAdvance(ctx, to, from), &collision)
		assert.Equal(t, len(large), collision.PathCount)
		require.NoError(t, os.RemoveAll(filepath.Join(dir, "retired")))

		review, err = wc.InspectCopyAdvance(ctx, update)
		require.NoError(t, err)
		require.Equal(t, CopyAdvanceInstalled, review.State)
		require.NoError(t, wc.RestoreCopyAdvance(ctx, update, review.State))
		assert.FileExists(t, filepath.Join(dir, filepath.FromSlash(last)))
		unrelated()

		runGit(t, dir, "read-tree", "-m", "-u", from, to)
		review, err = wc.InspectCopyAdvance(ctx, update)
		require.NoError(t, err)
		require.Equal(t, CopyAdvanceInstalled, review.State)
		require.NoError(t, wc.FinishCopyAdvance(ctx, update))
		review, err = wc.InspectCopyAdvance(ctx, update)
		require.NoError(t, err)
		assert.Equal(t, CopyAdvanceFinished, review.State)
		assert.Equal(t, to, runGit(t, dir, "rev-parse", "HEAD"))
		assert.NoFileExists(t, filepath.Join(dir, filepath.FromSlash(last)))
		unrelated()
	})
	t.Run("recreation", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		f := newRecreationFixture(t, false, nil)
		// Each staged entry reuses README.md's committed content.
		blob := runGit(t, f.wc.Dir(), "rev-parse", "HEAD:README.md")
		var entries strings.Builder
		for name := range large {
			fmt.Fprintf(&entries, "100644 %s\t%s\n", blob, name)
		}
		runGitStdin(t, f.wc.Dir(), entries.String(), "update-index", "--index-info")
		f.deleteCopy(t)
		added := runGit(t, f.aside, "diff-index", "--cached", "--name-status", "-z", "--diff-filter=AD", "HEAD")
		assert.Greater(t, len(added), maxGitStdout)
		inspect := func() MissingCopyState {
			t.Helper()
			state, err := InspectMissingCopy(ctx, f.repo, TestsRole, f.update)
			require.NoError(t, err)
			return state
		}
		// The moved copy still names the registration, so Git run there
		// changes the registration's index. A refusal at an early entry
		// stops git before it prints the rest.
		runGit(t, f.aside, "update-index", "--skip-worktree", "README.md")
		assert.Equal(t, MissingCopyStagedStateUnavailable, inspect(), "an early skip-worktree entry")
		runGit(t, f.aside, "update-index", "--no-skip-worktree", "README.md")
		runGit(t, f.aside, "update-index", "--skip-worktree", "service.go")
		assert.Equal(t, MissingCopyStagedStateUnavailable, inspect(), "a late skip-worktree entry")
		runGit(t, f.aside, "update-index", "--no-skip-worktree", "service.go")
		writeFiles(t, f.aside, map[string]string{"zz-marked.txt": "marked\n"})
		runGit(t, f.aside, "add", "-N", "zz-marked.txt")
		assert.Equal(t, MissingCopyStagedStateUnavailable, inspect(), "a late entry only marked to be added")
		runGit(t, f.aside, "rm", "--quiet", "--cached", "zz-marked.txt")
		require.Equal(t, MissingCopyRecreatable, inspect())

		// The empty folder lacks every staged file, and status lists each.
		unfinished, err := ClaimCopyRecreation(ctx, f.repo, TestsRole, f.update)
		require.NoError(t, err)
		require.NoError(t, RemoveCopyRecreation(ctx, f.repo, TestsRole, f.update, unfinished))
		assert.NoDirExists(t, filepath.Join(f.wc.gitDir, unfinished.Stage))
		recreation, err := ClaimCopyRecreation(ctx, f.repo, TestsRole, f.update)
		require.NoError(t, err)
		state, err := RecreateCopy(ctx, f.repo, TestsRole, f.update, recreation)
		require.NoError(t, err)
		assert.Equal(t, CopyRecreationInstalled, state)
		assert.FileExists(t, filepath.Join(f.wc.Dir(), filepath.FromSlash(last)))
	})
}

// newRecreationFixture makes the test writer's copy of a new project, then
// installs an update's files without moving the branch and stages work only
// the copy's index holds: an edit with an unstaged edit on top, a new
// executable script and a symbolic link, beside an untracked file. With
// relative, Git records the copy and its registration by relative paths.
// The project commits files beside its own service.go and README.md.
func newRecreationFixture(t *testing.T, relative bool, files map[string]string) recreationFixture {
	t.Helper()
	ctx := t.Context()
	project := map[string]string{"service.go": "package service\n", "README.md": "shop\n"}
	for name, content := range files {
		project[name] = content
	}
	repo, _ := newProject(t, project)
	if relative {
		runGit(t, repo, "config", "worktree.useRelativePaths", "true")
	}
	from := runGit(t, repo, "rev-parse", "HEAD")
	writeFiles(t, repo, map[string]string{"service.go": "package service\n// next\n"})
	runGit(t, repo, "commit", "--quiet", "-am", "Advance the service")
	to := runGit(t, repo, "rev-parse", "HEAD")
	branch := TestsRole.Branch(1)
	wc, err := MakeCopy(ctx, repo, TestsRole, branch, from)
	require.NoError(t, err)

	dir := wc.Dir()
	runGit(t, dir, "read-tree", "-m", "-u", from, to)
	writeFiles(t, dir, map[string]string{"README.md": "shop staged\n", "run.sh": "#!/bin/sh\n", "notes.txt": "untracked\n"})
	require.NoError(t, os.Chmod(filepath.Join(dir, "run.sh"), 0o755))
	require.NoError(t, os.Symlink("README.md", filepath.Join(dir, "link")))
	runGit(t, dir, "add", "README.md", "run.sh", "link")
	writeFiles(t, dir, map[string]string{"README.md": "shop unstaged\n"})

	update, err := wc.BeginCopyAdvance(ctx, branch, from, to, &testAdvanceJournal{})
	require.NoError(t, err)
	review, err := wc.InspectCopyAdvance(ctx, update)
	require.NoError(t, err)
	require.Equal(t, CopyAdvanceInstalled, review.State)
	pointer, err := os.ReadFile(filepath.Join(dir, ".git"))
	require.NoError(t, err)
	folder, err := os.Lstat(dir)
	require.NoError(t, err)
	return recreationFixture{
		repo:    repo,
		wc:      wc,
		update:  update,
		pointer: string(pointer),
		staged:  runGit(t, dir, "ls-files", "-s"),
		mode:    folder.Mode().Perm(),
		review:  review,
	}
}

// largeIndexFiles returns files with long paths, enough of them that each
// listing of them prints more than maxGitStdout: every listing prints at
// least a NUL beside each path, as a list of names alone does. Each path
// stays within every file system's limits, even inside a short folder, and
// sorts after README.md and before the fixture's retired file and
// service.go; the last one is returned.
func largeIndexFiles() (map[string]string, string) {
	folder := strings.Repeat("a", 200) + "/" + strings.Repeat("b", 200)
	files := map[string]string{}
	var last string
	for listed := 0; listed <= maxGitStdout; listed += len(last) + 1 {
		last = fmt.Sprintf("%s/%05d-%s", folder, len(files), strings.Repeat("c", 90))
		files[last] = "large\n"
	}
	return files, last
}

// deleteCopy moves the copy's folder out of the project, where nothing in
// Git can find it; the original copy stays aside for a test that returns it.
func (f *recreationFixture) deleteCopy(t *testing.T) {
	t.Helper()
	f.aside = filepath.Join(t.TempDir(), "aside")
	require.NoError(t, os.Rename(f.wc.Dir(), f.aside))
}

// gitState returns the SHA-256 digest of the deleted copy's index and the
// names of the repository's object files.
func (f recreationFixture) gitState(t *testing.T) (string, []string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.wc.gitDir, "index"))
	require.NoError(t, err)
	index := fmt.Sprintf("%x", sha256.Sum256(raw))
	objects := filepath.Join(runGit(t, f.repo, "rev-parse", "--path-format=absolute", "--git-common-dir"), "objects")
	var names []string
	require.NoError(t, filepath.WalkDir(objects, func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			names = append(names, name)
		}
		return err
	}))
	return index, names
}

// folderContents lists every entry under dir with its type, permissions and,
// for a file or link, its content or target.
func folderContents(t *testing.T, dir string) []string {
	t.Helper()
	var entries []string
	require.NoError(t, filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entry := name + " " + info.Mode().String()
		switch {
		case info.Mode().IsRegular():
			raw, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			entry += " " + string(raw)
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(name)
			if err != nil {
				return err
			}
			entry += " " + target
		}
		entries = append(entries, entry)
		return nil
	}))
	return entries
}

// relativeContents lists folderContents of dir without dir itself, each
// entry named as if it were under base.
func relativeContents(t *testing.T, dir, base string) []string {
	t.Helper()
	var entries []string
	for _, entry := range folderContents(t, dir)[1:] {
		entries = append(entries, base+strings.TrimPrefix(entry, dir))
	}
	return entries
}

// changeIndex rewrites the deleted copy's index file through change.
func changeIndex(t *testing.T, f recreationFixture, change func([]byte)) {
	t.Helper()
	path := filepath.Join(f.wc.gitDir, "index")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	change(raw)
	require.NoError(t, os.WriteFile(path, raw, 0o644))
}
