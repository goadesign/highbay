// This file walks a committed Git tree in order without buffering its listing.
package gitread

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

type (
	// TreeEntry identifies a committed file, symlink, or submodule without
	// reading its object. Path is slash-separated and relative to the walk's
	// directory.
	TreeEntry struct {
		// Path preserves the name bytes returned by Git.
		Path string
		// Mode distinguishes regular files, executables, symlinks and gitlinks.
		Mode string
		// ObjectID is the full blob ID or the commit ID of a gitlink.
		ObjectID string
	}

	// treeDiagnostics retains the start of Git's stderr and drains the rest.
	treeDiagnostics []byte
)

// maxTreeDiagnosticBytes bounds the stderr included in a tree-read error.
const maxTreeDiagnosticBytes = 4 << 10

// WalkTree visits entries at a full commit ID under a literal repository
// directory, or the entire tree when prefix is empty. A prefix has no trailing
// slash. The caller must discard visited entries on error.
func WalkTree(
	ctx context.Context, repo, commit, prefix string, visit func(TreeEntry),
) error {
	if !validObjectID(commit) {
		return errors.New("invalid Git commit ID")
	}
	args := []string{"ls-tree", "-r", "-z", "--full-tree", commit}
	if prefix != "" {
		prefix += "/"
		args = append(args, "--", prefix)
	}
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := Command(work, repo, args...)
	var stderr treeDiagnostics
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	readErr := readTreeEntries(bufio.NewReader(stdout), prefix, visit)
	if readErr != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("list committed files: %w", ctx.Err())
	case readErr != nil:
		return readErr
	case strings.Contains(string(stderr), "unknown option: --no-lazy-fetch"):
		return errors.New("Highbay needs Git 2.45 or newer (for --no-lazy-fetch, so its reads never download objects)")
	case waitErr != nil:
		return fmt.Errorf("list committed files: %w: %s", waitErr, strings.TrimSpace(string(stderr)))
	default:
		return nil
	}
}

// Write records bounded diagnostics while letting Git finish or exit normally.
func (d *treeDiagnostics) Write(data []byte) (int, error) {
	keep := min(len(data), maxTreeDiagnosticBytes-len(*d))
	*d = append(*d, data[:keep]...)
	return len(data), nil
}

// readTreeEntries validates one NUL-terminated entry before the caller sees it.
// Only the entry metadata is split on whitespace. Git sends the filename bytes
// directly when -z is set, including tabs and newlines within a name.
func readTreeEntries(entries *bufio.Reader, prefix string, visit func(TreeEntry)) error {
	for {
		record, err := entries.ReadString(0)
		if err == io.EOF && record == "" {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read committed tree entry: %w", err)
		}
		meta, name, found := strings.Cut(strings.TrimSuffix(record, "\x00"), "\t")
		fields := strings.Fields(meta)
		rel, inside := strings.CutPrefix(name, prefix)
		if !found || !inside || len(fields) != 3 || rel == "." || rel == ".." ||
			path.Clean(rel) != rel || path.IsAbs(rel) || strings.HasPrefix(rel, "../") {
			return errors.New("git ls-tree returned an invalid tree entry")
		}
		mode, kind, oid := fields[0], fields[1], fields[2]
		switch mode {
		case "100644", "100755", "120000":
			if kind != "blob" {
				return errors.New("git ls-tree reported a file without a blob")
			}
		case "160000":
			if kind != "commit" {
				return errors.New("git ls-tree reported a gitlink without a commit")
			}
		default:
			return errors.New("git ls-tree reported an invalid file mode")
		}
		if !validObjectID(oid) {
			return errors.New("git ls-tree returned an invalid object ID")
		}
		visit(TreeEntry{Path: rel, Mode: mode, ObjectID: oid})
	}
}
