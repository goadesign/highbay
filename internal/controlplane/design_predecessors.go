// This file records and compares the earlier designs that one revision uses.
package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// draftDesignRevision keeps a saved revision's position and whether the
// evaluated draft's own provenance includes it.
type draftDesignRevision struct {
	Ref     changeRevision
	InDraft bool
}

// earlierDesignComparison names two revisions and whether they are being compared
// to use in a proposal or in a design the person already agreed to.
type earlierDesignComparison struct {
	reviewed, current changeRevision
	dependentStatus   string
}

// matchingEarlierDesigns keeps the successful comparisons within one comparison
// of ordered dependency lists. Several designs can name the same earlier pair.
type matchingEarlierDesigns map[earlierDesignComparison]struct{}

// draftRevisionOrder captures the preceding saved designs alongside a draft
// refresh. The accepted target comes first, then evaluated changes in their
// design order. The caller holds the card lock.
func (c *ControlPlane) draftRevisionOrder(
	ctx context.Context, owner string, provenance madeFromRecord,
) ([]draftDesignRevision, error) {
	// The scan also reports a store the server already closed, so a history
	// that fails after it is unreadable and not merely shut.
	records, unreadable, err := c.cards.scan()
	if err != nil {
		return nil, err
	}
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return nil, refuseDesignWithoutHistory(ctx, err)
	}
	if len(unreadable) != 0 {
		return nil, c.refuseUnreadableDesign(ctx, unreadable)
	}
	var order []draftDesignRevision
	byID := make(map[string]storedChangeCard, len(records))
	for _, record := range records {
		if record.owner == owner {
			byID[record.card.ChangeID] = record
		}
	}
	included := make(map[string]struct{}, len(records))
	finished := make(map[changeRevision]struct{})
	for _, build := range state.Finished {
		if target := build.mergedTarget(); target != nil {
			for _, agreement := range target.Agreements {
				finished[changeRevision(agreement)] = struct{}{}
			}
		}
	}
	if state.Current != nil && !buildDropped(provenance, *state.Current) {
		if target := state.Current.newestAcceptedTarget(); target != nil {
			for _, agreement := range target.Agreements {
				record, found := byID[agreement.ChangeID]
				if !found {
					return nil, errors.New("An accepted agreement no longer has a saved Change Card.")
				}
				accepted, found, err := record.revisionMetadataAt(agreement.RequestRevision)
				if err != nil {
					return nil, err
				}
				if !found {
					return nil, errors.New("An accepted agreement no longer has a saved design revision.")
				}
				_, inDraft, err := c.designInDraftHistory(ctx, accepted, provenance.Start, provenance.Entries)
				if err != nil {
					return nil, err
				}
				included[agreement.ChangeID] = struct{}{}
				order = append(order, draftDesignRevision{Ref: changeRevision(agreement), InDraft: inDraft})
			}
		}
	}
	slices.SortFunc(records, func(a, b storedChangeCard) int {
		return cmp.Or(cmp.Compare(a.agreementOrder(), b.agreementOrder()), cmp.Compare(a.card.ChangeID, b.card.ChangeID))
	})
	for _, record := range records {
		if record.owner != owner {
			continue
		}
		latest := record.latest()
		revision := changeRevision{ChangeID: latest.card.ChangeID, RequestRevision: latest.card.RequestRevision}
		if _, alreadyIncluded := included[revision.ChangeID]; alreadyIncluded {
			continue
		}
		if _, merged := finished[revision]; merged || slices.Contains(state.SetAside, buildAgreement(revision)) {
			continue
		}
		if latest.designCommit != "" && latest.evaluation.hasEvaluation(latest.systemEval) {
			_, inDraft, err := c.designInDraftHistory(ctx, latest, provenance.Start, provenance.Entries)
			if err != nil {
				return nil, err
			}
			order = append(order, draftDesignRevision{Ref: revision, InDraft: inDraft})
		}
	}
	return order, nil
}

