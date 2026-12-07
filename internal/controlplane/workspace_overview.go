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

// workspaceOverview groups saved changes by their current stage. The open build
// and queued changes come before other agreed changes that could be built.
func workspaceOverview(state *projectChanges) *genhighbay.WorkspaceOverview {
	list := state.list
	overview := &genhighbay.WorkspaceOverview{
		Version: list.Version, Team: state.team, Unreadable: state.unknown,
		Designing: []*genhighbay.WorkspaceChange{}, Building: []*genhighbay.WorkspaceChange{},
		Merged: []*genhighbay.WorkspaceChange{}, Waiting: []*genhighbay.WorkspaceAttention{},
		TargetBranch: list.TargetBranch, InitializingPhase: list.InitializingPhase, BuildPaused: list.BuildPaused,
		ReadyAgreements: state.agreements.Ready, WaitingAgreements: state.agreements.Waiting,
		PreparingAgreements: state.agreements.Preparing, SetAsideAgreements: state.agreements.SetAside,
		AgreementSummaries: state.agreements.Summaries,
	}
	for _, brief := range list.Designing {
		row := &genhighbay.WorkspaceChange{ChangeID: brief.ChangeID, Summary: brief.Summary, State: "brief_saved"}
		if brief.ArchitectReadAt != nil {
			row.State = "reading"
		}
		overview.Designing = append(overview.Designing, row)
	}

	var active *genhighbay.WorkspaceChange
	queued := make(map[string]*genhighbay.WorkspaceChange, len(list.BuildQueue))
	for _, entry := range list.BuildQueue {
		queued[entry.ChangeID] = nil
	}
	var agreed []*genhighbay.WorkspaceChange
	for _, record := range state.records {
		card := record.card
		row := &genhighbay.WorkspaceChange{ChangeID: card.ChangeID, Summary: card.Summary}
		for _, update := range record.designUpdates {
			if update.Item.Status.Kind() != genhighbay.DesignUpdateStateKindNeedsAttention {
				continue
			}
			latest := record.latest().card
			overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
				Request: genhighbay.NewWorkspaceRequestDesignUpdate(&genhighbay.WorkspaceDesignUpdate{
					ChangeID: card.ChangeID, RequestRevision: latest.RequestRevision,
					Summary: latest.Summary, UpdateID: update.Item.UpdateID,
				}),
			})
		}
		if record.latest().card.Status == StatusNeedsConfirmation {
			appendProposalRequests(overview, record)
		}
		switch {
		case list.OpenBuild != nil && list.OpenBuild.ChangeID == card.ChangeID:
			active = row
			addWorkspaceBuild(overview, row, list.OpenBuild, state.held)
			overview.OpenBuild.TargetProgress = state.target
		case state.held != nil && state.held.Taking.Kind() == genhighbay.BuildDispositionKindMerged &&
			state.heldID == card.ChangeID:
			row.State = "merged"
			overview.Merged = append(overview.Merged, row)
		case card.Status == StatusNeedsConfirmation:
			row.State = "proposal"
			overview.Designing = append(overview.Designing, row)
		default:
			if _, waiting := queued[row.ChangeID]; waiting {
				row.State = "queued"
				queued[row.ChangeID] = row
				continue
			}
			row.State = "agreed"
			agreed = append(agreed, row)
		}
	}
	if active != nil {
		overview.Building = append(overview.Building, active)
	}
	for _, entry := range list.BuildQueue {
		if row := queued[entry.ChangeID]; row != nil {
			overview.Building = append(overview.Building, row)
		}
	}
	overview.Building = append(overview.Building, agreed...)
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
	overview *genhighbay.WorkspaceOverview, row *genhighbay.WorkspaceChange,
	open *genhighbay.OpenBuildSummary, held *genhighbay.StartedBuild,
) {
	row.State = "building"
	build := &genhighbay.WorkspaceOpenBuild{
		ChangeID: open.ChangeID, RequestRevision: open.RequestRevision, StartedAt: open.StartedAt,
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
	overview.OpenBuild = build
	if passed, ok := held.Taking.AsPassed(); ok && held.InForce {
		row.State = "verified"
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestVerdict(&genhighbay.WorkspaceVerdict{
				ChangeID: open.ChangeID, Summary: row.Summary, RequestRevision: open.RequestRevision,
				StartedAt: open.StartedAt, RunID: passed.RunID,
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
	first := record.firstUnfinishedDesignUpdate()
	if first == nil && !slices.ContainsFunc(revision.skepticFindings, openDefect) {
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestProposal(&genhighbay.WorkspaceProposal{
				ChangeID: card.ChangeID, Summary: card.Summary, RequestRevision: card.RequestRevision,
			}),
		})
	}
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
	for _, decision := range decisions {
		answer := answers[decision.Key]
		if answer == nil || (!isDecisionResolvedForAgreement(answer, answers) &&
			(answer.Status == decisionStatusOptionsUpdated || answer.Status == decisionStatusSuperseded)) {
			question(decision.Key, decision.Prompt)
		}
	}
	accepted, pending := record.answers.views(card.Ambiguities)
	for _, ambiguity := range card.Ambiguities {
		if _, answered := accepted[ambiguity.ID]; answered {
			continue
		}
		if _, waiting := pending[ambiguity.ID]; !waiting {
			question(ambiguity.ID, ambiguity.Question)
		}
	}
}
