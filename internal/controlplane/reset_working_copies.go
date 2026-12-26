// This file reads saved working-copy reviews and earlier restoration attempt
// pointers from build.json for highbay reset without starting a project
// server, acquiring card-store locks, or mutating disk or Git state.
package controlplane

import (
	"cmp"
	"context"
	"slices"

	"github.com/goadesign/highbay/internal/testwriter"
)

type (
	// WorkingCopyResetReview identifies one saved working-copy review or offer
	// in build.json that highbay reset removes, together with any saved
	// earlier restoration-attempt pointer whose private folder stays on disk.
	// Every field is comparable so project reset detects swapped reviews or
	// changed preparation pointers even when counts match.
	WorkingCopyResetReview struct {
		// ID is the saved CopyOffer or CopyUpdate review identity.
		ID string
		// Kind is "setup_offer", "setup_hold", or "branch_update".
		Kind string
		// Folder is the role's relative working-copy path inside the project,
		// such as ".highbay-tests" or ".highbay-build".
		Folder string
		// PreparationID is the saved PreparationToPreserve ID when the hold
		// preserves an earlier stopped attempt, or empty otherwise.
		PreparationID string
		// PreparationStage is the saved private folder name
		// (highbay-preparation-* or legacy highbay-recreate-*), or empty when
		// no preparation or recreation is recorded on the hold.
		PreparationStage string
		// PreparationFolder is the located private folder path on disk when
		// PreparationStage is recorded and still verified on disk, or empty
		// when unlocated or when no private folder remains.
		PreparationFolder string
		// PreparationUnlocated is true when a preparation or recreation is
		// recorded on the hold and its private folder could not be located on
		// disk (or could not be inspected).
		PreparationUnlocated bool
	}

	// WorkingCopyResetSummary reports saved working-copy reviews and leftover
	// restoration-attempt pointers from build.json for reset preview and
	// confirmation checks.
	WorkingCopyResetSummary struct {
		// Reviews holds every open CopyUpdate hold and active CopyOffer sorted
		// by Kind, Folder, and ID. It is nil when none exist.
		Reviews []WorkingCopyResetReview
		// Unreadable is true when build.json exists but could not be read,
		// decoded, or validated. Reset remains allowed with explicit
		// uncertainty so corrupt project state stays recoverable.
		Unreadable bool
	}
)

// InspectResetWorkingCopies reads saved working-copy reviews and any recorded
// earlier restoration-attempt pointers from cardsDir/build.json without
// starting a server, acquiring card-store locks, or mutating disk or Git
// state. For holds that record a saved preparation or recreation stage, it
// calls testwriter to locate that stage read-only (which may inspect Git
// worktree registrations). When build.json cannot be read or validated, it
// returns WorkingCopyResetSummary{Unreadable: true} and a nil error so
// corrupt state remains resettable with an explicit warning.
func InspectResetWorkingCopies(
	ctx context.Context, workspace, cardsDir string,
) (WorkingCopyResetSummary, error) {
	if err := ctx.Err(); err != nil {
		return WorkingCopyResetSummary{}, err
	}
	state, err := readProjectBuildsFile(cardsDir)
	if err != nil {
		return WorkingCopyResetSummary{Unreadable: true}, nil
	}
	var reviews []WorkingCopyResetReview
	if state.Current != nil && state.Current.TargetSetup.CopyOffer.ID != "" {
		offer := state.Current.TargetSetup.CopyOffer
		reviews = append(reviews, WorkingCopyResetReview{
			ID:     offer.ID,
			Kind:   "setup_offer",
			Folder: offer.forBuild(state.Current).role().Folder,
		})
	}
	for _, update := range state.CopyUpdates {
		review, err := inspectResetWorkingCopyHold(ctx, workspace, update)
		if err != nil {
			return WorkingCopyResetSummary{}, err
		}
		reviews = append(reviews, review)
	}
	if len(reviews) == 0 {
		return WorkingCopyResetSummary{}, nil
	}
	slices.SortFunc(reviews, func(a, b WorkingCopyResetReview) int {
		if c := cmp.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Folder, b.Folder); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return WorkingCopyResetSummary{Reviews: reviews}, nil
}

// inspectResetWorkingCopyHold projects one saved hold and resolves any saved
// preparation or pre-unification recreation folder read-only without modifying
// disk or Git state.
func inspectResetWorkingCopyHold(
	ctx context.Context, workspace string, update workingCopyUpdate,
) (WorkingCopyResetReview, error) {
	role := update.role()
	kind := "branch_update"
	if update.Setup != (setupCopyRecovery{}) {
		kind = "setup_hold"
	}
	review := WorkingCopyResetReview{
		ID:            update.ID,
		Kind:          kind,
		Folder:        role.Folder,
		PreparationID: update.PreparationToPreserve,
	}
	switch {
	case update.Preparation.Stage != "":
		review.PreparationStage = update.Preparation.Stage
		obs, err := testwriter.InspectCopyPreparation(ctx, workspace, role, update.Preparation)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return WorkingCopyResetReview{}, ctx.Err()
			}
			review.PreparationUnlocated = true
		case obs.PrivateFolder != "":
			review.PreparationFolder = obs.PrivateFolder
		case obs.State == testwriter.CopyRecreationInstalled && update.PreparationToPreserve == "":
			// Published cleanly at the role path before a crash; no private
			// folder remains in the common Git directory.
		default:
			review.PreparationUnlocated = true
		}
	case update.Recreation.Stage != "":
		review.PreparationStage = update.Recreation.Stage
		folder, found, err := testwriter.RecordedStage(ctx, workspace, role, update.Recreation.Stage)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return WorkingCopyResetReview{}, ctx.Err()
			}
			review.PreparationUnlocated = true
		case found && folder != "":
			review.PreparationFolder = folder
		default:
			review.PreparationUnlocated = true
		}
	case update.PreparationToPreserve != "":
		review.PreparationUnlocated = true
	}
	return review, nil
}