// precedingChangeRevisions selects the prefix that the refreshed revision may
// build on. A new change follows every design captured at refresh.
func precedingChangeRevisions(revisions []draftDesignRevision, changeID string) []changeRevision {
	var preceding []changeRevision
	for _, revision := range revisions {
		if revision.Ref.ChangeID == changeID {
			break
		}
		if revision.InDraft {
			preceding = append(preceding, revision.Ref)
		}
	}
	return preceding
}

// validateDesignPredecessors checks the private record's immutable references.
func validateDesignPredecessors(changeID string, predecessors []changeRevision) error {
	seen := map[string]bool{changeID: true}
	for _, predecessor := range predecessors {
		if predecessor.ChangeID == "" || !cardFileDigestPattern.MatchString(predecessor.RequestRevision) || seen[predecessor.ChangeID] {
			return errors.New("earlier design revisions must each name a different saved change")
		}
		seen[predecessor.ChangeID] = true
	}
	return nil
}

// revisionReferences returns an ordered list of exact saved revision references.
func revisionReferences(revisions []changeRevision) []*genhighbay.ChangeRevision {
	refs := make([]*genhighbay.ChangeRevision, len(revisions))
	for i, revision := range revisions {
		refs[i] = &genhighbay.ChangeRevision{ChangeID: revision.ChangeID, RequestRevision: revision.RequestRevision}
	}
	return refs
}

// changeRevisions copies the saved references for hashing and comparison.
func changeRevisions(refs []*genhighbay.ChangeRevision) []changeRevision {
	revisions := make([]changeRevision, len(refs))
	for i, ref := range refs {
		revisions[i] = changeRevision{ChangeID: ref.ChangeID, RequestRevision: ref.RequestRevision}
	}
	return revisions
}

// designPredecessors reads each earlier request a design was made on once, in
// design order. It returns the prefix the owner can include without agreeing
// again to a predecessor they already confirmed unchanged, and every earlier
// request with the state its Change Card shows now. Both come from the same
// read and the same commitment check, so the Agreement panel never disagrees
// with what Agree includes. A card that is missing or held by another owner is
// unavailable and reveals nothing more; a card that cannot be read fails the
// snapshot. Callers hold the card lock so an adoption cannot race this read.
func (c *ControlPlane) designPredecessors(
	owner string, card *genhighbay.ChangeCard,
) ([]*genhighbay.BuildAgreement, []*genhighbay.EarlierRequest, error) {
	agreements := []*genhighbay.BuildAgreement{}
	earlier := make([]*genhighbay.EarlierRequest, 0, len(card.BasedOn))
	for _, reference := range changeRevisions(card.BasedOn) {
		state, err := c.earlierRequestState(owner, reference, card.Status)
		if err != nil {
			return nil, nil, err
		}
		if agreed, ok := state.AsAgreed(); ok && len(agreements) == len(earlier) {
			agreements = append(agreements, &genhighbay.BuildAgreement{
				ChangeID: reference.ChangeID, RequestRevision: agreed.AgreedRevision,
			})
		}
		earlier = append(earlier, &genhighbay.EarlierRequest{
			ChangeID: reference.ChangeID, RequestRevision: reference.RequestRevision, State: state,
		})
	}
	return agreements, earlier, nil
}

