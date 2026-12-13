// This file gives the browser driver named milestones for attribution and
// large designs. Assertions wait for their real generated API reads.
package uxplayer

import (
	"context"
	"fmt"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

const longArchitectNotice = "@You Before we finalize the **reservation hold policy**, here is how the three library branches handle pickups right now so you can confirm whether anything needs to change.\n\n" +
	"Main Branch keeps holds on the pickup shelf for seventy-two hours after check-in, while Northside and Westview clear unclaimed holds after forty-eight hours to free limited locker capacity during weekend surges.\n\n" +
	"Nothing is blocked while we prepare the draft, so you can reply if you want one uniform window across every branch or dismiss this update if the current split still matches your plan."

// reopenArchitectScenario starts its browser after a real project-server restart.
const reopenArchitectScenario = "reopen-architect-delivery"

// reopenedBrief is saved before the predecessor shuts down.
const reopenedBrief = "Add draft reservations to the library service."

var scenarios = map[string][]step{
	"build-activity-overflow": {
		{name: "agreement-ready", run: prepareBuild},
		{name: "builder-reports-first", run: reportBuilderBeforeTester},
		{name: "tester-joins", run: reportTesterJoiningActivity},
		{name: "tester-reports-next-step", run: reportTesterNextActivityStep},
		{name: "workers-between-turns", run: pauseWorkerTurns},
	},
	"build-activity-recovery": {
		{name: "agreement-ready", run: prepareBuild},
		{name: "tester-reports-first", run: reportTesterBeforeBuilder},
		{name: "builder-recovery-needed", run: reportBuilderFailure},
		{name: "tester-and-architect-working", run: reportTesterWithOtherActivity},
		{name: "builder-recovery-during-slide", run: reportBuilderFailure},
		{name: "builder-copy-review", run: blockBuilderWorkingCopy},
		{name: "builder-copy-more-work", run: expandBuilderCopyReview},
		{name: "builder-copy-preserved", run: preserveBuilderWorkingCopy},
		{name: "builder-copy-resumed", run: readResumedBuilderCopy},
	},
	"build-turn-pause": {
		{name: "agreement-ready", run: prepareBuild},
		{name: "tester-reports-first", run: reportTesterBeforeBuilder},
		{name: "architect-reports-next", run: reportOtherDesignActivity},
		{name: "workers-report-progress", run: reportBuilderJoiningActivity},
		{name: "builder-needs-input", run: reportBuilderNeedsInput},
		{name: "workers-between-turns", run: pauseWorkerTurns},
		{name: "workers-resume", run: resumeWorkerTurns},
		{name: "workers-finish", run: finishWorkerTurns},
		{name: "first-update-ready", run: proposePickupUpdate},
		{name: "another-proposal-ready", run: proposeAdditionalBuildChange},
		{name: "second-update-ready", run: proposeExpiryUpdate},
		{name: "build-question-ready", run: proposeBuildQuestion},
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
		{name: "another-verification-accepted", run: acceptAnotherFixtureCheck},
		{name: "merged", run: observeMergedBuild},
		{name: "merged-new-brief", run: submitBriefAfterMerge},
	},

	"identity-wake-spoof": {
		{name: "architect-ready", run: startArchitect},
		{name: "long-notice-posted", run: postLongArchitectNotice},
		{name: "phone-draft-notice-posted", run: postPhoneDraftNotice},
		{name: "question-posted", run: postArchitectQuestion},
		{name: "answer-observed", run: observeAnswer},
		{name: "architect-replaced", run: replaceArchitect},
		{name: "replacement-answer-observed", run: observeAnswer},
		{name: "lookalike-posted", run: postLookalike},
		{name: "queue-scale-posted", run: postQueueScaleNotices},
		{name: "queue-follow-up-posted", run: postQueueFollowUpNotice},
		{name: "queue-terminal-request", run: postQueueTerminalRequest},
		{name: "queue-proposal-question", run: postQueueProposalQuestion},
		{name: "roster-tester-present", run: showRosterTester},
		{name: "roster-notify-builder-joins", run: showRosterBuilder},
		{name: "roster-quick-message-tester-present", run: showRosterTester},
		{name: "roster-quick-message-builder-joins", run: showRosterBuilder},
		{name: "roster-terminals-tester-present", run: showRosterTester},
		{name: "roster-terminals-builder-joins", run: showRosterBuilder},
		{name: "roster-switcher-tester-present", run: showRosterTester},
		{name: "roster-switcher-builder-joins", run: showRosterBuilder},
	},
	reopenArchitectScenario: {
		{name: "project-reopened", run: prepareReopenedArchitect},
		{name: "architect-starting", run: observeReplacementLaunch},
		{name: "reply-read", run: readReplacementReply},
	},
	"design-scale-reading": {
		{name: "project-ready", run: showDesignProject},
		{name: "design-evaluated", run: evaluateDesign},
	},
	"design-failed-eval": {
		{name: "project-ready", run: showFailedDesignProject},
		{name: "design-evaluation-failed", run: evaluateFailedDesign},
	},
	"answer-receipt": {
		{name: "brief-saved", run: saveAnswerBrief},
		{name: "skeptic-starting", run: prepareAnswerFlow},
		{name: "proposal-with-choices", run: reviewAnswerFlow},
		{name: "architect-evaluated-draft", run: evaluateDraftBeforeAnswers},
		{name: "architect-revised-proposal", run: reviseProposalBeforeAnswers},
		{name: "answers-taken", run: takeAnswerFlow},
		{name: "answers-applied", run: publishAnswerFlow},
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

// prepareReopenedArchitect saves the person's brief and the original
// Architect's question before its terminal disappears. Its live Chorus watch
// outlasts the terminal. Player replaces the project server before the browser opens.
func prepareReopenedArchitect(ctx context.Context, ws *workspace) error {
	if err := startArchitect(ctx, ws); err != nil {
		return err
	}
	submitted, err := invoke[genhighbay.SubmittedBrief](ctx, ws.user.SubmitBrief(), &genhighbay.SubmitBriefPayload{
		SubmissionKey: "3145a02a-86aa-4e4c-a6f5-1b0d0a4f04dd",
		Brief:         reopenedBrief,
		Attachments:   []*genhighbay.TeamMessageAttachment{},
	})
	if err != nil {
		return err
	}
	if _, err := ws.guide.ReportProgress()(ctx, &genhighbay.ReportProgressPayload{
		ChangeID: &submitted.ChangeID, Stage: "discovering", Headline: "Reviewing reservation expiry",
		Steps: []*genhighbay.ProgressStep{
			{Title: "Read the reservation policy", Status: "done"},
			{Title: "Compare expiry options", Status: "in_progress"},
		},
	}); err != nil {
		return err
	}
	if err := postArchitectQuestion(ctx, ws); err != nil {
		return err
	}
	if err := ws.team.SetWatching(ws.guideHandle, true); err != nil {
		return err
	}
	terminal, ok := ws.team.Terminal(ws.guideHandle)
	if !ok {
		return fmt.Errorf("the original Architect has no terminal to end")
	}
	ws.run.endedArchitect = terminal.Address
	ws.team.RemoveTerminal(terminal.Address)
	ws.run.summary = "The saved project opens with the Architect's unanswered question."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.Team.Roles, func(role *genhighbay.TeamRoleState) bool {
			return role.Handle == ws.guideHandle && !role.HasTerminal
		})
	})
}

