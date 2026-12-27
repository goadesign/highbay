// Package testwriter prepares, checks and records the work of the test
// writer, and opens, makes, inspects and joins the linked git working copies
// of both the builder (.highbay-build) and the test writer (.highbay-tests).
// Highbay, not the agent, decides whether that work counts. MakeCopy creates a
// role's copy on its build branch, OpenCopy opens an existing copy on
// whatever branch or commit it holds, WorkingCopy.Facts reads its branch,
// operation and uncommitted paths, WorkingCopy.Join moves it onto a new
// build's branch after saving any uncommitted work left on an earlier build
// branch, Checker.Prepare writes the required tests into the test writer's
// copy from a Story when an assignment is read, Checker.Check judges the copy
// at each report and writes the tests it generated into it again, and Record
// commits an accepted result on the copy's branch, which the user merges.
//
// Nothing here trusts the copy's author. Its files are compiled and run only
// through verify/candidate, from a private snapshot and with an explicit
// environment, as ordinary processes of the user: they can read and write the
// user's files and use the network. No file inside the working copy can make
// git run a program: git is always pointed at the copy's repository through
// the folder the project's repository keeps for it, never through the copy's
// own .git, and it runs with hooks and the file system monitor disabled. A
// program the project's or the user's own git configuration names, such as a
// filter driver, still runs, as it would for the user. Files are read and
// written in the copy only through real folders, never through a symbolic
// link.
package testwriter

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/shquote"
	"github.com/goadesign/highbay/internal/verify"
)

type (
	// listedCopy is one entry of the project repository's list of working
	// copies (git worktree list), the project's own folder included.
	listedCopy struct {
		// path is the working copy's folder as git recorded it.
		path string
		// branch is the full name of the branch checked out there, such as
		// refs/heads/main, or empty when none is.
		branch string
		// locked is set when the registration is locked (git worktree lock),
		// so git worktree remove refuses it until it is unlocked.
		locked bool
	}

	// branchHolder is the working copy at another path that has a role's
	// branch checked out, as git worktree list reports it, with what is at
	// its path. It is comparable, so two readings of the same repository
	// are equal.
	branchHolder struct {
		// branch is the branch's short name, such as highbay/tests-1.
		branch string
		// path is the holder's folder as Git recorded it.
		path string
		// entry is what is at path, read without following a link.
		entry holderEntry
		// locked is set when Git reports the holder's registration locked
		// (git worktree lock).
		locked bool
	}

	// holderEntry says what is at a branch holder's path. Only the entries'
	// presence and type are read: none proves that Git links the folder to
	// the project.
	holderEntry int

	// roleError wraps a sentinel error with a role-specific message so
	// errors.Is matches the sentinel while Error names the role's folder or
	// branch.
	roleError struct {
		sentinel error
		msg      string
	}

	// WorkingCopy is a worker's linked git working copy of one project.
	// Only OpenCopy, InspectCopy and MakeCopy create one, so its folders are
	// always a working copy Highbay created or verified.
	WorkingCopy struct {
		// dir is the absolute, symlink-free root of the linked working copy: a
		// checkout of the whole repository at <project>/<role.Folder>.
		dir string
		// project is the project's folder inside dir: dir itself for a project
		// at the repository's top level, dir/services/shop for one at
		// services/shop.
		project string
		// gitDir is the administrative folder the project's repository keeps
		// for this linked working copy (<common git folder>/worktrees/<name>),
		// found from the project's side. Every git command on the copy names
		// it, so Git never follows the copy's own .git, which its author can
		// rewrite; linkedCopy reads that file only to check that it names
		// this folder.
		gitDir string
		// pin is set on the copy CopyPin.Copy returns, and nil otherwise.
		// When set, every Git command on dir and Prepare's opening of the
		// module first pass its Check, so a write never lands in a folder
		// other than the one the pin's operation opened.
		pin *CopyPin
	}
)

const (
	// Folder is the test writer's working copy folder name inside the project.
	// Its ".highbay" prefix makes the project's own checks (check_project) skip
	// it, and the local exclude entry keeps it out of the project's git status.
	Folder = ".highbay-tests"
	// maxGitFileSize bounds the .git file linksTo reads. Git writes one
	// "gitdir: " line naming a path, far shorter than this.
	maxGitFileSize = 64 << 10
)

