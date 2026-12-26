package testwriter

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/shquote"
)

// TestMakeCopyCreatesOneCopy opens the working copy of a project at
// its repository's top level and of one in a subfolder, twice each. The copy
// is created once, in a .highbay-prefixed folder of the project (the prefix
// check_project skips; check_copy_test covers that rule), on its own branch
// at the project's commit, the repository's own exclude file names it once,
// the project's status stays clean, and no hook runs.
func TestMakeCopyCreatesOneCopy(t *testing.T) {
	t.Parallel()
	branch := TestsRole.Branch(1)
	cases := []struct {
		name string
		// project is the project's folder inside the repository.
		project string
	}{
		{name: "project at the repository's top level", project: "."},
		{name: "project in a subfolder", project: "services/shop"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, markers := newProject(t, map[string]string{
				filepath.ToSlash(filepath.Join(tc.project, "README.md")): "shop\n",
			})
			project := filepath.Join(repo, tc.project)
			start := runGit(t, repo, "rev-parse", "HEAD")

			wc, err := MakeCopy(t.Context(), project, TestsRole, branch, "HEAD")
			require.NoError(t, err)
			assert.True(t, strings.HasPrefix(Folder, ".highbay"), "check_project skips .highbay-prefixed folders")
			assert.Equal(t, filepath.Join(project, Folder), wc.Dir())
			assert.Equal(t, filepath.Join(wc.Dir(), tc.project), wc.Project())
			assert.FileExists(t, filepath.Join(wc.Project(), "README.md"), "the copy holds the project's files")
			assert.Equal(t, "refs/heads/"+branch, runGit(t, wc.Dir(), "symbolic-ref", "HEAD"))
			assert.Equal(t, start, runGit(t, wc.Dir(), "rev-parse", "HEAD"), "the branch starts at the project's commit")
			assert.Empty(t, runGit(t, repo, "status", "--porcelain", "--untracked-files=all"), "the new copy is not in the project's status")

			inspected, ok, err := InspectCopy(t.Context(), project, TestsRole, branch)
			require.NoError(t, err)
			require.True(t, ok)
			assert.Equal(t, wc, inspected)

			again, err := MakeCopy(t.Context(), project, TestsRole, branch, "HEAD")
			require.NoError(t, err)
			assert.Equal(t, wc, again, "making again returns the same copy")
			listed := runGit(t, repo, "worktree", "list", "--porcelain")
			assert.Equal(t, 2, strings.Count(listed, "worktree "), "one linked copy beside the project:\n%s", listed)
			exclude, err := os.ReadFile(runGit(t, repo, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude"))
			require.NoError(t, err)
			assert.Equal(t, 1, strings.Count(string(exclude), "\n"+Folder+"/\n"), "one exclude entry:\n%s", exclude)
			assert.Empty(t, runGit(t, repo, "status", "--porcelain", "--untracked-files=all"), "the project's status stays clean")
			assert.Empty(t, runGit(t, repo, "ls-files", "--others", "--exclude-standard"), "git add --all would add nothing")
			assert.Empty(t, ranHooks(t, markers))
		})
	}
}

// TestMakeCopyAndInspectCopyRefuse checks each named refusal and that a refused
// project gets no copy and no exclude entry.
func TestMakeCopyAndInspectCopyRefuse(t *testing.T) {
	t.Parallel()
	branch := TestsRole.Branch(1)
	cases := []struct {
		name string
		// project returns the project folder to open and the steps the
		// error must name, with any path in them.
		project func(t *testing.T) (string, []string)
		wantErr error
		// notSteps are steps the error must not name, because they would not
		// work in that case or would touch more than the one registration.
		notSteps []string
		// inspectAlso checks InspectCopy on the same refusal before MakeCopy.
		inspectAlso bool
	}{
		{
			name: "a folder outside git",
			project: func(t *testing.T) (string, []string) {
				return t.TempDir(), []string{"run git init in the project folder"}
			},
			wantErr:     ErrNotRepository,
			inspectAlso: true,
		},
		{
			name: "a repository without a commit",
			project: func(t *testing.T) (string, []string) {
				dir := t.TempDir()
				runGit(t, dir, "init", "--quiet")
				return dir, []string{"commit the project's files"}
			},
			wantErr: ErrNoCommit,
		},
		{
			name: "a folder of the same name the user made",
			project: func(t *testing.T) (string, []string) {
				repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
				writeFiles(t, repo, map[string]string{Folder + "/notes.txt": "mine\n"})
				return repo, []string{"move it out of the project, then try again"}
			},
			wantErr:     ErrFolderInUse,
			inspectAlso: true,
		},
		{
			name: "a file of the same name",
			project: func(t *testing.T) (string, []string) {
				repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
				writeFiles(t, repo, map[string]string{Folder: "mine\n"})
				return repo, []string{"move it out of the project, then try again"}
			},
			wantErr:     ErrFolderInUse,
			inspectAlso: true,
		},
		{
			name: "the reserved branch checked out in the project folder",
			project: func(t *testing.T) (string, []string) {
				repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
				runGit(t, repo, "switch", "--quiet", "--create", branch)
				return repo, []string{"is held by another working copy at " + shquote.Quote(repo) + ".",
					"If that folder is your working copy of this project, save its work and switch it to another branch",
					`The Reference's section "Freeing a reserved branch held by an external working copy" has the steps.`}
			},
			wantErr:     ErrBranchInUse,
			notSteps:    []string{"git worktree", "remove it", "delete it"},
			inspectAlso: true,
		},
		{
			name: "the reserved branch held by a deleted working copy elsewhere",
			project: func(t *testing.T) (string, []string) {
				repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
				elsewhere := heldElsewhere(t, repo, branch, false)
				return repo, []string{"at " + shquote.Quote(elsewhere) + ".",
					"Nothing is at that path, and Git cannot tell whether the copy was moved or deleted.",
					"Its registration can still hold staged changes.",
					"If you moved the copy, reconnect it where it is now; if it was deleted, recover it",
					"The Reference's section"}
			},
			wantErr:     ErrBranchInUse,
			notSteps:    []string{"switch it", "git worktree", "remove it", "delete it", "unlock"},
			inspectAlso: true,
		},
		{
			name: "the reserved branch held by a locked, deleted working copy elsewhere",
			project: func(t *testing.T) (string, []string) {
				repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
				elsewhere := heldElsewhere(t, repo, branch, true)
				return repo, []string{"at " + shquote.Quote(elsewhere) + ".", "Nothing is at that path",
					"Its registration can still hold staged changes.",
					"Git has locked that copy's registration, so it may belong to someone else: check with whoever locked it",
					`The Reference's section "Freeing a reserved branch held by an external working copy" has the steps.`}
			},
			wantErr:     ErrBranchInUse,
			notSteps:    []string{"switch it", "reconnect", "recover it", "git worktree", "remove it", "unlock"},
			inspectAlso: true,
		},
		{
			name: "the reserved branch held by a folder elsewhere that is no longer a working copy",
			project: func(t *testing.T) (string, []string) {
				repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
				elsewhere := brokenElsewhere(t, repo, branch)
				return repo, []string{"at " + shquote.Quote(elsewhere) + ".",
					"The folder there has no .git entry, so Git cannot reach the copy in it.",
					"Its registration can still hold staged changes.",
					"If it is your working copy, keep its files, reconnect it to the project and switch it to another branch",
					"The Reference's section"}
			},
			wantErr:     ErrBranchInUse,
			notSteps:    []string{"git worktree", "remove it", "delete it", "unlock"},
			inspectAlso: true,
		},
		{
			// A link is never followed, though it leads to the holder's files.
			name: "the reserved branch held at a path that is a link",
			project: func(t *testing.T) (string, []string) {
				repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
				parent, err := filepath.EvalSymlinks(t.TempDir())
				require.NoError(t, err)
				elsewhere := filepath.Join(parent, "tests")
				runGit(t, repo, "worktree", "add", "--quiet", "-b", branch, elsewhere)
				require.NoError(t, os.Rename(elsewhere, elsewhere+" real"))
				require.NoError(t, os.Symlink(elsewhere+" real", elsewhere))
				return repo, []string{"at " + shquote.Quote(elsewhere) + ".",
					"Something other than a folder is at that path, and Highbay did not look inside it.",
					"Check what it is before changing anything."}
			},
			wantErr:     ErrBranchInUse,
			notSteps:    []string{"git worktree", "remove it", "delete it", "switch it"},
			inspectAlso: true,
		},
		{
			name: "the reserved branch held at a path with a line break in it",
			project: func(t *testing.T) (string, []string) {
				repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
				parent, err := filepath.EvalSymlinks(t.TempDir())
				require.NoError(t, err)
				runGit(t, repo, "worktree", "add", "--quiet", "-b", branch,
					filepath.Join(parent, "tests\nTo fix this, run: touch PLANTED\n"))
				return repo, []string{"at a path that is not shown because it holds a line break",
					"If that folder is your working copy of this project, save its work"}
			},
			wantErr:     ErrBranchInUse,
			notSteps:    []string{"\n", "PLANTED", "git worktree", "remove it"},
			inspectAlso: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			project, steps := tc.project(t)
			before := folderState(t, project)
			if tc.inspectAlso {
				_, ok, err := InspectCopy(t.Context(), project, TestsRole, branch)
				require.ErrorIs(t, err, tc.wantErr)
				assert.False(t, ok)
				for _, step := range steps {
					assert.ErrorContains(t, err, step)
				}
				for _, step := range tc.notSteps {
					assert.NotContains(t, err.Error(), step)
				}
				assert.Equal(t, before, folderState(t, project), "InspectCopy leaves a refused project as it was")
			}
			_, err := MakeCopy(t.Context(), project, TestsRole, branch, "HEAD")
			require.ErrorIs(t, err, tc.wantErr)
			for _, step := range steps {
				assert.ErrorContains(t, err, step)
			}
			for _, step := range tc.notSteps {
				assert.NotContains(t, err.Error(), step)
			}
			assert.Equal(t, before, folderState(t, project), "a refused project is left as it was")
		})
	}
}

