// This file verifies and prepares Git trees for one isolated repair attempt.
package controlplane

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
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
		"--no-renames", string(base), string(commit), "--")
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
// cleanup may import it but never change it. Approval applies the same rule to
// the candidate's saved paths, so the approval control and action always agree;
// a saved list that is empty or holds a path that is not a valid
// module-relative path fails the check before any Git query.
func separateModulePath(
	ctx context.Context, repo, prefix string, base genhighbay.RepositoryCommit, paths []string,
) (file, module string, err error) {
	if len(paths) == 0 {
		return "", "", genhighbay.MakeUnprocessable(errors.New("the candidate lists no changed files; discard it and start again"))
	}
	nested := false
	for _, name := range paths {
		if !fs.ValidPath(name) || name == "." {
			return "", "", genhighbay.MakeUnprocessable(fmt.Errorf(
				"the candidate lists %q, which is not a path in the selected module; discard it and start again", name))
		}
		nested = nested || path.Dir(name) != "."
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
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	module := strings.TrimSuffix(prefix, "/")
	args := []string{"ls-tree", "-r", "-z", "--full-tree", string(commit)}
	if module != "" {
		args = append(args, "--", module+"/")
	}
	cmd := gitread.Command(work, repo, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr := &cappedBuffer{limit: gitReadMaxStderr}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	roots, readErr := readNestedManifests(bufio.NewReader(stdout), module)
	if readErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	switch {
	case ctx.Err() != nil:
		return nil, fmt.Errorf("list module files: %w", ctx.Err())
	case readErr != nil:
		return nil, readErr
	case waitErr != nil:
		return nil, fmt.Errorf("list module files: %w: %s", waitErr, stderr.buf.String())
	}
	return roots, nil
}

// readNestedManifests reads `git ls-tree -r -z` entries one at a time and
// keeps each file named go.mod, in any letter case, below the module root.
func readNestedManifests(entries *bufio.Reader, module string) (map[string]string, error) {
	roots := make(map[string]string)
	for {
		entry, err := entries.ReadString(0)
		if err == io.EOF && entry == "" {
			return roots, nil
		}
		if err != nil {
			return nil, errors.New("Git returned an incomplete list of module files")
		}
		meta, name, found := strings.Cut(strings.TrimSuffix(entry, "\x00"), "\t")
		fields := strings.Fields(meta)
		if module != "" && found {
			name, found = strings.CutPrefix(name, module+"/")
		}
		if !found || len(fields) != 3 {
			return nil, errors.New("Git returned an invalid module file entry")
		}
		if dir := path.Dir(name); fields[1] == "blob" && dir != "." && strings.EqualFold(path.Base(name), "go.mod") {
			roots[foldPath(dir)] = dir
		}
	}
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
