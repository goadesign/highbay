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
)

// ExternalMocks reads the authored external client packages in the staged
// module and returns their generated files. The caller owns publication. env
// supplies the staged target's Go toolchain and dependency settings.
func ExternalMocks(ctx context.Context, dir string, env []string, inventory Inventory) (map[string][]byte, error) {
	var patterns []string
	for key, service := range inventory {
		for _, external := range service.ExternalClients {
			patterns = append(patterns, "./"+path.Join("services", key, "clients", external))
		}
	}
	result := make(map[string][]byte, len(patterns))
	if len(patterns) == 0 {
		return result, nil
	}
	slices.Sort(patterns)
	loaded, err := loadGoPackages(ctx, dir, env, patterns...)
	if err != nil {
		return nil, fmt.Errorf("load external client packages: %w", err)
	}
	for _, pkg := range loaded {
		if len(pkg.Errors) > 0 {
			return nil, fmt.Errorf("load external package %s: %w", pkg.PkgPath, pkg.Errors[0])
		}
		if pkg.Module == nil || !pkg.Module.Main {
			return nil, fmt.Errorf("external client package %s must belong to the staged module", pkg.PkgPath)
		}
		rel := strings.TrimPrefix(pkg.PkgPath, pkg.Module.Path+"/")
		mock, err := ExternalMock(pkg.Types)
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

// loadGoPackages uses one explicit, read-only module view for Go's checked
// package and type identities. A workspace cannot override their ownership.
func loadGoPackages(ctx context.Context, dir string, env []string, patterns ...string) ([]*packages.Package, error) {
	return packages.Load(&packages.Config{
		Context:    ctx,
		Dir:        dir,
		Mode:       packages.NeedName | packages.NeedTypes | packages.NeedModule,
		Env:        append(slices.Clone(env), "GOWORK=off", "GOPACKAGESDRIVER=off", "GOTOOLCHAIN=local", "GOFLAGS="),
		BuildFlags: []string{"-mod=readonly"},
	}, patterns...)
}
