// This file tests restoring a deleted working copy from what its
// registration has staged today: what the registration must still show, the
// source an owner reviews and lists, and the restored copy's files, with
// absolute or relative paths, on its branch, another branch or a detached
// tip, and with an index larger than one git listing. What happens when
// something changes during a restoration is in
// copy_restoration_race_test.go.
package testwriter

import (
	"crypto/sha256"
	"encoding/hex"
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
	// review is InspectCopyAdvance's result for the held update.
	review CopyAdvanceObservation
	// aside is where deleteCopy moved the original folder.
	aside string
}

// TestRestoreCopyRestoresStagedFiles deletes a copy that holds staged-only
// work and restores it from today's source: the observation names the
// registration and its source, the claim's record names a new private
// folder in the common Git folder, and Restore publishes it once. The staged
// entries, contents, modes and links come back with the .git text Git
// wrote, with absolute or relative paths; the registration's index and the
// repository's objects stay byte for byte as they were; the owner reviews
// the same staged changes in the restored copy as before the restoration;
// and the held update's review sees the same state it saw before the
// deletion.
func TestRestoreCopyRestoresStagedFiles(t *testing.T) {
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

			missing, err := InspectMissingCopy(ctx, f.repo, TestsRole)
			require.NoError(t, err)
			assert.Equal(t, MissingCopyObservation{
				State: MissingCopyRecreatable, Registration: f.update.Registration,
				RegistrationID: f.update.RegistrationID, Source: f.source(t),
			}, missing)
			var reviewed []StagedCopyChange
			require.NoError(t, VisitCopyStagedChanges(ctx, f.repo, TestsRole, missing.Source,
				func(change StagedCopyChange) bool {
					reviewed = append(reviewed, change)
					return true
				}))
			r, err := ClaimCopyRestoration(ctx, f.repo, TestsRole, missing)
			require.NoError(t, err)
			p := r.Record()
			assert.True(t, strings.HasPrefix(p.Stage, preparationPrefix))
			private, err := os.Lstat(filepath.Join(f.common(t), p.Stage))
			require.NoError(t, err)
			assert.Equal(t, fs.FileMode(0o700), private.Mode().Perm(), "only the owner can read or write the folder")
			assert.Equal(t, CopyPreparation{
				Source: missing.Source, Registration: missing.Registration,
				RegistrationID: missing.RegistrationID, Stage: p.Stage, Folder: p.Folder,
			}, p)
			where, err := InspectCopyPreparation(ctx, f.repo, TestsRole, p)
			require.NoError(t, err)
			assert.Equal(t, CopyRecreationObservation{
				State: CopyRecreationPrivate, PrivateFolder: filepath.Join(f.common(t), p.Stage),
			}, where)

			state, err := r.Restore(ctx, publishWithRename)
			require.NoError(t, err)
			assert.Equal(t, CopyRecreationInstalled, state)
			_, err = r.Restore(ctx, publishWithRename)
			assert.ErrorIs(t, err, errRestorationUsed)
			require.NoError(t, r.Close())
			where, err = InspectCopyPreparation(ctx, f.repo, TestsRole, p)
			require.NoError(t, err)
			assert.Equal(t, CopyRecreationObservation{State: CopyRecreationInstalled}, where)
			afterIndex, afterObjects := f.gitState(t)
			assert.Equal(t, index, afterIndex, "the registration's index is only read")
			assert.Equal(t, objects, afterObjects, "no object is written")
			left, err := filepath.Glob(filepath.Join(f.common(t), preparationPrefix+"*"))
			require.NoError(t, err)
			assert.Empty(t, left)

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
			assert.Equal(t, fs.FileMode(0o700), folder.Mode().Perm(), "the restored copy keeps the folder's mode")

			current, err := InspectCurrentCopy(ctx, f.repo, TestsRole)
			require.NoError(t, err)
			assert.Equal(t, CurrentCopyObservation{
				State: CurrentCopyChanged, Branch: f.update.Branch, Tip: f.update.From,
				Reason: CopyChangeFiles, ExamplePath: "README.md",
			}, current, "the staged edits show as changes")
			staged, err := InspectCurrentCopyStaged(ctx, f.repo, TestsRole)
			require.NoError(t, err)
			assert.Equal(t, StagedCopyObservation{
				State: StagedCopyReadable, Registration: p.Registration, RegistrationID: p.RegistrationID, Source: p.Source,
			}, staged, "the restored copy's staged changes are the ones restored")
			var restored []StagedCopyChange
			require.NoError(t, VisitCurrentCopyStagedChanges(ctx, f.repo, TestsRole, staged,
				func(change StagedCopyChange) bool {
					restored = append(restored, change)
					return true
				}))
			assert.Equal(t, reviewed, restored, "the owner reviews the same staged changes after the restoration")
			assert.Len(t, restored, 4)
			f.update.Folder = p.Folder
			wc, found, err := OpenCopy(ctx, f.repo, TestsRole)
			require.NoError(t, err)
			require.True(t, found)
			review, err := wc.InspectCopyAdvance(ctx, f.update)
			require.NoError(t, err)
			assert.Equal(t, f.review, review, "the update's review sees what it saw before the deletion")
		})
	}
}

