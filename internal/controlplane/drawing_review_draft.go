// This file gives a drawing review its own editable source from the commit the
// owner accepted. It never reads or updates the ordinary Architect draft.
package controlplane

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/renameat"
)

// drawingReviewRefreshTarget binds an evaluation to the repair's own change.
type drawingReviewRefreshTarget string

// drawingReviewDraft identifies the original commit and the active writable
// source. A completed Design request can supply the next source for a repair.
type drawingReviewDraft struct {
	// folder is the existing or reserved source directory for this review.
	folder string
	// project is the approved starting commit in the user project.
	project string
	// designCommit selects the evaluated design saved from that commit.
	designCommit string
}

// drawingReviewDraftName is stored under the brief that owns the drawing review.
const drawingReviewDraftName = "drawing-review-draft"

// assignedStoryTarget identifies a drawing review independently of a Design update.
func (drawingReviewRefreshTarget) assignedStoryTarget() {}

// RefreshDrawingReview evaluates this review's Architect draft. Replaying the
// call reads the same operation while its source is unchanged.
func (c *ControlPlane) RefreshDrawingReview(
	ctx context.Context, p *genhighbay.RefreshDrawingReviewPayload,
) (*genhighbay.StoryRefresh, error) {
	return c.refreshStory(ctx, drawingReviewRefreshTarget(p.ChangeID))
}

// drawingReviewRefreshStates makes a running or failed evaluation visible to
// Work's version polling even when the review proposal itself did not change.
func (c *ControlPlane) drawingReviewRefreshStates(owner string) map[string]string {
	dir, device, inode := c.currentWorkspaceTarget()
	c.storyRefreshMu.Lock()
	defer c.storyRefreshMu.Unlock()
	var states map[string]string
	for key, op := range c.storyRefreshes {
		target, scoped := key.source.(drawingReviewRefreshTarget)
		if !scoped || key.owner != owner || key.workspaceDir != dir ||
			key.workspaceDev != device || key.workspaceIno != inode {
			continue
		}
		if states == nil {
			states = make(map[string]string)
		}
		states[string(target)] = op.state
	}
	return states
}

// drawingReviewDraftFor reauthorizes the owner, the current feature holding
// the repair, the named checkout and the absence of a landing. Its editable
// source is separate from the committed baseline. The caller holds c.mu.
func (c *ControlPlane) drawingReviewDraftFor(
	ctx context.Context, owner, changeID string,
) (drawingReviewDraft, error) {
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return drawingReviewDraft{}, architectureRepairUnavailable()
	}
	if !found || brief.Owner != owner || brief.ArchitectureRepairFor == "" {
		return drawingReviewDraft{}, genhighbay.MakeNotFound(errors.New("there is no separate drawing review for this change"))
	}
	feature, repair, err := c.cards.openArchitectureRepairForBrief(brief)
	if err != nil {
		return drawingReviewDraft{}, architectureRepairUnavailable()
	}
	if repair == nil {
		return drawingReviewDraft{}, genhighbay.MakeConflict(errors.New("this drawing review is closed; open the original feature to see its next step"))
	}
	builds, err := c.cards.loadProjectBuilds()
	if err != nil {
		return drawingReviewDraft{}, architectureRepairUnavailable()
	}
	landing, err := builds.architectureRepairLanding(*repair)
	if err != nil {
		return drawingReviewDraft{}, err
	}
	if landing != nil || architectureRepairMergePending(builds.Current, changeID) {
		return drawingReviewDraft{}, genhighbay.MakeConflict(errors.New("the drawing review is landing or has landed; open the original feature to see its next step"))
	}
	revision := feature.latest()
	if _, err := c.requireArchitectureRepairCheckout(ctx, revision.architectureReview.Target, repair.Branch, repair.StartingCommit); err != nil {
		return drawingReviewDraft{}, err
	}
	if revision.baselineDesignCommit == "" {
		return drawingReviewDraft{}, architectureRepairUnavailable()
	}
	draft := drawingReviewDraft{
		folder:       filepath.Join(c.cards.dir, briefsDirectory, briefDirectoryName(changeID), drawingReviewDraftName),
		project:      string(repair.StartingCommit),
		designCommit: revision.baselineDesignCommit,
	}
	record, proposed, err := c.cards.loadWorkflow(changeID)
	if err != nil {
		return drawingReviewDraft{}, architectureRepairUnavailable()
	}
	if proposed {
		// A saved assigned edit becomes the repair's working source. Keep the
		// earlier source so edits made there while it was being reviewed survive.
		for _, update := range slices.Backward(record.designUpdates) {
			applied, ok := update.Item.Status.AsApplied()
			if ok && designUpdateApplyWith(record, update, true) == designUpdateAssignedRefresh &&
				(applied.RequestRevision == record.latest().card.RequestRevision ||
					slices.Contains(record.revisionOrder, applied.RequestRevision)) {
				input := c.cards.designUpdateInputPath(changeID, update.Item.UpdateID, update.AppliedFrom)
				draft.folder = filepath.Join(input, "source")
				break
			}
		}
	}
	return draft, nil
}

