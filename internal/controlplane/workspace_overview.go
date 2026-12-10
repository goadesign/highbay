// This file derives the project owner's browser workspace from saved project state.
package controlplane

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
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
	overview := c.workspaceOverview(ctx, state)
	if state.list.InitializingPhase == nil && !hasSavedWorkspaceDesign(state.records) {
		c.initGate.RLock()
		if c.initPhase.Load() == nil {
			overview.Adoption, err = c.readWorkspaceAdoption(ctx)
		}
		c.initGate.RUnlock()
	}
	if err == nil {
		overview.HasCurrentDesign, err = c.workspaceHasCurrentDesign(ctx, state, overview)
	}
	for _, row := range overview.Designing {
		if row.State == "proposal" {
			continue
		}
		action := genhighbay.BriefAction("none")
		if err == nil && c.initPhase.Load() == nil {
			var migration *genhighbay.RepositoryMigration
			if overview.Migration != nil && overview.Migration.FeatureChangeID == row.ChangeID {
				migration = overview.Migration
			}
			action = c.briefNextAction(row.Delivery, row.State == "reading", overview.Adoption, migration)
		}
		row.Action = &action
	}
	return overview, err
}

// workspaceOverview groups the owner's saved changes and exact agreements.
func (c *ControlPlane) workspaceOverview(ctx context.Context, state *projectChanges) *genhighbay.WorkspaceOverview {
	list := state.list
	overview := &genhighbay.WorkspaceOverview{
		Version: list.Version, Team: state.workspaceTeam.Snapshot, Unreadable: state.unknown,
		TestRepair:       state.testRepair,
		Migration:        state.migration,
		Designing:        []*genhighbay.WorkspaceChange{},
		ReadyProposals:   []*genhighbay.WorkspaceProposal{},
		Merged:           nonNilSlice(state.mergedChanges),
		HasCurrentDesign: len(state.mergedChanges) > 0,
		Waiting:          []*genhighbay.WorkspaceAttention{},
		TargetBranch:     list.TargetBranch, TargetBranchCommit: state.targetBranchCommit, InitializingPhase: list.InitializingPhase,
		ReadyAgreements: state.agreements.Ready, WaitingAgreements: state.agreements.Waiting,
		PreparingAgreements: state.agreements.Preparing, SetAsideAgreements: state.agreements.SetAside,
		CheckableMerges:    nonNilSlice(state.checkableMerges),
		AgreementSummaries: state.agreements.Summaries,
	}
	for _, brief := range list.Designing {
		row := &genhighbay.WorkspaceChange{ChangeID: brief.ChangeID, Summary: brief.Summary, State: "brief_saved"}
		row.Delivery = brief.Delivery
		if brief.ArchitectReadAt != nil {
			row.State = "reading"
		}
		overview.Designing = append(overview.Designing, row)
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
			if err := c.appendProposalRequests(ctx, state, overview, record); err != nil {
				span := trace.SpanFromContext(ctx)
				span.RecordError(err)
				span.SetStatus(codes.Error, "read proposal agreement")
			}
		}
		if list.OpenBuild != nil && list.OpenBuild.ChangeID == card.ChangeID {
			summary, _ := record.agreementSummary(list.OpenBuild.RequestRevision)
			addWorkspaceBuild(overview, summary, list.OpenBuild, state)
		} else if latest.Status == StatusNeedsConfirmation {
			overview.Designing = append(overview.Designing, &genhighbay.WorkspaceChange{
				ChangeID: latest.ChangeID, Summary: latest.Summary, State: "proposal",
			})
		}
	}
	for _, role := range overview.Team.Roles {
		kind, summary := role.Attention, ""
		switch role.Attention {
		case "auth":
			summary = "Sign-in requested"
		case "permission":
			summary = "Permission requested"
		case "question":
			summary = "Question for you"
		default:
			if !roleOwesErrorRecovery(role) {
				continue
			}
			kind, summary = "error", "Agent session failed"
		}
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestAgent(&genhighbay.WorkspaceAgentRequest{
				Role: role.Role, Handle: role.Handle, ServiceKey: role.ServiceKey, Kind: kind, Summary: summary,
			}),
		})
	}
	for _, request := range state.workspaceTeam.ChannelRequests {
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestAgent(request),
		})
	}
	if state.workspaceTeam.ChannelHistoryIncomplete {
		overview.ChannelHistoryIncomplete = new(true)
	}
	return overview
}