// TestInspectMissingCopyRefusesWhatItCannotVerify changes one fact a
// restoration relies on, before or after the deletion, and checks the state
// that refuses it: in the observation, which then has no source, and in
// ClaimCopyRestoration and VisitCopyStagedChanges, which make no folder. A
// common Git folder on another file system is not covered: a test cannot
// put one there.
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
			name: "copy moved and its registration repaired",
			after: func(t *testing.T, f *recreationFixture) {
				moved := filepath.Join(filepath.Dir(f.aside), "moved", ".git")
				require.NoError(t, os.WriteFile(filepath.Join(f.wc.gitDir, "gitdir"), []byte(moved+"\n"), 0o644))
			},
			want: MissingCopyRegistrationGone,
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
			name: "HEAD names no commit",
			after: func(t *testing.T, f *recreationFixture) {
				require.NoError(t, os.WriteFile(filepath.Join(f.wc.gitDir, "HEAD"), []byte("ref: refs/heads/unborn\n"), 0o644))
			},
			want: MissingCopyStagedStateUnavailable,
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
				runGitStdin(t, f.wc.Dir(), entries.String(), "update-index", "--index-info")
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
			ctx := t.Context()
			f := newRecreationFixture(t, false, nil)
			if tc.before != nil {
				tc.before(t, &f)
			}
			f.deleteCopy(t)
			reviewed, err := InspectMissingCopy(ctx, f.repo, TestsRole)
			require.NoError(t, err)
			if tc.after != nil {
				tc.after(t, &f)
			}
			observed, err := InspectMissingCopy(ctx, f.repo, TestsRole)
			require.NoError(t, err)
			assert.Equal(t, tc.want, observed.State)
			assert.Zero(t, observed.Source, "only a copy that can be restored has a source")

			var refusal *MissingCopyError
			_, err = ClaimCopyRestoration(ctx, f.repo, TestsRole, reviewed)
			require.ErrorAs(t, err, &refusal)
			assert.Equal(t, tc.want, refusal.State)
			err = VisitCopyStagedChanges(ctx, f.repo, TestsRole, reviewed.Source,
				func(StagedCopyChange) bool { return true })
			require.ErrorAs(t, err, &refusal)
			assert.Equal(t, tc.want, refusal.State)
			left, err := filepath.Glob(filepath.Join(f.common(t), preparationPrefix+"*"))
			require.NoError(t, err)
			assert.Empty(t, left, "a refused claim makes no folder")
		})
	}
}

