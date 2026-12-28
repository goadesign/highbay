// This file tests what a restoration of a deleted working copy does when
// something changes while it runs: a folder at the copy's path, a private
// folder that leaves its name, a registration, ID, index, HEAD or branch
// that changes after the claim, a folder whose files do not match, the
// caller's publish step, and Git's own cleanup. Every refusal moves nothing,
// leaves the private folder where InspectCopyPreparation finds it, and lets
// the owner ask for a new restoration.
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

// TestRestoreCopyLeavesThePathToWhoeverHoldsIt checks that a restoration
// never takes the copy's path from someone else. An empty folder made just
// before the rename stays there and the private folder stays private, so
// the owner can restore once it moves aside; the original coming back keeps
// its files; a private folder that disappeared, or a new folder under its
// name, is reported lost; and a registration replaced after publication
// makes the saved record read as occupied.
func TestRestoreCopyLeavesThePathToWhoeverHoldsIt(t *testing.T) {
	t.Parallel()
	t.Run("a replacement wins at publication", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		f := newRecreationFixture(t, false, nil)
		f.deleteCopy(t)
		r := claimRestoration(t, f)
		p := r.Record()
		stage := filepath.Join(f.common(t), p.Stage)
		var replacement WorkingCopyFolder
		// An empty folder, which a plain rename would replace.
		state, err := r.restore(ctx, publishWithRename, restoreHooks{beforeRename: func() {
			require.NoError(t, os.Mkdir(f.wc.Dir(), 0o755))
			var err error
			replacement, err = folderIdentity(f.wc.Dir())
			require.NoError(t, err)
		}})
		assert.ErrorIs(t, err, fs.ErrExist)
		assert.Equal(t, CopyRecreationOccupied, state)
		require.NoError(t, r.Close())
		kept, err := sameFolder(f.wc.Dir(), replacement)
		require.NoError(t, err)
		assert.True(t, kept, "the replacement is untouched")
		where, err := InspectCopyPreparation(ctx, f.repo, TestsRole, p)
		require.NoError(t, err)
		assert.Equal(t, CopyRecreationObservation{State: CopyRecreationOccupied, PrivateFolder: stage}, where)

		require.NoError(t, os.Rename(f.wc.Dir(), filepath.Join(t.TempDir(), "replacement")))
		retry := claimRestoration(t, f)
		state, err = retry.Restore(ctx, publishWithRename)
		require.NoError(t, err)
		require.NoError(t, retry.Close())
		assert.Equal(t, CopyRecreationInstalled, state)
		assert.NotEqual(t, p.Stage, retry.Record().Stage, "each attempt makes its own folder")
		private, err := sameFolder(stage, p.Folder)
		require.NoError(t, err)
		assert.True(t, private, "the earlier folder stays where it was")
	})
	t.Run("the original comes back", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		f := newRecreationFixture(t, false, nil)
		f.deleteCopy(t)
		r := claimRestoration(t, f)
		p := r.Record()
		require.NoError(t, os.Rename(f.aside, f.wc.Dir()))
		state, err := r.Restore(ctx, publishWithRename)
		require.NoError(t, err)
		require.NoError(t, r.Close())
		assert.Equal(t, CopyRecreationOccupied, state)
		notes, err := os.ReadFile(filepath.Join(f.wc.Dir(), "notes.txt"))
		require.NoError(t, err)
		assert.Equal(t, "untracked\n", string(notes), "the original keeps its files")
		stage := filepath.Join(f.common(t), p.Stage)
		where, err := InspectCopyPreparation(ctx, f.repo, TestsRole, p)
		require.NoError(t, err)
		assert.Equal(t, CopyRecreationObservation{State: CopyRecreationOccupied, PrivateFolder: stage}, where)
		written, err := os.ReadDir(stage)
		require.NoError(t, err)
		assert.Empty(t, written, "nothing was written")
	})
	for _, replaced := range []bool{false, true} {
		name := "the private folder is gone"
		if replaced {
			name = "a new folder under the private folder's name"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newRecreationFixture(t, false, nil)
			f.deleteCopy(t)
			r := claimRestoration(t, f)
			p := r.Record()
			stage := filepath.Join(f.common(t), p.Stage)
			require.NoError(t, os.Remove(stage))
			if replaced {
				require.NoError(t, os.Mkdir(stage, 0o755))
			}
			where, err := InspectCopyPreparation(ctx, f.repo, TestsRole, p)
			require.NoError(t, err)
			assert.Equal(t, CopyRecreationObservation{State: CopyRecreationLost}, where)
			state, err := r.Restore(ctx, publishWithRename)
			require.NoError(t, err)
			require.NoError(t, r.Close())
			assert.Equal(t, CopyRecreationLost, state)
			assert.NoFileExists(t, f.wc.Dir())
			if replaced {
				written, err := os.ReadDir(stage)
				require.NoError(t, err)
				assert.Empty(t, written, "the new folder is not written")
			}

			for _, stage := range []string{"../" + p.Stage, recreationPrefix + "recorded", preparationPrefix} {
				outside := p
				outside.Stage = stage
				_, err = InspectCopyPreparation(ctx, f.repo, TestsRole, outside)
				assert.ErrorContains(t, err, "is not one folder Highbay created", stage)
			}
		})
	}
	for _, changed := range []struct {
		name   string
		change func(t *testing.T, f recreationFixture)
	}{
		{name: "the registration was replaced after publication", change: replaceRegistration},
		{
			name: "the registration ID changed after publication",
			change: func(t *testing.T, f recreationFixture) {
				require.NoError(t, os.Remove(filepath.Join(f.wc.gitDir, registrationIDFile)))
			},
		},
	} {
		t.Run(changed.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newRecreationFixture(t, false, nil)
			f.deleteCopy(t)
			r := claimRestoration(t, f)
			p := r.Record()
			state, err := r.Restore(ctx, publishWithRename)
			require.NoError(t, err)
			require.NoError(t, r.Close())
			require.Equal(t, CopyRecreationInstalled, state)
			changed.change(t, f)
			sameNumbers, err := sameFolder(f.wc.Dir(), p.Folder)
			require.NoError(t, err)
			require.True(t, sameNumbers)

			where, err := InspectCopyPreparation(ctx, f.repo, TestsRole, p)
			require.NoError(t, err)
			assert.Equal(t, CopyRecreationObservation{State: CopyRecreationOccupied}, where)
			f.update.Folder = p.Folder
			wc, found, err := OpenCopy(ctx, f.repo, TestsRole)
			require.NoError(t, err)
			require.True(t, found)
			review, err := wc.InspectCopyAdvance(ctx, f.update)
			require.NoError(t, err)
			assert.Equal(t, CopyAdvanceDifferentFolder, review.State)
		})
	}
}