// earlierRequestState says what the Change Card of one earlier request shows
// now about the revision a design recorded. An agreement that keeps the
// recorded commitments wins over a newer proposal waiting beside it, because
// Agree includes that agreement, and the state names that agreement's exact
// revision.
func (c *ControlPlane) earlierRequestState(
	owner string, reference changeRevision, dependentStatus string,
) (genhighbay.EarlierRequestState, error) {
	record, found, err := c.cards.loadWorkflow(reference.ChangeID)
	if err != nil {
		return genhighbay.EarlierRequestState{}, err
	}
	if !found || record.owner != owner {
		return genhighbay.NewEarlierRequestStateUnavailable(&genhighbay.UnavailableEarlierRequest{}), nil
	}
	state, err := record.earlierRequestState(reference, dependentStatus)
	if err != nil {
		return genhighbay.EarlierRequestState{}, err
	}
	if waiting, ok := state.AsProposal(); ok {
		proposal := record.latest()
		review, err := c.proposalAgreementReview(record, proposal)
		if err != nil {
			return genhighbay.EarlierRequestState{}, err
		}
		waiting.Summary = proposal.card.Summary
		waiting.Review = review
	}
	return state, nil
}

// earlierRequestState compares the exact referenced proposal with the
// current agreement or the proposal that still awaits the person.
func (record storedChangeCard) earlierRequestState(
	reference changeRevision, dependentStatus string,
) (genhighbay.EarlierRequestState, error) {
	if revision := record.agreedRevision(); revision != "" {
		matching, err := sameDesignCommitments(record, reference.RequestRevision, revision, dependentStatus)
		if err != nil {
			return genhighbay.EarlierRequestState{}, err
		}
		if matching {
			return genhighbay.NewEarlierRequestStateAgreed(&genhighbay.EarlierRequestAgreement{AgreedRevision: revision}), nil
		}
	}
	latest := record.latest().card
	if latest.RequestRevision == reference.RequestRevision && latest.Status == StatusNeedsConfirmation {
		return genhighbay.NewEarlierRequestStateProposal(&genhighbay.EarlierProposal{}), nil
	}
	return genhighbay.NewEarlierRequestStateRevised(&genhighbay.RevisedEarlierRequest{}), nil
}

// designBasisMatches checks that every saved predecessor has the same design
// and commitments as the corresponding agreement. Agreement changes approval
// metadata, so matching can cross proposal confirmation without extra state.
func designBasisMatches(basis []changeRevision, agreements []buildAgreement, cards map[string]storedChangeCard) (bool, error) {
	if len(basis) != len(agreements) {
		return false, nil
	}
	for i, prior := range basis {
		agreement := agreements[i]
		if prior.ChangeID != agreement.ChangeID {
			return false, nil
		}
		record, found := cards[prior.ChangeID]
		if !found {
			return false, nil
		}
		matching, err := sameDesignCommitments(record, prior.RequestRevision, agreement.RequestRevision, StatusConfirmed)
		if err != nil || !matching {
			return false, err
		}
	}
	return true, nil
}

// sameDesignCommitments compares the reviewed revision with the prospective
// agreement, keeping the exact earlier choices a confirmed dependent used.
func sameDesignCommitments(
	record storedChangeCard, reviewed, current, dependentStatus string,
) (bool, error) {
	return matchingEarlierDesigns{}.compare(record, reviewed, current, dependentStatus)
}

// compare verifies the design, authorized choices and earlier designs of one
// pair. An earlier proposal can gain authorization during review. Once a
// dependent is agreed, that proposal cannot add a choice to the saved design.
func (matches matchingEarlierDesigns) compare(
	record storedChangeCard, reviewed, current, dependentStatus string,
) (bool, error) {
	if reviewed == current {
		return true, nil
	}
	changeID := record.card.ChangeID
	pair := earlierDesignComparison{
		reviewed:        changeRevision{ChangeID: changeID, RequestRevision: reviewed},
		current:         changeRevision{ChangeID: changeID, RequestRevision: current},
		dependentStatus: dependentStatus,
	}
	if _, done := matches[pair]; done {
		return true, nil
	}
	planned, found, err := record.revisionMetadataAt(reviewed)
	if err != nil || !found {
		return false, err
	}
	agreement, found, err := record.revisionMetadataAt(current)
	if err != nil || !found {
		return false, err
	}
	if agreement.card.Status != StatusConfirmed || !studioCommitmentsMatch(planned, agreement, dependentStatus) {
		return false, nil
	}
	// Once either revision explicitly binds a selected source, a dependent
	// design must have used that same project commit.
	if planned.madeFrom.reviewedProjectCommit() != "" || agreement.madeFrom.reviewedProjectCommit() != "" {
		if planned.madeFrom == nil || agreement.madeFrom == nil ||
			planned.madeFrom.projectCommit() != agreement.madeFrom.projectCommit() {
			return false, nil
		}
	}
	before, err := designCommitments(planned, record.owner)
	if err != nil {
		return false, err
	}
	after, err := designCommitments(agreement, record.owner)
	if err != nil || before != after {
		return false, err
	}
	matching, err := matches.compareBasis(record, planned.card, agreement.card)
	if err == nil && matching {
		matches[pair] = struct{}{}
	}
	return matching, err
}

