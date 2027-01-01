// These reads expose one reviewed overlap, or one original proposal file
// to the Architect working on its approved update.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// GetDesignUpdateConflictFile shows the exact starting change the owner can approve.
func (c *ControlPlane) GetDesignUpdateConflictFile(
	ctx context.Context, p *genhighbay.GetDesignUpdateConflictFilePayload,
) (*genhighbay.DesignOverlapDetail, error) {
	file, _, err := c.ownerOverlapFile(ctx, p.ChangeID, p.UpdateID, p.RequestRevision, p.Path)
	if err != nil {
		return nil, err
	}
	current, starting := file.current.browserVersion(), file.starting.browserVersion()
	patch, err := compareFileVersions(ctx, c.cards.dir, current, starting)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	return &genhighbay.DesignOverlapDetail{
		Path: p.Path, Current: current.fileText(), StartingResult: starting.fileText(), Patch: patch,
	}, nil
}

// GetDesignUpdateConflictText lets the owner inspect all bytes of one version,
// even when it is too large for the inline file comparison.
func (c *ControlPlane) GetDesignUpdateConflictText(
	ctx context.Context, p *genhighbay.GetDesignUpdateConflictTextPayload,
) (*genhighbay.DesignOverlapTextPage, error) {
	file, returnID, err := c.ownerOverlapFile(ctx, p.ChangeID, p.UpdateID, p.RequestRevision, p.Path)
	if err != nil {
		return nil, err
	}
	version, err := file.version(p.Version)
	if err != nil {
		return nil, err
	}
	key := designDigest("overlap-review", p.ChangeID, p.UpdateID, p.RequestRevision, returnID, p.Path, p.Version)
	return pageOverlapText(version, p.Cursor, key)
}

// ReadAssignedOverlapInput opens an original proposal or a listed source
// version in the Architect's active approved assignment.
func (c *ControlPlane) ReadAssignedOverlapInput(
	ctx context.Context, p *genhighbay.ReadAssignedOverlapInputPayload,
) (*genhighbay.DesignOverlapTextPage, error) {
	record, update, err := c.designOverlapRecord(ctx, p.ChangeID, p.UpdateID, p.RequestRevision, CallerGuide)
	if err != nil {
		return nil, err
	}
	if !assignedOverlapReview(record, update, p.RequestRevision) {
		return nil, genhighbay.MakeConflict(errors.New("the overlap is not part of that active Architect assignment"))
	}
	if overlapFileIndex(update.ApprovedOverlap, p.Path) < 0 {
		return nil, genhighbay.MakeNotFound(errors.New("the file is not listed in this assigned overlap review"))
	}
	var version designFile
	if p.Version == "current" {
		version, err = c.cards.readOverlapProposalFile(ctx, record.latest().designCommit, p.Path)
		if err != nil {
			return nil, genhighbay.MakeUnavailable(err)
		}
	} else {
		if p.Version == "starting_result" {
			return nil, genhighbay.MakeNotFound(errors.New("the version is not listed for this assigned overlap file"))
		}
		files, err := c.readDesignOverlaps(ctx, record, *update, update.ApprovedOverlap, p.Path)
		if err != nil {
			return nil, err
		}
		version, err = files[p.Path].version(p.Version)
		if err != nil {
			return nil, err
		}
	}
	current, currentUpdate, err := c.designOverlapRecord(ctx, p.ChangeID, p.UpdateID, p.RequestRevision, CallerGuide)
	if err != nil {
		return nil, err
	}
	if !assignedOverlapReview(current, currentUpdate, p.RequestRevision) ||
		!sameDesignUpdatePreparation(update, currentUpdate) {
		return nil, genhighbay.MakeConflict(errors.New("the Architect assignment changed while reading the overlap"))
	}
	key := designDigest("assigned-overlap", p.ChangeID, p.UpdateID, p.RequestRevision, update.ReturnID, p.Path, p.Version)
	return pageOverlapText(version, p.Cursor, key)
}

// ownerOverlapFile rechecks the owner's still-open review after Git reads.
// Neither the path supplied by the caller nor a cursor grants access on its own.
func (c *ControlPlane) ownerOverlapFile(
	ctx context.Context, changeID, updateID, revision, path string,
) (*designOverlap, string, error) {
	const reviewClosed = "This overlap review is no longer open. Check the update in History."
	record, update, err := c.designOverlapRecord(ctx, changeID, updateID, revision, CallerUser)
	if err != nil {
		return nil, "", err
	}
	review := update.waitingOverlap()
	if review == nil {
		return nil, "", genhighbay.MakeConflict(errors.New(reviewClosed))
	}
	if review.RequestRevision != revision {
		return nil, "", genhighbay.MakeConflict(errors.New(overlapProposalChangedMessage))
	}
	files, err := c.readDesignOverlaps(ctx, record, *update, review, path)
	if err != nil {
		return nil, "", err
	}
	currentRecord, current, err := c.designOverlapRecord(ctx, changeID, updateID, revision, CallerUser)
	if err != nil {
		return nil, "", err
	}
	currentReview := current.waitingOverlap()
	if currentReview == nil {
		return nil, "", genhighbay.MakeConflict(errors.New(reviewClosed))
	}
	if currentReview.RequestRevision != revision {
		return nil, "", genhighbay.MakeConflict(errors.New(overlapProposalChangedMessage))
	}
	if !reflect.DeepEqual(review, currentReview) || !sameDesignUpdatePreparation(update, current) {
		return nil, "", genhighbay.MakeConflict(errors.New("This overlap review changed while Highbay was reading the file. Check the update in History."))
	}
	if err := c.checkOverlapSources(currentRecord, current); err != nil {
		return nil, "", err
	}
	return files[path], update.ReturnID, nil
}

// assignedOverlapReview binds the old file read to the active assigned update,
// never to an unrelated or historical request on the same project.
func assignedOverlapReview(record storedChangeCard, update *savedDesignUpdate, revision string) bool {
	active := record.firstUnfinishedDesignUpdate()
	return active != nil && active.Item.UpdateID == update.Item.UpdateID &&
		update.Item.Status.Kind() == genhighbay.DesignUpdateStateKindApplying &&
		update.AppliedFrom == revision && update.ApprovedOverlap != nil &&
		update.ApprovedOverlap.RequestRevision == revision
}

// browserVersion bounds inline comparisons without limiting file reviewability.
func (f designFile) browserVersion() fileVersion {
	if !f.present {
		return fileVersion{}
	}
	return describeFileText([]byte(f.text))
}

// pageOverlapText continues on UTF-8 boundaries within the existing evidence
// page budget. It never treats an absent file as a page of empty text.
func pageOverlapText(file designFile, cursor *string, key string) (*genhighbay.DesignOverlapTextPage, error) {
	start, err := designContinuation(cursor, key, len(file.text))
	if err != nil {
		return nil, genhighbay.MakeConflict(fmt.Errorf("overlap continuation: %w", err))
	}
	if start < len(file.text) && !utf8.RuneStart(file.text[start]) {
		return nil, genhighbay.MakeConflict(errors.New("the overlap continuation does not start at a text boundary"))
	}
	end := min(start+designEvidencePageBytes, len(file.text))
	for end < len(file.text) && !utf8.RuneStart(file.text[end]) {
		end--
	}
	chunk := fileVersion{present: file.present, text: []byte(file.text[start:end])}
	page := &genhighbay.DesignOverlapTextPage{Content: chunk.fileText(), TotalBytes: len(file.text)}
	if end < len(file.text) {
		next := encodeCursor(key, int64(end))
		page.NextCursor = &next
	}
	return page, nil
}
