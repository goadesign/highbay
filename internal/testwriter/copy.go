// Package testwriter prepares, checks and records the work of the test
// writer, and opens, makes, inspects and joins the linked git working copies
// of both the builder (.highbay-build) and the test writer (.highbay-tests).
// Highbay, not the agent, decides whether that work counts. MakeCopy creates a
// role's copy on its build branch, OpenCopy opens an existing copy on
// whatever branch or commit it holds, WorkingCopy.Facts reads its branch,
// operation and uncommitted paths, WorkingCopy.Join moves it onto a new
// build's branch after saving any uncommitted work left on an earlier build
// branch, Checker.Prepare writes the required tests into the test writer's
// copy from a Story, Checker.Check judges it, and Record commits an accepted
// result on the copy's branch, which the user merges.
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
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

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
		// it, so the copy's own .git, which its author can rewrite, is never
		// read.
		gitDir string
	}

	// Rebuild names the build an explicit rebuild from scratch replaces, whose
	// working copies DiscardCopy removes. A working copy attached to one of
	// the replaced build's branches holds only that build's work. A copy on
	// its role's build branch numbered below Replaced holds an earlier
	// build's work, which the copy's next first join commits on that branch
	// or, when it cannot (staged edits, for example), refuses with the reason.
	// Any other branch, even one numbered like the replaced build's or between
	// it and the new build, may hold someone else's work.
	Rebuild struct {
		// Replaced is the replaced build's number.
		Replaced int
		// ServiceKeys are the services the replaced build assigned to
		// Builders: a Builder's copy on SliceBranch(Replaced, key) holds that
		// build's work.
		ServiceKeys []string
	}

	// copyFate is what an explicit rebuild does with one role's working copy.
	copyFate int
)

const (
	// Folder is the test writer's working copy folder name inside the project.
	// Its ".highbay" prefix makes the project's own checks (check_project) skip
	// it, and the local exclude entry keeps it out of the project's git status.
	Folder = ".highbay-tests"
)

const (
	// copyMissing: the role has no working copy, so nothing is removed.
	copyMissing copyFate = iota
	// copyReplaced: the copy is attached to one of the replaced build's
	// branches for its role, so it holds only that build's work.
	copyReplaced
	// copyCarried: the copy is attached to an earlier build's branch of its
	// role and Git can read its status. It stays, and its next first join
	// commits its files there or says why it cannot.
	copyCarried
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
	// ErrFolderInUse refuses a project whose working-copy entry (.highbay-build
	// or .highbay-tests) is not the working copy Highbay created. Its message is
	// the step to take.
	ErrFolderInUse = errors.New("the project's " + Folder + " entry is not Highbay's working copy: move it out of the project, then try again")
	// ErrBranchInUse refuses to create a working copy while another working
	// copy of the repository holds its build branch: git checks a branch out
	// in one folder at a time. The error wrapping it names that folder and the
	// step to take, which touches only that registration; branchInUse states
	// the step for each case.
	ErrBranchInUse = errors.New("the build branch is held by another working copy")
	// ErrCopyKept refuses an explicit rebuild before it removes any working
	// copy when a copy may hold work other than the replaced build's: its HEAD
	// is detached, as during a rebase or bisect, or it is on a branch that is
	// neither one of the replaced build's branches nor its role's branch of a
	// build before the replaced one. It also refuses a copy on such an earlier
	// branch whose status Git cannot read, which its worker's next join could
	// not carry. The error wrapping it names the folder, what it holds and the
	// step to take. The copy is left as it is.
	ErrCopyKept = errors.New("the working copy may hold work other than the replaced build's")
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
// a linked working copy of the project's repository with ErrFolderInUse.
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
		return WorkingCopy{}, false, folderInUse(role, shquote.Quote(dir)+" is not a folder")
	}
	if wc.gitDir, err = registeredCopy(ctx, project, dir, role); err != nil {
		return WorkingCopy{}, false, err
	}
	return wc, true, nil
}

