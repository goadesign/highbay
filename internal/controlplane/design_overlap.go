// This file derives the starting bytes and review descriptors for overlaps.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designversion"
)

// designFile preserves the difference between an empty file and no file.
type designFile struct {
	text    string
	present bool
}

// designOverlap holds the exact inputs and starting result of an overlap.
// It lives only while preparing an update or reading one reviewed file.
type designOverlap struct {
	path     string
	base     designFile
	current  designFile
	incoming designFile
	starting designFile
}

// designOverlaps collects a complete review or recomputes a single file for
// its detail view. The same reconciliation writes the prepared assignment.
type designOverlaps struct {
	path  string
	files []designOverlap
}

// overlapProposalChangedMessage tells callers why the saved revision can no
// longer be used to read or decide the review.
const overlapProposalChangedMessage = "The proposal changed since this overlap review was prepared. Check the current proposal."

// designFileAt reads one version from a pinned snapshot.
func designFileAt(files map[string]string, path string) designFile {
	text, present := files[path]
	return designFile{text: text, present: present}
}

// readOverlapProposalFile opens one allowed path at a pinned internal design
// commit. A legacy intent without an evaluated design has no such file.
func (s *cardStore) readOverlapProposalFile(ctx context.Context, commit, path string) (designFile, error) {
	if commit == "" {
		return designFile{}, nil
	}
	text, found, err := readGitBlob(ctx, filepath.Join(s.dir, designRepoName), commit, path)
	if err != nil {
		return designFile{}, err
	}
	return designFile{text: string(text), present: found}, nil
}

// readOverlapSnapshot reads the whole candidate for preparation, or just the
// reviewed proposal path for an on-demand file comparison.
func (s *cardStore) readOverlapSnapshot(
	ctx context.Context, commit string, overlaps *designOverlaps,
) (map[string]string, error) {
	if overlaps.path == "" {
		files, _, err := s.readDesignCommit(ctx, commit)
		return files, err
	}
	file, err := s.readOverlapProposalFile(ctx, commit, overlaps.path)
	if err != nil {
		return nil, err
	}
	files := make(map[string]string, 1)
	if file.present {
		files[overlaps.path] = file.text
	}
	return files, nil
}

// reconcileDesignFile keeps changes made only on one side. Where both sides
// overlap, it proposes the incoming value on the conflicting lines.
func reconcileDesignFile(
	ctx context.Context, base, current, incoming designFile,
) (designFile, bool, error) {
	switch {
	case incoming == base || incoming == current:
		return current, false, nil
	case current == base:
		return incoming, false, nil
	case !base.present || !current.present || !incoming.present:
		return incoming, true, nil
	case !base.readable() || !current.readable() || !incoming.readable():
		return incoming, true, nil
	}
	merged, conflict, err := designversion.MergeFile(ctx, incoming.text, base.text, current.text)
	if err != nil {
		return designFile{}, false, err
	}
	if conflict {
		merged, err = designversion.MergeFileKeepingDraft(ctx, incoming.text, base.text, current.text)
		if err != nil {
			return designFile{}, false, err
		}
	}
	return designFile{text: merged, present: true}, conflict, nil
}

// reconcileDesignMarkdown detects overlaps in authored text. The starting
// file carries validated generated sections in source order, so the last
// source wins for a section present on both sides.
func reconcileDesignMarkdown(
	ctx context.Context, path string, base, current, incoming designFile, generatedSources [2]string,
) (designFile, bool, error) {
	if !base.readable() || !current.readable() || !incoming.readable() {
		return reconcileDesignFile(ctx, base, current, incoming)
	}
	authored := [3]designFile{base, current, incoming}
	for i := range authored {
		if !authored[i].present {
			continue
		}
		text, err := designversion.AuthoredText(path, authored[i].text)
		if err != nil {
			return designFile{}, false, err
		}
		authored[i].text = text
	}
	starting, conflict, err := reconcileDesignFile(ctx, authored[0], authored[1], authored[2])
	if err != nil || !starting.present {
		return starting, conflict, err
	}
	for _, source := range generatedSources {
		text, err := designversion.CarryGeneratedMarkdown(starting.text, source)
		if err != nil {
			return designFile{}, false, err
		}
		starting.text = text
	}
	return starting, conflict, nil
}

