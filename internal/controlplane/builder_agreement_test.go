// This file verifies what a Builder learns from the saved design commitments.
package controlplane

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// TestBuilderCommitmentsFollowTheirFlowAndRecordedPromise checks a renamed
// choice, a changed promise reusing the original label, an unrelated service,
// and a choice whose verification has not confirmed it.
func TestBuilderCommitmentsFollowTheirFlowAndRecordedPromise(t *testing.T) {
	t.Parallel()
	const revisionID = "agreed-revision"
	const promise = "Give the requester a receipt."
	choice := func(label, text string) *genhighbay.StudioDecisionOption {
		return &genhighbay.StudioDecisionOption{Label: label, Commitment: &text}
	}
	flow := func(key, service string) *genhighbay.StudioFlow {
		return &genhighbay.StudioFlow{
			Key: key,
			Steps: []*genhighbay.StudioFlowStep{{
				Calls:     []*genhighbay.StudioFlowCall{{ServiceKey: service}},
				UsesTools: []string{},
			}},
		}
	}
	card := &genhighbay.ChangeCard{ChangeID: "receipts", RequestRevision: revisionID, Status: StatusConfirmed}
	revision := storedRevision{
		card: card,
		systemEval: &designeval.SystemEvaluation{
			ServiceContracts: []*genhighbay.StudioServiceContract{
				{ServiceKey: "front", Clients: []*genhighbay.StudioClientPackage{{TargetKey: "receipts"}}},
				{ServiceKey: "receipts"},
				{ServiceKey: "stock"},
			},
			Flows: []*genhighbay.StudioFlow{flow("checkout", "front"), flow("recount", "stock")},
			Decisions: []*genhighbay.StudioDecision{
				{Key: "receipt", FlowKey: "checkout", Options: []*genhighbay.StudioDecisionOption{
					choice("Show a receipt", "Keep a receipt in the audit log."),
					choice("Give a receipt", promise),
				}},
				{Key: "stock", FlowKey: "recount", Options: []*genhighbay.StudioDecisionOption{choice("Recount", promise)}},
				{Key: "unverified", FlowKey: "checkout", Options: []*genhighbay.StudioDecisionOption{choice("Emit", promise)}},
				{Key: "changed", FlowKey: "checkout", Options: []*genhighbay.StudioDecisionOption{choice("Show a receipt", "Display a notice.")}},
			},
		},
	}
	for _, key := range []string{"receipt", "stock", "unverified", "changed"} {
		answer := &genhighbay.DecisionAnswerState{
			DecisionKey: key, Answer: "Show a receipt", Commitment: new(promise), Status: decisionStatusConfirmed,
		}
		if key != "unverified" {
			answer.VerifiedAtRevision = new(revisionID)
		}
		revision.decisionAnswers = append(revision.decisionAnswers, answer)
	}
	cp := &ControlPlane{}
	record := storedChangeCard{card: card, owner: "owner"}
	item := &genhighbay.BuilderAgreement{Commitments: []*genhighbay.BuilderCommitment{}}
	require.NoError(t, cp.addBuilderCommitments(record, revision, "receipts", item))
	assert.Equal(t, []*genhighbay.BuilderCommitment{{
		DecisionKey: "receipt", FlowKey: "checkout", Option: "Give a receipt", Commitment: promise,
	}}, item.Commitments)
	assert.Equal(t, 1, item.OtherCommitments)
}