// TestRestoreCopyRefusesWhatChangedSinceTheClaim changes one fact the claim
// relied on, after the claim or while Git writes the private folder, and
// checks that Restore refuses with the change's error and moves nothing: the
// private folder stays private, empty when the change came before any
// write, and nothing is at the copy's path. A review that is stale when the
// owner asks, even for a registration replaced by one with the same staged
// files, refuses the claim itself, which then makes no folder.
func TestRestoreCopyRefusesWhatChangedSinceTheClaim(t *testing.T) {
	t.Parallel()
	for _, stale := range []struct {
		name   string
		change func(t *testing.T, f recreationFixture)
	}{
		{
			name:   "a file staged after the review",
			change: func(t *testing.T, f recreationFixture) { stageFile(t, f, "late.txt") },
		},
		{name: "the registration replaced with the same files after the review", change: replaceRegistration},
		{
			name: "the registration's ID removed after the review",
			change: func(t *testing.T, f recreationFixture) {
				require.NoError(t, os.Remove(filepath.Join(f.wc.gitDir, registrationIDFile)))
			},
		},
		{
			// Git moves the registration's HEAD to the new name and leaves its
			// index as it was, so only the claim's own comparison sees it.
			name: "the branch renamed after the review",
			change: func(t *testing.T, f recreationFixture) {
				runGit(t, f.repo, "branch", "--move", TestsRole.Branch(1), "renamed")
			},
		},
	} {
		t.Run(stale.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newRecreationFixture(t, false, nil)
			f.deleteCopy(t)
			reviewed, err := InspectMissingCopy(ctx, f.repo, TestsRole)
			require.NoError(t, err)
			stale.change(t, f)
			index, _ := f.gitState(t)
			_, err = ClaimCopyRestoration(ctx, f.repo, TestsRole, reviewed)
			assert.ErrorIs(t, err, ErrCopySourceChanged)
			left, err := filepath.Glob(filepath.Join(f.common(t), preparationPrefix+"*"))
			require.NoError(t, err)
			assert.Empty(t, left, "a refused claim makes no folder")
			assert.NoFileExists(t, f.wc.Dir())
			after, _ := f.gitState(t)
			assert.Equal(t, index, after, "the registration's index is only read")
		})
	}
	for _, tc := range []struct {
		name string
		// change runs after the claim, or once Git wrote the private folder
		// when whileWriting is set.
		change       func(t *testing.T, f recreationFixture)
		whileWriting bool
		// want is the refusal's error, or wantState its *MissingCopyError's
		// state.
		want      error
		wantState MissingCopyState
	}{
		{
			name:   "a file staged",
			change: func(t *testing.T, f recreationFixture) { stageFile(t, f, "late.txt") },
			want:   ErrCopySourceChanged,
		},
		{
			name: "the index replaced with the same bytes",
			change: func(t *testing.T, f recreationFixture) {
				index := filepath.Join(f.wc.gitDir, "index")
				raw, err := os.ReadFile(index)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(index+".new", raw, 0o644))
				require.NoError(t, os.Rename(index+".new", index))
			},
			want: ErrCopySourceChanged,
		},
		{
			name: "HEAD detached at the same commit",
			change: func(t *testing.T, f recreationFixture) {
				require.NoError(t, os.WriteFile(filepath.Join(f.wc.gitDir, "HEAD"), []byte(f.update.From+"\n"), 0o644))
			},
			want: ErrCopySourceChanged,
		},
		{
			name: "the branch moved",
			change: func(t *testing.T, f recreationFixture) {
				runGit(t, f.repo, "update-ref", "refs/heads/"+f.update.Branch, f.update.To)
			},
			want: ErrCopySourceChanged,
		},
		{
			name:   "the registration replaced under the same name",
			change: replaceRegistration,
			want:   ErrCopySourceChanged,
		},
		{
			name: "the registration's ID removed",
			change: func(t *testing.T, f recreationFixture) {
				require.NoError(t, os.Remove(filepath.Join(f.wc.gitDir, registrationIDFile)))
			},
			want: ErrCopySourceChanged,
		},
		{
			name:      "the registration pruned",
			change:    func(t *testing.T, f recreationFixture) { runGit(t, f.repo, "worktree", "prune") },
			wantState: MissingCopyRegistrationGone,
		},
		{
			name: "the registration locked",
			change: func(t *testing.T, f recreationFixture) {
				require.NoError(t, os.WriteFile(filepath.Join(f.wc.gitDir, "locked"), nil, 0o644))
			},
			wantState: MissingCopyRegistrationLocked,
		},
		{
			name: "the index locked",
			change: func(t *testing.T, f recreationFixture) {
				require.NoError(t, os.WriteFile(filepath.Join(f.wc.gitDir, "index.lock"), nil, 0o644))
			},
			wantState: MissingCopyIndexLocked,
		},
		{
			// The folder then differs from the new index, and the refusal
			// names the index.
			name:         "a file staged while Git wrote the folder",
			change:       func(t *testing.T, f recreationFixture) { stageFile(t, f, "late.txt") },
			whileWriting: true,
			want:         ErrCopySourceChanged,
		},
		{
			// The folder still matches; the check inside rename refuses.
			name: "the index rewritten with the same entries while Git wrote the folder",
			change: func(t *testing.T, f recreationFixture) {
				blob := runGit(t, f.repo, "--git-dir="+f.wc.gitDir, "rev-parse", ":README.md")
				runGit(t, f.repo, "--git-dir="+f.wc.gitDir, "update-index", "--cacheinfo", "100644,"+blob+",README.md")
			},
			whileWriting: true,
			want:         ErrCopySourceChanged,
		},
		{
			name: "the index locked while Git wrote the folder",
			change: func(t *testing.T, f recreationFixture) {
				require.NoError(t, os.WriteFile(filepath.Join(f.wc.gitDir, "index.lock"), nil, 0o644))
			},
			whileWriting: true,
			wantState:    MissingCopyIndexLocked,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newRecreationFixture(t, false, nil)
			f.deleteCopy(t)
			r := claimRestoration(t, f)
			p := r.Record()
			var hooks restoreHooks
			if tc.whileWriting {
				hooks.afterFill = func(string) { tc.change(t, f) }
			} else {
				tc.change(t, f)
			}
			state, err := r.restore(ctx, publishWithRename, hooks)
			require.NoError(t, r.Close())
			assert.Equal(t, CopyRecreationPrivate, state)
			if tc.want != nil {
				assert.ErrorIs(t, err, tc.want)
			} else {
				var refusal *MissingCopyError
				require.ErrorAs(t, err, &refusal)
				assert.Equal(t, tc.wantState, refusal.State)
			}
			assert.NoFileExists(t, f.wc.Dir())
			stage := filepath.Join(f.common(t), p.Stage)
			where, err := InspectCopyPreparation(ctx, f.repo, TestsRole, p)
			require.NoError(t, err)
			assert.Equal(t, CopyRecreationObservation{State: CopyRecreationPrivate, PrivateFolder: stage}, where)
			written, err := os.ReadDir(stage)
			require.NoError(t, err)
			assert.Equal(t, !tc.whileWriting, len(written) == 0, "Git writes only once every check passed")
		})
	}
}