// workspaceHasCurrentDesign reports whether the project has an evaluated design
// to read under Current design: either at least one merged Highbay change or a
// committed Goa Golden Path repository classified by repoclass.
func (c *ControlPlane) workspaceHasCurrentDesign(
	ctx context.Context,
	state *projectChanges,
	overview *genhighbay.WorkspaceOverview,
) (bool, error) {
	if len(overview.Merged) > 0 {
		return true, nil
	}
	if state.list.InitializingPhase != nil {
		return false, nil
	}
	if overview.Adoption != nil {
		return overview.Adoption.Repository.Class == string(repoclass.ClassGoaGoldenPath) &&
			overview.Adoption.Repository.Source == string(repoclass.SourceCommittedTree), nil
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	insp, _, err := c.inspectAdoption(ctx)
	if err != nil {
		return false, err
	}
	return insp.Class == repoclass.ClassGoaGoldenPath &&
		insp.Source == repoclass.SourceCommittedTree, nil
}

// roleOwesErrorRecovery reports whether an errored role still owns active work
// and therefore needs user recovery. Settled assignment-bearing workers
// (builder, test_writer, skeptic with assignment=="no_work") do not owe recovery.
func roleOwesErrorRecovery(role *genhighbay.TeamRoleState) bool {
	if role.State != "error" {
		return false
	}
	switch role.Role {
	case "builder", "test_writer", "skeptic":
		return role.Assignment != "no_work"
	default:
		return true
	}
}

// projectMergedChanges projects exact landed agreements in change-list order.
func projectMergedChanges(
	records []storedChangeCard, state projectBuilds, held *genhighbay.StartedBuild,
) []*genhighbay.MergedChange {
	type integrated struct {
		revision string
		merge    *buildMerge
	}
	merged := make(map[string]integrated)
	for _, build := range state.Finished {
		if target := build.mergedTarget(); target != nil {
			for _, agreement := range target.Agreements {
				merged[agreement.ChangeID] = integrated{agreement.RequestRevision, build.Merge}
			}
		}
	}
	if held != nil && state.Current != nil {
		if observed := observedBuildMerge(held.Taking); observed != nil {
			for _, target := range state.Current.Targets {
				if target.ID != observed.TargetID {
					continue
				}
				for _, agreement := range target.Agreements {
					merged[agreement.ChangeID] = integrated{agreement.RequestRevision, observed}
				}
				break
			}
		}
	}
	result := make([]*genhighbay.MergedChange, 0, len(merged))
	for _, record := range records {
		if landing, ok := merged[record.card.ChangeID]; ok {
			if title, agreed := record.agreementSummary(landing.revision); agreed {
				result = append(result, &genhighbay.MergedChange{
					ChangeID: record.card.ChangeID, Summary: title,
					TargetID: genhighbay.BuildTargetID(landing.merge.TargetID),
					RunID:    landing.merge.RunID, Landing: landing.merge.Landing,
				})
			}
		}
	}
	return result
}

// addWorkspaceBuild puts the open build and its current passing result on the workspace.
func addWorkspaceBuild(
	overview *genhighbay.WorkspaceOverview, summary string,
	open *genhighbay.OpenBuildSummary, state *projectChanges,
) {
	held, target := state.held, state.target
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
	if passed, ok := held.Taking.AsPassed(); ok && target != nil {
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestVerdict(&genhighbay.WorkspaceVerdict{
				ChangeID: open.ChangeID, Summary: summary, RequestRevision: open.RequestRevision,
				StartedAt: open.StartedAt, RunID: passed.RunID, TargetID: target.Target.ID,
				EarlyAgreementReview: held.EarlyAgreementReview,
				WaitingEnhancement:   state.waitingEnhancement, BlockingDefectProposal: state.blockingDefect,
			}),
		})
	}
}

// appendProposalRequests invites the user to review the saved proposal once
// every open question, review check, and Design update on it is ready for
// Agreement. Unanswered questions remain actionable while the team repairs defects.
func (c *ControlPlane) appendProposalRequests(
	ctx context.Context,
	state *projectChanges,
	overview *genhighbay.WorkspaceOverview,
	record storedChangeCard,
) error {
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
	if hasOpenQuestion || record.designUpdateAgreementBlocker() != nil {
		return nil
	}
	var opState string
	if isActiveWorkspaceProposal(state.records, record.owner, card.ChangeID) {
		opState = state.storyRefreshState
	}
	if opState == storyRefreshStateRunning || opState == storyRefreshStateFailed {
		return nil
	}
	if revision.systemEval != nil {
		refreshState, diagnostics := effectiveProposalRefreshState(revision.systemEval, revision.designCommit != "", "", "")
		c.mu.RLock()
		baseline, err := c.studioAgreementBaseline(ctx, record, revision, record.proposed != nil)
		c.mu.RUnlock()
		if err != nil {
			return err
		}
		serviceChanges, err := c.agreementServiceChanges(ctx, baseline, revision)
		if err != nil {
			return err
		}
		readiness := computeStudioAgreementReadiness(
			revision, baseline.evaluation, serviceChanges, refreshState, diagnostics, revision.skepticStatus, nil,
		)
		if readiness.State == "blocked" {
			return nil
		}
	}
	proposal := &genhighbay.WorkspaceProposal{ChangeID: card.ChangeID, Summary: card.Summary, RequestRevision: card.RequestRevision}
	overview.ReadyProposals = append(overview.ReadyProposals, proposal)
	if record.deferredProposalRevision != card.RequestRevision {
		overview.Waiting = append(overview.Waiting, &genhighbay.WorkspaceAttention{
			Request: genhighbay.NewWorkspaceRequestProposal(proposal),
		})
	}
	return nil
}
