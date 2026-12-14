// This file describes the embedded files changed by a saved proposal.
package controlplane

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// embeddedReviewBytes reserves 4 KiB of the proposal result for asset metadata.
const embeddedReviewBytes = 4 << 10

// embeddedChanges returns the changed assets for one Studio comparison.
// It reads a bounded set of metadata and selectively reads short text files.
func (s *cardStore) embeddedChanges(
	ctx context.Context, before, after string,
) (*genhighbay.EmbeddedDesignChanges, error) {
	changed, err := s.changedDesignPaths(ctx, before, after)
	if err != nil {
		return nil, err
	}
	var selected []string
	var count int
	budget := embeddedReviewBytes
	for _, name := range changed {
		if validProvenancePath(name) {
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
	newSizes, err := s.designAssetSizes(ctx, after, selected)
	if err != nil {
		return nil, err
	}
	oldSizes, err := s.designAssetSizes(ctx, before, selected)
	if err != nil {
		return nil, err
	}
	files := make([]*genhighbay.EmbeddedDesignChange, 0, len(selected))
	for _, name := range selected {
		size, exists := newSizes[name]
		oldSize, existed := oldSizes[name]
		change := "modified"
		switch {
		case !exists && existed:
			change, size = "removed", oldSize
		case exists && !existed:
			change = "added"
		case !exists:
			return nil, fmt.Errorf("embedded design file %q is missing from both recorded revisions", name)
		}
		file := &genhighbay.EmbeddedDesignChange{Path: name, Change: change, SizeBytes: size}
		if oldSize <= int64(budget) && newSizes[name] <= int64(budget) {
			file.Before, err = s.embeddedReviewText(ctx, before, name, existed)
			if err != nil {
				return nil, err
			}
			file.After, err = s.embeddedReviewText(ctx, after, name, exists)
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
func (s *cardStore) embeddedReviewText(
	ctx context.Context, commit, name string, exists bool,
) (*string, error) {
	if !exists {
		return nil, nil
	}
	repo := filepath.Join(s.dir, designRepoName)
	raw, found, err := readGitBlob(ctx, repo, commit, name)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("recorded embedded file %q disappeared from revision %s", name, commit)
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

// designAssetSizes reads the selected blob sizes without opening the assets.
func (s *cardStore) designAssetSizes(
	ctx context.Context, commit string, names []string,
) (map[string]int64, error) {
	sizes := make(map[string]int64, len(names))
	if commit == "" || len(names) == 0 {
		return sizes, nil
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
		sizes[name] = size
	}
	return sizes, nil
}
