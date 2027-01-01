// This file advances the real agreement and Build workflows used by both
// worker scenarios. Every action uses the owner's generated API.
package uxplayer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayhttp "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/goadesign/highbay/internal/testchange"
)

const (
	// libraryChange is the request the scripted library build agrees.
	libraryChange = "Show reservation availability in the catalog and the member's loans."
	// availabilityFlowTitle names each library service's second flow, the one
	// fixture revisions replace.
	availabilityFlowTitle = "See whether a book is available to reserve"
)

// prepareBuild verifies the opening repository, records a reviewed agreement,
// and starts the build using the same user operation as the page.
func prepareBuild(ctx context.Context, ws *workspace) error {
	if _, err := ws.startFirstUseDesign(ctx, libraryChange, true); err != nil {
		return err
	}
	folder, err := ws.draftFolder(ctx)
	if err != nil {
		return err
	}
	if err := ws.editLibraryDraft(folder); err != nil {
		return err
	}
	draft, err := ws.refresh(ctx)
	if err != nil {
		return err
	}
	proposal, err := ws.proposeLibraryChange(ctx, draft, libraryChange)
	if err != nil {
		return err
	}
	if err := ws.reviewProposal(ctx, proposal.ChangeID, proposal.RequestRevision, false); err != nil {
		return fmt.Errorf("review library design: %w", err)
	}
	shown, err := invoke[genhighbay.StudioSnapshot](ctx, ws.user.GetStudioSnapshot(),
		&genhighbay.GetStudioSnapshotPayload{
			ChangeID: &proposal.ChangeID, RequestRevision: &proposal.RequestRevision,
		})
	if err != nil {
		return fmt.Errorf("read library proposal: %w", err)
	}
	if shown.Agreement == nil {
		return errors.New("the library proposal does not show what agreeing saves")
	}
	agreement, err := invoke[genhighbay.ChangeCard](ctx, ws.user.ConfirmIntent(),
		&genhighbay.ConfirmIntentPayload{
			ChangeID: proposal.ChangeID, RequestRevision: proposal.RequestRevision,
			ReviewedPredecessors: proposal.BasedOn,
			ReviewedChoices:      shown.Agreement.Review.Choices,
			ReviewedRemovals:     shown.Agreement.Review.Removals,
			Answers:              map[string]string{}, Examples: proposal.Examples,
		})
	if err != nil {
		return fmt.Errorf("agree library design: %w", err)
	}
	ws.run.changeID = agreement.ChangeID
	_, err = invoke[genhighbay.BuildTargetProgress](ctx, ws.user.AddToBuild(), &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: agreement.ChangeID, RequestRevision: agreement.RequestRevision}},
		Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	})
	if err != nil {
		return fmt.Errorf("start library build: %w", err)
	}
	if err := ws.awaitWorkspace(ctx, ws.readyWorkers); err != nil {
		return fmt.Errorf("wait for library workers: %w", err)
	}
	// The Architect finished proposing the agreed design before Build opened,
	// so any managed Architect terminal launched by Start is now idle.
	if _, ok := ws.team.Terminal(ws.guideHandle); ok {
		if err := ws.setTerminalStatus(ws.guideHandle, "idle"); err != nil {
			return err
		}
		if err := ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
			for _, role := range view.Team.Roles {
				if role.Handle == ws.guideHandle && (role.State == "starting" || role.State == "working") {
					return false
				}
			}
			return true
		}); err != nil {
			return err
		}
	}
	ws.run.summary = "The agreed library change is in Build."
	return nil
}