// TestRestoreCopyFromTodaysSource restores a deleted copy left on its
// branch, on another branch or on a detached tip, with staged edits or with
// none, and one whose registration Git made again at the path. The
// observation reports the registration's HEAD and index as they are, a
// restoration copies exactly the staged files and nothing else, and the
// restored copy then reads as clean only on a local branch without staged
// edits.
func TestRestoreCopyFromTodaysSource(t *testing.T) {
	t.Parallel()
	branch := TestsRole.Branch(1)
	for _, tc := range []struct {
		name string
		// before changes the live copy; after changes what the deletion left.
		before, after func(t *testing.T, f *recreationFixture)
		// branch is the branch the source names, and edits whether it has
		// staged edits.
		branch string
		edits  bool
		// current is InspectCurrentCopy's state and reason once restored.
		current CurrentCopyState
		reason  CopyChange
		// id says whether the registration keeps the fixture's ID.
		id bool
	}{
		{
			name:   "staged edits on its branch",
			branch: branch, edits: true, current: CurrentCopyChanged, reason: CopyChangeFiles, id: true,
		},
		{
			name:   "no staged edits on its branch",
			before: func(t *testing.T, f *recreationFixture) { runGit(t, f.wc.Dir(), "reset", "--quiet", "--hard") },
			branch: branch, current: CurrentCopyClean, id: true,
		},
		{
			name:   "staged edits on another branch",
			before: func(t *testing.T, f *recreationFixture) { runGit(t, f.wc.Dir(), "switch", "--quiet", "-c", "other") },
			branch: "other", edits: true, current: CurrentCopyChanged, reason: CopyChangeFiles, id: true,
		},
		{
			name: "no staged edits on another branch",
			before: func(t *testing.T, f *recreationFixture) {
				runGit(t, f.wc.Dir(), "reset", "--quiet", "--hard")
				runGit(t, f.wc.Dir(), "switch", "--quiet", "-c", "other")
			},
			branch: "other", current: CurrentCopyClean, id: true,
		},
		{
			name:   "staged edits on a detached tip",
			before: func(t *testing.T, f *recreationFixture) { runGit(t, f.wc.Dir(), "switch", "--quiet", "--detach") },
			edits:  true, current: CurrentCopyChanged, reason: CopyChangeDetached, id: true,
		},
		{
			name: "no staged edits on a detached tip",
			before: func(t *testing.T, f *recreationFixture) {
				runGit(t, f.wc.Dir(), "reset", "--quiet", "--hard")
				runGit(t, f.wc.Dir(), "switch", "--quiet", "--detach")
			},
			current: CurrentCopyChanged, reason: CopyChangeDetached, id: true,
		},
		{
			name: "a registration Git made again at the path",
			after: func(t *testing.T, f *recreationFixture) {
				runGit(t, f.repo, "worktree", "prune")
				runGit(t, f.repo, "worktree", "add", "--quiet", "-b", "fresh", f.wc.Dir(), f.update.From)
				require.NoError(t, os.Rename(f.wc.Dir(), filepath.Join(t.TempDir(), "fresh")))
			},
			branch: "fresh", current: CurrentCopyClean,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newRecreationFixture(t, false, nil)
			if tc.before != nil {
				tc.before(t, &f)
			}
			f.deleteCopy(t)
			if tc.after != nil {
				tc.after(t, &f)
			}
			staged := runGit(t, f.repo, "--git-dir="+f.wc.gitDir, "ls-files", "-s")

			missing, err := InspectMissingCopy(ctx, f.repo, TestsRole)
			require.NoError(t, err)
			require.Equal(t, MissingCopyRecreatable, missing.State)
			assert.Equal(t, CopySource{
				Branch: tc.branch, Head: f.update.From, Index: f.source(t).Index, StagedEdits: tc.edits,
			}, missing.Source)
			if tc.id {
				assert.Equal(t, f.update.RegistrationID, missing.RegistrationID)
			} else {
				assert.Empty(t, missing.RegistrationID, "Git's new registration has no ID")
			}
			r, err := ClaimCopyRestoration(ctx, f.repo, TestsRole, missing)
			require.NoError(t, err)
			state, err := r.Restore(ctx, publishWithRename)
			require.NoError(t, err)
			require.NoError(t, r.Close())
			assert.Equal(t, CopyRecreationInstalled, state)

			dir := f.wc.Dir()
			assert.Equal(t, staged, runGit(t, dir, "ls-files", "-s"))
			runGit(t, dir, "diff", "--quiet") // every staged file is there with its staged content
			assert.Empty(t, runGit(t, dir, "ls-files", "--others"), "nothing else is there")
			current, err := InspectCurrentCopy(ctx, f.repo, TestsRole)
			require.NoError(t, err)
			assert.Equal(t, tc.current, current.State)
			assert.Equal(t, tc.reason, current.Reason)
			assert.Equal(t, tc.branch, current.Branch)
			assert.Equal(t, f.update.From, current.Tip)
		})
	}
}

