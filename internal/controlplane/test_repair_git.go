// This file verifies and prepares Git trees for one isolated repair attempt.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"
	"unicode"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/repoclass"
	"golang.org/x/text/unicode/norm"
)

// checkedRepairCandidate freezes a clean, single-parent commit and reports
// every changed path inside the originally selected module.
func (c *ControlPlane) checkedRepairCandidate(
	ctx context.Context, repair testRepairRecord,
) (genhighbay.RepositoryCommit, []*genhighbay.RepairFileChange, error) {
	commit, err := repair.checkout(c.cards.dir).checkedCommit(ctx, string(repair.Target.Commit))
	if err != nil {
		return "", nil, err
	}
	worktree := repair.worktree(c.cards.dir)
	changes, err := isolatedCommitChanges(ctx, repair.Repo, repair.Prefix, repair.Target.Commit, commit)
	if err != nil {
		return "", nil, err
	}
	if err := repair.checkChangedAttributes(ctx, commit, changes); err != nil {
		if expectedRequestRefusal(err) {
			err = genhighbay.MakeUnprocessable(fmt.Errorf("Amend the repair commit and check it again. %w", err))
		}
		return "", nil, err
	}
	insp, err := repoclass.Inspect(ctx, filepath.Join(worktree, filepath.FromSlash(repair.Prefix)))
	if err != nil {
		return "", nil, err
	}
	if insp.Git.HeadCommit != string(commit) || insp.Git.Dirty {
		return "", nil, genhighbay.MakeConflict(errors.New("the repair commit changed during inspection"))
	}
	if !insp.ScanComplete || !insp.Class.IsGo() {
		return "", nil, genhighbay.MakeUnprocessable(errors.New("the repair candidate must retain the selected Go module"))
	}
	if repair.DependencyFloor != nil &&
		(!insp.Class.IsGoa() || insp.Module == nil || insp.Module.Path != repair.Target.Module) {
		return "", nil, genhighbay.MakeUnprocessable(errors.New("the project update must retain the module path and Goa design"))
	}
	for _, finding := range insp.Findings {
		if finding.Severity == repoclass.SeverityBlocker {
			return "", nil, genhighbay.MakeUnprocessable(fmt.Errorf("the repair candidate cannot be tested: %s", finding.Title))
		}
	}
	return commit, changes, nil
}

// checkChangedAttributes checks the attribute files this repair can amend.
// The write-time check owns the destination's files and Git configuration.
func (repair testRepairRecord) checkChangedAttributes(
	ctx context.Context, commit genhighbay.RepositoryCommit, changes []*genhighbay.RepairFileChange,
) error {
	for _, change := range changes {
		base := path.Base(change.Path)
		// Git uses an ASCII case-insensitive pathspec in the C locale.
		if change.Change == "deleted" || len(base) != len(repositoryAttributeName) ||
			!strings.EqualFold(base, repositoryAttributeName) {
			continue
		}
		name := path.Join(repair.Prefix, change.Path)
		supported, err := supportedCommittedAttributeFile(ctx, repair.Repo, string(commit), name)
		if err != nil {
			return err
		}
		if !supported {
			return genhighbay.MakeUnprocessable(fmt.Errorf(
				"The repair commit changes %q. Highbay requires a regular attributes file with only supported GitHub Linguist labels",
				change.Path,
			))
		}
	}
	return nil
}

// isolatedCommitChanges classifies both sides of a rename as separate paths.
// Fast-forwarding this single-parent commit cannot hide intermediate changes.
// Every path must belong to the selected module. A directory with its own
// go.mod at base is a separate module: the selected module's tests may
// compile it through a local replace but never run its own tests, so the
// commit may import it but not change it.
func isolatedCommitChanges(
	ctx context.Context, repo, prefix string, base, commit genhighbay.RepositoryCommit,
) ([]*genhighbay.RepairFileChange, error) {
	raw, err := runGitRead(ctx, repo, "diff-tree", "--no-commit-id", "-r", "-z", "--name-status",
		"--no-renames", "--ignore-submodules=none", string(base), string(commit), "--")
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, genhighbay.MakeUnprocessable(errors.New("this commit changes no files"))
	}
	fields := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	if len(fields)%2 != 0 {
		return nil, errors.New("Git returned an incomplete list of changed files")
	}
	changes := make([]*genhighbay.RepairFileChange, 0, len(fields)/2)
	paths := make([]string, 0, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		name := fields[i+1]
		if prefix != "" {
			var ok bool
			name, ok = strings.CutPrefix(name, strings.TrimSuffix(prefix, "/")+"/")
			if !ok {
				return nil, genhighbay.MakeUnprocessable(fmt.Errorf("this commit changes %q outside the selected module", fields[i+1]))
			}
		}
		if !fs.ValidPath(name) || name == "." {
			return nil, errors.New("Git returned an invalid path for a changed file")
		}
		var change string
		switch fields[i] {
		case "A":
			change = "added"
		case "D":
			change = "deleted"
		case "M", "T":
			change = "modified"
		default:
			return nil, errors.New("Git returned an unknown file change")
		}
		if changesModuleBoundary(name, change) {
			return nil, genhighbay.MakeUnprocessable(fmt.Errorf("this commit cannot introduce or alter a module boundary at %q", name))
		}
		changes = append(changes, &genhighbay.RepairFileChange{
			Path: name, Change: change, Category: repairFileCategory(name),
		})
		paths = append(paths, name)
	}
	file, module, err := separateModulePath(ctx, repo, prefix, base, paths)
	if err != nil {
		return nil, err
	}
	if file != "" {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
			"this commit changes %q in the separate Go module at %q; change only the selected module", file, module))
	}
	return changes, nil
}

