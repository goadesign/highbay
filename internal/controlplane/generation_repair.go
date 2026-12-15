// This file prepares and checks an update for a project's older generation records.
package controlplane

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/importguard"
	"go.opentelemetry.io/otel"
)

// committedGenerationUpdate reads the two published records the evaluator uses.
// A pending publication takes priority over any automatic upgrade offer.
func committedGenerationUpdate(
	ctx context.Context, repo, prefix, commit string,
) (*genhighbay.GenerationUpdateCause, error) {
	ctx, cancel := context.WithTimeout(ctx, workspaceGitTimeout)
	defer cancel()
	if entry, err := gitEntry(ctx, repo, commit, path.Join(prefix, genpublish.PendingManifestPath)); entry != gitMissing || err != nil {
		return nil, err
	}
	manifest, found, err := readGitBlob(ctx, repo, commit, path.Join(prefix, genpublish.ManifestPath))
	if err != nil {
		return nil, err
	}
	if found {
		if _, err := genpublish.ReadManifest(bytes.NewReader(manifest)); err != nil {
			if needsGenerationUpgrade(err) {
				return new(genhighbay.GenerationUpdateCause("manifest")), nil
			}
			return nil, err
		}
	}
	inventory, found, err := readGitBlob(ctx, repo, commit, path.Join(prefix, importguard.InventoryPath))
	if err != nil || !found {
		return nil, err
	}
	_, err = importguard.ParseInventory(inventory)
	if needsGenerationUpgrade(err) {
		return new(genhighbay.GenerationUpdateCause("inventory")), nil
	}
	return nil, err
}

// generationBlockedDraft returns the current revision only if its current
// draft failed on an older generation record. The caller holds workspaceMu
// and c.mu, so no refresh or approval can replace this selection while it is saved.
func (c *ControlPlane) generationBlockedDraft(target adoptionTarget) (*changeRevision, error) {
	key := storyRefreshKey{
		owner: c.team.Owner, workspaceDir: target.Directory, workspaceDev: target.Device, workspaceIno: target.Inode,
	}
	c.storyRefreshMu.Lock()
	op := c.storyRefreshes[key]
	blocked := op != nil && op.state == storyRefreshStateFailed && op.generationOutdated &&
		op.draftRevision.ChangeID != "" && op.draftRevision.RequestRevision != ""
	c.storyRefreshMu.Unlock()
	if !blocked {
		return nil, nil
	}
	provenance, found, err := c.cards.loadMadeFrom()
	if err != nil {
		return nil, err
	}
	c.storyRefreshMu.Lock()
	matched := c.storyRefreshes[key] == op && op.matchesProvenance(provenance, found)
	revision := op.draftRevision
	c.storyRefreshMu.Unlock()
	if !matched {
		return nil, nil
	}
	records, err := c.cards.all()
	if err != nil {
		return nil, err
	}
	current, _ := activeWorkspaceProposal(records, c.team.Owner)
	if current != revision {
		return nil, nil
	}
	return &current, nil
}

// advanceGenerationBriefs keeps first-use requests scoped to the same project
// after Highbay itself applies a generation-only commit. The caller holds c.mu.
func (c *ControlPlane) advanceGenerationBriefs(repair testRepairRecord) error {
	if _, initialized, err := c.readWorkspaceRecord(); err != nil || initialized {
		return err
	}
	cards, unreadable, err := c.cards.scan()
	if err != nil || hasSavedWorkspaceDesign(cards) {
		return err
	}
	briefs, err := c.cards.readUnevaluatedBriefs(c.team.Owner, cards, unreadable)
	if err != nil {
		return err
	}
	for _, card := range cards {
		if card.owner != c.team.Owner {
			continue
		}
		brief, found, err := c.cards.loadBrief(card.card.ChangeID)
		if err != nil {
			return err
		}
		if found {
			briefs.pending = append(briefs.pending, brief)
		}
	}
	for _, brief := range briefs.pending {
		if brief.Owner != c.team.Owner || brief.Delivery == nil || brief.Delivery.Commit != repair.Target.Commit ||
			brief.Delivery.Migration != nil || briefNeedsMigration(brief) {
			continue
		}
		if brief.OriginalSubmission == nil && brief.SubmissionKey != brief.ChangeID {
			brief.OriginalSubmission = &briefSubmissionScope{Scope: new(brief.Delivery.briefRepositoryScope)}
		}
		brief.Delivery.Commit = repair.Candidate.Commit
		if err := c.cards.replaceBriefManifest(brief); err != nil {
			return err
		}
	}
	return nil
}

