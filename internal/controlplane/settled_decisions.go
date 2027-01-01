// This file records the earlier choices behind each version when the person
// agrees to or declines its proposal. Later reads of that version use this
// record, so repeating its content cannot change what the person decided.

package controlplane

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// savedSettledDecision states what stood behind one Decision from one draft
// until the next record for that Decision. An agreement shares the number of
// the draft the person agreed to. The record copies the choice because a later
// proposal that repeats a version replaces that version's saved answers.
type savedSettledDecision struct {
	// DraftSeq numbers the first draft this state applies to.
	DraftSeq uint64 `json:"draft_seq"`
	// DecisionKey names the Decision.
	DecisionKey string `json:"decision_key"`
	// Choice is this change's own earlier choice. It is absent when none stood.
	Choice *savedSettledChoice `json:"choice,omitempty"`
	// Updates names, in acceptance order, the applied Design updates that
	// answered or removed the Decision up to this draft.
	Updates []string `json:"updates,omitempty"`
}

// savedDraftAgreement names the agreement that settled drafts were made on, by
// the draft number it had then. Agreeing to the same content again gives that
// agreement a newer number, so its ID alone cannot tell which drafts followed it.
type savedDraftAgreement struct {
	// DraftSeq is the agreement's number when the drafts after it were settled.
	DraftSeq uint64 `json:"draft_seq"`
	// RequestRevision is the agreement's ID.
	RequestRevision string `json:"request_revision"`
}

// savedSettledChoice holds one earlierDecision as it stood at that draft.
type savedSettledChoice struct {
	// Question is shown when the version leaves the Decision out.
	Question string `json:"question"`
	// Commitment names the version that recorded the choice and its exact promise.
	Commitment *genhighbay.RecordedCommitment `json:"commitment"`
	// Answer is the confirmed answer behind the choice.
	Answer *genhighbay.DecisionAnswerState `json:"answer"`
	// Agreed reports whether the person had agreed to the choice.
	Agreed bool `json:"agreed,omitempty"`
}

// savedDecisionChange records an Agreement's own authorization for a Decision
// or the exact choice it ended from an earlier request.
type savedDecisionChange struct {
	// DecisionKey names the Decision.
	DecisionKey string `json:"decision_key"`
	// Ended is the earlier request's choice that no longer stands.
	Ended *savedEndedChoice `json:"ended,omitempty"`
	// OwnCommitment is this change's own earlier promise that still stands
	// although the agreed design does not use it.
	OwnCommitment string `json:"own_commitment,omitempty"`
	// AuthorizedDraft is the number of the proposal the person agreed to when
	// this promise first became authorized. Carrying the promise keeps the number.
	AuthorizedDraft uint64 `json:"authorized_draft,omitempty"`
	// AuthorizationRevision names the Agreement that originally authorized the
	// promise. An empty value means this Agreement supplied that authorization.
	AuthorizationRevision string `json:"authorization_revision,omitempty"`
}

// savedEndedChoice identifies a choice by its exact source and promise.
type savedEndedChoice struct {
	// Source is the change and version that recorded the choice.
	Source changeRevision `json:"source"`
	// Commitment is the exact promise.
	Commitment string `json:"commitment"`
}

// openVersions lists the versions of the proposal the person has not settled.
func (record storedChangeCard) openVersions() []string {
	switch {
	case record.card.Status != StatusConfirmed:
		return record.revisionOrder
	case record.proposed == nil:
		return nil
	default:
		return record.revisionOrder[len(record.agreedVersions()):]
	}
}

// lastEvaluatedAgreement names the newest agreement with a numbered design.
// It is empty before the first one.
func (record storedChangeCard) lastEvaluatedAgreement() string {
	for _, version := range slices.Backward(record.agreedVersions()) {
		if _, agreed := record.agreementSummary(version); agreed && record.revisionDraftSeq(version) != 0 {
			return version
		}
	}
	return ""
}