// prepareDrawingReviewDraft makes the committed design writable for its
// Architect once. A replay returns the existing folder and preserves edits.
func (c *ControlPlane) prepareDrawingReviewDraft(
	ctx context.Context, owner, changeID string,
) (_ string, retErr error) {
	c.mu.RLock()
	draft, err := c.drawingReviewDraftFor(ctx, owner, changeID)
	c.mu.RUnlock()
	if err != nil {
		return "", err
	}
	root, err := c.cards.openDrawingReviewDraft(draft.folder)
	if err == nil {
		return root.Name(), root.Close()
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", architectureRepairUnavailable()
	}
	if filepath.Base(draft.folder) != drawingReviewDraftName {
		return "", genhighbay.MakeConflict(errors.New("the saved drawing review's working source is missing; restore its folder before editing"))
	}

	files, entryDir, err := c.cards.readDesignCommit(ctx, draft.designCommit)
	if err != nil {
		return "", architectureRepairUnavailable()
	}
	stage, err := os.MkdirTemp(filepath.Dir(draft.folder), ".drawing-review-draft-")
	if err != nil {
		return "", architectureRepairUnavailable()
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(stage)) }()
	root, err = os.OpenRoot(stage)
	if err != nil {
		return "", architectureRepairUnavailable()
	}
	err = errors.Join(c.cards.writeAssignedDesign(ctx, root, draft.designCommit, entryDir, files, files), root.Close())
	if err != nil {
		return "", architectureRepairUnavailable()
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	current, err := c.drawingReviewDraftFor(ctx, owner, changeID)
	if err != nil {
		return "", err
	}
	if current != draft {
		return "", genhighbay.MakeConflict(errors.New("the drawing review source changed; open its brief again"))
	}
	root, err = c.cards.openDrawingReviewDraft(draft.folder)
	if err == nil {
		return root.Name(), root.Close()
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", architectureRepairUnavailable()
	}
	parent, err := os.Open(filepath.Dir(draft.folder))
	if err != nil {
		return "", architectureRepairUnavailable()
	}
	defer func() { retErr = errors.Join(retErr, parent.Close()) }()
	if err := renameat.NoReplace(int(parent.Fd()), filepath.Base(stage), int(parent.Fd()), filepath.Base(draft.folder)); err != nil {
		return "", architectureRepairUnavailable()
	}
	if err := parent.Sync(); err != nil {
		return "", architectureRepairUnavailable()
	}
	return draft.folder, nil
}

// openDrawingReviewDraft opens a folder within the card store. The server
// never accepts a source path from an agent or browser.
func (s *cardStore) openDrawingReviewDraft(folder string) (*os.Root, error) {
	relative, err := filepath.Rel(s.dir, folder)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	draft, err := openDraftFolder(root, relative)
	closeErr := root.Close()
	if err == nil && closeErr != nil {
		return nil, errors.Join(closeErr, draft.Close())
	}
	return draft, errors.Join(err, closeErr)
}

// openAssignedStorySource checks the explicit assignment and returns only its
// input and provenance. A drawing review has no unmerged predecessor.
func (c *ControlPlane) openAssignedStorySource(
	ctx context.Context, key storyRefreshKey,
) (assignedStoryInput, error) {
	switch target := key.source.(type) {
	case designUpdateRefreshTarget:
		brief, _, err := c.cards.loadBrief(target.changeID)
		if err != nil {
			return assignedStoryInput{}, err
		}
		if brief.ArchitectureRepairFor != "" {
			if _, err := c.drawingReviewDraftFor(ctx, key.owner, target.changeID); err != nil {
				return assignedStoryInput{}, err
			}
		}
		return c.assignedStorySource(key.owner, target, brief.ArchitectureRepairFor != "")
	case drawingReviewRefreshTarget:
		draft, err := c.drawingReviewDraftFor(ctx, key.owner, string(target))
		if err != nil {
			return assignedStoryInput{}, err
		}
		source, err := c.cards.openDrawingReviewDraft(draft.folder)
		if errors.Is(err, fs.ErrNotExist) {
			return assignedStoryInput{}, genhighbay.MakeConflict(errors.New("open the drawing review brief to prepare its draft, then refresh it"))
		}
		if err != nil {
			return assignedStoryInput{}, architectureRepairUnavailable()
		}
		basis := &madeFromSnapshot{Start: madeFromStart{
			Write: 1, ProjectCommit: draft.project,
		}}
		return assignedStoryInput{
			folder: source, basis: basis, baseline: draft.designCommit, drawingReview: true,
		}, nil
	default:
		return assignedStoryInput{}, errors.New("assigned Story refresh has no source")
	}
}
