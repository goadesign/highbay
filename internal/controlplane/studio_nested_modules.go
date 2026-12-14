// This file assigns changes in existing nested Go modules to the root build.
package controlplane

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/goadesign/highbay/internal/gomod"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/scaffold"
)

// studioNestedChanges selects root-importable packages changed by the Builder.
// A change inside an independent module cannot be checked from this slice.
func studioNestedChanges(
	goMod []byte, baseModules, changed []string,
) ([]importguard.ReplacementPackage, string, error) {
	if len(baseModules) == 0 || len(changed) == 0 {
		return nil, "", nil
	}
	manifest, err := modfile.Parse("go.mod", goMod, nil)
	if err != nil {
		return nil, "", err
	}
	replacements := make(map[string]string)
	for _, replacement := range manifest.Replace {
		if dir, inside := gomod.LocalReplacementDir(replacement.New.Path); replacement.New.Version == "" && inside {
			replacements[dir] = replacement.Old.Path
		}
	}
	slices.Sort(changed)
	var packages []importguard.ReplacementPackage
	seen := make(map[string]bool)
	for _, file := range changed {
		var nested string
		for _, dir := range baseModules {
			if len(dir) > len(nested) && strings.HasPrefix(file, dir+"/") {
				nested = dir
			}
		}
		if nested == "" || nested == scaffold.SuiteDir {
			continue
		}
		module, allowed := replacements[nested]
		if !allowed {
			return nil, fmt.Sprintf("The build cannot check %s in the independent Go module %s. Remove the change from this slice.", file, nested), nil
		}
		if file == path.Join(nested, "go.mod") || file == path.Join(nested, "go.sum") {
			return nil, fmt.Sprintf("%s is part of the replacement module's dependencies. Restore it from the Studio base generation.", file), nil
		}
		dir := path.Dir(file)
		if !seen[dir] {
			seen[dir] = true
			packages = append(packages, importguard.ReplacementPackage{
				Directory: dir, ImportPath: path.Join(module, strings.TrimPrefix(dir, nested)),
			})
		}
	}
	return packages, "", nil
}

// presentReplacementPackages drops targets whose last Go file was deleted.
// The root build still checks every import of a deleted package.
func presentReplacementPackages(
	modRoot string, packages []importguard.ReplacementPackage,
) (_ []importguard.ReplacementPackage, retErr error) {
	if len(packages) == 0 {
		return nil, nil
	}
	root, err := os.OpenRoot(modRoot)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	var present []importguard.ReplacementPackage
	for _, pkg := range packages {
		entries, err := fs.ReadDir(root.FS(), pkg.Directory)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list changed replacement package %s: %w", pkg.Directory, err)
		}
		if slices.ContainsFunc(entries, func(entry fs.DirEntry) bool {
			name := entry.Name()
			return entry.Type().IsRegular() && strings.HasSuffix(name, ".go") && !strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "_")
		}) {
			present = append(present, pkg)
		}
	}
	return present, nil
}