// proposeLibraryChange publishes the evaluated draft as a new change.
func (ws *workspace) proposeLibraryChange(
	ctx context.Context, draft *genhighbay.StoryRefresh, summary string,
) (*genhighbay.ChangeCard, error) {
	begun, err := testchange.OpenedRequest(invoke[genhighbay.BegunChange](ctx, ws.guide.BeginChange(),
		&genhighbay.BeginChangePayload{Brief: summary}))
	if err != nil {
		return nil, fmt.Errorf("begin library change: %w", err)
	}
	// During first use (before the first change merges), each additional
	// request must also be authorized on the current commit through Start.
	brief := begun
	if begun.NextAction != nil && begun.NextAction.Actor == "person" {
		if err := ws.startSavedBrief(ctx, begun.ChangeID, true); err != nil {
			return nil, err
		}
		brief, err = invoke[genhighbay.ArchitectBrief](ctx, ws.guide.GetBrief(),
			&genhighbay.GetBriefPayload{ChangeID: begun.ChangeID})
		if err != nil {
			return nil, fmt.Errorf("read library brief %s: %w", begun.ChangeID, err)
		}
	}
	proposal, err := testchange.OpenedDesignCard(invoke[genhighbay.SavedDesign](ctx, ws.guide.ProposeChange(),
		&genhighbay.ProposeChangePayload{
			ChangeID: begun.ChangeID, StoryRefreshOpID: draft.OpID, OutcomesRevision: brief.Revision,
			Analysis: &genhighbay.CP1Analysis{
				Summary: summary, Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
				Examples:           []*genhighbay.CP1AnalysisExample{},
				PreservedBehaviors: []string{"Members can still search the catalog."},
			},
		}))
	if err != nil {
		return nil, fmt.Errorf("propose library change: %w", err)
	}
	return proposal, nil
}

// reviewProposal reads and reports on the exact proposal as its Skeptic.
// With withFindings it also records one checked finding and one dissent
// the Architect keeps as designed, both aimed at flows in the snapshot it
// just read, so a scenario can show the recorded review on the page.
func (ws *workspace) reviewProposal(ctx context.Context, changeID, revision string, withFindings bool) error {
	var handle string
	if err := ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		for _, role := range view.Team.Roles {
			if role.Role == "skeptic" && role.HasTerminal {
				handle = role.Handle
				return true
			}
		}
		return false
	}); err != nil {
		return err
	}
	api, err := ws.managedAgentClient(handle)
	if err != nil {
		return err
	}
	if err := ws.setTerminalStatus(handle, "working"); err != nil {
		return err
	}
	assignment, err := invoke[genhighbay.SkepticAssignmentOutcome](ctx, api.GetSkepticAssignment(), nil)
	if err != nil {
		return err
	}
	review, owed := assignment.Work.AsReviewOwed()
	if !owed || review.ChangeID != changeID || review.ReviewedRevision != revision {
		return errors.New("the Skeptic did not receive a review of the proposed revision")
	}
	snapshot, err := invoke[genhighbay.StudioSnapshot](ctx, api.GetStudioSnapshot(),
		&genhighbay.GetStudioSnapshotPayload{
			ChangeID: &changeID, RequestRevision: &revision,
		})
	if err != nil {
		return err
	}
	findings := []*genhighbay.ReportedSkepticFinding{}
	if withFindings {
		var targets []string
		for _, flow := range snapshot.Flows {
			if flow != nil && flow.Key != "" {
				targets = append(targets, flow.Key)
			}
		}
		if len(targets) == 0 {
			return errors.New("the reviewed proposal has no flow a finding can target")
		}
		dissentTarget := targets[0]
		if len(targets) > 1 {
			dissentTarget = targets[1]
		}
		findings = []*genhighbay.ReportedSkepticFinding{
			{
				TargetKey: targets[0], Kind: "reviewed",
				Title:       "Unclaimed reservations expire",
				SkepticView: "Checked the expiry path: a reservation nobody collects returns its copy to the catalog after three days, so another member can borrow it.",
			},
			{
				TargetKey: dissentTarget, Kind: "dissent",
				Title:       "Staff approval for every reservation",
				SkepticView: "Requiring staff to approve each reservation would slow the desk down, but it would also stop members holding books they never collect.",
			},
		}
	}
	if _, err := api.SubmitDesignReview()(ctx, &genhighbay.SubmitDesignReviewPayload{
		ChangeID: changeID, ReviewedRevision: revision, ReviewID: review.ReviewID,
		Findings: findings, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	}); err != nil {
		return err
	}
	if withFindings {
		cardDetail, err := invoke[genhighbay.ChangeDetail](ctx, ws.user.GetChange(),
			&genhighbay.GetChangePayload{ChangeID: changeID})
		if err != nil {
			return err
		}
		card := cardDetail.Card
		var dissentID string
		for _, finding := range card.SkepticFindings {
			if finding.Title == "Staff approval for every reservation" {
				dissentID = finding.ID
			}
		}
		if dissentID == "" {
			return errors.New("the recorded dissent is missing from the saved proposal")
		}
		if _, err := invoke[genhighbay.SkepticFinding](ctx, ws.guide.RecordDissentResponse(),
			&genhighbay.RecordDissentResponsePayload{
				ChangeID: changeID, RequestRevision: revision, FindingID: dissentID,
				Reason: "Reservations expire on their own after three days, so staff approval would only delay the desk without changing who can hold a book.",
			}); err != nil {
			return err
		}
	}
	if err := ws.setTerminalStatus(handle, "idle"); err != nil {
		return err
	}
	message := "I reviewed the reservation design and found no issues that need a change."
	if withFindings {
		message = "I reviewed the reservation design and recorded two findings for the Architect."
	}
	_, _, err = ws.postAndObserve(ctx, handle, message)
	return err
}

