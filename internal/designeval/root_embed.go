// This file selects embedded inputs of the main module's authored design.
package designeval

import (
	"context"
	"errors"
	"fmt"
	"go/build"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// authoredGoInfo describes one virtual Go input to go/build. Its contents are
// read directly from the already-selected authored source.
type authoredGoInfo struct {
	name string
	size int64
}

// EmbeddedDesignPaths lists the regular files the main module's authored
// packages reach through Go embed. Both the draft reader and the compiler
// use this selection. The caller keeps source open during the operation.
func EmbeddedDesignPaths(
	ctx context.Context, files map[string]string, source ModuleSource, entryDir string,
) ([]string, error) {
	return embeddedDesignPaths(ctx, files, source, func(name string) bool {
		return IsAuthoredDesignPath(name) || IsGoaEntrySourcePath(name, entryDir)
	})
}

// embeddedDesignPaths reads embed directives only from the supplied design scope.
func embeddedDesignPaths(
	ctx context.Context, files map[string]string, source ModuleSource, authored func(string) bool,
) ([]string, error) {
	packages := make(map[string][]string)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		content := files[name]
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !snapshotGoFile(name) || !authored(name) || !strings.Contains(content, "//go:embed") {
			continue
		}
		if ignoredGoHeader(strings.NewReader(content)) {
			continue
		}
		dir := path.Dir(name)
		info := authoredGoInfo{name: path.Base(name), size: int64(len(content))}
		loader := oneGoFile(info)
		loader.IsDir = func(candidate string) bool { return candidate == filepath.FromSlash(dir) }
		loader.OpenFile = func(candidate string) (io.ReadCloser, error) {
			if filepath.Base(candidate) != info.name {
				return nil, fs.ErrNotExist
			}
			return io.NopCloser(strings.NewReader(content)), nil
		}
		pkg, err := loader.ImportDir(filepath.FromSlash(dir), 0)
		if err != nil {
			return nil, err
		}
		if len(pkg.CgoFiles) == 0 && len(pkg.EmbedPatterns) > 0 {
			packages[dir] = append(packages[dir], pkg.EmbedPatterns...)
		}
	}
	assets := make(map[string]bool)
	for _, dir := range slices.Sorted(maps.Keys(packages)) {
		if source == nil {
			return nil, &snapshotValidationError{err: fmt.Errorf("%s embeds files, but the design has no module source", dir)}
		}
		patterns := packages[dir]
		slices.Sort(patterns)
		if err := selectEmbeddedFiles(ctx, source, dir, slices.Compact(patterns), func(name string) error {
			assets[name] = true
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return slices.Sorted(maps.Keys(assets)), nil
}

// stageRootEmbeddedFiles streams the selected main-module assets into a
// compiler-owned copy. If Go source is also embedded, Go reads its exact bytes.
func stageRootEmbeddedFiles(
	ctx context.Context, dest string, files map[string]string, source ModuleSource, designDir string,
) error {
	names, err := EmbeddedDesignPaths(ctx, files, source, designDir)
	if err != nil {
		return err
	}
	for _, name := range names {
		output := filepath.Join(dest, filepath.FromSlash(name))
		if err := stageRootEmbeddedFile(source, name, output); err != nil {
			return fmt.Errorf("stage embedded design file %s: %w", name, err)
		}
	}
	return nil
}

// stageRootEmbeddedFile copies one asset without accumulating its bytes in memory.
func stageRootEmbeddedFile(source ModuleSource, name, output string) (retErr error) {
	input, err := source.OpenFile(name)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, input.Close()) }()
	if err := os.MkdirAll(filepath.Dir(output), 0o750); err != nil {
		return err
	}
	// A selected asset can also be Go source or a generated artifact already
	// staged in the private compiler tree. Compile with the recorded bytes.
	info, err := os.Lstat(output)
	if err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("compiler destination %q is not a regular file", output)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(file, input)
	return errors.Join(copyErr, file.Close())
}

// oneGoFile lets go/build classify a single Go file across platform tags.
// Its caller handles tool-only files and uses the result with cgo disabled.
func oneGoFile(info fs.FileInfo) build.Context {
	loader := build.Default
	loader.UseAllFiles = true
	loader.CgoEnabled = true
	loader.ReadDir = func(string) ([]fs.FileInfo, error) { return []fs.FileInfo{info}, nil }
	return loader
}

func (f authoredGoInfo) Name() string     { return f.name }
func (f authoredGoInfo) Size() int64      { return f.size }
func (authoredGoInfo) Mode() fs.FileMode  { return 0o600 }
func (authoredGoInfo) ModTime() time.Time { return time.Time{} }
func (authoredGoInfo) IsDir() bool        { return false }
func (authoredGoInfo) Sys() any           { return nil }
