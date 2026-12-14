// This file reads module files from one pinned Git tree without checking out
// the repository or putting blob contents in application memory.
package gitread

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/gomod"
)

type (
	// ModuleSource exposes regular files under one commit and module prefix.
	// Read and close each file before opening the next. Close releases the one
	// Git subprocess the source uses to stream blobs.
	ModuleSource struct {
		blobs *BlobReader
		tree  string
		dirs  map[string]map[string]treeEntry
	}

	// treeEntry identifies one immutable object without loading its contents.
	treeEntry struct {
		mode string
		oid  string
	}
)

// NewModuleSource addresses files below prefix in commit. It opens Git only
// when a consumer needs a directory or a blob.
func NewModuleSource(ctx context.Context, repo, prefix, commit string) *ModuleSource {
	if prefix = strings.Trim(prefix, "/"); prefix != "" && prefix != "." {
		commit += ":" + prefix
	}
	return &ModuleSource{blobs: NewBlobReader(ctx, repo), tree: commit, dirs: make(map[string]map[string]treeEntry)}
}

// ReadDir returns the direct children of the named committed directory.
func (s *ModuleSource) ReadDir(name string) ([]gomod.Entry, error) {
	entries, err := s.readTree(name)
	if err != nil {
		return nil, err
	}
	children := make([]gomod.Entry, 0, len(entries))
	for file, entry := range entries {
		child := gomod.Entry{Name: file}
		switch entry.mode {
		case "040000":
			child.Type = fs.ModeDir
		case "100644", "100755":
		case "120000":
			child.Type = fs.ModeSymlink
		default:
			child.Type = fs.ModeIrregular
		}
		children = append(children, child)
	}
	slices.SortFunc(children, func(a, b gomod.Entry) int { return strings.Compare(a.Name, b.Name) })
	return children, nil
}

// OpenFile streams the original bytes of one regular Git blob. Links,
// submodules, directories and missing paths cannot supply module source.
func (s *ModuleSource) OpenFile(name string) (io.ReadCloser, error) {
	if !fs.ValidPath(name) || name == "." {
		return nil, &fs.PathError{Op: "open committed module file", Path: name, Err: fs.ErrInvalid}
	}
	entries, err := s.readTree(path.Dir(name))
	if err != nil {
		return nil, err
	}
	entry, present := entries[path.Base(name)]
	if !present {
		return nil, &fs.PathError{Op: "open committed module file", Path: name, Err: fs.ErrNotExist}
	}
	if entry.mode != "100644" && entry.mode != "100755" {
		return nil, fmt.Errorf("committed module file %s must be a regular file", name)
	}
	blob, err := s.blobs.Open(entry.oid)
	if err != nil {
		return nil, fmt.Errorf("read committed module file %s: %w", name, err)
	}
	return blob, nil
}

// Close releases the Git reader and returns any failure from the subprocess.
func (s *ModuleSource) Close() error {
	return s.blobs.Close()
}

// readTree resolves a directory through committed subtrees without following
// a symlink. It caches metadata only for the directories the caller visits.
func (s *ModuleSource) readTree(name string) (map[string]treeEntry, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "read committed module directory", Path: name, Err: fs.ErrInvalid}
	}
	if entries, cached := s.dirs[name]; cached {
		return entries, nil
	}
	tree := s.tree
	if name != "." {
		entries, err := s.readTree(path.Dir(name))
		if err != nil {
			return nil, err
		}
		entry, present := entries[path.Base(name)]
		if !present {
			return nil, &fs.PathError{Op: "read committed module directory", Path: name, Err: fs.ErrNotExist}
		}
		if entry.mode != "040000" {
			return nil, fmt.Errorf("committed module path %s must be a directory", name)
		}
		tree = entry.oid
	}
	raw, err := Command(s.blobs.ctx, s.blobs.repo, "ls-tree", "-z", tree).Output()
	if err != nil {
		return nil, fmt.Errorf("read committed module directory %s: %w", name, err)
	}
	result := make(map[string]treeEntry)
	if len(raw) != 0 {
		for row := range strings.SplitSeq(strings.TrimSuffix(string(raw), "\x00"), "\x00") {
			meta, file, ok := strings.Cut(row, "\t")
			fields := strings.Fields(meta)
			if !ok || len(fields) != 3 || file == "." || !fs.ValidPath(file) || path.Base(file) != file {
				return nil, errors.New("Git returned an invalid module tree entry")
			}
			result[file] = treeEntry{mode: fields[0], oid: fields[2]}
		}
	}
	s.dirs[name] = result
	return result, nil
}
