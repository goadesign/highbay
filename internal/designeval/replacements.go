// This file stages only the local replacement packages needed by a design.
package designeval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/build"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/scanner"

	"golang.org/x/mod/modfile"

	"github.com/goadesign/highbay/internal/gomod"
)

type (
	// ModuleSource opens regular files and lists direct directory entries from
	// one module root or pinned commit. Missing paths wrap fs.ErrNotExist.
	// The caller keeps the source open for the operation.
	ModuleSource interface {
		OpenFile(name string) (io.ReadCloser, error)
		ReadDir(name string) ([]string, error)
	}

	// replacementStage owns selected local module files for one evaluator
	// directory. It retains file hashes, never the replacement source bytes.
	replacementStage struct {
		dir        string
		module     string
		source     ModuleSource
		replaces   map[string][]string
		fileHashes map[string]map[string]string
		imports    map[string][]string
	}
)

// AllowsSuiteReplacement admits archives and the exact directory replacements
// the suite can resolve through the relative path to the agreed parent.
func AllowsSuiteReplacement(parent *modfile.File, replacement *modfile.Replace, parentRel string) bool {
	if replacement.Old.Path == parent.Module.Mod.Path {
		return replacement.Old.Version == "" && replacement.New.Path == parentRel && replacement.New.Version == ""
	}
	if replacement.New.Version != "" {
		return true
	}
	for _, base := range parent.Replace {
		dir, inside := gomod.LocalReplacementDir(base.New.Path)
		if base.Old == replacement.Old && base.New.Version == "" && inside && replacement.New.Path == path.Join(parentRel, dir) {
			return true
		}
	}
	return false
}

// StageContractReplacements installs source used by the authored design into
// the stripped parent compiled beside a suite. The caller owns dir and source.
func StageContractReplacements(
	ctx context.Context, dir string, files, manifests map[string]string, source ModuleSource,
) error {
	mod, err := modfile.Parse("go.mod", []byte(manifests["go.mod"]), nil)
	if err != nil {
		return err
	}
	if mod.Module == nil {
		return errors.New("contract go.mod declares no module path")
	}
	_, err = stageLocalReplacements(ctx, dir, mod, source, files, authoredDesignPatterns(files, "."))
	return err
}

// stageLocalReplacements stages manifests, then Go packages reachable from
// the supplied package patterns. Direct callers use the evaluator's design
// patterns or the exact external-client packages selected for mock generation.
func stageLocalReplacements(
	ctx context.Context, dir string, mod *modfile.File, source ModuleSource,
	files map[string]string, patterns []string,
) (*replacementStage, error) {
	s := &replacementStage{
		dir: dir, module: mod.Module.Mod.Path, source: source,
		replaces: make(map[string][]string), fileHashes: make(map[string]map[string]string),
		imports: make(map[string][]string),
	}
	for _, r := range mod.Replace {
		if r.New.Version != "" {
			continue
		}
		local, inside := gomod.LocalReplacementDir(r.New.Path)
		if !inside {
			return nil, fmt.Errorf("go.mod replaces %s with %q; Highbay reads only clean replacement paths inside this module",
				r.Old.Path, r.New.Path)
		}
		if source == nil {
			return nil, fmt.Errorf("go.mod replaces %s with %q, but no module source supplies %s/go.mod",
				r.Old.Path, r.New.Path, local)
		}
		s.replaces[r.Old.Path] = append(s.replaces[r.Old.Path], local)
		if s.fileHashes[local] == nil {
			s.fileHashes[local] = make(map[string]string)
		}
		for _, name := range []string{"go.mod", "go.sum"} {
			err := s.copyFile(local, path.Join(local, name))
			if name == "go.sum" && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("stage replacement %s for %s: %w", local, r.Old.Path, err)
			}
		}
	}
	if len(s.replaces) == 0 {
		return nil, nil
	}
	if err := s.selectPackages(ctx, files, patterns); err != nil {
		return nil, err
	}
	return s, nil
}

