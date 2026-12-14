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
)

// Generate returns the files Goa writes for a staged module snapshot,
// including files produced by finalizers. The design runs with the dependency
// versions selected by the target module. A gRPC design asks the host-provided
// ProtobufResolver for the pinned compiler before Goa runs its finalizers.
func (e *Evaluator) Generate(ctx context.Context, snapshot ModuleSnapshot) (map[string][]byte, error) {
	return e.generateSources(ctx, snapshot, studioGeneration{composition: highbayComposition})
}

// GenerateSavedProject regenerates a Build's contracts after its dependencies
// change. Its immutable inventory selects the same implementation and command
// packages, even if different imports become available.
func (e *Evaluator) GenerateSavedProject(
	ctx context.Context, snapshot ModuleSnapshot, inventory importguard.Inventory,
) (map[string][]byte, error) {
	locations := make(map[string]importguard.ServiceLocation, len(inventory))
	for key, service := range inventory {
		locations[key] = service.ServiceLocation
	}
	return e.GenerateLocatedProject(ctx, snapshot, locations)
}

// GenerateLocatedProject generates contracts at the locations accepted for
// this revision. It cannot use the current working files to change ownership.
func (e *Evaluator) GenerateLocatedProject(
	ctx context.Context, snapshot ModuleSnapshot, locations map[string]importguard.ServiceLocation,
) (map[string][]byte, error) {
	return e.generateSources(ctx, snapshot, studioGeneration{
		composition: projectComposition, locations: locations,
	})
}

// HasC4ServiceDesign reports whether finding service and client destinations
// may require a package graph from the project.
func (snapshot ModuleSnapshot) HasC4ServiceDesign() bool {
	patterns := authoredDesignPatterns(snapshot.Files, ".")
	return slices.Contains(patterns, "./diagram/...") &&
		slices.ContainsFunc(patterns, func(pattern string) bool {
			return strings.HasPrefix(pattern, "./services/")
		})
}

// GenerateRepository reads service ownership from the selected module and
// regenerates the files that owner has asked Highbay to generate.
func (e *Evaluator) GenerateRepository(
	ctx context.Context, root *os.Root, snapshot ModuleSnapshot,
) (map[string][]byte, error) {
	if !snapshot.HasC4ServiceDesign() {
		return e.Generate(ctx, snapshot)
	}
	managed, outputs, err := genpublish.ServiceOwnership(root)
	if err != nil {
		return nil, err
	}
	raw, err := root.ReadFile(importguard.InventoryPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var published map[string]importguard.ServiceLocation
	if err == nil {
		published, err = importguard.DecodeInventoryLocations(raw)
		if err != nil {
			return nil, err
		}
	}
	packages, err := ReadProjectPackages(ctx, root.Name())
	if err != nil {
		return nil, err
	}
	occupied := make(map[string]bool)
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" || entry.Name() == ".highbay" || entry.Name() == ".highbay-draft" {
				return fs.SkipDir
			}
			return nil
		}
		occupied[name] = entry.Type().IsRegular()
		return nil
	})
	if err != nil {
		return nil, err
	}
	designOnly := UnpublishedDesignOnly(occupied)
	for name := range outputs {
		if occupied[name] {
			delete(occupied, name)
		}
	}
	return e.generateSources(ctx, snapshot, studioGeneration{
		composition: projectComposition,
		project: &ProjectServiceLayout{
			Packages: packages, Managed: managed, Published: published,
			Occupied: occupied, UnpublishedDesignOnly: designOnly,
		},
	})
}

// generateSources holds an evaluator slot until generation releases its staged inputs.
func (e *Evaluator) generateSources(
	ctx context.Context, snapshot ModuleSnapshot, inputs studioGeneration,
) (map[string][]byte, error) {
	var out map[string][]byte
	err := e.admitted(ctx, func(ctx context.Context, workDir string) error {
		var err error
		out, err = generate(ctx, snapshot, inputs, workDir, e.buildCacheDir, e.protobufResolver)
		return err
	})
	return out, err
}

// generate runs one generation in a temporary directory of its own, with
// workDir as the build's TMPDIR and buildCacheDir as its package cache. It returns
// generated files keyed by module-relative path.
func generate(
	ctx context.Context, snapshot ModuleSnapshot, inputs studioGeneration,
	workDir, buildCacheDir string, resolveProtobuf func(context.Context) (string, error),
) (map[string][]byte, error) {
	var out map[string][]byte
	patterns := authoredDesignPatterns(snapshot.Files, ".")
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
