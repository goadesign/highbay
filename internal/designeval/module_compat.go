// This file implements the Wave 1.5 pre-DSL module version and Goa generator
// API probe (Plan §1.2): before compiling or running a 4-layer system/suite
// harness, it verifies effective resolved module versions (respecting Replace)
// and inspects goa.design/goa/v3/codegen/generator's Go AST exports so targets
// lacking RegisterPluginLast or Plan fail fast with an exact go get command.
package designeval

import (
	"context"
	"encoding/json"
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
	// moduleUpgradeError reports that a target module resolves an older
	// generator/DSL module than 4-layer System Studio requires, or replaces
	// goa.design/goa/v3 with a tree lacking generator.RegisterPluginLast / Plan.
	moduleUpgradeError struct {
		// upgrades lists deterministic "GOWORK=off go get <module>@<version>" commands.
		upgrades []string
		// detail describes each incompatible module selection or missing export.
		detail string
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

// CheckSystemModuleCompatibility verifies that the staged module in dir resolves
// at least Highbay's minimum supported generator versions (respecting Replace)
// for goa/v3, goa-ai, and any loaded model/story modules, and probes the
// resolved goa.design/goa/v3/codegen/generator package source to confirm both
// RegisterPluginLast and Plan exist before compiling any harness binary.
func CheckSystemModuleCompatibility(
	ctx context.Context,
	gocmd goCommand,
	dir, logDir string,
	evalMod *modfile.File,
	resolved map[string]listedModule,
) error {
	var details []string
	var upgrades []string
	seenUpgrade := map[string]bool{}
	addUpgrade := func(modPath, wantVersion string) {
		if seenUpgrade[modPath] || wantVersion == "" {
			return
		}
		seenUpgrade[modPath] = true
		upgrades = append(upgrades, fmt.Sprintf("GOWORK=off go get %s@%s", modPath, wantVersion))
	}

	checkMod := func(modPath string, requiredWhenPresentOnly bool) {
		wantVersion, ok := requiredVersion(evalMod, modPath)
		if !ok {
			return
		}
		got, present := resolved[modPath]
		if !present {
			if !requiredWhenPresentOnly {
				details = append(details, fmt.Sprintf("%s is not resolved (need >= %s)", modPath, wantVersion))
				addUpgrade(modPath, wantVersion)
			}
			return
		}
		if got.Main {
			return
		}
		effVersion, isLocalDirReplace := effectiveModuleVersion(got)
		if isLocalDirReplace {
			return
		}
		if effVersion == "" || !semver.IsValid(effVersion) || semver.Compare(effVersion, wantVersion) < 0 {
			details = append(details, fmt.Sprintf("%s resolves %s (need >= %s)", modPath, describe(got), wantVersion))
			addUpgrade(modPath, wantVersion)
		}
	}

	checkMod(harnessGoaModule, false)
	checkMod(harnessGoaAIModule, true)
	checkMod(harnessModelModule, true)
	checkMod(harnessStoryModule, true)

	if _, hasGoa := resolved[harnessGoaModule]; hasGoa {
		if missing, err := probeGoaGeneratorExports(ctx, gocmd, dir, logDir); err != nil {
			return fmt.Errorf("probe %s/codegen/generator exports: %w", harnessGoaModule, err)
		} else if len(missing) > 0 {
			wantGoa, hasWantGoa := requiredVersion(evalMod, harnessGoaModule)
			details = append(details, fmt.Sprintf(
				"%s/codegen/generator lacks required export(s): %s",
				harnessGoaModule,
				strings.Join(missing, ", "),
			))
			if hasWantGoa {
				addUpgrade(harnessGoaModule, wantGoa)
			}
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
		"target module dependencies are older than 4-layer System Studio requires (%s); run: %s",
		e.detail,
		strings.Join(e.upgrades, " && "),
	)
}
