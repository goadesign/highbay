// This file derives the placement of exact agreements from project build
// membership and the Change Cards that own their titles.
package controlplane

import (
	"cmp"
	"context"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// agreementPlacements is the ordered set of agreement references and their
// saved titles that a person uses to review additions to the build.
type agreementPlacements struct {
	Ready     []*genhighbay.BuildAgreement      `json:"ready"`
	Waiting   []*genhighbay.BuildAgreement      `json:"waiting"`
	Preparing []*genhighbay.BuildAgreement      `json:"preparing"`
	Blocker   *genhighbay.BuildAgreement        `json:"blocker,omitempty"`
	SetAside  []*genhighbay.BuildAgreement      `json:"set_aside"`
	Summaries []*genhighbay.AgreedChangeSummary `json:"summaries"`
}

type mergedBuildTarget struct {
	projectCommit string
	agreements    []buildAgreement
}

// projectAgreements lists waiting work in design order. Ready is the leading
// segment of Waiting, in the same order, and stops at the first order blocker.
// A current build in state is open: callers pass the record through
// withObservedMerge, so a merge Git already shows counts only its target.
// The workspace also supplies the older targets for which it offers checks,
// so the titles in the result name exactly the agreements in those actions.
func (c *ControlPlane) projectAgreements(
	ctx context.Context,
	records []storedChangeCard,
	state projectBuilds,
	provenance madeFromRecord,
	checkable ...*buildTarget,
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
	for _, target := range checkable {
		visible = append(visible, target.Agreements...)
	}
	var members []buildAgreement
	var mergedTargets []mergedBuildTarget
	member := map[buildAgreement]struct{}{}
	for _, target := range state.landedTargets {
		mergedTargets = append(mergedTargets, mergedBuildTarget{
			projectCommit: target.ProjectCommit,
			agreements:    target.Agreements,
		})
		for _, agreement := range target.Agreements {
			member[agreement] = struct{}{}
		}
	}
	if state.Current != nil && !buildDropped(provenance, *state.Current) {
		if target := state.Current.newestAcceptedTarget(); target != nil {
			visible = append(visible, target.Agreements...)
			for _, accepted := range target.Agreements {
				member[accepted] = struct{}{}
			}
			members = target.Agreements
		}
		if count := len(state.Current.Targets); count > 0 {
			visible = append(visible, state.Current.Targets[count-1].Agreements...)
		}
	}
	setAside := make(map[buildAgreement]struct{}, len(state.SetAside))
	for _, agreement := range state.SetAside {
		setAside[agreement] = struct{}{}
		// A newer agreement replaced this one and has its own place. Without the
		// Change Card nothing shows that, so the entry stays listed untitled.
		if record, found := cards[agreement.ChangeID]; found && record.agreedRevision() != agreement.RequestRevision {
			continue
		}
		brief, _, err := c.cards.loadBrief(agreement.ChangeID)
		if err != nil {
			return agreementPlacements{}, err
		}
		open, err := c.cards.authorizedArchitectureRepair(brief)
		if err != nil {
			return agreementPlacements{}, err
		}
		if !open {
			continue
		}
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
	prefix := slices.Clone(members)
	for _, record := range ordered {
		revision := record.agreedRevision()
		if revision == "" || record.designCommit == "" || record.madeFrom == nil {
			continue
		}
		brief, _, err := c.cards.loadBrief(record.card.ChangeID)
		if err != nil {
			return agreementPlacements{}, err
		}
		open, err := c.cards.authorizedArchitectureRepair(brief)
		if err != nil {
			return agreementPlacements{}, err
		}
		if !open {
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
		reference := agreement.reference()
		if draftedBeforeDrop(record, provenance) {
			groups.Preparing = append(groups.Preparing, reference)
			continue
		}
		basis := changeRevisions(record.card.BasedOn)
		draftCommit := record.madeFrom.projectCommit()
		reconciled, err := c.reconcileMergedTargets(ctx, record, revision, basis, draftCommit, mergedTargets, cards)
		if err != nil {
			return agreementPlacements{}, err
		}
		if reconciled == nil {
			groups.Preparing = append(groups.Preparing, reference)
			groups.Blocker = cmp.Or(groups.Blocker, reference)
			continue
		}
		basis = *reconciled
		before := prefixBeforeChange(prefix, agreement.ChangeID)
		matches, err := designBasisMatches(basis, before, cards)
		if err != nil {
			return agreementPlacements{}, err
		}
		if !matches {
			if len(basis) == 0 {
				groups.Waiting = append(groups.Waiting, reference)
			} else {
				groups.Preparing = append(groups.Preparing, reference)
			}
			groups.Blocker = cmp.Or(groups.Blocker, reference)
			continue
		}
		groups.Waiting = append(groups.Waiting, reference)
		if groups.Blocker == nil {
			groups.Ready = append(groups.Ready, reference)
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

// revisionDraftSeq returns the Architect draft sequence recorded when the named
// revision was proposed or revised, or zero when none was recorded.
func (record storedChangeCard) revisionDraftSeq(revision string) uint64 {
	if record.card.RequestRevision == revision {
		return record.draftSeq
	}
	if record.proposed != nil && record.proposed.card.RequestRevision == revision {
		return record.proposed.draftSeq
	}
	if archived, found := record.designHistory[revision]; found {
		return archived.Revision.DraftSeq
	}
	return 0
}

// reconcileMergedTargets removes merged agreements that record already named
// in BasedOn (before they merged) and requires any remaining merged target at
// or after draftCommit to appear in record's draft provenance. A nil slice
// means record must be reconciled before entering a build.
func (c *ControlPlane) reconcileMergedTargets(
	ctx context.Context,
	record storedChangeCard,
	revision string,
	basis []changeRevision,
	draftCommit string,
	mergedTargets []mergedBuildTarget,
	cards map[string]storedChangeCard,
) (*[]changeRevision, error) {
	pendingFromCommit := false
	for _, target := range mergedTargets {
		if draftCommit != "" && target.projectCommit == draftCommit {
			pendingFromCommit = true
		}
		for _, pred := range target.agreements {
			if pred.ChangeID == record.card.ChangeID {
				continue
			}
			if len(basis) > 0 && basis[0].ChangeID == pred.ChangeID {
				matched, err := designBasisMatches(basis[:1], []buildAgreement{pred}, cards)
				if err != nil {
					return nil, err
				}
				if !matched {
					return nil, nil
				}
				basis = basis[1:]
				continue
			}
			if slices.ContainsFunc(basis, func(prior changeRevision) bool {
				return prior.ChangeID == pred.ChangeID
			}) {
				return nil, nil
			}
			if pendingFromCommit {
				inDraft, err := c.mergedPredecessorInDraftHistory(ctx, record, revision, pred, cards)
				if err != nil {
					return nil, err
				}
				if !inDraft {
					return nil, nil
				}
			}
		}
	}
	return &basis, nil
}

// mergedPredecessorInDraftHistory checks whether an agreement drafted after
// pred merged already includes pred's authored design in its draft provenance.
func (c *ControlPlane) mergedPredecessorInDraftHistory(
	ctx context.Context,
	record storedChangeCard,
	revision string,
	pred buildAgreement,
	cards map[string]storedChangeCard,
) (bool, error) {
	if record.madeFrom == nil {
		return false, nil
	}
	predCard, found := cards[pred.ChangeID]
	if !found {
		return false, nil
	}
	recordSeq := record.revisionDraftSeq(revision)
	if predSeq := predCard.revisionDraftSeq(pred.RequestRevision); recordSeq != 0 && predSeq != 0 && recordSeq <= predSeq {
		return false, nil
	}
	accepted, found, err := predCard.revisionMetadataAt(pred.RequestRevision)
	if err != nil || !found {
		return false, err
	}
	_, inDraft, err := c.designInDraftHistory(ctx, accepted, record.madeFrom.Start, record.madeFrom.Entries)
	return inDraft, err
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