var (
	// ErrIdentityMissing reports that Git cannot resolve the author or committer
	// identity Record and Join use, including the user's configuration and
	// environment.
	ErrIdentityMissing = errors.New("git cannot resolve the user's author and committer name and address: configure Git's name and address, then try again")
	// ErrNotRepository refuses a project folder that is in no git working
	// tree. Its message is the step to take.
	ErrNotRepository = errors.New("the project is not in a git repository: run git init in the project folder and commit its files, then try again")
	// ErrNoCommit refuses a project whose repository has no commit to start
	// the working copy's branch from. Its message is the step to take.
	ErrNoCommit = errors.New("the project's git repository has no commit yet: commit the project's files, then try again")
	// ErrFolderInUse refuses to open or prepare a role's working copy when
	// its folder or surviving Git registration needs the owner's attention.
	ErrFolderInUse = errors.New("the project's " + Folder + " entry is not Highbay's working copy: move it out of the project, then try again")
	// ErrBranchInUse refuses to create a working copy while another working
	// copy of the repository holds its build branch: git checks a branch out
	// in one folder at a time. The error wrapping it names that folder and the
	// step to take, which touches only that registration; branchInUse states
	// the step for each case.
	ErrBranchInUse = errors.New("the build branch is held by another working copy")
)

const (
	// holderNothingAtPath means nothing is at the holder's path: the folder
	// was moved or deleted, and Git cannot tell which.
	holderNothingAtPath holderEntry = iota + 1
	// holderNotAFolder means a file, a link or another entry that is not a
	// folder is at the path. Highbay does not follow it or look inside.
	holderNotAFolder
	// holderFolderWithoutGitEntry means a folder is at the path with no
	// .git entry in it.
	holderFolderWithoutGitEntry
	// holderFolderWithGitEntry means a folder is at the path with an entry
	// named .git in it.
	holderFolderWithGitEntry
)

// CheckIdentity reads the author and committer identity exactly as Git
// commit-tree does in Record and Join, with the user's configuration and
// identity environment and the same redirect filtering. It writes no file and
// creates no working copy. ErrIdentityMissing names the user's recovery step;
// cancellation and failures to start Git retain their original causes.
func CheckIdentity(ctx context.Context, projectDir string) error {
	for _, name := range []string{"GIT_AUTHOR_IDENT", "GIT_COMMITTER_IDENT"} {
		if _, err := git(ctx, projectDir, nil, "var", name); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if exitCode(err) >= 0 {
				return ErrIdentityMissing
			}
			return err
		}
	}
	return nil
}

// OpenCopy opens the role's existing linked working copy of the project in
// projectDir at <project>/<role.Folder>, on whatever branch or detached commit
// it holds. When <project>/<role.Folder> does not exist it returns false, nil
// without creating anything or writing info/exclude. A project in no git
// working tree is refused with ErrNotRepository, one whose repository has no
// commit with ErrNoCommit, and one whose <role.Folder> entry exists and is not
// a linked working copy of the project's repository, or whose .git does not
// link it back to the registration Git keeps for that path, with
// ErrFolderInUse.
func OpenCopy(ctx context.Context, projectDir string, role Role) (WorkingCopy, bool, error) {
	project, rel, err := resolveProject(ctx, projectDir)
	if err != nil {
		return WorkingCopy{}, false, err
	}
	dir := filepath.Join(project, role.Folder)
	wc := WorkingCopy{dir: dir, project: filepath.Join(dir, rel)}
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return WorkingCopy{}, false, nil
	case err != nil:
		return WorkingCopy{}, false, fmt.Errorf("inspect %s: %w", dir, err)
	case !info.IsDir():
		return WorkingCopy{}, false, notAFolder(ctx, project, dir, role)
	}
	if wc.gitDir, err = linkedCopy(ctx, project, dir, role); err != nil {
		return WorkingCopy{}, false, err
	}
	return wc, true, nil
}

