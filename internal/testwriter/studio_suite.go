// This file supports Studio 4-layer test-writer checks: reading the immutable
// ContractFilesClosure from the build base commit, rejecting Go workspace files,
// and staging a stripped compile root (containing zero service implementations)
// before compiling and listing the evaluator suite.
package testwriter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/repoclass"
)

// readBaseContractClosure selects the Goa package and reads the agreed system
// manifests and contract files from the same Git commit. One tree walk and
// one blob reader provide both selection and contents, without touching the
// working tree. When a read fails while a pinned wc's folder is away from its
// path or replaced, the pin's error wraps the failure (readFailure).
func readBaseContractClosure(
	ctx context.Context, wc WorkingCopy, baseCommit, projectRel string, designDeps map[string]string,
) (_ designeval.ContractFilesClosure, retErr error) {
	if projectRel == "." {
		projectRel = ""
	}
	nested := make(map[string]bool)
	entries := make(map[string]gitread.TreeEntry)
	err := gitread.WalkTree(ctx, wc.gitDir, baseCommit, projectRel, func(entry gitread.TreeEntry) {
		rel := entry.Path
		if rel != "go.mod" && path.Base(rel) == "go.mod" {
			nested[path.Dir(rel)] = true
		}
		regular := entry.Mode == "100644" || entry.Mode == "100755"
		if rel == "go.mod" || rel == "go.sum" || strings.HasSuffix(rel, ".go") ||
			designeval.IsContractClosurePath(rel, "") || !regular && designeval.IsContractClosureDirPath(rel, "") {
			entries[rel] = entry
		}
	})
	if err != nil {
		return designeval.ContractFilesClosure{}, wc.readFailure(
			fmt.Errorf("list base contract closure at %s: %w", baseCommit, err))
	}
	// A nested go.mod can sort after other files in the same module. Apply
	// the boundary after the walk so those files never enter the closure.
	maps.DeleteFunc(entries, func(name string, _ gitread.TreeEntry) bool {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if nested[dir] {
				return true
			}
		}
		return false
	})
	blobs := gitread.NewBlobReader(ctx, wc.gitDir)
	defer func() { retErr = errors.Join(retErr, blobs.Close()) }()
	read := func(name string) (string, error) {
		file := entries[name]
		if file.Mode != "100644" && file.Mode != "100755" {
			return "", fmt.Errorf("base contract path %s must be a regular file", name)
		}
		blob, err := blobs.Open(file.ObjectID)
		if err != nil {
			return "", wc.readFailure(err)
		}
		raw, err := io.ReadAll(blob)
		if err := errors.Join(err, blob.Close()); err != nil {
			return "", wc.readFailure(err)
		}
		return string(raw), nil
	}
	names := slices.Sorted(maps.Keys(entries))
	regularSources := make([]string, 0, len(names))
	for _, name := range names {
		file := entries[name]
		if strings.HasSuffix(name, ".go") && (file.Mode == "100644" || file.Mode == "100755") {
			regularSources = append(regularSources, name)
		}
	}
	entryDir, err := repoclass.GoaDesignEntryFromPaths(regularSources, read)
	if errors.Is(err, repoclass.ErrNoGoaDesignEntry) {
		entryDir = repoclass.StandardDesignDir
	} else if err != nil {
		return designeval.ContractFilesClosure{}, fmt.Errorf("select the base Goa package at %s: %w", baseCommit, err)
	}
	manifests := make(map[string]string, 2)
	files := make(map[string]string)
	for _, name := range names {
		file := entries[name]
		manifest := name == "go.mod" || name == "go.sum"
		regular := file.Mode == "100644" || file.Mode == "100755"
		if !manifest && !designeval.IsContractClosurePath(name, entryDir) &&
			(regular || !designeval.IsContractClosureDirPath(name, entryDir)) {
			continue
		}
		text, err := read(name)
		if err != nil {
			return designeval.ContractFilesClosure{}, fmt.Errorf("read base contract %s at %s: %w", name, baseCommit, err)
		}
		if manifest {
			manifests[name] = text
		} else {
			files[name] = text
		}
	}
	if _, ok := manifests["go.mod"]; !ok {
		return designeval.ContractFilesClosure{}, errors.New("base contract closure is missing go.mod")
	}
	deps := maps.Clone(designDeps)
	if deps == nil {
		deps = map[string]string{}
	}
	return designeval.ContractFilesClosure{
		Files:      files,
		Manifests:  manifests,
		DesignDeps: deps,
		EntryDir:   entryDir,
	}, nil
}

// findGoWorkInTree reports the first go.work or go.work.sum file under dir, or
// "" when none exists.
func findGoWorkInTree(dir string) (string, error) {
	var found string
	err := filepath.WalkDir(dir, func(full string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == "go.work" || d.Name() == "go.work.sum" {
			rel, err := filepath.Rel(dir, full)
			if err != nil {
				return err
			}
			found = filepath.ToSlash(rel)
			return fs.SkipAll
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return "", err
	}
	return found, nil
}

// stageStrippedStudioCompileRoot creates a clean compile root under tmpDir that
// contains only {go.mod, go.sum} + closure.Files at projectRel and the checked
// suite module from srcRoot at modulePath, excluding all services/*
// implementations and internal packages so eval/ cannot compile against them.
func stageStrippedStudioCompileRoot(
	ctx context.Context, tmpDir, projectRel, modulePath string, closure designeval.ContractFilesClosure, srcRoot string,
) (string, error) {
	compileSrc := filepath.Join(tmpDir, "compile-src")
	parentDst := filepath.Join(compileSrc, filepath.FromSlash(projectRel))
	if err := os.MkdirAll(parentDst, 0o700); err != nil {
		return "", fmt.Errorf("create stripped compile parent: %w", err)
	}
	for name, content := range closure.Manifests {
		dst := filepath.Join(parentDst, filepath.FromSlash(name))
		if err := os.WriteFile(dst, []byte(content), 0o600); err != nil {
			return "", fmt.Errorf("stage parent %s: %w", name, err)
		}
	}
	for name, content := range closure.Files {
		dst := filepath.Join(parentDst, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return "", fmt.Errorf("create parent folder for %s: %w", name, err)
		}
		if err := os.WriteFile(dst, []byte(content), 0o600); err != nil {
			return "", fmt.Errorf("stage contract file %s: %w", name, err)
		}
	}
	if err := designeval.StageContractPackageInputs(ctx, parentDst, closure.Files, closure.Manifests,
		closure.Source, closure.EntryDir); err != nil {
		return "", fmt.Errorf("stage the agreed design replacements: %w", err)
	}
	suiteSrc := filepath.Join(srcRoot, filepath.FromSlash(modulePath))
	suiteDst := filepath.Join(compileSrc, filepath.FromSlash(modulePath))
	if err := os.MkdirAll(suiteDst, 0o700); err != nil {
		return "", fmt.Errorf("create stripped compile suite folder: %w", err)
	}
	err := filepath.WalkDir(suiteSrc, func(full string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if full == suiteSrc {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(suiteSrc, full)
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return &AuthorError{Finding: Finding{
				Kind:    FindingBuild,
				Message: fmt.Sprintf("Suite file %s cannot be a symbolic link; replace it with a regular file and report again.", filepath.ToSlash(rel)),
			}}
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return err
		}
		dst := filepath.Join(suiteDst, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		perm := fs.FileMode(0o600)
		if info.Mode()&0o111 != 0 {
			perm = 0o700
		}
		return os.WriteFile(dst, data, perm)
	})
	if err != nil {
		return "", fmt.Errorf("stage stripped suite module: %w", err)
	}
	return compileSrc, nil
}
