// This file decides what happens to unfinished Design updates when the person
// declines a proposal and keeps the agreed design.
package controlplane

import (
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

const (
	// proposalWaiting marks a result the person has neither agreed to nor declined.
	proposalWaiting = "waiting"
	// proposalAgreed marks a result that counts toward the agreed design.
	proposalAgreed = "agreed"
	// proposalDeclined marks a result whose answers and removals no longer count.
	proposalDeclined = "declined"
)

// settleDesignUpdatesOnDecline saves the next state of every unfinished Design
// update after the person declines a proposal. Work made on a proposal ends in
// History. Work that applies to the agreed design returns to the Architect or
// keeps waiting for the person. It returns the earlier state of each of them it
// changed, so the caller can release their assignments after saving. Updates
// applied on the proposal stay readable but stop counting.
func (record *storedChangeCard) settleDesignUpdatesOnDecline(
	declined string, agreed storedRevision,
) ([]*savedDesignUpdate, error) {
	var retired []*savedDesignUpdate
	// An update can build only on one accepted before it, so one pass in
	// acceptance order finds where each update started.
	onProposal := make(map[string]bool)
	for i := 0; i < len(record.designUpdates); i++ {
		update := &record.designUpdates[i]
		if record.startedOnProposal(update, agreed.draftSeq, onProposal) {
			onProposal[update.Item.UpdateID] = true
		}
		switch update.Item.Status.Kind() {
		case genhighbay.DesignUpdateStateKindPending, genhighbay.DesignUpdateStateKindApplying,
			genhighbay.DesignUpdateStateKindNeedsAttention:
		default:
			continue
		}
		previous := *update
		history, changed, err := record.settleDesignUpdate(update, declined, agreed, onProposal[update.Item.UpdateID])
		if err != nil {
			return nil, err
		}
		if changed {
			retired = append(retired, &previous)
		}
		if history != nil {
			// Words split from an update follow its receipt in acceptance order.
			i++
			record.designUpdates = slices.Insert(record.designUpdates, i, *history)
		}
	}
	record.recordProposalOutcome(proposalDeclined)
	return retired, nil
}

// recordProposalOutcome saves the person's decision on every update applied
// since the last one. Agreeing and declining call it in the save that records
// the decision. Earlier outcomes stay, even when a proposal repeats a version.
func (record *storedChangeCard) recordProposalOutcome(outcome string) {
	for i := range record.designUpdates {
		applied, ok := record.designUpdates[i].Item.Status.AsApplied()
		if ok && applied.ProposalOutcome == proposalWaiting {
			applied.ProposalOutcome = outcome
		}
	}
}

// standingResult returns the version an update produced, unless the person
// declined that proposal. The ID alone cannot tell, because a later proposal can
// repeat the declined content.
func (u savedDesignUpdate) standingResult() (*genhighbay.DesignUpdateStateBranchApplied, bool) {
	applied, ok := u.Item.Status.AsApplied()
	if !ok || applied.ProposalOutcome == proposalDeclined {
		return nil, false
	}
	return applied, true
}

// resultFor returns the version an update produced when the update counts on the
// named version. Updates on a declined proposal count only when the person
// reopens that version and the change no longer holds it.
func (record storedChangeCard) resultFor(
	update savedDesignUpdate, revision string,
) (*genhighbay.DesignUpdateStateBranchApplied, bool) {
	if applied, ok := update.standingResult(); ok {
		return applied, true
	}
	applied, ok := update.Item.Status.AsApplied()
	return applied, ok && applied.RequestRevision == revision &&
		revision != record.latest().card.RequestRevision && len(record.versionsThrough(revision)) == 0
}

// settleDesignUpdate changes one unfinished update and reports whether it did.
// The returned history entry keeps words that no longer belong to the update.
func (record *storedChangeCard) settleDesignUpdate(
	update *savedDesignUpdate, declined string, agreed storedRevision, onProposal bool,
) (*savedDesignUpdate, bool, error) {
	kind := update.Item.Input.Kind()
	switch {
	case kind == genhighbay.DesignUpdateEditKindChangeRequest:
		changed, err := record.returnChangeRequest(update, declined, agreed)
		return nil, changed, err
	case kind == genhighbay.DesignUpdateEditKindAnswer:
		if update.AppliedFrom != declined && !update.answersOn(declined) {
			return nil, false, nil
		}
		return update.retireDeclinedAnswer(declined, agreed), true, nil
	case cardOnlyDesignUpdate(kind) || onProposal:
		update.Item.Status = genhighbay.NewDesignUpdateStateCancelled(&genhighbay.DesignUpdateCancelled{})
		update.ApprovedOverlap = nil
		return nil, true, nil
	default:
		history, changed := update.returnToAgreed(agreed.card.RequestRevision)
		return history, changed, nil
	}
}

// returnChangeRequest retires a request's assignment on the declined proposal
// and keeps the request on its original subject.
func (record *storedChangeCard) returnChangeRequest(
	update *savedDesignUpdate, declined string, agreed storedRevision,
) (bool, error) {
	if update.Item.Status.Kind() != genhighbay.DesignUpdateStateKindApplying || update.AppliedFrom != declined {
		return false, nil
	}
	request, _ := update.Item.Input.AsChangeRequest()
	attention, err := record.designChangeRequestAttention(agreed, request.Subject.Target)
	if err != nil {
		return false, err
	}
	update.AppliedFrom = ""
	if attention == nil {
		update.returnToQueue()
	} else {
		update.Item.Status = genhighbay.NewDesignUpdateStateNeedsAttention(&genhighbay.DesignUpdateAttention{
			Attention: *attention,
		})
	}
	return true, nil
}

// startedOnProposal reports whether an update builds on a version saved after
// the agreed design, whose order number is agreed. Such a version is a proposal
// the person never agreed to. An applied update has its proposal's saved outcome.
// An undo, or an edit of an earlier edit, started where
// that earlier update did. The caller records those updates in earlier.
func (record *storedChangeCard) startedOnProposal(
	update *savedDesignUpdate, agreed uint64, earlier map[string]bool,
) bool {
	if applied, ok := update.Item.Status.AsApplied(); ok {
		return applied.ProposalOutcome != proposalAgreed
	}
	if undo, ok := update.Item.Input.AsUndo(); ok {
		return earlier[undo.TargetUpdateID]
	}
	if base, ok := update.Item.Base.From.AsUpdate(); ok {
		return earlier[base.UpdateID]
	}
	base, _ := update.Item.Base.From.AsRevision()
	return record.revisionDraftSeq(base.RequestRevision) > agreed
}

// returnToAgreed releases what a proposal left on an update that still applies
// to the agreed design. A question, problem or overlap review about the agreed
// design keeps waiting for the person. A reply given on a proposal moves to the
// returned history entry.
func (u *savedDesignUpdate) returnToAgreed(agreed string) (history *savedDesignUpdate, changed bool) {
	if reply := u.Item.Reply; reply != nil && reply.SeenRevision != agreed {
		history = finishedAnswers(u.Item.AcceptedAt, designRevisionBase(reply.SeenRevision),
			genhighbay.NewDesignUpdateStateCancelled(&genhighbay.DesignUpdateCancelled{}), nil, reply)
		u.Item.Reply = nil
		changed = true
	}
	if approved := u.ApprovedOverlap; approved != nil && approved.RequestRevision != agreed {
		u.ApprovedOverlap = nil
		changed = true
	}
	if u.Item.Status.Kind() != genhighbay.DesignUpdateStateKindPending && !u.waitsOn(agreed) {
		u.returnToQueue()
		changed = true
	}
	if u.AppliedFrom != "" && u.AppliedFrom != agreed {
		u.AppliedFrom = ""
		changed = true
	}
	return history, changed
}

// waitsOn reports whether the person was asked about the named version. An
// overlap review names its version. Other requests come from the Architect's
// assignment on AppliedFrom.
func (u savedDesignUpdate) waitsOn(revision string) bool {
	waiting, ok := u.Item.Status.AsNeedsAttention()
	if !ok {
		return false
	}
	if review, ok := waiting.Attention.AsConflict(); ok {
		return review.RequestRevision == revision
	}
	if review, ok := waiting.Attention.AsConflictUnavailable(); ok {
		return review.RequestRevision == revision
	}
	return u.AppliedFrom == revision
}