// observeReplacementLaunch checks that the browser posted one threaded reply
// and Highbay started a new managed Architect. It then lets the one-shot
// orphan watch return without advancing the new Architect's read position.
func observeReplacementLaunch(ctx context.Context, ws *workspace) error {
	var replies int
	for _, event := range ws.team.Observations() {
		if event.Kind == "user_reply" && event.Recipient == ws.guideHandle && event.ReplyTo == ws.guideQuestion {
			replies++
		}
	}
	if replies == 0 {
		return errAwaitInput
	}
	if replies != 1 {
		return fmt.Errorf("expected one reply to the original Architect question, got %d", replies)
	}
	terminal, ok := ws.team.Terminal(ws.guideHandle)
	if !ok || terminal.Address == ws.run.endedArchitect || terminal.Labels["highbay.managed"] != "true" {
		return fmt.Errorf("one reply reached Chorus but Highbay did not start a replacement Architect")
	}
	if err := ws.team.SetWatching(ws.guideHandle, false); err != nil {
		return err
	}
	ws.run.summary = "The reply launched a replacement Architect."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.Team.Roles, func(role *genhighbay.TeamRoleState) bool {
			return role.Handle == ws.guideHandle && role.HasTerminal && role.State == "starting"
		})
	})
}

// readReplacementReply advances the terminal and read position of the new
// Architect only after Chromium has displayed the starting state.
func readReplacementReply(ctx context.Context, ws *workspace) error {
	terminal, ok := ws.team.Terminal(ws.guideHandle)
	if !ok || terminal.Address == ws.run.endedArchitect {
		return fmt.Errorf("no replacement Architect is available to read the reply")
	}
	if err := ws.team.SetStatus(terminal.Address, "idle"); err != nil {
		return err
	}
	return observeAnswer(ctx, ws)
}

