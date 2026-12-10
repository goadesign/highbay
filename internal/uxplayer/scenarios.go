// This file gives the browser driver named milestones for attribution and
// large designs. Assertions wait for their real generated API reads.
package uxplayer

import (
	"context"
	"fmt"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

var scenarios = map[string][]step{
	"build-turn-pause": {
		{name: "agreement-ready", run: prepareBuild},
		{name: "workers-report-progress", run: reportWorkerProgress},
		{name: "workers-between-turns", run: pauseWorkerTurns},
		{name: "workers-resume", run: resumeWorkerTurns},
		{name: "workers-finish", run: finishWorkerTurns},
	},
	"verify-repair-recovery": {
		{name: "build-ready", run: prepareRepairBuild},
		{name: "builder-checked", run: checkInitialServices},
		{name: "builder-ended", run: endBuilders},
		{name: "tests-accepted", run: acceptFixtureTests},
		{name: "verification-failed", run: awaitFailedFixtureRun},
		{name: "repair-awaiting-worker", run: awaitRepairAssignment},
		{name: "repair-assignment-read", run: reopenFixtureSlices},
		{name: "repair-in-progress", run: reportRepairProgress},
		{name: "repair-workers-idle", run: pauseRepairProgress},
		{name: "verification-passed", run: checkRepairedServices},
		{name: "merged", run: observeMergedBuild},
	},

	"identity-wake-spoof": {
		{name: "architect-ready", run: startArchitect},
		{name: "question-posted", run: postArchitectQuestion},
		{name: "answer-observed", run: observeAnswer},
		{name: "architect-replaced", run: replaceArchitect},
		{name: "lookalike-posted", run: postLookalike},
	},
	"design-scale-reading": {
		{name: "project-ready", run: showDesignProject},
		{name: "design-evaluated", run: evaluateDesign},
	},
}

// startArchitect starts the managed role through the real user endpoint.
func startArchitect(ctx context.Context, ws *workspace) error {
	if _, err := ws.user.StartTeamRole()(ctx, &genhighbay.StartTeamRolePayload{Role: "guide"}); err != nil {
		return err
	}
	ws.run.summary = "Architect terminal is ready to ask a question."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.Team.Roles, func(role *genhighbay.TeamRoleState) bool {
			return role.Handle == ws.guideHandle && role.HasTerminal && role.TerminalManaged
		})
	})
}

// postArchitectQuestion sends a real project-channel entry from the fixture's
// registered Architect and waits until Highbay's browser read includes it.
func postArchitectQuestion(ctx context.Context, ws *workspace) error {
	const question = "@You Should reservations expire at closing time or after 24 hours?"
	if err := ws.postAndObserve(ctx, ws.guideHandle, question); err != nil {
		return err
	}
	ws.run.summary = "Open Needs you, then reply to the Architect in Project channel."
	return nil
}

// observeAnswer advances only after a reply by the browser leaves Highbay.
func observeAnswer(ctx context.Context, ws *workspace) error {
	var replySeq int
	for _, observation := range ws.team.Observations() {
		if observation.Kind == "user_reply" && observation.Recipient == ws.guideHandle && observation.Seq > replySeq {
			replySeq = observation.Seq
		}
	}
	if replySeq == 0 {
		return errAwaitInput
	}
	view, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
	if err != nil {
		return err
	}
	ws.team.MarkChannelRead(view.Team.Channel, ws.guideHandle, replySeq)
	ws.run.summary = "Highbay addressed the browser's reply to the registered Architect."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		for _, role := range view.Team.Roles {
			if role.Handle == ws.guideHandle && role.ChannelReadSeq != nil && *role.ChannelReadSeq >= replySeq {
				return true
			}
		}
		return false
	})
}

// replaceArchitect drives the real restart. Chorus keeps the launcher's
// terminal label even if the replacement session picks a different handle.
func replaceArchitect(ctx context.Context, ws *workspace) error {
	if _, err := ws.user.RestartTeamRole()(ctx, &genhighbay.RestartTeamRolePayload{Role: "guide"}); err != nil {
		return err
	}
	_, ok := ws.team.Terminal(ws.guideHandle)
	if !ok {
		return fmt.Errorf("the replacement Architect terminal was not started")
	}
	replacement := ws.guideHandle + "-2"
	if err := ws.postAndObserve(ctx, replacement, "@You Should the reminder name the branch library?"); err != nil {
		return err
	}
	ws.run.summary = "The replacement session posted a second question with its new handle."
	return nil
}

// postLookalike adds a separate participant's message without minting a role.
func postLookalike(ctx context.Context, ws *workspace) error {
	lookalike := ws.guideHandle + "-3"
	if err := ws.postAndObserve(ctx, lookalike, "@You Is this separate participant visible?"); err != nil {
		return err
	}
	ws.run.summary = "Project channel contains a separate participant's question."
	return nil
}

// showDesignProject starts a project with authored Go and Story declarations.
func showDesignProject(_ context.Context, ws *workspace) error {
	ws.run.summary = "Open System design to inspect the library's Go contracts and flows."
	return nil
}

// evaluateDesign loads the real repository snapshot and verifies its scale.
func evaluateDesign(ctx context.Context, ws *workspace) error {
	result, err := invoke[genhighbay.StudioSnapshot](
		ctx, ws.user.GetStudioSnapshot(), &genhighbay.GetStudioSnapshotPayload{},
	)
	if err != nil {
		return err
	}
	if len(result.Diagnostics) > 0 {
		return fmt.Errorf("evaluate fixture: %s", result.Diagnostics[0].Message)
	}
	if len(result.Flows) != 15 || len(result.ServiceContracts) != 3 {
		return fmt.Errorf("the evaluated fixture has %d flows and %d services, want 15 and 3",
			len(result.Flows), len(result.ServiceContracts))
	}
	ws.run.summary = "Three services and fifteen authored flows are ready for visual review."
	return nil
}

// postAndObserve proves that a new post reached the browser's owner snapshot.
func (ws *workspace) postAndObserve(ctx context.Context, sender, message string) error {
	view, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
	if err != nil {
		return err
	}
	ws.team.AgentMessage(view.Team.Channel, sender, message)
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.Team.RecentMessages, func(post *genhighbay.TeamMessage) bool {
			return post.Sender == sender && post.Text == message
		})
	})
}

// awaitWorkspace uses the normal versioned subscription to wait for an
// accepted transition instead of advancing on a wall-clock delay.
func (ws *workspace) awaitWorkspace(ctx context.Context, ready func(*genhighbay.WorkspaceOverview) bool) error {
	for {
		view, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
		if err != nil {
			return err
		}
		if ready(view) {
			return nil
		}
		if _, err := ws.user.WaitForChanges()(
			ctx, &genhighbay.WaitForChangesPayload{Since: view.Version},
		); err != nil {
			return err
		}
	}
}