// TestVisitCopyStagedChangesListsTheReviewedSource lists what a deleted copy
// staged against its HEAD: an edit, an added executable and link, a
// deletion and the update's installed file, in Git's path order with each
// side's mode and object ID. Stopping early lists a prefix, the listing
// writes nothing, and a source that is not today's, before or during the
// listing, refuses with ErrCopySourceChanged.
func TestVisitCopyStagedChangesListsTheReviewedSource(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newRecreationFixture(t, false, map[string]string{"retired.txt": "old\n"})
	runGit(t, f.wc.Dir(), "rm", "--quiet", "retired.txt")
	f.deleteCopy(t)
	committed := func(path string) string { return runGit(t, f.repo, "rev-parse", f.update.From+":"+path) }
	staged := func(path string) string { return runGit(t, f.repo, "--git-dir="+f.wc.gitDir, "rev-parse", ":"+path) }
	want := []StagedCopyChange{
		{
			Path: "README.md", BeforeMode: "100644", BeforeOID: committed("README.md"),
			AfterMode: "100644", AfterOID: staged("README.md"),
		},
		{Path: "link", AfterMode: "120000", AfterOID: staged("link")},
		{Path: "retired.txt", BeforeMode: "100644", BeforeOID: committed("retired.txt")},
		{Path: "run.sh", AfterMode: "100755", AfterOID: staged("run.sh")},
		{
			Path: "service.go", BeforeMode: "100644", BeforeOID: committed("service.go"),
			AfterMode: "100644", AfterOID: staged("service.go"),
		},
	}
	source := f.source(t)
	index, objects := f.gitState(t)
	list := func(source CopySource, limit int) ([]StagedCopyChange, error) {
		var listed []StagedCopyChange
		err := VisitCopyStagedChanges(ctx, f.repo, TestsRole, source, func(change StagedCopyChange) bool {
			listed = append(listed, change)
			return len(listed) < limit
		})
		return listed, err
	}

	listed, err := list(source, len(want)+1)
	require.NoError(t, err)
	assert.Equal(t, want, listed)
	listed, err = list(source, 2)
	require.NoError(t, err)
	assert.Equal(t, want[:2], listed)
	afterIndex, afterObjects := f.gitState(t)
	assert.Equal(t, index, afterIndex, "listing writes nothing")
	assert.Equal(t, objects, afterObjects)

	stale := source
	stale.Index = strings.Repeat("0", len(source.Index))
	listed, err = list(stale, len(want))
	assert.ErrorIs(t, err, ErrCopySourceChanged)
	assert.Empty(t, listed, "nothing is listed for a source that is not today's")
	err = VisitCopyStagedChanges(ctx, f.repo, TestsRole, source, func(StagedCopyChange) bool {
		blob := committed("README.md")
		runGit(t, f.repo, "--git-dir="+f.wc.gitDir, "update-index", "--add", "--cacheinfo", "100644,"+blob+",late.txt")
		return true
	})
	assert.ErrorIs(t, err, ErrCopySourceChanged, "the index changed during the listing")
}

