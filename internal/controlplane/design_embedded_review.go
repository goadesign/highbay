// This file describes the embedded files changed by a saved proposal.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/gitread"
)

// designAssetEntry pairs the selected committed object with its review size.
type designAssetEntry struct {
	committedTreeEntry
	size int64
}

// embeddedReviewBytes reserves 4 KiB of the proposal result for asset metadata.
const embeddedReviewBytes = 4 << 10

// embeddedChanges returns the changed assets for one Studio comparison.
// It reads a bounded set of metadata and selectively reads short text files.
func (s *cardStore) embeddedChanges(
	ctx context.Context, before, after string, beforeAuthored, afterAuthored map[string]string,
) (_ *genhighbay.EmbeddedDesignChanges, retErr error) {
	changed, err := s.changedDesignPaths(ctx, before, after)
	if err != nil {
		return nil, err
	}
	var selected []string
	var count int
	budget := embeddedReviewBytes
	for _, name := range changed {
		_, wasAuthored := beforeAuthored[name]
		_, nowAuthored := afterAuthored[name]
		if wasAuthored || nowAuthored {
			continue
		}
		count++
		// Reserve the escaped path plus the fixed fields and an Int64 size.
		cost := len(strconv.QuoteToASCII(name)) + 96
		if budget >= cost && count == len(selected)+1 {
			budget -= cost
			selected = append(selected, name)
		}
	}
	if count == 0 {
		return nil, nil
	}
	newEntries, err := s.designAssetEntries(ctx, after, selected)
	if err != nil {
		return nil, err
	}
	oldEntries, err := s.designAssetEntries(ctx, before, selected)
	if err != nil {
		return nil, err
	}
	repo := filepath.Join(s.dir, designRepoName)
	blobs := gitread.NewBlobReader(ctx, repo)
	defer func() { retErr = errors.Join(retErr, blobs.Close()) }()
	files := make([]*genhighbay.EmbeddedDesignChange, 0, len(selected))
	for _, name := range selected {
		newEntry, exists := newEntries[name]
		oldEntry, existed := oldEntries[name]
		size := newEntry.size
		change := "modified"
		switch {
		case !exists && existed:
			change, size = "removed", oldEntry.size
		case exists && !existed:
			change = "added"
		case !exists:
			return nil, fmt.Errorf("embedded design file %q is missing from both recorded revisions", name)
		}
		file := &genhighbay.EmbeddedDesignChange{Path: name, Change: change, SizeBytes: size}
		if oldEntry.size <= int64(budget) && newEntry.size <= int64(budget) {
			file.Before, err = embeddedReviewText(blobs, before, name, oldEntry, existed)
			if err != nil {
				return nil, err
			}
			file.After, err = embeddedReviewText(blobs, after, name, newEntry, exists)
			if err != nil {
				return nil, err
			}
			cost := embeddedReviewTextCost(file.Before) + embeddedReviewTextCost(file.After)
			if cost > budget {
				file.Before, file.After = nil, nil
			} else {
				budget -= cost
			}
		}
		files = append(files, file)
	}
	return &genhighbay.EmbeddedDesignChanges{Files: files, Remaining: count - len(files)}, nil
}

// embeddedReviewText reads one previously sized blob as text. Binary blobs
// and absent versions have no review text.
func embeddedReviewText(
	blobs *gitread.BlobReader, commit, name string, entry designAssetEntry, exists bool,
) (*string, error) {
	if !exists {
		return nil, nil
	}
	if !entry.regular() {
		return nil, fmt.Errorf("recorded embedded file %q is not regular in revision %s", name, commit)
	}
	raw, err := readGitBlobByID(blobs, entry.oid)
	if err != nil {
		return nil, fmt.Errorf("read recorded embedded file %q in revision %s: %w", name, commit, err)
	}
	if !utf8.Valid(raw) {
		return nil, nil
	}
	text := string(raw)
	for _, character := range text {
		if unicode.IsControl(character) && character != '\n' && character != '\r' && character != '\t' {
			return nil, nil
		}
	}
	return &text, nil
}

// embeddedReviewTextCost reserves field syntax and escaped text in the result.
func embeddedReviewTextCost(text *string) int {
	if text == nil {
		return 0
	}
	return len(strconv.QuoteToASCII(*text)) + 16
}

// designAssetEntries reads the selected objects and sizes without opening
// their contents. The review uses the sizes to choose which text to read.
func (s *cardStore) designAssetEntries(
	ctx context.Context, commit string, names []string,
) (map[string]designAssetEntry, error) {
	entries := make(map[string]designAssetEntry, len(names))
	if commit == "" || len(names) == 0 {
		return entries, nil
	}
	repo := filepath.Join(s.dir, designRepoName)
	args := append([]string{"ls-tree", "-r", "-l", "-z", commit, "--"}, names...)
	raw, err := runGitRead(ctx, repo, args...)
	if err != nil {
		return nil, err
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(string(raw), "\x00"), "\x00") {
		if line == "" {
			continue
		}
		metadata, name, found := strings.Cut(line, "\t")
		fields := strings.Fields(metadata)
		if !found || len(fields) != 4 || fields[1] != "blob" {
			return nil, fmt.Errorf("invalid recorded embedded design entry %q", name)
		}
		size, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil || size < 0 {
			return nil, fmt.Errorf("invalid recorded embedded design size for %q", name)
		}
		entries[name] = designAssetEntry{committedTreeEntry: committedTreeEntry{mode: fields[0], oid: fields[2]}, size: size}
	}
	return entries, nil
}
