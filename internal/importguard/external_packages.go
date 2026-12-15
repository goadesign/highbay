// This file loads the Go packages that own the external interfaces. Generation
// and the guard both render mocks from the type checker’s view of those sources.
package importguard

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"

	"github.com/goadesign/highbay/verify/candidate"
)

// ExternalMocks reads the Client declarations in the staged module and
// returns their generated mocks. An unrelated implementation error does
// not block generation. env supplies the staged Go toolchain and module
// settings. The caller owns publication.
func ExternalMocks(ctx context.Context, dir string, env []string, inventory Inventory) (map[string][]byte, error) {
	patterns := ExternalClientPatterns(inventory)
	result := make(map[string][]byte, len(patterns))
	if len(patterns) == 0 {
		return result, nil
	}
	config := goPackageConfig(ctx, dir, env)
	config.Mode = packages.NeedName | packages.NeedFiles | packages.NeedModule | packages.NeedTypesSizes
	loaded, err := packages.Load(config, patterns...)
	if err != nil {
		return nil, fmt.Errorf("load external client packages: %w", err)
	}
	for _, pkg := range loaded {
		if pkg.Module == nil || !pkg.Module.Main {
			return nil, fmt.Errorf("external client package %s must belong to the staged module", pkg.PkgPath)
		}
		rel := strings.TrimPrefix(pkg.PkgPath, pkg.Module.Path+"/")
		signature, err := externalSignaturePackage(ctx, dir, env, pkg)
		if err != nil {
			return nil, fmt.Errorf("read external client %s: %w", rel, err)
		}
		mock, err := ExternalMock(signature)
		if err != nil {
			return nil, fmt.Errorf("generate external client %s: %w", rel, err)
		}
		result[path.Join(rel, "mocks/mock_gen.go")] = mock
	}
	for _, pattern := range patterns {
		if name := path.Join(pattern, "mocks/mock_gen.go"); result[name] == nil {
			return nil, fmt.Errorf("external client package %s was not loaded", pattern)
		}
	}
	return result, nil
}

// ExternalClientPatterns names the exact packages owning external interfaces.
func ExternalClientPatterns(inventory Inventory) []string {
	var patterns []string
	for _, service := range inventory {
		for _, external := range service.ExternalClients {
			patterns = append(patterns, "./"+path.Join(service.Implementation, "clients", external))
		}
	}
	slices.Sort(patterns)
	return patterns
}

// loadGoPackages uses one explicit, read-only module view for Go's checked
// package and type identities. A workspace cannot override their ownership.
func loadGoPackages(ctx context.Context, dir string, env []string, patterns ...string) ([]*packages.Package, error) {
	config := goPackageConfig(ctx, dir, env)
	config.Mode = packages.NeedName | packages.NeedTypes | packages.NeedModule
	return packages.Load(config, patterns...)
}

// goPackageConfig keeps discovery and type inspection on the same module.
// Go compiles packages to read their exported types. Use the candidate's
// flags so inspection can reuse those builds regardless of caller GOFLAGS.
func goPackageConfig(ctx context.Context, dir string, env []string) *packages.Config {
	return &packages.Config{
		Context: ctx,
		Dir:     dir,
		Env: append(slices.Clone(env),
			"GOWORK=off", "GOPACKAGESDRIVER=off", "GOTOOLCHAIN=local",
			"GOFLAGS="+candidate.CompileGOFLAGS,
		),
		BuildFlags: []string{"-mod=readonly"},
	}
}
