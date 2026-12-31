// This file combines committed project changes with the proposal's private edits.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/goadesign/highbay/internal/gitread"
)

// proposalRefreshSource identifies the selected project assets and the last
// project asset versions represented in the proposal being refreshed.
type proposalRefreshSource struct {
	project  draftProjectRevision
	authored map[string]string
	embedded map[string]string
	earlier  []proposalPredecessorEdit
}

// proposalRefreshEmbeddedConflict identifies a project asset that the original
// proposal also changed and the server cannot merge.
type proposalRefreshEmbeddedConflict struct {
	path string
}

// Error explains which asset needs the owner to settle the overlap.
func (conflict *proposalRefreshEmbeddedConflict) Error() string {
	return fmt.Sprintf("The proposal and the project both changed embedded file %q. Settle those changes in the project, commit it, then cancel this Design update and ask for a refresh again.", conflict.path)
}

// prepareProposalRefresh reconciles an isolated copy of the proposal with the
// selected commit. The earlier evaluated design and workspace remain readable.
func (c *ControlPlane) prepareProposalRefresh(
	ctx context.Context, prior storedRevision, files map[string]string, commit string, useProject bool,
) (*proposalRefreshSource, *genhighbay.DesignUpdateObstacle, error) {
	workspace := c.currentWorkspaceDir()
	project := draftWorkspace{directory: workspace, started: commit}
	current, entry, authored, err := project.committedDesign(ctx)
	if err != nil {
		return nil, nil, err
	}
	_, priorEntry, err := c.cards.readAuthoredDesignInputs(ctx, prior.designCommit)
	if err != nil {
		return nil, nil, err
	}
	if entry != priorEntry && len(authored) != 0 {
		return nil, proposalRefreshAttention("The selected commit changed the package that describes this system. Cancel this Design update and reopen the request to choose its new design source."), nil
	}
	manifests, err := readDependencyManifests(ctx, current.repo, current.prefix, commit, dependencyFiles[:])
	if err != nil {
		return nil, nil, err
	}
	var original map[string]string
	var embedded map[string]string
	if basis := prior.madeFrom; basis != nil {
		oldCommit := basis.projectCommit()
		embedded = basis.Embedded
		if oldCommit != "" {
			present, err := commitExists(ctx, current.repo, oldCommit)
			if err != nil {
				return nil, nil, err
			}
			if present {
				original, _, err = committedDesignAt(ctx, workspace, current.repo, current.prefix, oldCommit)
				if err != nil {
					return nil, nil, err
				}
			} else if oldCommit == basis.Start.ProjectCommit {
				original = make(map[string]string, len(basis.Start.FolderVersions))
				for file, digest := range basis.Start.FolderVersions {
					text, present, err := c.cards.loadDesignVersionForPath(file, digest)
					if err != nil {
						return nil, nil, err
					}
					if present {
						original[file] = text
					}
				}
			} else {
				return nil, proposalRefreshAttention("The project commit this proposal used is unavailable. Restore that commit so Highbay can keep the proposal’s edits, then cancel this Design update and ask for a refresh again."), nil
			}
		}
	}
	if original == nil && prior.madeFrom == nil && len(authored) != 0 {
		// Without a preserved project baseline, only matching inputs can be
		// carried automatically. Keep the person's earlier proposal available.
		for name, text := range authored {
			if files[name] != text {
				return nil, proposalRefreshAttention(fmt.Sprintf("Highbay can’t tell which edits belong to the original proposal in %q. Review the project’s design against the saved proposal before requesting a refresh again.", name)), nil
			}
		}
	}
	for _, name := range designPaths(nil, original, authored) {
		before, wasPresent := original[name]
		outside, present := authored[name]
		if before == outside && wasPresent == present {
			continue
		}
		own, exists := files[name]
		conflict, err := applyDesignTextChange(ctx, files, name, before, outside, present, own, exists, useProject)
		if err != nil {
			return nil, nil, err
		}
		if conflict != nil {
			obstacle := genhighbay.NewDesignUpdateObstacleConflict(conflict)
			return nil, &obstacle, nil
		}
	}
	if attention, err := reconcileProposalRefreshDependencies(ctx, prior, current, files, manifests, useProject); err != nil || attention != nil {
		return nil, attention, err
	}
	return &proposalRefreshSource{project: current, authored: authored, embedded: embedded}, nil, nil
}

