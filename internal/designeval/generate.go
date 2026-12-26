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

// HasC4ServiceDesign reports whether finding service and client destinations
// may require a package graph from the project.
func (snapshot ModuleSnapshot) HasC4ServiceDesign() bool {
	patterns := authoredDesignPatterns(snapshot.Files, ".", repoclass.StandardDesignDir)
	return slices.Contains(patterns, "./diagram/...") &&
		slices.ContainsFunc(patterns, func(pattern string) bool {
			return strings.HasPrefix(pattern, "./services/")
		})
}

// GenerateRepository generates from the caller's selected entry in snapshot
// and returns the files the caller can publish under the repository's service layout.
func (e *Evaluator) GenerateRepository(
	ctx context.Context, root *os.Root, snapshot ModuleSnapshot, designDir string,
) (map[string][]byte, error) {
	const serviceLayout = "reading the repository's service layout"
	managed, outputs, err := genpublish.ServiceOwnership(root)
	if err != nil {
		return nil, &phaseError{phase: serviceLayout, err: err}
	}
	if !snapshot.HasC4ServiceDesign() {
		return e.generateSources(ctx, snapshot, designDir, studioGeneration{composition: highbayComposition})
	}
	raw, err := root.ReadFile(importguard.InventoryPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, &phaseError{phase: serviceLayout, err: err}
	}
	var published map[string]importguard.ServiceLocation
	designOnly := false
	if err == nil {
		inventory, err := importguard.ParseInventory(raw)
		if err != nil {
			return nil, &phaseError{phase: serviceLayout, err: err}
		}
		published = inventory.Locations()
	} else {
		application, err := hasWorkingApplicationGo(root, designDir)
		if err != nil {
			return nil, &phaseError{phase: serviceLayout, err: err}
		}
		designOnly = !application
	}
	packages, err := ReadProjectPackages(ctx, root.Name())
	if err != nil {
		return nil, &phaseError{phase: "reading the module's Go packages", err: err}
	}
	workingDir, err := filepath.Abs(root.Name())
	if err != nil {
		return nil, &phaseError{phase: serviceLayout, err: err}
	}
	return e.generateSources(ctx, snapshot, designDir, studioGeneration{
		composition:  projectComposition,
		workingDir:   workingDir,
		priorOutputs: outputs,
		project: &ProjectServiceLayout{
			Packages: packages, Managed: managed, Published: published,
			UnpublishedDesignOnly: designOnly,
		},
	})
}

// GenerateRepositoryWithScratch keeps all private compiler files under the
// caller's operation directory. If commands may still run, their files remain
// there for the operation's recovery. The caller owns scratch and its lock.
func (e *Evaluator) GenerateRepositoryWithScratch(
	ctx context.Context, scratch string, root *os.Root, snapshot ModuleSnapshot, designDir string,
) (_ map[string][]byte, retErr error) {
	run := NewEvaluatorInDir(scratch)
	run.buildCacheDir = e.buildCacheDir
	run.protobufResolver = e.protobufResolver
	defer func() { retErr = errors.Join(retErr, run.Close()) }()
	return run.GenerateRepository(ctx, root, snapshot, designDir)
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
	studioServices := slices.ContainsFunc(patterns, func(pattern string) bool {
		return strings.HasPrefix(pattern, "./services/")
	})
	_, err := runProgram(ctx, snapshot, workDir, buildCacheDir,
		func(loaded designLoad) map[string]string {
			model := studioDiagram && loaded.modules[harnessModelModule]
			inputs.model, inputs.clients = model, model && studioServices
			inputs.pulse, inputs.legacyModel = loaded.modules[harnessStoryModule], loaded
			return generateProgram(inputs)
		},
		programExecution{
			designDir: designDir,
			args: func(stateDir string) []string {
				return []string{"-sources", filepath.Join(stateDir, "sources.json"), "--cmd=$ highbay gen"}
			},
			isGeneration:    true,
			resolveProtobuf: resolveProtobuf,
		},
		func(output programOutput) error {
			var err error
			out, err = readSources(output.stateDir)
			if err != nil {
				return err
			}
			return collectExternalMocks(ctx, output, out)
		})
	return out, err
}
