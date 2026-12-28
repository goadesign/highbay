// This file checks physical Go imports independently of the host's GOOS,
// build tags and test mode. Only Go's compiled package view supplies types.
package importguard

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/go/packages"

	"github.com/goadesign/highbay/internal/gomod"
)

type (
	// UnparsableSourceError reports a checked Go file whose package clause or
	// imports do not parse, so the scan cannot tell which packages it
	// imports. Go rejects the same file when it compiles it.
	UnparsableSourceError struct {
		// File is the module-relative path of the file.
		File string
		// Err is the parser's error.
		Err error
	}

	// moduleImports identifies packages in the main module and its explicit
	// in-module replacements. A replacement does not grant access to another
	// service or to private generated packages.
	moduleImports struct {
		main  string
		local map[string]string
		// entryDir identifies the Goa package selected in the committed module.
		entryDir string
		// reserved excludes service and module roots even on case-insensitive volumes.
		reserved map[string]bool
		// shared records the eligibility of each referenced package for this check.
		shared map[string]bool
		// source reads packages from the checked tree or the draft's project commit.
		source contractSource
		// services resolves actual package roots to their logical service key.
		services map[string]string
		// commands associates an exact project-owned command package with a service.
		commands map[string]string
	}

	// importScope distinguishes business code from the packages that wire its
	// transports and dependencies.
	importScope uint8
)

const (
	businessScope importScope = iota
	generatedWiringScope
	projectWiringScope
)

// Error names the file and the parser's reason.
func (e *UnparsableSourceError) Error() string {
	return fmt.Sprintf("read source imports of %s: %v", e.File, e.Err)
}

// Unwrap returns the parser's error.
func (e *UnparsableSourceError) Unwrap() error {
	return e.Err
}

// checkReplacementPackages verifies the root module resolves each changed
// package to the directory it will inspect and test.
func checkReplacementPackages(
	ctx context.Context, dir string, env []string, root *os.Root, modules moduleImports,
	serviceKey string, inventory Inventory, replacements []ReplacementPackage,
) ([]Finding, error) {
	if len(replacements) == 0 {
		return nil, nil
	}
	var patterns []string
	for _, pkg := range replacements {
		patterns = append(patterns, pkg.ImportPath)
	}
	config := goPackageConfig(ctx, dir, env)
	config.Mode = packages.NeedName | packages.NeedFiles | packages.NeedModule
	loaded, err := packages.Load(config, patterns...)
	if err != nil {
		return nil, fmt.Errorf("load changed replacement packages: %w", err)
	}
	resolved := make(map[string]string, len(loaded))
	for _, pkg := range loaded {
		if len(pkg.Errors) > 0 {
			return nil, fmt.Errorf("load changed package %s: %w", pkg.PkgPath, pkg.Errors[0])
		}
		if pkg.Module != nil && pkg.Module.Replace != nil {
			sub := strings.TrimPrefix(pkg.PkgPath, pkg.Module.Path)
			resolved[pkg.PkgPath] = filepath.Join(pkg.Module.Replace.Dir, filepath.FromSlash(sub))
		}
	}
	var findings []Finding
	for _, pkg := range replacements {
		if resolved[pkg.ImportPath] != filepath.Join(dir, filepath.FromSlash(pkg.Directory)) {
			return nil, fmt.Errorf("the root module does not resolve %s to changed directory %s", pkg.ImportPath, pkg.Directory)
		}
		issues, err := checkReplacementSources(root, modules, serviceKey, inventory, pkg)
		if err != nil {
			return nil, err
		}
		findings = append(findings, issues...)
	}
	return findings, nil
}

// readModuleImports identifies the main module and the in-module replacements
// declared at the root whose sources the guard may inspect.
func readModuleImports(root *os.Root, inventory Inventory, entryDir string) (moduleImports, error) {
	if info, err := root.Lstat("go.mod"); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return moduleImports{}, errors.New("checked go.mod is a symbolic link")
	}
	mod, err := root.ReadFile("go.mod")
	if err != nil {
		return moduleImports{}, fmt.Errorf("read checked go.mod: %w", err)
	}
	return parseModuleImports(mod, inventory.Locations(), localContracts{root}, entryDir)
}

