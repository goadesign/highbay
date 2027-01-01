// This file checks that published Design updates identify the option implemented by the draft.
package controlplane

import (
	"fmt"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAppliedDecisionOptionMovesDraftBaseline checks the applied update, the
// saved Design check, and the two options displayed on that exact revision.
func TestAppliedDecisionOptionMovesDraftBaseline(t *testing.T) {
	t.Parallel()
	const (
		key        = "rollback_gate"
		existing   = "Keep rollback audit entries in the incident timeline"
		selected   = "Record confirmed rollbacks in audit_sink"
		newLabel   = "Send rollback entries to the audit service"
		commitment = "Send each rollback audit entry to the audit service."
	)
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: studioOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(studioOwner, CallerGuide)
	user := asCaller(studioOwner, CallerUser)
	evaluation := func() *designeval.SystemEvaluation {
		result := baseStudioSystemEval()
		decision := findDecision(result.Decisions, key)
		decision.Options[1] = &genhighbay.StudioDecisionOption{
			Label: existing, Commitment: new("Keep rollback audit entries with the incident timeline."),
			NoStructuralChange: true, Deltas: []*genhighbay.StudioProposedDelta{},
		}
		return result
	}
	initial := seedStudioRefreshOp(t, cp, studioOwner, strings.Repeat("1", 32), "timeline-audit", evaluation())
	card, err := proposeWithBriefFixture(t, cp, guide, "Store rollback audit entries", &genhighbay.ProposeChangePayload{
		ChangeID: "chg-audit-service", StoryRefreshOpID: &initial, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	_, err = cp.AnswerDecisions(user, &genhighbay.AnswerDecisionsPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: []*genhighbay.DecisionSubmission{{
			DecisionKey: key, Answer: genhighbay.NewDecisionChoiceSelectedOption(selected),
		}},
	})
	require.NoError(t, err)
	assignment, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)

	authored := studioTwoServiceModule(t)
	type draftOptions struct {
		markSelected   bool
		describeFormer bool
	}
	seedDraft := func(id, note string, draft draftOptions) string {
		t.Helper()
		result := evaluation()
		result.Structural.Containers["audit_sink"] = designeval.ContainerSnap{Kind: "service", Fingerprint: "fp-audit-sink"}
		result.Structural.Calls[designeval.CallSnapKey("commander", "audit_sink", "record_rollback")] =
			designeval.CallSnap{GRPC: "fp-record-rollback"}
		options := findDecision(result.Decisions, key).Options
		// This edit changes the commitment, so the existing consent and structural
		// verification cannot stand in for the saved applied answer.
		chosen := findDecisionOption(options, selected)
		chosen.Commitment = new(commitment)
		if draft.markSelected {
			chosen.NoStructuralChange = true
			chosen.Deltas = []*genhighbay.StudioProposedDelta{}
		}
		if draft.describeFormer {
			former := findDecisionOption(options, existing)
			former.NoStructuralChange = false
			former.Deltas = []*genhighbay.StudioProposedDelta{{Op: "removes_container", Target: "audit_sink"}}
		}
		if draft.markSelected && draft.describeFormer {
			chosen.Label = newLabel
		}
		authored["docs/design/audit.md"] = "# Audit entries\n\n" + note + "\n"
		return seedStudioAuthoredRefreshOp(t, cp, studioOwner, id, note, result, authored)
	}
	revise := func(
		card *genhighbay.ChangeCard, id, note string, draft draftOptions, update *string,
	) *genhighbay.ChangeCard {
		t.Helper()
		op := seedDraft(id, note, draft)
		if update != nil {
			bindSeededRefreshToAssignment(t, cp, guide, card.ChangeID, *update, card.RequestRevision, op)
		}
		result, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
			RevisionNote: note, StoryRefreshOpID: &op, DesignUpdateID: update,
			Analysis: studioCP1RevisionAnalysis(card.Examples),
		}))
		require.NoError(t, err)
		return result
	}
	marking := fmt.Sprintf("Mark %q as the option already in the draft.", selected)
	returning := fmt.Sprintf("Describe the structural changes needed to return to %q.", existing)
	assertBlocked := func(revision *genhighbay.ChangeCard, wanted []string, resolved string) {
		t.Helper()
		snapshot := readDecisionSnapshot(t, cp, user, revision.ChangeID, revision.RequestRevision)
		var messages []string
		for _, diagnostic := range snapshot.Diagnostics {
			if diagnostic.Code == designeval.CodeOptionMismatch && diagnostic.TargetKey != nil && *diagnostic.TargetKey == key {
				messages = append(messages, diagnostic.Message)
			}
		}
		assert.Len(t, messages, 1, "revision %q should report the stale draft badge", revision.Summary)
		message := strings.Join(messages, "\n")
		assert.Contains(t, message, fmt.Sprintf("%q", selected))
		assert.Contains(t, message, fmt.Sprintf("%q", existing))
		for _, correction := range wanted {
			assert.Contains(t, message, correction)
		}
		if resolved != "" {
			assert.NotContains(t, message, resolved)
		}
		assert.Condition(t, func() bool {
			for _, blocker := range snapshot.Agreement.Blockers {
				if blocker.Kind == "diagnostic" && blocker.TargetKey != nil && *blocker.TargetKey == key {
					return true
				}
			}
			return false
		}, "the stale draft badge blocks Agreement")
	}

	stale := revise(card, strings.Repeat("2", 32), "Write audit entries to the audit service", draftOptions{}, &work.UpdateID)
	saved := mustGetChange(t, cp, user, card.ChangeID)
	require.Len(t, saved.DesignUpdates.Items, 1)
	recorded, ok := saved.DesignUpdates.Items[0].Status.AsApplied()
	require.True(t, ok)
	assert.Equal(t, stale.RequestRevision, recorded.RequestRevision)
	snapshot := readDecisionSnapshot(t, cp, user, stale.ChangeID, stale.RequestRevision)
	assert.Equal(t, decisionStatusOptionsUpdated, findAnswerByKey(snapshot.DecisionAnswers, key).Status)
	assertBlocked(stale, []string{marking, returning}, "")
	refresh, err := cp.GetStoryRefresh(guide)
	require.NoError(t, err)
	assert.Empty(t, refresh.Diagnostics, "the saved Design check must not alter the draft evaluation")

	unrelated := revise(stale, strings.Repeat("3", 32), "Add a note about audit rows", draftOptions{}, nil)
	assertBlocked(unrelated, []string{marking, returning}, "")
	marked := revise(unrelated, strings.Repeat("4", 32), "Mark the audit service as the current option",
		draftOptions{markSelected: true}, nil)
	assertBlocked(marked, []string{returning}, marking)
	described := revise(marked, strings.Repeat("5", 32), "Describe how to return to timeline storage",
		draftOptions{describeFormer: true}, nil)
	assertBlocked(described, []string{marking}, returning)
	corrected := revise(described, strings.Repeat("6", 32), "Finish both audit options",
		draftOptions{markSelected: true, describeFormer: true}, nil)
	snapshot = readDecisionSnapshot(t, cp, user, corrected.ChangeID, corrected.RequestRevision)
	assert.Empty(t, snapshot.Diagnostics)
	require.NotEmpty(t, snapshot.Decisions)
	var applied, former *genhighbay.RevisionOption
	for _, decision := range snapshot.Decisions {
		if decision.Key != key {
			continue
		}
		for _, option := range decision.Options {
			switch option.Label {
			case newLabel:
				applied = option
			case existing:
				former = option
			}
		}
	}
	require.NotNil(t, applied)
	require.NotNil(t, former)
	assert.True(t, applied.NoStructuralChange)
	assert.False(t, former.NoStructuralChange)
	assert.NotEmpty(t, former.Deltas)
}