// InspectCopy inspects the role's linked working copy of the project in
// projectDir at <project>/<role.Folder> without creating a folder or branch or
// writing info/exclude. When <project>/<role.Folder> exists, it verifies that
// the folder is a linked working copy of the project's repository and returns
// it with true, nil (or ErrFolderInUse when it is not). When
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
		return WorkingCopy{}, false, folderInUse(role, shquote.Quote(dir)+" is not a folder")
	case err == nil:
		if wc.gitDir, err = registeredCopy(ctx, project, dir, role); err != nil {
			return WorkingCopy{}, false, err
		}
		return wc, true, nil
	case !errors.Is(err, fs.ErrNotExist):
		return WorkingCopy{}, false, fmt.Errorf("inspect %s: %w", dir, err)
	}
	listed, err := listCopies(ctx, project)
	if err != nil {
		return WorkingCopy{}, false, err
	}
	for _, c := range listed {
		if same, err := samePath(c.path, dir); c.branch != "refs/heads/"+branch || err == nil && same {
			continue
		}
		return WorkingCopy{}, false, branchInUse(c, role, branch)
	}
	return WorkingCopy{}, false, nil
}

// CheckRebuiltCopy reports, without changing anything, whether DiscardCopy
// would refuse the role's working copy. An explicit rebuild checks every copy
// before removing any, so a refusal it can find in advance leaves all of them
// in place. A missing copy, a copy on one of the replaced build's branches and
// a copy on its role's branch of a build before the replaced one pass. For a
// copy on the replaced build's branches it reads only the branch name, so a
// damaged index does not stop its removal. A copy on an earlier build's branch
// stays for its worker's next join, which reads its status, so it passes only
// when Git can read that status.
func CheckRebuiltCopy(ctx context.Context, projectDir string, role Role, rebuild Rebuild) error {
	_, _, err := rebuiltCopyFate(ctx, projectDir, role, rebuild)
	return err
}

// DiscardCopy removes the role's working copy in an explicit rebuild when the
// copy is attached to one of the replaced build's branches for that role, and
// reports whether it removed one. Git keeps the branch and its commits; the
// copy's uncommitted and ignored files go with it. It reads the copy's branch
// again right before removing it, so the decision describes the copy at that
// moment. Nothing makes that read and the removal one step: a Git command or
// editor that changes the copy in between can still lose its change. A copy
// on its role's branch of a build before the replaced one stays for its
// worker's next join. A missing copy is already removed. A folder that is not
// a registered copy whose own .git link names its registration is refused
// with ErrFolderInUse, and any other copy, including a locked one, with
// ErrCopyKept; a refused copy is left as it is.
func DiscardCopy(ctx context.Context, projectDir string, role Role, rebuild Rebuild) (bool, error) {
	copy, fate, err := rebuiltCopyFate(ctx, projectDir, role, rebuild)
	if err != nil || fate != copyReplaced {
		return false, err
	}
	project, _, err := resolveProject(ctx, projectDir)
	if err != nil {
		return false, err
	}
	if _, err := git(ctx, project, nil, "worktree", "remove", "--force", "--", copy.dir); err != nil {
		return false, err
	}
	return true, nil
}