// reportTesterBeforeBuilder gives the open Activity panel one real checklist
// before the Builder starts a turn.
func reportTesterBeforeBuilder(ctx context.Context, ws *workspace) error {
	return reportActivityWorkerFirst(ctx, ws, "test_writer", "The Tester reported a checklist before the Builder starts.")
}

// reportTesterWithOtherActivity gives the reader a later Activity subject while
// the Tester is the only agent working on the active build.
func reportTesterWithOtherActivity(ctx context.Context, ws *workspace) error {
	if err := reportTesterBeforeBuilder(ctx, ws); err != nil {
		return fmt.Errorf("observe the Tester's first report: %w", err)
	}
	return reportOtherDesignActivity(ctx, ws)
}

// reportOtherDesignActivity adds the Architect on the saved change while the
// panel remains open on the Tester's existing Build work.
func reportOtherDesignActivity(ctx context.Context, ws *workspace) error {
	if err := startArchitect(ctx, ws); err != nil {
		return fmt.Errorf("start the Architect for the design group: %w", err)
	}
	if err := ws.setTerminalStatus(ws.guideHandle, "working"); err != nil {
		return err
	}
	if _, err := ws.guide.ReportProgress()(ctx, &genhighbay.ReportProgressPayload{
		ChangeID: &ws.run.changeID, Stage: "designing",
		Headline: "Reviewing pickup questions for the next design revision.",
		Steps:    []*genhighbay.ProgressStep{},
	}); err != nil {
		return fmt.Errorf("report work on the design: %w", err)
	}
	ws.run.summary = "The Tester is working on the build while the Architect looks at the design."
	if err := ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.Activity, func(group *genhighbay.WorkspaceActivity) bool {
			change, ok := group.Subject.AsChange()
			if !ok || string(change) != ws.run.changeID {
				return false
			}
			return slices.ContainsFunc(group.Work, func(work *genhighbay.WorkspaceActivityWork) bool {
				agent, ok := work.Actor.AsAgent()
				if !ok || agent.Handle != ws.guideHandle {
					return false
				}
				current, ok := agent.State.AsCurrent()
				return ok && current.Status == "working"
			})
		})
	}); err != nil {
		return fmt.Errorf("observe the separate design group: %w", err)
	}
	return nil
}

// reportBuilderBeforeTester gives Activity one Builder checklist before the
// Tester starts below it.
func reportBuilderBeforeTester(ctx context.Context, ws *workspace) error {
	return reportActivityWorkerFirst(ctx, ws, "builder", "The Builder reported a checklist before the Tester starts.")
}

// reportActivityWorkerFirst leaves the other worker idle until the browser
// opens Activity over the first checklist.
func reportActivityWorkerFirst(ctx context.Context, ws *workspace, first, summary string) error {
	if err := ws.readAssignments(ctx); err != nil {
		return err
	}
	for _, worker := range ws.run.workers {
		if worker.role == first {
			if err := ws.progress(ctx, worker, 1); err != nil {
				return err
			}
		} else if err := ws.setTerminalStatus(worker.handle, "idle"); err != nil {
			return err
		}
	}
	ws.run.summary = summary
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		reported, othersIdle := false, true
		for _, role := range view.Team.Roles {
			switch {
			case role.Role == first:
				reported = role.Progress != nil
			case role.Role == "builder" || role.Role == "test_writer":
				othersIdle = othersIdle && role.State == "waiting" && role.Progress == nil
			}
		}
		return reported && othersIdle
	})
}

