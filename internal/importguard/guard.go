// Package importguard checks the package boundaries of a generated Studio
// system. It reads the selected Go module and writes no project files.
package importguard

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"

	"github.com/goadesign/highbay/internal/gitenv"
)

type (
	// ReplacementPackage identifies a changed package in a specific nested
	// module. The guard verifies Go resolves ImportPath to Directory.
	ReplacementPackage struct {
		Directory  string `json:"directory"`
		ImportPath string `json:"import_path"`
	}

	// Finding describes an import or public type that crosses the service's
	// declared boundary. Package is relative to the checked module.
	Finding struct {
		// Package identifies where the builder makes the reference.
		Package string
		// File identifies the module-relative source file for an import finding.
		File string
		// Symbol is the exported declaration when the finding is a type leak.
		Symbol string
		// Message explains the boundary and references the package involved.
		Message string
	}
)

// Check loads the declared client packages in dir without changing go.mod,
// go.sum, or source. It compares direct imports, client signatures, and
// external mocks to the agreed inventory across every service. Errors report
// that Go could not load a package, so a caller cannot mistake incomplete
// inspection for a clean check. A service-source finding matched by known
// (see PartitionSourceFindings) is left out; nil known reports every finding.
// Replacement, client and mock findings are always reported.
func Check(
	ctx context.Context, dir, entryDir string, inventory Inventory, replacements []ReplacementPackage, known []SourceIssue,
) ([]Finding, error) {
	return checkPackages(ctx, dir, gitenv.WithPackedFetches(os.Environ()), inventory, "", entryDir, replacements, known)
}

// CheckService enforces all Studio source import boundaries across services/
// and type-checks the declared client packages and external mocks belonging
// to serviceKey using env without changing go.mod, go.sum, or source. known
// leaves out matched service-source findings as for Check.
func CheckService(
	ctx context.Context, dir string, env []string, inventory Inventory, serviceKey, entryDir string,
	replacements []ReplacementPackage, known []SourceIssue,
) ([]Finding, error) {
	if _, ok := inventory[serviceKey]; !ok {
		return nil, fmt.Errorf("unknown Studio service %q in import inventory", serviceKey)
	}
	return checkPackages(ctx, dir, env, inventory, serviceKey, entryDir, replacements, known)
}