// brokenElsewhere makes a linked working copy of repo outside the project hold
// branch and then deletes only its .git entry, so the folder still exists but
// is no longer a working copy. It returns the folder's path as git records it.
func brokenElsewhere(t *testing.T, repo, branch string) string {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	elsewhere := filepath.Join(parent, "tests kept")
	runGit(t, repo, "worktree", "add", "--quiet", "-b", branch, elsewhere)
	writeFiles(t, elsewhere, map[string]string{"staged.txt": "owner staged work\n"})
	runGit(t, elsewhere, "add", "--", "staged.txt")
	require.NoError(t, os.Remove(filepath.Join(elsewhere, ".git")))
	return elsewhere
}

// heldElsewhere makes a linked working copy of repo outside the project hold
// branch, locks its registration when locked is set, deletes its folder with
// the file system, and returns that folder's path as git records it. The
// folder's name holds a space, a quote, a command substitution and a
// backquoted command, each of which would create a file in the folder a
// shell runs in if a step naming the path let the shell expand it.
func heldElsewhere(t *testing.T, repo, branch string, locked bool) string {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	elsewhere := filepath.Join(parent, "tests $(touch INJECTED) it's `touch INJECTED2`")
	runGit(t, repo, "worktree", "add", "--quiet", "-b", branch, elsewhere)
	writeFiles(t, elsewhere, map[string]string{"staged.txt": "owner staged work\n"})
	runGit(t, elsewhere, "add", "--", "staged.txt")
	if locked {
		runGit(t, repo, "worktree", "lock", "--reason", "on a removable disk", elsewhere)
	}
	require.NoError(t, os.RemoveAll(elsewhere))
	return elsewhere
}