// agreementBeforeDraft returns the agreement a settled draft was made on, or
// nil when the draft came before the first one.
func (record storedChangeCard) agreementBeforeDraft(sequence uint64) *savedDraftAgreement {
	for i := range slices.Backward(record.draftAgreements) {
		if record.draftAgreements[i].DraftSeq < sequence {
			return &record.draftAgreements[i]
		}
	}
	return nil
}

// readOpenDecisions adds the latest agreement's choices to the basis, then
// those of each open version in order. It calls visit with the choices behind
// each version and stops when visit returns false.
func (record storedChangeCard) readOpenDecisions(basis decisionBasis, visit func(version string) bool) error {
	if agreement := record.lastEvaluatedAgreement(); agreement != "" {
		saved, _, err := record.revisionMetadataAt(agreement)
		if err != nil {
			return err
		}
		if err := record.readSettledDecisions(saved, basis); err != nil {
			return err
		}
		if err := record.readDecisionChoices(agreement, basis); err != nil {
			return err
		}
	}
	removals := record.openRemovals()
	agreed := maps.Clone(basis.choices)
	for _, version := range record.openVersions() {
		// A version that applied a removal leaves the Decision out, so reading
		// its answers afterwards cannot restore the removed choice.
		before := maps.Clone(basis.choices)
		clearAcceptedRemovals(removals[version], basis.choices)
		for key, choice := range before {
			if _, stands := basis.choices[key]; stands {
				continue
			}
			// The person may have changed the agreed choice on a draft before
			// removing it. Agreeing ends the one that was in force.
			if inForce, found := agreed[key]; found {
				choice = inForce
			}
			basis.dropped[key] = choice
		}
		if !visit(version) {
			return nil
		}
		if err := record.readDecisionChoices(version, basis); err != nil {
			return err
		}
	}
	return nil
}

// settleDecisions records what stood behind every open version, in the save
// that agrees to or declines the proposal. It makes one pass and adds a record
// only where the state of a Decision changes.
func (record *storedChangeCard) settleDecisions() error {
	record.dropUnreachableSettledDecisions()
	record.recordDraftAgreement()
	saved := record.settledDecisionsAt(math.MaxUint64)
	updates := record.openDecisionUpdates()
	basis := decisionBasis{choices: make(map[string]earlierDecision), dropped: make(map[string]earlierDecision)}
	applied := make(map[string][]string)
	for key, state := range record.settledDecisionsAt(record.revisionDraftSeq(record.lastEvaluatedAgreement())) {
		applied[key] = state.Updates
	}
	return record.readOpenDecisions(basis, func(version string) bool {
		for key, ids := range updates[version] {
			applied[key] = slices.Concat(applied[key], ids)
		}
		record.recordDecisionChanges(record.revisionDraftSeq(version), basis, applied, saved)
		return true
	})
}

// recordDraftAgreement names the agreement the open proposal was made on, once
// for all the proposals made on it.
func (record *storedChangeCard) recordDraftAgreement() {
	agreement := record.lastEvaluatedAgreement()
	if agreement == "" || !slices.ContainsFunc(record.openVersions(), func(version string) bool {
		return record.revisionDraftSeq(version) != 0
	}) {
		return
	}
	entry := savedDraftAgreement{DraftSeq: record.revisionDraftSeq(agreement), RequestRevision: agreement}
	if !slices.Contains(record.draftAgreements, entry) {
		record.draftAgreements = append(record.draftAgreements, entry)
	}
}

// recordDecisionChanges saves each Decision whose state at the numbered draft
// differs from the saved one, including a choice that ended.
func (record *storedChangeCard) recordDecisionChanges(
	sequence uint64, basis decisionBasis, applied map[string][]string, saved map[string]savedSettledDecision,
) {
	if sequence == 0 {
		return
	}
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
		state := savedSettledDecision{DraftSeq: sequence, DecisionKey: key, Updates: slices.Clone(applied[key])}
		if earlier := basis.choices[key]; earlier.choice != nil {
			state.Choice = &savedSettledChoice{
				Question: earlier.question, Commitment: earlier.choice, Answer: earlier.answer, Agreed: earlier.agreed,
			}
		}
		before := saved[key]
		if reflect.DeepEqual(before.Choice, state.Choice) && slices.Equal(before.Updates, state.Updates) {
			continue
		}
		saved[key] = state
		record.settledDecisions = append(record.settledDecisions, state)
	}
}