// parseModuleImports uses the same project boundaries for a proposed design
// and the generated inventory that Build checks.
func parseModuleImports(
	mod []byte, locations map[string]ServiceLocation, source contractSource, entryDir string,
) (moduleImports, error) {
	manifest, err := modfile.Parse("go.mod", mod, nil)
	if err != nil {
		return moduleImports{}, fmt.Errorf("parse checked go.mod: %w", err)
	}
	if manifest.Module == nil {
		return moduleImports{}, errors.New("the checked go.mod must declare a module path")
	}
	modules := moduleImports{
		main: manifest.Module.Mod.Path, local: make(map[string]string), entryDir: entryDir,
		reserved: make(map[string]bool),
		shared:   make(map[string]bool),
		source:   source,
		services: make(map[string]string, len(locations)),
		commands: make(map[string]string),
	}
	for key, service := range locations {
		modules.services[service.Implementation] = key
		modules.reserved[strings.ToLower(service.Implementation)] = true
		if service.Composition == ProjectComposition {
			modules.commands[service.Command] = key
			modules.reserved[strings.ToLower(service.Command)] = true
		}
	}
	for _, r := range manifest.Require {
		if rel, ok := strings.CutPrefix(r.Mod.Path, modules.main+"/"); ok {
			modules.reserved[strings.ToLower(rel)] = true
		}
	}
	for _, r := range manifest.Replace {
		if rel, ok := strings.CutPrefix(r.Old.Path, modules.main+"/"); ok {
			modules.reserved[strings.ToLower(rel)] = true
		}
		if dir, inside := gomod.LocalReplacementDir(r.New.Path); r.New.Version == "" && inside {
			modules.local[r.Old.Path] = dir
			modules.reserved[strings.ToLower(dir)] = true
		}
	}
	return modules, nil
}

// checkServiceSources reads Go files in the main module's service packages.
// Nested modules are checked as replacements if the Builder changed them.
func checkServiceSources(
	ctx context.Context, root *os.Root, symlinks *symlinkChecker, inventory Inventory, modules moduleImports,
) ([]SourceFinding, error) {
	dirs := serviceSourceDirectories(modules)
	var findings []SourceFinding
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		err := walkServiceSourceDir(ctx, root, symlinks, dir, dirs[dir], func(name string) error {
			data, err := root.ReadFile(name)
			if err != nil {
				return err
			}
			issues, err := checkServiceSource(modules, name, data, inventory)
			findings = append(findings, issues...)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return findings, nil
}

// serviceSourceDirectories selects the roots of one ownership scan. The
// conventional services tree and implementation directories are recursive.
// An otherwise uncovered command is checked only in its own directory.
func serviceSourceDirectories(modules moduleImports) map[string]bool {
	serviceDirs := map[string]bool{"services": true}
	for dir := range modules.services {
		if !strings.HasPrefix(dir, "services/") {
			serviceDirs[dir] = true
		}
	}
	for dir := range modules.commands {
		if !strings.HasPrefix(dir, "services/") {
			covered := false
			for parent := dir; parent != "."; parent = path.Dir(parent) {
				if serviceDirs[parent] {
					covered = true
					break
				}
			}
			if !covered {
				serviceDirs[dir] = false
			}
		}
	}
	return serviceDirs
}

// walkServiceSourceDir visits the selected Go files under one root. Both
// ownership scans use the same nested-module, symlink and ignored-file rules.
func walkServiceSourceDir(
	ctx context.Context, root *os.Root, symlinks *symlinkChecker, dir string, recursive bool, visit func(string) error,
) error {
	if dir == "services" {
		if info, err := root.Lstat(dir); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			return errors.New("service directory services is a symbolic link")
		}
	}
	return fs.WalkDir(root.FS(), dir, func(name string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if name == "services" && errors.Is(walkErr, fs.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if entry.IsDir() {
			if !recursive && name != dir || name != "." && isSkippedPackageName(entry.Name()) {
				return fs.SkipDir
			}
			if name != "." {
				if _, err := root.Lstat(path.Join(name, "go.mod")); err == nil {
					return fs.SkipDir
				} else if !errors.Is(err, fs.ErrNotExist) {
					return err
				}
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return symlinks.validate(name)
		}
		if strings.HasSuffix(name, ".go") && !isSkippedPackageName(entry.Name()) {
			return visit(name)
		}
		return nil
	})
}

// checkReplacementSources checks every Go file in the changed package,
// including tests and platform-specific files. The package may use its own
// module, but it cannot use replacement routing to bypass service boundaries.
func checkReplacementSources(
	root *os.Root, modules moduleImports, serviceKey string, inventory Inventory, pkg ReplacementPackage,
) ([]Finding, error) {
	entries, err := fs.ReadDir(root.FS(), pkg.Directory)
	if err != nil {
		return nil, err
	}
	var findings []Finding
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || isSkippedPackageName(entry.Name()) {
			continue
		}
		name := path.Join(pkg.Directory, entry.Name())
		if !entry.Type().IsRegular() {
			return nil, fmt.Errorf("replacement source %s must be a regular file", name)
		}
		data, err := root.ReadFile(name)
		if err != nil {
			return nil, err
		}
		if key, _, owned := modules.serviceAt(pkg.Directory); owned && (serviceKey == "" || key == serviceKey) {
			issues, err := checkServiceSource(modules, name, data, inventory)
			if err != nil {
				return nil, err
			}
			findings = append(findings, sourceFindings(issues)...)
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, data, parser.ImportsOnly|parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("read replacement imports: %w", err)
		}
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return nil, err
			}
			if rel, within := modules.directory(imported); within && modules.protectedModuleDirectory(rel) {
				findings = append(findings, Finding{Package: pkg.Directory, File: name,
					Message: fmt.Sprintf("replacement package imports %s from the main module's service or contract tree", imported)})
			}
		}
	}
	return findings, nil
}

