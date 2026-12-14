// This file compiles and runs the generator for either a Highbay starter or
// a project with its own service composition.
package designeval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	managed, err := genpublish.ManagedServiceCommands(root)
	if err != nil {
		return nil, err
	}
	previous, err := publishedServiceKeys(root, snapshot.Files)
	if err != nil {
		return nil, err
	}
	packages, err := ReadProjectPackages(ctx, root.Name())
	if err != nil {
		return nil, err
	}
	locations := make(map[string]importguard.ServiceLocation, len(managed))
	for key := range managed {
		locations[key] = importguard.HighbayServiceLocation(key)
	}
	return e.generateSources(ctx, snapshot, studioGeneration{
		composition: projectComposition, packages: packages, locations: locations, previous: previous,
	})
}

// publishedServiceKeys reads the recorded service names without interpreting
// an earlier inventory as proof of ownership. Before the first publication,
// a module with application code may already implement its declared services.
func publishedServiceKeys(root *os.Root, files map[string]string) (map[string]bool, error) {
	raw, err := root.ReadFile(importguard.InventoryPath)
	if errors.Is(err, fs.ErrNotExist) {
		for name := range files {
			if strings.HasSuffix(name, ".go") && !IsContractClosurePath(name) {
				return AuthoredServiceKeys(files), nil
			}
		}
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read previous service keys: %w", err)
	}
	var recorded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &recorded); err != nil {
		return nil, fmt.Errorf("read previous service keys: %w", err)
	}
	keys := make(map[string]bool, len(recorded))
	for key := range recorded {
		keys[key] = true
	}
	return keys, nil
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