// apply computes a candidate file and records its overlap. Callers publish the
// candidate tree only after the whole review matches the person's approval.
func (o *designOverlaps) apply(
	ctx context.Context, files map[string]string, path string, base, incoming designFile,
	generatedSources [2]string,
) error {
	if o.path != "" && path != o.path {
		return nil
	}
	current := designFileAt(files, path)
	var starting designFile
	var conflict bool
	var err error
	if strings.HasSuffix(path, ".md") {
		starting, conflict, err = reconcileDesignMarkdown(ctx, path, base, current, incoming, generatedSources)
	} else {
		starting, conflict, err = reconcileDesignFile(ctx, base, current, incoming)
	}
	if err != nil {
		return fmt.Errorf("reconcile %q: %w", path, err)
	}
	if conflict {
		o.files = append(o.files, designOverlap{
			path: path, base: base, current: current, incoming: incoming, starting: starting,
		})
	}
	if starting.present {
		files[path] = starting.text
	} else {
		delete(files, path)
	}
	return nil
}

// review returns a complete, body-free review or the reason it cannot be read.
func (o designOverlaps) review(
	revision string,
) (*genhighbay.DesignOverlapReview, *genhighbay.DesignUpdateObstacle) {
	if len(o.files) == 0 {
		return nil, nil
	}
	files := make([]*genhighbay.DesignOverlapFile, 0, len(o.files))
	for _, file := range o.files {
		if !file.base.readable() || !file.current.readable() || !file.incoming.readable() ||
			!file.starting.readable() {
			path := file.path
			unavailable := genhighbay.NewDesignUpdateObstacleConflictUnavailable(
				&genhighbay.DesignOverlapUnavailable{
					RequestRevision: revision, Path: &path,
					Reason: "Highbay couldn’t read this overlap as text. Stop the update and reconcile the file before requesting the update again.",
				},
			)
			return nil, &unavailable
		}
		kind := "file"
		switch {
		case !file.starting.present:
			kind = "deleted"
		case !file.current.present && file.starting.text == "":
			kind = "restored_empty_file"
		case !file.current.present:
			kind = "restored_file"
		case file.starting.text == "":
			kind = "empty_file"
		case !file.base.present:
			kind = "replaced_file"
		}
		files = append(files, &genhighbay.DesignOverlapFile{Path: file.path, StartingResult: kind})
	}
	slices.SortFunc(files, func(a, b *genhighbay.DesignOverlapFile) int {
		return strings.Compare(a.Path, b.Path)
	})
	return &genhighbay.DesignOverlapReview{RequestRevision: revision, Files: files}, nil
}

// readable reports whether a version can be reviewed without changing bytes.
func (f designFile) readable() bool {
	return !f.present || utf8.ValidString(f.text) && strings.IndexByte(f.text, 0) < 0
}

// waitingOverlap returns the review an owner can approve now.
func (u *savedDesignUpdate) waitingOverlap() *genhighbay.DesignOverlapReview {
	waiting, ok := u.Item.Status.AsNeedsAttention()
	if !ok {
		return nil
	}
	review, _ := waiting.Attention.AsConflict()
	return review
}

// legacyOverlapApplying holds an old assignment that might contain choices
// the person never saw. Its files remain available until the owner recovers it.
func (u *savedDesignUpdate) legacyOverlapApplying() bool {
	return u.LegacyResolveAgainst != "" && u.Item.Status.Kind() == genhighbay.DesignUpdateStateKindApplying
}

// keepLegacyOverlapInputs preserves the private files of a stopped old
// assignment, including any edits the Architect made before upgrading.
func (u *savedDesignUpdate) keepLegacyOverlapInputs() bool {
	return u.LegacyResolveAgainst != "" && u.AppliedFrom != "" &&
		u.Item.Status.Kind() == genhighbay.DesignUpdateStateKindNotApplied
}

// overlapStatusFor tells the owner when an old decision is no longer safe
// to apply. The stored assignment is kept intact for recovery.
func (u *savedDesignUpdate) overlapStatusFor(revision string) genhighbay.DesignUpdateState {
	if u.legacyOverlapApplying() {
		return unavailableDesignOverlap(revision, nil,
			"This assignment followed an older incomplete overlap review. Stop the update and start again from the saved proposal. The previous assigned files remain available for recovery.")
	}
	if waiting, ok := u.Item.Status.AsNeedsAttention(); ok {
		if review, ok := waiting.Attention.AsConflict(); ok && review.RequestRevision != revision {
			return unavailableDesignOverlap(revision, nil,
				"The proposal changed after this overlap review opened. Stop the update and request it again against the current proposal.")
		}
		if unavailable, ok := waiting.Attention.AsConflictUnavailable(); ok && unavailable.RequestRevision != revision {
			return unavailableDesignOverlap(revision, unavailable.Path, unavailable.Reason)
		}
	}
	return u.Item.Status
}

