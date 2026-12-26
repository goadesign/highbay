// This file checks the dependency versions Go selected for a project.
// Discover, Current design, and the evaluator use the same minimums.
package designeval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
)

type (
	// ModuleFloorBlock identifies a Go-selected module version that Highbay's
	// current evaluator cannot use.
	ModuleFloorBlock struct {
		// Module is the dependency path named by the project.
		Module string
		// ResolvedVersion is the effective version, including any versioned replacement.
		ResolvedVersion string
		// UpdateVersion is the version Highbay uses for the dependency update.
		UpdateVersion string
	}

	// ModuleManifestParseError locates a parse failure in the main go.mod
	// supplied to InspectModuleFloors. The original diagnostic remains available
	// to Go callers. The line alone is suitable for a repository finding.
	ModuleManifestParseError struct {
		// Line is the one-based line of the reported parse failure.
		Line int
		// cause is the original diagnostic, which can quote input.
		cause error
	}

	// moduleUpgradeError reports that a target module resolves an older
	// generator/DSL module than 4-layer System Studio requires, or replaces
	// goa.design/goa/v3 with a tree lacking generator.RegisterPluginLast / Plan.
	moduleUpgradeError struct {
		// upgrades lists deterministic "GOWORK=off go get <module>@<version>" commands.
		upgrades []string
		// detail describes each incompatible module selection or missing export.
		detail string
		// floors pair each incompatible selection with its update target.
		floors []ModuleFloorBlock
	}

	// listedPackage is the subset of `go list -json` used to inspect source files
	// of a resolved dependency package without compiling or executing it.
	listedPackage struct {
		// Dir is the resolved directory holding the package's source files.
		Dir string
		// GoFiles lists the non-test .go source filenames in Dir.
		GoFiles []string
	}
)

const (
	// minimumGoaVersion adds CompleteSources, which suite generation uses.
	// It also provides the Plan, RegisterPluginLast, and Sources exports.
	minimumGoaVersion = "v3.35.1-0.20261103205041-35e789e8f9b1"
	// minimumGoaAIVersion provides the MCP ToolContract the evaluator and
	// generator use to read tool argument and result shapes. The evaluator
	// builds a target that does not require goa-ai with this release.
	minimumGoaAIVersion = "v0.91.0"
	// minimumModelVersion provides the stable keys and relationship
	// contracts the evaluator and generator read from Model designs.
	minimumModelVersion = "v1.16.12-0.20261202183701-121f780f5bae"
	// minimumStoryVersion provides the causal expressions read by the evaluator.
	minimumStoryVersion = "v0.0.0-20261206235228-f92b7124876d"
)

// systemModuleMinimums are the dependencies whose selected versions the
// evaluator checks before loading the design harness.
var systemModuleMinimums = [...]struct {
	module  string
	version string
}{
	{harnessGoaModule, minimumGoaVersion},
	{harnessGoaAIModule, minimumGoaAIVersion},
	{harnessModelModule, minimumModelVersion},
	{harnessStoryModule, minimumStoryVersion},
}

// ModuleFloorPolicy identifies the compatibility minimums and proposed repair
// versions this evaluator applies to a committed module graph.
func ModuleFloorPolicy() (string, error) {
	mod, err := evaluatorGoMod()
	if err != nil {
		return "", err
	}
	versions := make(map[string]string, len(systemModuleMinimums))
	for _, minimum := range systemModuleMinimums {
		update, ok := requiredVersion(mod, minimum.module)
		if !ok {
			return "", fmt.Errorf("evaluator go.mod does not require %s", minimum.module)
		}
		versions[minimum.module] = minimum.version + " " + update
	}
	return SnapshotDigest(versions), nil
}

// ModuleFloorBlocks returns the version failures from an evaluation error.
// Other failures, such as a local replacement missing generator exports, have
// no version comparison to show.
func ModuleFloorBlocks(err error) []ModuleFloorBlock {
	var upgrade *moduleUpgradeError
	if errors.As(err, &upgrade) {
		return upgrade.floors
	}
	return nil
}

