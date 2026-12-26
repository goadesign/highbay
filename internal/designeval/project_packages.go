// This file reads package links from a checked-out project so generation can
// keep the project's own service directories and commands.
package designeval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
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
		GoFiles    []string
		CgoFiles   []string
		Error      *struct{ Err string }
	}
)

// UnpublishedDesignOnly checks whether the commit has a service inventory or
// application declarations outside the selected Goa entry. paths records which
// entries are regular files. open reads a regular file from the same commit.
func UnpublishedDesignOnly(
	paths map[string]bool, entryDir string, open func(string) (io.ReadCloser, error),
) (bool, error) {
	if _, published := paths[importguard.InventoryPath]; published {
		return false, nil
	}
	for name, regular := range paths {
		if path.Dir(name) == entryDir || !isApplicationGoPath(name) {
			continue
		}
		dir := path.Dir(name)
		for dir != "." && !paths[path.Join(dir, "go.mod")] {
			dir = path.Dir(dir)
		}
		if dir != "." {
			continue
		}
		if !regular {
			return false, nil
		}
		application, err := declaresApplicationCode(name, open)
		if err != nil || application {
			return false, err
		}
	}
	return true, nil
}

// hasWorkingApplicationGo ends discovery at the first application source in
// the opened module. It skips the selected entry package and the dependency,
// generated, hidden, and nested module directories.
func hasWorkingApplicationGo(root *os.Root, designDir string) (bool, error) {
	found := false
	open := func(name string) (io.ReadCloser, error) { return root.Open(name) }
	err := fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		if !entry.IsDir() {
			if path.Dir(name) == designDir || !isApplicationGoPath(name) {
				return nil
			}
			if !entry.Type().IsRegular() {
				found = true
				return fs.SkipAll
			}
			application, err := declaresApplicationCode(name, open)
			if err != nil {
				return err
			}
			if application {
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

// isApplicationGoPath selects Go source outside tests, design, generated
// contracts, and dependency directories. The caller selects the project module.
func isApplicationGoPath(name string) bool {
	return strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") &&
		!hasHiddenOrTestdataSegment(name) && !slices.ContainsFunc(strings.Split(name, "/"), func(part string) bool {
		return part == "vendor" || part == "node_modules"
	}) && !IsContractClosurePath(name, "")
}

// declaresApplicationCode checks whether a Go file contains anything beyond
// its package name and imports. A malformed Go file also counts as application
// code because its contents cannot establish that it only pins dependencies.
func declaresApplicationCode(
	name string, open func(string) (io.ReadCloser, error),
) (_ bool, retErr error) {
	source, err := open(name)
	if err != nil {
		return false, fmt.Errorf("read application source %q: %w", name, err)
	}
	defer func() { retErr = errors.Join(retErr, source.Close()) }()

	data, err := io.ReadAll(source)
	if err != nil {
		return false, fmt.Errorf("read application source %q: %w", name, err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, data, parser.SkipObjectResolution)
	if err != nil {
		return true, nil
	}
	return hasApplicationDeclarations(file), nil
}

// ReadProjectPackages lists package metadata from a staged commit without
// compiling or executing the project. The caller owns moduleDir for the
// duration of the read. An unreadable in-module package prevents resolution.
// The listing may download modules; when ctx ends it, the downloads stop
// before ReadProjectPackages returns. An error holding a *procgroup.StopError
// means some of its processes may still use moduleDir, which the caller must
// then keep.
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
		"-json=Name,Dir,ImportPath,Imports,GoFiles,CgoFiles,Error", "./...")
	cmd.Dir = moduleDir
	cmd.Env = GoEnv()
	var output bytes.Buffer
	cmd.Stdout = &output
	if err := runInGroup(cmd, ModuleCommandStop); err != nil {
		return nil, fmt.Errorf("list Go packages in the selected project commit: %w", err)
	}
	decoder := json.NewDecoder(&output)
	var packages []ProjectPackage
	mainImports := make(map[string]bool)
	for {
		var pkg listedProjectPackage
		err := decoder.Decode(&pkg)
		if errors.Is(err, io.EOF) {
			break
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
		listed := ProjectPackage{
			Path:      pkg.ImportPath,
			Directory: rel,
			Name:      pkg.Name,
			Imports:   pkg.Imports,
		}
		if pkg.Name == "main" {
			for _, imported := range pkg.Imports {
				mainImports[imported] = true
			}
		}
		for _, name := range slices.Concat(pkg.GoFiles, pkg.CgoFiles) {
			if relative := path.Join(rel, name); isApplicationGoPath(relative) {
				listed.SourceFiles = append(listed.SourceFiles, relative)
			}
		}
		packages = append(packages, listed)
	}
	for i := range packages {
		if packages[i].Name != "main" && !mainImports[packages[i].Path] {
			packages[i].SourceFiles = nil
		}
	}
	return packages, nil
}
