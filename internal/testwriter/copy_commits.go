// This file reports how a registered copy's checked-out commit relates to the
// branch and base commit of the assignment that holds it.
package testwriter

import (
	"context"
	"fmt"
	"strings"
)

// CopyCommits is one read of a copy's HEAD, its checked-out branch and its
// ancestry from an assignment's base commit.
type CopyCommits struct {
	// Head is the full object name of the checked-out commit.
	Head string
	// Branch is the checked-out branch's raw name, without refs/heads/. It is
	// empty when Detached is true.
	Branch string
	// Detached reports that HEAD is not a symbolic ref.
	Detached bool
	// BaseFound reports that the repository has the base commit.
	BaseFound bool
	// ContainsBase reports that Head contains the base commit. It is false
	// when BaseFound is false.
	ContainsBase bool
}

// Commits reads HEAD, the checked-out branch and whether HEAD contains base,
// through the registered Git directory, so the copy's own .git is never read.
func (w WorkingCopy) Commits(ctx context.Context, base string) (CopyCommits, error) {
	if err := w.opened(); err != nil {
		return CopyCommits{}, err
	}
	var commits CopyCommits
	ref, err := w.git(ctx, w.dir, nil, "symbolic-ref", "--quiet", "HEAD")
	switch {
	case err == nil:
		commits.Branch = strings.TrimPrefix(ref, "refs/heads/")
	case exitCode(err) == 1:
		commits.Detached = true
	default:
		return CopyCommits{}, fmt.Errorf("read the working copy's branch: %w", err)
	}
	if commits.Head, err = w.requireCommit(ctx, "HEAD"); err != nil {
		return CopyCommits{}, err
	}
	if _, commits.BaseFound, err = w.lookupCommit(ctx, base); err != nil || !commits.BaseFound {
		return commits, err
	}
	_, err = w.git(ctx, w.dir, nil, "merge-base", "--is-ancestor", base, commits.Head)
	switch {
	case err == nil:
		commits.ContainsBase = true
	case exitCode(err) != 1:
		return CopyCommits{}, fmt.Errorf("check that the working copy contains its base: %w", err)
	}
	return commits, nil
}