// TestMakeCopyKeepsTheRegistrationOfAMovedFolder verifies that setup and retry
// leave an absent registered copy alone. After a Git move records where the
// original went, setup makes an independent copy on the next branch.
func TestMakeCopyKeepsTheRegistrationOfAMovedFolder(t *testing.T) {
	t.Parallel()
	role := TestsRole
	branch, next := role.Branch(1), role.Branch(2)
	repo, markers := newProject(t, map[string]string{"README.md": "shop\n"})
	wc, err := MakeCopy(t.Context(), repo, role, branch, "HEAD")
	require.NoError(t, err)
	writeFiles(t, wc.Dir(), map[string]string{"tests.txt": "accepted\n"})
	runGit(t, wc.Dir(), "add", "tests.txt")
	runGit(t, wc.Dir(), "commit", "--quiet", "-m", "Accepted tests")
	tip := runGit(t, wc.Dir(), "rev-parse", "HEAD")
	reflog := runGit(t, wc.Dir(), "reflog", "--format=%H", "HEAD")
	require.NotEmpty(t, reflog)
	indexPath := filepath.Join(wc.gitDir, "index")
	index, err := os.ReadFile(indexPath)
	require.NoError(t, err)
	writeFiles(t, wc.Dir(), map[string]string{"README.md": "owner edit\n"})
	require.Empty(t, runGit(t, wc.Dir(), "diff", "--cached", "--name-only"))
	moved := filepath.Join(t.TempDir(), "original-copy")
	require.NoError(t, os.Rename(wc.Dir(), moved))
	listed := runGit(t, repo, "worktree", "list", "--porcelain")
	require.Contains(t, listed, "worktree "+wc.Dir()+"\nHEAD "+tip+"\nbranch refs/heads/"+branch+"\nprunable",
		"Git still registers the manually moved copy at the missing path")
	for _, step := range []struct {
		name   string
		branch string
	}{
		{name: "first setup on same branch", branch: branch},
		{name: "first setup on next branch", branch: next},
		{name: "retry on next branch", branch: next},
	} {
		_, err := MakeCopy(t.Context(), repo, role, step.branch, "HEAD")
		require.ErrorIs(t, err, ErrFolderInUse, step.name)
		assert.ErrorContains(t, err, "Highbay could not find the working copy at "+role.Folder+".", step.name)
		assert.ErrorContains(t, err, "Git still holds its registration and any staged changes.", step.name)
		assert.ErrorContains(t, err, "return it there before choosing Retry build setup.", step.name)
		assert.NotContains(t, err.Error(), "git worktree remove", step.name)
		assert.NotContains(t, err.Error(), "git worktree prune", step.name)
		require.NoDirExists(t, wc.Dir(), step.name)
	}
	require.Equal(t, tip, runGit(t, moved, "rev-parse", "HEAD"))
	require.Equal(t, reflog, runGit(t, moved, "reflog", "--format=%H", "HEAD"))
	after, err := os.ReadFile(indexPath)
	require.NoError(t, err)
	assert.Equal(t, index, after, "setup keeps the original index bytes")
	assert.Empty(t, runGit(t, repo, "branch", "--list", next), "setup has not created the next branch")

	// Once Git knows the new path, another branch can have its own copy.
	require.NoError(t, os.Rename(moved, wc.Dir()))
	runGit(t, repo, "worktree", "move", wc.Dir(), moved)
	_, err = MakeCopy(t.Context(), repo, role, branch, "HEAD")
	require.ErrorIs(t, err, ErrBranchInUse)
	fresh, err := MakeCopy(t.Context(), repo, role, next, "HEAD")
	require.NoError(t, err)
	assert.NotEqual(t, wc.gitDir, fresh.gitDir)
	runGit(t, moved, "add", "--", "README.md")
	assert.Equal(t, "owner edit", runGit(t, moved, "show", ":README.md"))
	assert.Equal(t, "shop", runGit(t, fresh.Dir(), "show", ":README.md"))
	assert.Equal(t, tip, runGit(t, moved, "rev-parse", "HEAD"))
	assert.Empty(t, runGit(t, repo, "status", "--porcelain", "--untracked-files=all"))
	assert.Empty(t, ranHooks(t, markers))
}