// canStopOverlap fences stopping by the same revision as the current review.
func (u *savedDesignUpdate) canStopOverlap(revision string) bool {
	waiting, ok := u.overlapStatusFor(revision).AsNeedsAttention()
	if !ok {
		return false
	}
	if review, ok := waiting.Attention.AsConflict(); ok {
		return review.RequestRevision == revision
	}
	unavailable, ok := waiting.Attention.AsConflictUnavailable()
	return ok && unavailable.RequestRevision == revision
}

// unavailableDesignOverlap represents a blocked review with an explicit Stop.
func unavailableDesignOverlap(revision string, path *string, reason string) genhighbay.DesignUpdateState {
	return genhighbay.NewDesignUpdateStateNeedsAttention(&genhighbay.DesignUpdateAttention{
		Attention: genhighbay.NewDesignUpdateObstacleConflictUnavailable(&genhighbay.DesignOverlapUnavailable{
			RequestRevision: revision, Path: path, Reason: reason,
		}),
	})
}

// designOverlapRecord reads the exact current update under the card lock.
// The returned record is a private snapshot for subsequent source reads.
func (c *ControlPlane) designOverlapRecord(
	ctx context.Context, changeID, updateID, revision string, role CallerKind,
) (storedChangeCard, *savedDesignUpdate, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok || principal.Kind != role {
		return storedChangeCard{}, nil, genhighbay.MakeForbidden(errors.New("this overlap read requires its owner or assigned Architect"))
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	record, err := c.ownedCard(principal, changeID)
	if err != nil {
		return record, nil, err
	}
	update := record.designUpdate(updateID)
	if update == nil {
		return record, nil, genhighbay.MakeNotFound(errors.New("the Design update does not exist on this change"))
	}
	if record.latest().card.RequestRevision != revision {
		return record, nil, genhighbay.MakeConflict(errors.New(overlapProposalChangedMessage))
	}
	return record, update, nil
}

// readDesignOverlaps uses the same pinned merger as assignment preparation.
// Recomputing the whole set is required for approval. A detail read instead
// merges only the requested path and checks its descriptor from the review.
func (c *ControlPlane) readDesignOverlaps(
	ctx context.Context, record storedChangeCard, update savedDesignUpdate,
	review *genhighbay.DesignOverlapReview, path string,
) ([]designOverlap, error) {
	overlaps := designOverlaps{path: path}
	index := -1
	if path != "" {
		index = overlapFileIndex(review, path)
		if index < 0 {
			return nil, genhighbay.MakeNotFound(errors.New("the file is not listed in this overlap review"))
		}
	}
	_, _, attention, err := c.prepareDesignUpdateSource(ctx, record, update, &overlaps)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	if attention != nil {
		return nil, genhighbay.MakeUnavailable(errors.New("Highbay cannot read the pinned overlap inputs; stop this update or restore the source"))
	}
	actual, unavailable := overlaps.review(review.RequestRevision)
	if unavailable != nil {
		return nil, genhighbay.MakeUnavailable(errors.New("Highbay cannot read the complete overlap as text"))
	}
	if path == "" && reflect.DeepEqual(review, actual) {
		return overlaps.files, nil
	}
	if index >= 0 && actual != nil && reflect.DeepEqual(actual.Files[0], review.Files[index]) {
		return overlaps.files, nil
	}
	return nil, genhighbay.MakeConflict(errors.New("The files no longer match this overlap review. Check the update in History."))
}

// overlapFileIndex checks membership against the stored, complete review.
func overlapFileIndex(review *genhighbay.DesignOverlapReview, path string) int {
	i, found := slices.BinarySearchFunc(review.Files, path, func(file *genhighbay.DesignOverlapFile, path string) int {
		return strings.Compare(file.Path, path)
	})
	if !found {
		return -1
	}
	return i
}
