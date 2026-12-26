// This file reconciles raw embedded files in the Architect's owned draft.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/gitread"
)

// updateDraftEmbedded copies a project asset only when the draft has not
// changed it independently. Repeating after interruption compares the bytes
// already written and completes the provenance without overwriting later edits.
func updateDraftEmbedded(
	ctx context.Context, project, draft *os.Root, approved *gitread.ModuleSource,
	projectFiles, draftFiles map[string]string,
	list *madeFromRecord, entryDir string, result *genhighbay.DraftUpdateResult,
) (_ bool, retErr error) {
	projectSource := designeval.SourceFromRoot(project)
	if approved != nil {
		projectSource = approved
	}
	draftSource := designeval.SourceFromRoot(draft)
	incoming, err := embeddedDesignHashes(ctx, projectFiles, projectSource, entryDir)
	if err != nil {
		return false, err
	}
	own, err := embeddedDesignHashes(ctx, draftFiles, draftSource, entryDir)
	if err != nil {
		return false, err
	}
	paths := make(map[string]bool)
	for name := range incoming {
		paths[name] = true
	}
	for name := range list.Embedded {
		paths[name] = true
	}
	if len(paths) == 0 {
		return false, nil
	}
	dir, err := draft.Open(".")
	if err != nil {
		return false, err
	}
	defer func() { retErr = errors.Join(retErr, dir.Close()) }()
	digests := maps.Clone(list.Embedded)
	if digests == nil {
		digests = make(map[string]string)
	}
	for _, name := range slices.Sorted(maps.Keys(paths)) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		outside, base := incoming[name], list.Embedded[name]
		if outside == base {
			continue
		}
		local := own[name]
		if outside == "" && local == "" && !validEmbeddedDesignPath(name) {
			// Only the current Go inputs can identify alternate-package
			// assets to open. The old digest cannot authorize a file read.
			delete(digests, name)
			continue
		}
		if local == "" {
			local, err = hashEmbeddedInput(draftSource, name)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return false, fmt.Errorf("read draft embedded file %s: %w", name, err)
			}
		}
		if outside == "" {
			// Removing a directive leaves the underlying file in place.
			var err error
			if approved == nil {
				_, err = project.Lstat(name)
			} else {
				_, err = approved.FileMode(name)
			}
			if err == nil {
				delete(digests, name)
				continue
			} else if !errors.Is(err, fs.ErrNotExist) {
				return false, err
			}
		}
		if local != outside && local != base {
			addDraftCorrection(result, correctInDraft, name, "The draft and project folder both changed this embedded file. Highbay kept your draft copy. Compare the two files and put the intended version in the draft.")
		} else if local != outside {
			if outside == "" {
				err = writeUpdatedDraftFile(draft, name, "", absentDesignVersion)
			} else {
				err = writeDesignAsset(int(dir.Fd()), projectSource, name, outside)
			}
			if err != nil {
				return false, fmt.Errorf("update draft embedded file %s: %w", name, err)
			}
			result.Taken = append(result.Taken, name)
		}
		if outside == "" {
			delete(digests, name)
		} else {
			digests[name] = outside
		}
	}
	changed := !maps.Equal(list.Embedded, digests)
	// JSON omits an empty map. Keep the in-memory record equal to the
	// saved record that the next draft operation uses to detect changes.
	if len(digests) == 0 {
		digests = nil
	}
	list.Embedded = digests
	return changed, nil
}
