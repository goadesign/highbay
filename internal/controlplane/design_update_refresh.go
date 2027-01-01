// This file admits a design evaluation using an Architect's assigned change
// request directory and pins its identity to the current proposal.
package controlplane

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/repoclass"
)

// assignedStoryTarget is a comparable identity for one authorized editable source.
type assignedStoryTarget interface {
	assignedStoryTarget()
}

// designUpdateRefreshTarget identifies the assignment selected by the caller.
type designUpdateRefreshTarget struct {
	changeID string
	updateID string
	revision string
}

// assignedStoryRefreshWitness identifies the succeeded operation that can
// publish an assigned result while the same source still belongs to it.
type assignedStoryRefreshWitness struct {
	key    storyRefreshKey
	opID   string
	source os.FileInfo
}

// assignedStoryInput contains an authorized directory and its saved starting
// point. A drawing review reads its initial versions from the accepted design.
type assignedStoryInput struct {
	// drawingReview identifies assignments owned by the separate repair.
	drawingReview bool
	folder        *os.Root
	basis         *madeFromSnapshot
	predecessors  []changeRevision
	baseline      string
}

// assignedStoryTarget distinguishes a taken Design update from other editable sources.
func (designUpdateRefreshTarget) assignedStoryTarget() {}

// RefreshDesignUpdate evaluates the edited source for a taken change request.
// The caller can replay the request to read an evaluation still running.
func (c *ControlPlane) RefreshDesignUpdate(
	ctx context.Context, p *genhighbay.RefreshDesignUpdatePayload,
) (*genhighbay.StoryRefresh, error) {
	return c.refreshStory(ctx, designUpdateRefreshTarget{
		changeID: p.ChangeID, updateID: p.UpdateID, revision: p.RequestRevision,
	})
}

// assignedStorySource opens the current request's source while its saved
// assignment is held. The caller closes the directory after reading it.
// The card lock is held by the caller.
func (c *ControlPlane) assignedStorySource(
	owner string, target designUpdateRefreshTarget, drawingReview bool,
) (assignedStoryInput, error) {
	record, err := c.ownedCardWorkflow(owner, target.changeID)
	if err != nil {
		return assignedStoryInput{}, err
	}
	current := record.latest()
	update := record.firstUnfinishedDesignUpdate()
	if update == nil || update.Item.UpdateID != target.updateID ||
		update.legacyOverlapApplying() ||
		designUpdateApplyWith(record, *update, drawingReview) != designUpdateAssignedRefresh ||
		update.Item.Status.Kind() != genhighbay.DesignUpdateStateKindApplying ||
		update.AppliedFrom != target.revision || current.card.RequestRevision != target.revision {
		return assignedStoryInput{}, genhighbay.MakeConflict(errors.New(
			"this Design change request is no longer assigned to that proposal. Call take_design_update for the current proposal",
		))
	}
	basis := cloneMadeFromSnapshot(current.madeFrom)
	predecessors := changeRevisions(current.card.BasedOn)
	if refresh, ok := update.Item.Input.AsProjectRefresh(); ok {
		currentPredecessors, err := c.proposalRefreshPredecessors(record)
		if err != nil {
			return assignedStoryInput{}, err
		}
		if err := currentPredecessors.require(refresh.Source); err != nil {
			return assignedStoryInput{}, err
		}
		predecessors = currentPredecessors.basis
		basis = &madeFromSnapshot{Start: madeFromStart{
			Write: 1, ProjectCommit: string(refresh.Source.ProjectCommit), Origin: projectRefreshOrigin,
		}}
	}
	path := c.cards.designUpdateInputPath(target.changeID, target.updateID, target.revision)
	root, err := os.OpenRoot(c.cards.dir)
	if err != nil {
		return assignedStoryInput{}, err
	}
	source, err := root.OpenRoot(filepath.Join(designUpdateInputs, filepath.Base(path), "source"))
	closeErr := root.Close()
	if errors.Is(err, fs.ErrNotExist) && closeErr == nil {
		return assignedStoryInput{}, genhighbay.MakeConflict(errors.New("the assigned source folder is no longer available; take the current Design update again"))
	}
	if err = errors.Join(err, closeErr); err != nil {
		if source != nil {
			err = errors.Join(err, source.Close())
		}
		return assignedStoryInput{}, err
	}
	return assignedStoryInput{
		folder: source, basis: basis, drawingReview: drawingReview,
		predecessors: predecessors,
	}, nil
}

