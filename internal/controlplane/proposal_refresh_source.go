// This file combines committed project changes with the proposal's private edits.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
)

// proposalRefreshSource identifies the selected project assets and the last
// project asset versions represented in the proposal being refreshed.
type proposalRefreshSource struct {
	project  draftProjectRevision
	authored map[string]string
	embedded map[string]string
	assets   []earlierProposalAssetEdit
}

// earlierProposalAssetEdit changes an input that the text reviewer does not merge.
type earlierProposalAssetEdit struct {
	path          string
	before, after requestDraftFile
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
	ctx context.Context, prior storedRevision, files map[string]string, source *genhighbay.ProposalSource,
	earlier []proposalPredecessorEdit, overlaps *designOverlaps,
) (*proposalRefreshSource, *genhighbay.DesignUpdateObstacle, error) {
	commit := string(source.ProjectCommit)
	workspace := c.currentWorkspaceDir()
	project := draftWorkspace{directory: workspace, started: commit}
	if overlaps.path == "go.mod" {
		current, err := project.projectRevision(ctx)
		if err != nil {
			return nil, nil, err
		}
		manifests, err := readDependencyManifests(ctx, current.repo, current.prefix, commit, []genhighbay.DependencyFile{"go.mod"})
		if err != nil {
			return nil, nil, err
		}
		attention, err := reconcileProposalRefreshDependencies(ctx, prior, current, files, manifests, overlaps)
		if attention != nil || err != nil {
			return nil, attention, err
		}
		_, err = c.cards.prepareEarlierProposalEdits(ctx, files, "", source.EarlierRevisions, earlier, overlaps)
		return nil, nil, err
	}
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
			if designFileAt(files, name) != (designFile{text: text, present: true}) {
				return nil, proposalRefreshAttention(fmt.Sprintf("Highbay can’t tell which edits belong to the original proposal in %q. Review the project’s design against the saved proposal before requesting a refresh again.", name)), nil
			}
		}
	}
	for _, name := range designPaths(nil, original, authored) {
		// The pinned project commit supplies newer verification evidence.
		generatedSources := [2]string{files[name], authored[name]}
		if err := overlaps.apply(ctx, files, name, proposalProjectSourceName(commit),
			designFileAt(original, name), designFileAt(authored, name), generatedSources,
		); err != nil {
			return nil, nil, err
		}
	}
	if attention, err := reconcileProposalRefreshDependencies(ctx, prior, current, files, manifests, overlaps); err != nil || attention != nil {
		return nil, attention, err
	}
	assets, err := c.cards.prepareEarlierProposalEdits(ctx, files, priorEntry, source.EarlierRevisions, earlier, overlaps)
	return &proposalRefreshSource{project: current, authored: authored, embedded: embedded, assets: assets}, nil, err
}

// proposalProjectSourceName labels the exact project revision in a file review.
func proposalProjectSourceName(commit string) string {
	return "Project commit " + commit[:min(7, len(commit))]
}

