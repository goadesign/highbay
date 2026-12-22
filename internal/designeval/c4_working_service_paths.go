// This file reads candidate service folders in the CLI's working module
// after the staged generator evaluates the Architect's declared locations.
package designeval

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/importguard"
)

// HasAuthoredPackageCode checks the Go-selected application sources of one
// imported package. Generated dependencies and import-only files do not
// establish that the worker's implementation belongs to the chosen directory.
func HasAuthoredPackageCode(pkg ProjectPackage, open func(string) (io.ReadCloser, error)) (bool, error) {
	for _, name := range pkg.SourceFiles {
		parsed, err := parseProjectGoFile(name, open)
		if err != nil {
			return false, err
		}
		if !ast.IsGenerated(parsed) && hasApplicationDeclarations(parsed) {
			return true, nil
		}
	}
	return false, nil
}

// HasMainEntrypoint checks the active Go sources of a selected command.
// go list can still say package main after the last func main was removed.
func HasMainEntrypoint(pkg ProjectPackage, open func(string) (io.ReadCloser, error)) (bool, error) {
	for _, name := range pkg.SourceFiles {
		parsed, err := parseProjectGoFile(name, open)
		if err != nil {
			return false, err
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Name.Name == "main" && fn.Recv == nil &&
				fn.Type.TypeParams == nil && fn.Type.Params.NumFields() == 0 && fn.Type.Results.NumFields() == 0 {
				return true, nil
			}
		}
	}
	return false, nil
}

// parseProjectGoFile parses the same pinned or working source the caller opened.
func parseProjectGoFile(name string, open func(string) (io.ReadCloser, error)) (*ast.File, error) {
	file, err := open(name)
	if err != nil {
		return nil, fmt.Errorf("read project source %q: %w", name, err)
	}
	data, err := io.ReadAll(file)
	if err := errors.Join(err, file.Close()); err != nil {
		return nil, fmt.Errorf("read project source %q: %w", name, err)
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), name, data, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse project source %q: %w", name, err)
	}
	return parsed, nil
}

// workingWorkerCode checks the selected package inside the module Go listed.
func workingWorkerCode(moduleDir string, pkg ProjectPackage) (_ bool, retErr error) {
	root, err := os.OpenRoot(moduleDir)
	if err != nil {
		return false, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	return HasAuthoredPackageCode(pkg, func(name string) (io.ReadCloser, error) {
		return root.Open(name)
	})
}

// workingServicePaths reads a validated placement's entries and the files
// that can block it at an ancestor. It never walks sibling directories and
// leaves untracked files visible to the reservation check.
func workingServicePaths(
	moduleDir string, published map[string]bool, location importguard.ServiceLocation,
) (_ map[string]bool, retErr error) {
	root, err := os.OpenRoot(moduleDir)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, root.Close()) }()
	entries := make(map[string]bool)
	var roots []string
	for _, dir := range []string{location.Implementation, location.Command} {
		parent := ""
		for _, part := range strings.Split(dir, "/") {
			parent = path.Join(parent, part)
			entry, err := root.Lstat(parent)
			if errors.Is(err, fs.ErrNotExist) {
				break
			}
			if err != nil {
				return nil, err
			}
			if !entry.IsDir() {
				entries[parent] = entry.Mode().IsRegular()
				break
			}
			manifest := path.Join(parent, "go.mod")
			info, err := root.Lstat(manifest)
			if err == nil && !info.IsDir() {
				entries[manifest] = info.Mode().IsRegular()
				break
			}
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			if parent == dir {
				roots = append(roots, dir)
			}
		}
	}
	if len(roots) == 2 {
		if strings.HasPrefix(roots[1], roots[0]+"/") {
			roots = roots[:1]
		} else if strings.HasPrefix(roots[0], roots[1]+"/") {
			roots = roots[1:]
		}
	}
	for _, dir := range roots {
		err := fs.WalkDir(root.FS(), dir, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !entry.IsDir() && !(entry.Type().IsRegular() && published[name]) {
				entries[name] = entry.Type().IsRegular()
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return entries, nil
}

// hasApplicationDeclarations distinguishes code from a file that declares
// only a package and imports.
func hasApplicationDeclarations(file *ast.File) bool {
	return slices.ContainsFunc(file.Decls, func(declaration ast.Decl) bool {
		general, ok := declaration.(*ast.GenDecl)
		return !ok || general.Tok != token.IMPORT
	})
}