// requireChangedDesignRequestSource compares the evaluated files to the
// revision that supplied the assignment before ReviseChange writes anything.
// A change to the authored wording or a saved asset still changes that source.
func (c *ControlPlane) requireChangedDesignRequestSource(
	ctx context.Context, baseCommit string, result refreshedSnapshot,
) error {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	if result.prepared.tree != "" {
		repo := filepath.Join(c.cards.dir, designRepoName)
		tree, err := runGitRead(ctx, repo, "rev-parse", "--verify", baseCommit+"^{tree}")
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(tree)) != result.prepared.tree {
			return nil
		}
	} else {
		files, _, err := c.cards.readDesignCommit(ctx, baseCommit)
		if err != nil || !maps.Equal(files, result.files) {
			return err
		}
		// Refresh prepares a tree when the source still includes the suite.
		// Removing it changes the source even if the authored files match.
		suite, err := c.cards.readDraftSuiteCommit(ctx, baseCommit)
		if err != nil || len(suite) > 0 {
			return err
		}
	}
	return genhighbay.MakeUnprocessable(errors.New(
		"the evaluated source has no changes from the assigned proposal. Edit input_directory and call refresh_design_update again, " +
			"or call report_design_update_attention with cannot_apply to let the person decide",
	))
}

// readAssignedStorySnapshot captures the assigned input without opening or
// changing the ordinary design draft. The open directory stays alive until
// the evaluator admission rechecks its identity.
func (c *ControlPlane) readAssignedStorySnapshot(
	ctx context.Context, key storyRefreshKey,
) (storySourceSnapshot, *os.Root, error) {
	c.workspaceMu.RLock()
	c.mu.RLock()
	input, err := c.openAssignedStorySource(ctx, key)
	c.mu.RUnlock()
	c.workspaceMu.RUnlock()
	if err != nil {
		return storySourceSnapshot{}, nil, err
	}
	source, basis := input.folder, input.basis
	entryDir := repoclass.StandardDesignDir
	if commit := basis.reviewedProjectCommit(); commit != "" {
		project := draftWorkspace{directory: key.workspaceDir, started: commit}
		selected, entry, files, err := project.committedDesign(ctx)
		if err != nil {
			return storySourceSnapshot{}, nil, errors.Join(err, source.Close())
		}
		entryDir = entry
		basis.Start.FolderVersions = make(map[string]string, len(files))
		for name := range files {
			basis.Start.FolderVersions[name] = designFileVersion(files, name)
		}
		projectFiles := gitread.NewModuleSource(ctx, selected.repo, selected.prefix, commit)
		basis.Embedded, err = embeddedDesignHashes(ctx, files, projectFiles, entryDir)
		if err = errors.Join(err, projectFiles.Close()); err != nil {
			return storySourceSnapshot{}, nil, errors.Join(err, source.Close())
		}
	} else if input.baseline != "" {
		files, entry, err := c.cards.readAuthoredDesignInputs(ctx, input.baseline)
		if err != nil {
			return storySourceSnapshot{}, nil, errors.Join(architectureRepairUnavailable(), source.Close())
		}
		entryDir = entry
		files = draftDesignFiles(files, entryDir)
		basis.Start.FolderVersions = make(map[string]string, len(files))
		for file := range files {
			basis.Start.FolderVersions[file] = designFileVersion(files, file)
		}
	} else if commit := basis.Start.ProjectCommit; commit != "" {
		repo, prefix, _, err := currentProjectCommit(ctx, key.workspaceDir)
		if err != nil {
			return storySourceSnapshot{}, nil, errors.Join(err, source.Close())
		}
		entryDir, err = draftEntryAt(ctx, repo, prefix, commit)
		if err != nil {
			return storySourceSnapshot{}, nil, errors.Join(err, source.Close())
		}
	}
	list := madeFromRecord{
		Write: basis.Start.Write, Start: basis.Start, ProjectCommit: basis.ProjectCommit,
		Entries: basis.Entries, Embedded: basis.Embedded,
	}
	for _, entries := range list.Entries {
		for _, version := range entries {
			list.Write = max(list.Write, version.Entered)
		}
	}
	files, prepared, err := c.cards.readStorySource(ctx, source.Name(), source, entryDir)
	if err != nil {
		return storySourceSnapshot{}, nil, errors.Join(err, source.Close())
	}
	return storySourceSnapshot{
		files: files, saved: list, prepared: prepared, entryDir: entryDir, drawingReview: input.drawingReview,
	}, source, nil
}

