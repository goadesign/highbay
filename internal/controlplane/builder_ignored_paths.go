// This file lists path labels for ignored obstructions in a worker's copy.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testwriter"
)

// ListBuildIgnoredCollisionPaths reads a page of paths the owner can move out
// of the working copy. It changes neither the saved observation nor the
// worker's unread assignment. It does not grant access to any file content.
func (c *ControlPlane) ListBuildIgnoredCollisionPaths(
	ctx context.Context, p *genhighbay.ListBuildIgnoredCollisionPathsPayload,
) (*genhighbay.IgnoredCollisionPage, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != CallerUser || principal.ID != c.team.Owner {
		return nil, genhighbay.MakeForbidden(errors.New("Only the project owner can read the ignored paths in a working copy review."))
	}
	work, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.ignored_collision_paths.list")
	defer span.End()
	work, cancel := context.WithTimeout(work, layoutReadTimeout)
	defer cancel()
	// The list's own control reads the first page again after a failure.
	const reopen = "Check that the folder is accessible, then select Reopen current paths."
	var page *genhighbay.IgnoredCollisionPage
	found, err := c.withWorkingCopyReview(work, string(p.TargetID), string(p.ReviewID),
		func(workspace string, build buildFile, review selectedCopyReview) error {
			copy, facts, err := openWorkingCopyForReview(work, workspace, review)
			if err != nil {
				return workingCopyReadFailure(span, review.workerName(), review.role().Folder, reopen, err)
			}
			var collisions testwriter.SliceJoinCollisions
			if review.Advance != nil {
				paths, current, readErr := review.ignoredAdvancePaths(work, copy, facts)
				if readErr == nil && !current {
					return genhighbay.MakeConflict(errors.New("The working copy or its proposed update changed. Use Check again to let Highbay check the next update."))
				}
				collisions = testwriter.SliceJoinCollisions{
					Head: string(review.Evidence.Commit), Destination: review.Advance.Result, Paths: paths,
				}
				err = readErr
			} else {
				destination, _ := build.builderCopyDestination(review.builder.Slot)
				if facts.Detached || facts.Branch != destination.branch {
					collisions, err = copy.SliceJoinConflicts(work, destination.branch, destination.joinBase)
				} else {
					collisions.Head, err = copy.Head(work)
				}
			}
			if err != nil {
				return workingCopyReadFailure(span, review.workerName(), review.role().Folder, reopen, err)
			}
			page, err = ignoredCollisionPage(*review.workingCopyReview, collisions, p.Cursor)
			if err != nil {
				return err
			}
			c.mu.RLock()
			defer c.mu.RUnlock()
			current, _, err := c.buildAtTarget(work, workspace, string(p.TargetID))
			if err != nil {
				return err
			}
			if !current.targetSetupAcceptsWork() {
				return genhighbay.MakeConflict(errors.New("The build target is not ready. Reopen the working copy review when setup finishes."))
			}
			latest, ok := current.copyReviewByID(string(p.ReviewID))
			if !ok || latest.Resumed || latest.role() != review.role() ||
				(latest.builder != nil && latest.builder.Handle != review.builder.Handle) ||
				latest.Evidence.ObservedAt != review.Evidence.ObservedAt {
				return genhighbay.MakeConflict(errors.New("The working copy review changed. Reopen the list."))
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, genhighbay.MakeNotFound(errors.New("The working copy review is no longer open."))
	}
	return page, nil
}

// ignoredCollisionPage binds continuation to this review, commit pair and
// exact raw path list. A change requires opening the live list again.
func ignoredCollisionPage(
	review workingCopyReview, collisions testwriter.SliceJoinCollisions, cursor *string,
) (*genhighbay.IgnoredCollisionPage, error) {
	scope := sha256.New()
	fmt.Fprintf(scope, "%s\x00%s\x00%s\x00%s\x00", review.TargetID, review.Evidence.ID,
		collisions.Head, collisions.Destination)
	for _, path := range collisions.Paths {
		fmt.Fprintf(scope, "%s\x00", path)
	}
	search, err := newPathSearch(hex.EncodeToString(scope.Sum(nil)), nil, cursor)
	if err != nil {
		return nil, err
	}
	total := len(collisions.Paths)
	page := &genhighbay.IgnoredCollisionPage{Paths: make([]string, 0, min(total, filePageSize)), Total: total}
	for i, path := range collisions.Paths {
		if search.onPage(i+1, len(page.Paths)) {
			page.Paths = append(page.Paths, workingCopyDisplayName(path))
		}
	}
	page.NextCursor = search.next(total, len(page.Paths))
	return page, nil
}
