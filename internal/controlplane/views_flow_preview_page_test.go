// This file checks the evaluated flow shown when a person opens a trace or its preview.
package controlplane

import (
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestViewsPageOpensAndPreviewsAvailableTrace checks an unqualified Walk link
// and keeps the example's parallel work separate from an alternate outcome.
func TestViewsPageOpensAndPreviewsAvailableTrace(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	evaluation := baseStudioSystemEval()
	flow := evaluation.Flows[0]
	trigger, outcome := flow.Steps[0], flow.Steps[1]
	one, two, refused := *outcome, *outcome, *outcome
	one.Key, one.Summary, one.IsOutcome, one.After = "check_count", "Check the count", false, []string{trigger.Key}
	two.Key, two.Summary, two.IsOutcome, two.After = "check_budget", "Check the budget", false, []string{trigger.Key}
	outcome.After = []string{one.Key, two.Key}
	refused.Key, refused.Summary, refused.BranchLabel = "hold", "Hold the order", new("Check fails")
	flow.Steps = []*genhighbay.StudioFlowStep{trigger, &one, &two, outcome, &refused}
	flow.Branches = []*genhighbay.StudioFlowBranch{{Label: *refused.BranchLabel, StepKeys: []string{refused.Key}}}
	flow.Examples = []*genhighbay.StudioFlowExample{{
		Key: "both_pass", Title: "Both checks pass", Input: "The order arrived.", Expect: "The order is placed.",
		VerificationKind: "deterministic", StepValues: map[string]string{},
	}}
	// The saved evaluation provides an example trace and a separate alternate trace.
	exampleKey := &flow.Examples[0].Key
	cue := func(step *genhighbay.StudioFlowStep) *genhighbay.TraceStepCue {
		return &genhighbay.TraceStepCue{StepKey: step.Key, C4EdgeKeys: []string{}}
	}
	evaluation.TraceTicks = []*genhighbay.TraceTick{
		{FlowKey: flow.Key, TickIndex: 0, ExampleKey: exampleKey, Steps: []*genhighbay.TraceStepCue{cue(trigger)}},
		{FlowKey: flow.Key, TickIndex: 1, ExampleKey: exampleKey, Steps: []*genhighbay.TraceStepCue{cue(&one), cue(&two)}},
		{FlowKey: flow.Key, TickIndex: 2, ExampleKey: exampleKey, Steps: []*genhighbay.TraceStepCue{cue(outcome)}},
		{FlowKey: flow.Key, TickIndex: 0, BranchLabel: refused.BranchLabel, Steps: []*genhighbay.TraceStepCue{cue(trigger)}},
		{FlowKey: flow.Key, TickIndex: 1, BranchLabel: refused.BranchLabel, Steps: []*genhighbay.TraceStepCue{cue(&refused)}},
	}
	op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("d", 32), "flow-preview", evaluation)
	card, err := proposeWithBriefFixture(t, cp, asCaller(pageOwner, CallerGuide), "Check the count and budget before placing the order.", &genhighbay.ProposeChangePayload{
		ChangeID:         "check-order",
		StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	server := startPageServer(t, cp)
	runPageScript(t, server, map[string]any{"change": card.ChangeID, "revision": card.RequestRevision, "flow": flow.Key}, `
const subject = "?change=" + input.change + "&revision=" + input.revision;
const walk = await openPage(origin, { link: input.link, search: subject + "&walk=flow&flow=" + input.flow });
await until(() => walk.$(".walk-steps"), "the direct Walk link did not open");
expect(walk.text(".walk-case").includes("The order is placed.") && walk.text(".walk-steps").includes("Check the count"),
  "the direct Walk link omitted the available trace");
const overview = await openPage(origin, { search: subject + "&view=overview&flow=" + input.flow, storage: walk.win.localStorage });
const lane = await until(() => overview.$(".overview-lane"), "the flow preview did not open");
const parallel = lane.querySelector('[aria-label="Steps that run in parallel"]');
expect(parallel?.children.length === 2 && parallel.textContent.includes("Check the count") && parallel.textContent.includes("Check the budget"),
  "the preview did not group parallel steps together");
expect(!lane.textContent.includes("Hold the order"), "the preview mixed in the alternate outcome");
expect(lane.querySelectorAll(".overview-next").length === 0 && lane.textContent.includes("After Check the count and Check the budget"),
  "the preview showed a single sequential dependency for a fork or join");
overview.close();
walk.close();
`)
}

// TestViewsPageExplainsUnfinishedFlowTests opens the exact changed example and
// keeps the earlier unfinished flow out of the current agreement decision.
func TestViewsPageExplainsUnfinishedFlowTests(t *testing.T) {
	t.Parallel()
	repo := realTempDir(t)
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": "module example.com/studio\n"})
	productionBuildGit(t, repo, "init", "--initial-branch=main")
	productionBuildGit(t, repo, "add", "--", "go.mod")
	productionBuildGit(t, repo, "commit", "-m", "Commit the incident project manifest")
	projectCommit := productionBuildGit(t, repo, "rev-parse", "HEAD")
	cp := pageControlPlane(t, Options{
		WorkspaceDir: repo,
		Team:         &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}},
	})
	// The saved comparison uses the manifest in the same commit as the baseline evaluation.
	require.NoError(t, cp.cards.saveMadeFrom(madeFromRecord{
		Write: 1, Start: madeFromStart{Write: 1, ProjectCommit: projectCommit},
	}))
	baseline, evaluation := baseStudioSystemEval(), baseStudioSystemEval()
	baseline.Decisions, evaluation.Decisions = nil, nil
	finished := evaluation.Flows[0]
	finished.Title = "Respond to an incident"
	finished.Examples = []*genhighbay.StudioFlowExample{{
		Key: "after_hours", Title: "After-hours response", Input: "The responder confirms a rollback.",
		Expect: "The canary rolls back.", VerificationKind: "deterministic", StepValues: map[string]string{},
	}, {
		Key: "day_shift", Title: "Day shift response", Input: "The incident lead confirms a rollback.",
		Expect: "The day shift sees the rollback.", VerificationKind: "deterministic", StepValues: map[string]string{},
	}}
	older := &genhighbay.StudioFlow{Key: "archive_report", Title: "Archive the incident report", Story: finished.Story}
	draft := &genhighbay.StudioFlow{Key: "notify_on_call", Title: finished.Title, Story: finished.Story}
	escalation := &genhighbay.StudioFlow{Key: "escalate_page", Title: "Escalate an unacknowledged page", Story: finished.Story}
	baseline.Flows = append(baseline.Flows, draft, older)
	changed := *draft
	changed.Examples = []*genhighbay.StudioFlowExample{{
		Key: "after_hours", Title: "After-hours response", Input: "The incident starts at midnight.",
		Expect: "The primary responder gets the page.", VerificationKind: "deterministic", StepValues: map[string]string{},
	}}
	evaluation.Flows = append(evaluation.Flows, &changed, escalation, older)
	const designDoc = "docs/design/index.md"
	op := seedStudioAuthoredRefreshOp(t, cp, pageOwner, strings.Repeat("4", 32), "unfinished-flow", evaluation,
		map[string]string{designDoc: "# Incident response\n\nThe responder decides whether to roll back.\n"})
	card, err := proposeWithBriefFixture(t, cp, asCaller(pageOwner, CallerGuide), "Clarify rollback and on-call notification.", &genhighbay.ProposeChangePayload{
		ChangeID: "incident-notification", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	cp.mu.Lock()
	stored, found, err := cp.cards.load(card.ChangeID)
	if err == nil && found {
		stored.baselineEval = baseline
		stored.baselineCommit = stored.madeFrom.projectCommit()
		stored.skepticStatus = skepticStatusRunning
		err = cp.cards.save(stored)
	}
	cp.mu.Unlock()
	require.NoError(t, err)
	require.True(t, found)
	snapshot := readDecisionSnapshot(t, cp, asCaller(pageOwner, CallerUser), card.ChangeID, card.RequestRevision)
	require.ElementsMatch(t, []string{finished.Key, changed.Key, escalation.Key}, snapshot.ProposalFlowKeys)

	server := startPageServer(t, cp)
	server.act("submit-document-edit", func() {
		_, err := cp.SubmitDesignUpdate(asCaller(pageOwner, CallerUser), &genhighbay.SubmitDesignUpdatePayload{
			ChangeID: card.ChangeID, Base: designRevisionBase(card.RequestRevision), Path: designDoc,
			Markdown: "# Incident response\n\nThe incident lead decides whether to roll back.\n", IdempotencyKey: "rollback-wording",
		})
		assert.NoError(t, err)
		workspace, err := cp.GetWorkspace(asCaller(pageOwner, CallerUser))
		if assert.NoError(t, err) && assert.Len(t, workspace.Designing, 1) {
			assert.Equal(t, card.RequestRevision, derefStr(workspace.Designing[0].RequestRevision))
			assert.Empty(t, workspace.ReadyProposals)
		}
	})
	server.act("revise-request-subjects", func() {
		revisedEval, renamed := *evaluation, *finished
		renamed.Title = "Investigate a rollback"
		revisedEval.Flows = []*genhighbay.StudioFlow{&renamed, escalation, older}
		next := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("5", 32), "renamed-flow", &revisedEval)
		_, err := cp.ReviseChange(asCaller(pageOwner, CallerGuide), &genhighbay.ReviseChangePayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
			RevisionNote:     "Rename the rollback flow and remove the on-call flow.",
			StoryRefreshOpID: &next, Analysis: studioCP1RevisionAnalysis(card.Examples),
		})
		assert.NoError(t, err)
	})
	runPageScript(t, server, map[string]any{
		"change": card.ChangeID, "revision": card.RequestRevision, "finishedFlow": finished.Key,
		"flowStory": finished.Story,
	}, `
const search = "?change=" + input.change + "&revision=" + input.revision;
const page = await openPage(origin, { link: input.link, search });
const completed = await until(() => page.$('section[aria-label="Cases to check"]'), "the finished case did not open");
const caseCard = completed.querySelector('.walk-case-card');
await control(origin, "act", { key: "submit-document-edit" });
await until(() => page.text('.proposal-agreement').includes("Available when the Architect finishes your design update."),
  "the open Overview did not receive the document edit's Agreement hold");
expect(caseCard && page.$('section[aria-label="Cases to check"] .walk-case-card') === caseCard,
  "a pending document edit replaced the Overview's current case");
page.$$('main button').find((button) => button.textContent === "History · 1 pending").click();
const cancelEdit = await until(() => page.$$('.dp button').find((button) => button.textContent === "Cancel update"),
  "History did not offer to cancel the pending document edit");
cancelEdit.click();
await until(() => page.text('.dp').includes("Cancelled"), "the pending document edit was not cancelled");
page.$('.dp button[aria-label="Back to your request"]').click();
await until(() => !page.$('.dp') && !page.text('.proposal-agreement').includes("finishes your design update"),
  "closing History did not clear the cancelled edit's hold");
const feedbackActions = () => page.$$('.proposal-feedback button').filter((button) =>
  ["Ask the Architect", "Request a change"].includes(button.textContent.trim()));
const equallyVisible = () => feedbackActions().length === 2 &&
  feedbackActions().every((button) => button.classList.contains('ui-button') && button.dataset.variant === "secondary");
expect(equallyVisible(), "Overview must offer Ask and Request as equal visible controls");
expect(!page.text('.proposal-feedback').includes("pauses Agreement"), "Overview repeats the request consequence before the editor opens");
const decision = page.$('.proposal-agreement');
expect(decision && (decision.compareDocumentPosition(completed) & page.win.Node.DOCUMENT_POSITION_FOLLOWING),
  "the detailed cases still preceded the agreement and its consequences");
expect(completed.textContent.includes("The canary rolls back.") && !completed.textContent.includes("midnight"),
  "the unfinished notification was presented as a case Highbay will check");
const unfinished = page.$('section[aria-label="Excluded from generated tests"]');
expect(unfinished?.textContent.includes("midnight") && !unfinished.textContent.includes("Archive the incident report"),
  "the excluded cases did not distinguish changed and unchanged flows");
const correction = (section) => Array.from(section.querySelectorAll('button'))
  .find((button) => button.textContent.trim() === "Request a change");
const draftBox = (section) => section.querySelector('.row-request-slot textarea');
const finishedWords = "Record the standby region before rollback.";
const unfinishedWords = "Page the secondary responder if the primary is unavailable.";
correction(completed).click();
page.type(await until(() => draftBox(completed), "the finished example correction did not open"), finishedWords);
correction(unfinished).click();
const unfinishedBox = await until(() => draftBox(unfinished), "the unfinished example correction did not open");
expect(unfinishedBox.value === "", "a shared title and example key opened the other flow's draft");
page.type(unfinishedBox, unfinishedWords);
const showExcluded = () => page.$('.proposal-agreement-coverage button[aria-expanded]');
expect(showExcluded()?.textContent === "2 unfinished flows", "agreement did not summarize the changed unfinished flows");
const early = page.$$('main button').find((button) => button.textContent === "Agree without the Skeptic’s review");
early.click();
const modal = await until(() => page.$('#workspace-agree-early[open]'), "the early agreement dialog did not open");
const modalFlows = modal.querySelector('.proposal-agreement-coverage button[aria-expanded]');
modalFlows.click();
await until(() => modalFlows.getAttribute('aria-expanded') === "true", "the unfinished flows did not open in early agreement");
expect(modal.querySelector('a[href*="example=after_hours"]') !== null &&
  modal.querySelector('a[href*="flow=escalate_page"]').textContent === "Escalate an unacknowledged page",
  "early agreement did not link the exact example and the unfinished flow without an example");
modal.querySelector('[data-primary-action="true"]').click();
await until(() => !page.$('#workspace-agree-early[open]'), "waiting did not close the dialog");
expect(showExcluded()?.getAttribute('aria-expanded') === "false", "the dialog left the inline list open");
showExcluded().click();
await until(() => showExcluded().getAttribute('aria-expanded') === "true", "the inline list did not open");
const noticeLink = page.$('.proposal-agreement a[href*="example=after_hours"]');
expect(noticeLink?.textContent.startsWith("Respond to an incident · ") && noticeLink.textContent.endsWith("notify_on_call"),
  "agreement did not distinguish the linked flow from the finished flow with the same title");
expect(new URL(noticeLink.href).searchParams.get('revision') === input.revision, "agreement linked a different proposal version");
noticeLink.click();
await until(() => page.text('.walk-case').includes("gets the page"), "the linked example did not open");
expect(page.text('.walk-story').includes("Highbay won’t generate a test for this unfinished flow.") &&
  !page.text('.walk-story').includes("This path has no evaluated steps yet."), "the Walk agreement did not explain why the flow is skipped");
expect(page.$$('.walk-bar-end a').some(link => link.textContent === "Review choices" &&
  new URL(link.href).searchParams.get("walk") === "scope") &&
  !page.$$('.walk-bar-end button').some(button => button.textContent.startsWith("Agree")),
  "an earlier flow offered to agree before the reader opened the choices on Scope");
expect(page.$('.proposal-feedback textarea')?.value === unfinishedWords, "the Walk example lost its open change request draft");
page.$('.walk-flow-nav button[aria-label^="Next flow"]').click();
await until(() => page.text('.proposal-agreement-coverage').includes("this unfinished flow") &&
  page.text('.walk-story').includes("Escalate an unacknowledged page"), "the last flow did not show the agreement coverage");
showExcluded().click();
await until(() => showExcluded().getAttribute('aria-expanded') === "true", "Walk did not show the other unfinished flow");
expect(page.$('.proposal-agreement-coverage a[href*="flow=notify_on_call"]') !== null &&
  page.$('.proposal-agreement-coverage a[href*="flow=escalate_page"]') === null, "Walk linked back to the flow already on screen");
page.win.history.back();
await until(() => page.text('.walk-case').includes("gets the page"), "Back did not return to the unfinished example");
page.win.history.back();
await until(() => page.$('section[aria-label="Excluded from generated tests"]'), "Back did not return to the proposal");
const returned = page.$('section[aria-label="Excluded from generated tests"]');
if (!draftBox(returned)) correction(returned).click();
expect((await until(() => draftBox(returned), "the original unfinished draft did not reopen")).value === unfinishedWords,
  "Back lost or changed the exact unfinished example draft");
const returnedCompleted = page.$('section[aria-label="Cases to check"]');
correction(returnedCompleted).click();
expect((await until(() => draftBox(returnedCompleted), "the finished draft did not reopen")).value === finishedWords,
  "the unfinished example draft replaced the finished example draft");
const dayShift = () => page.$('section[aria-label="Cases to check"] a[href*="example=day_shift"]');
const dayShiftOption = page.$$('section[aria-label="Cases to check"] button').find((button) => button.textContent === "Day shift response");
dayShiftOption.click();
(await until(dayShift, "the selected case did not expose its exact Walk link")).click();
await until(() => page.text('.walk-case').includes("The day shift sees the rollback."), "the second case did not open");
page.win.history.back();
await until(() => dayShift() && page.win.document.activeElement === dayShift(),
  "Back did not restore the selected case and its Walk link");
const inspected = await openPage(origin, { search: search + "&version=saved&view=overview&flow=archive_report", storage: page.win.localStorage });
await until(() => inspected.text('.fl-detail').includes("Archive the incident report"), "the older flow did not open in Inspect");
expect(inspected.text('.fl-detail').includes("Highbay won’t generate a test for this unfinished flow"), "the older flow lost its own unfinished status");
expect(!inspected.$('.proposal-agreement'), "reading an older flow recreated the current agreement action");
expect(page.sent("POST", "/changes/confirm").length === 0, "reading test coverage agreed to the proposal");
expect(page.sent("POST", "/team/messages").length === 0, "navigation sent an unsent correction draft");
const requestWords = "Show who owns the after-hours rollback.\nKeep the original alert.";
const afterHoursOption = page.$$('section[aria-label="Cases to check"] button')
  .find((button) => button.textContent === "After-hours response");
afterHoursOption.click();
const walkAfterHours = await until(() => page.$('section[aria-label="Cases to check"] a[href*="example=after_hours"]'),
  "the selected after-hours case did not expose its exact Walk link");
walkAfterHours.click();
await until(() => page.text('.walk-case').includes("The canary rolls back."), "the finished after-hours case did not reopen");
// The finished case already has a draft from the Overview. Close its editor
// before checking the two openers and reopening the same draft.
const existingEditor = page.$('.proposal-feedback textarea');
if (existingEditor) page.$$('.proposal-feedback button').find((button) => button.textContent === "Cancel").click();
await until(equallyVisible, "Walk must offer Ask and Request as equal visible controls");
page.$$('.proposal-feedback button').find((button) => button.textContent === "Request a change").click();
const requestBox = await until(() => page.$('.proposal-feedback textarea'), "the change request editor did not open");
const requestHelp = page.text('.proposal-feedback .row-request-help');
expect(page.sent("POST", "/changes/" + input.change + "/design-change-requests").length === 0,
  "opening the request editor sent a change");
const liveOverview = await openPage(origin, { search, storage: page.win.localStorage });
const visibleCase = await until(() => liveOverview.$('section[aria-label="Cases to check"] .walk-case-card'),
  "the second reader did not open the current proposal's cases");
page.type(requestBox, requestWords);
page.$('.proposal-feedback button[type=submit]').click();
await until(() => page.text('#highbay-workspace-status') === "Change request sent to the Architect.",
  "the project did not accept the change request");
const submitted = page.sent("POST", "/changes/" + input.change + "/design-change-requests");
expect(submitted.length === 1 && submitted[0].body.text === requestWords &&
  submitted[0].body.request_revision === input.revision && submitted[0].body.subject.target.kind === "example" &&
  submitted[0].body.subject.target.flow_key === input.finishedFlow &&
  submitted[0].body.subject.target.example_key === "after_hours",
  "the change request did not carry the exact revision, example and words");
expect(page.sent("POST", "/team/messages").length === 0, "the change request also posted a chat message");
const reviewAfterRequest = await until(() => page.$$('.walk-bar-end a').find(link => link.textContent === "Review choices"),
  "the middle flow did not link to Scope after the change request");
const scopeAfterRequest = await openPage(origin, { search: new URL(reviewAfterRequest.href).search, storage: page.win.localStorage });
await until(() => scopeAfterRequest.text('.proposal-agreement').includes("You can also withdraw this request in History."),
  "Agreement on Scope did not show the accepted request's hold");
scopeAfterRequest.close();
await until(() => liveOverview.text('.proposal-agreement').includes("You can also withdraw this request in History."),
  "the other reader did not receive the same Agreement hold");
expect(liveOverview.$('section[aria-label="Cases to check"] .walk-case-card') === visibleCase,
  "a pending change request replaced the Overview the other reader had open");
const savedRequest = page.$$('.proposal-feedback button').find((button) => button.textContent === "View in History");
expect(savedRequest !== undefined, "the submitted request did not link to History");
savedRequest.click();
await until(() => page.win.document.activeElement?.textContent.includes("After-hours response"),
  "the submitted request did not focus its exact History row");

const other = await openPage(origin, { search: new URL(noticeLink.href).search, storage: page.win.localStorage });
await until(() => other.text('.walk-case').includes("The primary responder gets the page."),
  "the unfinished after-hours case did not reopen");
const otherRequest = await until(() => other.$$('.proposal-feedback button').find((button) =>
  button.textContent === "Request a change" && !button.disabled), "the other flow did not offer its own request");
otherRequest.click();
const otherDraft = await until(() => other.$('.proposal-feedback textarea'), "the other request editor did not open");
expect(otherDraft.value === unfinishedWords, "the second example lost its own unsent words");
other.$('.proposal-feedback button[type=submit]').click();
const otherHistory = await until(() => other.$$('.proposal-feedback button').find((button) =>
  button.textContent === "View in History"), "the other request did not reach History");
otherHistory.click();
const originalRequest = (view, flow) => view.$$('.he-subject a').find((link) => {
  const params = new URL(link.href).searchParams;
  return params.get("flow") === flow && params.get("example") === "after_hours" && params.get("revision") === input.revision;
});
await until(() => originalRequest(other, input.finishedFlow) && originalRequest(other, "notify_on_call"),
  "History did not keep both exact example addresses");
const corrections = [];
if (!requestHelp.startsWith("If you send this request, you can agree and build") ||
    !requestHelp.includes("withdraw it in History") ||
    requestHelp.includes("About “")) {
  corrections.push("the unsent editor must make the consequence conditional without repeating the example");
}
const checkHistoryNames = (view) => {
  for (const flow of [input.finishedFlow, "notify_on_call"]) {
    const link = originalRequest(view, flow);
    const row = link.closest("article");
    const name = "Respond to an incident · " + input.flowStory + " · " + flow;
    if (link.textContent !== "After-hours response" || !row.querySelector(".he-meta")?.textContent.includes(name) ||
        !row.querySelector('button[aria-label="Withdraw request for After-hours response in ' + name + '"]')) {
      corrections.push("History did not distinguish the original flow " + flow);
    }
  }
};
checkHistoryNames(other);
expect(corrections.length === 0, corrections.join("\n"));
await control(origin, "act", { key: "revise-request-subjects" });
const latest = await openPage(origin, { search: "?change=" + input.change, storage: page.win.localStorage });
await until(() => latest.text("main").includes("Investigate a rollback"), "the renamed flow did not appear in the current proposal");
const archived = await openPage(origin, { search: search + "&version=saved", storage: page.win.localStorage });
await until(() => archived.$('main[data-view="proposal"]') &&
  archived.$$(".workspace-bar a").some(link => link.textContent.includes("Go to latest")), "the earlier proposal did not open");
expect(archived.$$("a").filter(link => link.textContent.includes("Go to latest")).length === 1,
  "the earlier proposal has more than one link to the current proposal");
expect(new URL(archived.win.location.href).searchParams.get("revision") === input.revision &&
  !archived.$("main .proposal-agreement") && !archived.$("main [data-primary-action]"),
  "the earlier proposal offered an action on a different revision");
archived.close();
const history = await until(() => latest.$$("main button").find((button) => button.textContent.startsWith("History")),
  "the current proposal did not expose its History");
history.click();
await until(() => originalRequest(latest, input.finishedFlow) && originalRequest(latest, "notify_on_call"),
  "History lost the original revision when a flow was renamed or removed");
checkHistoryNames(latest);
expect(corrections.length === 0, corrections.join("\n"));
const unfinishedRow = originalRequest(latest, "notify_on_call").closest("article");
unfinishedRow.querySelector('.he-acts button').click();
await until(() => originalRequest(latest, "notify_on_call").closest("article").querySelector(".st").textContent === "Withdrawn",
  "the selected flow's request was not withdrawn");
expect(originalRequest(latest, input.finishedFlow).closest("article").querySelector(".st").textContent === "Pending",
  "withdrawal changed the other request with the same example title");
latest.close();
other.close();
liveOverview.close();
inspected.close();
page.close();
`)
	saved, err := cp.GetChange(asCaller(pageOwner, CallerUser), &genhighbay.GetChangePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	require.NotNil(t, saved.DesignUpdates)
	require.Len(t, saved.DesignUpdates.Items, 3)
	require.Equal(t, genhighbay.DesignUpdateStateKindCancelled, saved.DesignUpdates.Items[0].Status.Kind())
	request, ok := saved.DesignUpdates.Items[1].Input.AsChangeRequest()
	require.True(t, ok)
	target, ok := request.Subject.Target.AsExample()
	require.True(t, ok)
	assert.Equal(t, finished.Key, target.FlowKey)
	assert.Equal(t, "after_hours", target.ExampleKey)
	assert.Equal(t, "Show who owns the after-hours rollback.\nKeep the original alert.", request.Text)
}