// InspectCopy inspects the role's linked working copy of the project in
// projectDir at <project>/<role.Folder> without creating a folder or branch or
// writing info/exclude. When <project>/<role.Folder> exists, it verifies that
// the folder is a linked working copy of the project's repository, linked back
// to the registration Git keeps for that path, and returns it with true, nil
// (or ErrFolderInUse when it is not). When
// <project>/<role.Folder> does not exist, it checks that no other working copy
// of the repository holds branch (returning ErrBranchInUse when one does) and
// returns WorkingCopy{}, false, nil.
func InspectCopy(ctx context.Context, projectDir string, role Role,
	branch string) (WorkingCopy, bool, error) {
	project, rel, err := resolveProject(ctx, projectDir)
	if err != nil {
		return WorkingCopy{}, false, err
	}
	dir := filepath.Join(project, role.Folder)
	wc := WorkingCopy{dir: dir, project: filepath.Join(dir, rel)}
	info, err := os.Lstat(dir)
	switch {
	case err == nil && !info.IsDir():
		return WorkingCopy{}, false, notAFolder(ctx, project, dir, role)
	case err == nil:
		if wc.gitDir, err = linkedCopy(ctx, project, dir, role); err != nil {
			return WorkingCopy{}, false, err
		}
		return wc, true, nil
	case !errors.Is(err, fs.ErrNotExist):
		return WorkingCopy{}, false, fmt.Errorf("inspect %s: %w", dir, err)
	}
	slot, err := observeEmptySlot(ctx, project, dir, role, branch)
	if err != nil {
		return WorkingCopy{}, false, err
	}
	if slot.State == EmptySlotBranchElsewhere {
		return WorkingCopy{}, false, slot.Refusal()
	}
	return WorkingCopy{}, false, nil
}

// MakeCopy returns the role's linked working copy of the project in
// projectDir at <project>/<role.Folder>, creating it on branch (started at
// base when branch does not yet exist) when the path has no Git registration. An existing
// registered copy is returned on whatever branch or commit it holds without
// moving it. Before returning or creating a copy it ensures both
// ".highbay-build/" and ".highbay-tests/" are in the repository's own
// info/exclude file, never a tracked file, so the project's git status stays
// clean.
//
// A project in no git working tree is refused with ErrNotRepository, one whose
// repository has no commit with ErrNoCommit, one whose <role.Folder> entry is
// not a linked working copy of the repository, or whose .git does not link it
// back to the registration Git keeps for that path, with ErrFolderInUse. The
// same error reports a surviving registration with no folder. A project
// where another working copy holds branch when the copy must be created with
// ErrBranchInUse; nothing is created in these cases.
func MakeCopy(ctx context.Context, projectDir string, role Role, branch, base string) (WorkingCopy, error) {
	project, rel, err := resolveProject(ctx, projectDir)
	if err != nil {
		return WorkingCopy{}, err
	}
	dir := filepath.Join(project, role.Folder)
	wc := WorkingCopy{dir: dir, project: filepath.Join(dir, rel)}
	info, err := os.Lstat(dir)
	switch {
	case err == nil && !info.IsDir():
		return WorkingCopy{}, notAFolder(ctx, project, dir, role)
	case err == nil:
		if wc.gitDir, err = linkedCopy(ctx, project, dir, role); err != nil {
			return WorkingCopy{}, err
		}
		if err := excludeFolders(ctx, project, role); err != nil {
			return WorkingCopy{}, err
		}
		return wc, nil
	case !errors.Is(err, fs.ErrNotExist):
		return WorkingCopy{}, fmt.Errorf("inspect %s: %w", dir, err)
	}
	if _, err := requireCommit(ctx, project, base); err != nil {
		return WorkingCopy{}, err
	}
	slot, err := observeEmptySlot(ctx, project, dir, role, branch)
	if err != nil {
		return WorkingCopy{}, err
	}
	if err := slot.Refusal(); err != nil {
		return WorkingCopy{}, err
	}
	if err := excludeFolders(ctx, project, role); err != nil {
		return WorkingCopy{}, err
	}
	if err := addCopy(ctx, project, dir, role, branch, base); err != nil {
		return WorkingCopy{}, err
	}
	if wc.gitDir, err = registeredCopy(ctx, project, dir, role); err != nil {
		return WorkingCopy{}, err
	}
	return wc, nil
}

