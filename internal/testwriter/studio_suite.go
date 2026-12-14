// This file supports Studio 4-layer test-writer checks: reading the immutable
// ContractFilesClosure from the build base commit, rejecting Go workspace files,
// and staging a stripped compile root (containing zero service implementations)
// before compiling and listing the evaluator suite.
package testwriter

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/goadesign/highbay/internal/designeval"
)

type (
	// closureBlobSpec records one committed contract file to stream via git cat-file --batch.
	closureBlobSpec struct {
		// rel is the module-relative slash path.
		rel string
		// oid is the Git blob object ID.
		oid string
		// isManifest marks root go.mod or go.sum.
		isManifest bool
	}
)

// readBaseContractClosure reads root {go.mod, go.sum} and every regular file
// matching designeval.IsContractClosurePath under projectRel from baseCommit in
// wc's repository via one batched `git cat-file --batch` call without touching
// the working tree.
func readBaseContractClosure(
	ctx context.Context, wc WorkingCopy, baseCommit, projectRel string, designDeps map[string]string,
) (designeval.ContractFilesClosure, error) {
	cleanPrefix := strings.Trim(path.Clean(strings.ReplaceAll(projectRel, "\\", "/")), "/")
	if cleanPrefix == "." {
		cleanPrefix = ""
	}
	lsArgs := []string{"ls-tree", "-r", "-z", baseCommit}
	if cleanPrefix != "" {
		lsArgs = append(lsArgs, "--", cleanPrefix)
	}
	out, err := wc.git(ctx, wc.dir, nil, lsArgs...)
	if err != nil {
		return designeval.ContractFilesClosure{}, fmt.Errorf("list base contract closure at %s: %w", baseCommit, err)
	}
	entries := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	nested := make(map[string]bool)
	for _, entry := range entries {
		_, name, found := strings.Cut(entry, "\t")
		if found && name != path.Join(cleanPrefix, "go.mod") && path.Base(name) == "go.mod" {
			nested[path.Dir(name)] = true
		}
	}
	var specs []closureBlobSpec
	for _, entry := range entries {
		if entry == "" {
			continue
		}
		meta, repoPath, ok := strings.Cut(entry, "\t")
		if !ok {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) < 3 {
			continue
		}
		mode, objType, oid := fields[0], fields[1], fields[2]
		rel := repoPath
		if cleanPrefix != "" {
			var has bool
			rel, has = strings.CutPrefix(repoPath, cleanPrefix+"/")
			if !has {
				continue
			}
		}
		isManifest := rel == "go.mod" || rel == "go.sum"
		insideNested := false
		for dir := path.Dir(repoPath); dir != "." && dir != cleanPrefix; dir = path.Dir(dir) {
			if nested[dir] {
				insideNested = true
				break
			}
		}
		if insideNested {
			continue
		}
		isClosure := designeval.IsContractClosurePath(rel)
		if mode != "100644" && mode != "100755" && (isManifest || isClosure || designeval.IsContractClosureDirPath(rel)) {
			return designeval.ContractFilesClosure{}, fmt.Errorf("base contract path %s must be a regular file", rel)
		}
		if !isManifest && !isClosure {
			continue
		}
		if objType != "blob" {
			return designeval.ContractFilesClosure{}, fmt.Errorf("base contract path %s is not a regular file", rel)
		}
		specs = append(specs, closureBlobSpec{rel: rel, oid: oid, isManifest: isManifest})
	}
	manifests := make(map[string]string, 2)
	files := make(map[string]string, len(specs))
	if len(specs) > 0 {
		var stdin bytes.Buffer
		for _, spec := range specs {
			stdin.WriteString(spec.oid)
			stdin.WriteByte('\n')
		}
		args := append(slices.Clone(gitFlags), "--git-dir="+wc.gitDir, "cat-file", "--batch")
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = wc.dir
		cmd.Env = gitEnv()
		cmd.Stdin = &stdin
		rawOut, err := cmd.Output()
		if err != nil {
			return designeval.ContractFilesClosure{}, fmt.Errorf("read base contract closure blobs at %s: %w", baseCommit, err)
		}
		reader := bufio.NewReader(bytes.NewReader(rawOut))
		for _, spec := range specs {
			header, err := reader.ReadString('\n')
			if err != nil {
				return designeval.ContractFilesClosure{}, fmt.Errorf("read blob header for %s: %w", spec.rel, err)
			}
			parts := strings.Fields(strings.TrimSpace(header))
			if len(parts) < 3 || parts[1] != "blob" {
				return designeval.ContractFilesClosure{}, fmt.Errorf("unexpected git cat-file header for %s: %q", spec.rel, strings.TrimSpace(header))
			}
			size, err := strconv.Atoi(parts[2])
			if err != nil || size < 0 {
				return designeval.ContractFilesClosure{}, fmt.Errorf("invalid blob size for %s: %q", spec.rel, parts[2])
			}
			buf := make([]byte, size)
			if _, err := io.ReadFull(reader, buf); err != nil {
				return designeval.ContractFilesClosure{}, fmt.Errorf("read blob content for %s: %w", spec.rel, err)
			}
			if _, err := reader.ReadByte(); err != nil {
				return designeval.ContractFilesClosure{}, fmt.Errorf("read blob trailer for %s: %w", spec.rel, err)
			}
			if spec.isManifest {
				manifests[spec.rel] = string(buf)
			} else {
				files[spec.rel] = string(buf)
			}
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
	if err := designeval.StageContractPackageInputs(ctx, parentDst, closure.Files, closure.Manifests, closure.Source); err != nil {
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
