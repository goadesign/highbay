// This file derives exact notice generations from saved assignment outcomes.
package controlplane

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// ownedBuilderOutcomes selects closures from the saved build records owned
// by the project. The caller holds the card lock.
func (c *ControlPlane) ownedBuilderOutcomes(
	state projectBuilds, open *heldBuild, dropped bool,
) ([]AssignmentGeneration, error) {
	prior := lastClosedBuilderBuild(state)
	if prior != nil {
		owned, err := c.ownsClosedBuilderBuild(prior, c.team.Owner)
		if err != nil {
			return nil, err
		}
		if !owned {
			prior = nil
		}
	}
	return c.builderOutcomeGenerations(open, dropped, prior)
}

// builderWorkNotices selects each saved Builder assignment for delivery.
// An unread closure comes first. A repair replaces the normal slice notice
// until the Builder opens it. A completed copy review can reissue work.
func builderWorkNotices(
	state projectBuilds, repairs, outcomes []AssignmentGeneration,
) ([]AssignmentGeneration, error) {
	saved := *state.Current
	var notices []AssignmentGeneration
	if len(repairs) > 0 {
		for _, repair := range repairs {
			if !hasBuilderOutcome(outcomes, repair.Handle) {
				notices = append(notices, repair)
			}
		}
		return notices, nil
	}
	for _, worker := range saved.WorkerSlots {
		if hasBuilderOutcome(outcomes, worker.Handle) || state.copyUpdate(worker.Slot) != nil {
			continue
		}
		active := activeSliceIndexForSlot(saved, worker.Slot)
		if active < 0 {
			continue
		}
		if review, held := saved.copyReview(worker.Slot); held {
			if review.Resumed {
				notices = append(notices, review.assignmentNotice(saved.ChangeID))
			}
			continue
		}
		notice, err := studioSliceNotice(saved, saved.Slices[active], worker.Handle)
		if err != nil {
			return nil, err
		}
		notices = append(notices, notice)
	}
	return notices, nil
}

// builderOutcomeGenerations announces a dropped or replaced outcome before
// looking for material the current build is ready to provide. The caller has
// established ownership of the open build and any previous closure.
func (c *ControlPlane) builderOutcomeGenerations(
	open *heldBuild, dropped bool, prior *finishedBuild,
) ([]AssignmentGeneration, error) {
	var handles []string
	if open != nil {
		handles = builderHandles(open.file)
	}
	if prior != nil {
		for _, handle := range prior.Builders.Handles {
			if !slices.Contains(handles, handle) {
				handles = append(handles, handle)
			}
		}
	}
	var outcomes []AssignmentGeneration
	for _, handle := range handles {
		var closed builderClosure
		if prior != nil {
			closed = prior.builderClosureFor(handle)
		}
		work := c.builderWorkFromSaved(handle, open, dropped, closed)
		switch work.kind {
		case genhighbay.BuilderWorkKindDropped, genhighbay.BuilderWorkKindReplaced:
			if work.closure.read {
				continue
			}
		default:
			continue
		}
		generation, err := assignmentGeneration(struct {
			Kind                         genhighbay.BuilderWorkKind
			Change, Revision, NextChange string
			Started, NextStarted         time.Time
		}{
			work.kind, work.closure.changeID, work.closure.revision, work.held.file.ChangeID,
			work.closure.startedAt, work.held.file.StartedAt,
		})
		if err != nil {
			return nil, err
		}
		outcomes = append(outcomes, AssignmentGeneration{
			Role: "builder", Handle: handle, Generation: generation, NoticeKind: NoticeBuilderBuildEnded,
		})
	}
	return outcomes, nil
}

// hasBuilderOutcome reports whether the role must read closure news before
// receiving material. An unbound legacy slot has no more specific handle.
func hasBuilderOutcome(outcomes []AssignmentGeneration, handle string) bool {
	return slices.ContainsFunc(outcomes, func(outcome AssignmentGeneration) bool {
		return handle == "" || outcome.Handle == handle
	})
}

