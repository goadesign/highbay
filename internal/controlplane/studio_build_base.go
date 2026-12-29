// This file stages the agreed project design and produces the Git commit for
// a Studio Build target, including a target for a separate drawing review.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/scaffold"
)

// synthesizeBuildTargetBase prepares the exact target in a staging directory
// and returns its commit object and the services requiring work.
func (c *ControlPlane) synthesizeBuildTargetBase(
	ctx context.Context, revision storedRevision, source testSource,
	repo, prefix string, target buildTarget, number, generation int,
	previousBuild buildFile,
) (_ string, _ []string, resultErr error) {
	projectCommit := target.ProjectCommit
	c.mu.RLock()
	repair, err := c.cards.architectureRepairForBuild(target)
	c.mu.RUnlock()
	if err != nil {
		return "", nil, err
	}
	agreedFiles, entryDir, err := c.cards.readDesignCommit(ctx, revision.designCommit)
	if err != nil {
		return "", nil, fmt.Errorf("read the agreed design: %w", err)
	}
	projectEntry, err := draftEntryAt(ctx, repo, prefix, projectCommit)
	if err != nil {
		return "", nil, err
	}
	if projectEntry != entryDir {
		return "", nil, genhighbay.MakeDesignChangedOutside(fmt.Errorf(
			"The build starts with Goa package %q, but the agreed design uses %q. %s",
			projectEntry, entryDir, buildRevisionAction,
		))
	}
	authored, manifests := splitAuthoredAndManifests(agreedFiles, entryDir)
	agreedAssets := gitread.NewModuleSource(ctx, filepath.Join(c.cards.dir, designRepoName), "", revision.designCommit)
	defer func() { resultErr = errors.Join(resultErr, agreedAssets.Close()) }()
	stageDir, err := os.MkdirTemp(c.cards.dir, "studio-base-*")
	if err != nil {
		return "", nil, fmt.Errorf("create build base staging directory: %w", err)
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(stageDir)) }()
	treeDir := filepath.Join(stageDir, "tree")
	if err := os.MkdirAll(treeDir, 0o700); err != nil {
		return "", nil, fmt.Errorf("create staged project tree: %w", err)
	}
	if err := exportCommitToDir(ctx, repo, projectCommit, treeDir); err != nil {
		return "", nil, fmt.Errorf("export the project commit: %w", err)
	}
	moduleDir := filepath.Join(treeDir, filepath.FromSlash(prefix))
	if err := os.MkdirAll(moduleDir, 0o700); err != nil {
		return "", nil, fmt.Errorf("create staged build module: %w", err)
	}
	root, err := os.OpenRoot(moduleDir)
	if err != nil {
		return "", nil, fmt.Errorf("open staged build module: %w", err)
	}
	defer func() { resultErr = errors.Join(resultErr, root.Close()) }()
	if repair == nil && source == testSourceWrittenSuite {
		kind, err := gitEntry(ctx, repo, projectCommit, path.Join(prefix, scaffold.SuiteDir))
		if err != nil {
			return "", nil, err
		}
		if kind == gitMissing {
			seed, err := c.cards.readDraftSuiteCommit(ctx, revision.designCommit)
			if err != nil {
				return "", nil, err
			}
			if err := writeDraftSuiteToBuild(root, seed); err != nil {
				return "", nil, err
			}
		}
	}
	previous, previousManifests, err := designeval.ReadSystemDesignFromRoot(root, entryDir)
	if err != nil {
		return "", nil, fmt.Errorf("read the project design: %w", err)
	}
	if repair != nil {
		if err := c.cards.keepUnchangedDrawingSources(
			ctx, revision.baselineDesignCommit, revision.designCommit, entryDir, previous, authored,
		); err != nil {
			return "", nil, fmt.Errorf("read the agreed drawing changes: %w", err)
		}
	}
	previousAssets := designeval.SourceFromRoot(root)
	assetChanges, err := changedEmbeddedDesignPaths(ctx, previous, previousAssets, authored, agreedAssets, entryDir)
	if err != nil {
		return "", nil, fmt.Errorf("compare embedded design files: %w", err)
	}
	var previousEval *designeval.SystemEvaluation
	if len(previous) > 0 && previousManifests["go.mod"] != "" {
		result, evalErr := c.evaluator.EvaluateSystem(ctx, designeval.SystemSnapshot{
			Authored: previous, Manifests: previousManifests, Source: previousAssets, EntryDir: entryDir,
		})
		previousEval, err = usablePreviousBuildDesign(result, evalErr, ctx.Err())
		if err != nil {
			return "", nil, err
		}
	}
	affected := designeval.AffectedServices(previousEval, revision.systemEval, previous, authored, assetChanges)
	issues, err := c.migrationSourceIssues(repo, prefix, target)
	if err != nil {
		return "", nil, err
	}
	if services := migrationServices(issues, evaluatedServiceKeys(revision.systemEval)); len(services) > 0 {
		affected = append(affected, services...)
		slices.Sort(affected)
		affected = slices.Compact(affected)
	}
	if repair != nil {
		if err := checkArchitectureRepairDesign(previousEval, revision.systemEval, len(affected)); err != nil {
			return "", nil, err
		}
		if len(assetChanges) != 0 || !maps.Equal(previousManifests, manifests) || !maps.Equal(previousEval.DesignDeps, revision.designDeps) {
			return "", nil, genhighbay.MakeUnprocessable(errors.New("The separate drawing review changes module dependencies or embedded files. Revise it to keep only the drawing changes."))
		}
		starting := designeval.SystemSnapshot{Authored: previous, Manifests: previousManifests, EntryDir: entryDir}
		drawing := designeval.SystemSnapshot{Authored: authored, Manifests: previousManifests, Embedded: agreedAssets, EntryDir: entryDir}
		commit, err := c.stageDrawingReviewBase(
			ctx, root, repo, prefix, projectCommit, filepath.Join(stageDir, "base.index"),
			starting, drawing, previousEval, revision,
		)
		return commit, affected, err
	}
	if generation == 0 && len(affected) == 0 && !studioFlowsOrExamplesChanged(previousEval, revision.systemEval) {
		return "", nil, genhighbay.MakeUnprocessable(errors.New(
			"No service contracts, specifications, flows, or examples changed from the base commit; revise the Change Card before starting a build.",
		))
	}
	if len(affected) == 0 && source == testSourceStoredEvaluator {
		return "", nil, genhighbay.MakeUnprocessable(errors.New(
			"Only Flows or Examples changed and this project uses operator-stored verification tests, so no worker has changes to build.",
		))
	}
	var runtimeSum []byte
	var runtimeChanged bool
	if previousBase := previousBuild.CurrentBaseCommit(); previousBase != "" {
		runtimeSum, _, err = readGitBlob(ctx, repo, previousBase, path.Join(prefix, "go.sum"))
		if err != nil {
			return "", nil, fmt.Errorf("read the current build's go.sum: %w", err)
		}
		runtimeMod, found, err := readGitBlob(ctx, repo, previousBase, path.Join(prefix, "go.mod"))
		if err != nil {
			return "", nil, fmt.Errorf("read the current build's go.mod: %w", err)
		}
		if !found {
			return "", nil, errors.New("the current build base has no go.mod")
		}
		manifests["go.mod"], runtimeChanged, err = carryStudioRuntimeRequirements(
			manifests["go.mod"], runtimeMod, previousBuild.DesignDeps, revision.designDeps,
		)
		if err != nil {
			return "", nil, err
		}
	}
	// The generator needs the checksums of the project, the agreed design and
	// any runtime dependencies kept from an earlier target.
	if sum, present := studioBuildGoSum(previousManifests, manifests, runtimeSum); present {
		manifests["go.sum"] = sum
	} else {
		delete(manifests, "go.sum")
	}
	localDesign := false
	for _, dependency := range revision.designDeps {
		if strings.HasPrefix(dependency, "local:") {
			localDesign = true
			break
		}
	}
	locations := revision.systemEval.ServiceLocations
	projectMoved := revision.madeFrom != nil && revision.madeFrom.projectCommit() != projectCommit
	checkLocations := c.studioGenerate == nil && (locations == nil || projectMoved) &&
		len(revision.systemEval.Bindings.ServiceContainers) > 0 &&
		(designeval.ModuleSnapshot{Files: authored}).HasModularServiceDesign()
	if runtimeChanged || localDesign || checkLocations {
		snapshot := designeval.SystemSnapshot{
			Authored: authored, Manifests: manifests, Source: previousAssets, Embedded: agreedAssets, EntryDir: entryDir,
		}
		var combined *designeval.SystemEvaluation
		var deps map[string]string
		if runtimeChanged || checkLocations {
			combined, err = c.evaluator.EvaluateSystem(ctx, snapshot)
			if err != nil {
				return "", nil, fmt.Errorf("evaluate the agreed design at the build base: %w", err)
			}
			deps = combined.DesignDeps
		} else {
			// With the agreed locations and runtime requirements, only the
			// dependency identities need comparison before generation.
			deps, err = c.evaluator.ResolveSystemDesignDependencies(ctx, snapshot)
			if err != nil {
				return "", nil, fmt.Errorf("resolve the agreed design dependencies at the build base: %w", err)
			}
		}
		if (combined != nil && combined.Outcome == designeval.OutcomeFailed) || !maps.Equal(deps, revision.designDeps) {
			return "", nil, genhighbay.MakeUnprocessable(errors.New("The build base resolves different dependencies from the agreed design. Ask the Architect to reconcile the requirements before finishing setup."))
		}
		if checkLocations {
			// Verify the agreed locations when the project moved. Agreements
			// saved before locations were recorded use the same lookup.
			project, err := c.readCommittedServicePackages(ctx, repo, prefix, projectCommit, entryDir, combined)
			if err != nil {
				return "", nil, err
			}
			project.Selections = combined.ServiceSelections
			project.ProgramAdoptions = make(map[string]string, len(revision.systemEval.AdoptedPrograms))
			for _, key := range slices.Sorted(maps.Keys(revision.systemEval.AdoptedPrograms)) {
				command := locations[key].Command
				if err := checkCommittedProgramEntrypoint(ctx, repo, prefix, projectCommit, project, command); err != nil {
					var missing *missingProgramEntrypoint
					if errors.As(err, &missing) {
						return "", nil, genhighbay.MakeUnprocessable(fmt.Errorf(
							"%w. Commit the restored main function, then retry Build setup", err,
						))
					}
					return "", nil, err
				}
				project.ProgramAdoptions[key] = command
			}
			resolved, newCode, issues := designeval.ResolveProjectServiceLocations(combined.ServicePackages, project)
			if len(issues) > 0 {
				return "", nil, buildLocationError(issues)
			}
			if locations != nil {
				if err := missingAgreedServicesError(revision.systemEval.NewServiceCode, newCode); err != nil {
					return "", nil, err
				}
				if !maps.Equal(locations, resolved) {
					return "", nil, genhighbay.MakeDesignChangedOutside(errors.New(
						"The project's service locations changed after Agreement. " + buildRevisionAction,
					))
				}
			}
			locations = resolved
		}
	}
	if !runtimeChanged && !localDesign {
		changedPackage, err := designeval.ChangedBuildBasePackage(ctx, stageDir, previousAssets, revision.designDeps)
		if err != nil {
			return "", nil, err
		}
		if changedPackage != "" {
			return "", nil, genhighbay.MakeDesignChangedOutside(fmt.Errorf(
				"Project package %s changed outside this agreement. %s", changedPackage, buildRevisionAction,
			))
		}
	}
	commit, err := c.generateStudioBase(
		ctx, repo, prefix, projectCommit, stageDir, moduleDir, root,
		previous, authored, manifests, agreedAssets, entryDir, locations, number, generation,
	)
	return commit, affected, err
}