// assignedStoryOrder rejects a retired or replaced source and keeps the
// predecessor references from the proposal that supplied the assignment.
// The caller holds the card lock through operation admission or saving.
func (c *ControlPlane) assignedStoryOrder(
	ctx context.Context, key storyRefreshKey, identity os.FileInfo,
) (_ []draftDesignRevision, retErr error) {
	input, err := c.openAssignedStorySource(ctx, key)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, input.folder.Close()) }()
	info, err := input.folder.Stat(".")
	if err != nil {
		return nil, err
	}
	if !os.SameFile(identity, info) {
		return nil, genhighbay.MakeConflict(errors.New("the assigned source folder changed; refresh the current assignment again"))
	}
	order := make([]draftDesignRevision, 0, len(input.predecessors))
	for _, predecessor := range input.predecessors {
		order = append(order, draftDesignRevision{Ref: predecessor, InDraft: true})
	}
	return order, nil
}

// verifyAssignedStoryRefresh rechecks the exact operation and assignment at
// revision save. The caller holds the card lock.
func (c *ControlPlane) verifyAssignedStoryRefresh(
	ctx context.Context, witness *assignedStoryRefreshWitness,
) error {
	if _, err := c.assignedStoryOrder(ctx, witness.key, witness.source); err != nil {
		return err
	}
	c.storyRefreshMu.Lock()
	defer c.storyRefreshMu.Unlock()
	op := c.storyRefreshes[witness.key]
	if op == nil || op.id != witness.opID || op.state != storyRefreshStateSucceeded {
		if _, drawing := witness.key.source.(drawingReviewRefreshTarget); drawing {
			return genhighbay.MakeConflict(errors.New("the drawing review evaluation changed; call refresh_drawing_review again"))
		}
		return genhighbay.MakeConflict(errors.New("the assigned evaluation changed; check the current Design update again"))
	}
	return nil
}

// retireAssignedStoryRefresh cancels evaluation when the saved change request
// leaves its assignment and releases its in-memory result.
func (c *ControlPlane) retireAssignedStoryRefresh(target designUpdateRefreshTarget) {
	c.retireStoryRefreshes(func(source assignedStoryTarget) bool { return source == target })
}

// retireDrawingReviewRefresh closes the review's evaluations without removing
// the Architect's unpublished edits or affecting another editable source.
func (c *ControlPlane) retireDrawingReviewRefresh(changeID string) {
	c.retireStoryRefreshes(func(source assignedStoryTarget) bool {
		switch target := source.(type) {
		case drawingReviewRefreshTarget:
			return string(target) == changeID
		case designUpdateRefreshTarget:
			return target.changeID == changeID
		default:
			return false
		}
	})
}

// retireStoryRefreshes releases selected operation slots and cancels their work.
func (c *ControlPlane) retireStoryRefreshes(owns func(assignedStoryTarget) bool) {
	c.storyRefreshMu.Lock()
	defer c.storyRefreshMu.Unlock()
	for key, op := range c.storyRefreshes {
		if owns(key.source) {
			delete(c.storyRefreshes, key)
			if op.cancel != nil {
				op.cancel()
			}
		}
	}
}