// postLongArchitectNotice sends a three-paragraph (>450 char) @You update with
// inline bold Markdown so the browser can verify word-safe summaries, Arrival
// Toast wrapping, Needs you tray expansion, and silent server-owned dismissal.
func postLongArchitectNotice(ctx context.Context, ws *workspace) error {
	view, post, err := ws.postAndObserve(ctx, ws.guideHandle, longArchitectNotice)
	if err != nil {
		return err
	}
	var summary string
	found := false
	for _, request := range view.Waiting {
		agent, ok := request.Request.AsAgent()
		if ok && agent.Message != nil &&
			agent.Message.Channel == post.Target &&
			agent.Message.Seq == post.Seq &&
			agent.Message.SentAtMs == post.SentAtMs {
			summary = agent.Summary
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("expected long notice in Needs you")
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(summary)), "@you") {
		return fmt.Errorf("long notice summary kept redundant @You prefix: %q", summary)
	}
	if trimmed, cut := strings.CutSuffix(summary, "…"); cut {
		collapsed := strings.Join(strings.Fields(strings.TrimPrefix(longArchitectNotice, "@You ")), " ")
		if !strings.HasPrefix(collapsed, trimmed+" ") {
			return fmt.Errorf("long notice summary cut mid-word: %q", summary)
		}
	}
	ws.guideQuestion = post.Seq
	ws.run.summary = "Review the three-paragraph update in the Arrival Toast and Needs you tray, then dismiss it silently."
	return nil
}

// postPhoneDraftNotice sends a @You message while the phone viewport has focus
// inside Discover's brief textarea so the browser proves toast suppression and
// uninterrupted drafting alongside a Needs you badge increment.
func postPhoneDraftNotice(ctx context.Context, ws *workspace) error {
	const notice = "@You Should overdue reminders pause on regional library holidays?"
	if err := ws.postAndObserveQuestion(ctx, ws.guideHandle, notice, true); err != nil {
		return err
	}
	ws.run.summary = "Verify ArrivalToast stayed suppressed while typing on phone and Needs you incremented."
	return nil
}

// postQueueScaleNotices posts sixteen distinct unanswered @You messages so the
// browser proves realistic 15+ item scrolling, pinned header/footer, and viewport
// fit inside the anchored Needs you tray across desktop and phone viewports.
func postQueueScaleNotices(ctx context.Context, ws *workspace) error {
	// Leave one brief with the Architect so a blocked terminal has work to resume.
	if _, err := ws.guide.BeginChange()(ctx, &genhighbay.BeginChangePayload{
		Brief: "Make weekend book returns easier.",
	}); err != nil {
		return err
	}
	current, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
	if err != nil {
		return err
	}
	topics := []string{
		"@You Should interlibrary transfer requests expire after **seven days** if no partner branch confirms a copy?",
		"@You Confirm whether weekend pickup lockers reserve space for accessibility holds before general holds.\n\nMain Branch has twelve accessible lockers that fill early on Saturdays, and keeping four reserved prevents members from waiting for staff assistance.",
		"@You Should renewed audio books inherit the original branch's loan window or switch to the digital default?",
		"@You Do guest library passes allow reserving study rooms more than twenty-four hours in advance?",
		"@You Should damaged-book reports notify the acquisition desk immediately or batch at closing time?",
		"@You Confirm whether expired library cards can still view past reading history in read-only mode.",
		"@You Should quiet-room bookings auto-release if the member does not check in within fifteen minutes?",
		"@You Confirm whether youth cards require guardian approval before placing interbranch holds.\n\nWe currently check age at checkout, and applying the same policy at hold creation avoids cancelled transfers.",
		"@You Should self-checkout kiosks print receipts by default or ask the member each visit?",
		"@You Confirm whether branch holiday closures automatically extend active due dates to the next open morning.",
		"@You Should waitlist position alerts show exact queue numbers or a broad readiness estimate?",
		"@You Confirm whether reference-only periodicals should appear in member catalog search with an in-branch badge.",
		"@You Should lost-item replacement invoices accept partial payments at the circulation desk?",
		"@You Confirm whether staff announcements pin to the top of the member portal for forty-eight hours.",
		"@You\n\nShould bookmobile stops share the nearest branch's hold shelf or maintain a separate pickup queue?\n\nI will document the pickup schedule.",
		"@You",
	}
	for _, text := range topics {
		ws.team.AgentMessage(current.Team.Channel, ws.guideHandle, text)
	}
	ws.run.summary = "Inspect sixteen pending requests inside the anchored Needs you tray across desktop and phone."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return len(view.Waiting) >= len(topics)
	})
}

