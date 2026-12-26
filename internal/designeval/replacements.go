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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/scanner"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"

	"github.com/goadesign/highbay/internal/gomod"
	"github.com/goadesign/highbay/internal/repoclass"
)

// missingImport identifies a missing package reported with its importing Go
// source. Only files inside the module cache can name an archive importer.
var missingImport = regexp.MustCompile(`^(.+\.go):[0-9]+:[0-9]+: (?:cannot find module providing package|no required module provides package) ([^: ;]+)`)

type (
	// ModuleSource opens regular files and lists direct directory entries from
	// one module root or pinned commit. Missing paths wrap fs.ErrNotExist.
	// The caller keeps the source open for the operation.
	ModuleSource interface {
		OpenFile(name string) (io.ReadCloser, error)
		ReadDir(name string) ([]gomod.Entry, error)
	}

	// projectPackageStage owns repository packages staged for one evaluator.
	// The module-level hashes let overlapping embed patterns share one copy.
	projectPackageStage struct {
		dir        string
		module     string
		source     ModuleSource
		replaces   map[string][]string
		fileHashes map[string]map[string]string
		imports    map[string][]string
		// mainPackages binds each staged main-module package's own Go and embedded files.
		mainPackages map[string]map[string]string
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

// StageContractPackageInputs installs the embedded files and repository
// packages of the authored design into the stripped parent compiled beside
// a suite. The caller owns dir and source and supplies the pinned design
// entry. A manifest-only input has no design entry.
func StageContractPackageInputs(
	ctx context.Context, dir string, files, manifests map[string]string, source ModuleSource, designDir string,
) error {
	mod, err := modfile.Parse("go.mod", []byte(manifests["go.mod"]), nil)
	if err != nil {
		return err
	}
	if mod.Module == nil {
		return errors.New("contract go.mod declares no module path")
	}
	if err := stageRootEmbeddedFiles(ctx, dir, files, source, designDir); err != nil {
		return err
	}
	patterns := authoredDesignPatterns(files, ".")
	if designDir != "" && designDir != repoclass.StandardDesignDir {
		patterns = append(patterns, designPackagePattern(designDir))
	}
	_, err = stagePackageInputs(ctx, dir, mod, source, files, patterns)
	return err
}

// stagePackageInputs stages replacement manifests and repository packages
// reachable from the supplied design or external-client package patterns.
func stagePackageInputs(
	ctx context.Context, dir string, mod *modfile.File, source ModuleSource,
	files map[string]string, patterns []string,
) (*projectPackageStage, error) {
	s := newProjectPackageStage(dir, mod.Module.Mod.Path, source)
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
			return nil, &snapshotValidationError{err: fmt.Errorf(
				"go.mod replaces %s with %q, but no module source supplies %s/go.mod", r.Old.Path, r.New.Path, local,
			)}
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
	if source == nil {
		return nil, nil
	}
	if err := s.selectPackages(ctx, files, patterns); err != nil {
		return nil, err
	}
	return s, nil
}

// newProjectPackageStage initializes the file and package indexes for a staging tree.
func newProjectPackageStage(dir, module string, source ModuleSource) *projectPackageStage {
	return &projectPackageStage{
		dir: dir, module: module, source: source,
		replaces: make(map[string][]string), fileHashes: make(map[string]map[string]string),
		imports: make(map[string][]string), mainPackages: make(map[string]map[string]string),
	}
}

// replacementDigests binds each local replacement's selected paths and bytes.
// Collect it before selecting any extra packages used only for mock generation.
func (s *projectPackageStage) replacementDigests() map[string]string {
	if s == nil {
		return nil
	}
	digests := make(map[string]string)
	for dir, hashes := range s.fileHashes {
		if dir != "." {
			digests[filepath.Join(s.dir, filepath.FromSlash(dir))] = SnapshotDigest(hashes)
		}
	}
	return digests
}

// archiveImportDiagnostic explains a missing replacement package when Go
// identifies an archive as the importer and that package exists in the source.
func (s *projectPackageStage) archiveImportDiagnostic(moduleCache, targetDir, output string) error {
	if moduleCache == "" {
		return nil
	}
	for line := range strings.SplitSeq(output, "\n") {
		match := missingImport.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		source := filepath.FromSlash(match[1])
		if !filepath.IsAbs(source) {
			source = filepath.Join(targetDir, source)
		}
		relative, err := filepath.Rel(moduleCache, source)
		if err != nil || !filepath.IsLocal(relative) {
			continue
		}
		modulePath, archivePath, found := strings.Cut(filepath.ToSlash(relative), "@")
		_, packageFile, inArchive := strings.Cut(archivePath, "/")
		importer, err := module.UnescapePath(modulePath)
		if err != nil || !found || !inArchive {
			continue
		}
		importer = path.Join(importer, path.Dir(packageFile))
		imported := match[2]
		for prefix, dirs := range s.replaces {
			sub, within := moduleSubdir(imported, prefix)
			if !within {
				continue
			}
			for _, dir := range dirs {
				pkg := path.Join(dir, sub)
				_, staged := s.imports[pkg]
				files, err := s.source.ReadDir(pkg)
				if err == nil && !staged && slices.ContainsFunc(files, func(entry gomod.Entry) bool {
					return entry.Type.IsRegular() && snapshotGoFile(entry.Name)
				}) {
					return &snapshotValidationError{err: fmt.Errorf(
						"%s imports %s, which Highbay stages only when the main module or a local replacement imports it",
						importer, imported,
					)}
				}
			}
		}
	}
	return nil
}

// selectPackages follows imports from the staged design. A package already
// in the snapshot or generated in scratch wins. Otherwise an import can
// reach the pinned main module or an explicit local replacement.
func (s *projectPackageStage) selectPackages(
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
				} else if readOnlyMainPackage(sub) {
					imports, err := s.stagePackage(ctx, ".", sub)
					if err != nil {
						return fmt.Errorf("stage project package %s: %w", imported, err)
					}
					queue = append(queue, imports...)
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
				imports, err := s.stagePackage(ctx, dir, sub)
				if err != nil {
					return fmt.Errorf("stage replacement package %s: %w", imported, err)
				}
				queue = append(queue, imports...)
			}
		}
	}
	return nil
}

