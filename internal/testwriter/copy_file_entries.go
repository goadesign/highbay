// This file reads the Git entries for one path selected from a registered copy.
package testwriter

import (
	"context"
	"errors"
	"strconv"
	"strings"
)

// CopyFileEntry is a Git mode and object identity. An empty entry means
// that no file exists at the selected path in that version.
type CopyFileEntry struct {
	// Mode is the six-digit mode stored by Git (a regular file, link or submodule).
	Mode string
	// ObjectID identifies the recorded Git object in the shared repository.
	ObjectID string
}

// CopyFileEntries names the exact HEAD and index versions of one path.
type CopyFileEntries struct {
	// Head is the selected path's entry in the requested commit.
	Head CopyFileEntry
	// Index is the selected path's stage-zero entry.
	Index CopyFileEntry
	// Conflict holds the base, ours and theirs entries of an unresolved path.
	Conflict [3]CopyFileEntry
}

// FileEntries reads one literal path in an exact commit and in the copy's own
// index. Directory entries do not stand in for a file at the selected path.
func (w WorkingCopy) FileEntries(ctx context.Context, head, path string) (CopyFileEntries, error) {
	selector := ":(literal)" + path
	tree, err := w.git(ctx, w.dir, nil, "ls-tree", "--full-tree", "-z", head, "--", selector)
	if err != nil {
		return CopyFileEntries{}, err
	}
	index, err := w.git(ctx, w.dir, nil, "ls-files", "--stage", "-z", "--", selector)
	if err != nil {
		return CopyFileEntries{}, err
	}
	var files CopyFileEntries
	for entry := range strings.SplitSeq(tree, "\x00") {
		metadata, name, ok := strings.Cut(entry, "\t")
		if !ok || name != path {
			continue
		}
		fields := strings.Fields(metadata)
		if len(fields) != 3 {
			return CopyFileEntries{}, errors.New("Git returned an invalid tree entry for the selected file")
		}
		if fields[1] != "tree" {
			files.Head = CopyFileEntry{Mode: fields[0], ObjectID: fields[2]}
		}
	}
	for entry := range strings.SplitSeq(index, "\x00") {
		metadata, name, ok := strings.Cut(entry, "\t")
		if !ok || name != path {
			continue
		}
		fields := strings.Fields(metadata)
		if len(fields) != 3 {
			return CopyFileEntries{}, errors.New("Git returned an invalid index entry for the selected file")
		}
		stage, err := strconv.Atoi(fields[2])
		if err != nil || stage < 0 || stage > len(files.Conflict) {
			return CopyFileEntries{}, errors.New("Git returned an invalid index stage for the selected file")
		}
		version := CopyFileEntry{Mode: fields[0], ObjectID: fields[1]}
		if stage == 0 {
			files.Index = version
		} else {
			files.Conflict[stage-1] = version
		}
	}
	return files, nil
}
