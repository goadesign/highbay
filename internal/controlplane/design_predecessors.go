// This file records and compares the earlier designs that one revision uses.
package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// draftDesignRevision keeps a saved revision's position and whether the
// evaluated draft's own provenance includes it.
type draftDesignRevision struct {
	Ref     changeRevision
	InDraft bool
}

// draftRevisionOrder captures the preceding saved designs alongside a draft
// refresh. The accepted target comes first, then evaluated changes in their
// design order. The caller holds the card lock.
func (c *ControlPlane) draftRevisionOrder(
	ctx context.Context, owner string, provenance madeFromRecord,
) ([]draftDesignRevision, error) {
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return nil, err
	}
	records, unreadable, err := c.cards.scan()
	if err != nil {
		return nil, err
	}
	if len(unreadable) != 0 {
		return nil, errors.New("Highbay could not read every saved design before refreshing this draft.")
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
		if latest.designCommit != "" && (latest.systemEval != nil || latest.evaluation.ref != nil) {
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

// agreedDesignPredecessors resolves the prefix the owner can include without
// asking them to agree to a predecessor they already confirmed unchanged.
// Callers hold the card lock so an adoption cannot race this read.
func (c *ControlPlane) agreedDesignPredecessors(owner string, basis []*genhighbay.ChangeRevision) ([]*genhighbay.BuildAgreement, error) {
	agreements := []*genhighbay.BuildAgreement{}
	for _, reference := range changeRevisions(basis) {
		record, found, err := c.cards.loadWorkflow(reference.ChangeID)
		if err != nil {
			return nil, err
		}
		if !found || record.owner != owner || record.agreedRevision() == "" {
			break
		}
		agreement := buildAgreement{ChangeID: reference.ChangeID, RequestRevision: record.agreedRevision()}
		matching, err := sameDesignCommitments(record, reference.RequestRevision, agreement.RequestRevision)
		if err != nil {
			return nil, err
		}
		if !matching {
			break
		}
		agreements = append(agreements, agreement.reference())
	}
	return agreements, nil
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
		matching, err := sameDesignCommitments(record, prior.RequestRevision, agreement.RequestRevision)
		if err != nil || !matching {
			return false, err
		}
	}
	return true, nil
}

// sameDesignCommitments compares the earlier reviewed design with its current
// agreement using immutable revisions already owned by this Change Card.
func sameDesignCommitments(record storedChangeCard, proposal, agreement string) (bool, error) {
	if proposal == agreement {
		return true, nil
	}
	planned, found, err := record.revisionMetadataAt(proposal)
	if err != nil || !found {
		return false, err
	}
	current, found, err := record.revisionMetadataAt(agreement)
	if err != nil || !found {
		return false, err
	}
	if current.card.Status != StatusConfirmed {
		return false, nil
	}
	before, err := designCommitments(planned, record.owner)
	if err != nil {
		return false, err
	}
	after, err := designCommitments(current, record.owner)
	return before == after, err
}

// designCommitments hashes the evaluated design and its effective terms.
// A proposal already implements any option it names as the draft option.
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
	return computeCanonicalRevisionWithStories(
		&card, owner, revision.designCommit, revision.designDeps, revision.stories,
	)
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
	if err := validateEvaluationFields(file.SystemEval, file.Evaluation, file.BaselineEval, file.BaselineEvaluation); err != nil {
		return storedRevision{}, false, fmt.Errorf("read earlier revision: %w", err)
	}
	if err := validateRevisionMetadata(
		file.Architecture, file.ArchitectureDigest, file.DesignCommit, file.MadeFrom, file.Evaluation,
	); err != nil {
		return storedRevision{}, false, fmt.Errorf("read earlier revision metadata: %w", err)
	}
	card, stories, err := decodeRevision(record.card.ChangeID, record.owner, file.Card, file.DesignCommit, file.DesignDeps, file.Stories, file.SkepticStatus, file.SkepticFindings)
	if err != nil {
		return storedRevision{}, false, fmt.Errorf("read earlier revision: %w", err)
	}
	return storedRevision{
		card: card, stories: stories, designCommit: file.DesignCommit, designDeps: file.DesignDeps,
		architecture: file.Architecture, architectureDigest: file.ArchitectureDigest,
		madeFrom: file.MadeFrom, systemEval: file.SystemEval,
		evaluation:     evaluationBinding{ref: file.Evaluation},
		baselineCommit: file.BaselineCommit, baselineDesignCommit: file.BaselineDesignCommit, baselineEval: file.BaselineEval,
		baselineEvaluation: evaluationBinding{ref: file.BaselineEvaluation},
		agreedLayoutJSON:   string(archived.AgreedLayout),
		skepticStatus:      file.SkepticStatus, skepticPass: file.SkepticPass, skepticFindings: cloneSkepticFindings(file.SkepticFindings),
		decisionAnswers: file.DecisionAnswers,
	}, true, nil
}
