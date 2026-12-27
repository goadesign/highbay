// This file recognizes a Highbay test module from the project's manifests.
package designeval

import (
	"fmt"
	"path"

	"github.com/goadesign/highbay/internal/gomod"
	"golang.org/x/mod/modfile"
)

// SuiteCommandFromManifests returns the command package, relative to eval/,
// for a project and its adjacent Highbay test module. Build and check callers
// pass manifests from the same commit or held directory. Missing, invalid or
// mismatched declarations are refused without loading dependencies.
func SuiteCommandFromManifests(rootGoMod, evalGoMod []byte) (string, error) {
	parent, err := declaredModulePath("go.mod", rootGoMod)
	if err != nil {
		return "", err
	}
	evalFile := path.Join(gomod.TestModuleDir, "go.mod")
	suite, err := declaredModulePath(evalFile, evalGoMod)
	if err != nil {
		return "", err
	}
	if want := gomod.TestModulePath(parent); suite != want {
		return "", fmt.Errorf("%s declares module %q, want %q", evalFile, suite, want)
	}
	return SuiteCommandPackage(parent), nil
}

// declaredModulePath reads a Go module declaration and validates it for use
// through a local replacement in the design compiler.
func declaredModulePath(file string, content []byte) (string, error) {
	mod, err := modfile.ParseLax(file, content, nil)
	if err != nil {
		return "", fmt.Errorf("parse %s: %w", file, err)
	}
	if mod.Module == nil || mod.Module.Mod.Path == "" {
		return "", fmt.Errorf("%s does not declare a module path", file)
	}
	if _, err := gomod.LocalModuleMajor(mod.Module.Mod.Path); err != nil {
		return "", fmt.Errorf("%s module: %w", file, err)
	}
	return mod.Module.Mod.Path, nil
}