// isSkippedPackageName follows Go's directory and permanently ignored file
// conventions. Platform-specific, tagged and test Go files stay in scope.
func isSkippedPackageName(name string) bool {
	return name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

// checkServiceSource classifies one source file and validates all its imports.
// A refused location is one whole-file finding that pins the file's content,
// because the early refusal leaves its imports unjudged. A file in a service
// design folder that no service owns is still a design, so the design rules
// judge its imports.
func checkServiceSource(modules moduleImports, name string, data []byte, inventory Inventory) ([]SourceFinding, error) {
	rel := path.Dir(name)
	key, local, valid := modules.serviceAt(rel)
	service, known := inventory[key]
	whole := func(owner string, rule SourceRule, msg string) []SourceFinding {
		issue := SourceIssue{Rule: rule, Service: owner, File: name, Content: contentDigest(data)}
		return []SourceFinding{{SourceIssue: issue, Message: msg}}
	}
	if !valid || !known {
		if rel == modules.entryDir {
			return modules.checkServiceImports(name, data, "", "", Service{}, false)
		}
		if design, ok := serviceDesignFolder(rel); ok {
			return modules.checkServiceImports(name, data, "", design, Service{}, false)
		}
		return whole("", RuleUnknownService, "no declared service owns this package. "+
			"Declare its service and location in the design and regenerate the service inventory, or move unrelated code out of services/."), nil
	}
	if local == "clients" {
		return whole(key, RuleLooseClientSource, "this Go file sits directly in clients/ without a client package. "+
			"Use the generated package for a declared dependency. Put external client code in its declared package."), nil
	}
	wiring := false
	if client, isClient := clientName(local); isClient {
		clientRoot := "clients/" + client
		switch {
		case !slices.Contains(service.Clients, client):
			return whole(key, RuleUndeclaredClient, fmt.Sprintf("client package %q has no matching dependency in the architecture model. "+
				"Declare the call or how the service uses a stream or worker pool, then regenerate the service inventory.", client)), nil
		case local != clientRoot && local != clientRoot+"/mocks":
			return whole(key, RuleClientLayout, fmt.Sprintf("%s allows only the client and its mocks subpackage. "+
				"Move helper packages outside clients/ into this service.", clientRoot)), nil
		case local == clientRoot+"/mocks" && path.Base(name) != "mock_gen.go":
			return whole(key, RuleMockLayout, "mocks/ allows only mock_gen.go. "+
				"Move custom test code to the calling service outside clients/."), nil
		case !slices.Contains(service.ExternalClients, client):
			if !strings.HasSuffix(name, "_gen.go") {
				return whole(key, RuleInternalClientSource, "internal client packages contain only generated Go files. "+
					"Move custom logic into the calling service and use its generated client."), nil
			}
			wiring = local == clientRoot
		}
	}
	return modules.checkServiceImports(name, data, key, local, service, wiring)
}

// checkServiceImports gives each occurrence the same identity in the project
// review, the draft and the built service, independent of any other edits.
func (modules moduleImports) checkServiceImports(
	name string, data []byte, key, local string, service Service, wiring bool,
) ([]SourceFinding, error) {
	rel := path.Dir(name)
	file, err := parser.ParseFile(token.NewFileSet(), name, data, parser.ImportsOnly|parser.SkipObjectResolution)
	if err != nil {
		return nil, &UnparsableSourceError{File: name, Err: err}
	}
	var scope importScope
	switch {
	case service.Composition == ProjectComposition && rel == service.Command:
		scope = projectWiringScope
	case wiring || rel == service.Command && file.Name.Name == "main":
		scope = generatedWiringScope
	}
	var findings []SourceFinding
	design := rel == modules.entryDir || isDesign(local)
	for _, spec := range file.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("read import in %s: %w", name, err)
		}
		rule, msg, err := modules.checkImport(imported, key, design, service, scope)
		if err != nil {
			return nil, fmt.Errorf("inspect %s imported by %s: %w", imported, name, err)
		}
		if rule != "" {
			issue := SourceIssue{Rule: rule, Service: key, File: name, Imported: imported}
			findings = append(findings, SourceFinding{SourceIssue: issue, Message: msg})
		}
	}
	return findings, nil
}

