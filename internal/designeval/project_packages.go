// This file reads package links from a checked-out project so generation can
// keep the project's own service directories and commands.
package designeval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"path"
	"path/filepath"

	"github.com/goadesign/highbay/internal/importguard"
)

type (

	// listedProjectPackage contains only the fields needed from go list.
	listedProjectPackage struct {
		Dir        string
		ImportPath string
		Name       string
		Imports    []string
		Error      *struct{ Err string }
	}
)

// UnpublishedDesignOnly reports the bootstrap case before the project has
// application source or a generated service inventory. Go code belonging to
// a separately nested module does not implement the parent project.
func UnpublishedDesignOnly(paths map[string]bool) bool {
	if _, published := paths[importguard.InventoryPath]; published {
		return false
	}
	for name := range paths {
		if !IsApplicationGoSource(name) {
			continue
		}
		dir := path.Dir(name)
		for dir != "." && !paths[path.Join(dir, "go.mod")] {
			dir = path.Dir(dir)
		}
		if dir == "." {
			return false
		}
	}
	return true
}

// ReadProjectPackages lists package metadata from a staged commit without
// compiling or executing the project. The caller owns moduleDir for the
// duration of the read. An unreadable in-module package prevents resolution.
func ReadProjectPackages(ctx context.Context, moduleDir string) ([]ProjectPackage, error) {
	// Go reports the physical directory in its package records.
	moduleDir, err := filepath.Abs(moduleDir)
	if err != nil {
		return nil, fmt.Errorf("resolve the selected project module: %w", err)
	}
	moduleDir, err = filepath.EvalSymlinks(moduleDir)
	if err != nil {
		return nil, fmt.Errorf("resolve the selected project module: %w", err)
	}
	cmd := exec.CommandContext(ctx, "go", "list", "-e", "-mod=readonly",
		"-json=Name,Dir,ImportPath,Imports,Error", "./...")
	cmd.Dir = moduleDir
	cmd.Env = GoEnv()
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list Go packages in the selected project commit: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(output))
	var packages []ProjectPackage
	for {
		var pkg listedProjectPackage
		err := decoder.Decode(&pkg)
		if errors.Is(err, io.EOF) {
			return packages, nil
		}
		if err != nil {
			return nil, fmt.Errorf("decode the selected project's Go packages: %w", err)
		}
		if pkg.Error != nil {
			return nil, fmt.Errorf("read Go package %q: %s", pkg.ImportPath, pkg.Error.Err)
		}
		relative, err := filepath.Rel(moduleDir, pkg.Dir)
		if err != nil {
			return nil, fmt.Errorf("resolve directory of Go package %q: %w", pkg.ImportPath, err)
		}
		rel := filepath.ToSlash(relative)
		if !fs.ValidPath(rel) {
			return nil, fmt.Errorf("Go package %q is outside the selected project module", pkg.ImportPath)
		}
		packages = append(packages, ProjectPackage{
			Path:      pkg.ImportPath,
			Directory: rel,
			Name:      pkg.Name,
			Imports:   pkg.Imports,
		})
	}
}