// reportTesterJoiningActivity reports the new checklist beneath the Builder.
func reportTesterJoiningActivity(ctx context.Context, ws *workspace) error {
	if err := ws.setWorkerStatus("working"); err != nil {
		return err
	}
	for _, worker := range ws.run.workers {
		if worker.role == "test_writer" {
			if err := ws.progress(ctx, worker, 1); err != nil {
				return err
			}
		}
	}
	ws.run.summary = "The Tester starts below the Builder's checklist."
	return ws.awaitWorkspace(ctx, ws.progressVisible)
}

// reportTesterNextActivityStep advances only the Tester while both roles work.
func reportTesterNextActivityStep(ctx context.Context, ws *workspace) error {
	for _, worker := range ws.run.workers {
		if worker.role != "test_writer" {
			continue
		}
		if err := ws.progress(ctx, worker, 2); err != nil {
			return err
		}
		ws.run.summary = "The Tester reported another step while the Builder kept working."
		return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
			return slices.ContainsFunc(view.Team.Roles, func(role *genhighbay.TeamRoleState) bool {
				return role.Handle == worker.handle && role.State == "working" && role.Progress != nil &&
					len(role.Progress.Steps) == 6 && role.Progress.Steps[2].Status == "in_progress"
			})
		})
	}
	return errors.New("no Tester is available for the Activity update fixture")
}

// reportBuilderFailure publishes a real recovery request for the new Builder row.
func reportBuilderFailure(ctx context.Context, ws *workspace) error {
	for _, worker := range ws.run.workers {
		if worker.role != "builder" {
			continue
		}
		if err := ws.setTerminalStatus(worker.handle, "error"); err != nil {
			return err
		}
		ws.run.summary = "Needs you offers to open the stopped Builder's activity."
		return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
			return slices.ContainsFunc(view.Waiting, func(item *genhighbay.WorkspaceAttention) bool {
				request, ok := item.Request.AsAgent()
				return ok && request.Handle == worker.handle && request.Kind == "error"
			})
		})
	}
	return errors.New("no Builder is available for the Activity recovery fixture")
}

// reportBuilderJoiningActivity publishes the Builder checklist in the
// expanded panel while the Tester's checklist remains visible.
func reportBuilderJoiningActivity(ctx context.Context, ws *workspace) error {
	if err := reportWorkerProgress(ctx, ws); err != nil {
		return err
	}
	return ws.setWorkerStatus("working")
}

// reportBuilderNeedsInput changes a working Builder's attention state while
// the reader stays on the Tester's action in the expanded panel.
func reportBuilderNeedsInput(ctx context.Context, ws *workspace) error {
	if err := ws.setTerminalStatus(ws.guideHandle, "idle"); err != nil {
		return err
	}
	for _, worker := range ws.run.workers {
		if worker.role != "builder" {
			continue
		}
		if err := ws.setTerminalStatus(worker.handle, "blocked"); err != nil {
			return err
		}
		ws.run.summary = "The Builder now needs input from the person."
		return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
			return slices.ContainsFunc(view.Waiting, func(item *genhighbay.WorkspaceAttention) bool {
				request, ok := item.Request.AsAgent()
				return ok && request.Handle == worker.handle && request.Kind == "unknown"
			})
		})
	}
	return errors.New("no Builder is available to request input")
}

// reportWorkerProgress records two independent workers' six-step plans.
func reportWorkerProgress(ctx context.Context, ws *workspace) error {
	if err := ws.readAssignments(ctx); err != nil {
		return err
	}
	for _, worker := range ws.run.workers {
		if err := ws.progress(ctx, worker, 1); err != nil {
			return err
		}
	}
	ws.run.summary = "Builder and Tester have reported six-step checklists."
	return ws.awaitWorkspace(ctx, ws.progressVisible)
}

// pauseWorkerTurns publishes a non-working turn between reports. It does not
// pause the build itself or discard the scripted agents' current assignments.
func pauseWorkerTurns(ctx context.Context, ws *workspace) error {
	if err := ws.setWorkerStatus("idle"); err != nil {
		return err
	}
	ws.run.summary = "The workers are idle between turns on the same assignments."
	return ws.awaitWorkspace(ctx, workersBetweenTurns)
}

// resumeWorkerTurns reports five completed steps on the same assignments.
func resumeWorkerTurns(ctx context.Context, ws *workspace) error {
	if err := ws.setWorkerStatus("working"); err != nil {
		return err
	}
	for _, worker := range ws.run.workers {
		if err := ws.progress(ctx, worker, 5); err != nil {
			return err
		}
	}
	ws.run.summary = "The same workers resumed and reported five completed steps."
	return ws.awaitWorkspace(ctx, ws.progressVisible)
}