// TestRestoreCopyPublishesOnlyThroughTheCallback checks the publish
// contract: rename moves the folder once and only while publish runs,
// Restore returns publish's error with where the folder is, and each
// restoration runs once and keeps its folder when closed. A publish that
// never renames leaves the folder private for a new restoration's owner to
// see.
func TestRestoreCopyPublishesOnlyThroughTheCallback(t *testing.T) {
	t.Parallel()
	errSave := errors.New("saving the hold failed")
	for _, tc := range []struct {
		name    string
		publish func(rename func() error) error
		// state and want are Restore's results.
		state CopyRecreationState
		want  error
	}{
		{
			name:    "publish never renames",
			publish: func(func() error) error { return nil },
			state:   CopyRecreationPrivate,
		},
		{
			name:    "publish fails before renaming",
			publish: func(func() error) error { return errSave },
			state:   CopyRecreationPrivate,
			want:    errSave,
		},
		{
			name: "publish fails after renaming",
			publish: func(rename func() error) error {
				if err := rename(); err != nil {
					return err
				}
				return errSave
			},
			state: CopyRecreationInstalled,
			want:  errSave,
		},
		{
			name: "rename runs once",
			publish: func(rename func() error) error {
				if err := rename(); err != nil {
					return err
				}
				return rename()
			},
			state: CopyRecreationInstalled,
			want:  errRenameUsed,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newRecreationFixture(t, false, nil)
			f.deleteCopy(t)
			r := claimRestoration(t, f)
			p := r.Record()
			state, err := r.Restore(ctx, tc.publish)
			assert.Equal(t, tc.state, state)
			if tc.want != nil {
				assert.ErrorIs(t, err, tc.want)
			} else {
				assert.NoError(t, err)
			}
			_, err = r.Restore(ctx, publishWithRename)
			assert.ErrorIs(t, err, errRestorationUsed)
			require.NoError(t, r.Close())
			require.NoError(t, r.Close(), "closing again does nothing")
			_, err = r.Restore(ctx, publishWithRename)
			assert.ErrorIs(t, err, errRestorationClosed)
			where, err := InspectCopyPreparation(ctx, f.repo, TestsRole, p)
			require.NoError(t, err)
			if tc.state == CopyRecreationInstalled {
				assert.Equal(t, CopyRecreationObservation{State: CopyRecreationInstalled}, where)
				return
			}
			stage := filepath.Join(f.common(t), p.Stage)
			assert.Equal(t, CopyRecreationObservation{State: CopyRecreationPrivate, PrivateFolder: stage}, where)
			assert.FileExists(t, filepath.Join(stage, "README.md"), "closing deletes nothing")
		})
	}
	t.Run("rename kept past publish", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		f := newRecreationFixture(t, false, nil)
		f.deleteCopy(t)
		r := claimRestoration(t, f)
		var kept func() error
		state, err := r.Restore(ctx, func(rename func() error) error {
			kept = rename
			return nil
		})
		require.NoError(t, err)
		assert.Equal(t, CopyRecreationPrivate, state)
		assert.ErrorIs(t, kept(), errRenameUsed)
		require.NoError(t, r.Close())
		assert.NoFileExists(t, f.wc.Dir())
	})
}

