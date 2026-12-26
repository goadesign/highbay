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
	"github.com/goadesign/highbay/internal/repoclass"
)

// designUpdateRefreshTarget identifies the assignment selected by the caller.
type designUpdateRefreshTarget struct {
	changeID string
	updateID string
	revision string
}

// designUpdateRefreshWitness identifies the succeeded operation that can
// publish an assigned result while the same source still belongs to it.
type designUpdateRefreshWitness struct {
	key    storyRefreshKey
	opID   string
	source os.FileInfo
}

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
	owner string, target designUpdateRefreshTarget,
) (*os.Root, *madeFromSnapshot, []changeRevision, error) {
	record, err := c.ownedCardWorkflow(owner, target.changeID)
	if err != nil {
		return nil, nil, nil, err
	}
	current := record.latest()
	update := record.firstUnfinishedDesignUpdate()
	if update == nil || update.Item.UpdateID != target.updateID ||
		update.Item.Input.Kind() != genhighbay.DesignUpdateEditKindChangeRequest ||
		update.Item.Status.Kind() != genhighbay.DesignUpdateStateKindApplying ||
		update.AppliedFrom != target.revision || current.card.RequestRevision != target.revision {
		return nil, nil, nil, genhighbay.MakeConflict(errors.New(
			"this Design change request is no longer assigned to that proposal. Call take_design_update for the current proposal",
		))
	}
	path := c.cards.designUpdateInputPath(target.changeID, target.updateID, target.revision)
	root, err := os.OpenRoot(c.cards.dir)
	if err != nil {
		return nil, nil, nil, err
	}
	source, err := root.OpenRoot(filepath.Join(designUpdateInputs, filepath.Base(path), "source"))
	closeErr := root.Close()
	if errors.Is(err, fs.ErrNotExist) && closeErr == nil {
		return nil, nil, nil, genhighbay.MakeConflict(errors.New("the assigned source folder is no longer available; take the current Design update again"))
	}
	if err = errors.Join(err, closeErr); err != nil {
		if source != nil {
			err = errors.Join(err, source.Close())
		}
		return nil, nil, nil, err
	}
	return source, cloneMadeFromSnapshot(current.madeFrom), changeRevisions(current.card.BasedOn), nil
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
	c.mu.RLock()
	source, basis, _, err := c.assignedStorySource(key.owner, key.update)
	c.mu.RUnlock()
	if err != nil {
		return storySourceSnapshot{}, nil, err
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
	entryDir := repoclass.StandardDesignDir
	if commit := basis.Start.ProjectCommit; commit != "" {
		repo, prefix, _, err := currentProjectCommit(ctx, key.workspaceDir)
		if err != nil {
			return storySourceSnapshot{}, nil, errors.Join(err, source.Close())
		}
		entryDir, err = draftEntryAt(ctx, repo, prefix, commit)
		if err != nil {
			return storySourceSnapshot{}, nil, errors.Join(err, source.Close())
		}
	}
	files, prepared, err := c.cards.readStorySource(ctx, source.Name(), source, entryDir)
	if err != nil {
		return storySourceSnapshot{}, nil, errors.Join(err, source.Close())
	}
	return storySourceSnapshot{files: files, saved: list, prepared: prepared, entryDir: entryDir}, source, nil
}

// assignedStoryOrder rejects a retired or replaced source and keeps the
// predecessor references from the proposal that supplied the assignment.
// The caller holds the card lock through operation admission or saving.
func (c *ControlPlane) assignedStoryOrder(
	key storyRefreshKey, identity os.FileInfo,
) (_ []draftDesignRevision, retErr error) {
	source, _, predecessors, err := c.assignedStorySource(key.owner, key.update)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, source.Close()) }()
	info, err := source.Stat(".")
	if err != nil {
		return nil, err
	}
	if !os.SameFile(identity, info) {
		return nil, genhighbay.MakeConflict(errors.New("the assigned source folder changed; check the current Design update again"))
	}
	order := make([]draftDesignRevision, 0, len(predecessors))
	for _, predecessor := range predecessors {
		order = append(order, draftDesignRevision{Ref: predecessor, InDraft: true})
	}
	return order, nil
}

// verifyAssignedStoryRefresh rechecks the exact operation and assignment at
// revision save. The caller holds the card lock.
func (c *ControlPlane) verifyAssignedStoryRefresh(witness *designUpdateRefreshWitness) error {
	if _, err := c.assignedStoryOrder(witness.key, witness.source); err != nil {
		return err
	}
	c.storyRefreshMu.Lock()
	defer c.storyRefreshMu.Unlock()
	op := c.storyRefreshes[witness.key]
	if op == nil || op.id != witness.opID || op.state != storyRefreshStateSucceeded {
		return genhighbay.MakeConflict(errors.New("the assigned evaluation changed; check the current Design update again"))
	}
	return nil
}

// retireAssignedStoryRefresh cancels evaluation when the saved change request
// leaves its assignment and releases its in-memory result.
func (c *ControlPlane) retireAssignedStoryRefresh(target designUpdateRefreshTarget) {
	c.storyRefreshMu.Lock()
	defer c.storyRefreshMu.Unlock()
	for key, op := range c.storyRefreshes {
		if key.update == target {
			delete(c.storyRefreshes, key)
			if op.cancel != nil {
				op.cancel()
			}
		}
	}
}