// compareBasis checks corresponding earlier revisions in design order. An
// Agreement can replace a reviewed draft reference only if its design and
// commitments match at that position.
func (matches matchingEarlierDesigns) compareBasis(
	record storedChangeCard, planned, agreement *genhighbay.ChangeCard,
) (bool, error) {
	earlier := changeRevisions(planned.BasedOn)
	later := changeRevisions(agreement.BasedOn)
	if len(earlier) != len(later) {
		return false, nil
	}
	for i, prior := range earlier {
		next := later[i]
		if prior == next {
			continue
		}
		if prior.ChangeID != next.ChangeID {
			return false, nil
		}
		predecessor, found, err := record.store.loadWorkflow(prior.ChangeID)
		if err != nil {
			return false, err
		}
		if !found || predecessor.owner != record.owner {
			return false, nil
		}
		matching, err := matches.compare(predecessor, prior.RequestRevision, next.RequestRevision, planned.Status)
		if err != nil || !matching {
			return false, err
		}
	}
	return true, nil
}

// designCommitments compares authored design and Change Card terms independent
// of confirmation. A proposal implements any option it names as the draft option.
func designCommitments(revision storedRevision, owner string) (string, error) {
	card := *revision.card
	if card.Status == StatusNeedsConfirmation {
		card.Answers = make(map[string]string)
		for _, question := range card.Ambiguities {
			if question.DraftOption != nil {
				card.Answers[question.ID] = *question.DraftOption
			}
		}
	}
	card.Status, card.ConfirmedBy = StatusNeedsConfirmation, nil
	card.BasedOn = nil
	return computeCanonicalRevisionWithStories(
		&card, owner, revision.designCommit, revision.designDeps, revision.stories, nil,
	)
}

// studioCommitmentsMatch compares exact promises in the referenced design.
// Agreement can add authorization while a dependent proposal is in review.
// A dependent Agreement keeps the authorization it had when the person agreed.
func studioCommitmentsMatch(planned, current storedRevision, dependentStatus string) bool {
	before := finalizedStudioChoices(planned.decisionAnswers)
	after := finalizedStudioChoices(current.decisionAnswers)
	if planned.card.Status == StatusConfirmed {
		sameAuthorizations := slices.EqualFunc(
			planned.decisionChanges, current.decisionChanges, func(left, right savedDecisionChange) bool {
				if left.AuthorizedDraft != 0 {
					left.AuthorizationRevision = left.authorizationSource(planned.card).RequestRevision
				}
				if right.AuthorizedDraft != 0 {
					right.AuthorizationRevision = right.authorizationSource(current.card).RequestRevision
				}
				return reflect.DeepEqual(left, right)
			},
		)
		if len(before) != len(after) || !sameAuthorizations {
			return false
		}
	}
	if dependentStatus == StatusConfirmed && planned.card.Status == StatusNeedsConfirmation &&
		(len(after) != 0 || len(current.decisionChanges) != 0) {
		return false
	}
	promises := make(map[string]string, len(after))
	for _, choice := range after {
		promises[choice.DecisionKey] = choice.Commitment
	}
	for _, choice := range before {
		commitment, found := promises[choice.DecisionKey]
		if !found || commitment != choice.Commitment {
			return false
		}
	}
	return true
}