// Dir returns the absolute root of the working copy, a checkout of the whole
// repository. Project returns the folder the worker works in, which may be
// below this root when the project is in a repository subfolder.
func (w WorkingCopy) Dir() string {
	return w.dir
}

// Project returns the project's folder inside the working copy, where the
// project's modules, such as its evaluator module, are found.
func (w WorkingCopy) Project() string {
	return w.project
}

// Error returns the role-specific refusal message.
func (e roleError) Error() string {
	return e.msg
}

// Unwrap returns the sentinel error for errors.Is matching.
func (e roleError) Unwrap() error {
	return e.sentinel
}

// copyName returns the prose name of the role's working copy in error messages.
func (r Role) copyName() string {
	if r == BuilderRole {
		return "the builder's working copy"
	}
	if IsBuilderFolder(r.Folder) {
		return "the builder's working copy (" + r.Folder + ")"
	}
	return "the test writer's working copy"
}

// resolveProject resolves projectDir to a physical path, verifies that it lies
// in a git working tree whose repository has at least one commit, and returns
// the resolved project path and its path relative to the enclosing worktree
// root.
func resolveProject(ctx context.Context, projectDir string) (string, string, error) {
	project, err := abspath.Eval(projectDir)
	if err != nil {
		return "", "", fmt.Errorf("resolve the project folder: %w", err)
	}
	top, err := verify.EnclosingWorktreeRoot(ctx, project)
	if err != nil {
		return "", "", fmt.Errorf("find the project's git repository: %w", err)
	}
	if top == "" {
		return "", "", ErrNotRepository
	}
	if _, err := git(ctx, project, nil, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err != nil {
		if exitCode(err) == 1 {
			return "", "", ErrNoCommit
		}
		return "", "", err
	}
	rel, err := filepath.Rel(top, project)
	if err != nil || !filepath.IsLocal(rel) {
		return "", "", fmt.Errorf("project %s is not inside its git working tree %s", project, top)
	}
	return project, rel, nil
}

// folderInUse returns an error matching ErrFolderInUse that names role.Folder
// and detail.
func folderInUse(role Role, detail string) error {
	return roleError{
		sentinel: ErrFolderInUse,
		msg: fmt.Sprintf("the project's %s entry is not Highbay's working copy (%s): move it out of the project, then try again",
			role.Folder, detail),
	}
}

// registeredEntryInUse returns an error matching ErrFolderInUse for an entry
// at role.Folder that is not the working copy the project's repository still
// registers at that path, which detail explains. It does not end with
// folderInUse's plain step: the registration holds the copy's index, so the
// step that keeps the copy's staged changes puts the original copy back
// after the entry moves out. It promises no other way to try again, because
// what an empty path allows depends on whether an update is held.
func registeredEntryInUse(role Role, detail string) error {
	return roleError{
		sentinel: ErrFolderInUse,
		msg: fmt.Sprintf("the project's %s entry is not the working copy the project's repository registers there (%s), "+
			"and Git still keeps that copy's staged changes. To keep them, move this entry out of the project, put the "+
			"original working copy back at this path, then try again", role.Folder, detail),
	}
}

// notAFolder refuses the entry at dir, which is a file or a link, with
// registeredEntryInUse when the project's repository still registers a
// working copy at dir, and with folderInUse otherwise.
func notAFolder(ctx context.Context, project, dir string, role Role) error {
	detail := shquote.Quote(dir) + " is not a folder"
	_, err := registeredCopy(ctx, project, dir, role)
	switch {
	case errors.Is(err, ErrFolderInUse):
		return folderInUse(role, detail)
	case err != nil:
		return err
	}
	return registeredEntryInUse(role, detail)
}

// excludeFolders adds BuilderRole's, TestsRole's, and any numbered Builder
// slot role's folder patterns to the repository's own info/exclude file unless
// lines already hold them. The patterns are not anchored, so they also cover a
// project in a subfolder of its repository.
func excludeFolders(ctx context.Context, project string, extra Role) error {
	path, err := git(ctx, project, nil, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read the repository's exclude file: %w", err)
	}
	lines := strings.Split(string(raw), "\n")
	roles := []Role{BuilderRole, TestsRole}
	if extra.Folder != "" && extra != BuilderRole && extra != TestsRole {
		roles = append(roles, extra)
	}
	var missing []string
	for _, role := range roles {
		pattern := role.Folder + "/"
		if !slices.Contains(lines, pattern) {
			missing = append(missing, pattern)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	entry := "# Highbay's working copies.\n" + strings.Join(missing, "\n") + "\n"
	if len(raw) > 0 && !strings.HasSuffix(string(raw), "\n") {
		entry = "\n" + entry
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create the repository's info folder: %w", err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open the repository's exclude file: %w", err)
	}
	_, writeErr := f.WriteString(entry)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return fmt.Errorf("add %s to the repository's exclude file: %w", strings.Join(missing, " and "), err)
	}
	return nil
}

// linkedCopy returns the administrative folder registeredCopy finds for the
// folder at dir, once dir's own .git file links back to that same folder.
// Git's registration names a path, not a folder: after the copy is moved away
// with the file system, any folder put at that path matches it, and Highbay,
// which runs Git with that registration as the git folder and dir as the
// working tree, would treat what is there as the copy. So an empty folder,
// the person's own files, a repository of its own, or another linked copy's
// checkout is refused with registeredEntryInUse and left as it is. The link
// shows that a checkout of the registration is at dir now; it says nothing
// about whether that folder is the one Highbay created.
func linkedCopy(ctx context.Context, project, dir string, role Role) (string, error) {
	admin, err := registeredCopy(ctx, project, dir, role)
	if err != nil {
		return "", err
	}
	linked, err := linksTo(dir, admin)
	if err != nil {
		return "", err
	}
	if !linked {
		return "", registeredEntryInUse(role, shquote.Quote(dir)+" does not link back to that registration")
	}
	return admin, nil
}

// registeredCopy returns the administrative folder the project's repository
// keeps for a linked working copy at dir, and ErrFolderInUse when it keeps
// none. It reads only the project's repository: the folder under its common
// git folder's worktrees/ whose gitdir file names dir/.git. The copy's own
// .git is never read, and the copy may be on any branch or detached commit:
// code opening a folder that is present checks its link with linkedCopy.
func registeredCopy(ctx context.Context, project, dir string, role Role) (string, error) {
	common, err := git(ctx, project, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	admins := filepath.Join(common, "worktrees")
	entries, err := os.ReadDir(admins)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("list the repository's linked working copies: %w", err)
	}
	var found []string
	for _, e := range entries {
		admin := filepath.Join(admins, e.Name())
		raw, err := os.ReadFile(filepath.Join(admin, "gitdir"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("read the repository's linked working copies: %w", err)
		}
		if namesCopy(admin, raw, dir) {
			found = append(found, admin)
		}
	}
	switch len(found) {
	case 0:
		return "", folderInUse(role, shquote.Quote(dir)+" is not a linked working copy of the project's repository")
	case 1:
		return found[0], nil
	default:
		return "", fmt.Errorf("the project's repository registers %s as %d linked working copies: %s",
			dir, len(found), strings.Join(found, ", "))
	}
}

// namesCopy reports whether raw, the gitdir file of the administrative
// folder admin, names dir/.git. Git records that path relative to admin when
// worktree.useRelativePaths is set.
func namesCopy(admin string, raw []byte, dir string) bool {
	target := strings.TrimSpace(string(raw))
	if !filepath.IsAbs(target) {
		target = filepath.Join(admin, target)
	}
	same, err := samePath(filepath.Dir(target), dir)
	return err == nil && same
}

// linksTo reports whether dir/.git is the file Git writes in a linked working
// copy, naming admin: a regular file (not a folder or a link) holding one
// "gitdir: " line whose path, absolute or relative to dir as Git reads it,
// resolves to admin. A file larger than maxGitFileSize is not one, and is not
// read. Only a failure to inspect or read dir/.git is an error; a path the
// line names that cannot be resolved does not name admin.
func linksTo(dir, admin string) (bool, error) {
	gitFile := filepath.Join(dir, ".git")
	info, err := os.Lstat(gitFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("inspect %s: %w", gitFile, err)
	case !info.Mode().IsRegular() || info.Size() > maxGitFileSize:
		return false, nil
	}
	raw, err := os.ReadFile(gitFile)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", gitFile, err)
	}
	return gitFileNames(raw, dir, admin), nil
}

// gitFileNames reports whether raw, the .git file of the copy at dir, is one
// "gitdir: " line whose path, absolute or relative to dir as Git reads it,
// resolves to admin. A path that cannot be resolved does not name admin.
func gitFileNames(raw []byte, dir, admin string) bool {
	target, ok := strings.CutPrefix(string(raw), "gitdir: ")
	// Git drops the line's trailing line breaks, as here, and reads a
	// relative path from the folder holding the .git file.
	if target = strings.TrimRight(target, "\r\n"); !ok || target == "" {
		return false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	same, err := samePath(target, admin)
	return err == nil && same
}

// branchInUse states why MakeCopy refuses a copy of the branch h holds for
// role: the branch, where its holder is when the path can be shown, what is
// at that path, and the owner's shortest next step. A lock makes the step
// checking with whoever locked it, since the copy may be someone else's. The
// message holds no command and never suggests removing anything. A path is
// quoted, and one with a character that is not printed is left out so its
// contents cannot imitate instructions.
func branchInUse(h branchHolder, role Role) error {
	msg := fmt.Sprintf("branch %s, which Highbay reserves for %s, is held by another working copy",
		h.branch, role.copyName())
	if printableName(h.path) {
		msg += " at " + shquote.Quote(h.path) + "."
	} else {
		msg += " at a path not shown because it holds a character that is not printed."
	}
	switch h.entry {
	case holderNothingAtPath:
		msg += " Nothing is there now; Git cannot tell whether it was moved or deleted, and its registration " +
			"may still hold staged changes."
	case holderNotAFolder:
		msg += " Something other than a folder is there; Highbay did not look inside."
	case holderFolderWithoutGitEntry:
		msg += " The folder there has no .git entry, and its registration may still hold staged changes."
	}
	switch {
	case h.locked:
		msg += " Git has locked its registration, so it may be someone else's: check with whoever locked it " +
			"before changing anything."
	case h.entry == holderNothingAtPath:
		msg += " If you moved it, reconnect it where it is now; if it was deleted, recover it, then try again."
	case h.entry == holderNotAFolder:
		msg += " Check what it is before changing anything."
	case h.entry == holderFolderWithoutGitEntry:
		msg += " If it is your copy, keep its files, reconnect it and switch it to a new branch at the same " +
			"commit, then try again."
	default:
		msg += " If it is your copy of this project, switch it to a new branch at the same commit, which " +
			"keeps its changes, then try again."
	}
	return roleError{sentinel: ErrBranchInUse, msg: msg}
}

// printableName reports whether path can be shown in a message: it is valid
// text, and every character in it is printed or is a plain space.
func printableName(path string) bool {
	return utf8.ValidString(path) && !strings.ContainsFunc(path, func(r rune) bool { return !unicode.IsPrint(r) })
}

// listCopies returns the project repository's list of working copies, read
// from the project's side.
func listCopies(ctx context.Context, project string) ([]listedCopy, error) {
	out, err := git(ctx, project, nil, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var listed []listedCopy
	for _, field := range strings.Split(out, "\x00") {
		if path, ok := strings.CutPrefix(field, "worktree "); ok {
			listed = append(listed, listedCopy{path: path})
		} else if branch, ok := strings.CutPrefix(field, "branch "); ok && len(listed) > 0 {
			listed[len(listed)-1].branch = branch
		} else if (field == "locked" || strings.HasPrefix(field, "locked ")) && len(listed) > 0 {
			listed[len(listed)-1].locked = true
		}
	}
	return listed, nil
}

// observeEmptySlot reads what the project's repository registers for dir, a
// copy path of role that holds nothing, before a copy of branch is made
// there: a working copy at another path that holds branch, with what is at
// its path, before a registration that still names dir. MakeCopy,
// InspectCopy and InspectEmptySlot all use it, so the slot InspectEmptySlot
// reports free is one MakeCopy fills without removing anything, and each
// refusal is the same.
func observeEmptySlot(ctx context.Context, project, dir string, role Role,
	branch string) (EmptySlotObservation, error) {
	listed, err := listCopies(ctx, project)
	if err != nil {
		return EmptySlotObservation{}, err
	}
	var holder *listedCopy
	registered := false
	for _, c := range listed {
		same, err := samePath(c.path, dir)
		switch {
		case err == nil && same:
			registered = true
		case c.branch == "refs/heads/"+branch:
			holder = &c
		}
	}
	switch {
	case holder != nil:
		entry, err := readHolderEntry(holder.path)
		if err != nil {
			return EmptySlotObservation{}, fmt.Errorf("inspect the working copy that holds branch %s: %w", branch, err)
		}
		return EmptySlotObservation{State: EmptySlotBranchElsewhere, role: role, holder: branchHolder{
			branch: branch, path: holder.path, entry: entry, locked: holder.locked,
		}}, nil
	case registered:
		return EmptySlotObservation{State: EmptySlotRegistered, role: role}, nil
	}
	return EmptySlotObservation{State: EmptySlotFree, role: role}, nil
}

// readHolderEntry says what is at path without following a link there: it
// reads the path's own entry and, for a folder opened without following a
// link, the entry named .git in it. Its errors name no path.
func readHolderEntry(path string) (holderEntry, error) {
	var named unix.Stat_t
	err := unix.Lstat(path, &named)
	switch {
	case errors.Is(err, unix.ENOENT):
		return holderNothingAtPath, nil
	case err != nil:
		return 0, err
	case named.Mode&unix.S_IFMT != unix.S_IFDIR:
		return holderNotAFolder, nil
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ENOENT):
		return holderNothingAtPath, nil
	case errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR):
		return holderNotAFolder, nil
	case err != nil:
		return 0, err
	}
	var git unix.Stat_t
	found := unix.Fstatat(fd, ".git", &git, unix.AT_SYMLINK_NOFOLLOW)
	if err := unix.Close(fd); err != nil {
		return 0, err
	}
	switch {
	case errors.Is(found, unix.ENOENT):
		return holderFolderWithoutGitEntry, nil
	case found != nil:
		return 0, found
	}
	return holderFolderWithGitEntry, nil
}

// addCopy asks Git to create the role's unregistered working copy. Git
// refuses an intervening registration or occupant. It checks out branch
// when it exists and otherwise creates it at base.
func addCopy(ctx context.Context, project, dir string, role Role, branch, base string) error {
	_, err := git(ctx, project, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", "refs/heads/"+branch)
	switch {
	case err == nil:
		_, err = git(ctx, project, nil, "worktree", "add", "--quiet", dir, branch)
	case exitCode(err) == 1:
		_, err = git(ctx, project, nil, "worktree", "add", "--quiet", "-b", branch, dir, base)
	}
	if err != nil {
		return fmt.Errorf("create %s: %w", role.copyName(), err)
	}
	return nil
}

// samePath reports whether a and b name the same location once symbolic
// links are resolved. Either may name a missing path.
func samePath(a, b string) (bool, error) {
	ra, err := abspath.EvalMissing(a)
	if err != nil {
		return false, err
	}
	rb, err := abspath.EvalMissing(b)
	if err != nil {
		return false, err
	}
	return filepath.Clean(ra) == filepath.Clean(rb), nil
}

// exitCode returns the exit status of a git command that ran and failed, or
// -1 for any other error.
func exitCode(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

// opened returns an error unless OpenCopy or MakeCopy made w: git run on a
// zero WorkingCopy's empty folder would act on the server's own folder
// instead.
func (w WorkingCopy) opened() error {
	if w.dir == "" {
		return errors.New("the working copy was not opened with OpenCopy or MakeCopy")
	}
	return nil
}