// InspectModuleFloors selects dependencies from the project's committed
// manifests, including its local replacement manifests. Go checks the full
// dependency graph and reads version information only for the modules that
// match the declared floor paths, or the main module's path when none is
// declared, including modules nested under them. This check does not load
// packages or execute authored Go code.
func (e *Evaluator) InspectModuleFloors(
	ctx context.Context, manifests map[string]string, source ModuleSource,
) ([]ModuleFloorBlock, error) {
	if err := validateModuleManifests(manifests); err != nil {
		return nil, err
	}
	mod, err := parseSnapshotModule(manifests, nil)
	if err != nil {
		var parsed modfile.ErrorList
		if errors.As(err, &parsed) {
			for _, diagnostic := range parsed {
				if diagnostic.Pos.Line > 0 {
					return nil, &ModuleManifestParseError{Line: diagnostic.Pos.Line, cause: err}
				}
			}
		}
		return nil, err
	}
	evalMod, err := evaluatorGoMod()
	if err != nil {
		return nil, err
	}
	paths := declaredModuleFloorPaths(mod)
	if len(paths) == 0 {
		// The main module's pattern checks the graph even when there is
		// no dependency version to compare.
		paths = []string{mod.Module.Mod.Path}
	}
	var blocks []ModuleFloorBlock
	err = e.admitted(ctx, func(ctx context.Context, workDir string) (err error) {
		dir, err := os.MkdirTemp(workDir, "module-floors-")
		if err != nil {
			return err
		}
		defer func() { err = releaseTemp(dir, filepath.Join(dir, "artifacts"), err) }()
		tc, err := resolveToolchainEnv(ctx)
		if err != nil {
			return err
		}
		if err := stageSnapshot(dir, manifests); err != nil {
			return err
		}
		if _, err := stagePackageInputs(ctx, dir, mod, source, nil, nil); err != nil {
			return err
		}
		gocmd := goCommand{bin: filepath.Join(tc.goroot, "bin", "go"), modCache: tc.modCache}
		resolved, err := gocmd.listModulePaths(ctx, dir, filepath.Join(dir, "modules.log"), paths[0], paths[1:]...)
		if err != nil {
			return fmt.Errorf("resolve committed dependencies: %w", err)
		}
		blocks, err = systemModuleFloorBlocks(evalMod, mod, resolved)
		return err
	})
	return blocks, err
}

// Error keeps the parser diagnostic for callers that already handle it.
func (e *ModuleManifestParseError) Error() string { return e.cause.Error() }

// Unwrap preserves the original parse failure.
func (e *ModuleManifestParseError) Unwrap() error { return e.cause }

// declaredModuleFloorPaths selects the compatibility modules this manifest
// actually requires. A transitive module alone does not impose a floor.
func declaredModuleFloorPaths(mod *modfile.File) []string {
	var paths []string
	for _, minimum := range systemModuleMinimums {
		if _, declared := requiredVersion(mod, minimum.module); declared {
			paths = append(paths, minimum.module)
		}
	}
	return paths
}

// CheckSystemModuleCompatibility verifies that the staged module in dir resolves
// at least Highbay's minimum supported generator versions (respecting Replace)
// for goa/v3, goa-ai, and any loaded model/story modules, and probes the
// resolved goa.design/goa/v3/codegen/generator package source to confirm both
// RegisterPluginLast and Plan exist before compiling any harness binary.
func CheckSystemModuleCompatibility(
	ctx context.Context,
	gocmd goCommand,
	dir, logDir string,
	evalMod, harnessMod *modfile.File,
	resolved map[string]listedModule,
) error {
	if err := checkSystemModuleFloors(evalMod, harnessMod, resolved); err != nil {
		return err
	}
	goaUpdate, ok := requiredVersion(evalMod, harnessGoaModule)
	if !ok {
		return fmt.Errorf("evaluator go.mod does not require %s", harnessGoaModule)
	}
	var details []string
	var upgrades []string
	if _, present := resolved[harnessGoaModule]; !present {
		details = append(details, fmt.Sprintf("%s is not resolved (add %s)", harnessGoaModule, goaUpdate))
		upgrades = append(upgrades, moduleUpgradeCommand(harnessGoaModule, goaUpdate, listedModule{}))
	}

	if goaMod, hasGoa := resolved[harnessGoaModule]; hasGoa {
		if missing, err := probeGoaGeneratorExports(ctx, gocmd, dir, logDir); err != nil {
			return fmt.Errorf("probe %s/codegen/generator exports: %w", harnessGoaModule, err)
		} else if len(missing) > 0 {
			if goaMod.Replace != nil {
				details = append(details, fmt.Sprintf(
					"%s/codegen/generator (active replace %s; upgrade the replaced %s checkout/fork or drop the replace directive) lacks required export(s): %s",
					harnessGoaModule,
					describeCompatModule(goaMod),
					harnessGoaModule,
					strings.Join(missing, ", "),
				))
			} else {
				details = append(details, fmt.Sprintf(
					"%s/codegen/generator lacks required export(s): %s",
					harnessGoaModule,
					strings.Join(missing, ", "),
				))
			}
			upgrades = append(upgrades, moduleUpgradeCommand(harnessGoaModule, goaUpdate, goaMod))
		}
	}

	if len(details) == 0 {
		return nil
	}
	return &moduleUpgradeError{
		upgrades: upgrades,
		detail:   strings.Join(details, "; "),
	}
}

// checkSystemModuleFloors reports version failures before Go can select
// different versions while loading the evaluator harness.
func checkSystemModuleFloors(evalMod, mod *modfile.File, resolved map[string]listedModule) error {
	floors, err := systemModuleFloorBlocks(evalMod, mod, resolved)
	if err != nil {
		return err
	}
	if len(floors) == 0 {
		return nil
	}
	var details, upgrades []string
	for _, block := range floors {
		got := resolved[block.Module]
		detail := fmt.Sprintf("%s resolves %s (update to %s", block.Module, describeCompatModule(got), block.UpdateVersion)
		if got.Replace != nil {
			detail += fmt.Sprintf("; upgrade the replaced %s checkout/fork or drop the replace directive", block.Module)
		}
		details = append(details, detail+")")
		upgrades = append(upgrades, moduleUpgradeCommand(block.Module, block.UpdateVersion, got))
	}
	return &moduleUpgradeError{upgrades: upgrades, detail: strings.Join(details, "; "), floors: floors}
}

