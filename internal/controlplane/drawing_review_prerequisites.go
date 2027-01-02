// This file checks which inputs the separate drawing Build can use from its
// starting commit, and which it must add for verification.
package controlplane

import (
	"context"
	"errors"
	"maps"
	"path"
	"reflect"
	"slices"

	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane/internal/records"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/scaffold"
)

// drawingReviewPrerequisites retains only the files a separate Build needs
// to add. A nil inventory and seedSuite false use the pinned project files.
type drawingReviewPrerequisites struct {
	inventory importguard.Inventory
	seedSuite bool
}

// additions names the prerequisite files the owner can expect in the merge.
func (p drawingReviewPrerequisites) additions() []string {
	additions := []string{}
	if p.inventory != nil {
		additions = append(additions, "import_inventory")
	}
	if p.seedSuite {
		additions = append(additions, "test_suite")
	}
	return additions
}

// drawingReviewRequirements uses only Git metadata and the original package
// plan saved for the feature. Opening a proposal runs no project code to check
// this offer. Only an absent inventory or test module may be added.
func (c *ControlPlane) drawingReviewRequirements(
	ctx context.Context, repo, prefix, commit string, review *proposalArchitectureReview,
) (drawingReviewPrerequisites, string, error) {
	var requirements drawingReviewPrerequisites
	if c.storedEvaluator() {
		return requirements, "operator_evaluator", nil
	}
	if _, err := suiteCommandAt(ctx, repo, commit, prefix, testWriterActs); err != nil {
		if !isLayoutRefusal(err) {
			return requirements, "", err
		}
		kind, err := gitEntry(ctx, repo, commit, path.Join(prefix, scaffold.SuiteDir))
		if err != nil {
			return requirements, "", err
		}
		if kind != gitMissing {
			return requirements, "test_layout", nil
		}
		if err := requireProjectGenerationVersion(c.highbayVersion, "reopen the drawing review"); err != nil {
			return requirements, "generation_version", nil
		}
		requirements.seedSuite = true
	}
	invPath := path.Join(prefix, importguard.InventoryPath)
	entry, err := gitEntry(ctx, repo, commit, invPath)
	if err != nil {
		return requirements, "", err
	}
	var inventory importguard.Inventory
	if entry != gitMissing {
		_, inventory, err = readStudioImportInventory(ctx, repo, prefix, commit)
		if err != nil {
			return requirements, "invalid_inventory", nil
		}
	}
	if review.OriginalRules == nil {
		return requirements, "prerequisites_unavailable", nil
	}
	layout, err := records.ReadEvidence[importguard.ServiceSourceLayout](c.cards.files, *review.OriginalRules)
	if err != nil {
		return requirements, "", err
	}
	if entry == gitMissing {
		gen, err := gitEntry(ctx, repo, commit, path.Join(prefix, "gen"))
		if err != nil {
			return requirements, "", err
		}
		nested, err := gitEntry(ctx, repo, commit, path.Join(prefix, "gen", "go.mod"))
		if err != nil {
			return requirements, "", err
		}
		if (gen != gitMissing && gen != gitTree) || nested != gitMissing {
			return requirements, "invalid_inventory", nil
		}
		// The generator produced this plan from the authorized committed
		// design. No path in the feature's editable draft supplies it.
		inventory = layout.Inventory
		requirements.inventory = inventory
	} else if !reflect.DeepEqual(inventory, layout.Inventory) {
		return requirements, "invalid_inventory", nil
	}
	binaries := serviceBinaries(inventory)
	if len(binaries) == 0 {
		return requirements, "missing_service_command", nil
	}
	for _, key := range slices.Sorted(maps.Keys(binaries)) {
		if err := requireLayoutTree(ctx, repo, commit, path.Join(prefix, binaries[key]), builderActs); err != nil {
			if isLayoutRefusal(err) {
				return requirements, "missing_service_command", nil
			}
			return requirements, "", err
		}
	}
	return requirements, "", nil
}

// drawingReviewBuildRequirements selects the prerequisites from the starting
// feature when the Build's agreement is for a drawing review. An ordinary
// feature's test source remains its separately agreed or configured suite.
func (c *ControlPlane) drawingReviewBuildRequirements(
	ctx context.Context, repo, prefix, commit, changeID string,
) (drawingReviewPrerequisites, bool, error) {
	c.mu.RLock()
	brief, _, err := c.cards.loadBrief(changeID)
	if err != nil || brief.ArchitectureRepairFor == "" {
		c.mu.RUnlock()
		return drawingReviewPrerequisites{}, false, err
	}
	feature, repair, err := c.cards.openArchitectureRepairForBrief(brief)
	c.mu.RUnlock()
	if err != nil {
		return drawingReviewPrerequisites{}, true, err
	}
	if repair == nil || string(repair.StartingCommit) != commit {
		return drawingReviewPrerequisites{}, true, genhighbay.MakeConflict(errors.New("The drawing review or its starting commit changed. Reopen its original feature."))
	}
	requirements, blocker, err := c.drawingReviewRequirements(ctx, repo, prefix, commit, feature.latest().architectureReview)
	if err == nil && blocker != "" {
		err = refuseDrawingReviewPrerequisite(blocker)
	}
	return requirements, true, err
}

// refuseDrawingReviewPrerequisite names the repository or settings change
// that can enable the separate Build. A normal feature retains its own checks.
func refuseDrawingReviewPrerequisite(reason string) *goa.ServiceError {
	var message string
	switch reason {
	case "operator_evaluator":
		message = "This project uses operator-run verification, which cannot check a separate drawing review."
	case "test_layout":
		message = "The starting commit has an incompatible eval/ path. Commit a usable Highbay test module or move the conflicting path before starting a separate drawing review."
	case "invalid_inventory":
		message = "The starting commit's service inventory does not match the evaluated service layout. Refresh the project's committed generated service inventory, then review the feature on that commit."
	case "missing_service_command":
		message = "The starting commit lacks a service command that the drawing review would need for its checks. Commit or restore the command, then refresh the feature."
	case "generation_version":
		message = "Highbay needs an exact version to create the missing test module. Run a Highbay build from a tag or published commit that supports separate drawing reviews, then reopen the proposal."
	default:
		return genhighbay.MakeUnavailable(errors.New("Highbay could not establish the drawing review's verification prerequisites. Reopen the proposal to try again."))
	}
	return genhighbay.MakeUnprocessable(errors.New(message))
}
