// The owner can read what a finished service's commits changed in the current
// build target: the paths between the commit the service started from and the
// commit Highbay checked, and one file's two versions with their comparison.
// Both reads use the project's objects, never a Builder's working copy, so a
// slot that has taken other work changes nothing they show.
package controlplane

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// serviceCommitRead is the checked service a read addresses: the commit it
// started from, its checked commit, and the comparison between them.
type serviceCommitRead struct {
	// base is the commit the service started from in this target.
	base string
	// commit is the service's checked commit.
	commit string
	// comparison reads the paths and files from base to commit.
	comparison committedFileComparison
}

// ListServiceCommitFiles returns a page of the paths a finished service's
// commits changed, from the commit it started from to its checked commit.
func (c *ControlPlane) ListServiceCommitFiles(
	ctx context.Context, p *genhighbay.ListServiceCommitFilesPayload,
) (*genhighbay.ServiceCommitFiles, error) {
	var page *genhighbay.ServiceCommitFiles
	err := c.readServiceCommits(ctx, string(p.TargetID), p.ServiceKey, "list", func(
		work context.Context, read serviceCommitRead,
	) error {
		var err error
		page, err = read.page(work, p.Query, p.Cursor)
		return err
	})
	return page, err
}

// GetServiceCommitFile opens one path from a finished service's listing. The
// listing's commit must still be the service's checked commit, so a recheck
// in between never shows a different version silently.
func (c *ControlPlane) GetServiceCommitFile(
	ctx context.Context, p *genhighbay.GetServiceCommitFilePayload,
) (*genhighbay.FileChangeDetail, error) {
	var detail *genhighbay.FileChangeDetail
	err := c.readServiceCommits(ctx, string(p.TargetID), p.ServiceKey, "open", func(
		work context.Context, read serviceCommitRead,
	) error {
		if string(p.Commit) != read.commit {
			return genhighbay.MakeConflict(errors.New(
				"Highbay checked a newer commit for this service. Reopen the list.",
			))
		}
		raw, err := base64.RawURLEncoding.Strict().DecodeString(string(p.File))
		name := string(raw)
		if err != nil || !validWorkingCopyPath(name) {
			return genhighbay.MakeUnprocessable(errors.New("Select a file from the service's list."))
		}
		change, changed, err := read.comparison.file(work, name)
		if err != nil {
			return err
		}
		if !changed {
			return genhighbay.MakeServiceCommitFileMissing(errors.New(
				"The service's commits don't change this file.",
			))
		}
		detail = &genhighbay.FileChangeDetail{Before: change.before, After: change.after, Patch: change.patch}
		return nil
	})
	return detail, err
}

// readServiceCommits shares the owner, service and commit checks for both
// operations. Commits never change, so the read needs no lock on a Builder's
// slot; the workspace lock keeps the project folder from switching meanwhile.
func (c *ControlPlane) readServiceCommits(
	ctx context.Context, targetID, service, action string,
	read func(context.Context, serviceCommitRead) error,
) error {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerUser || principal.ID != c.team.Owner {
		return genhighbay.MakeForbidden(errors.New("Only the project owner can read a service's commits."))
	}
	work, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.service_commit_files."+action)
	defer span.End()
	work, cancel := context.WithTimeout(work, layoutReadTimeout)
	defer cancel()
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	workspace := c.activeWorkspaceDir

	// Find the checked service, then confirm both of its commits still exist.
	commits, err := c.checkedServiceCommits(work, workspace, targetID, service)
	if err != nil {
		return err
	}
	if err := requireServiceCommits(work, workspace, service, commits); err != nil {
		if expectedRequestRefusal(err) {
			return err
		}
		return genhighbay.MakeUnavailable(recordBuildError(span, err, "find the service's commits"))
	}

	// Read the comparison between them.
	commits.comparison = committedFileComparison{
		repo: workspace, scratch: c.cards.dir, before: commits.base, after: commits.commit,
	}
	if err := read(work, commits); err != nil {
		if expectedRequestRefusal(err) {
			return err
		}
		return genhighbay.MakeUnavailable(recordBuildError(span, err, "read the service's commits"))
	}
	return nil
}

// checkedServiceCommits resolves the service's checked slice in the newest
// target. Highbay records a slice's checked commit and base generation
// together, including when it carries the slice into a new target, so the two
// always describe the same check.
func (c *ControlPlane) checkedServiceCommits(
	ctx context.Context, workspace, targetID, service string,
) (serviceCommitRead, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	build, _, err := c.buildAtTarget(ctx, workspace, targetID)
	if err != nil {
		return serviceCommitRead{}, err
	}
	idx := slices.IndexFunc(build.Slices, func(slice sliceAssignment) bool { return slice.ServiceKey == service })
	if idx < 0 {
		return serviceCommitRead{}, genhighbay.MakeNotFound(fmt.Errorf("This build has no service %q.", service))
	}
	slice := build.Slices[idx]
	if slice.State != "checked" {
		return serviceCommitRead{}, genhighbay.MakeServiceNotChecked(fmt.Errorf(
			"Highbay hasn't checked %s's commits in this build: its work is %s.", service, slice.State,
		))
	}
	base := build.BaseCommits[slice.BaseGeneration]
	if base == "" || slice.SliceCommit == "" {
		return serviceCommitRead{}, fmt.Errorf("the checked slice for %q has no base or checked commit", service)
	}
	return serviceCommitRead{base: base, commit: slice.SliceCommit}, nil
}

// requireServiceCommits refuses the read, naming each missing commit, when
// the repository no longer holds the commit the service started from or its
// checked commit.
func requireServiceCommits(ctx context.Context, workspace, service string, commits serviceCommitRead) error {
	commitFound, err := commitExists(ctx, workspace, commits.commit)
	if err != nil {
		return err
	}
	baseFound, err := commitExists(ctx, workspace, commits.base)
	if err != nil {
		return err
	}
	switch {
	case !commitFound && !baseFound:
		return genhighbay.MakeCommitUnavailable(fmt.Errorf(
			"The repository no longer holds %s's checked commit %s or the commit it started from, %s.",
			service, commits.commit[:12], commits.base[:12],
		))
	case !commitFound:
		return genhighbay.MakeCommitUnavailable(fmt.Errorf(
			"The repository no longer holds %s's checked commit %s.", service, commits.commit[:12],
		))
	case !baseFound:
		return genhighbay.MakeCommitUnavailable(fmt.Errorf(
			"The repository no longer holds the commit %s started from, %s.", service, commits.base[:12],
		))
	}
	return nil
}

// page lists the changed paths whose label or exact path contains the search.
func (read serviceCommitRead) page(
	ctx context.Context, query, cursor *string,
) (*genhighbay.ServiceCommitFiles, error) {
	search, err := newPathSearch(read.base+"\x00"+read.commit, query, cursor)
	if err != nil {
		return nil, err
	}
	page := &genhighbay.ServiceCommitFiles{
		Base: genhighbay.RepositoryCommit(read.base), Commit: genhighbay.RepositoryCommit(read.commit),
		Files: []*genhighbay.ServiceCommitFile{},
	}
	err = read.comparison.visitPaths(ctx, func(change committedFileChange) bool {
		name := workingCopyDisplayName(change.path)
		if !search.matches(change.path, name) {
			return true
		}
		page.Total++
		if search.onPage(page.Total, len(page.Files)) {
			page.Files = append(page.Files, &genhighbay.ServiceCommitFile{
				Key: gitPathKey(change.path), Name: name, Status: string(change.status),
			})
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	page.NextCursor = search.next(page.Total, len(page.Files))
	return page, nil
}