// checkImport checks service and generated boundaries before considering
// whether an otherwise unrelated package contains shareable scalar constants.
func (modules moduleImports) checkImport(
	imported, key string, design bool, service Service, scope importScope,
) (SourceRule, string, error) {
	dependency, relative := modules.directory(imported)
	if relative {
		other, importedLocal, declared := modules.serviceAt(dependency)
		_, fallbackLocal, belowServices := servicePath(dependency)
		if !declared {
			importedLocal = fallbackLocal
		}
		isService := declared || belowServices
		authored := path.Clean(dependency) == modules.entryDir || isDesign(dependency) ||
			dependency == "diagram" || strings.HasPrefix(dependency, "diagram/")
		switch {
		case isService && (!declared || other != key) && !(design && (authored || isDesign(importedLocal))):
			// A design describes the service and calls nothing, so it is
			// pointed at the packages a design can share instead of a client.
			// A design no service owns has no service to call another.
			if design && key == "" {
				return RuleOtherService, fmt.Sprintf("imports %s, which is service code, not a design. A design can "+
					"import a service's design package or a shared constants package", imported), nil
			}
			if design {
				return RuleOtherService, fmt.Sprintf("imports %s from another service. A design can import another "+
					"service's design package or a shared constants package", imported), nil
			}
			return RuleOtherService, fmt.Sprintf("imports %s from another service. Call it through %s/clients", imported, service.Implementation), nil
		case !design && (authored || isService && isDesign(importedLocal)):
			return RuleAuthoredDesign, fmt.Sprintf("imports authored design package %s. Runtime code uses the generated contract", imported), nil
		case (isService || authored || dependency == "gen" || strings.HasPrefix(dependency, "gen/")) &&
			slices.ContainsFunc(strings.Split(dependency, "/"), isSkippedPackageName):
			return RuleIgnoredSource, fmt.Sprintf("imports %s from a fixture or ignored directory. "+
				"Read fixture data from files. Put Go helpers in an ordinary source package in the service that owns them.", imported), nil
		case isService || authored:
			return "", "", nil
		case dependency == "gen" || strings.HasPrefix(dependency, "gen/"):
			if scope != businessScope || dependency == service.ServicePackage ||
				strings.HasPrefix(dependency, service.ServicePackage+"/") || slices.Contains(service.Generated, dependency) {
				return "", "", nil
			}
			return RuleForeignGenerated, fmt.Sprintf("imports generated package %s outside this service's contract. Use a declared client", imported), nil
		default:
			if scope == projectWiringScope {
				return "", "", nil
			}
			if shared, err := modules.sharedContract(dependency); err != nil || shared {
				return "", "", err
			}
			return RuleModulePackage, fmt.Sprintf("imports module package %s outside this service's directory and generated contract. "+
				"Keep service logic in the service that owns it. Share constants through a package that meets the shared constants rules.", imported), nil
		}
	}
	if scope == businessScope && (imported == "goa.design/pulse" || strings.HasPrefix(imported, "goa.design/pulse/")) {
		return RuleDirectPulse, fmt.Sprintf("imports %s directly. Use the service's generated Pulse client", imported), nil
	}
	return "", "", nil
}

// directory maps packages in protected source trees to their module-relative
// path. A separate library module keeps its own import boundary even when the
// module path shares the main module's prefix.
func (m moduleImports) directory(imported string) (string, bool) {
	if imported == m.main {
		return "", true
	}
	rel, within := strings.CutPrefix(imported, m.main+"/")
	if within && m.protectedModuleDirectory(rel) {
		return rel, true
	}
	var best, physical string
	for module, dir := range m.local {
		sub, matches := strings.CutPrefix(imported, module+"/")
		if len(module) > len(best) && (matches || imported == module) {
			best, physical = module, dir
			if matches {
				physical = path.Join(dir, sub)
			}
		}
	}
	if best != "" {
		return physical, m.protectedModuleDirectory(physical)
	}
	return rel, within
}

// serviceAt classifies a path by its recorded service root. Undeclared
// folders beneath services stay inside the service import boundary.
func (m moduleImports) serviceAt(rel string) (key, local string, found bool) {
	if key, known := m.commands[rel]; known {
		return key, "cmd", true
	}
	for dir := rel; dir != "."; dir = path.Dir(dir) {
		if key, known := m.services[dir]; known {
			local := strings.TrimPrefix(strings.TrimPrefix(rel, dir), "/")
			return key, local, true
		}
	}
	return "", "", false
}

// protectedModuleDirectory identifies the service and contract trees that
// packages reached through local replacements cannot bypass.
func (m moduleImports) protectedModuleDirectory(rel string) bool {
	_, _, service := m.serviceAt(rel)
	first, _, _ := strings.Cut(rel, "/")
	return path.Clean(rel) == m.entryDir || service || first == "services" || first == "gen" ||
		first == "design" || first == "diagram"
}
