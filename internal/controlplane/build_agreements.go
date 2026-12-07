// This file derives the placement of exact agreements from project build
// membership and the Change Cards that own their titles.
package controlplane

import (
	"cmp"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// agreementPlacements is the ordered set of agreement references and their
// saved titles that a person uses to review additions to the build.
type agreementPlacements struct {
	Ready     []*genhighbay.BuildAgreement      `json:"ready"`
	Waiting   []*genhighbay.BuildAgreement      `json:"waiting"`
	Preparing []*genhighbay.BuildAgreement      `json:"preparing"`
	SetAside  []*genhighbay.BuildAgreement      `json:"set_aside"`
	Summaries []*genhighbay.AgreedChangeSummary `json:"summaries"`
}

// projectAgreements uses design order for waiting work. It keeps the ready
// prefix intact when an earlier agreement is still being reconciled.
func projectAgreements(
	records []storedChangeCard, state projectBuilds, held *genhighbay.StartedBuild, provenance madeFromRecord,
) (agreementPlacements, error) {
	groups := agreementPlacements{
		Ready:     []*genhighbay.BuildAgreement{},
		Waiting:   []*genhighbay.BuildAgreement{},
		Preparing: []*genhighbay.BuildAgreement{},
		SetAside:  []*genhighbay.BuildAgreement{},
		Summaries: []*genhighbay.AgreedChangeSummary{},
	}
	cards := make(map[string]storedChangeCard, len(records))
	for _, record := range records {
		cards[record.card.ChangeID] = record
	}
	var visible []buildAgreement
	var members, merged []buildAgreement
	member := map[buildAgreement]struct{}{}
	var previousProjectCommit string
	for _, build := range state.Finished {
		if target := build.mergedTarget(); target != nil {
			previousProjectCommit, merged = target.ProjectCommit, target.Agreements
			for _, agreement := range target.Agreements {
				member[agreement] = struct{}{}
			}
			if build.ChecksOnly {
				visible = append(visible, target.Agreements...)
			}
		}
	}
	if state.Current != nil && !buildDropped(provenance, *state.Current) {
		if target := state.Current.newestAcceptedTarget(); target != nil {
			visible = append(visible, target.Agreements...)
			for _, accepted := range target.Agreements {
				member[accepted] = struct{}{}
			}
			if held != nil && held.Taking.Kind() == genhighbay.BuildDispositionKindMerged {
				previousProjectCommit = target.ProjectCommit
				merged = target.Agreements
			} else {
				members = target.Agreements
			}
		}
		if count := len(state.Current.Targets); count > 0 {
			visible = append(visible, state.Current.Targets[count-1].Agreements...)
		}
	}
	setAside := make(map[buildAgreement]struct{}, len(state.SetAside))
	for _, agreement := range state.SetAside {
		setAside[agreement] = struct{}{}
		groups.SetAside = append(groups.SetAside, agreement.reference())
		visible = append(visible, agreement)
	}
	ordered := slices.Clone(records)
	slices.SortFunc(ordered, func(a, b storedChangeCard) int {
		if order := cmp.Compare(a.agreementOrder(), b.agreementOrder()); order != 0 {
			return order
		}
		return cmp.Compare(a.card.ChangeID, b.card.ChangeID)
	})
	prefixReady := true
	prefix := slices.Clone(members)
	for _, record := range ordered {
		revision := record.agreedRevision()
		if revision == "" || record.designCommit == "" || record.madeFrom == nil {
			continue
		}
		agreement := buildAgreement{ChangeID: record.card.ChangeID, RequestRevision: revision}
		if _, included := member[agreement]; included {
			continue
		}
		if _, aside := setAside[agreement]; aside {
			continue
		}
		visible = append(visible, agreement)
		if draftedBeforeDrop(record, provenance) {
			groups.Preparing = append(groups.Preparing, agreement.reference())
			continue
		}
		basis := changeRevisions(record.card.BasedOn)
		coversMerge := false
		// A merged prefix now belongs to the project. Its exact agreement IDs
		// identify the combined design. A follow-up of the final change
		// already names the same Change Card, so its basis names the others.
		predecessors := merged
		if len(merged) != 0 && merged[len(merged)-1].ChangeID == agreement.ChangeID {
			predecessors = merged[:len(merged)-1]
		}
		if len(merged) != 0 && len(basis) >= len(predecessors) {
			reconciled, err := designBasisMatches(basis[:len(predecessors)], predecessors, cards)
			if err != nil {
				return agreementPlacements{}, err
			}
			if reconciled {
				basis = basis[len(predecessors):]
				coversMerge = true
			}
		}
		if previousProjectCommit != "" && record.madeFrom.Start.ProjectCommit == previousProjectCommit && !coversMerge {
			groups.Preparing = append(groups.Preparing, agreement.reference())
			prefixReady = false
			continue
		}
		before := prefixBeforeChange(prefix, agreement.ChangeID)
		matches, err := designBasisMatches(basis, before, cards)
		if err != nil {
			return agreementPlacements{}, err
		}
		if !matches {
			if len(basis) == 0 {
				groups.Waiting = append(groups.Waiting, agreement.reference())
			} else {
				groups.Preparing = append(groups.Preparing, agreement.reference())
			}
			prefixReady = false
			continue
		}
		groups.Waiting = append(groups.Waiting, agreement.reference())
		if prefixReady {
			groups.Ready = append(groups.Ready, agreement.reference())
			prefix = append(before, agreement)
		}
	}
	seen := make(map[buildAgreement]struct{}, len(visible))
	for _, agreement := range visible {
		if _, exists := seen[agreement]; exists {
			continue
		}
		seen[agreement] = struct{}{}
		if card, found := cards[agreement.ChangeID]; found {
			if summary, agreed := card.agreementSummary(agreement.RequestRevision); agreed {
				groups.Summaries = append(groups.Summaries, &genhighbay.AgreedChangeSummary{
					ChangeID: agreement.ChangeID, RequestRevision: agreement.RequestRevision, Summary: summary,
				})
			}
		}
	}
	return groups, nil
}

// agreementOrder preserves a change's position when the Architect saves a new
// evaluated revision with a later draft sequence.
func (record storedChangeCard) agreementOrder() uint64 {
	first := record.draftSeq
	for _, entry := range record.designHistory {
		if seq := entry.Revision.DraftSeq; seq != 0 && seq < first {
			first = seq
		}
	}
	return first
}

// prefixBeforeChange is the ordered design that may precede an agreement.
// A later revision of an included change requires any successors to be
// reconsidered against that new revision.
func prefixBeforeChange(members []buildAgreement, changeID string) []buildAgreement {
	for i, agreement := range members {
		if agreement.ChangeID == changeID {
			return members[:i:i]
		}
	}
	return members
}

// agreementSummary returns the title that was agreed at the named revision.
func (record storedChangeCard) agreementSummary(revision string) (string, bool) {
	if record.agreedRevision() == revision {
		return record.card.Summary, true
	}
	if entry, found := record.designHistory[revision]; found && entry.Revision.Card.Status == StatusConfirmed {
		return entry.Revision.Card.Summary, true
	}
	return "", false
}

// reference exposes the two fields of an agreement the owner can act on.
func (agreement buildAgreement) reference() *genhighbay.BuildAgreement {
	return &genhighbay.BuildAgreement{ChangeID: agreement.ChangeID, RequestRevision: agreement.RequestRevision}
}

// buildAgreements converts exact references to values for comparison and storage.
func buildAgreements(refs []*genhighbay.BuildAgreement) []buildAgreement {
	agreements := make([]buildAgreement, len(refs))
	for i, ref := range refs {
		agreements[i] = buildAgreement{ChangeID: ref.ChangeID, RequestRevision: ref.RequestRevision}
	}
	return agreements
}

// agreementReferences returns the ordered agreement references used on the wire.
func agreementReferences(agreements []buildAgreement) []*genhighbay.BuildAgreement {
	refs := make([]*genhighbay.BuildAgreement, len(agreements))
	for i, agreement := range agreements {
		refs[i] = agreement.reference()
	}
	return refs
}
