// This file derives the project owner's browser workspace from saved project state.
package controlplane

import (
	"context"
	"fmt"
	"slices"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// GetWorkspace returns the team's state, saved changes, and current requests
// for the project owner. A card or pending brief that failed to load has a
// warning, whose identity is available only from a readable matching brief.
func (c *ControlPlane) GetWorkspace(ctx context.Context) (*genhighbay.WorkspaceOverview, error) {
	if _, err := c.ownedTeam(ctx); err != nil {
		return nil, err
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.get_workspace")
	defer span.End()
	state, err := c.readProjectChanges(ctx, span, c.team.Owner)
	if err != nil {
		return nil, err
	}
	if count := len(state.unknown); count > 0 {
		span.SetAttributes(attribute.Int("highbay.unreadable_change_count", count))
		span.RecordError(fmt.Errorf("could not read %d saved changes", count))
		span.SetStatus(codes.Error, "read saved changes")
	}
	return workspaceOverview(state), nil
}

// workspaceOverview groups the owner's saved changes and exact agreements.
func workspaceOverview(state *projectChanges) *genhighbay.WorkspaceOverview {
	list := state.list
	overview := &genhighbay.WorkspaceOverview{
		Version: list.Version, Team: state.team, Unreadable: state.unknown,
		Designing:      []*genhighbay.WorkspaceChange{},
		ReadyProposals: []*genhighbay.WorkspaceProposal{},
		Merged:         []*genhighbay.MergedChange{}, Waiting: []*genhighbay.WorkspaceAttention{},
		TargetBranch: list.TargetBranch, InitializingPhase: list.InitializingPhase,
		ReadyAgreements: state.agreements.Ready, WaitingAgreements: state.agreements.Waiting,
		PreparingAgreements: state.agreements.Preparing, SetAsideAgreements: state.agreements.SetAside,
		CheckableMerges:    nonNilSlice(state.checkableMerges),
		AgreementSummaries: state.agreements.Summaries,
	}
	for _, brief := range list.Designing {
		row := &genhighbay.WorkspaceChange{ChangeID: brief.ChangeID, Summary: brief.Summary, State: "brief_saved"}
		if brief.ArchitectReadAt != nil {
			row.State = "reading"
		}
		overview.Designing = append(overview.Designing, row)
	}

	merged := make(map[string]buildAgreement)
	for _, agreement := range state.mergedAgreements {
		merged[agreement.ChangeID] = agreement
	}
	for _, record := range state.records {
		card := record.card
		latest := record.latest().card
		for _, update := range record.designUpdates {
			if update.Item.Status.Kind() != genhighbay.DesignUpdateStateKindNeedsAttention {
				continue
			}
			overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
				Request: genhighbay.NewWorkspaceRequestDesignUpdate(&genhighbay.WorkspaceDesignUpdate{
					ChangeID: card.ChangeID, RequestRevision: latest.RequestRevision,
					Summary: latest.Summary, UpdateID: update.Item.UpdateID,
				}),
			})
		}
		if latest.Status == StatusNeedsConfirmation {
			appendProposalRequests(overview, record)
		}
		mergedRow := false
		if agreement, found := merged[card.ChangeID]; found {
			if summary, found := record.agreementSummary(agreement.RequestRevision); found {
				overview.Merged = append(overview.Merged, &genhighbay.MergedChange{
					ChangeID: card.ChangeID, Summary: summary,
				})
				mergedRow = true
			}
		}
		if !mergedRow && state.held != nil && state.held.Taking.Kind() == genhighbay.BuildDispositionKindMerged &&
			state.heldID == card.ChangeID {
			overview.Merged = append(overview.Merged, &genhighbay.MergedChange{
				ChangeID: card.ChangeID, Summary: card.Summary,
			})
		}
		if list.OpenBuild != nil && list.OpenBuild.ChangeID == card.ChangeID {
			summary, _ := record.agreementSummary(list.OpenBuild.RequestRevision)
			addWorkspaceBuild(overview, summary, list.OpenBuild, state.held, state.target)
		} else if latest.Status == StatusNeedsConfirmation {
			overview.Designing = append(overview.Designing, &genhighbay.WorkspaceChange{
				ChangeID: latest.ChangeID, Summary: latest.Summary, State: "proposal",
			})
		}
	}
	for _, role := range overview.Team.Roles {
		var summary string
		switch role.Attention {
		case "auth":
			summary = "Sign-in requested"
		case "permission":
			summary = "Permission requested"
		case "question":
			summary = "Question for you"
		default:
			continue
		}
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestAgent(&genhighbay.WorkspaceAgentRequest{
				Role: role.Role, Handle: role.Handle, ServiceKey: role.ServiceKey, Kind: role.Attention, Summary: summary,
			}),
		})
	}
	return overview
}

