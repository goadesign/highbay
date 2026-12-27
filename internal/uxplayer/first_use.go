// This file verifies Highbay's first-use pre-Start gate and authorizes design
// on the checkout commit through StartSavedRepositoryBrief before scenarios
// evaluate or build a first-use repository.
package uxplayer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// startCheckSteps are the workspace steps between a request's Start and the
// settled result of the checks it authorizes. The Start's worker begins them
// after its reply, so the step that offered the Start can still show; before
// the person's Start in the browser, the same steps wait for that click.
var startCheckSteps = []genhighbay.WorkspaceNextAction{
	"check_design_dependencies", "checking_design_dependencies",
	"prepare_service_imports", "checking_service_imports",
}

// requirePersonStartAction verifies that a brief next action hands off to the
// person before first-use design runs on the current commit.
func requirePersonStartAction(
	next *genhighbay.BriefNextActionOutcome, nextAction genhighbay.WorkspaceNextAction, label string,
) error {
	if next == nil || next.Actor != "person" {
		return fmt.Errorf("%s: expected person next action before Start, got %+v", label, next)
	}
	if nextAction == "send_request" {
		if next.Action.Kind() != genhighbay.BriefNextActionKindStartRequest {
			return fmt.Errorf("%s: expected start_request next action, got %+v", label, next)
		}
		return nil
	}
	if next.Action.Kind() != genhighbay.BriefNextActionKindWorkspace &&
		next.Action.Kind() != genhighbay.BriefNextActionKindStartRequest {
		return fmt.Errorf("%s: expected workspace or start_request next action before Start, got %+v", label, next)
	}
	return nil
}

// requireAwaitingStart proves that before the person starts a request on a
// first-use commit, repository-head design reads report awaiting_start without
// running evaluation and both draft operations are refused.
func (ws *workspace) requireAwaitingStart(ctx context.Context) (genhighbay.WorkspaceNextAction, error) {
	view, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
	if err != nil {
		return "", err
	}
	var nextAction genhighbay.WorkspaceNextAction
	if view.Adoption != nil {
		nextAction = view.Adoption.NextAction
	}
	snapshot, err := invoke[genhighbay.StudioSnapshot](
		ctx, ws.user.GetStudioSnapshot(), &genhighbay.GetStudioSnapshotPayload{},
	)
	if err != nil {
		return "", fmt.Errorf("read unstarted studio snapshot: %w", err)
	}
	if snapshot.RefreshState != "awaiting_start" {
		return "", fmt.Errorf("expected unstarted snapshot refresh_state awaiting_start, got %q", snapshot.RefreshState)
	}
	if len(snapshot.Flows) != 0 || len(snapshot.ServiceContracts) != 0 {
		return "", fmt.Errorf("unstarted snapshot must return no evaluated model, got %d flows and %d services",
			len(snapshot.Flows), len(snapshot.ServiceContracts))
	}
	wantRefusal := "design has not started on this commit"
	if _, err := ws.guide.UpdateDraft()(ctx, nil); err == nil || !strings.Contains(err.Error(), wantRefusal) {
		return "", fmt.Errorf("expected update_draft refusal (%q) before Start (next_action=%q), got: %v",
			wantRefusal, nextAction, err)
	}
	if _, err := ws.guide.RefreshStory()(ctx, nil); err == nil || !strings.Contains(err.Error(), wantRefusal) {
		return "", fmt.Errorf("expected refresh_story refusal (%q) before Start (next_action=%q), got: %v",
			wantRefusal, nextAction, err)
	}
	return nextAction, nil
}

// startSavedBrief authorizes first-use design for changeID on the current
// checkout commit through the same StartSavedRepositoryBrief endpoint Discover
// uses, then waits until the checks the Start authorized settle. Design must
// then be ready on the commit (designReady); without waitForReady the service
// boundary check may instead have failed, as it does for a design that does
// not compile. Any other settled step fails with startCheckFailure.
func (ws *workspace) startSavedBrief(ctx context.Context, changeID string, waitForReady bool) error {
	view, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
	if err != nil {
		return err
	}
	if view.Adoption == nil || view.Adoption.Repository == nil || view.Adoption.Repository.Commit == nil {
		return errors.New("the workspace has no committed repository to start design on")
	}
	payload := &genhighbay.StartSavedRepositoryBriefPayload{
		ChangeID: changeID,
		Progress: "start",
		Commit:   *view.Adoption.Repository.Commit,
	}
	if slices.ContainsFunc(view.Adoption.Repository.Findings, func(f *genhighbay.RepositoryFinding) bool {
		return f.Code == "no_serving_entrypoint"
	}) {
		payload.Service = genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{})
	}
	if _, err := invoke[genhighbay.SubmittedBrief](ctx, ws.user.StartSavedRepositoryBrief(), payload); err != nil {
		return fmt.Errorf("start saved repository brief %s: %w", changeID, err)
	}
	var settled *genhighbay.WorkspaceAdoption
	if err := ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		settled = view.Adoption
		return settled == nil || !slices.Contains(startCheckSteps, settled.NextAction)
	}); err != nil {
		return err
	}
	if settled == nil {
		return errors.New("the workspace reports no repository readiness after Start")
	}
	if designReady(settled.NextAction) || !waitForReady && settled.NextAction == "retry_service_imports" {
		return nil
	}
	return startCheckFailure(settled)
}

