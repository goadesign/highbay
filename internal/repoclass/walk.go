// This file implements symlink-safe, bounded working-tree traversal and shared
// relative-path filtering used by both Git committed-tree and working-tree scans.
package repoclass

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

type (
	// fileEntry is one discovered file in either the committed tree or working tree.
	fileEntry struct {
		// RelPath is the clean slash-separated path relative to the inspected root.
		RelPath string
		// Regular is true only for ordinary regular files (never symlinks, FIFOs,
		// or gitlinks/submodules).
		Regular bool
		// Symlink is true when the entry is a symbolic link.
		Symlink bool
		// GitObjectID is set when the entry came from git ls-tree; empty for
		// working-tree entries.
		GitObjectID string
		// Modified records the working-tree file's modification time.
		Modified int64
	}

	// walkSnapshot holds bounded file entries read from a directory tree.
	walkSnapshot struct {
		// Entries holds every non-skipped file discovered within Limits.
		Entries []fileEntry
		// ScanComplete is true only when traversal never hit MaxEntries or MaxDepth.
		ScanComplete bool
		// IncompleteAt names the first relative path where traversal stopped.
		IncompleteAt string
	}
)

var (
	// errFileOversized indicates a requested regular file exceeded Limits.MaxFileBytes.
	errFileOversized = errors.New("file exceeds inspection size bound")
	// errFileNotRegular indicates a requested entry is a symlink or special file.
	errFileNotRegular = errors.New("file is not a regular file")
	// skippedDirNames are dependency, VCS, build-cache, and Highbay working-copy
	// directories excluded from repository classification scans.
	skippedDirNames = map[string]bool{
		".git":             true,
		".hg":              true,
		".svn":             true,
		"vendor":           true,
		"node_modules":     true,
		"testdata":         true,
		".highbay-draft":   true,
		".highbay-skeptic": true,
		".highbay-tests":   true,
		".highbay-build":   true,
		".next":            true,
		".nuxt":            true,
		".venv":            true,
		"__pycache__":      true,
		"target":           true,
		"dist":             true,
		"public":           true,
		"resources":        true,
		"_vendor":          true,
	}
)

// walkWorkingTree traverses physDir without following symlinks and stops cleanly
// when limits.MaxEntries or limits.MaxDepth is reached.
func walkWorkingTree(ctx context.Context, physDir string, limits Limits) (walkSnapshot, error) {
	snap := walkSnapshot{ScanComplete: true}
	var visit func(absDir, relDir string, depth int) error
	visit = func(absDir, relDir string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := os.ReadDir(absDir)
		if err != nil {
			return fmt.Errorf("read directory %s: %w", absDir, err)
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			relPath := name
			if relDir != "" {
				relPath = relDir + "/" + name
			}
			info, err := os.Lstat(filepath.Join(absDir, name))
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				return fmt.Errorf("stat %s: %w", relPath, err)
			}
			mode := info.Mode()
			if mode&os.ModeSymlink != 0 {
				if skippedDirNames[name] {
					continue
				}
				if len(snap.Entries) >= limits.MaxEntries {
					snap.ScanComplete = false
					if snap.IncompleteAt == "" {
						snap.IncompleteAt = relPath
					}
					return nil
				}
				snap.Entries = append(snap.Entries, fileEntry{
					RelPath:  relPath,
					Symlink:  true,
					Modified: info.ModTime().UnixNano(),
				})
				continue
			}
			if mode.IsDir() {
				if skippedDirNames[name] || strings.HasPrefix(name, ".highbay-") {
					continue
				}
				if depth+1 > limits.MaxDepth {
					snap.ScanComplete = false
					if snap.IncompleteAt == "" {
						snap.IncompleteAt = relPath
					}
					continue
				}
				if err := visit(filepath.Join(absDir, name), relPath, depth+1); err != nil {
					return err
				}
				if !snap.ScanComplete && len(snap.Entries) >= limits.MaxEntries {
					return nil
				}
				continue
			}
			if len(snap.Entries) >= limits.MaxEntries {
				snap.ScanComplete = false
				if snap.IncompleteAt == "" {
					snap.IncompleteAt = relPath
				}
				return nil
			}
			snap.Entries = append(snap.Entries, fileEntry{
				RelPath:  relPath,
				Regular:  mode.IsRegular(),
				Modified: info.ModTime().UnixNano(),
			})
		}
		return nil
	}
	if err := visit(physDir, "", 0); err != nil {
		return walkSnapshot{}, err
	}
	return snap, nil
}

// WorkingTreeVersion describes a folder without committed Git history by the
// file metadata and first-commit readiness the classifier observes. A change
// in staging alone can unblock initialization without touching a working file.
func WorkingTreeVersion(ctx context.Context, dir string) (string, error) {
	limits := DefaultLimits()
	snapshot, err := walkWorkingTree(ctx, dir, limits)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
		staged, err := unbornIndexHasChanges(ctx, dir, limits.GitTimeout)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(hash, "staged %t\n", staged)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	fmt.Fprintf(hash, "%t %q\n", snapshot.ScanComplete, snapshot.IncompleteAt)
	for _, entry := range snapshot.Entries {
		fmt.Fprintf(hash, "%q %t %t %d\n", entry.RelPath, entry.Regular, entry.Symlink, entry.Modified)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// readBoundedRegularFile reads relPath inside root using os.Root so symlinks
// and path traversal outside root can never be followed.
func readBoundedRegularFile(
	root *os.Root, relPath string, maxBytes int64,
) (data []byte, err error) {
	info, err := root.Lstat(relPath)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errFileNotRegular
	}
	if info.Size() > maxBytes {
		return nil, errFileOversized
	}
	f, err := root.Open(relPath)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = errors.Join(err, f.Close())
	}()
	data, err = io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errFileOversized
	}
	return data, nil
}

// readRegularFilePrefix reads at most prefixBytes from regular file relPath
// inside root without following symlinks or rejecting files larger than
// MaxFileBytes. Used for checking leading generated-file headers under gen/.
func readRegularFilePrefix(
	root *os.Root, relPath string, prefixBytes int64,
) (data []byte, err error) {
	info, err := root.Lstat(relPath)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errFileNotRegular
	}
	f, err := root.Open(relPath)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = errors.Join(err, f.Close())
	}()
	return io.ReadAll(io.LimitReader(f, prefixBytes))
}

// shouldSkipRelPath reports whether any directory segment of relPath is skipped.
// Dot-directories other than VCS/venv/Highbay working copies stay visible so
// repository manifests and docs remain inspectable.
func shouldSkipRelPath(relPath string) bool {
	parts := strings.Split(path.Clean(relPath), "/")
	for i := 0; i < len(parts)-1; i++ {
		if skippedDirNames[parts[i]] || strings.HasPrefix(parts[i], ".highbay-") {
			return true
		}
	}
	return false
}

// depthOfRelPath returns the directory nesting depth of relPath (0 at root).
func depthOfRelPath(relPath string) int {
	clean := path.Clean(relPath)
	if clean == "." || clean == "" {
		return 0
	}
	return strings.Count(clean, "/")
}