// TestRestoreCopyKeepsAFolderThatDoesNotMatch changes the private folder
// once Git wrote it, as a crash mid-file or someone else could, even where
// Git never wrote other staged files. Restore refuses with
// ErrCopyRecreationChanged, publishes nothing, and neither it nor Close
// writes into the folder again. A new restoration then restores the copy,
// and the kept folder stays where the saved record finds it.
func TestRestoreCopyKeepsAFolderThatDoesNotMatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// before runs before the claim, prepare once Git wrote the folder,
		// and undo before the new restoration.
		before, undo func(t *testing.T, f recreationFixture)
		prepare      func(t *testing.T, f recreationFixture, stage string)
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
			undo: func(t *testing.T, f recreationFixture) { runGit(t, f.repo, "config", "core.fileMode", "true") },
		},
		{
			// A filter that changes what Git writes without changing it back
			// for the comparison leaves a folder only the comparison refuses.
			name: "a file Git writes that its comparison does not match",
			before: func(t *testing.T, f recreationFixture) {
				writeFiles(t, f.common(t), map[string]string{"info/attributes": "service.go filter=upper\n"})
				runGit(t, f.repo, "config", "filter.upper.smudge", "tr a-z A-Z")
				runGit(t, f.repo, "config", "filter.upper.clean", "cat")
			},
			undo: func(t *testing.T, f recreationFixture) {
				require.NoError(t, os.Remove(filepath.Join(f.common(t), "info", "attributes")))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newRecreationFixture(t, false, nil)
			f.deleteCopy(t)
			if tc.before != nil {
				tc.before(t, f)
			}
			r := claimRestoration(t, f)
			p := r.Record()
			var before []string
			state, err := r.restore(ctx, publishWithRename, restoreHooks{afterFill: func(stage string) {
				if tc.prepare != nil {
					tc.prepare(t, f, stage)
				}
				before = folderContents(t, stage)
			}})
			assert.ErrorIs(t, err, ErrCopyRecreationChanged)
			assert.Equal(t, CopyRecreationPrivate, state)
			require.NoError(t, r.Close())
			stage := filepath.Join(f.common(t), p.Stage)
			assert.Equal(t, before, folderContents(t, stage), "the folder is kept as it was")
			assert.NoFileExists(t, f.wc.Dir())

			if tc.undo != nil {
				tc.undo(t, f)
			}
			retry := claimRestoration(t, f)
			state, err = retry.Restore(ctx, publishWithRename)
			require.NoError(t, err)
			require.NoError(t, retry.Close())
			assert.Equal(t, CopyRecreationInstalled, state)
			assert.Equal(t, f.staged, runGit(t, f.wc.Dir(), "ls-files", "-s"))
			where, err := InspectCopyPreparation(ctx, f.repo, TestsRole, p)
			require.NoError(t, err)
			assert.Equal(t, CopyRecreationObservation{State: CopyRecreationOccupied, PrivateFolder: stage}, where)
		})
	}
}

