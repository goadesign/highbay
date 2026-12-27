// This file compiles and runs the generator for either a Highbay starter or
// a project with its own service composition.
package designeval

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/internal/repoclass"
)

// Generate returns the files Goa writes for a staged module snapshot,
// including files produced by finalizers. The design runs with the dependency
// versions selected by the target module. A gRPC design asks the host-provided
// ProtobufResolver for the pinned compiler before Goa runs its finalizers.
func (e *Evaluator) Generate(ctx context.Context, snapshot ModuleSnapshot) (map[string][]byte, error) {
	return e.generateSources(ctx, snapshot, repoclass.StandardDesignDir, studioGeneration{composition: highbayComposition})
}

// GenerateSavedProject regenerates a Build's contracts after its dependencies
// change. Its immutable inventory selects the same implementation and command
// packages, even if different imports become available.
func (e *Evaluator) GenerateSavedProject(
	ctx context.Context, snapshot ModuleSnapshot, entryDir string, inventory importguard.Inventory,
) (map[string][]byte, error) {
	return e.GenerateLocatedProject(ctx, snapshot, entryDir, inventory.Locations())
}

// GenerateLocatedProject generates contracts at the locations accepted for
// this revision. It cannot use the current working files to change ownership.
func (e *Evaluator) GenerateLocatedProject(
	ctx context.Context, snapshot ModuleSnapshot, entryDir string, locations map[string]importguard.ServiceLocation,
) (map[string][]byte, error) {
	return e.generateSources(ctx, snapshot, entryDir, studioGeneration{
		composition: projectComposition, locations: locations,
	})
}

// HasModularServiceDesign reports whether the snapshot has authored modular
// service packages. Whether they use generated clients depends on the Model.
// The selected entry package never adds a services/ pattern, so the standard
// entry serves every caller.
func (snapshot ModuleSnapshot) HasModularServiceDesign() bool {
	patterns := authoredDesignPatterns(snapshot.Files, ".", repoclass.StandardDesignDir)
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		return strings.HasPrefix(pattern, "./services/")
	})
}

// GenerateRepository regenerates a repository's authored design from the
// caller's selected entry in snapshot, using the repository's service
// locations when the model links Goa services.
func (e *Evaluator) GenerateRepository(
	ctx context.Context, root *os.Root, snapshot ModuleSnapshot, designDir string,
) (map[string][]byte, error) {
	return e.generateRepository(ctx, root, snapshot, designDir, false)
}

// GenerateRepositoryInventory checks a committed repository from the caller's
// selected entry under the caller's operation directory. A nil inventory means
// the design has no C4 service bindings. A failed load, evaluation, or
// generation returns an error.
func (e *Evaluator) GenerateRepositoryInventory(
	ctx context.Context, scratch string, root *os.Root, snapshot ModuleSnapshot, designDir string,
) (_ []byte, retErr error) {
	run := NewEvaluatorInDir(scratch)
	run.buildCacheDir = e.buildCacheDir
	run.protobufResolver = e.protobufResolver
	defer func() { retErr = errors.Join(retErr, run.Close()) }()
	files, err := run.generateRepository(ctx, root, snapshot, designDir, true)
	if err != nil {
		return nil, err
	}
	return files[importguard.InventoryPath], nil
}

// generateRepository reads published service ownership before staging the
// generator. The package graph is needed only if the design loads Model.
func (e *Evaluator) generateRepository(
	ctx context.Context, root *os.Root, snapshot ModuleSnapshot, designDir string, inventoryOnly bool,
) (map[string][]byte, error) {
	const serviceLayout = "reading the repository's service layout"
	managed, outputs, err := genpublish.ServiceOwnership(root)
	if err != nil {
		return nil, &phaseError{phase: serviceLayout, err: err}
	}
	if !snapshot.HasModularServiceDesign() {
		if inventoryOnly {
			return nil, nil
		}
		return e.generateSources(ctx, snapshot, designDir, studioGeneration{composition: highbayComposition})
	}
	raw, err := root.ReadFile(importguard.InventoryPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, &phaseError{phase: serviceLayout, err: err}
	}
	var published map[string]importguard.ServiceLocation
	if err == nil {
		inventory, err := importguard.ParseInventory(raw)
		if err != nil {
			return nil, &phaseError{phase: serviceLayout, err: err}
		}
		published = inventory.Locations()
	}
	workingDir, err := filepath.Abs(root.Name())
	if err != nil {
		return nil, &phaseError{phase: serviceLayout, err: err}
	}
	return e.generateSources(ctx, snapshot, designDir, studioGeneration{
		composition:    projectComposition,
		repositoryRoot: root,
		workingDir:     workingDir,
		priorOutputs:   outputs,
		inventoryOnly:  inventoryOnly,
		project:        &ProjectServiceLayout{Managed: managed, Published: published},
	})
}