// checkPackages runs AST import checks across all services/ sources, leaving
// out findings matched by known, and loads declared client packages (for all
// services when scopeService is empty, or only scopeService when non-empty)
// to check external mocks and client public signatures without mutating dir.
func checkPackages(
	ctx context.Context, dir string, env []string, inventory Inventory, scopeService, entryDir string,
	replacements []ReplacementPackage, known []SourceIssue,
) (_ []Finding, retErr error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open checked module: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	symlinks := newSymlinkChecker(ctx, root)
	modules, err := readModuleImports(root, inventory, entryDir)
	if err != nil {
		return nil, err
	}
	sources, err := checkServiceSources(ctx, root, symlinks, inventory, modules)
	if err != nil {
		return nil, err
	}
	_, unmatched := PartitionSourceFindings(sources, known)
	findings := sourceFindings(unmatched)
	localFindings, err := checkReplacementPackages(ctx, dir, env, root, modules, scopeService, inventory, replacements)
	if err != nil {
		return nil, err
	}
	findings = append(findings, localFindings...)

	var serviceKeys []string
	if scopeService != "" {
		serviceKeys = []string{scopeService}
	} else {
		serviceKeys = slices.Sorted(maps.Keys(inventory))
	}

	var clientPatterns []string
	for _, key := range serviceKeys {
		service := inventory[key]
		for _, client := range service.Clients {
			clientRel := path.Join(service.Implementation, "clients", client)
			hasGo, err := dirHasGoFilesInRoot(root, symlinks, clientRel)
			if err != nil {
				return nil, err
			}
			if !hasGo {
				findings = append(findings, Finding{Package: clientRel, Message: "declared client package is missing"})
				continue
			}
			clientPatterns = append(clientPatterns, "./"+clientRel)
		}
	}
	slices.Sort(clientPatterns)
	clientPatterns = slices.Compact(clientPatterns)

	if len(clientPatterns) > 0 {
		loadedClients, err := loadGoPackages(ctx, dir, env, clientPatterns...)
		if err != nil {
			return nil, fmt.Errorf("load client packages: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		presentClients := make(map[string]bool, len(clientPatterns))
		outdatedMocks := make(map[string]bool)
		for _, pkg := range loadedClients {
			if len(pkg.Errors) > 0 {
				return nil, fmt.Errorf("load %s: %w", pkg.PkgPath, pkg.Errors[0])
			}
			if pkg.Module == nil || !pkg.Module.Main {
				return nil, fmt.Errorf("service package %s is outside the checked Go module", pkg.PkgPath)
			}
			module := pkg.Module.Path + "/"
			rel := strings.TrimPrefix(pkg.PkgPath, module)
			key, local, valid := modules.serviceAt(rel)
			service, known := inventory[key]
			if !valid || !known {
				continue
			}
			client, isClient := clientName(local)
			if isClient && local == "clients/"+client && slices.Contains(service.Clients, client) {
				presentClients[rel] = true
				if slices.Contains(service.ExternalClients, client) {
					finding, err := checkExternalMock(root, pkg, rel)
					if err != nil {
						return nil, err
					}
					if finding != nil {
						findings = append(findings, *finding)
						outdatedMocks[rel] = true
					}
				}
				findings = append(findings, checkClientSignatures(pkg, rel, module+"gen")...)
			}
		}
		for _, pattern := range clientPatterns {
			clientRel := strings.TrimPrefix(pattern, "./")
			if !presentClients[clientRel] {
				findings = append(findings, Finding{Package: clientRel, Message: "declared client package is missing"})
			}
		}

		// Load mocks subpackages only for clients whose external mock was not
		// already reported outdated, so an interface update surfaces the clear
		// "run generate_code" finding instead of a stale mock compile error.
		var mockPatterns []string
		for _, pattern := range clientPatterns {
			clientRel := strings.TrimPrefix(pattern, "./")
			if !presentClients[clientRel] || outdatedMocks[clientRel] {
				continue
			}
			mockRel := path.Join(clientRel, "mocks")
			hasGo, err := dirHasGoFilesInRoot(root, symlinks, mockRel)
			if err != nil {
				return nil, err
			}
			if hasGo {
				mockPatterns = append(mockPatterns, "./"+mockRel)
			}
		}
		slices.Sort(mockPatterns)
		mockPatterns = slices.Compact(mockPatterns)
		if len(mockPatterns) > 0 {
			loadedMocks, err := loadGoPackages(ctx, dir, env, mockPatterns...)
			if err != nil {
				return nil, fmt.Errorf("load client mock packages: %w", err)
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			for _, pkg := range loadedMocks {
				if len(pkg.Errors) > 0 {
					return nil, fmt.Errorf("load %s: %w", pkg.PkgPath, pkg.Errors[0])
				}
				if pkg.Module == nil || !pkg.Module.Main {
					return nil, fmt.Errorf("service package %s is outside the checked Go module", pkg.PkgPath)
				}
				module := pkg.Module.Path + "/"
				rel := strings.TrimPrefix(pkg.PkgPath, module)
				findings = append(findings, checkClientSignatures(pkg, rel, module+"gen")...)
			}
		}
	}

	slices.SortFunc(findings, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(a.Package, b.Package), cmp.Compare(a.File, b.File), cmp.Compare(a.Symbol, b.Symbol), cmp.Compare(a.Message, b.Message))
	})
	return findings, nil
}

// dirHasGoFilesInRoot reports whether rel is an existing directory inside root
// containing at least one non-ignored, non-test .go file directly under rel.
func dirHasGoFilesInRoot(root *os.Root, symlinks *symlinkChecker, rel string) (bool, error) {
	info, err := root.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", rel, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return false, fmt.Errorf("service package %s is a symbolic link", rel)
	}
	if !info.IsDir() {
		return false, nil
	}
	entries, err := fs.ReadDir(root.FS(), rel)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", rel, err)
	}
	found := false
	for _, entry := range entries {
		if entry.Type()&fs.ModeSymlink != 0 {
			if err := symlinks.validate(path.Join(rel, entry.Name())); err != nil {
				return false, err
			}
			continue
		}
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") && !isSkippedPackageName(name) {
			found = true
		}
	}
	return found, nil
}

// checkExternalMock compares a checked external client's current interfaces
// with the mock that was generated before this check. It never writes files.
func checkExternalMock(root *os.Root, pkg *packages.Package, rel string) (*Finding, error) {
	sourcePath := path.Join(rel, "client.go")
	if _, err := root.Stat(sourcePath); err != nil {
		return nil, fmt.Errorf("find %s: %w", sourcePath, err)
	}
	expected, err := ExternalMock(pkg.Types)
	if err != nil {
		return nil, fmt.Errorf("check %s: %w", sourcePath, err)
	}
	mock := path.Join(rel, "mocks/mock_gen.go")
	actual, err := root.ReadFile(mock)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", mock, err)
	}
	if bytes.Equal(actual, expected) {
		return nil, nil
	}
	return &Finding{
		Package: rel, Message: "external client mock is outdated. Run generate_code before checking again",
	}, nil
}

// isDesign identifies authored DSL packages. The design compiler separately
// builds these packages without application implementations.
func isDesign(rel string) bool {
	return rel == "design" || strings.HasPrefix(rel, "design/")
}

// serviceDesignFolder reports whether dir is a service's design folder,
// services/<folder>/design, or a folder beneath it, whichever implementation
// the inventory names. The folder's role alone decides; its name never names a
// service. local is the path below services/<folder>.
func serviceDesignFolder(dir string) (local string, ok bool) {
	_, local, ok = servicePath(dir)
	return local, ok && isDesign(local)
}

// servicePath separates a service directory from a package path inside it.
func servicePath(path string) (key, local string, ok bool) {
	rest, ok := strings.CutPrefix(path, "services/")
	if !ok {
		return "", "", false
	}
	key, local, _ = strings.Cut(rest, "/")
	return key, local, key != ""
}

// clientName returns the client directory that owns a package and its helpers.
func clientName(local string) (string, bool) {
	rest, ok := strings.CutPrefix(local, "clients/")
	if !ok {
		return "", false
	}
	name, _, _ := strings.Cut(rest, "/")
	return name, name != ""
}
