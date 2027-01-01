// This file records the earlier choices behind each version of a declined
// proposal, so reopening one shows its Decisions as they stood. Agreements and
// waiting proposals never read these records.

package controlplane

import (
	"errors"
	"maps"
	"math"
	"reflect"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// savedDeclinedDecision states what stood behind one Decision from one declined
// draft until the next record for that Decision. It copies the choice because a
// later proposal that repeats a version replaces that version's saved answers.
type savedDeclinedDecision struct {
	// DraftSeq numbers the first declined draft this state applies to.
	DraftSeq uint64 `json:"draft_seq"`
	// DecisionKey names the Decision.
	DecisionKey string `json:"decision_key"`
	// Choice is this change's own earlier choice. It is absent when none stood.
	Choice *savedDeclinedChoice `json:"choice,omitempty"`
	// Updates names, in acceptance order, the applied Design updates that
	// answered or removed the Decision up to this draft.
	Updates []string `json:"updates,omitempty"`
}

// savedDeclinedChoice holds one earlierDecision as the decline found it.
type savedDeclinedChoice struct {
	// Question is shown when the reopened version leaves the Decision out.
	Question string `json:"question"`
	// Commitment names the version that recorded the choice and its exact promise.
	Commitment *genhighbay.RecordedCommitment `json:"commitment"`
	// Answer is the confirmed answer behind the choice.
	Answer *genhighbay.DecisionAnswerState `json:"answer"`
	// Agreed reports whether the person had agreed to the choice.
	Agreed bool `json:"agreed,omitempty"`
}

// recordDeclinedDecisions records what stood behind every version of the
// waiting proposal, before the decline takes those versions out of the order.
// It makes one pass over the order and adds a record only where the state of a
// Decision changes.
func (record *storedChangeCard) recordDeclinedDecisions() error {
	record.dropUnreachableDeclinedDecisions()
	removals := record.acceptedRemovals()
	updates := record.appliedDecisionUpdates()
	kept := record.agreedVersions()
	saved := record.declinedDecisionsAt(math.MaxUint64)
	basis := decisionBasis{choices: make(map[string]earlierDecision)}
	applied := make(map[string][]string)
	for position, version := range record.revisionOrder {
		// A version that applied a removal leaves the Decision out, so reading
		// its answers afterwards cannot restore the removed choice.
		clearAcceptedRemovals(removals[version], basis.choices)
		for key, ids := range updates[version] {
			applied[key] = append(applied[key], ids...)
		}
		// A repeat of a kept version stays at its accepted place in the order.
		if sequence := record.revisionDraftSeq(version); sequence != 0 && !slices.Contains(kept, version) {
			record.recordDecisionChanges(sequence, basis, applied, saved)
		}
		if _, agreed := record.agreementSummary(version); agreed || position >= len(kept) {
			if err := record.readDecisionChoices(version, basis); err != nil {
				return err
			}
		}
	}
	return nil
}

// recordDecisionChanges adds a record for each Decision whose state at the
// numbered draft differs from the saved one, including a choice that ended.
func (record *storedChangeCard) recordDecisionChanges(
	sequence uint64, basis decisionBasis, applied map[string][]string, saved map[string]savedDeclinedDecision,
) {
	keys := make(map[string]bool)
	for key := range basis.choices {
		keys[key] = true
	}
	for key := range applied {
		keys[key] = true
	}
	for key := range saved {
		keys[key] = true
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		state := savedDeclinedDecision{DraftSeq: sequence, DecisionKey: key, Updates: slices.Clone(applied[key])}
		if earlier := basis.choices[key]; earlier.choice != nil {
			state.Choice = &savedDeclinedChoice{
				Question: earlier.question, Commitment: earlier.choice, Answer: earlier.answer, Agreed: earlier.agreed,
			}
		}
		before := saved[key]
		if reflect.DeepEqual(before.Choice, state.Choice) && slices.Equal(before.Updates, state.Updates) {
			continue
		}
		saved[key] = state
		record.declinedDecisions = append(record.declinedDecisions, state)
	}
}

// dropUnreachableDeclinedDecisions removes the records no declined version
// reads any more. A version stops reading its records when a later proposal
// repeats it, because its ID then names the newer draft.
func (record *storedChangeCard) dropUnreachableDeclinedDecisions() {
	var declined []uint64
	for version, past := range record.designHistory {
		if past.Revision.DraftSeq != 0 && !slices.Contains(record.revisionOrder, version) {
			declined = append(declined, past.Revision.DraftSeq)
		}
	}
	slices.Sort(declined)
	// Walking back from the newest record gives each one the draft that ends it.
	ends := make(map[string]uint64)
	var reachable []savedDeclinedDecision
	for _, state := range slices.Backward(record.declinedDecisions) {
		end, replaced := ends[state.DecisionKey]
		first, _ := slices.BinarySearch(declined, state.DraftSeq)
		if first < len(declined) && (!replaced || declined[first] < end) {
			reachable = append(reachable, state)
		}
		ends[state.DecisionKey] = state.DraftSeq
	}
	slices.Reverse(reachable)
	record.declinedDecisions = reachable
}

// appliedDecisionUpdates names the updates that count, by the version they
// produced and then by each Decision they answered or removed.
func (record storedChangeCard) appliedDecisionUpdates() map[string]map[string][]string {
	updates := make(map[string]map[string][]string)
	for _, update := range record.designUpdates {
		applied, ok := update.standingResult()
		if !ok {
			continue
		}
		decided := updates[applied.RequestRevision]
		if decided == nil {
			decided = make(map[string][]string)
			updates[applied.RequestRevision] = decided
		}
		for _, key := range decisionsOfUpdate(update) {
			decided[key] = append(decided[key], update.Item.UpdateID)
		}
	}
	return updates
}

// declinedDecisionsAt returns each Decision's state at the numbered draft.
func (record storedChangeCard) declinedDecisionsAt(sequence uint64) map[string]savedDeclinedDecision {
	states := make(map[string]savedDeclinedDecision)
	for _, state := range record.declinedDecisions {
		if state.DraftSeq <= sequence {
			states[state.DecisionKey] = state
		}
	}
	return states
}

// declinedUpdates names the updates that counted on one declined version.
func (record storedChangeCard) declinedUpdates(version string) map[string]bool {
	updates := make(map[string]bool)
	for _, state := range record.declinedDecisionsAt(record.revisionDraftSeq(version)) {
		for _, id := range state.Updates {
			updates[id] = true
		}
	}
	return updates
}

// readDeclinedDecisions adds the choices that stood behind one declined version.
// The basis already holds the choices of earlier requests. A removal the person
// accepted on this change ends the exact choice it names among them.
func (record storedChangeCard) readDeclinedDecisions(version string, basis decisionBasis) {
	counted := record.declinedUpdates(version)
	for _, update := range record.designUpdates {
		response, removal := update.Item.Input.AsResolveRemoval()
		if removal && response.Action == "remove" && counted[update.Item.UpdateID] {
			clearAcceptedRemovals([]*genhighbay.DesignUpdateEditBranchResolveRemoval{response}, basis.choices)
		}
	}
	for key, state := range record.declinedDecisionsAt(record.revisionDraftSeq(version)) {
		if saved := state.Choice; saved != nil {
			basis.choices[key] = earlierDecision{
				question: saved.Question, choice: saved.Commitment, answer: saved.Answer, agreed: saved.Agreed,
			}
		}
	}
}

// decisionsOfUpdate names the Decisions one update answers or removes.
func decisionsOfUpdate(update savedDesignUpdate) []string {
	var keys []string
	if response, ok := update.Item.Input.AsResolveRemoval(); ok {
		keys = append(keys, response.DecisionKey)
	}
	for answer := range answersForUpdate(update) {
		if !slices.Contains(keys, answer.DecisionKey) {
			keys = append(keys, answer.DecisionKey)
		}
	}
	return keys
}

// validateDeclinedDecisions checks the saved records against the Decision and
// the applied updates they name before a reopened version uses them.
func validateDeclinedDecisions(file cardFile) error {
	updates := make(map[string]savedDesignUpdate, len(file.DesignUpdates))
	for _, update := range file.DesignUpdates {
		updates[update.Item.UpdateID] = update
	}
	last := make(map[string]uint64)
	var previous uint64
	for _, state := range file.DeclinedDecisions {
		if state.DecisionKey == "" || state.DraftSeq == 0 || state.DraftSeq < previous || state.DraftSeq <= last[state.DecisionKey] {
			return errors.New("a saved declined Decision has no key or is out of draft order")
		}
		previous, last[state.DecisionKey] = state.DraftSeq, state.DraftSeq
		if saved := state.Choice; saved != nil {
			if saved.Question == "" || saved.Commitment == nil || saved.Commitment.Source == nil || saved.Answer == nil ||
				saved.Commitment.Source.ChangeID != file.Card.ChangeID || saved.Answer.DecisionKey != state.DecisionKey ||
				saved.Answer.Commitment == nil || *saved.Answer.Commitment != saved.Commitment.Commitment {
				return errors.New("a saved declined Decision does not match its recorded choice")
			}
		}
		for _, id := range state.Updates {
			update, found := updates[id]
			if !found {
				return errors.New("a saved declined Decision names an unknown Design update")
			}
			if _, applied := update.Item.Status.AsApplied(); !applied || !slices.Contains(decisionsOfUpdate(update), state.DecisionKey) {
				return errors.New("a saved declined Decision names a Design update that did not decide it")
			}
		}
	}
	return nil
}
