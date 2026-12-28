// This file stages an agreed drawing review against its exact starting
// project. Only the drawing and the announced verification inputs can land.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/scaffold"
)

// stageDrawingReviewBase writes the drawing and any absent verification
// prerequisites in a disposable export, then checks the exact candidate tree.
// startingEval is before's evaluation. The owner publishes that Git object
// only after this function succeeds.
func (c *ControlPlane) stageDrawingReviewBase(
	ctx context.Context, root *os.Root, repo, prefix, startingCommit, index string,
	before, agreed designeval.SystemSnapshot, startingEval *designeval.SystemEvaluation,
	revision storedRevision,
) (commit string, retErr error) {
	requirements, _, err := c.drawingReviewBuildRequirements(ctx, repo, prefix, startingCommit, revision.card.ChangeID)
	if err != nil {
		return "", err
	}
	starting := gitread.NewModuleSource(ctx, repo, prefix, startingCommit)
	defer func() { retErr = errors.Join(retErr, starting.Close()) }()
	before.Source, agreed.Source = starting, starting
	additions, err := c.stageDrawingVerificationInputs(ctx, root, requirements, before, startingEval)
	if err != nil {
		return "", err
	}
	if err := writeBuildDesign(ctx, root, agreed.Authored, agreed.EntryDir); err != nil {
		return "", fmt.Errorf("stage the agreed drawing: %w", err)
	}
	outputs, err := genpublish.ReadOutputs(starting)
	if err != nil {
		return "", err
	}
	if err := outputs.PublishDrawings(root, []byte(revision.systemEval.ModelJSON), func() ([]byte, error) {
		return c.evaluator.RenderDrawingExport(ctx, agreed, revision.systemEval)
	}); err != nil {
		return "", fmt.Errorf("publish the agreed drawing: %w", err)
	}
	commit, err = commitStagedModuleTree(ctx, repo, prefix, startingCommit, root.Name(), index, "Stage the separate drawing review")
	if err != nil {
		return "", err
	}
	if err := checkArchitectureRepairTree(ctx, repo, prefix, startingCommit, commit, additions); err != nil {
		return "", err
	}
	return commit, nil
}

// stageDrawingVerificationInputs seeds only inputs missing from the starting
// commit. The returned bytes let the candidate-tree check verify each addition.
func (c *ControlPlane) stageDrawingVerificationInputs(
	ctx context.Context, root *os.Root, prerequisites drawingReviewPrerequisites,
	before designeval.SystemSnapshot, startingEval *designeval.SystemEvaluation,
) (map[string][]byte, error) {
	additions := make(map[string][]byte)
	if prerequisites.inventory != nil {
		inventory, err := importguard.EncodeInventory(prerequisites.inventory)
		if err != nil {
			return nil, err
		}
		name := importguard.InventoryPath
		if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			return nil, err
		}
		file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		_, writeErr := file.Write(inventory)
		if err := errors.Join(writeErr, file.Close()); err != nil {
			return nil, err
		}
		additions[name] = inventory
	}
	if !prerequisites.seedSuite {
		return additions, nil
	}
	files, err := c.adoptedSuiteSeed(ctx, before.Manifests, before.EntryDir)
	if err != nil {
		return nil, err
	}
	suite := make(map[string]string, len(files))
	for name, content := range files {
		suite[strings.TrimPrefix(name, scaffold.SuiteDir+"/")] = content
	}
	resolved, err := c.evaluator.ResolveSuiteManifests(
		ctx, before, startingEval.DesignDeps, suiteFlows(startingEval), suite,
	)
	if err != nil {
		if versions := designeval.SuiteDependencyVersions(err); versions != "" {
			// The steps come first, because the saved setup reason is bounded.
			return nil, genhighbay.MakeUnprocessable(errors.New(
				"This drawing review changes only drawings, so it cannot update the project's dependency versions. " +
					"Use Set aside in Build, then Abandon drawing review on the original proposal, " +
					"and resolve the versions with that feature. " + versions,
			))
		}
		return nil, fmt.Errorf("prepare the starting project's test module: %w", err)
	}
	for name, contents := range resolved {
		files[scaffold.SuiteDir+"/"+name] = contents
	}
	if err := writeDraftSuiteToBuild(root, files); err != nil {
		return nil, err
	}
	for _, name := range draftSuitePaths {
		additions[name] = []byte(files[name])
	}
	return additions, nil
}