// revisionAt reads the exact saved evidence for the selected revision.
func (record storedChangeCard) revisionAt(revision string) (storedRevision, bool, error) {
	selected, found, err := record.revisionMetadataAt(revision)
	if err != nil || !found {
		return selected, found, err
	}
	if selected.evaluation.ref != nil || selected.baselineEvaluation.ref != nil {
		if record.store == nil {
			return storedRevision{}, false, errors.New("the saved revision has no evidence store")
		}
		if err := record.store.readRevisionEvaluations(&selected); err != nil {
			return storedRevision{}, false, fmt.Errorf("read saved revision evidence: %w", err)
		}
	}
	return selected, true, nil
}

// revisionMetadataAt resolves the exact workflow record, including an earlier
// proposal whose design a later change was written on.
func (record storedChangeCard) revisionMetadataAt(revision string) (storedRevision, bool, error) {
	if record.card.RequestRevision == revision {
		return record.revisionInForce(), true, nil
	}
	if record.proposed != nil && record.proposed.card.RequestRevision == revision {
		return *record.proposed, true, nil
	}
	archived, found := record.designHistory[revision]
	if !found {
		return storedRevision{}, false, nil
	}
	file := archived.Revision
	if file == nil {
		return storedRevision{}, false, errors.New("saved design history lacks its revision")
	}
	if err := validateEvaluationReferences(file.Evaluation, file.BaselineEvaluation); err != nil {
		return storedRevision{}, false, fmt.Errorf("read earlier revision: %w", err)
	}
	if err := validateRevisionMetadata(
		file.Architecture, file.ArchitectureDigest, file.DesignCommit, file.MadeFrom, file.Evaluation,
	); err != nil {
		return storedRevision{}, false, fmt.Errorf("read earlier revision metadata: %w", err)
	}
	if err := file.ArchitectureReview.validate(file.BaselineCommit, file.Card.Status); err != nil {
		return storedRevision{}, false, fmt.Errorf("read earlier architecture review: %w", err)
	}
	card, stories, err := decodeRevision(
		record.card.ChangeID, record.owner, file.Card, file.DesignCommit, file.DependencyReview, file.DesignDeps,
		file.Stories, file.SkepticStatus, file.SkepticFindings, file.DecisionAnswers, file.DecisionChanges,
		file.ArchitectureReview.revisionIdentity(file.BaselineCommit), file.MadeFrom,
	)
	if err != nil {
		return storedRevision{}, false, fmt.Errorf("read earlier revision: %w", err)
	}
	selected := storedRevision{
		card: card, stories: stories, designCommit: file.DesignCommit, designDeps: file.DesignDeps,
		dependencyReview: file.DependencyReview,
		architecture:     file.Architecture, architectureDigest: file.ArchitectureDigest,
		madeFrom:       file.MadeFrom,
		evaluation:     evaluationBinding{ref: file.Evaluation},
		baselineCommit: file.BaselineCommit, baselineDesignCommit: file.BaselineDesignCommit,
		baselineEvaluation: evaluationBinding{ref: file.BaselineEvaluation},
		architectureReview: file.ArchitectureReview,
		agreedLayoutJSON:   string(archived.AgreedLayout),
		skepticStatus:      file.SkepticStatus, skepticPass: file.SkepticPass, skepticFindings: cloneSkepticFindings(file.SkepticFindings),
		decisionAnswers: file.DecisionAnswers, decisionChanges: file.DecisionChanges,
		draftSeq: file.DraftSeq,
	}
	if err := record.validateAgreementAuthorizations(selected); err != nil {
		return storedRevision{}, false, fmt.Errorf("read earlier revision: %w", err)
	}
	return selected, true, nil
}