// TestMakeCopyKeepsStagedEntriesWhenTheFolderDisappears verifies that setup
// cannot discard the surviving index while preparing the next build.
func TestMakeCopyKeepsStagedEntriesWhenTheFolderDisappears(t *testing.T) {
	t.Parallel()
	role := TestsRole
	previous, next := role.Branch(1), role.Branch(2)
	repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
	copy, err := MakeCopy(t.Context(), repo, role, previous, "HEAD")
	require.NoError(t, err)
	writeFiles(t, copy.Dir(), map[string]string{"staged.txt": "staged version\n"})
	runGit(t, copy.Dir(), "add", "--", "staged.txt")
	indexPath := filepath.Join(copy.gitDir, "index")
	index, err := os.ReadFile(indexPath)
	require.NoError(t, err)
	writeFiles(t, copy.Dir(), map[string]string{"staged.txt": "working version\n"})
	original := filepath.Join(t.TempDir(), "original-copy")
	require.NoError(t, os.Rename(copy.Dir(), original))

	_, err = MakeCopy(t.Context(), repo, role, next, "HEAD")
	require.ErrorIs(t, err, ErrFolderInUse)
	require.NoDirExists(t, copy.Dir(), "setup leaves the original path free for the owner's copy")
	surviving, err := os.ReadFile(indexPath)
	require.NoError(t, err)
	assert.Equal(t, index, surviving, "the registration keeps the index and its staged version")
	assert.Empty(t, runGit(t, repo, "branch", "--list", next), "setup does not publish the next branch")

	require.NoError(t, os.Rename(original, copy.Dir()))
	opened, err := MakeCopy(t.Context(), repo, role, next, "HEAD")
	require.NoError(t, err)
	assert.Equal(t, copy, opened)
	assert.Equal(t, "staged version", runGit(t, opened.Dir(), "show", ":staged.txt"))
	assert.Equal(t, previous, runGit(t, opened.Dir(), "branch", "--show-current"))
}