// readOnlyMainPackage keeps omitted authored packages omitted and leaves
// hidden, testdata, and vendored directories to the Go module loader's rules.
func readOnlyMainPackage(dir string) bool {
	name := path.Join(dir, "package.go")
	return !hasHiddenOrTestdataSegment(name) && !slices.Contains(strings.Split(dir, "/"), "vendor") &&
		!IsAuthoredDesignPath(name)
}

// stagePackage copies a repository package at most once and reads its imports.
// A nested go.mod belongs to a different module.
func (s *projectPackageStage) stagePackage(ctx context.Context, moduleDir, sub string) ([]string, error) {
	dir := path.Join(moduleDir, sub)
	if imports, staged := s.imports[dir]; staged {
		return imports, nil
	}
	for parent := dir; parent != moduleDir; parent = path.Dir(parent) {
		entries, err := s.source.ReadDir(parent)
		if errors.Is(err, fs.ErrNotExist) || hasModuleManifest(entries) {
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
	hashes := s.fileHashes[moduleDir]
	if hashes == nil {
		hashes = make(map[string]string)
		s.fileHashes[moduleDir] = hashes
	}
	var ownFiles map[string]string
	if moduleDir == "." {
		ownFiles = make(map[string]string)
	}
	var imports, embedPatterns []string
	for _, entry := range entries {
		if entry.Type.IsDir() || !snapshotGoFile(entry.Name) {
			continue
		}
		name := path.Join(dir, entry.Name)
		_, alreadyEmbedded := hashes[name]
		if err := s.copyFile(moduleDir, name); err != nil {
			return nil, err
		}
		filename := filepath.Join(s.dir, filepath.FromSlash(name))
		ignored, err := ignoredStagedFile(filename)
		if err != nil {
			return nil, err
		}
		if ignored {
			if !alreadyEmbedded {
				if err := os.Remove(filename); err != nil {
					return nil, err
				}
				delete(hashes, name)
			}
			continue
		}
		if ownFiles != nil {
			ownFiles[name] = hashes[name]
		}
		pkg, err := stagedGoFile(filename)
		if err != nil {
			return nil, err
		}
		// Go runs with CGO_ENABLED=0 and excludes these files.
		if len(pkg.CgoFiles) == 0 {
			imports = append(imports, pkg.Imports...)
			embedPatterns = append(embedPatterns, pkg.EmbedPatterns...)
		}
	}
	err = selectEmbeddedFiles(ctx, s.source, dir, embedPatterns, func(name string) error {
		if err := s.copyFile(moduleDir, name); err != nil {
			return err
		}
		if ownFiles != nil {
			ownFiles[name] = hashes[name]
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(ownFiles) > 0 {
		s.mainPackages[dir] = ownFiles
	}
	s.imports[dir] = imports
	return imports, nil
}

// stagedGoFile lets Go read one file's imports and embed directives.
// Inspecting files individually allows different Go packages to occupy the
// same directory when their build constraints choose different platforms.
func stagedGoFile(filename string) (*build.Package, error) {
	info, err := os.Stat(filename)
	if err != nil {
		return nil, err
	}
	loader := oneGoFile(info)
	return loader.ImportDir(filepath.Dir(filename), 0)
}

// hasModuleManifest identifies a directory owned by a different Go module.
func hasModuleManifest(entries []gomod.Entry) bool {
	return slices.ContainsFunc(entries, func(entry gomod.Entry) bool {
		return gomod.IsModuleManifest(entry.Name, entry.Type.IsDir())
	})
}

// copyFile streams one original source file through its digest into scratch.
func (s *projectPackageStage) copyFile(moduleDir, name string) (err error) {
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
	return ignoredGoHeader(file), nil
}

// ignoredGoHeader reads the leading build comments without loading the file body.
func ignoredGoHeader(file io.Reader) (ignored bool) {
	var header scanner.Scanner
	header.Init(file)
	header.Mode = scanner.ScanComments
	for header.Scan() == scanner.Comment {
		line := header.TokenText()
		if constraint.IsGoBuild(line) {
			return ignoredBuildLine(line)
		}
		ignored = ignored || ignoredBuildLine(line)
	}
	return ignored
}

// ignoredBuildLine recognizes the conventional build constraint for tools.
func ignoredBuildLine(line string) bool {
	expr, err := constraint.Parse(line)
	tag, simple := expr.(*constraint.TagExpr)
	return err == nil && simple && tag.Tag == "ignore"
}