// readRepositoryPackages prepares location data for the staged C4 planner.
// A design can load Model without binding services. A read error is only a
// generation failure if the planner actually needs those locations. designDir
// is the selected entry package, which is design code, not application code.
func (studio *studioGeneration) readRepositoryPackages(ctx context.Context, designDir string) error {
	if studio.project.Published == nil {
		application, err := hasWorkingApplicationGo(studio.repositoryRoot, designDir)
		if err != nil {
			studio.locationFailure = err
			return nil
		}
		studio.project.UnpublishedDesignOnly = !application
	}
	packages, err := ReadProjectPackages(ctx, studio.workingDir)
	var stopped *procgroup.StopError
	if errors.As(err, &stopped) || ctx.Err() != nil {
		return errors.Join(ctx.Err(), err)
	}
	studio.project.Packages = packages
	studio.locationFailure = err
	return nil
}

// generateSources holds an evaluator slot until generation releases its staged inputs.
func (e *Evaluator) generateSources(
	ctx context.Context, snapshot ModuleSnapshot, designDir string, inputs studioGeneration,
) (map[string][]byte, error) {
	var out map[string][]byte
	err := e.admitted(ctx, func(ctx context.Context, workDir string) error {
		var err error
		out, err = generate(ctx, snapshot, designDir, inputs, workDir, e.buildCacheDir, e.protobufResolver)
		return err
	})
	return out, err
}

// generate runs one generation in a temporary directory of its own, with
// workDir as the build's TMPDIR and buildCacheDir as its package cache. It returns
// generated files keyed by module-relative path.
func generate(
	ctx context.Context, snapshot ModuleSnapshot, designDir string, inputs studioGeneration,
	workDir, buildCacheDir string, resolveProtobuf func(context.Context) (string, error),
) (map[string][]byte, error) {
	var out map[string][]byte
	patterns := authoredDesignPatterns(snapshot.Files, ".", repoclass.StandardDesignDir)
	studioDiagram := slices.Contains(patterns, "./diagram/...")
	studioServices := snapshot.HasModularServiceDesign()
	program := func(loaded designLoad) (map[string]string, error) {
		model := (studioDiagram || studioServices) && loaded.modules[harnessModelModule]
		inputs.model, inputs.clients = model, model && studioServices
		if inputs.clients && inputs.repositoryRoot != nil {
			if err := inputs.readRepositoryPackages(ctx, designDir); err != nil {
				return nil, err
			}
		}
		inputs.pulse, inputs.legacyModel = loaded.modules[harnessStoryModule], loaded
		return generateProgram(inputs), nil
	}
	execution := programExecution{
		designDir: designDir,
		args: func(stateDir string) []string {
			return []string{"-sources", filepath.Join(stateDir, "sources.json"), "--cmd=$ highbay gen"}
		},
		isGeneration:    true,
		resolveProtobuf: resolveProtobuf,
	}
	collect := func(output programOutput) error {
		var err error
		out, err = readSources(output.stateDir)
		if err != nil {
			return err
		}
		return collectExternalMocks(ctx, output, out)
	}
	_, err := withPreparedHarness(ctx, snapshot, workDir, buildCacheDir, program, execution,
		func(prepared *preparedProgram) error {
			// An inventory check need not run Goa for a design that Go
			// resolved without the Model module.
			if inputs.inventoryOnly && !inputs.clients {
				return nil
			}
			return prepared.execute(ctx, snapshot.Files, execution, collect)
		})
	return out, err
}