// TestOpeningACopyChecksItsFolderLinksBack moves the copy's folder away with
// the file system, so Git's registration still names the copy's path, and puts
// an entry there. OpenCopy, InspectCopy and MakeCopy refuse a file, a link,
// and every folder whose .git file does not link back to that registration,
// with the step that puts the original copy back to keep the registration's
// staged changes, and leave the project and the moved copy as they were. The
// original moved back opens, also when Git moved it and when its registration
// links by relative paths, and so does a copy of it: the link shows a checkout
// of the registration is there, not which folder it is.
func TestOpeningACopyChecksItsFolderLinksBack(t *testing.T) {
	t.Parallel()
	branch := TestsRole.Branch(1)
	cases := []struct {
		name string
		// relative sets worktree.useRelativePaths before the copy is made.
		relative bool
		// occupy puts an entry at dir, the copy's path, while the copy is at
		// moved.
		occupy func(t *testing.T, repo, dir, moved string)
		// notFolder is set when the entry put there is a file or a link.
		notFolder bool
		// opens is set when the folder put there is a checkout of the copy's
		// registration.
		opens bool
	}{
		{
			name: "a file",
			occupy: func(t *testing.T, _, dir, _ string) {
				require.NoError(t, os.WriteFile(dir, []byte("mine\n"), 0o600))
			},
			notFolder: true,
		},
		{
			name: "a dangling link",
			occupy: func(t *testing.T, _, dir, moved string) {
				require.NoError(t, os.Symlink(filepath.Join(filepath.Dir(moved), "nowhere"), dir))
			},
			notFolder: true,
		},
		{
			name: "a link to the moved copy",
			occupy: func(t *testing.T, _, dir, moved string) {
				require.NoError(t, os.Symlink(moved, dir))
			},
			notFolder: true,
		},
		{
			name:   "an empty folder",
			occupy: func(t *testing.T, _, dir, _ string) { require.NoError(t, os.Mkdir(dir, 0o750)) },
		},
		{
			name: "the person's own files",
			occupy: func(t *testing.T, _, dir, _ string) {
				writeFiles(t, dir, map[string]string{"notes.txt": "mine\n"})
			},
		},
		{
			name: "a repository of its own",
			occupy: func(t *testing.T, _, dir, _ string) {
				require.NoError(t, os.Mkdir(dir, 0o750))
				runGit(t, dir, "init", "--quiet")
			},
		},
		{
			name: "another linked copy's checkout",
			occupy: func(t *testing.T, repo, dir, _ string) {
				other := filepath.Join(filepath.Dir(dir), "other")
				runGit(t, repo, "worktree", "add", "--quiet", "-b", "other", other)
				require.NoError(t, os.Rename(other, dir))
			},
		},
		{
			name: "a folder whose .git is a link to the copy's .git file",
			occupy: func(t *testing.T, _, dir, moved string) {
				require.NoError(t, os.Mkdir(dir, 0o750))
				require.NoError(t, os.Symlink(filepath.Join(moved, ".git"), filepath.Join(dir, ".git")))
			},
		},
		{
			name: "a .git file too large to be read, naming the registration",
			occupy: func(t *testing.T, _, dir, moved string) {
				link, err := os.ReadFile(filepath.Join(moved, ".git"))
				require.NoError(t, err)
				writeFiles(t, dir, map[string]string{".git": string(link) + strings.Repeat("\n", maxGitFileSize)})
			},
		},
		{
			name: "the copy moved back",
			occupy: func(t *testing.T, _, dir, moved string) {
				require.NoError(t, os.Rename(moved, dir))
			},
			opens: true,
		},
		{
			name:     "the copy moved back, linked by relative paths",
			relative: true,
			occupy: func(t *testing.T, _, dir, moved string) {
				require.NoError(t, os.Rename(moved, dir))
			},
			opens: true,
		},
		{
			name: "the copy moved back by git worktree move",
			occupy: func(t *testing.T, repo, dir, moved string) {
				runGit(t, repo, "worktree", "repair", moved)
				runGit(t, repo, "worktree", "move", moved, dir)
			},
			opens: true,
		},
		{
			name: "a copy of the copy, with its .git file",
			occupy: func(t *testing.T, _, dir, moved string) {
				out, err := exec.CommandContext(t.Context(), "cp", "-Rp", moved, dir).CombinedOutput()
				require.NoError(t, err, "%s", out)
			},
			opens: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
			if tc.relative {
				runGit(t, repo, "config", "worktree.useRelativePaths", "true")
			}
			wc, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
			require.NoError(t, err)
			parent, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			moved := filepath.Join(parent, "moved")
			require.NoError(t, os.Rename(wc.Dir(), moved))
			tc.occupy(t, repo, wc.Dir(), moved)

			if tc.opens {
				opened, ok, err := OpenCopy(t.Context(), repo, TestsRole)
				require.NoError(t, err)
				assert.True(t, ok)
				assert.Equal(t, wc, opened)
				inspected, ok, err := InspectCopy(t.Context(), repo, TestsRole, branch)
				require.NoError(t, err)
				assert.True(t, ok)
				assert.Equal(t, wc, inspected)
				made, err := MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
				require.NoError(t, err)
				assert.Equal(t, wc, made)
				return
			}
			before, movedBefore := folderState(t, repo), folderState(t, moved)
			detail := " does not link back to that registration"
			if tc.notFolder {
				detail = " is not a folder"
			}
			refused := func(err error) {
				t.Helper()
				require.ErrorIs(t, err, ErrFolderInUse)
				assert.EqualError(t, err, "the project's "+TestsRole.Folder+" entry is not the working copy the "+
					"project's repository registers there ("+shquote.Quote(wc.Dir())+detail+"), and Git still "+
					"keeps that copy's staged changes. To keep them, move this entry out of the project, put the "+
					"original working copy back at this path, then try again",
					"the step puts the original copy back and promises no other way to try again")
			}
			_, ok, err := OpenCopy(t.Context(), repo, TestsRole)
			refused(err)
			assert.False(t, ok)
			_, ok, err = InspectCopy(t.Context(), repo, TestsRole, branch)
			refused(err)
			assert.False(t, ok)
			_, err = MakeCopy(t.Context(), repo, TestsRole, branch, "HEAD")
			refused(err)
			assert.Equal(t, before, folderState(t, repo), "the project and what is at the copy's path are as they were")
			assert.Equal(t, movedBefore, folderState(t, moved), "the moved copy is as it was")
		})
	}
}