// digests binds the files selected for evaluation by their path and content.
// Collect it before selecting any extra packages used only for mock generation.
func (s *replacementStage) digests() map[string]string {
	if s == nil {
		return nil
	}
	digests := make(map[string]string)
	for dir, hashes := range s.fileHashes {
		digests[filepath.Join(s.dir, filepath.FromSlash(dir))] = SnapshotDigest(hashes)
	}
	return digests
}

// selectPackages follows imports from the staged root and replacement packages.
// The root snapshot already holds its files. Other files are streamed to the
// evaluator only when the walk reaches their package.
func (s *replacementStage) selectPackages(
	ctx context.Context, files map[string]string, patterns []string,
) error {
	packages := make(map[string][]string)
	var queue []string
	for _, file := range slices.Sorted(maps.Keys(files)) {
		if !snapshotGoFile(file) {
			continue
		}
		dir := path.Dir(file)
		if len(packages[dir]) == 0 && matchesPackagePatterns(dir, patterns) {
			queue = append(queue, path.Join(s.module, dir))
		}
		packages[dir] = append(packages[dir], file)
	}
	for _, pattern := range patterns {
		if !strings.HasSuffix(pattern, "/...") {
			queue = append(queue, path.Join(s.module, strings.TrimPrefix(pattern, "./")))
		}
	}
	seen := make(map[string]bool)
	modules := slices.Sorted(maps.Keys(s.replaces))
	for i := 0; i < len(queue); i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		imported := queue[i]
		if seen[imported] {
			continue
		}
		seen[imported] = true
		if sub, ok := moduleSubdir(imported, s.module); ok {
			if len(packages[sub]) == 0 {
				// External-client scaffolds may have been written after the root
				// snapshot was staged. Read any newly available package there.
				loader := build.Default
				if pkg, err := loader.ImportDir(filepath.Join(s.dir, filepath.FromSlash(sub)), 0); err == nil {
					queue = append(queue, pkg.Imports...)
				}
			}
			for _, file := range packages[sub] {
				queue = append(queue, rootFileImports(file, files[file])...)
			}
		}
		for _, module := range modules {
			sub, within := moduleSubdir(imported, module)
			if !within {
				continue
			}
			for _, dir := range s.replaces[module] {
				imports, err := s.stagePackage(dir, sub)
				if err != nil {
					return fmt.Errorf("stage replacement package %s: %w", imported, err)
				}
				queue = append(queue, imports...)
			}
		}
	}
	return nil
}

// stagePackage copies a replacement package at most once and reads its
// imports without compiling it. A nested go.mod belongs to a different module.
func (s *replacementStage) stagePackage(moduleDir, sub string) ([]string, error) {
	dir := path.Join(moduleDir, sub)
	if imports, staged := s.imports[dir]; staged {
		return imports, nil
	}
	for parent := dir; parent != moduleDir; parent = path.Dir(parent) {
		entries, err := s.source.ReadDir(parent)
		if errors.Is(err, fs.ErrNotExist) || slices.Contains(entries, "go.mod") {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	entries, err := s.source.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var imports []string
	for _, basename := range entries {
		if !snapshotGoFile(basename) {
			continue
		}
		name := path.Join(dir, basename)
		if err := s.copyFile(moduleDir, name); err != nil {
			return nil, err
		}
		filename := filepath.Join(s.dir, filepath.FromSlash(name))
		ignored, err := ignoredStagedFile(filename)
		if err != nil {
			return nil, err
		}
		if ignored {
			if err := os.Remove(filename); err != nil {
				return nil, err
			}
			delete(s.fileHashes[moduleDir], name)
			continue
		}
		fileImports, err := stagedFileImports(filename)
		if err != nil {
			return nil, err
		}
		imports = append(imports, fileImports...)
	}
	s.imports[dir] = imports
	return imports, nil
}

// stagedFileImports lets Go read one file's imports and embed directives.
// Inspecting files individually allows different Go packages to occupy the
// same directory when their build constraints choose different platforms.
func stagedFileImports(filename string) ([]string, error) {
	info, err := os.Stat(filename)
	if err != nil {
		return nil, err
	}
	loader := build.Default
	loader.UseAllFiles = true
	loader.CgoEnabled = true
	loader.ReadDir = func(string) ([]fs.FileInfo, error) { return []fs.FileInfo{info}, nil }
	pkg, err := loader.ImportDir(filepath.Dir(filename), 0)
	if err != nil {
		return nil, err
	}
	if len(pkg.CgoFiles) != 0 || len(pkg.EmbedPatterns) != 0 {
		return nil, fmt.Errorf("%s uses cgo or go:embed; design replacements must compile from Go files and module manifests", filepath.Base(filename))
	}
	return pkg.Imports, nil
}

// copyFile streams one original source file through its digest into scratch.
func (s *replacementStage) copyFile(moduleDir, name string) (err error) {
	if _, staged := s.fileHashes[moduleDir][name]; staged {
		return nil
	}
	reader, err := s.source.OpenFile(name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, reader.Close()) }()
	dest := filepath.Join(s.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
		return err
	}
	file, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(file, hash), reader)
	if err := errors.Join(copyErr, file.Close()); err != nil {
		return err
	}
	s.fileHashes[moduleDir][name] = hex.EncodeToString(hash.Sum(nil))
	return nil
}