// TestPrivateFolderErrorNamesNoPath checks that a failed file operation or
// git command on a private folder keeps why it failed without the folder's
// path, which only CopyRecreationObservation carries. A git listing read as
// it prints fails with the same error as git's.
func TestPrivateFolderErrorNamesNoPath(t *testing.T) {
	t.Parallel()
	folder := filepath.Join(t.TempDir(), preparationPrefix+"gone")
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
// entries staged instead, written into the index alone, a restoration
// refuses a skip-worktree entry early or last and a last entry only marked
// to be added, lists every staged change, and restores the copy.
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
	t.Run("restoration", func(t *testing.T) {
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
		inspect := func() MissingCopyObservation {
			t.Helper()
			observed, err := InspectMissingCopy(ctx, f.repo, TestsRole)
			require.NoError(t, err)
			return observed
		}
		// The moved copy still names the registration, so Git run there
		// changes the registration's index. A refusal at an early entry
		// stops git before it prints the rest.
		runGit(t, f.aside, "update-index", "--skip-worktree", "README.md")
		assert.Equal(t, MissingCopyStagedStateUnavailable, inspect().State, "an early skip-worktree entry")
		runGit(t, f.aside, "update-index", "--no-skip-worktree", "README.md")
		runGit(t, f.aside, "update-index", "--skip-worktree", "service.go")
		assert.Equal(t, MissingCopyStagedStateUnavailable, inspect().State, "a late skip-worktree entry")
		runGit(t, f.aside, "update-index", "--no-skip-worktree", "service.go")
		writeFiles(t, f.aside, map[string]string{"zz-marked.txt": "marked\n"})
		runGit(t, f.aside, "add", "-N", "zz-marked.txt")
		assert.Equal(t, MissingCopyStagedStateUnavailable, inspect().State, "a late entry only marked to be added")
		runGit(t, f.aside, "rm", "--quiet", "--cached", "zz-marked.txt")
		missing := inspect()
		require.Equal(t, MissingCopyRecreatable, missing.State)

		// Every staged change is listed, though git prints more than it keeps.
		var listed int
		require.NoError(t, VisitCopyStagedChanges(ctx, f.repo, TestsRole, missing.Source, func(StagedCopyChange) bool {
			listed++
			return true
		}))
		assert.Equal(t, len(large)+4, listed, "the large folder beside the fixture's own four changes")
		r, err := ClaimCopyRestoration(ctx, f.repo, TestsRole, missing)
		require.NoError(t, err)
		state, err := r.Restore(ctx, publishWithRename)
		require.NoError(t, err)
		require.NoError(t, r.Close())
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
	return recreationFixture{
		repo:    repo,
		wc:      wc,
		update:  update,
		pointer: string(pointer),
		staged:  runGit(t, dir, "ls-files", "-s"),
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

// publishWithRename is the publish of a caller that saves nothing around the
// rename.
func publishWithRename(rename func() error) error {
	return rename()
}

// deleteCopy moves the copy's folder out of the project, where nothing in
// Git can find it; the original copy stays aside for a test that returns it.
func (f *recreationFixture) deleteCopy(t *testing.T) {
	t.Helper()
	f.aside = filepath.Join(t.TempDir(), "aside")
	require.NoError(t, os.Rename(f.wc.Dir(), f.aside))
}

// source returns the CopySource the fixture's registration holds now: the
// fixture's branch at the update's From commit, its index's checksum, and
// staged edits.
func (f recreationFixture) source(t *testing.T) CopySource {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.wc.gitDir, "index"))
	require.NoError(t, err)
	return CopySource{
		Branch: f.update.Branch, Head: f.update.From, Index: hex.EncodeToString(raw[len(raw)-20:]), StagedEdits: true,
	}
}

// common returns the repository's common Git folder, where private folders
// are made.
func (f recreationFixture) common(t *testing.T) string {
	t.Helper()
	return runGit(t, f.repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
}

// gitState returns the SHA-256 digest of the deleted copy's index and the
// names of the repository's object files.
func (f recreationFixture) gitState(t *testing.T) (string, []string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.wc.gitDir, "index"))
	require.NoError(t, err)
	index := fmt.Sprintf("%x", sha256.Sum256(raw))
	objects := filepath.Join(f.common(t), "objects")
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

// changeIndex rewrites the deleted copy's index file through change.
func changeIndex(t *testing.T, f recreationFixture, change func([]byte)) {
	t.Helper()
	path := filepath.Join(f.wc.gitDir, "index")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	change(raw)
	require.NoError(t, os.WriteFile(path, raw, 0o644))
}
