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
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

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

// hasWorkingApplicationGo ends discovery at the first application source in
// the CLI's module. It skips dependency, generated, hidden, and nested module
// directories that cannot supply that source.
func hasWorkingApplicationGo(root *os.Root) (bool, error) {
	found := false
	err := fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		if !entry.IsDir() {
			if IsApplicationGoSource(name) {
				found = true
				return fs.SkipAll
			}
			return nil
		}
		base := entry.Name()
		if strings.HasPrefix(base, ".") || base == "testdata" || base == "vendor" || base == "node_modules" || name == "gen" {
			return fs.SkipDir
		}
		info, err := root.Lstat(path.Join(name, "go.mod"))
		if err == nil && info.Mode().IsRegular() {
			return fs.SkipDir
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
	return found, err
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