// addWorkspaceBuild reports a verdict only for the open build's own agreed revision.
func addWorkspaceBuild(
	overview *genhighbay.WorkspaceOverview, summary string,
	open *genhighbay.OpenBuildSummary, held *genhighbay.StartedBuild, target *genhighbay.BuildTargetProgress,
) {
	build := &genhighbay.WorkspaceOpenBuild{
		ChangeID: open.ChangeID, RequestRevision: open.RequestRevision, StartedAt: open.StartedAt,
		TargetProgress: target,
	}
	overview.OpenBuild = build
	if target != nil && target.PreviousTarget != nil {
		return
	}
	if total := len(held.Slices); total > 0 {
		checked := 0
		for _, slice := range held.Slices {
			if slice.State == "checked" {
				checked++
			}
		}
		build.CheckedSlices, build.TotalSlices = &checked, &total
	}
	if passed, ok := held.Taking.AsPassed(); ok && held.InForce && target != nil {
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestVerdict(&genhighbay.WorkspaceVerdict{
				ChangeID: open.ChangeID, Summary: summary, RequestRevision: open.RequestRevision,
				StartedAt: open.StartedAt, RunID: passed.RunID, TargetID: target.Target.ID,
				EarlyAgreementReview: held.EarlyAgreementReview,
			}),
		})
	}
}

// appendProposalRequests invites the user to review the saved proposal once
// open defects have passed recheck and the Design update queue has finished.
// Unanswered questions remain actionable while the team works on repairs.
func appendProposalRequests(overview *genhighbay.WorkspaceOverview, record storedChangeCard) {
	revision := record.latest()
	card := revision.card
	// A queued choice already records the user's response. An update's open
	// question has its own request in Needs you.
	handled := make(map[string]bool)
	for _, update := range record.designUpdates {
		switch update.Item.Status.Kind() {
		case genhighbay.DesignUpdateStateKindPending, genhighbay.DesignUpdateStateKindApplying, genhighbay.DesignUpdateStateKindNeedsAttention:
		default:
			continue
		}
		for _, answer := range answersForUpdate(update) {
			handled[answer.Choice.DecisionKey] = true
		}
		if waiting, ok := update.Item.Status.AsNeedsAttention(); ok {
			if question, ok := waiting.Attention.AsOpenedQuestion(); ok {
				handled[question.QuestionID] = true
			}
		}
	}
	question := func(key, prompt string) {
		if handled[key] {
			return
		}
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestQuestion(&genhighbay.WorkspaceQuestion{
				ChangeID: card.ChangeID, Summary: card.Summary, RequestRevision: card.RequestRevision,
				DecisionKey: key, Prompt: prompt,
			}),
		})
	}
	decisions, answers, _ := decisionsForAgreement(revision)
	hasOpenQuestion := false
	for _, decision := range decisions {
		answer := answers[decision.Key]
		if isDecisionResolvedForAgreement(answer, answers) {
			continue
		}
		hasOpenQuestion = true
		if answer == nil || answer.Status == decisionStatusOptionsUpdated || answer.Status == decisionStatusSuperseded {
			question(decision.Key, decision.Prompt)
		}
	}
	accepted, pending := record.answers.views(card.Ambiguities)
	for _, ambiguity := range card.Ambiguities {
		if _, answered := accepted[ambiguity.ID]; answered {
			continue
		}
		hasOpenQuestion = true
		if _, waiting := pending[ambiguity.ID]; !waiting {
			question(ambiguity.ID, ambiguity.Question)
		}
	}
	if len(pending) != 0 {
		hasOpenQuestion = true
	}
	if record.firstUnfinishedDesignUpdate() != nil || slices.ContainsFunc(revision.skepticFindings, openDefect) {
		return
	}
	proposal := &genhighbay.WorkspaceProposal{ChangeID: card.ChangeID, Summary: card.Summary, RequestRevision: card.RequestRevision}
	if !hasOpenQuestion {
		overview.ReadyProposals = append(overview.ReadyProposals, proposal)
	}
	if record.deferredProposalRevision != card.RequestRevision {
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestProposal(proposal),
		})
	}
}
