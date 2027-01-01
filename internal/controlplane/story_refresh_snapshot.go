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
		Embedded:            maps.Clone(saved.Embedded),
		Start:               saved.Start,
		ProjectCommit:       saved.ProjectCommit,
		ReconcilesAgreement: saved.ReconcilesAgreement,
		Entries:             maps.Clone(saved.Entries),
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

// recordIsolatedDesignSnapshot records the starting and evaluated versions for
// an assigned source. The ordinary draft only supplies the next write number.
// The caller holds the draft and card locks through the save.
func (c *ControlPlane) recordIsolatedDesignSnapshot(
	ctx context.Context, startingDesignCommit string, snapshot refreshedSnapshot,
) error {
	ordinary, exists, err := c.cards.loadMadeFrom()
	if err != nil {
		return err
	}
	if !exists || startingDesignCommit == "" && snapshot.madeFrom.reviewedProjectCommit() == "" {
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
// An ordinary evaluation cannot publish across a saved edit to that draft.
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
			summary := "The selected Story refresh cannot be saved; call refresh_story and retry with its succeeded op_id."
			if snapshot.assignment != nil {
				summary = "The selected Story evaluation cannot be saved for this Design update."
			}
			span.SetAttributes(attribute.String("highbay.public_summary", summary))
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
		if snapshot.assignment != nil {
			return genhighbay.MakeDraftedBeforeDrop(fmt.Errorf(
				"the user dropped the build for change %q after this update's proposal was drafted. Call report_design_update_attention with cannot_apply so the user can cancel or withdraw it. After that, evaluate and save a fresh proposal before asking the user to resubmit the update",
				current.Start.Dropped.ChangeID,
			))
		}
		return genhighbay.MakeDraftedBeforeDrop(fmt.Errorf(
			"the user dropped change %q after that Story refresh; call refresh_story to remake and evaluate the draft",
			current.Start.Dropped.ChangeID,
		))
	}
	if snapshot.madeFrom.Start.Write != current.Start.Write {
		return genhighbay.MakeUnprocessable(errors.New("Story refresh provenance no longer matches the draft start; call refresh_story again"))
	}
	if snapshot.assignment == nil {
		c.storyRefreshMu.Lock()
		invalidated := c.ordinaryStoryRefreshInvalidated(snapshot.listWrite)
		c.storyRefreshMu.Unlock()
		if invalidated {
			return genhighbay.MakeUnprocessable(errors.New(ordinaryDraftRefreshChanged))
		}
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
