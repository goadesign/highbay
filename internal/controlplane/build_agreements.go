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
func projectAgreements(records []storedChangeCard, state projectBuilds, held *genhighbay.StartedBuild) agreementPlacements {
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
	member := map[buildAgreement]struct{}{}
	var previousProjectCommit string
	if state.Current != nil {
		if target := state.Current.newestAcceptedTarget(); target != nil {
			visible = append(visible, target.Agreements...)
			for _, accepted := range target.Agreements {
				member[accepted] = struct{}{}
			}
			if held != nil && held.Taking.Kind() == genhighbay.BuildTakingKindMerged {
				previousProjectCommit = target.ProjectCommit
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
		if order := cmp.Compare(a.draftSeq, b.draftSeq); order != 0 {
			return order
		}
		return cmp.Compare(a.card.ChangeID, b.card.ChangeID)
	})
	prefixReady := true
	for _, record := range ordered {
		revision := record.agreedRevision()
		if revision == "" || record.designCommit == "" {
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
		if previousProjectCommit != "" && record.madeFrom.Start.ProjectCommit == previousProjectCommit {
			groups.Preparing = append(groups.Preparing, agreement.reference())
			prefixReady = false
			continue
		}
		groups.Waiting = append(groups.Waiting, agreement.reference())
		if prefixReady {
			groups.Ready = append(groups.Ready, agreement.reference())
		}
	}
	seen := make(map[buildAgreement]struct{}, len(visible))
	for _, agreement := range visible {
		if _, exists := seen[agreement]; exists {
			continue
		}
		seen[agreement] = struct{}{}
		if card, found := cards[agreement.ChangeID]; found {
			if exact := card.savedAgreement(agreement.RequestRevision); exact != nil {
				groups.Summaries = append(groups.Summaries, &genhighbay.AgreedChangeSummary{
					ChangeID: agreement.ChangeID, RequestRevision: agreement.RequestRevision, Summary: exact.Summary,
				})
			}
		}
	}
	return groups
}

// savedAgreement returns the terms that were agreed at the named revision.
func (record storedChangeCard) savedAgreement(revision string) *genhighbay.ChangeCardResult {
	if record.agreedRevision() == revision {
		return record.card
	}
	if entry, found := record.designHistory[revision]; found && entry.Revision.Card.Status == StatusConfirmed {
		return entry.Revision.Card
	}
	return nil
}

// reference exposes the two fields of an agreement the owner can act on.
func (agreement buildAgreement) reference() *genhighbay.BuildAgreement {
	return &genhighbay.BuildAgreement{ChangeID: agreement.ChangeID, RequestRevision: agreement.RequestRevision}
}