// beginStartedChange begins a change as the Architect and, while first use
// requires each request's own Start before a proposal, takes that Start as the
// person does. It returns the brief the proposal must cite.
func (ws *workspace) beginStartedChange(ctx context.Context, summary string) (*genhighbay.ArchitectBrief, error) {
	begun, err := invoke[genhighbay.BegunChange](ctx, ws.guide.BeginChange(),
		&genhighbay.BeginChangePayload{Brief: summary})
	if err != nil {
		return nil, fmt.Errorf("begin change %q: %w", summary, err)
	}
	if begun.NextAction != nil && begun.NextAction.Actor == "person" {
		if err := ws.startSavedBrief(ctx, begun.ChangeID, true); err != nil {
			return nil, err
		}
	}
	brief, err := invoke[genhighbay.ArchitectBrief](ctx, ws.guide.GetBrief(),
		&genhighbay.GetBriefPayload{ChangeID: begun.ChangeID})
	if err != nil {
		return nil, fmt.Errorf("read brief %s: %w", begun.ChangeID, err)
	}
	return brief, nil
}

// designReady mirrors the server's readiness rule (adoptionReady): no check
// remains, either because the checks passed or because a new project has
// nothing to check.
func designReady(next genhighbay.WorkspaceNextAction) bool {
	return next == "send_request" || next == "write_request"
}

// startCheckFailure explains why the checks a Start authorized settled without
// design becoming ready: the failed check's own message, or the step the
// workspace offers instead.
func startCheckFailure(adoption *genhighbay.WorkspaceAdoption) error {
	switch adoption.NextAction {
	case "retry_design_dependencies":
		return fmt.Errorf("the design dependency check failed: %s", textOrEmpty(adoption.DependencyCheck.Message))
	case "retry_service_imports":
		return fmt.Errorf("the service boundary check failed: %s", adoption.ImportCheckFailure.Message)
	default:
		return fmt.Errorf("design cannot start while the workspace offers %s", adoption.NextAction)
	}
}

// startFirstUseDesign verifies the pre-Start gate (awaiting_start, draft
// refusal, and begin_change handing off to the person), then authorizes design
// on the current commit through StartSavedRepositoryBrief.
func (ws *workspace) startFirstUseDesign(ctx context.Context, summary string, waitForReady bool) (string, error) {
	if err := ws.passBaseline(ctx); err != nil {
		return "", err
	}
	nextAction, err := ws.requireAwaitingStart(ctx)
	if err != nil {
		return "", err
	}
	begun, err := invoke[genhighbay.BegunChange](ctx, ws.guide.BeginChange(),
		&genhighbay.BeginChangePayload{Brief: summary})
	if err != nil {
		return "", fmt.Errorf("begin first-use brief: %w", err)
	}
	if err := requirePersonStartAction(begun.NextAction, nextAction, "begin_change before Start"); err != nil {
		return "", err
	}
	if err := ws.startSavedBrief(ctx, begun.ChangeID, waitForReady); err != nil {
		return "", err
	}
	if !waitForReady {
		return begun.ChangeID, nil
	}
	started, err := invoke[genhighbay.BegunChange](ctx, ws.guide.BeginChange(),
		&genhighbay.BeginChangePayload{Brief: summary})
	if err != nil {
		return "", fmt.Errorf("recheck started brief: %w", err)
	}
	if started.ChangeID != begun.ChangeID {
		return "", fmt.Errorf("started brief returned change %q, want %q", started.ChangeID, begun.ChangeID)
	}
	if started.NextAction == nil || started.NextAction.Actor != "architect" ||
		started.NextAction.Action.Kind() != genhighbay.BriefNextActionKindContinueDesign {
		return "", fmt.Errorf("begin_change after Start: expected architect continue_design, got %+v", started.NextAction)
	}
	return begun.ChangeID, nil
}