// finishWorkerTurns completes the checklist and checks the actual service
// slices. The verification scenario exercises tests and approval separately.
func finishWorkerTurns(ctx context.Context, ws *workspace) error {
	for _, worker := range ws.run.workers {
		if worker.role == "test_writer" {
			if err := ws.progress(ctx, worker, 6); err != nil {
				return err
			}
		}
	}
	if err := checkInitialServices(ctx, ws); err != nil {
		return err
	}
	if err := ws.setWorkerStatus("idle"); err != nil {
		return err
	}
	ws.run.summary = "Both service slices passed their fixture checks."
	return ws.awaitWorkspace(ctx, workersBetweenTurns)
}

// proposePickupUpdate gives the person an update to keep and then discard.
func proposePickupUpdate(ctx context.Context, ws *workspace) error {
	return proposeBuildUpdate(ctx, ws, "Explain where members collect a reservation")
}

// proposeAdditionalBuildChange adds an independent, ready proposal while the
// first update is kept, so both cards can be read on the same Build.
func proposeAdditionalBuildChange(ctx context.Context, ws *workspace) error {
	const summary = "Show which titles are available at the current branch"
	draft, err := ws.refreshLibraryFlowTitle(ctx, "catalog", summary)
	if err != nil {
		return err
	}
	proposal, err := ws.proposeLibraryChange(ctx, draft, summary)
	if err != nil {
		return err
	}
	if err := ws.reviewProposal(ctx, proposal.ChangeID, proposal.RequestRevision, false); err != nil {
		return err
	}
	ws.run.summary = summary
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.ReadyProposals, func(ready *genhighbay.WorkspaceProposal) bool {
			return ready.ChangeID == proposal.ChangeID && ready.RequestRevision == proposal.RequestRevision
		})
	})
}

// proposeExpiryUpdate gives the person another update to agree for the next build.
func proposeExpiryUpdate(ctx context.Context, ws *workspace) error {
	return proposeBuildUpdate(ctx, ws, "Explain when unclaimed reservations expire")
}

// proposeBuildQuestion publishes questions for the same change as the active build.
func proposeBuildQuestion(ctx context.Context, ws *workspace) error {
	cardDetail, err := invoke[genhighbay.ChangeDetail](ctx, ws.user.GetChange(),
		&genhighbay.GetChangePayload{ChangeID: ws.run.changeID})
	if err != nil {
		return err
	}
	card := cardDetail.Card
	draft, err := ws.prepareReservationQuestions(ctx)
	if err != nil {
		return err
	}
	if err := reviseReservationProposal(ctx, ws, card, card.RequestRevision, nil, draft.OpID,
		"Ask how long to hold unclaimed reservations."); err != nil {
		return err
	}
	ws.run.summary = "The current build continues while the owner has an open design question."
	return nil
}

// proposeBuildUpdate evaluates and reviews a replacement beside the active agreement.
func proposeBuildUpdate(ctx context.Context, ws *workspace, summary string) error {
	cardDetail, err := invoke[genhighbay.ChangeDetail](ctx, ws.user.GetChange(),
		&genhighbay.GetChangePayload{ChangeID: ws.run.changeID})
	if err != nil {
		return err
	}
	card := cardDetail.Card
	draft, err := ws.refreshLibraryFlowTitle(ctx, "loans", summary)
	if err != nil {
		return err
	}
	updated, err := testchange.OpenedDesignCard(invoke[genhighbay.SavedDesign](ctx, ws.guide.ReviseChange(), &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
		RevisionNote: summary, StoryRefreshOpID: draft.OpID,
		Analysis: &genhighbay.CP1RevisionAnalysis{
			Summary: summary, QuestionEdits: []*genhighbay.AmbiguityEdit{},
			Examples: []*genhighbay.CP1RevisionAnalysisExample{}, RemovedExampleIds: []string{},
			PreservedBehaviors: []string{"Members can still search the catalog."},
		},
	}))
	if err != nil {
		return err
	}
	if updated.ProposedRevision == nil {
		return errors.New("the build update did not produce a replacement proposal")
	}
	revision := updated.ProposedRevision.RequestRevision
	if err := ws.reviewProposal(ctx, card.ChangeID, revision, false); err != nil {
		return err
	}
	overview, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(overview.ReadyProposals, func(proposal *genhighbay.WorkspaceProposal) bool {
		return proposal.ChangeID == card.ChangeID && proposal.RequestRevision == revision
	}) {
		snapshot, err := invoke[genhighbay.StudioSnapshot](ctx, ws.user.GetStudioSnapshot(),
			&genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID, RequestRevision: &revision})
		if err != nil {
			return err
		}
		var reasons []string
		for _, blocker := range snapshot.Agreement.Blockers {
			reasons = append(reasons, blocker.Kind+": "+blocker.Message)
		}
		return fmt.Errorf("the build update is not ready for review: %s", strings.Join(reasons, ", "))
	}
	ws.run.summary = summary
	return nil
}