// reconcileProposalRefreshDependencies carries only changes made in the
// proposal. If the chosen project already contains them, or the saved review
// shows nothing changed, the original project's file is unnecessary.
func reconcileProposalRefreshDependencies(
	ctx context.Context, prior storedRevision, current draftProjectRevision, files, manifests map[string]string,
	overlaps *designOverlaps,
) (*genhighbay.DesignUpdateObstacle, error) {
	if overlaps.path != "" && overlaps.path != "go.mod" {
		return nil, nil
	}
	moduleBase := designFileAt(files, "go.mod")
	projectMod := designFileAt(manifests, "go.mod")
	var required []genhighbay.DependencyFile
	if moduleBase != projectMod && prior.mayChangeDependencyFile("go.mod") {
		required = append(required, "go.mod")
	}
	if overlaps.path == "" && newChecksumLines(manifests["go.sum"], files["go.sum"]) != "" &&
		prior.mayChangeDependencyFile("go.sum") {
		required = append(required, "go.sum")
	}
	previous, attention, err := previousProposalManifests(ctx, prior.madeFrom, current, required)
	if err != nil || attention != nil {
		return attention, err
	}

	// When the saved proposal made no manifest edit, its file is the
	// project-before version. Record the project edit before applying earlier
	// requests so a later overlap still compares against the saved proposal.
	if slices.Contains(required, "go.mod") {
		moduleBase = designFileAt(previous, "go.mod")
	}
	if err := overlaps.apply(ctx, files, "go.mod", proposalProjectSourceName(current.commit),
		moduleBase, projectMod, [2]string{},
	); err != nil {
		return nil, err
	}
	if overlaps.path != "" {
		return nil, nil
	}
	var approvedSum string
	if slices.Contains(required, "go.sum") {
		approvedSum = newChecksumLines(previous["go.sum"], files["go.sum"])
	}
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

// prepareEarlierProposalEdits applies earlier text edits before the review.
// Source numbers match the owner's ordered selection, including prerequisites
// already incorporated by a replacement. Opaque edits still use the asset checks.
func (s *cardStore) prepareEarlierProposalEdits(
	ctx context.Context, files map[string]string, entryDir string,
	selected []*genhighbay.ChangeRevision, revisions []proposalPredecessorEdit, overlaps *designOverlaps,
) ([]earlierProposalAssetEdit, error) {
	repo := filepath.Join(s.dir, designRepoName)
	order := make(map[changeRevision]int, len(selected))
	for i, ref := range selected {
		order[changeRevision{ChangeID: ref.ChangeID, RequestRevision: ref.RequestRevision}] = i + 1
	}
	var assets []earlierProposalAssetEdit
	for _, revision := range revisions {
		position := order[revision.request]
		if position == 0 {
			return nil, errors.New("an earlier design edit is missing from the selected source")
		}
		label := fmt.Sprintf("Request %d “%s”", position, revision.summary)
		paths, err := requestDraftEditPaths(ctx, repo, revision.from, revision.to, overlaps.path)
		if err != nil {
			return nil, err
		}
		for _, name := range paths {
			if !validRequestDraftPath(name, entryDir) {
				return nil, fmt.Errorf("the saved earlier design contains an invalid draft path %q", name)
			}
			before, after, err := readRequestDraftEditSides(ctx, repo, name, revision.from, revision.to)
			if err != nil {
				return nil, err
			}
			if name == "go.mod" || validScopedProvenancePath(name, entryDir) {
				// Preserve generated sections already supplied by the project.
				generated := [2]string{after.text, files[name]}
				if err := overlaps.apply(ctx, files, name, label,
					designFile{text: before.text, present: before.found},
					designFile{text: after.text, present: after.found}, generated,
				); err != nil {
					return nil, err
				}
			} else if overlaps.path == "" {
				assets = append(assets, earlierProposalAssetEdit{path: name, before: before, after: after})
			}
		}
	}
	return assets, nil
}

// writeEarlierProposalAssets keeps the existing exact-byte rules for earlier
// inputs outside the text review, including checksums and embedded assets.
func writeEarlierProposalAssets(ctx context.Context, root *os.Root, entryDir string, assets []earlierProposalAssetEdit) error {
	for _, asset := range assets {
		local, err := readRequestDraftFile(root, asset.path)
		if err != nil {
			return err
		}
		edit, err := prepareRequestDraftEdit(ctx, asset.path, entryDir, local, asset.before, asset.after, nil)
		if err != nil {
			return err
		}
		if edit.problem != "" {
			return &proposalEarlierAssetConflict{path: edit.file}
		}
		if edit.write {
			if err := writeUpdatedDraftFile(root, edit.file, edit.next.text, edit.version); err != nil {
				return err
			}
		}
	}
	return nil
}

// proposalEarlierAssetConflict identifies an input outside the text review
// that the proposal and an earlier request both changed.
type proposalEarlierAssetConflict struct{ path string }

// Error names the file the owner and Architect must reconcile.
func (conflict *proposalEarlierAssetConflict) Error() string {
	return fmt.Sprintf("The proposal and an earlier request both changed %q. Highbay can’t combine changes to this input. Withdraw the update and ask the Architect to reconcile the file before requesting it again.", conflict.path)
}

// proposalRefreshAttention holds the existing update while the owner can act on it.
func proposalRefreshAttention(message string) *genhighbay.DesignUpdateObstacle {
	attention := genhighbay.NewDesignUpdateObstacleCannotApply(&genhighbay.DesignUpdateObstacleBranchCannotApply{Reason: message})
	return &attention
}
