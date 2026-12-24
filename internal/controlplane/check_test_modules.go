// This file prepares dependencies from explicitly declared, committed Go test
// fixture manifests. The Go commands receive no source files from the fixtures.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/goadesign/highbay/internal/gitread"
	"golang.org/x/mod/modfile"
)

const (
	// testModuleList is relative to the selected module in the Git tree.
	testModuleList = "go.test.modules"
	// testModuleManifests is a private directory beside the source snapshot.
	testModuleManifests = "test-module-manifests"
	// downloadModuleMetadata asks Go to fill in graph metadata without archives.
	downloadModuleMetadata = "download metadata"
)

// errTestModuleDeclaration identifies a repository declaration that the author
// needs to correct before Highbay can prepare dependencies.
var errTestModuleDeclaration = errors.New(testModuleList)

// stageDeclaredTestModules validates the selected commit's fixture declaration
// and exports just the approved manifests beside the private source. Repair
// and cleanup callers supply their starting commit even for a candidate check.
func stageDeclaredTestModules(
	ctx context.Context, repo, source string, files []baselineFile,
) (retErr error) {
	var declaration baselineFile
	for _, file := range files {
		if file.name == testModuleList {
			declaration = file
			break
		}
		if strings.HasPrefix(file.name, testModuleList+"/") {
			return fmt.Errorf("%w must be a regular committed file", errTestModuleDeclaration)
		}
	}
	if declaration.mode == "" {
		return nil
	}
	if !regularManifest(declaration) {
		return fmt.Errorf("%w must be a regular committed file", errTestModuleDeclaration)
	}
	reader := gitread.NewBlobReader(ctx, repo)
	defer func() { retErr = errors.Join(retErr, reader.Close()) }()
	data, err := readGitBlobByID(reader, declaration.oid)
	if err != nil {
		return fmt.Errorf("read committed %s: %w", testModuleList, err)
	}
	dirs, err := declaredTestModuleDirs(string(data))
	if err != nil {
		return err
	}
	if len(dirs) == 0 {
		return nil
	}
	entries := make(map[string]baselineFile)
	for _, file := range files {
		if name := path.Base(file.name); name == "go.mod" || name == "go.sum" {
			entries[file.name] = file
		}
	}
	manifests, err := declaredTestModuleFiles(reader, dirs, entries)
	if err != nil {
		return err
	}
	dest := filepath.Join(filepath.Dir(source), testModuleManifests)
	return exportRepairTree(ctx, repo, append(manifests, declaration), dest)
}

// declaredTestModuleDirs accepts one exact slash-separated directory per line.
// Empty lines are harmless. Paths are relative to the selected Go module.
func declaredTestModuleDirs(data string) ([]string, error) {
	seen := make(map[string]bool)
	var dirs []string
	for line, dir := range strings.Split(strings.ReplaceAll(data, "\r\n", "\n"), "\n") {
		if dir == "" {
			continue
		}
		if dir == "." || !fs.ValidPath(dir) || strings.TrimSpace(dir) != dir ||
			strings.ContainsAny(dir, `\:*?[]`) || strings.ContainsFunc(dir, unicode.IsControl) {
			return nil, fmt.Errorf("%w line %d: %q must be a relative test module directory",
				errTestModuleDeclaration, line+1, dir)
		}
		if seen[dir] {
			return nil, fmt.Errorf("%w line %d: %q is already declared", errTestModuleDeclaration, line+1, dir)
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}
	return dirs, nil
}

// declaredTestModuleFiles validates each fixture's local replacements and
// collects its regular manifests. A fixture can also refer to the selected
// root's manifests from the same commit as the declaration.
func declaredTestModuleFiles(
	reader *gitread.BlobReader, dirs []string, entries map[string]baselineFile,
) ([]baselineFile, error) {
	allowed := make(map[string]bool, len(dirs))
	for _, dir := range dirs {
		allowed[dir] = true
	}
	var files []baselineFile
	for i := 0; i < len(dirs); i++ {
		dir := dirs[i]
		manifest := path.Join(dir, "go.mod")
		entry := entries[manifest]
		if !regularManifest(entry) {
			return nil, fmt.Errorf("%w requires a regular committed %s", errTestModuleDeclaration, manifest)
		}
		files = append(files, entry)
		if sum, exists := entries[path.Join(dir, "go.sum")]; exists {
			if !regularManifest(sum) {
				return nil, fmt.Errorf("%w requires %s to be a regular committed file", errTestModuleDeclaration, sum.name)
			}
			files = append(files, sum)
		}
		// The selected root is a dependency here. Go uses the fixture's
		// replacements when it prepares that fixture as the main module.
		if dir == "." {
			continue
		}
		data, err := readGitBlobByID(reader, entry.oid)
		if err != nil {
			return nil, fmt.Errorf("read committed %s: %w", manifest, err)
		}
		mod, err := modfile.Parse(manifest, data, nil)
		if err != nil {
			return nil, fmt.Errorf("%w: %s", errTestModuleDeclaration, err)
		}
		for _, replacement := range mod.Replace {
			if replacement.New.Version != "" {
				continue
			}
			name := replacement.New.Path
			target := path.Join(dir, name)
			if path.IsAbs(name) || strings.ContainsAny(name, `\:`) || (target != "." && !allowed[target]) {
				return nil, fmt.Errorf("%w: %s replaces %s with %q; use a declared directory or the selected module root",
					errTestModuleDeclaration, manifest, replacement.Old.Path, name)
			}
			if target == "." && !allowed[target] {
				allowed[target] = true
				dirs = append(dirs, target)
			}
		}
	}
	return files, nil
}

// regularManifest excludes symlinks and other objects before reading a blob.
func regularManifest(entry baselineFile) bool {
	return entry.mode == "100644" || entry.mode == "100755"
}

// prepareDeclaredTestModules downloads the archives selected by each fixture,
// then fills in the graph metadata required by offline test subprocesses.
func (op *checkOperation) prepareDeclaredTestModules(
	ctx context.Context,
) (moduleOutcome, bool, error) {
	root := op.workPath(testModuleManifests)
	data, err := os.ReadFile(filepath.Join(root, testModuleList))
	if errors.Is(err, os.ErrNotExist) {
		return moduleOutcome{}, true, nil
	}
	if err != nil {
		return moduleOutcome{}, false, err
	}
	dirs, err := declaredTestModuleDirs(string(data))
	if err != nil {
		return moduleOutcome{}, false, err
	}
	for _, dir := range dirs {
		work := filepath.Join(root, filepath.FromSlash(dir))
		if outcome, ok, err := op.runGoAt(ctx, dir, "download", work, "mod", "download"); !ok || err != nil {
			return outcome, ok, err
		}
		if outcome, ok, err := op.runGoCommand(ctx, dir, downloadModuleMetadata, work,
			"list", "-mod=readonly", "-m", "-json", "all"); !ok || err != nil {
			return outcome, ok, err
		}
	}
	return moduleOutcome{}, true, nil
}
