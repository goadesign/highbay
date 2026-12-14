// This file compiles and runs the generator for either a Highbay starter or
// a project with its own service composition.
package designeval

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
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
	return e.generateSources(ctx, snapshot, highbayComposition, nil, nil)
}

// GenerateProject generates the agreed contracts and clients in the project's
// actual directories. It also generates composition for the service keys
// that the caller established belong to Highbay.
func (e *Evaluator) GenerateProject(
	ctx context.Context, snapshot ModuleSnapshot, packages []ProjectPackage, managed map[string]bool,
) (map[string][]byte, error) {
	locations := make(map[string]importguard.ServiceLocation, len(managed))
	for key, owned := range managed {
		if owned {
			locations[key] = importguard.HighbayServiceLocation(key)
		}
	}
	return e.generateSources(ctx, snapshot, projectComposition, packages, locations)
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
	return e.generateSources(ctx, snapshot, projectComposition, nil, locations)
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
	managed, err := genpublish.ManagedServiceCommands(root)
	if err != nil {
		return nil, err
	}
	if len(managed) > 0 {
		raw, err := root.ReadFile(importguard.InventoryPath)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("read service ownership: %w", err)
		}
		if err == nil {
			inventory, err := importguard.ParseInventory(raw)
			if err != nil {
				return nil, err
			}
			complete := len(inventory) == len(managed)
			for service := range inventory {
				complete = complete && managed[service]
			}
			if complete {
				return e.Generate(ctx, snapshot)
			}
		}
	}
	packages, err := ReadProjectPackages(ctx, root.Name())
	if err != nil {
		return nil, err
	}
	hasApplication := slices.ContainsFunc(packages, func(pkg ProjectPackage) bool {
		return pkg.Directory != "gen" && !strings.HasPrefix(pkg.Directory, "gen/") &&
			!IsAuthoredDesignPath(path.Join(pkg.Directory, "package.go"))
	})
	if !hasApplication {
		return e.Generate(ctx, snapshot)
	}
	return e.GenerateProject(ctx, snapshot, packages, managed)
}

// generateSources holds an evaluator slot until generation releases its staged inputs.
func (e *Evaluator) generateSources(
	ctx context.Context, snapshot ModuleSnapshot, composition compositionOwner,
	packages []ProjectPackage, locations map[string]importguard.ServiceLocation,
) (map[string][]byte, error) {
	var out map[string][]byte
	err := e.admitted(ctx, func(ctx context.Context, workDir string) error {
		var err error
		out, err = generate(ctx, snapshot, composition, packages, locations, workDir, e.buildCacheDir, e.protobufResolver)
		return err
	})
	return out, err
}

// generate runs one generation in a temporary directory of its own, with
// workDir as the build's TMPDIR and buildCacheDir as its package cache. It returns
// generated files keyed by module-relative path.
func generate(
	ctx context.Context, snapshot ModuleSnapshot, composition compositionOwner,
	packages []ProjectPackage, locations map[string]importguard.ServiceLocation,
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
			return generateProgram(studioGeneration{
				model: model, clients: model && studioServices, pulse: loaded.modules[harnessStoryModule],
				legacyModel: loaded, composition: composition, packages: packages, locations: locations,
			})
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