// MakeCopy returns the role's linked working copy of the project in
// projectDir at <project>/<role.Folder>, creating it on branch (started at
// base when branch does not yet exist) when the folder is missing. An existing
// registered copy is returned on whatever branch or commit it holds without
// moving it. Before returning or creating a copy it ensures both
// ".highbay-build/" and ".highbay-tests/" are in the repository's own
// info/exclude file, never a tracked file, so the project's git status stays
// clean.
//
// A project in no git working tree is refused with ErrNotRepository, one whose
// repository has no commit with ErrNoCommit, one whose <role.Folder> entry is
// not a linked working copy of the repository with ErrFolderInUse, and one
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
		return WorkingCopy{}, folderInUse(role, shquote.Quote(dir)+" is not a folder")
	case err == nil:
		if wc.gitDir, err = registeredCopy(ctx, project, dir, role); err != nil {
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
	listed, err := listCopies(ctx, project)
	if err != nil {
		return WorkingCopy{}, err
	}
	for _, c := range listed {
		if same, err := samePath(c.path, dir); c.branch != "refs/heads/"+branch || err == nil && same {
			// Another branch, or Highbay's own copy, whose stale registration
			// addCopy drops.
			continue
		}
		return WorkingCopy{}, branchInUse(c, role, branch)
	}
	if err := excludeFolders(ctx, project, role); err != nil {
		return WorkingCopy{}, err
	}
	if err := addCopy(ctx, project, dir, role, branch, base, listed); err != nil {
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

// rebuiltCopyFate opens the role's working copy and decides its fate in an
// explicit rebuild from the branch its HEAD is attached to, read with git
// symbolic-ref alone. A detached HEAD never permits a removal: during a rebase
// or bisect the branch the work belongs to is named only in Git's own
// operation files, which this does not read. A folder whose .git link does
// not name its registration, as after an interrupted removal, is refused
// with ErrFolderInUse before its branch is read. A copy on one of the replaced
// build's branches that its owner locked with git worktree lock is kept and
// stays locked. A copy on an earlier build's branch is kept only when the
// status read its worker's join uses succeeds, so a copy that join could not
// open stops the rebuild before any removal.
func rebuiltCopyFate(
	ctx context.Context, projectDir string, role Role, rebuild Rebuild,
) (WorkingCopy, copyFate, error) {
	copy, exists, err := OpenCopy(ctx, projectDir, role)
	if err != nil || !exists {
		return WorkingCopy{}, copyMissing, err
	}
	if err := requireCopyLink(copy, role); err != nil {
		return WorkingCopy{}, copyMissing, err
	}
	ref, err := copy.git(ctx, copy.dir, nil, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		if exitCode(err) == 1 {
			return WorkingCopy{}, copyMissing, keptCopy(role, "has no branch checked out, as during a rebase or bisect", rebuild)
		}
		return WorkingCopy{}, copyMissing, fmt.Errorf("read the branch of %s: %w", role.Folder, err)
	}
	branch := strings.TrimPrefix(ref, "refs/heads/")
	switch {
	case slices.Contains(replacedBranches(role, rebuild), branch):
		locked, err := copy.locked()
		if err != nil {
			return WorkingCopy{}, copyMissing, err
		}
		if locked {
			return WorkingCopy{}, copyMissing, lockedCopy(role, rebuild)
		}
		return copy, copyReplaced, nil
	case IsBuilderFolder(role.Folder) && isEarlierBuilderBranch(branch, false, rebuild.Replaced),
		!IsBuilderFolder(role.Folder) && isEarlierRoleBranch(branch, role, rebuild.Replaced):
		if _, err := copy.ChangedPaths(ctx); err != nil {
			return WorkingCopy{}, copyMissing, unreadableCopy(role, branch, err)
		}
		return copy, copyCarried, nil
	}
	held := fmt.Sprintf("is on %s, which is neither one of build %d's branches nor an earlier build's",
		CleanName(branch), rebuild.Replaced)
	return WorkingCopy{}, copyMissing, keptCopy(role, held, rebuild)
}

// requireCopyLink refuses copy unless its folder's own .git link names the
// registration registeredCopy found for it from the project's side, the
// check Git makes before it removes a working copy. A rebuild reads the link
// only to allow a removal: it never selects a repository or loads settings
// from it. Git writes the link once, when it creates the copy, as "gitdir: "
// and the real path of the registration folder, or that path relative to
// the copy's real folder when worktree.useRelativePaths is set, followed by
// a line ending. Only those spellings, built from the trusted registration
// and folder paths, are accepted; nothing in the link is resolved. The link
// is opened without following a symbolic link and must be a regular file,
// and no more than the longest accepted spelling plus one byte is read, so
// a longer link never matches. A missing link, as an interrupted removal
// leaves, or any other link refuses the copy with ErrFolderInUse.
func requireCopyLink(copy WorkingCopy, role Role) (retErr error) {
	const foreign = "does not point back to the working copy Git registered there"
	dir, err := filepath.EvalSymlinks(copy.dir)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", role.Folder, err)
	}
	admin, err := filepath.EvalSymlinks(copy.gitDir)
	if err != nil {
		return fmt.Errorf("resolve the registration of %s: %w", role.Folder, err)
	}
	relative, err := filepath.Rel(dir, admin)
	if err != nil {
		return fmt.Errorf("resolve the registration of %s: %w", role.Folder, err)
	}
	accepted := make([]string, 0, 6)
	for _, path := range []string{admin, relative} {
		for _, end := range []string{"", "\n", "\r\n"} {
			accepted = append(accepted, "gitdir: "+path+end)
		}
	}
	longest := len("gitdir: \r\n") + max(len(admin), len(relative))
	link, err := os.OpenFile(filepath.Join(copy.dir, ".git"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return unlinkedCopy(role, "is missing, as after an interrupted removal")
	case errors.Is(err, syscall.ELOOP):
		return unlinkedCopy(role, foreign)
	case err != nil:
		return fmt.Errorf("open the .git link of %s: %w", role.Folder, err)
	}
	defer func() { retErr = errors.Join(retErr, link.Close()) }()
	info, err := link.Stat()
	if err != nil {
		return fmt.Errorf("inspect the .git link of %s: %w", role.Folder, err)
	}
	if !info.Mode().IsRegular() {
		return unlinkedCopy(role, foreign)
	}
	content, err := io.ReadAll(io.LimitReader(link, int64(longest)+1))
	if err != nil {
		return fmt.Errorf("read the .git link of %s: %w", role.Folder, err)
	}
	if !slices.Contains(accepted, string(content)) {
		return unlinkedCopy(role, foreign)
	}
	return nil
}

// replacedBranches lists the replaced build's branches a copy of role can be
// on: the Tester's tests branch, or a Builder's slice branch for each service
// the build assigned.
func replacedBranches(role Role, rebuild Rebuild) []string {
	if !IsBuilderFolder(role.Folder) {
		return []string{role.Branch(rebuild.Replaced)}
	}
	branches := make([]string, 0, len(rebuild.ServiceKeys))
	for _, key := range rebuild.ServiceKeys {
		branches = append(branches, SliceBranch(rebuild.Replaced, key))
	}
	return branches
}

// keptCopy states why an explicit rebuild left the role's working copy in
// place, where held says what its HEAD holds, and the steps that let the
// rebuild continue. A copy returned to one of the replaced build's branches is
// removed when the rebuild is chosen again, so the warning to save its files
// elsewhere comes before any step. A Builder's replaced branches are named by
// their pattern, so the message stays short however many services the build
// has. git worktree move keeps a moved copy a working checkout, even during a
// rebase; a plain move leaves its files but not its checkout once setup
// creates the new copy.
func keptCopy(role Role, held string, rebuild Rebuild) error {
	return roleError{
		sentinel: ErrCopyKept,
		msg: fmt.Sprintf("%s %s, so Highbay kept it. Rebuild from scratch discards a copy on %s, so first save "+
			"anything you want to keep outside %s. Then finish or abort any Git operation in it and switch it to the "+
			"build branch its work belongs to, or move it out of the project with git worktree move, and choose "+
			"Rebuild from scratch again.",
			role.Folder, held, replacedBranchName(role, rebuild), role.Folder),
	}
}

// lockedCopy states why an explicit rebuild left a copy on one of the
// replaced build's branches in place: its owner locked it with git worktree
// lock, so Git keeps it, and Highbay never unlocks it. The steps say how the
// owner lets the rebuild continue.
func lockedCopy(role Role, rebuild Rebuild) error {
	return roleError{
		sentinel: ErrCopyKept,
		msg: fmt.Sprintf("%s is locked with git worktree lock, so Highbay kept it. Rebuild from scratch discards a "+
			"copy on %s, so first save anything you want to keep outside %s, then run git worktree unlock %s in "+
			"the project and choose Rebuild from scratch again.",
			role.Folder, replacedBranchName(role, rebuild), role.Folder, role.Folder),
	}
}

// unlinkedCopy states why an explicit rebuild left the folder of role in
// place: its .git link, as why says, does not show that it is the working
// copy Git registered there. Moving it out keeps its files and lets the
// rebuild go on.
func unlinkedCopy(role Role, why string) error {
	return roleError{
		sentinel: ErrFolderInUse,
		msg: fmt.Sprintf("Highbay kept %s because its .git link %s. To keep its files, move %s out of the "+
			"project, then choose Rebuild from scratch again.", role.Folder, why, role.Folder),
	}
}

// replacedBranchName names the replaced build's branches a copy of role can
// be on, as a refusal states them: the Tester's tests branch, or a Builder's
// slice branches by their pattern, so the text stays short however many
// services the build has.
func replacedBranchName(role Role, rebuild Rebuild) string {
	if IsBuilderFolder(role.Folder) {
		return "a " + SliceBranch(rebuild.Replaced, "*") + " branch"
	}
	return role.Branch(rebuild.Replaced)
}

// unreadableCopy states why an explicit rebuild kept a copy on an earlier
// build's branch whose status Git cannot read: its worker's next join reads
// that status before carrying the copy's files, so the rebuild stops instead
// of handing the next build a copy its worker cannot use. The step it gives
// changes nothing in the copy: git worktree move refuses a copy whose index
// is damaged, and rebuilding the index would drop staged versions that differ
// from the files. Moving the folder to a new path outside the project and
// running git worktree repair in the project keeps the files, the copy's index
// file byte for byte and its branch, and frees the folder for the new build.
// It recovers nothing from a damaged index, so the message promises only that.
// mv into a folder that already exists would nest the copy inside it, so the
// destination is a path that does not exist yet.
func unreadableCopy(role Role, branch string, err error) error {
	return roleError{
		sentinel: ErrCopyKept,
		msg: fmt.Sprintf("%s is on %s, an earlier build's branch, but Git cannot read its status, so Highbay "+
			"kept it. To keep it as it is, move it to a new path outside the project that does not exist yet: "+
			"in the project, run mv %s <new path>, then git worktree repair <new path>. That keeps its files, "+
			"its branch and its index file byte for byte, but recovers nothing from a damaged index. Then "+
			"choose Rebuild from scratch again. Git said: %v",
			role.Folder, CleanName(branch), role.Folder, err),
	}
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

// registeredCopy returns the administrative folder the project's repository
// keeps for a linked working copy at dir, and ErrFolderInUse when it keeps
// none. It reads only the project's repository: the folder under its common
// git folder's worktrees/ whose gitdir file names dir/.git. The copy's own
// .git is never read, and the copy may be on any branch or detached commit.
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
		// git records the copy's .git path, relative to the administrative
		// folder when worktree.useRelativePaths is set.
		target := strings.TrimSpace(string(raw))
		if !filepath.IsAbs(target) {
			target = filepath.Join(admin, target)
		}
		if same, err := samePath(filepath.Dir(target), dir); err == nil && same {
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

// branchInUse returns the refusal for c, another working copy that holds
// branch, with the step that frees the branch for what is true of c:
//
//   - its folder is a working copy: switch that folder to another branch;
//   - its folder is gone: remove that one registration with git worktree
//     remove;
//   - its folder exists but is no longer a working copy (its .git entry is
//     gone), so it cannot be switched and git refuses to remove the
//     registration while the folder is there: move or delete the folder, then
//     remove the registration.
//
// A locked registration is unlocked first. The path is someone else's choice
// and the user runs these commands in a shell, so it is always written as
// one quoted shell word, and a path that holds a line break or any other
// character that is not printed is not shown at all: it could make the
// refusal read as other instructions.
func branchInUse(c listedCopy, role Role, branch string) error {
	prefix := fmt.Sprintf("branch %s, which Highbay reserves for %s, is held by another working copy",
		branch, role.copyName())
	if !printableName(c.path) {
		return roleError{
			sentinel: ErrBranchInUse,
			msg: prefix + ", at a path that is not shown because it holds a line break or another character " +
				"that is not printed; find it with git worktree list in the project and free the branch there, " +
				"then try again",
		}
	}
	word := shquote.Quote(c.path)
	remove := "remove that registration with git worktree remove " + word
	if c.locked {
		remove = "unlock and remove that registration, which is locked, with git worktree unlock " + word +
			" and then git worktree remove " + word
	}
	if _, err := os.Lstat(c.path); errors.Is(err, fs.ErrNotExist) {
		return roleError{
			sentinel: ErrBranchInUse,
			msg: fmt.Sprintf("%s: git still registers %s, a folder that no longer exists, as holding it; "+
				"%s in the project, then try again", prefix, word, remove),
		}
	}
	if _, err := os.Lstat(filepath.Join(c.path, ".git")); errors.Is(err, fs.ErrNotExist) {
		return roleError{
			sentinel: ErrBranchInUse,
			msg: fmt.Sprintf("%s: git still registers %s as holding it, but that folder is no longer a working copy; "+
				"move or delete the folder, then %s in the project, then try again", prefix, word, remove),
		}
	}
	return roleError{
		sentinel: ErrBranchInUse,
		msg:      fmt.Sprintf("%s: %s has it checked out; switch that folder to another branch, then try again", prefix, word),
	}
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

// addCopy creates the linked working copy at dir, which does not exist, given
// the repository's list of working copies. A registration git kept for dir
// after its folder was deleted is removed first; branch is checked out when
// it exists and otherwise created at base.
func addCopy(ctx context.Context, project, dir string, role Role, branch, base string,
	listed []listedCopy) error {
	for _, c := range listed {
		if same, err := samePath(c.path, dir); err == nil && same {
			if _, err := git(ctx, project, nil, "worktree", "remove", dir); err != nil {
				return fmt.Errorf("remove the registration of the deleted working copy: %w", err)
			}
		}
	}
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

// locked reports whether the copy's owner locked it with git worktree lock,
// which git worktree remove refuses without a second --force. Git records the
// lock as a file named locked in w.gitDir, the registration folder
// registeredCopy found from the project's side (git-worktree, DETAILS). Only
// the file's presence is read, never the reason it holds; an inspection
// error is returned so the rebuild stops before any removal.
func (w WorkingCopy) locked() (bool, error) {
	_, err := os.Lstat(filepath.Join(w.gitDir, "locked"))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("inspect locked in the working copy's git folder: %w", err)
}