// TestOpenCopyAndMakeCopyForBothRoles verifies that OpenCopy returns false, nil
// without effects when a role's folder is absent, MakeCopy creates both
// BuilderRole (.highbay-build on highbay/build-1) and TestsRole (.highbay-tests on
// highbay/tests-1) at the given base commit and excludes both folders once in
// info/exclude, OpenCopy opens each copy even after it switches to another
// branch or a detached commit, and an untracked go.work in the project folder
// is left untouched.
func TestOpenCopyAndMakeCopyForBothRoles(t *testing.T) {
	t.Parallel()
	for _, projectRel := range []string{".", "services/shop"} {
		t.Run(projectRel, func(t *testing.T) {
			t.Parallel()
			repo, markers := newProject(t, map[string]string{
				filepath.ToSlash(filepath.Join(projectRel, "README.md")): "shop\n",
			})
			project := filepath.Join(repo, projectRel)
			base := runGit(t, repo, "rev-parse", "HEAD")
			writeFiles(t, project, map[string]string{"go.work": "go 1.26\n\nuse .\n"})
			before := folderState(t, repo)

			for _, role := range []Role{BuilderRole, TestsRole} {
				_, ok, err := OpenCopy(t.Context(), project, role)
				require.NoError(t, err)
				assert.False(t, ok, "absent %s returns false without error", role.Folder)
			}
			assert.Equal(t, before, folderState(t, repo), "OpenCopy on a missing copy changes nothing")

			// Advance main past base so MakeCopy proves it starts at base, not HEAD.
			writeFiles(t, project, map[string]string{"later.txt": "later\n"})
			runGit(t, repo, "add", filepath.ToSlash(filepath.Join(projectRel, "later.txt")))
			runGit(t, repo, "commit", "--quiet", "-m", "later on main")

			for _, role := range []Role{BuilderRole, TestsRole} {
				branch := role.Branch(1)
				wc, err := MakeCopy(t.Context(), project, role, branch, base)
				require.NoError(t, err)
				assert.Equal(t, filepath.Join(project, role.Folder), wc.Dir())
				assert.Equal(t, filepath.Join(wc.Dir(), projectRel), wc.Project())
				assert.Equal(t, "refs/heads/"+branch, runGit(t, wc.Dir(), "symbolic-ref", "HEAD"))
				assert.Equal(t, base, runGit(t, wc.Dir(), "rev-parse", "HEAD"), "the branch starts at base")
				assert.NoFileExists(t, filepath.Join(wc.Project(), "later.txt"))

				// Switch to a side branch and detach HEAD; OpenCopy and MakeCopy
				// still open the registered copy without moving it.
				runGit(t, wc.Dir(), "switch", "--quiet", "-c", "agent-side-"+role.Folder[1:])
				opened, ok, err := OpenCopy(t.Context(), project, role)
				require.NoError(t, err)
				require.True(t, ok)
				assert.Equal(t, wc, opened)
				assert.Equal(t, "refs/heads/agent-side-"+role.Folder[1:], runGit(t, wc.Dir(), "symbolic-ref", "HEAD"))

				runGit(t, wc.Dir(), "switch", "--quiet", "--detach", base)
				opened, ok, err = OpenCopy(t.Context(), project, role)
				require.NoError(t, err)
				require.True(t, ok)
				assert.Equal(t, wc, opened)

				madeAgain, err := MakeCopy(t.Context(), project, role, role.Branch(2), base)
				require.NoError(t, err)
				assert.Equal(t, wc, madeAgain, "MakeCopy returns an existing copy without switching it")
			}

			exclude, err := os.ReadFile(runGit(t, repo, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude"))
			require.NoError(t, err)
			assert.Equal(t, 1, strings.Count(string(exclude), "\n"+BuilderRole.Folder+"/\n"), "exclude:\n%s", exclude)
			assert.Equal(t, 1, strings.Count(string(exclude), "\n"+TestsRole.Folder+"/\n"), "exclude:\n%s", exclude)

			goWork, err := os.ReadFile(filepath.Join(project, "go.work"))
			require.NoError(t, err)
			assert.Equal(t, "go 1.26\n\nuse .\n", string(goWork), "untracked go.work in the project folder is untouched")
			assert.Equal(t, "?? "+filepath.ToSlash(filepath.Join(projectRel, "go.work")),
				runGit(t, repo, "status", "--porcelain", "--untracked-files=all"))
			assert.Empty(t, ranHooks(t, markers))
		})
	}
}

// TestBuilderRoleFolderAndBranchRefusals verifies ErrFolderInUse and
// ErrBranchInUse for BuilderRole (.highbay-build and highbay/build-<n>).
func TestBuilderRoleFolderAndBranchRefusals(t *testing.T) {
	t.Parallel()
	t.Run("copy_folder_in_use for .highbay-build", func(t *testing.T) {
		t.Parallel()
		repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
		writeFiles(t, repo, map[string]string{BuilderRole.Folder + "/notes.txt": "mine\n"})
		before := folderState(t, repo)
		wantMsg := "the project's .highbay-build entry is not Highbay's working copy (" +
			shquote.Quote(filepath.Join(repo, BuilderRole.Folder)) +
			" is not a linked working copy of the project's repository): move it out of the project, then try again"

		_, ok, err := OpenCopy(t.Context(), repo, BuilderRole)
		require.ErrorIs(t, err, ErrFolderInUse)
		assert.False(t, ok)
		assert.ErrorContains(t, err, wantMsg)

		_, ok, err = InspectCopy(t.Context(), repo, BuilderRole, BuilderRole.Branch(1))
		require.ErrorIs(t, err, ErrFolderInUse)
		assert.False(t, ok)
		assert.ErrorContains(t, err, wantMsg)

		_, err = MakeCopy(t.Context(), repo, BuilderRole, BuilderRole.Branch(1), "HEAD")
		require.ErrorIs(t, err, ErrFolderInUse)
		assert.ErrorContains(t, err, wantMsg)
		assert.Equal(t, before, folderState(t, repo))
	})

	t.Run("branch-in-use for highbay/build-1", func(t *testing.T) {
		t.Parallel()
		repo, _ := newProject(t, map[string]string{"README.md": "shop\n"})
		branch := BuilderRole.Branch(1)
		runGit(t, repo, "switch", "--quiet", "--create", branch)
		before := folderState(t, repo)

		_, ok, err := InspectCopy(t.Context(), repo, BuilderRole, branch)
		require.ErrorIs(t, err, ErrBranchInUse)
		assert.False(t, ok)
		assert.ErrorContains(t, err, "branch highbay/build-1, which Highbay reserves for the builder's working copy, is held by another working copy")
		assert.ErrorContains(t, err, "at "+shquote.Quote(repo)+". If that folder is your working copy of this project")
		assert.Equal(t, before, folderState(t, repo))

		_, err = MakeCopy(t.Context(), repo, BuilderRole, branch, "HEAD")
		require.ErrorIs(t, err, ErrBranchInUse)
		assert.ErrorContains(t, err, "branch highbay/build-1, which Highbay reserves for the builder's working copy, is held by another working copy")
		assert.ErrorContains(t, err, "at "+shquote.Quote(repo)+". If that folder is your working copy of this project")
		assert.Equal(t, before, folderState(t, repo))
	})
}

// folderState returns every path under dir with its content, "dir" for a
// folder, or "link to" its target for a symbolic link, which is not followed,
// including git's own files, so a test can tell that nothing changed.
func folderState(t *testing.T, dir string) map[string]string {
	t.Helper()
	state := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			state[rel] = "dir"
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			state[rel] = "link to " + target
			return err
		}
		b, err := os.ReadFile(path)
		state[rel] = string(b)
		return err
	}))
	return state
}
