// This file reads the exact agreements behind a Builder assignment.
package controlplane

import (
	"errors"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// builderAgreements returns the published target's agreed revisions. It
// includes every commitment on a Flow involving the assigned service and
// counts the others, whose exact source is named by each agreement. The
// caller holds the card lock and has already authenticated the assignment.
func (c *ControlPlane) builderAgreements(held heldBuild, service string) ([]*genhighbay.BuilderAgreement, error) {
	targets := held.file.Targets
	if len(targets) == 0 {
		return []*genhighbay.BuilderAgreement{}, nil
	}
	agreed := targets[len(targets)-1].Agreements
	items := make([]*genhighbay.BuilderAgreement, 0, len(agreed))
	for _, agreement := range agreed {
		record, revision, err := c.agreementRevision(agreement)
		if err != nil {
			return nil, err
		}
		if record.owner != held.record.owner {
			return nil, errors.New("a published agreement belongs to a different project owner")
		}
		item := &genhighbay.BuilderAgreement{
			ChangeID: agreement.ChangeID, RequestRevision: agreement.RequestRevision,
			Commitments: []*genhighbay.BuilderCommitment{},
		}
		if revision.systemEval != nil {
			if err := c.addBuilderCommitments(record, revision, service, item); err != nil {
				return nil, err
			}
		}
		items = append(items, item)
	}
	return items, nil
}

// addBuilderCommitments applies the Agreement owner's authorization and the
// Flow topology owner's service scope to one exact evaluated revision.
func (c *ControlPlane) addBuilderCommitments(
	record storedChangeCard, revision storedRevision, service string, item *genhighbay.BuilderAgreement,
) error {
	assessment, err := c.assessRevisionDecisions(record, revision)
	if err != nil {
		return err
	}
	eval := revision.systemEval
	topology := buildStudioServiceTopology(eval)
	inScope := make(map[string]bool, len(eval.Flows))
	for _, flow := range eval.Flows {
		if flow != nil {
			inScope[flow.Key] = studioFlowServices(flow, eval, &topology, topology.serviceKeys)[service]
		}
	}
	for _, decision := range eval.Decisions {
		if decision == nil {
			continue
		}
		option := authorizedBuilderOption(assessment, decision)
		if option == nil {
			continue
		}
		if !inScope[decision.FlowKey] {
			item.OtherCommitments++
			continue
		}
		item.Commitments = append(item.Commitments, &genhighbay.BuilderCommitment{
			DecisionKey: decision.Key, FlowKey: decision.FlowKey,
			Option: option.Label, Commitment: *option.Commitment,
		})
	}
	return nil
}

// authorizedBuilderOption selects the implemented option by the exact
// agreement commitment. A label alone does not authorize a changed promise.
func authorizedBuilderOption(
	assessment revisionDecisionAssessment, decision *genhighbay.StudioDecision,
) *genhighbay.StudioDecisionOption {
	standing := assessment.standing[decision.Key]
	if previous, ok := standing.AsSettledInPredecessor(); ok {
		return optionWithCommitment(decision, previous.Commitment)
	}
	if _, ok := standing.AsRecordedHere(); !ok {
		return nil
	}
	answer := assessment.answers[decision.Key]
	if answer == nil || answer.Status != decisionStatusConfirmed ||
		answer.VerifiedAtRevision == nil || answer.Commitment == nil {
		return nil
	}
	return optionWithCommitment(decision, *answer.Commitment)
}