// reconcileProposalRefreshDependencies carries only changes made in the
// proposal. If the chosen project already contains them, or the saved review
// shows nothing changed, the original project's file is unnecessary.
func reconcileProposalRefreshDependencies(
	ctx context.Context, prior storedRevision, current draftProjectRevision, files, manifests map[string]string,
	useProject bool,
) (*genhighbay.DesignUpdateObstacle, error) {
	var required []genhighbay.DependencyFile
	if files["go.mod"] != manifests["go.mod"] && prior.mayChangeDependencyFile("go.mod") {
		required = append(required, "go.mod")
	}
	if newChecksumLines(manifests["go.sum"], files["go.sum"]) != "" && prior.mayChangeDependencyFile("go.sum") {
		required = append(required, "go.sum")
	}
	previous, attention, err := previousProposalManifests(ctx, prior.madeFrom, current, required)
	if err != nil || attention != nil {
		return attention, err
	}

	projectMod := manifests["go.mod"]
	if slices.Contains(required, "go.mod") {
		oldMod, proposalMod := previous["go.mod"], files["go.mod"]
		switch {
		case projectMod == oldMod:
			projectMod = proposalMod
		case proposalMod != oldMod:
			var conflict bool
			var err error
			if useProject {
				projectMod, err = designversion.MergeFileKeepingDraft(ctx, projectMod, oldMod, proposalMod)
			} else {
				projectMod, conflict, err = designversion.MergeFile(ctx, proposalMod, oldMod, projectMod)
			}
			if err != nil {
				return nil, err
			}
			if conflict {
				obstacle := genhighbay.NewDesignUpdateObstacleConflict(&genhighbay.DesignUpdateObstacleBranchConflict{
					Path: "go.mod", BaseText: oldMod, UserText: manifests["go.mod"], ArchitectText: proposalMod,
				})
				return &obstacle, nil
			}
		}
	}
	var approvedSum string
	if slices.Contains(required, "go.sum") {
		approvedSum = newChecksumLines(previous["go.sum"], files["go.sum"])
	}
	files["go.mod"] = projectMod
	if sum, present := studioBuildGoSum(manifests, approvedSum, nil); present {
		files["go.sum"] = sum
	} else {
		delete(files, "go.sum")
	}
	return nil, nil
}

// previousProposalManifests reads only the earlier files needed to preserve
// edits. An unborn project had no committed files. A lost Git object may
// have contained the only evidence distinguishing a project edit from a proposal edit.
func previousProposalManifests(
	ctx context.Context, basis *madeFromSnapshot, current draftProjectRevision, required []genhighbay.DependencyFile,
) (map[string]string, *genhighbay.DesignUpdateObstacle, error) {
	if len(required) == 0 {
		return nil, nil, nil
	}
	if basis == nil {
		return nil, proposalRefreshAttention(
			"Highbay can’t separate this proposal’s dependency edits from its original project. Review those edits with the Architect before requesting a refresh again.",
		), nil
	}
	oldCommit := basis.projectCommit()
	if oldCommit == "" {
		return nil, nil, nil
	}
	previous, err := readDependencyManifests(ctx, current.repo, current.prefix, oldCommit, required)
	if err == nil {
		return previous, nil, nil
	}
	if !errors.Is(err, gitread.ErrMissingObject) {
		present, checkErr := commitExists(ctx, current.repo, oldCommit)
		if checkErr != nil || present {
			return nil, nil, errors.Join(err, checkErr)
		}
	}
	return nil, proposalRefreshAttention(fmt.Sprintf(
		"Highbay can’t preserve this proposal’s dependency edits without the files from project commit %s. Restore those files, then withdraw this Design update and request it again.",
		oldCommit,
	)), nil
}

// writeEmbedded uses the same per-file comparison as Update draft on the
// private assignment. The selected Git commit supplies incoming bytes.
func (refresh *proposalRefreshSource) writeEmbedded(
	ctx context.Context, source *os.Root, prior map[string]string, entry string,
) error {
	project := gitread.NewModuleSource(ctx, refresh.project.repo, refresh.project.prefix, refresh.project.commit)
	list := madeFromRecord{Embedded: maps.Clone(refresh.embedded)}
	result := &genhighbay.DraftUpdateResult{}
	_, err := updateDraftEmbedded(ctx, nil, source, project, refresh.authored, prior, &list, entry, result)
	if err = errors.Join(err, project.Close()); err != nil {
		return err
	}
	if len(result.ToCorrect) != 0 {
		return &proposalRefreshEmbeddedConflict{path: result.ToCorrect[0].Path}
	}
	return nil
}

// writeEarlierProposalEdits applies the exact changes from each selected
// earlier revision to the private assignment, in design order.
func (s *cardStore) writeEarlierProposalEdits(
	ctx context.Context, root *os.Root, entryDir string, revisions []proposalPredecessorEdit,
) error {
	for _, revision := range revisions {
		edits, err := s.planDraftRequest(ctx, root, pendingDraftRequest{}, nil, revision.from, revision.to, entryDir)
		if err != nil {
			return err
		}
		for _, edit := range edits {
			if edit.problem != "" {
				return &proposalEarlierEditConflict{path: edit.file}
			}
			if edit.write {
				if err := writeUpdatedDraftFile(root, edit.file, edit.next.text, edit.version); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// proposalEarlierEditConflict identifies an earlier change that overlaps the
// later proposal's own edits.
type proposalEarlierEditConflict struct{ path string }

// Error names the file the owner and Architect must reconcile.
func (conflict *proposalEarlierEditConflict) Error() string {
	return fmt.Sprintf("The proposal and an earlier request both changed %q. Ask the Architect to resolve the overlap in the earlier request. When its revised proposal is ready, withdraw this update and review the new sources.", conflict.path)
}

// proposalRefreshAttention holds the existing update while the owner can act on it.
func proposalRefreshAttention(message string) *genhighbay.DesignUpdateObstacle {
	attention := genhighbay.NewDesignUpdateObstacleCannotApply(&genhighbay.DesignUpdateObstacleBranchCannotApply{Reason: message})
	return &attention
}
