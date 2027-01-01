// This file selects the exact earlier designs a refreshed proposal can use.
package controlplane

import (
	"errors"
	"fmt"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// proposalPredecessors identifies the earlier revisions in the evaluated
// proposal and the saved design edits the Architect's assignment needs.
type proposalPredecessors struct {
	basis        []changeRevision
	selected     []changeRevision
	edits        []proposalPredecessorEdit
	added        bool
	blocked      string
	blockRelated *genhighbay.ChangeRevision
}

// proposalPredecessorEdit names the immutable before and after designs of
// one earlier request whose current revision replaces the original one.
type proposalPredecessorEdit struct {
	request           changeRevision
	summary, from, to string
}

// proposalRefreshPredecessors replaces revised earlier requests in their
// saved order. A replacement can already include a newly required design.
// The caller holds the card lock while reading the requests and saved Build.
func (c *ControlPlane) proposalRefreshPredecessors(record storedChangeCard) (proposalPredecessors, error) {
	if len(record.latest().card.BasedOn) == 0 {
		return proposalPredecessors{}, nil
	}
	builds, err := c.cards.loadProjectBuilds()
	if err != nil {
		return proposalPredecessors{}, err
	}
	return c.selectProposalRefreshPredecessors(record, builds)
}

// selectProposalRefreshPredecessors replaces revised earlier requests in their
// saved order using the saved Build record already loaded by the caller.
// The caller holds the card lock while reading the requests.
func (c *ControlPlane) selectProposalRefreshPredecessors(
	record storedChangeCard, builds projectBuilds,
) (proposalPredecessors, error) {
	original := changeRevisions(record.latest().card.BasedOn)
	var result proposalPredecessors
	if len(original) == 0 {
		return result, nil
	}
	accepted := make(map[changeRevision]bool, len(original))
	selected := make(map[changeRevision]bool)
	for _, ref := range original {
		earlier, found, err := c.cards.loadWorkflow(ref.ChangeID)
		if err != nil {
			return proposalPredecessors{}, err
		}
		if !found || earlier.owner != record.owner {
			return proposalPredecessors{blocked: "Highbay can’t read an earlier request this proposal used."}, nil
		}
		state, err := earlier.earlierRequestState(ref, record.latest().card.Status)
		if err != nil {
			return proposalPredecessors{}, err
		}
		if _, revised := state.AsRevised(); !revised {
			if programPredecessorStanding(builds, ref, state) == programWithdrawn {
				return proposalPredecessors{blocked: fmt.Sprintf(
					"Open “%s”, which you set aside, and resume it before updating this proposal.", earlier.latest().card.Summary,
				)}, nil
			}
			result.basis = append(result.basis, ref)
			markAcceptedEarlierRevision(accepted, ref, state)
			continue
		}
		current := earlier.latest()
		replacement := changeRevision{ChangeID: ref.ChangeID, RequestRevision: current.card.RequestRevision}
		currentState, err := earlier.earlierRequestState(replacement, StatusNeedsConfirmation)
		if err != nil {
			return proposalPredecessors{}, err
		}
		if current.designCommit == "" || !current.evaluation.hasEvaluation(current.systemEval) ||
			programPredecessorStanding(builds, replacement, currentState) == programWithdrawn {
			return proposalPredecessors{blocked: fmt.Sprintf(
				"Open “%s” to finish or resume its design before updating this proposal.", current.card.Summary,
			)}, nil
		}
		if err := c.includeProposalPrerequisites(record, current, original, builds, &result, accepted, selected); err != nil {
			return proposalPredecessors{}, err
		}
		if result.blocked != "" {
			return result, nil
		}
		prior, found, err := earlier.revisionMetadataAt(ref.RequestRevision)
		if err != nil {
			return proposalPredecessors{}, err
		}
		if !found || prior.designCommit == "" {
			return proposalPredecessors{blocked: fmt.Sprintf(
				"Highbay can’t read the original design from “%s”. Restore that design before updating this proposal.", current.card.Summary,
			)}, nil
		}
		result.basis = append(result.basis, replacement)
		selected[replacement] = true
		result.edits = append(result.edits, earlierProposalEdit(prior, current))
		markAcceptedEarlierRevision(accepted, replacement, currentState)
	}
	for _, ref := range result.basis {
		if selected[ref] {
			result.selected = append(result.selected, ref)
		}
	}
	return result, nil
}

// savedProposalPredecessorEdits reads the exact earlier designs recorded on
// an update, including after another revision becomes current. Newly added
// prerequisites already appear in the replacement's design. The caller holds
// the card lock and separately checks eligibility whenever it accepts a choice.
func (c *ControlPlane) savedProposalPredecessorEdits(
	record storedChangeCard, source *genhighbay.ProposalSource,
) ([]proposalPredecessorEdit, error) {
	if len(source.EarlierRevisions) == 0 {
		return nil, nil
	}
	basis := make(map[string]string, len(record.latest().card.BasedOn))
	for _, previous := range record.latest().card.BasedOn {
		basis[previous.ChangeID] = previous.RequestRevision
	}
	var edits []proposalPredecessorEdit
	for _, selected := range source.EarlierRevisions {
		previous, present := basis[selected.ChangeID]
		if !present || previous == selected.RequestRevision {
			continue
		}
		earlier, found, err := c.cards.loadWorkflow(selected.ChangeID)
		if err != nil {
			return nil, err
		}
		if !found || earlier.owner != record.owner {
			return nil, errors.New("Highbay can’t read an earlier request recorded for this update")
		}
		from, found, err := earlier.revisionMetadataAt(previous)
		if err != nil {
			return nil, err
		}
		if !found || from.designCommit == "" {
			return nil, fmt.Errorf("Highbay can’t read the original design from %q", earlier.latest().card.Summary)
		}
		to, found, err := earlier.revisionMetadataAt(selected.RequestRevision)
		if err != nil {
			return nil, err
		}
		if !found || to.designCommit == "" {
			return nil, fmt.Errorf("Highbay can’t read the reviewed design from %q", earlier.latest().card.Summary)
		}
		edits = append(edits, earlierProposalEdit(from, to))
	}
	return edits, nil
}

// earlierProposalEdit identifies one delta and the saved request that supplies it.
func earlierProposalEdit(from, to storedRevision) proposalPredecessorEdit {
	return proposalPredecessorEdit{
		request: changeRevision{ChangeID: to.card.ChangeID, RequestRevision: to.card.RequestRevision},
		summary: to.card.Summary, from: from.designCommit, to: to.designCommit,
	}
}

// overlapSourceChange explains why a still-open review cannot use its
// earlier revisions. The caller holds the card lock. A failed read is an
// error so the person can retry without ending their review.
func (c *ControlPlane) overlapSourceChange(record storedChangeCard, update *savedDesignUpdate) (string, error) {
	if update == nil || len(record.latest().card.BasedOn) == 0 {
		return "", nil
	}
	review := update.waitingOverlap()
	if review == nil || review.RequestRevision != record.latest().card.RequestRevision {
		return "", nil
	}
	refresh, ok := update.Item.Input.AsProjectRefresh()
	if !ok {
		return "", nil
	}
	predecessors, err := c.proposalRefreshPredecessors(record)
	if err != nil {
		return "", err
	}
	if predecessors.require(refresh.Source) == nil {
		return "", nil
	}
	const next = " Stop this refresh and request it again to use the current earlier designs."
	if predecessors.blocked != "" {
		return predecessors.blocked + next, nil
	}
	expected := changeRevisions(refresh.Source.EarlierRevisions)
	changed := append(slices.Clone(expected), predecessors.selected...)
	for _, ref := range changed {
		if slices.Contains(expected, ref) && slices.Contains(predecessors.selected, ref) {
			continue
		}
		earlier, found, err := c.cards.loadWorkflow(ref.ChangeID)
		if err != nil {
			return "", err
		}
		if found && earlier.owner == record.owner {
			return fmt.Sprintf("The earlier request “%s” changed after this conflict review opened.%s", earlier.latest().card.Summary, next), nil
		}
	}
	return "The earlier requests changed after this conflict review opened." + next, nil
}

// includeProposalPrerequisites places the replacement's exact earlier designs
// in their recorded order. Existing designs keep their relative positions.
// The replacement's design commit already includes a new prerequisite's edits.
func (c *ControlPlane) includeProposalPrerequisites(
	record storedChangeCard, replacement storedRevision, original []changeRevision, builds projectBuilds,
	result *proposalPredecessors, accepted, selected map[changeRevision]bool,
) error {
	next := len(result.basis)
	for i := len(replacement.card.BasedOn) - 1; i >= 0; i-- {
		ref := *replacement.card.BasedOn[i]
		dependency := changeRevision{ChangeID: ref.ChangeID, RequestRevision: ref.RequestRevision}
		position := slices.IndexFunc(result.basis, func(ref changeRevision) bool { return ref.ChangeID == dependency.ChangeID })
		if position >= 0 && position < next && accepted[dependency] {
			next = position
			continue
		}
		prerequisite, found, err := c.cards.loadWorkflow(dependency.ChangeID)
		if err != nil {
			return err
		}
		if !found || prerequisite.owner != record.owner {
			result.blocked = fmt.Sprintf("“%s” now uses an earlier design Highbay can’t read.", replacement.card.Summary)
			return nil
		}
		state, err := prerequisite.earlierRequestState(dependency, replacement.card.Status)
		if err != nil {
			return err
		}
		if agreement, ok := state.AsAgreed(); ok && position >= 0 && position < next &&
			accepted[changeRevision{ChangeID: dependency.ChangeID, RequestRevision: agreement.AgreedRevision}] {
			next = position
			continue
		}
		if position >= 0 || dependency.ChangeID == record.card.ChangeID ||
			slices.ContainsFunc(original, func(ref changeRevision) bool { return ref.ChangeID == dependency.ChangeID }) ||
			programPredecessorStanding(builds, dependency, state) == programWithdrawn {
			result.blocked = fmt.Sprintf("“%s” needs a version or order of “%s” that conflicts with this proposal’s source. Review that prerequisite before requesting an update.", replacement.card.Summary, prerequisite.latest().card.Summary)
			result.blockRelated = &ref
			return nil
		}
		prerequisiteRevision, found, err := prerequisite.revisionMetadataAt(dependency.RequestRevision)
		if err != nil {
			return err
		}
		if !found || prerequisiteRevision.designCommit == "" || !prerequisiteRevision.evaluation.hasEvaluation(prerequisiteRevision.systemEval) {
			result.blocked = fmt.Sprintf("Open “%s” and finish its design before updating this proposal.", prerequisite.latest().card.Summary)
			result.blockRelated = &ref
			return nil
		}
		result.basis = slices.Insert(result.basis, next, dependency)
		result.added = true
		selected[dependency] = true
		markAcceptedEarlierRevision(accepted, dependency, state)
	}
	return nil
}

// markAcceptedEarlierRevision accepts a reviewed revision and the owner's
// Agreement when it keeps the same source and commitments.
func markAcceptedEarlierRevision(
	accepted map[changeRevision]bool, ref changeRevision, state genhighbay.EarlierRequestState,
) {
	accepted[ref] = true
	if agreed, ok := state.AsAgreed(); ok {
		accepted[changeRevision{ChangeID: ref.ChangeID, RequestRevision: agreed.AgreedRevision}] = true
	}
}

// require admits the source shown to the owner only while the selected
// earlier designs still belong in the refreshed proposal.
func (predecessors proposalPredecessors) require(source *genhighbay.ProposalSource) error {
	if predecessors.blocked != "" {
		return genhighbay.MakeConflict(errors.New(predecessors.blocked))
	}
	if !slices.Equal(predecessors.selected, changeRevisions(source.EarlierRevisions)) {
		return genhighbay.MakeConflict(errors.New("The earlier requests changed. Reopen this proposal to review their current designs."))
	}
	return nil
}