// matchesPackagePatterns checks the exact or recursive roots passed to Go.
func matchesPackagePatterns(dir string, patterns []string) bool {
	for _, pattern := range patterns {
		base, recursive := strings.CutSuffix(strings.TrimPrefix(pattern, "./"), "/...")
		if dir == base || recursive && strings.HasPrefix(dir, base+"/") {
			return true
		}
	}
	return false
}

// moduleSubdir maps a package import to its directory in the named module.
func moduleSubdir(imported, module string) (string, bool) {
	if imported == module {
		return ".", true
	}
	sub, within := strings.CutPrefix(imported, module+"/")
	return sub, within && fs.ValidPath(sub) && !strings.ContainsAny(sub, "\\\x00")
}

// snapshotGoFile excludes test files and names the Go loader never selects.
func snapshotGoFile(name string) bool {
	base := path.Base(name)
	return !strings.HasPrefix(base, ".") && !strings.HasPrefix(base, "_") &&
		strings.HasSuffix(base, ".go") && !strings.HasSuffix(base, "_test.go")
}

// rootFileImports reads imports from a root file already held in the snapshot.
func rootFileImports(name, content string) []string {
	file, err := parser.ParseFile(token.NewFileSet(), name, content, parser.ImportsOnly|parser.ParseComments)
	if err != nil {
		return nil
	}
	var ignoreLegacy bool
	for _, group := range file.Comments {
		if group.Pos() < file.Package {
			for _, comment := range group.List {
				if constraint.IsGoBuild(comment.Text) {
					if ignoredBuildLine(comment.Text) {
						return nil
					}
					ignoreLegacy = false
					break
				}
				ignoreLegacy = ignoreLegacy || ignoredBuildLine(comment.Text)
			}
		}
	}
	if ignoreLegacy {
		return nil
	}
	var imports []string
	for _, spec := range file.Imports {
		if imported, err := strconv.Unquote(spec.Path.Value); err == nil {
			imports = append(imports, imported)
		}
	}
	return imports
}

// ignoredStagedFile reads Go comments before the package declaration.
func ignoredStagedFile(name string) (ignored bool, err error) {
	file, err := os.Open(name)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	var header scanner.Scanner
	header.Init(file)
	header.Mode = scanner.ScanComments
	for header.Scan() == scanner.Comment {
		line := header.TokenText()
		if constraint.IsGoBuild(line) {
			return ignoredBuildLine(line), nil
		}
		ignored = ignored || ignoredBuildLine(line)
	}
	return ignored, nil
}

// ignoredBuildLine recognizes the conventional build constraint for tools.
func ignoredBuildLine(line string) bool {
	expr, err := constraint.Parse(line)
	tag, simple := expr.(*constraint.TagExpr)
	return err == nil && simple && tag.Tag == "ignore"
}