// prepareGenerationRepair runs generation and checking in the same server-owned
// operation. No coding agent receives credentials for this checkout.
func (c *ControlPlane) prepareGenerationRepair(ctx context.Context, repair testRepairRecord) {
	prepare, cancel := context.WithTimeout(ctx, defaultStoryRefreshTimeout)
	defer cancel()
	err := c.generateRepairCandidate(prepare, repair)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		c.updateTestRepair(repair.ID, "preparing", func(current *testRepairRecord) {
			current.State = "setup_failed"
			current.Message = "Highbay could not prepare the project update. Retry the update, or discard it to start again."
		})
		otel.Handle(err)
		return
	}
	commit, changes, err := c.checkedRepairCandidate(prepare, repair)
	if err != nil {
		c.updateTestRepair(repair.ID, "preparing", func(current *testRepairRecord) {
			current.State = "setup_failed"
			current.Message = "Highbay could not check the generated commit. Discard the update to start again."
		})
		otel.Handle(err)
		return
	}
	c.mu.Lock()
	current, found, err := c.cards.loadTestRepair()
	if err != nil || !found || current.ID != repair.ID || current.State != "preparing" || ctx.Err() != nil {
		c.mu.Unlock()
		if err != nil {
			otel.Handle(err)
		}
		return
	}
	repair = current.withCandidateCheck(commit, changes)
	err = c.cards.saveTestRepair(repair)
	c.mu.Unlock()
	if err != nil {
		otel.Handle(err)
		return
	}
	c.verifyTestRepair(ctx, repair)
}

// generateRepairCandidate publishes once from the pinned commit. A restart
// after the commit checks that same candidate. An interrupted publication
// leaves its private copy available to discard through the existing flow.
func (c *ControlPlane) generateRepairCandidate(ctx context.Context, repair testRepairRecord) error {
	if err := requireProjectGenerationVersion(c.highbayVersion, "prepare the project update again"); err != nil {
		return err
	}
	checkout := repair.checkout(c.cards.dir)
	if err := checkout.create(ctx, string(repair.Target.Commit)); err != nil {
		return err
	}
	_, _, commit, err := currentProjectCommit(ctx, checkout.Directory)
	if err != nil {
		return err
	}
	if err := requireCleanRepairWorktree(ctx, checkout.Directory); err != nil {
		return err
	}
	if commit != string(repair.Target.Commit) {
		return nil
	}
	dir := filepath.Join(checkout.Directory, filepath.FromSlash(repair.Prefix))
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	files, err := designeval.ReadModuleSnapshotFromRoot(dir, root)
	if err != nil {
		return err
	}
	generated, upgrade, err := c.evaluator.GenerateRepository(ctx, root, designeval.ModuleSnapshot{
		Files: files, Source: designeval.SourceFromRoot(root),
	})
	if err != nil {
		return err
	}
	var published genpublish.Result
	if upgrade != nil {
		published, err = upgrade.Publish(ctx, root, generated)
	} else {
		published, err = genpublish.Publish(ctx, root, generated)
	}
	if err != nil {
		return err
	}
	if len(published.Warnings) > 0 {
		return errors.New(strings.Join(published.Warnings, "\n"))
	}
	// Stage the generated directory and the exact outside paths written by
	// the publisher. No authored design, tests or command files are staged.
	args := []string{"--literal-pathspecs", "add", "-A", "--", "gen"}
	for _, name := range published.WrittenFiles {
		if !strings.HasPrefix(name, "gen/") {
			args = append(args, name)
		}
	}
	if _, err := runMergeGit(ctx, dir, os.DevNull, "", args...); err != nil {
		return err
	}
	_, err = runMergeGit(ctx, dir, os.DevNull, "", "-c", "user.name=Highbay", "-c", "user.email=highbay@example.com",
		"-c", "commit.gpgsign=false", "commit", "-m", "Update Highbay generation records")
	return err
}