// compareSettledDecisions orders records by draft, then by Decision.
func compareSettledDecisions(a, b savedSettledDecision) int {
	return cmp.Or(cmp.Compare(a.DraftSeq, b.DraftSeq), cmp.Compare(a.DecisionKey, b.DecisionKey))
}

// agreementDecisionChanges binds each owned choice to the publication where
// the person authorized it. Only the Agreement in force can carry an existing
// authorization forward. Entries follow Decision key order.
func (record storedChangeCard) agreementDecisionChanges(
	draftSeq uint64, decisions revisionDecisionAssessment, answers []*genhighbay.DecisionAnswerState,
) []savedDecisionChange {
	keys := make(map[string]bool)
	final := make(map[string]string)
	for key := range decisions.inherited {
		keys[key] = true
	}
	for key := range decisions.choices {
		keys[key] = true
	}
	for _, answered := range finalizedStudioChoices(answers) {
		keys[answered.DecisionKey] = true
		final[answered.DecisionKey] = answered.Commitment
	}
	var changes []savedDecisionChange
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		before, now := decisions.inherited[key].choice, decisions.choices[key].choice
		change := savedDecisionChange{DecisionKey: key}
		commitment := final[key]
		switch {
		case commitment != "":
			// The finalized answer already records the promise.
		case now == nil && before != nil:
			change.Ended = &savedEndedChoice{
				Source: changeRevision{
					ChangeID: before.Source.ChangeID, RequestRevision: before.Source.RequestRevision,
				},
				Commitment: before.Commitment,
			}
			changes = append(changes, change)
			continue
		case now != nil && now.Source.ChangeID == record.card.ChangeID:
			commitment = now.Commitment
			change.OwnCommitment = commitment
		default:
			continue
		}
		change.AuthorizedDraft = draftSeq
		prior := decisionChangeFor(record.decisionChanges, key)
		if prior.AuthorizedDraft != 0 && prior.ownedPromise(record.decisionAnswers) == commitment {
			change.AuthorizedDraft = prior.AuthorizedDraft
			change.AuthorizationRevision = cmp.Or(prior.AuthorizationRevision, record.card.RequestRevision)
		}
		changes = append(changes, change)
	}
	return changes
}

// decisionChangeFor finds the saved authorization or removal for one Decision.
func decisionChangeFor(changes []savedDecisionChange, key string) savedDecisionChange {
	i, found := slices.BinarySearchFunc(changes, key, func(change savedDecisionChange, key string) int {
		return cmp.Compare(change.DecisionKey, key)
	})
	if !found {
		return savedDecisionChange{}
	}
	return changes[i]
}

// dropUnreachableSettledDecisions removes the records and draft agreements no
// settled version reads any more. A version stops reading its records when a
// later proposal repeats it, because its ID then names the newer draft.
func (record *storedChangeCard) dropUnreachableSettledDecisions() {
	open := record.openVersions()
	var settled []uint64
	if record.agreedRevision() != "" && record.draftSeq != 0 {
		settled = append(settled, record.draftSeq)
	}
	used := make(map[savedDraftAgreement]bool)
	for version, past := range record.designHistory {
		if past.Revision.DraftSeq == 0 || slices.Contains(open, version) {
			continue
		}
		settled = append(settled, past.Revision.DraftSeq)
		if past.Revision.Card.Status == StatusConfirmed {
			continue
		}
		if agreement := record.agreementBeforeDraft(past.Revision.DraftSeq); agreement != nil {
			used[*agreement] = true
		}
	}
	var agreements []savedDraftAgreement
	for _, agreement := range record.draftAgreements {
		if used[agreement] {
			agreements = append(agreements, agreement)
			// A draft also reads the removals counted up to its agreement.
			settled = append(settled, agreement.DraftSeq)
		}
	}
	record.draftAgreements = agreements
	slices.Sort(settled)
	// Walking back from the newest record gives each one the draft that ends it.
	ends := make(map[string]uint64)
	var reachable []savedSettledDecision
	for _, state := range slices.Backward(record.settledDecisions) {
		end, replaced := ends[state.DecisionKey]
		first, _ := slices.BinarySearch(settled, state.DraftSeq)
		if first < len(settled) && (!replaced || settled[first] < end) {
			reachable = append(reachable, state)
		}
		ends[state.DecisionKey] = state.DraftSeq
	}
	slices.Reverse(reachable)
	record.settledDecisions = reachable
}