// TestCopyRestorationWritesReplaceNothing gives the writing steps a .git file
// and a staged file that something put in the private folder after Highbay
// found them absent: each stays as it was, and Git's checkout of the taken
// path fails.
func TestCopyRestorationWritesReplaceNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newRecreationFixture(t, false, nil)
	f.deleteCopy(t)
	r := claimRestoration(t, f)
	t.Cleanup(func() { assert.NoError(t, r.Close()) })
	stage := filepath.Join(f.common(t), r.Record().Stage)

	late := "gitdir: " + f.repo + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(stage, ".git"), []byte(late), 0o666))
	require.NoError(t, r.c.writeMissing(ctx, stage))
	pointer, err := os.ReadFile(filepath.Join(stage, ".git"))
	require.NoError(t, err)
	assert.Equal(t, late, string(pointer), "the late .git file stays as it was")

	writeFiles(t, stage, map[string]string{"service.go": "someone's service\n"})
	before := folderContents(t, stage)
	assert.Error(t, r.c.checkout(ctx, stage, strings.NewReader("service.go\x00")))
	assert.Equal(t, before, folderContents(t, stage), "the late file stays as it was")
}

// TestRestoreCopyAfterGitCleanup runs git gc, which deletes every object
// nothing reaches at once, between the claim and Restore. The registration's
// index keeps the staged files reachable and Git keeps a registration whose
// index changed recently, so the copy is restored with every staged file.
func TestRestoreCopyAfterGitCleanup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newRecreationFixture(t, false, nil)
	f.deleteCopy(t)
	r := claimRestoration(t, f)
	runGit(t, f.repo, "gc", "--quiet", "--prune=now")
	state, err := r.Restore(ctx, publishWithRename)
	require.NoError(t, err)
	require.NoError(t, r.Close())
	assert.Equal(t, CopyRecreationInstalled, state)
	assert.Equal(t, f.staged, runGit(t, f.wc.Dir(), "ls-files", "-s"))
	runGit(t, f.wc.Dir(), "diff", "--quiet")
}

