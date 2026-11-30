// This file checks physical Go imports independently of the host's GOOS,
// build tags and test mode. Only Go's compiled package view supplies types.
package importguard

import (
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
)

// checkServiceSources reads every package source below services/. Test data
// and vendored packages keep Go's ordinary package-discovery semantics.
func checkServiceSources(root *os.Root, symlinks *symlinkChecker, inventory Inventory) ([]Finding, error) {
	if info, err := root.Lstat("go.mod"); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return nil, errors.New("checked go.mod is a symbolic link")
	}
	mod, err := root.ReadFile("go.mod")
	if err != nil {
		return nil, fmt.Errorf("read checked go.mod: %w", err)
	}
	module := modfile.ModulePath(mod)
	if module == "" {
		return nil, errors.New("the checked go.mod must declare a module path")
	}
	if info, err := root.Lstat("services"); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return nil, errors.New("service directory services is a symbolic link")
	}
	var findings []Finding
	err = fs.WalkDir(root.FS(), "services", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if name == "services" && errors.Is(walkErr, fs.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if entry.IsDir() {
			if isSkippedPackageName(entry.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return symlinks.validate(name)
		}
		if strings.HasSuffix(name, ".go") && !isSkippedPackageName(entry.Name()) {
			issues, err := checkServiceSource(root, module, name, inventory)
			findings = append(findings, issues...)
			return err
		}
		return nil
	})
	return findings, err
}

// isSkippedPackageName follows Go's directory and permanently ignored file
// conventions. Platform-specific, tagged and test Go files stay in scope.
func isSkippedPackageName(name string) bool {
	return name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

// checkServiceSource classifies one source file and validates all its imports.
func checkServiceSource(root *os.Root, module, name string, inventory Inventory) ([]Finding, error) {
	rel := path.Dir(name)
	key, local, valid := servicePath(rel)
	service, known := inventory[key]
	issue := func(msg string) Finding { return Finding{Package: rel, File: name, Message: msg} }
	if !valid || !known {
		return []Finding{issue("package belongs to a service absent from the system design")}, nil
	}
	if local == "clients" {
		return []Finding{issue("client source must belong to a declared client package")}, nil
	}
	wiring := false
	if client, isClient := clientName(local); isClient {
		clientRoot := "clients/" + client
		switch {
		case !slices.Contains(service.Clients, client):
			return []Finding{issue(fmt.Sprintf("client package %q has no declared C4 relationship", client))}, nil
		case local != clientRoot && local != clientRoot+"/mocks":
			return []Finding{issue("client packages may contain only the client and its generated mocks")}, nil
		case local == clientRoot+"/mocks" && path.Base(name) != "mock_gen.go":
			return []Finding{issue("the mocks package contains only its generated mock")}, nil
		case !slices.Contains(service.ExternalClients, client):
			if !strings.HasSuffix(name, "_gen.go") {
				return []Finding{issue("internal client packages contain only generated source")}, nil
			}
			wiring = local == clientRoot
		}
	}
	data, err := root.ReadFile(name)
	if err != nil {
		return nil, err
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, data, parser.ImportsOnly|parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("read source imports: %w", err)
	}
	wiring = wiring || local == "cmd/"+key && file.Name.Name == "main"
	var findings []Finding
	for _, spec := range file.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("read import in %s: %w", name, err)
		}
		if msg := checkImport(imported, module, key, local, service, wiring); msg != "" {
			findings = append(findings, issue(msg))
		}
	}
	return findings, nil
}

// checkImport enforces one dependency at its authored source. Business files
// can reach only their own service tree and exact generated contract packages.
func checkImport(imported, module, key, local string, service Service, wiring bool) string {
	dependency, relative := strings.CutPrefix(imported, module+"/")
	if relative || imported == module {
		other, importedLocal, isService := servicePath(dependency)
		authored := isDesign(dependency) || dependency == "diagram" || strings.HasPrefix(dependency, "diagram/")
		switch {
		case isService && other != key && !(isDesign(local) && isDesign(importedLocal)):
			return fmt.Sprintf("imports %s from another service. Call it through services/%s/clients", imported, key)
		case !isDesign(local) && (authored || isService && isDesign(importedLocal)):
			return fmt.Sprintf("imports authored design package %s. Runtime code uses the generated contract", imported)
		case (isService && slices.ContainsFunc(strings.Split(importedLocal, "/"), isSkippedPackageName)) ||
			(authored && slices.ContainsFunc(strings.Split(dependency, "/"), isSkippedPackageName)):
			return fmt.Sprintf("imports %s from a directory intended for fixtures or ignored source", imported)
		case isService || authored:
			return ""
		case dependency == "gen" || strings.HasPrefix(dependency, "gen/"):
			if wiring || dependency == service.ServicePackage ||
				strings.HasPrefix(dependency, service.ServicePackage+"/") || slices.Contains(service.Generated, dependency) {
				return ""
			}
			return fmt.Sprintf("imports generated package %s outside this service's contract. Use a declared client", imported)
		default:
			return fmt.Sprintf("imports module package %s outside this service's directory and generated contract", imported)
		}
	}
	if !wiring && (imported == "goa.design/pulse" || strings.HasPrefix(imported, "goa.design/pulse/")) {
		return fmt.Sprintf("imports %s directly. Use the service's generated Pulse client", imported)
	}
	return ""
}
