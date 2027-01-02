// This file gives the browser driver named milestones for attribution and
// large designs. Assertions wait for their real generated API reads.
package uxplayer

import (
	"context"
	"fmt"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
)

// scenarioDefinition pairs browser milestones with their repository fixture.
type scenarioDefinition struct {
	steps []step
	// includeSuite starts with a test module using the fixture's published runtime.
	includeSuite bool
	// buildServices controls whether setup generates and builds the fixture's services.
	buildServices bool
}

const longArchitectContext = "Before we finalize the **reservation hold policy**, here is how the three library branches handle pickups right now so you can confirm whether anything needs to change.\n\n" +
	"Main Branch keeps holds on the pickup shelf for seventy-two hours after check-in, while Northside and Westview clear unclaimed holds after forty-eight hours to free limited locker capacity during weekend surges."

const longArchitectQuestion = "Should all three branches use one **uniform pickup window**, or keep the current split?"

// reopenArchitectScenario starts its browser after a real project-server restart.
const reopenArchitectScenario = "reopen-architect-delivery"

// reopenedBrief is saved before the predecessor shuts down.
const reopenedBrief = "Add draft reservations to the library service."

var scenarios = map[string]scenarioDefinition{
	"build-activity-overflow": buildScenario([]step{
		{name: "agreement-ready", run: prepareBuild},
		{name: "builder-reports-first", run: reportBuilderBeforeTester},
		{name: "tester-joins", run: reportTesterJoiningActivity},
		{name: "tester-reports-next-step", run: reportTesterNextActivityStep},
		{name: "workers-between-turns", run: pauseWorkerTurns},
	}),
	"build-activity-recovery": buildScenario([]step{
		{name: "agreement-ready", run: prepareBuild},
		{name: "tester-reports-first", run: reportTesterBeforeBuilder},
		{name: "builder-recovery-needed", run: reportBuilderFailure},
		{name: "tester-and-architect-working", run: reportTesterWithOtherActivity},
		{name: "builder-recovery-during-slide", run: reportBuilderFailure},
		{name: "builder-copy-review", run: blockBuilderWorkingCopy},
		{name: "builder-copy-more-work", run: expandBuilderCopyReview},
		{name: "builder-copy-one-file-left", run: preserveExtraCopyFiles},
		{name: "builder-copy-preserved", run: preserveBuilderWorkingCopy},
		{name: "builder-copy-resumed", run: readResumedBuilderCopy},
	}),
	"build-turn-pause": buildScenario([]step{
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
	}),
	"verify-repair-recovery": buildScenario([]step{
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
	}),

	"identity-wake-spoof": {
		steps: []step{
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
	},
	reopenArchitectScenario: {
		steps: []step{
			{name: "project-reopened", run: prepareReopenedArchitect},
			{name: "architect-starting", run: observeReplacementLaunch},
			{name: "reply-read", run: readReplacementReply},
		},
	},
	"design-scale-reading": {
		steps: []step{
			{name: "project-ready", run: showDesignProject},
			{name: "design-evaluated", run: evaluateDesign},
		},
	},
	"design-failed-eval": {
		steps: []step{
			{name: "project-ready", run: showFailedDesignProject},
			{name: "design-evaluation-failed", run: evaluateFailedDesign},
		},
	},
	"answer-receipt": {
		includeSuite: true,
		steps: []step{
			{name: "brief-saved", run: saveAnswerBrief},
			{name: "skeptic-starting", run: prepareAnswerFlow},
			{name: "proposal-with-choices", run: reviewAnswerFlow},
			{name: "architect-evaluated-draft", run: evaluateDraftBeforeAnswers},
			{name: "architect-revised-proposal", run: reviseProposalBeforeAnswers},
			{name: "answers-taken", run: takeAnswerFlow},
			{name: "answers-applied", run: publishAnswerFlow},
			{name: "reservation-history-question", run: proposeReservationHistory},
		},
	},
}

// buildScenario prepares a working service and the evaluator that exercises it.
func buildScenario(steps []step) scenarioDefinition {
	return scenarioDefinition{steps: steps, includeSuite: true, buildServices: true}
}

// startArchitect starts the managed role through the real user endpoint.
func startArchitect(ctx context.Context, ws *workspace) error {
	if err := ws.startGuide(ctx); err != nil {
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
		// The question post is service-authored, so Chorus records the reply's
		// recipient as that post's author; the thread identity is the proof.
		if event.Kind == "user_reply" && event.ReplyTo == ws.guideQuestion {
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

// postLongArchitectNotice asks a question with a long two-paragraph
// context carrying inline bold Markdown so the browser can verify the
// Arrival Toast and Needs you tray show the question (not the context),
// word-safe wrapping, tray expansion, and silent dismissal.
func postLongArchitectNotice(ctx context.Context, ws *workspace) error {
	result, err := ws.askPerson(ctx, longArchitectContext, longArchitectQuestion)
	if err != nil {
		return err
	}
	view, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
	if err != nil {
		return err
	}
	found := slices.ContainsFunc(view.Waiting, func(request *genhighbay.WorkspaceAttention) bool {
		question, ok := request.Request.AsPersonQuestion()
		return ok && question.QuestionID == result.QuestionID && question.Question == longArchitectQuestion
	})
	if !found {
		return fmt.Errorf("expected long notice in Needs you")
	}
	ws.guideQuestion = result.Message.Seq
	ws.run.summary = "Review the question (not its context paragraph) in the Arrival Toast and Needs you tray, then dismiss it silently."
	return nil
}

// postPhoneDraftNotice asks a question while the phone viewport has focus
// inside Discover's brief textarea so the browser proves toast suppression and
// uninterrupted drafting alongside a Needs you badge increment.
func postPhoneDraftNotice(ctx context.Context, ws *workspace) error {
	const notice = "Should overdue reminders pause on regional library holidays?"
	if err := ws.postAndObserveQuestion(ctx, ws.guideHandle, notice, true); err != nil {
		return err
	}
	ws.run.summary = "Verify ArrivalToast stayed suppressed while typing on phone and Needs you incremented."
	return nil
}

// postQueueScaleNotices asks sixteen distinct open questions so the
// browser proves realistic 15+ item scrolling, pinned header/footer, and viewport
// fit inside the anchored Needs you tray across desktop and phone viewports.
func postQueueScaleNotices(ctx context.Context, ws *workspace) error {
	// Leave one brief with the Architect so a blocked terminal has work to resume.
	if _, err := ws.guide.BeginChange()(ctx, &genhighbay.BeginChangePayload{
		Brief: "Make weekend book returns easier.",
	}); err != nil {
		return err
	}
	_, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
	if err != nil {
		return err
	}
	topics := []string{
		"Should interlibrary transfer requests expire after **seven days** if no partner branch confirms a copy?",
		"Confirm whether weekend pickup lockers reserve space for accessibility holds before general holds.\n\nMain Branch has twelve accessible lockers that fill early on Saturdays, and keeping four reserved prevents members from waiting for staff assistance.",
		"Should renewed audio books inherit the original branch's loan window or switch to the digital default?",
		"Do guest library passes allow reserving study rooms more than twenty-four hours in advance?",
		"Should damaged-book reports notify the acquisition desk immediately or batch at closing time?",
		"Confirm whether expired library cards can still view past reading history in read-only mode.",
		"Should quiet-room bookings auto-release if the member does not check in within fifteen minutes?",
		"Confirm whether youth cards require guardian approval before placing interbranch holds.\n\nWe currently check age at checkout, and applying the same policy at hold creation avoids cancelled transfers.",
		"Should self-checkout kiosks print receipts by default or ask the member each visit?",
		"Confirm whether branch holiday closures automatically extend active due dates to the next open morning.",
		"Should waitlist position alerts show exact queue numbers or a broad readiness estimate?",
		"Confirm whether reference-only periodicals should appear in member catalog search with an in-branch badge.",
		"Should lost-item replacement invoices accept partial payments at the circulation desk?",
		"Confirm whether staff announcements pin to the top of the member portal for forty-eight hours.",
		"Should bookmobile stops share the nearest branch's hold shelf or maintain a separate pickup queue?\n\nI will document the pickup schedule.",
		"Anything else to confirm?",
	}
	for _, text := range topics {
		if _, err := ws.askPersonText(ctx, text); err != nil {
			return err
		}
	}
	ws.run.summary = "Inspect sixteen pending requests inside the anchored Needs you tray across desktop and phone."
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return len(view.Waiting) >= len(topics)
	})
}

// postQueueFollowUpNotice adds one question while the existing queue is open.
func postQueueFollowUpNotice(ctx context.Context, ws *workspace) error {
	const message = "Should library cards renew automatically after a move?"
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
	brief, err := testchange.OpenedRequest(invoke[genhighbay.BegunChange](ctx, ws.guide.BeginChange(),
		&genhighbay.BeginChangePayload{Brief: summary}))
	if err != nil {
		return err
	}
	if _, err := ws.guide.ProposeChange()(ctx, &genhighbay.ProposeChangePayload{
		ChangeID: brief.ChangeID, OutcomesRevision: 0,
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

// postArchitectQuestion asks one question with its context through the real
// ask_person operation and waits until it appears in Needs you.
func postArchitectQuestion(ctx context.Context, ws *workspace) error {
	const (
		contextText = "I reviewed the branch pickup rules."
		question    = "Should reservations expire at closing time or after 24 hours?"
	)
	result, err := ws.askPerson(ctx, contextText, question)
	if err != nil {
		return err
	}
	view, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
	if err != nil {
		return err
	}
	found := slices.ContainsFunc(view.Waiting, func(request *genhighbay.WorkspaceAttention) bool {
		pending, ok := request.Request.AsPersonQuestion()
		return ok && pending.QuestionID == result.QuestionID && pending.Question == question
	})
	if !found {
		return fmt.Errorf("expected Architect question in Needs you")
	}
	ws.guideQuestion = result.Message.Seq
	ws.run.summary = "Open Needs you, then reply to the Architect in Activity."
	return nil
}

// observeAnswer waits for the Architect to read the browser's reply to the current question.
func observeAnswer(ctx context.Context, ws *workspace) error {
	var replySeq int
	for _, observation := range ws.team.Observations() {
		// As above, match the reply by its thread: the service-authored
		// question post makes Chorus name Highbay, not the asker, recipient.
		if observation.Kind == "user_reply" &&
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
	if _, err := ws.user.RestartTeamRole()(ctx, &genhighbay.RestartTeamRolePayload{
		Role: "guide", AgentHandle: ws.guideHandle, ManagedTerminalIDs: []string{previous.Address},
	}); err != nil {
		return err
	}
	terminal, ok := ws.team.Terminal(ws.guideHandle)
	if !ok || terminal.Address == previous.Address || terminal.Labels["chorus.assigned-identity"] != "true" {
		return fmt.Errorf("the replacement Architect terminal needs its assigned Chorus identity")
	}
	if err := ws.connectManagedGuide(); err != nil {
		return err
	}
	if err := ws.postAndObserveQuestion(ctx, ws.guideHandle, "Should the reminder name the branch library?", true); err != nil {
		return err
	}
	ws.run.summary = "The restarted Architect's question appears in Needs you."
	return nil
}

// postLookalike adds a separate participant's message without minting a role.
func postLookalike(ctx context.Context, ws *workspace) error {
	lookalike := ws.guideHandle + "-3"
	if err := ws.postAndObserveQuestion(ctx, lookalike, "Is this separate participant visible?", false); err != nil {
		return err
	}
	ws.run.summary = "Project channel contains a separate participant's question."
	return nil
}

// showDesignProject verifies awaiting_start before Start, authorizes design on
// the current commit, and leaves the project ready for System design inspection.
func showDesignProject(ctx context.Context, ws *workspace) error {
	if _, err := ws.startFirstUseDesign(ctx, "Inspect the community library's current system design.", true); err != nil {
		return err
	}
	ws.run.summary = "Open System design to inspect the library's Go contracts and flows."
	return nil
}

// evaluateDesign loads the real repository snapshot on the authorized commit
// and verifies its scale.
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

// showFailedDesignProject verifies awaiting_start before Start, authorizes
// design on the current commit whose Goa design fails to compile, and waits
// for initial repository checks to settle before the browser opens.
func showFailedDesignProject(ctx context.Context, ws *workspace) error {
	if _, err := ws.startFirstUseDesign(ctx, "Inspect why the library's current Goa design fails to compile.", false); err != nil {
		return err
	}
	ws.run.summary = "Open Current design to inspect design failure diagnostics while Goa source and Design doc stay readable."
	return nil
}

// evaluateFailedDesign loads the real repository snapshot on the authorized
// commit and confirms that evaluation failed with diagnostics instead of
// rendering an empty flow list.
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
	if len(result.Diagnostics) != 1 {
		return fmt.Errorf("expected one Current design diagnostic, got %d", len(result.Diagnostics))
	}
	diagnostic := result.Diagnostics[0]
	message, reportsAction := strings.CutPrefix(diagnostic.Message, "System design evaluation failed while ")
	action, _, endsAction := strings.Cut(message, ".")
	if !reportsAction || !endsAction || strings.ContainsAny(action, "\r\n") {
		action = ""
	}
	rawSymbol := strings.Contains(diagnostic.Message, "MissingStatusType")
	if diagnostic.Code != "refresh_error" || action != "compiling the design" || rawSymbol {
		return fmt.Errorf("expected compilation failure without compiler output, got code %q, action %q, raw symbol %t",
			diagnostic.Code, action, rawSymbol)
	}
	ws.run.summary = "Design evaluation reported diagnostics cleanly across evaluated tabs."
	return nil
}

// askPersonText splits a scenario topic written as "question\n\ncontext" (or
// a bare question) into the typed ask_person fields, the same split a
// well-formed agent call makes.
func (ws *workspace) askPersonText(
	ctx context.Context, text string,
) (*genhighbay.AskPersonResult, error) {
	question, contextText, _ := strings.Cut(text, "\n\n")
	return ws.askPerson(ctx, contextText, question)
}

// askPerson asks one question as the fixture's Architect through the real
// ask_person operation, about the whole project.
func (ws *workspace) askPerson(
	ctx context.Context, contextText, question string,
) (*genhighbay.AskPersonResult, error) {
	return invoke[genhighbay.AskPersonResult](ctx, ws.guide.AskPerson(), &genhighbay.AskPersonPayload{
		Question: question, Context: contextText,
		Subject: &genhighbay.PersonQuestionSubject{
			Subject: genhighbay.NewQuestionSubjectProject(&genhighbay.ProjectSubject{}),
		},
	})
}

// postAndObserveQuestion asks through ask_person when the sender is the
// fixture's Architect and expects the question in Needs you; otherwise it
// posts a plain channel message from the named sender and expects no
// Needs you item for it.
func (ws *workspace) postAndObserveQuestion(ctx context.Context, sender, message string, needsYou bool) error {
	if !needsYou {
		_, post, err := ws.postAndObserve(ctx, sender, message)
		if err != nil {
			return err
		}
		view, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), nil)
		if err != nil {
			return err
		}
		waiting := slices.ContainsFunc(view.Waiting, func(request *genhighbay.WorkspaceAttention) bool {
			question, ok := request.Request.AsPersonQuestion()
			return ok && question.Message.Channel == post.Target && question.Message.Seq == post.Seq
		})
		if waiting {
			return fmt.Errorf("expected plain channel message to stay out of Needs you")
		}
		return nil
	}
	if sender != ws.guideHandle {
		return fmt.Errorf("postAndObserveQuestion asks only as the fixture Architect, got %q", sender)
	}
	result, err := ws.askPerson(ctx, "", message)
	if err != nil {
		return err
	}
	ws.guideQuestion = result.Message.Seq
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.Waiting, func(request *genhighbay.WorkspaceAttention) bool {
			question, ok := request.Request.AsPersonQuestion()
			return ok && question.QuestionID == result.QuestionID
		})
	})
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