// refreshLibraryFlowTitle evaluates a library draft with one revised flow.
func (ws *workspace) refreshLibraryFlowTitle(ctx context.Context, service, title string) (*genhighbay.StoryRefresh, error) {
	folder, err := ws.draftFolder(ctx)
	if err != nil {
		return nil, err
	}
	if err := ws.editLibraryDraft(folder); err != nil {
		return nil, err
	}
	if err := replaceAvailabilityFlow(folder, service, flowSource(service, 1, title, false, true)); err != nil {
		return nil, err
	}
	return ws.refresh(ctx)
}

// passBaseline runs the baseline check for the current commit and waits for
// that check's own result, which must pass. The tests run alone: the
// dependency and service boundary checks wait for the person's Start, which
// the scenario takes next.
func (ws *workspace) passBaseline(ctx context.Context) error {
	view, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
	if err != nil {
		return err
	}
	if view.Adoption == nil || view.Adoption.NextAction == "send_request" {
		return nil
	}
	if view.Adoption.Repository == nil || view.Adoption.Repository.Commit == nil {
		return errors.New("the library needs a committed repository for its baseline")
	}
	result, err := invoke[genhighbay.BaselineCheck](ctx, ws.user.RunBaselineCheck(),
		&genhighbay.RunBaselineCheckPayload{Commit: *view.Adoption.Repository.Commit})
	if err != nil {
		return fmt.Errorf("start baseline check: %w", err)
	}
	if err := ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return view.Adoption != nil && view.Adoption.Baseline != nil &&
			view.Adoption.Baseline.OpID == result.OpID && view.Adoption.Baseline.State != "running"
	}); err != nil {
		return err
	}
	view, err = invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
	if err != nil {
		return err
	}
	if view.Adoption.Baseline.State != "passed" {
		return fmt.Errorf("fixture baseline ended %s: %s", view.Adoption.Baseline.State, textOrEmpty(view.Adoption.Baseline.Message))
	}
	return nil
}

// draftFolder opens the Architect's draft through UpdateDraft without evaluating
// it. The caller names the exact files it expects from a saved Design update, in
// path order. A scenario fails if the draft imports other files or needs a merge
// or correction.
func (ws *workspace) draftFolder(ctx context.Context, expectedTaken ...string) (string, error) {
	result, err := invoke[genhighbay.DraftUpdateResult](ctx, ws.guide.UpdateDraft(), nil)
	if err != nil {
		return "", err
	}
	if len(result.ToCorrect) > 0 {
		first := result.ToCorrect[0]
		return "", fmt.Errorf("draft update needs a correction in %s (%s): %s", first.Folder, first.Path, first.Problem)
	}
	if !slices.Equal(result.Taken, expectedTaken) || len(result.Merged) > 0 {
		return "", fmt.Errorf("draft update took %v and merged %v. Expected only %v to be taken", result.Taken, result.Merged, expectedTaken)
	}
	if result.DraftFolder == "" {
		return "", errors.New("draft update did not return a draft folder")
	}
	return result.DraftFolder, nil
}

// refresh waits for Highbay's own evaluation of the checked-in or draft design.
func (ws *workspace) refresh(ctx context.Context) (*genhighbay.StoryRefresh, error) {
	value, err := invoke[genhighbay.StoryRefresh](ctx, ws.guide.RefreshStory(), nil)
	if err != nil {
		return nil, err
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for value.State == "running" {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
			value, err = invoke[genhighbay.StoryRefresh](ctx, ws.guide.GetStoryRefresh(), nil)
			if err != nil {
				return nil, err
			}
		}
	}
	if value.State != "succeeded" {
		return nil, fmt.Errorf("story refresh %s: %s", value.State, textOrEmpty(value.Diagnostic))
	}
	return value, nil
}