// postQueueFollowUpNotice adds one question while the existing queue is open.
func postQueueFollowUpNotice(ctx context.Context, ws *workspace) error {
	const message = "@You Should library cards renew automatically after a move?"
	if err := ws.postAndObserveQuestion(ctx, ws.guideHandle, message, true); err != nil {
		return err
	}
	ws.run.summary = "A new request arrived while Reply was focused in the open queue."
	return nil
}

// postQueueTerminalRequest blocks the Architect while the open tray has focus.
func postQueueTerminalRequest(ctx context.Context, ws *workspace) error {
	if err := ws.setTerminalStatus(ws.guideHandle, "blocked"); err != nil {
		return err
	}
	ws.run.summary = "The Architect's terminal now needs input."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.Waiting, func(item *genhighbay.WorkspaceAttention) bool {
			request, ok := item.Request.AsAgent()
			return ok && request.Handle == ws.guideHandle && request.Kind == "unknown"
		})
	})
}

// postQueueProposalQuestion saves a second change with one decision for the owner.
func postQueueProposalQuestion(ctx context.Context, ws *workspace) error {
	const summary = "Reserve seats for library events"
	const question = "Should members be able to reserve more than one seat?"
	brief, err := invoke[genhighbay.BegunChange](ctx, ws.guide.BeginChange(),
		&genhighbay.BeginChangePayload{Brief: summary})
	if err != nil {
		return err
	}
	if _, err := ws.guide.ProposeChange()(ctx, &genhighbay.ProposeChangePayload{
		ChangeID: brief.ChangeID,
		Analysis: &genhighbay.CP1Analysis{
			Summary: summary,
			Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{{
				Question: question, Options: []string{"One seat", "Up to two seats"},
			}},
			Examples: []*genhighbay.CP1AnalysisExample{{
				Scenario:         "Reserve a free seat",
				InputSummary:     "A library member requests one seat for an event with ten free seats.",
				ExpectedOutcome:  "The reservation holds one seat and leaves nine available.",
				VerificationKind: "deterministic",
			}},
			PreservedBehaviors: []string{},
		},
	}); err != nil {
		return err
	}
	ws.run.summary = "The second change has a proposal question for the project owner."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.Waiting, func(item *genhighbay.WorkspaceAttention) bool {
			request, ok := item.Request.AsQuestion()
			return ok && request.ChangeID == brief.ChangeID && request.Prompt == question
		})
	})
}

// postArchitectQuestion sends a real project-channel entry from the fixture's
// registered Architect and waits until Highbay's browser read includes it.
func postArchitectQuestion(ctx context.Context, ws *workspace) error {
	const question = "I reviewed the branch pickup rules.\n\n@You Should reservations expire at closing time or after 24 hours?"
	if err := ws.postAndObserveQuestion(ctx, ws.guideHandle, question, true); err != nil {
		return err
	}
	ws.run.summary = "Open Needs you, then reply to the Architect in Project channel."
	return nil
}

