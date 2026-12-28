// This file records the draft provenance that belongs to an evaluated Story revision.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"
)

// cloneMadeFromSnapshot lets a revision own its history independently of the
// retained operation and later list writes. An unevaluated intent has no snapshot.
func cloneMadeFromSnapshot(saved *madeFromSnapshot) *madeFromSnapshot {
	if saved == nil {
		return nil
	}
	cloned := &madeFromSnapshot{
		Embedded:      maps.Clone(saved.Embedded),
		Start:         saved.Start,
		ProjectCommit: saved.ProjectCommit,
		Entries:       maps.Clone(saved.Entries),
	}
	cloned.Start.FolderVersions = maps.Clone(saved.Start.FolderVersions)
	for file, versions := range cloned.Entries {
		cloned.Entries[file] = slices.Clone(versions)
	}
	if saved.Start.Dropped != nil {
		dropped := *saved.Start.Dropped
		dropped.BranchTips = maps.Clone(dropped.BranchTips)
		cloned.Start.Dropped = &dropped
	}
	return cloned
}

// recordDrawingReviewSnapshot records the exact starting design and evaluated
// edits in order, including file additions and removals. Build checks the
// resulting history before replacing any project files. The draft and card
// locks serialize the shared write numbers and version files. Only the write
// number advances in the ordinary draft's record.
func (c *ControlPlane) recordDrawingReviewSnapshot(
	ctx context.Context, startingDesignCommit string, snapshot refreshedSnapshot,
) error {
	ordinary, exists, err := c.cards.loadMadeFrom()
	if err != nil {
		return err
	}
	if !exists || startingDesignCommit == "" {
		return architectureRepairUnavailable()
	}
	starting, _, err := c.cards.readAuthoredDesignInputs(ctx, startingDesignCommit)
	if err != nil {
		return err
	}
	design, _ := splitAuthoredAndManifests(snapshot.files, snapshot.entryDir)
	paths := designPaths(nil, starting, design)
	startWrite := ordinary.Write + 1
	local := madeFromRecord{Write: startWrite, Entries: map[string][]madeFromVersion{}}
	for _, file := range paths {
		if _, err := c.enterDraftVersion(&local, file, starting); err != nil {
			return err
		}
	}
	local.Write++
	for _, file := range paths {
		if local.Entries[file][0].Version == designFileVersion(design, file) {
			continue
		}
		if _, err := c.enterDraftVersion(&local, file, design); err != nil {
			return err
		}
	}
	ordinary.Write = local.Write
	if err := c.cards.saveMadeFrom(ordinary); err != nil {
		return err
	}
	snapshot.madeFrom.Start.Write = startWrite
	snapshot.madeFrom.Entries = local.Entries
	return nil
}

// recordRefreshedSnapshot checks Drop at the card-save boundary and enters only
// this evaluated design's versions. The live list retains intervening work; the
// card keeps the operation's history plus its own saved versions at this write.
// draftMu and c.mu are held, in that order. Blobs and list precede the card.
func (c *ControlPlane) recordRefreshedSnapshot(
	span trace.Span, snapshot refreshedSnapshot,
) (err error) {
	defer func() {
		if err == nil {
			return
		}
		var refusal *goa.ServiceError
		if errors.As(err, &refusal) {
			span.SetAttributes(attribute.String("highbay.public_summary",
				"The selected Story refresh cannot be saved; call refresh_story and retry with its succeeded op_id."))
			return
		}
		span.SetAttributes(attribute.String("highbay.public_summary", "Could not record the evaluated design snapshot."))
		span.RecordError(err)
		span.SetStatus(codes.Error, "record evaluated design snapshot")
	}()
	current, exists, err := c.cards.loadMadeFrom()
	if err != nil {
		return err
	}
	if !exists {
		return genhighbay.MakeUnprocessable(errors.New("Story refresh provenance is missing; call refresh_story again"))
	}
	if snapshot.madeFrom.Start.Write < current.Start.Write && current.Start.Dropped != nil {
		return genhighbay.MakeDraftedBeforeDrop(fmt.Errorf(
			"the user dropped change %q after that Story refresh; call refresh_story to remake and evaluate the draft",
			current.Start.Dropped.ChangeID,
		))
	}
	if snapshot.madeFrom.Start.Write != current.Start.Write {
		return genhighbay.MakeUnprocessable(errors.New("Story refresh provenance no longer matches the draft start; call refresh_story again"))
	}
	design, _ := splitAuthoredAndManifests(snapshot.files, snapshot.entryDir)
	paths := map[string]bool{}
	for file := range snapshot.madeFrom.Entries {
		paths[file] = true
	}
	for file := range design {
		paths[file] = true
	}
	current.Write++
	if snapshot.madeFrom.Entries == nil {
		snapshot.madeFrom.Entries = map[string][]madeFromVersion{}
	}
	draft := &current
	if snapshot.assignment != nil {
		// The revision owns these versions. The ordinary folder has not
		// taken them, so its history only advances the write sequence.
		draft = &madeFromRecord{Write: current.Write, Entries: snapshot.madeFrom.Entries}
	}
	if draft.Entries == nil {
		draft.Entries = map[string][]madeFromVersion{}
	}
	for _, file := range slices.Sorted(maps.Keys(paths)) {
		version, err := c.enterDraftVersion(draft, file, design)
		if err != nil {
			return err
		}
		if snapshot.assignment != nil {
			continue
		}
		// A later unrelated version may be in current, but never enters this
		// frozen card's history. Re-entry moves only this design's own version.
		versions := slices.DeleteFunc(snapshot.madeFrom.Entries[file], func(v madeFromVersion) bool {
			return v.Version == version
		})
		snapshot.madeFrom.Entries[file] = append(versions, madeFromVersion{Version: version, Entered: current.Write})
	}
	return c.cards.saveMadeFrom(current)
}
