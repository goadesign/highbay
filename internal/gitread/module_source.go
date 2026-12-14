// This file reads module files from one pinned Git tree without checking out
// the repository or putting blob contents in application memory.
package gitread

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/goadesign/highbay/internal/gomod"
)

type (
	// ModuleSource exposes regular files under one commit and module prefix.
	// Read and close each file before opening the next. Close releases the one
	// Git subprocess the source uses to stream blobs.
	ModuleSource struct {
		ctx    context.Context
		repo   string
		tree   string
		dirs   map[string]map[string]treeEntry
		cmd    *exec.Cmd
		input  io.WriteCloser
		output *bufio.Reader
		active bool
	}

	// treeEntry identifies one immutable object without loading its contents.
	treeEntry struct {
		mode string
		oid  string
	}

	// gitBlob reads exactly one cat-file response body before the separator.
	gitBlob struct {
		source *ModuleSource
		body   io.LimitedReader
	}
)

// NewModuleSource addresses files below prefix in commit. It opens Git only
// when a consumer needs a directory or a blob.
func NewModuleSource(ctx context.Context, repo, prefix, commit string) *ModuleSource {
	if prefix = strings.Trim(prefix, "/"); prefix != "" && prefix != "." {
		commit += ":" + prefix
	}
	return &ModuleSource{ctx: ctx, repo: repo, tree: commit, dirs: make(map[string]map[string]treeEntry)}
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
	if s.active {
		return nil, errors.New("close the previous committed module file before reading another")
	}
	if err := s.start(); err != nil {
		return nil, err
	}
	s.active = true
	if _, err := fmt.Fprintln(s.input, entry.oid); err != nil {
		return nil, fmt.Errorf("request committed module file %s: %w", name, err)
	}
	header, err := s.output.ReadSlice('\n')
	if err != nil {
		return nil, fmt.Errorf("read committed module file %s: %w", name, err)
	}
	fields := strings.Fields(string(header))
	if len(fields) != 3 || fields[0] != entry.oid || fields[1] != "blob" {
		return nil, fmt.Errorf("committed module file %s is missing or unreadable", name)
	}
	size, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || size < 0 {
		return nil, fmt.Errorf("committed module file %s has an invalid Git size", name)
	}
	return &gitBlob{source: s, body: io.LimitedReader{R: s.output, N: size}}, nil
}

// Close releases the Git reader and returns any failure from the subprocess.
func (s *ModuleSource) Close() error {
	if s.cmd == nil {
		return nil
	}
	if s.active {
		// An incomplete reader can leave Git waiting for its output to drain.
		return errors.Join(errors.New("a committed module file was left open"), s.cmd.Process.Kill(), s.cmd.Wait())
	}
	return errors.Join(s.input.Close(), s.cmd.Wait())
}

// Read returns bytes from the current blob, up to the size Git has announced.
func (b *gitBlob) Read(data []byte) (int, error) {
	return b.body.Read(data)
}

// Close consumes Git's separator and releases the source for its next read.
func (b *gitBlob) Close() error {
	if _, err := io.CopyN(io.Discard, &b.body, b.body.N); err != nil {
		return err
	}
	separator, err := b.source.output.ReadByte()
	if err != nil {
		return err
	}
	if separator != '\n' {
		return errors.New("Git did not terminate the committed module file")
	}
	b.source.active = false
	return nil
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
	raw, err := Command(s.ctx, s.repo, "ls-tree", "-z", tree).Output()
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

// start opens a single streaming Git reader for this operation's selected blobs.
func (s *ModuleSource) start() error {
	if s.cmd != nil {
		return nil
	}
	cmd := Command(s.ctx, s.repo, "cat-file", "--batch")
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return errors.Join(err, input.Close())
	}
	if err := cmd.Start(); err != nil {
		return errors.Join(err, input.Close(), output.Close())
	}
	s.input, s.output, s.cmd = input, bufio.NewReader(output), cmd
	return nil
}
