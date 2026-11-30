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
	"os"
	"path"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
)

type (
	// Finding describes an import or public type that crosses the service's
	// declared boundary. Package is relative to the checked module.
	Finding struct {
		// Package identifies where the builder makes the reference.
		Package string
		// Symbol is the exported declaration when the finding is a type leak.
		Symbol string
		// Message explains the boundary and references the package involved.
		Message string
	}
)

// Check loads the service packages in dir without changing their go.mod,
// go.sum, or source. It compares direct imports and types to the agreed
// inventory. Errors report that Go could not load the packages, so a caller
// cannot mistake incomplete inspection for a clean check.
func Check(ctx context.Context, dir string, inventory Inventory) (_ []Finding, retErr error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open checked module: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	cfg := &packages.Config{
		Context: ctx,
		Dir:     dir,
		Mode:    packages.NeedName | packages.NeedImports | packages.NeedTypes | packages.NeedModule,
		Env: append(os.Environ(),
			"GOWORK=off", "GOPACKAGESDRIVER=off", "GOTOOLCHAIN=local",
		),
		BuildFlags: []string{"-mod=readonly"},
	}
	loaded, err := packages.Load(cfg, "./services/...")
	if err != nil {
		return nil, fmt.Errorf("load service packages: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var findings []Finding
	presentClients := make(map[string]bool)
	for _, pkg := range loaded {
		if len(pkg.Errors) > 0 {
			return nil, fmt.Errorf("load %s: %w", pkg.PkgPath, pkg.Errors[0])
		}
		if pkg.Module == nil || !pkg.Module.Main {
			return nil, fmt.Errorf("service package %s is outside the checked Go module", pkg.PkgPath)
		}
		module := pkg.Module.Path + "/"
		rel := strings.TrimPrefix(pkg.PkgPath, module)
		key, local, valid := servicePath(rel)
		service, known := inventory[key]
		if !valid || !known {
			findings = append(findings, Finding{
				Package: rel, Message: "package belongs to a service absent from the system design",
			})
			continue
		}
		client, isClient := clientName(local)
		if isClient {
			if !slices.Contains(service.Clients, client) {
				findings = append(findings, Finding{
					Package: rel, Message: fmt.Sprintf("client package %q has no declared C4 relationship", client),
				})
			} else if local == "clients/"+client {
				presentClients[rel] = true
				if slices.Contains(service.ExternalClients, client) {
					finding, err := checkExternalMock(root, pkg.PkgPath, rel)
					if err != nil {
						return nil, err
					}
					if finding != nil {
						findings = append(findings, *finding)
					}
				}
			}
			findings = append(findings, checkClientSignatures(pkg, rel, module+"gen")...)
		}
		inCommand := strings.HasPrefix(local, "cmd/")
		findings = append(findings, checkImports(pkg, module, rel, key, local, service, isClient || inCommand)...)
	}
	for key, service := range inventory {
		for _, client := range service.Clients {
			path := "services/" + key + "/clients/" + client
			if !presentClients[path] {
				findings = append(findings, Finding{Package: path, Message: "declared client package is missing"})
			}
		}
	}
	slices.SortFunc(findings, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(a.Package, b.Package), cmp.Compare(a.Symbol, b.Symbol), cmp.Compare(a.Message, b.Message))
	})
	return findings, nil
}

// checkExternalMock compares a checked external client's current interfaces
// with the mock that was generated before this check. It never writes files.
func checkExternalMock(root *os.Root, clientImport, rel string) (*Finding, error) {
	sourcePath := path.Join(rel, "client.go")
	source, err := root.ReadFile(sourcePath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", sourcePath, err)
	}
	expected, err := ExternalMock(source, clientImport)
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

// checkImports checks dependency edges even inside clients and binaries, while
// allowing those packages to link the generated transport and Pulse runtime.
func checkImports(
	pkg *packages.Package, module, rel, key, local string, service Service, wiring bool,
) []Finding {
	var findings []Finding
	for imported := range pkg.Imports {
		path, ownModule := strings.CutPrefix(imported, module)
		other, importedLocal, isService := servicePath(path)
		switch {
		case ownModule && isService && other != key && !(isDesign(local) && isDesign(importedLocal)):
			findings = append(findings, Finding{
				Package: rel, Message: fmt.Sprintf("imports %s from another service. Call it through services/%s/clients", imported, key),
			})
		case ownModule && !isDesign(local) &&
			(isDesign(path) || isService && isDesign(importedLocal) || path == "diagram" || strings.HasPrefix(path, "diagram/")):
			findings = append(findings, Finding{
				Package: rel, Message: fmt.Sprintf("imports authored design package %s. Runtime code uses the generated contract", imported),
			})
		case wiring:
			// Constructors and generated wrappers link transports privately.
		case ownModule && (path == "gen" || strings.HasPrefix(path, "gen/")) && !slices.Contains(service.Generated, path):
			findings = append(findings, Finding{
				Package: rel, Message: fmt.Sprintf("imports generated package %s outside this service's contract. Use a declared client", imported),
			})
		case imported == "goa.design/pulse" || strings.HasPrefix(imported, "goa.design/pulse/"):
			findings = append(findings, Finding{
				Package: rel, Message: fmt.Sprintf("imports %s directly. Use the service's generated Pulse client", imported),
			})
		}
	}
	return findings
}

// isDesign identifies authored DSL packages. The design compiler separately
// builds these packages without application implementations.
func isDesign(rel string) bool {
	return rel == "design" || strings.HasPrefix(rel, "design/")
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