// observeAnswer waits for the Architect to read the browser's reply to the current question.
func observeAnswer(ctx context.Context, ws *workspace) error {
	var replySeq int
	for _, observation := range ws.team.Observations() {
		if observation.Kind == "user_reply" && observation.Recipient == ws.guideHandle &&
			observation.ReplyTo == ws.guideQuestion && observation.Seq > replySeq {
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

// replaceArchitect drives the real restart and uses the replacement's assigned
// handle to ask its own channel question.
func replaceArchitect(ctx context.Context, ws *workspace) error {
	previous, ok := ws.team.Terminal(ws.guideHandle)
	if !ok {
		return fmt.Errorf("the original Architect terminal was missing before restart")
	}
	if _, err := ws.user.RestartTeamRole()(ctx, &genhighbay.RestartTeamRolePayload{Role: "guide"}); err != nil {
		return err
	}
	terminal, ok := ws.team.Terminal(ws.guideHandle)
	if !ok || terminal.Address == previous.Address || terminal.Labels["chorus.assigned-identity"] != "true" {
		return fmt.Errorf("the replacement Architect terminal needs its assigned Chorus identity")
	}
	if err := ws.postAndObserveQuestion(ctx, ws.guideHandle, "@You Should the reminder name the branch library?", true); err != nil {
		return err
	}
	ws.run.summary = "The restarted Architect's question appears in Needs you."
	return nil
}

// postLookalike adds a separate participant's message without minting a role.
func postLookalike(ctx context.Context, ws *workspace) error {
	lookalike := ws.guideHandle + "-3"
	if err := ws.postAndObserveQuestion(ctx, lookalike, "@You Is this separate participant visible?", false); err != nil {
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

// showFailedDesignProject starts a Golden Path repository whose Goa design has
// a real compiler error alongside readable design documentation.
func showFailedDesignProject(_ context.Context, ws *workspace) error {
	ws.run.summary = "Open Current design to inspect design failure diagnostics while Goa source and Design doc stay readable."
	return nil
}

// evaluateFailedDesign loads the real repository snapshot and confirms that
// evaluation failed with diagnostics instead of rendering an empty flow list.
func evaluateFailedDesign(ctx context.Context, ws *workspace) error {
	result, err := invoke[genhighbay.StudioSnapshot](
		ctx, ws.user.GetStudioSnapshot(), &genhighbay.GetStudioSnapshotPayload{},
	)
	if err != nil {
		return err
	}
	if result.RefreshState != "failed" || result.Stale {
		return fmt.Errorf("expected failed non-stale snapshot, got refresh_state=%q stale=%t",
			result.RefreshState, result.Stale)
	}
	if len(result.Diagnostics) == 0 || !strings.Contains(result.Diagnostics[0].Message, "MissingStatusType") {
		return fmt.Errorf("expected MissingStatusType diagnostic, got %+v", result.Diagnostics)
	}
	ws.run.summary = "Design evaluation reported diagnostics cleanly across evaluated tabs."
	return nil
}

// postAndObserveQuestion reads the delivered channel entry and checks whether
// that exact entry also appears as a request in Needs you.
func (ws *workspace) postAndObserveQuestion(ctx context.Context, sender, message string, needsYou bool) error {
	view, post, err := ws.postAndObserve(ctx, sender, message)
	if err != nil {
		return err
	}
	waiting := slices.ContainsFunc(view.Waiting, func(request *genhighbay.WorkspaceAttention) bool {
		agent, ok := request.Request.AsAgent()
		return ok && agent.Message != nil &&
			agent.Message.Channel == post.Target &&
			agent.Message.Seq == post.Seq &&
			agent.Message.SentAtMs == post.SentAtMs
	})
	if waiting != needsYou {
		return fmt.Errorf("expected question in Needs you = %t, got %t", needsYou, waiting)
	}
	if post.AddressesOwner != needsYou {
		return fmt.Errorf("expected the channel to address the owner = %t, got %t", needsYou, post.AddressesOwner)
	}
	if needsYou {
		ws.guideQuestion = post.Seq
	}
	return nil
}

// postAndObserve returns the first workspace snapshot that includes the new post.
func (ws *workspace) postAndObserve(
	ctx context.Context, sender, message string,
) (*genhighbay.WorkspaceOverview, *genhighbay.TeamMessage, error) {
	current, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
	if err != nil {
		return nil, nil, err
	}
	ws.team.AgentMessage(current.Team.Channel, sender, message)
	var snapshot *genhighbay.WorkspaceOverview
	var delivered *genhighbay.TeamMessage
	err = ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		for _, post := range view.Team.RecentMessages {
			if post.Sender == sender && post.Text == message {
				snapshot, delivered = view, post
				return true
			}
		}
		return false
	})
	return snapshot, delivered, err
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