// editLibraryDraft writes the two contracts and new flows in the guide's
// private draft. The main repository stays at its committed design.
func (ws *workspace) editLibraryDraft(folder string) error {
	for _, service := range libraryServices(ws.run.name) {
		file := filepath.Join(folder, "services", service, "design", "design.go")
		if err := os.WriteFile(file, []byte(serviceSource(service, true)), 0o600); err != nil {
			return err
		}
	}
	stories := "package stories\nimport . \"github.com/goadesign/highbay/story/dsl\"\n"
	for i, service := range libraryServices(ws.run.name) {
		stories += fmt.Sprintf("var _ = Story(%q, func(){\nActor(%q, \"Member\")\nArea(%q, %q, func(){ InContainer(%q) })\n",
			[]string{"Catalog discovery", "Member loans", "Member notices"}[i], service+"_member", service+"_area", service+" work", service)
		if i == 0 {
			stories += flowSource(service, 0, "Search the catalog", false, true)
		}
		stories += flowSource(service, 1, availabilityFlowTitle, false, true) + "})\n"
	}
	return os.WriteFile(filepath.Join(folder, "design", "stories", "story.go"), []byte(stories), 0o600)
}

// replaceAvailabilityFlow swaps one service's availability flow, as
// editLibraryDraft wrote it, for flow in the draft Story. It fails when the
// draft no longer holds that flow, so a fixture edit cannot silently miss.
func replaceAvailabilityFlow(folder, service, flow string) error {
	story := filepath.Join(folder, "design", "stories", "story.go")
	words, err := os.ReadFile(story)
	if err != nil {
		return err
	}
	current := flowSource(service, 1, availabilityFlowTitle, false, true)
	if !strings.Contains(string(words), current) {
		return fmt.Errorf("the fixture has no %s availability flow to revise", service)
	}
	return os.WriteFile(story, []byte(strings.Replace(string(words), current, flow, 1)), 0o600)
}

// scriptedWorker pins the exact role and working copy assigned by Highbay.
type scriptedWorker struct {
	handle   string
	role     string
	service  string
	folder   string
	revision string
	api      *genhighbayhttp.Client
}

// readBuilderMaterial joins the scripted worker's current assignment. The
// script uses it only for phases where this Builder is expected to act.
func (worker scriptedWorker) readBuilderMaterial(ctx context.Context) (*genhighbay.BuilderAssignment, error) {
	out, err := invoke[genhighbay.BuilderAssignmentOutcome](ctx, worker.api.GetBuilderAssignment(), nil)
	if err != nil {
		return nil, err
	}
	if assigned, ok := out.Work.AsAssigned(); ok {
		return assigned.Assignment, nil
	}
	if repair, ok := out.Work.AsRepair(); ok {
		return repair.Assignment, nil
	}
	return nil, fmt.Errorf("Builder %s received %q work when the script expected an assignment", worker.handle, out.Work.Kind())
}

// readAssignments uses the role credentials to reopen every assigned copy.
func (ws *workspace) readAssignments(ctx context.Context) error {
	view, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
	if err != nil {
		return err
	}
	var workers []scriptedWorker
	for _, role := range view.Team.Roles {
		if role.Role != "builder" && role.Role != "test_writer" {
			continue
		}
		api, err := ws.managedAgentClient(role.Handle)
		if err != nil {
			return err
		}
		worker := scriptedWorker{handle: role.Handle, role: role.Role, api: api}
		if role.Role == "builder" {
			assign, err := worker.readBuilderMaterial(ctx)
			if err != nil {
				return err
			}
			worker.folder, worker.revision, worker.service = assign.WorkingFolder, assign.RequestRevision, textOrEmpty(assign.ServiceKey)
		} else {
			outcome, err := invoke[genhighbay.TestWriterAssignmentOutcome](ctx, api.GetTestWriterAssignment(), nil)
			if err != nil {
				return err
			}
			assigned, ok := outcome.Work.AsAssigned()
			if !ok {
				return fmt.Errorf("the tester's assignment read returned %q work, want assigned work", outcome.Work.Kind())
			}
			worker.folder, worker.revision = assigned.Assignment.WorkingFolder, assigned.Assignment.RequestRevision
		}
		workers = append(workers, worker)
	}
	if want := ws.builderCount() + 1; len(workers) != want {
		return fmt.Errorf("the library build has %d workers, want %d including Tester", len(workers), want)
	}
	ws.run.workers = workers
	return ws.setWorkerStatus("working")
}