// TestLocateRegistrationOnlyGuides checks where LocateRegistration finds a
// recorded registration: at the copy's path, naming another path, or
// nowhere once pruned or for numbers no registration has. It writes
// nothing.
func TestLocateRegistrationOnlyGuides(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newRecreationFixture(t, false, nil)
	f.deleteCopy(t)
	recorded := f.update.Registration
	project, err := folderIdentity(f.repo)
	require.NoError(t, err)
	locate := func(recorded WorkingCopyFolder) RegistrationLocation {
		t.Helper()
		before := folderState(t, f.repo)
		found, err := LocateRegistration(ctx, f.repo, TestsRole, recorded)
		require.NoError(t, err)
		assert.Equal(t, before, folderState(t, f.repo), "locating writes nothing")
		return found
	}

	assert.Equal(t, RegistrationAtPath, locate(recorded))
	assert.Equal(t, RegistrationAbsent, locate(project))
	gitdir := filepath.Join(f.wc.gitDir, "gitdir")
	original, err := os.ReadFile(gitdir)
	require.NoError(t, err)
	moved := filepath.Join(filepath.Dir(f.aside), "moved", ".git")
	require.NoError(t, os.WriteFile(gitdir, []byte(moved+"\n"), 0o644))
	assert.Equal(t, RegistrationElsewhere, locate(recorded))
	require.NoError(t, os.WriteFile(gitdir, original, 0o644))
	runGit(t, f.repo, "worktree", "prune")
	assert.Equal(t, RegistrationAbsent, locate(recorded))
}

// claimRestoration claims a restoration of the fixture's deleted copy from
// the source it holds now.
func claimRestoration(t *testing.T, f recreationFixture) *CopyRestoration {
	t.Helper()
	missing, err := InspectMissingCopy(t.Context(), f.repo, TestsRole)
	require.NoError(t, err)
	require.Equal(t, MissingCopyRecreatable, missing.State)
	r, err := ClaimCopyRestoration(t.Context(), f.repo, TestsRole, missing)
	require.NoError(t, err)
	return r
}

// stageFile stages a new file at path in the deleted copy's registration,
// with README.md's committed content.
func stageFile(t *testing.T, f recreationFixture, path string) {
	t.Helper()
	blob := runGit(t, f.repo, "rev-parse", f.update.From+":README.md")
	runGit(t, f.repo, "--git-dir="+f.wc.gitDir, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+path)
}

// replaceRegistration puts a copy of the deleted copy's registration, with
// the same files, in its place under the same name.
func replaceRegistration(t *testing.T, f recreationFixture) {
	t.Helper()
	saved := filepath.Join(t.TempDir(), "registration")
	require.NoError(t, os.Rename(f.wc.gitDir, saved))
	out, err := exec.Command("cp", "-Rp", saved, f.wc.gitDir).CombinedOutput()
	require.NoError(t, err, string(out))
}