// moduleUpgradeCommand preserves the CLI guidance for repairing Go's selection.
func moduleUpgradeCommand(module, updateVersion string, resolved listedModule) string {
	get := "GOWORK=off go get " + module + "@" + updateVersion
	if resolved.Replace == nil {
		return get
	}
	drop := "GOWORK=off go mod edit -dropreplace=" + module
	if resolved.Version != "" {
		drop += " -dropreplace=" + module + "@" + resolved.Version
	}
	return drop + " && " + get
}

// systemModuleFloorBlocks compares the effective Go versions of the modules
// this manifest requires. Go's wider graph may also show a dependency of an
// unrelated package, such as Goa-AI under the project's runtime library.
// Main modules and local directories have no selected version to compare.
// A blocked dependency receives the update version from Highbay's go.mod.
func systemModuleFloorBlocks(
	evalMod, mod *modfile.File, resolved map[string]listedModule,
) ([]ModuleFloorBlock, error) {
	var blocks []ModuleFloorBlock
	for _, minimum := range systemModuleMinimums {
		_, belongs := requiredVersion(mod, minimum.module)
		if !belongs {
			continue
		}
		got, present := resolved[minimum.module]
		if !present {
			return nil, fmt.Errorf("declared dependency %s has no resolved module", minimum.module)
		}
		if got.Main {
			continue
		}
		version, local := effectiveModuleVersion(got)
		if local || semver.Compare(version, minimum.version) >= 0 {
			continue
		}
		updateVersion, ok := requiredVersion(evalMod, minimum.module)
		if !ok {
			return nil, fmt.Errorf("evaluator go.mod does not require %s", minimum.module)
		}
		blocks = append(blocks, ModuleFloorBlock{
			Module: minimum.module, ResolvedVersion: version, UpdateVersion: updateVersion,
		})
	}
	return blocks, nil
}

// describeCompatModule formats a resolved module selection and any active
// replace directive without leaking absolute host filesystem paths.
func describeCompatModule(m listedModule) string {
	if m.Replace == nil {
		return m.Version
	}
	target := m.Replace.Path
	if filepath.IsAbs(target) {
		target = "local directory"
	} else if m.Replace.Version != "" {
		target = m.Replace.Path + "@" + m.Replace.Version
	}
	if m.Version == "" {
		return "=> " + target
	}
	return m.Version + " => " + target
}

// effectiveModuleVersion returns the version selected after applying any
// Replace directive, reporting isLocalDirReplace=true when Replace points to a
// local filesystem directory without a module version.
func effectiveModuleVersion(m listedModule) (version string, isLocalDirReplace bool) {
	if m.Replace != nil {
		if m.Replace.Version == "" {
			return "", true
		}
		return m.Replace.Version, false
	}
	return m.Version, false
}

// probeGoaGeneratorExports parses the Go source files of the resolved
// goa.design/goa/v3/codegen/generator package and returns any missing symbol
// names from {RegisterPluginLast, Plan}.
func probeGoaGeneratorExports(
	ctx context.Context, gocmd goCommand, dir, logDir string,
) ([]string, error) {
	logPath := filepath.Join(logDir, "probe-goa-generator.log")
	outPath := logPath + ".json"
	if err := gocmd.runTo(
		ctx, dir, logPath, outPath,
		"list", "-mod=readonly", "-json", harnessGoaModule+"/codegen/generator",
	); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		return nil, err
	}
	var pkg listedPackage
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return nil, fmt.Errorf("decode generator package metadata: %w", err)
	}

	foundFunc := false
	foundPlan := false
	fset := token.NewFileSet()
	for _, name := range pkg.GoFiles {
		fileAST, parseErr := parser.ParseFile(fset, filepath.Join(pkg.Dir, name), nil, 0)
		if parseErr != nil {
			return nil, fmt.Errorf("parse %s: %w", name, parseErr)
		}
		for _, decl := range fileAST.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && d.Name.Name == "RegisterPluginLast" {
					foundFunc = true
				}
			case *ast.GenDecl:
				if d.Tok != token.TYPE {
					continue
				}
				for _, spec := range d.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok && ts.Name.Name == "Plan" {
						foundPlan = true
					}
				}
			}
		}
	}

	var missing []string
	if !foundFunc {
		missing = append(missing, "RegisterPluginLast")
	}
	if !foundPlan {
		missing = append(missing, "Plan")
	}
	slices.Sort(missing)
	return missing, nil
}

// Error returns the complete incompatibility explanation and upgrade step.
func (e *moduleUpgradeError) Error() string {
	return fmt.Sprintf(
		"target module dependencies are older than Highbay requires (%s); run: %s",
		e.detail,
		strings.Join(e.upgrades, " && "),
	)
}