// openDecisionUpdates names the updates applied to the open proposal, by the
// version they produced and then by each Decision they answered or removed.
func (record storedChangeCard) openDecisionUpdates() map[string]map[string][]string {
	updates := make(map[string]map[string][]string)
	for _, update := range record.designUpdates {
		applied, ok := update.Item.Status.AsApplied()
		if !ok || applied.ProposalOutcome != proposalWaiting {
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

// openRemovals groups the removals applied to the open proposal by the version
// they produced, so each ends only a choice recorded up to then.
func (record storedChangeCard) openRemovals() map[string][]*genhighbay.DesignUpdateEditBranchResolveRemoval {
	removals := make(map[string][]*genhighbay.DesignUpdateEditBranchResolveRemoval)
	for _, update := range record.designUpdates {
		applied, ok := update.Item.Status.AsApplied()
		if !ok || applied.ProposalOutcome != proposalWaiting {
			continue
		}
		if response, removal := update.Item.Input.AsResolveRemoval(); removal && response.Action == "remove" {
			removals[applied.RequestRevision] = append(removals[applied.RequestRevision], response)
		}
	}
	return removals
}

// settledDecisionsAt returns each Decision's state at the numbered draft.
func (record storedChangeCard) settledDecisionsAt(sequence uint64) map[string]savedSettledDecision {
	states := make(map[string]savedSettledDecision)
	for _, state := range record.settledDecisions {
		if state.DraftSeq <= sequence {
			states[state.DecisionKey] = state
		}
	}
	return states
}

// decisionUpdates names the updates that count on one version.
func (record storedChangeCard) decisionUpdates(version string) map[string]bool {
	counted := make(map[string]bool)
	open := record.openVersions()
	position := slices.Index(open, version)
	settled := version
	if position >= 0 {
		settled = record.lastEvaluatedAgreement()
		updates := record.openDecisionUpdates()
		for _, previous := range open[:position+1] {
			for _, ids := range updates[previous] {
				for _, id := range ids {
					counted[id] = true
				}
			}
		}
	}
	for _, state := range record.settledDecisionsAt(record.revisionDraftSeq(settled)) {
		for _, id := range state.Updates {
			counted[id] = true
		}
	}
	return counted
}

// readSettledDecisions adds the choices that stood behind one settled version.
// The basis already holds the choices of earlier requests. An agreement states
// which of those ended. A draft starts from the agreement before it and reads
// the removals accepted since.
func (record storedChangeCard) readSettledDecisions(revision storedRevision, basis decisionBasis) error {
	states := record.settledDecisionsAt(record.revisionDraftSeq(revision.card.RequestRevision))
	if revision.card.Status == StatusConfirmed {
		endAgreedChoices(revision, basis)
		for _, change := range revision.decisionChanges {
			if change.OwnCommitment == "" {
				continue
			}
			own := states[change.DecisionKey].Choice
			if own == nil || own.Commitment.Commitment != change.OwnCommitment {
				return fmt.Errorf("the saved choice for decision %q does not match its agreement", change.DecisionKey)
			}
			commitment := *own.Commitment
			commitment.Source = change.authorizationSource(revision.card)
			basis.choices[change.DecisionKey] = earlierDecision{
				question: own.Question, choice: &commitment, answer: own.Answer, agreed: true,
			}
		}
		return nil
	}
	if err := record.endDraftChoices(revision, states, basis); err != nil {
		return err
	}
	for key, state := range states {
		if saved := state.Choice; saved != nil {
			basis.choices[key] = earlierDecision{
				question: saved.Question, choice: saved.Commitment, answer: saved.Answer, agreed: saved.Agreed,
			}
		}
	}
	return nil
}

// endAgreedChoices ends the earlier requests' choices that an agreement dropped.
func endAgreedChoices(agreement storedRevision, basis decisionBasis) {
	for _, change := range agreement.decisionChanges {
		if change.Ended != nil {
			endExactChoice(basis.choices, change.DecisionKey, change.Ended.Source, change.Ended.Commitment)
		}
	}
}

// endDraftChoices ends the choices dropped by the agreement before a settled
// draft, then applies the removals accepted between the two. A removal that
// names this change's own choice also ends the choice it had replaced, which
// came from a request the draft builds on.
func (record storedChangeCard) endDraftChoices(
	draft storedRevision, states map[string]savedSettledDecision, basis decisionBasis,
) error {
	var agreed map[string]savedSettledDecision
	sequence := record.revisionDraftSeq(draft.card.RequestRevision)
	if previous := record.agreementBeforeDraft(sequence); previous != nil {
		agreement, _, err := record.revisionMetadataAt(previous.RequestRevision)
		if err != nil {
			return err
		}
		endAgreedChoices(agreement, basis)
		agreed = record.settledDecisionsAt(previous.DraftSeq)
	}
	for _, update := range record.designUpdates {
		response, removal := update.Item.Input.AsResolveRemoval()
		if !removal || response.Action != "remove" ||
			!slices.Contains(states[response.DecisionKey].Updates, update.Item.UpdateID) ||
			slices.Contains(agreed[response.DecisionKey].Updates, update.Item.UpdateID) {
			continue
		}
		if response.Previous.Source.ChangeID != record.card.ChangeID {
			clearAcceptedRemovals([]*genhighbay.DesignUpdateEditBranchResolveRemoval{response}, basis.choices)
			continue
		}
		replaced := basis.choices[response.DecisionKey].choice
		if replaced != nil && slices.ContainsFunc(draft.card.BasedOn, func(earlier *genhighbay.ChangeRevision) bool {
			return earlier.ChangeID == replaced.Source.ChangeID
		}) {
			delete(basis.choices, response.DecisionKey)
		}
	}
	return nil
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

// validateSettledDecisions checks the saved records against the Decision, the
// applied updates and the agreements they name before a version uses them.
func validateSettledDecisions(file cardFile) error {
	var last uint64
	for _, agreement := range file.DraftAgreements {
		if agreement.DraftSeq <= last {
			return errors.New("a saved draft agreement is out of draft order")
		}
		last = agreement.DraftSeq
		named := file.Card
		if named.RequestRevision != agreement.RequestRevision {
			past := file.DesignHistory[agreement.RequestRevision].Revision
			if past == nil || past.Card == nil {
				return errors.New("a saved draft names an unknown agreement")
			}
			named = past.Card
		}
		if named.Status != StatusConfirmed {
			return errors.New("a saved draft names a version the person did not agree to")
		}
	}
	updates := make(map[string]savedDesignUpdate, len(file.DesignUpdates))
	for _, update := range file.DesignUpdates {
		updates[update.Item.UpdateID] = update
	}
	var previous savedSettledDecision
	for _, state := range file.SettledDecisions {
		if state.DecisionKey == "" || state.DraftSeq == 0 || compareSettledDecisions(previous, state) >= 0 {
			return errors.New("a saved settled Decision has no key or is out of draft order")
		}
		previous = state
		if saved := state.Choice; saved != nil {
			if saved.Question == "" || saved.Commitment == nil || saved.Commitment.Source == nil || saved.Answer == nil ||
				saved.Commitment.Source.ChangeID != file.Card.ChangeID || saved.Answer.DecisionKey != state.DecisionKey ||
				saved.Answer.Commitment == nil || *saved.Answer.Commitment != saved.Commitment.Commitment {
				return errors.New("a saved settled Decision does not match its recorded choice")
			}
		}
		for _, id := range state.Updates {
			update, found := updates[id]
			if !found {
				return errors.New("a saved settled Decision names an unknown Design update")
			}
			if _, applied := update.Item.Status.AsApplied(); !applied || !slices.Contains(decisionsOfUpdate(update), state.DecisionKey) {
				return errors.New("a saved settled Decision names a Design update that did not decide it")
			}
		}
	}
	return nil
}

// validateAgreementAuthorizations verifies that each owned promise has exactly
// one authorization. A carried source must name the Agreement that authorized
// that promise directly, so loading an authorization never follows a chain.
func (record storedChangeCard) validateAgreementAuthorizations(revision storedRevision) error {
	if revision.card.Status != StatusConfirmed {
		return nil
	}
	answers := finalizedStudioChoices(revision.decisionAnswers)
	var previous string
	for _, change := range revision.decisionChanges {
		key := change.DecisionKey
		if key <= previous {
			return errors.New("saved Agreement choices are out of order")
		}
		previous = key
		promise := change.ownedPromise(revision.decisionAnswers)
		if change.Ended != nil {
			if promise != "" || change.AuthorizedDraft != 0 || change.AuthorizationRevision != "" {
				return fmt.Errorf("saved Agreement removal for decision %q also authorizes a promise", key)
			}
			continue
		}
		if promise == "" || change.AuthorizedDraft == 0 || change.AuthorizedDraft > revision.draftSeq {
			return fmt.Errorf("saved Agreement is missing valid authorization for decision %q", key)
		}
		if change.AuthorizationRevision != "" &&
			(change.AuthorizationRevision == revision.card.RequestRevision || !record.namesAuthorization(change, promise)) {
			return fmt.Errorf("saved Agreement names an invalid source for decision %q", key)
		}
	}
	for _, answer := range answers {
		if decisionChangeFor(revision.decisionChanges, answer.DecisionKey).AuthorizedDraft == 0 {
			return fmt.Errorf("saved Agreement is missing valid authorization for decision %q", answer.DecisionKey)
		}
	}
	return nil
}

// namesAuthorization checks an exact local source without reading any
// intermediate Agreements or looking up an earlier request.
func (record storedChangeCard) namesAuthorization(change savedDecisionChange, promise string) bool {
	var changes []savedDecisionChange
	var answers []*genhighbay.DecisionAnswerState
	if change.AuthorizationRevision == record.agreedRevision() {
		changes, answers = record.decisionChanges, record.decisionAnswers
	} else {
		source := record.designHistory[change.AuthorizationRevision].Revision
		if source == nil || source.Card == nil || source.Card.Status != StatusConfirmed ||
			source.Card.ChangeID != record.card.ChangeID || source.Card.RequestRevision != change.AuthorizationRevision {
			return false
		}
		changes, answers = source.DecisionChanges, source.DecisionAnswers
	}
	original := decisionChangeFor(changes, change.DecisionKey)
	return original.Ended == nil && original.AuthorizationRevision == "" &&
		original.AuthorizedDraft == change.AuthorizedDraft && original.ownedPromise(answers) == promise
}

// ownedPromise returns the promise the Agreement records for its own Decision,
// whether the design includes the finalized answer or keeps an earlier choice.
func (change savedDecisionChange) ownedPromise(answers []*genhighbay.DecisionAnswerState) string {
	if change.OwnCommitment != "" {
		return change.OwnCommitment
	}
	answer := findRecordedDecisionAnswer(answers, change.DecisionKey)
	if finalizedAnswer(answer) {
		return *answer.Commitment
	}
	return ""
}

// authorizationSource returns the exact Agreement that authorized an owned
// choice, including when this version carries the choice forward.
func (change savedDecisionChange) authorizationSource(card *genhighbay.ChangeCard) *genhighbay.ChangeRevision {
	return &genhighbay.ChangeRevision{
		ChangeID: card.ChangeID, RequestRevision: cmp.Or(change.AuthorizationRevision, card.RequestRevision),
	}
}