// studioSliceNotice names the slice and the base the Builder must adopt.
// Adopting that base or reading the working copy keeps the same generation.
// A repair keeps its notice while its editing branch joins the repair's base.
func studioSliceNotice(saved buildFile, slice sliceAssignment, handle string) (AssignmentGeneration, error) {
	noticeKind := slice.RepairNoticeKind
	baseGen := slice.BaseGeneration
	delivery := AssignmentUnreadWork
	if slice.PendingBaseGen != nil {
		baseGen = *slice.PendingBaseGen
	} else if slice.Read {
		delivery = AssignmentOpenedWork
	}
	var (
		generation string
		err        error
	)
	if noticeKind != "" && saved.LastRepairedRunID != "" {
		generation, err = studioRepairGeneration(saved, saved.LastRepairedRunID, noticeKind, slice.WorkerSlot)
	} else {
		generation, err = assignmentGeneration(struct {
			Change, Revision                  string
			Started                           time.Time
			Slot                              int
			ServiceKey                        string
			BaseGen                           int
			Accepted, RepairRunID, NoticeKind string
		}{
			saved.ChangeID, saved.RequestRevision, saved.StartedAt,
			slice.WorkerSlot, slice.ServiceKey, baseGen, saved.TestWriter.Commit,
			saved.LastRepairedRunID, noticeKind,
		})
	}
	return AssignmentGeneration{
		Role: "builder", Handle: handle, Generation: generation, NoticeKind: noticeKind, Delivery: delivery,
	}, err
}

// assignmentGeneration returns the hex SHA-256 of identity's JSON form.
func assignmentGeneration(identity any) (string, error) {
	raw, err := json.Marshal(identity)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// skepticAssignmentGeneration identifies the same review through summary edits and
// early Agreement, even when a different review has the same draft sequence.
func skepticAssignmentGeneration(changeID, reviewID string) (AssignmentGeneration, error) {
	generation, err := assignmentGeneration(struct {
		Change   string
		ReviewID string
	}{Change: changeID, ReviewID: reviewID})
	return AssignmentGeneration{
		Role: "skeptic", Generation: generation, Delivery: AssignmentUnreadWork,
	}, err
}

// designUpdateGeneration retains the first queue item's identity after the
// Architect takes it. A stale application or a request for the person's input
// cannot be resumed by a reminder. An update that returns to the queue gets a
// new identity, so its notice is not taken for the earlier one.
func designUpdateGeneration(rec storedChangeCard) (AssignmentGeneration, error) {
	update := rec.firstUnfinishedDesignUpdate()
	if update == nil {
		return AssignmentGeneration{}, nil
	}
	var delivery AssignmentDelivery
	switch update.Item.Status.Kind() {
	case genhighbay.DesignUpdateStateKindPending:
		delivery = AssignmentUnreadWork
	case genhighbay.DesignUpdateStateKindApplying:
		if update.AppliedFrom != rec.latest().card.RequestRevision {
			return AssignmentGeneration{}, nil
		}
		delivery = AssignmentOpenedWork
	default:
		return AssignmentGeneration{}, nil
	}
	task := designUpdateTask(rec.card.ChangeID, update)
	generation, err := assignmentGeneration(task)
	return AssignmentGeneration{
		Role: "guide", Generation: generation, Delivery: delivery, ArchitectTask: &task,
	}, err
}

// briefCorrectionGeneration announces the person's saved correction that the
// Architect can address on a brief, until the Architect resolves it. A newer
// correction on the same brief is a new generation. A brief held by its
// migration has no correction work yet.
func briefCorrectionGeneration(brief briefRecord) (AssignmentGeneration, error) {
	pending := brief.actionableCorrection()
	if pending == nil || briefNeedsMigration(brief) {
		return AssignmentGeneration{}, nil
	}
	task := ArchitectTask{Kind: ArchitectBriefCorrection, ChangeID: brief.ChangeID, CorrectionID: pending.ID}
	generation, err := assignmentGeneration(task)
	return AssignmentGeneration{
		Role: "guide", Generation: generation, Delivery: AssignmentUnreadWork, ArchitectTask: &task,
	}, err
}