// reviewedCommitError gives the owner a way out of a saved review whose
// commit fails current scope rules. Git read failures can be retried.
func reviewedCommitError(err error) error {
	if expectedRequestRefusal(err) {
		return genhighbay.MakeUnprocessable(fmt.Errorf("%w; discard it and start again", err))
	}
	return err
}

// changesModuleBoundary reports whether adding or editing name would create or
// alter a module boundary: any go.work, or a go.mod other than the selected
// module's own. Go finds either file in any letter case on a case-insensitive
// disk, so the names match ignoring case. A check and an approval of a saved
// candidate apply the same rule. Deleting such a file is judged by
// separateModulePath, which sees the module the file belonged to.
func changesModuleBoundary(name, change string) bool {
	base := path.Base(name)
	return change != "deleted" &&
		(strings.EqualFold(base, "go.work") || (name != "go.mod" && strings.EqualFold(base, "go.mod")))
}

// separateModulePath returns the first module-relative path that lies in a
// separate Go module: below a directory with its own go.mod at base. The
// selected module's tests never run that module's tests, so a repair or
// cleanup may import it but never change it. The caller supplies validated
// paths from the commit, including when checking an earlier review.
func separateModulePath(
	ctx context.Context, repo, prefix string, base genhighbay.RepositoryCommit, paths []string,
) (file, module string, err error) {
	nested := false
	for _, name := range paths {
		if strings.Contains(name, "/") {
			nested = true
			break
		}
	}
	if !nested {
		return "", "", nil
	}
	roots, err := nestedModuleRoots(ctx, repo, prefix, base)
	if err != nil || len(roots) == 0 {
		return "", "", err
	}
	for _, name := range paths {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if root, found := roots[foldPath(dir)]; found {
				return name, root, nil
			}
		}
	}
	return "", "", nil
}

// nestedModuleRoots lists the directories below the selected module that hold
// their own go.mod file at commit. Go treats a directory as a module root when
// it can stat dir/go.mod as a file, so a file spelled Go.Mod counts on a
// case-insensitive volume and a directory named go.mod does not. The result is
// keyed by foldPath, so a changed path spelled in another letter case still
// finds the module such a volume would put it in. Git streams the module's
// file list and only manifest entries are kept.
func nestedModuleRoots(
	ctx context.Context, repo, prefix string, commit genhighbay.RepositoryCommit,
) (map[string]string, error) {
	module := strings.TrimSuffix(prefix, "/")
	roots := make(map[string]string)
	err := gitread.WalkTree(ctx, repo, string(commit), module, func(entry gitread.TreeEntry) {
		dir := path.Dir(entry.Path)
		if entry.Mode != "160000" && dir != "." && strings.EqualFold(path.Base(entry.Path), "go.mod") {
			roots[foldPath(dir)] = dir
		}
	})
	if err != nil {
		return nil, err
	}
	return roots, nil
}

// foldPath maps every spelling of a path that a case-insensitive,
// normalization-insensitive disk such as APFS treats as one path to a single
// key: canonical decomposition, so a precomposed é and e followed by a
// combining accent agree, then the simple case folding of strings.EqualFold.
func foldPath(name string) string {
	return strings.Map(func(r rune) rune {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			least = min(least, f)
		}
		return least
	}, norm.NFD.String(name))
}

// repairFileCategory is shared by the reviewed change list and selection of
// original test files. Conventional Go test fixtures include any testdata path.
func repairFileCategory(name string) string {
	for part := range strings.SplitSeq(name, "/") {
		if part == "testdata" {
			return "test"
		}
	}
	if strings.HasSuffix(name, "_test.go") {
		return "test"
	}
	if base := path.Base(name); base == "go.mod" || base == "go.sum" {
		return "manifest"
	}
	return "production"
}