// setWorkerStatus reports the same state for each current fixture worker.
func (ws *workspace) setWorkerStatus(state string) error {
	for _, worker := range ws.run.workers {
		if err := ws.setTerminalStatus(worker.handle, state); err != nil {
			return err
		}
	}
	return nil
}

// setTerminalStatus reports a turn transition for the participant's live terminal.
func (ws *workspace) setTerminalStatus(handle, state string) error {
	term, ok := ws.team.Terminal(handle)
	if !ok {
		return fmt.Errorf("no live terminal for %s", handle)
	}
	return ws.team.SetStatus(term.Address, state)
}

// workersBetweenTurns waits until no fixture Builder or Tester reports work.
func workersBetweenTurns(view *genhighbay.WorkspaceOverview) bool {
	for _, role := range view.Team.Roles {
		if (role.Role == "builder" || role.Role == "test_writer") && role.State == "working" {
			return false
		}
	}
	return true
}

// progress reports one six-step checklist through the agent's own credential.
func (ws *workspace) progress(ctx context.Context, worker scriptedWorker, done int) error {
	stage, headline := "building", "Implementing the agreed reservation behavior."
	items := []string{"Read the agreed design", "Open the service contract", "Implement reservation status",
		"Check how status is displayed", "Run the service checks", "Report the checked change"}
	if ws.run.failedRun != "" {
		stage, headline = "fixing", "Correcting availability shown to library members."
		items = []string{"Read the failed verification result", "Find what changes the displayed status",
			"Correct the reservation status", "Check what the member sees", "Run the service checks",
			"Report the checked repair"}
	}
	if worker.role == "test_writer" {
		stage, headline = "testing", "Checking what library members see."
		items = []string{"Read the acceptance examples", "Prepare a library record", "Check availability in the catalog",
			"Check availability in loans", "Run the acceptance tests", "Report test coverage"}
	}
	steps := make([]*genhighbay.ProgressStep, len(items))
	for i, title := range items {
		status := "pending"
		switch {
		case i < done:
			status = "done"
		case i == done:
			status = "in_progress"
		}
		steps[i] = &genhighbay.ProgressStep{Title: title, Status: status}
	}
	_, err := worker.api.ReportProgress()(ctx, &genhighbay.ReportProgressPayload{
		ChangeID: &ws.run.changeID, Stage: stage, Headline: headline, Steps: steps,
	})
	return err
}

// readyWorkers selects the actual Build screen with all three roles present.
func (ws *workspace) readyWorkers(view *genhighbay.WorkspaceOverview) bool {
	if view.OpenBuild == nil || view.OpenBuild.TargetProgress == nil {
		return false
	}
	if view.OpenBuild.TargetProgress.Setup.Progress.Kind() != genhighbay.BuildSetupStateKindReady {
		return false
	}
	count := 0
	for _, role := range view.Team.Roles {
		if (role.Role == "builder" || role.Role == "test_writer") && role.HasTerminal {
			count++
		}
	}
	return count == ws.builderCount()+1
}

// progressVisible waits for the released UI's observer to publish all checklists.
func (ws *workspace) progressVisible(view *genhighbay.WorkspaceOverview) bool {
	builders := 0
	tester := false
	for _, role := range view.Team.Roles {
		if role.Progress == nil || len(role.Progress.Steps) != 6 {
			continue
		}
		switch role.Role {
		case "builder":
			builders++
		case "test_writer":
			tester = true
		}
	}
	return builders == ws.builderCount() && tester
}

// textOrEmpty is for optional diagnostics from real generated API values.
func textOrEmpty(text *string) string {
	if text == nil {
		return ""
	}
	return strings.TrimSpace(*text)
}

// builderCount is the expected fixture role count across the product's unified
// two-service and parallel three-service paths.
func (ws *workspace) builderCount() int {
	services := len(libraryServices(ws.run.name))
	if services == 2 {
		return 1
	}
	return services
}
