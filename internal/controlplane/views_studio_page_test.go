// This file drives the Studio on the served views page through the
// requests it sends to the real generated HTTP API: opening changes, agreeing,
// building, steering the team and dropping builds.
package controlplane

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestViewsPageFindsOpensAndConfirmsChanges walks Moment-0 welcome, live
// initialization progress, auto-opening the first Change Card, the 5-column
// Kanban Board, question folding and draft-option switching, inline example
// editing, conditional Keeps working, Agree, and Up next queue controls.
func TestViewsPageFindsOpensAndConfirmsChanges(t *testing.T) {
	cp := pageControlPlane(t, Options{})
	ps := startPageServer(t, cp)
	resolving, generating := "Resolving the service's Go modules", "Generating the service's code"
	ps.act("resolving", func() { cp.initPhase.Store(&resolving) })
	ps.act("generating", func() { cp.initPhase.Store(&generating) })
	ps.act("initialized", func() { cp.initPhase.Store(nil) })
	runPageScript(t, ps, nil, viewsPageScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(() => page.$("#highbay-draft-workspace"), "empty project did not render the welcome workspace");
expect(
  page.text("#highbay-welcome-heading") === "What would you like to build?",
  "unexpected welcome heading: " + page.text("#highbay-welcome-heading")
);
expect(page.win.location.href === origin + "/views", "the link stayed in the address: " + page.win.location.href);

await control(origin, "act", { key: "resolving" });
await until(
  () => page.$("#highbay-draft-progress") && page.text("#highbay-draft-progress").includes("Resolving the service's Go modules"),
  "the waiting page did not show initializer progress"
);
expect(
  page.$("#highbay-draft-progress").getAttribute("role") === "status",
  "initializer progress was not announced as status"
);
await control(origin, "act", { key: "generating" });
await until(
  () => page.text("#highbay-draft-progress").includes("Generating the service's code"),
  "the next initialization phase did not update live status"
);
await control(origin, "act", { key: "initialized" });
await until(() => !page.$("#highbay-draft-progress"), "completion did not clear initialization status");
expect(page.sent("POST", "/project/browser-session").length === 1, "clearing initialization replaced the browser session");

const first = await propose("chg-first", "Route refunds to a manager.", "Auto-approved", {
  examples: [
    { scenario: "Refund under $50", input_summary: "$40 subtotal", expected_outcome: "Auto-approved", verification_kind: "deterministic" },
    { scenario: "Courtesy note", input_summary: "Manager declines", expected_outcome: "Polite explanation", verification_kind: "model_judged" },
  ],
});
await until(
  () => page.$(".highbay-change-workspace")?.dataset.changeId === "chg-first",
  "the first proposal did not open automatically"
);
expect(!page.$("#highbay-preserved-section"), "empty preserved_behaviors rendered Keeps working");
expect(
  page.text("#highbay-examples-section").includes("Judged by AI") &&
    !page.text("#highbay-examples-section").includes("deterministic"),
  "examples did not reserve badge for model_judged only"
);

// Navigate to Board and verify 5 Kanban columns and second workstream.
checkControl(page, page.$("#highbay-nav-changes"), "Board navigation button");
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-kanban-board"), "Board did not render");
for (const col of ["planning", "up_next", "building", "ready_to_merge", "merged"]) {
  expect(page.$("#highbay-kanban-col-" + col), "missing Kanban column " + col);
}
await propose("chg-second", "Hold refunds for review.", "Held", {
  preserved_behaviors: ["Cross-tenant lookups return 404."],
});
await until(
  () => page.$$("#highbay-kanban-col-planning .highbay-kanban-card").length === 2,
  "second change did not appear in Planning"
);

// Open chg-second to verify populated Keeps working, then switch to chg-first via top-bar tab.
page.$("#highbay-open-change-chg-second").click();
await until(
  () => page.$(".highbay-change-workspace")?.dataset.changeId === "chg-second",
  "chg-second did not open"
);
expect(
  page.$("#highbay-preserved-section") &&
    page.text("#highbay-preserved-section").includes("Cross-tenant lookups return 404."),
  "populated preserved_behaviors did not render Keeps working"
);
page.$("#highbay-tab-change-chg-first").click();
await until(
  () => page.$(".highbay-change-workspace")?.dataset.changeId === "chg-first",
  "top-bar tab did not switch back to chg-first"
);

// Selecting non-draft option shows inline Updating plan… spinner and holds Agree; selecting draft_option cancels and folds cleanly.
const qId = first.ambiguities[0].id;
const nonDraft = page.$('[data-ambiguity-id="' + qId + '"][data-option="total_with_tax"]');
const inPlan = page.$('[data-ambiguity-id="' + qId + '"][data-option="subtotal_only"]');
expect(!page.text("#highbay-questions-section").includes("In the plan"), "In the plan badge was still shown");
expect(
  page.text("#highbay-plan-status-badge").includes("1 question left"),
  "unanswered plan did not show 1 question left status"
);
nonDraft.click();
await until(
  () =>
    page.$("#highbay-question-" + qId)?.dataset.updating === "true" &&
    page.text("#highbay-plan-status-badge").includes("Updating plan") &&
    page.$("#highbay-confirm-intent")?.disabled &&
    !page.$("#highbay-ask-switch"),
  "selecting non-draft option did not show inline Updating plan state with Agree disabled"
);
inPlan.click();
await until(
  () =>
    page.$("#highbay-question-" + qId)?.classList.contains("highbay-question-folded") &&
    page.text("#highbay-plan-status-badge").includes("Plan ready") &&
    !page.$("#highbay-confirm-intent").disabled,
  "answering with draft_option did not fold the question and mark Plan ready"
);
expect(page.sent("POST", "/team/messages").length === 0, "canceling back to draft_option before debounce sent unnecessary message");

// Inline example validation & Agree confirmation.
page.$("#highbay-toggle-pause").click();
await until(
  () => page.$("#highbay-toggle-pause")?.getAttribute("aria-pressed") === "true",
  "Pause builds toggle did not arm"
);
const exId = first.examples[0].id;
page.$("#highbay-edit-example-" + exId).click();
await until(
  () => page.$('input[data-example-id="' + exId + '"][data-field="expected_outcome"]'),
  "inline example expected_outcome input did not open"
);
const outcomeInput = page.$('input[data-example-id="' + exId + '"][data-field="expected_outcome"]');
page.type(outcomeInput, "   ");
await until(
  () => page.$("#highbay-confirm-intent").disabled,
  "blank example expected_outcome left Agree enabled"
);
page.type(outcomeInput, "Auto-approved immediately");
await until(
  () => !page.$("#highbay-confirm-intent").disabled,
  "valid example expected_outcome did not re-enable Agree"
);

checkControl(page, page.$("#highbay-confirm-intent"), "Agree button");
await control(origin, "hold", { key: "POST /changes/confirm" });
page.$("#highbay-confirm-intent").click();
expect(
  page.$("#highbay-confirm-intent").disabled &&
    page.text("#highbay-confirm-intent").includes("Agreeing"),
  "Agree showed no busy state"
);
await control(origin, "release", { key: "POST /changes/confirm" });
await until(() => !page.$("#highbay-agree-bar"), "Agree bar stayed visible after clean confirmation");
const confirmed = await readCard("chg-first");
expect(
  confirmed.status === "confirmed" && confirmed.confirmed_by === input.owner,
  "saved change did not record user confirmation: " + JSON.stringify(confirmed)
);

// Confirm chg-second too (builds start paused in pageControlPlane), then reorder Up next on Board.
page.$("#highbay-tab-change-chg-second").click();
await until(
  () => page.$(".highbay-change-workspace")?.dataset.changeId === "chg-second",
  "did not switch to chg-second"
);
const secondCard = await readCard("chg-second");
page.$('[data-ambiguity-id="' + secondCard.ambiguities[0].id + '"][data-option="subtotal_only"]').click();
await until(() => !page.$("#highbay-confirm-intent").disabled, "chg-second Agree did not enable");
page.$("#highbay-confirm-intent").click();
await until(() => !page.$("#highbay-agree-bar"), "chg-second did not confirm");

page.$("#highbay-nav-changes").click();
await until(
  () => page.$$("#highbay-kanban-col-up_next .highbay-kanban-card").length === 2,
  "confirmed changes did not queue in Up next"
);
const initialQueue = page.$$("#highbay-kanban-col-up_next .highbay-kanban-card").map((el) => el.dataset.changeId);
expect(
  JSON.stringify(initialQueue) === JSON.stringify(["chg-first", "chg-second"]),
  "unexpected initial Up next order: " + JSON.stringify(initialQueue)
);
page.$("#highbay-queue-up-chg-second").click();
await until(
  () =>
    JSON.stringify(
      page.$$("#highbay-kanban-col-up_next .highbay-kanban-card").map((el) => el.dataset.changeId)
    ) === JSON.stringify(["chg-second", "chg-first"]),
  "Up next reorder button did not move chg-second to #1"
);
page.$("#highbay-queue-hold-chg-first").click();
await until(
  () =>
    page.$$("#highbay-kanban-col-up_next .highbay-kanban-card").length === 1 &&
    page.$("#highbay-board-card-chg-first")?.dataset.column === "planning",
  "Hold did not move chg-first back to Planning"
);
page.close();
`)
}

// TestViewsPageOpensTheOnlyChangeDirectly opens a project with one saved change
// directly on its Change Workspace while keeping Board accessible in the bar.
func TestViewsPageOpensTheOnlyChangeDirectly(t *testing.T) {
	cp := pageControlPlane(t, Options{})
	guide := WithPrincipal(context.Background(), Principal{ID: pageOwner, CallerID: "guide", Kind: CallerGuide})
	mustPropose(t, cp, guide, "chg-only", "Route refunds to a manager.", refundAnalysis("Route refunds to a manager."))
	ps := startPageServer(t, cp)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(
  () => page.$(".highbay-change-workspace")?.dataset.changeId === "chg-only",
  "the single change did not open directly"
);
expect(!page.$("#highbay-kanban-board"), "the page showed the Board instead of the single change");
expect(
  page.$("#highbay-nav-changes") && page.$("#highbay-tab-change-chg-only")?.getAttribute("aria-current") === "page",
  "Studio bar did not offer Board and mark the active change tab"
);
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-board-card-chg-only"), "clicking Board did not show chg-only on the Board");
page.close();
`)
}

// TestViewsPageRecoversIncompleteQueuedBuildSetup verifies that when an
// automatic queued build saves open_build.json and then fails working-copy or
// role setup (including when Builder remains registered in state "ended" from a
// preceding build), the Change Workspace offers Retry build setup calling
// start_build with replaces.
func TestViewsPageRecoversIncompleteQueuedBuildSetup(t *testing.T) {
	cp := pageControlPlane(t, buildFixtureOptions(t, Options{}))
	user := WithPrincipal(context.Background(), Principal{ID: pageOwner, CallerID: pageUserID, Kind: CallerUser})
	proposed := saveProposedCardFixture(t, cp, pageOwner, "chg-build-recover", "Recover queued build setup.", refundAnalysis("Recover queued build setup."))
	proposed = attachBuildSnapshot(t, cp, proposed.ChangeID)
	confirmed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID:        proposed.ChangeID,
		RequestRevision: proposed.RequestRevision,
		Answers:         map[string]string{},
		Examples:        proposed.Examples,
	})
	require.NoError(t, err)
	saveStoredBuildFixture(t, cp, confirmed)
	read, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: confirmed.ChangeID})
	require.NoError(t, err)
	started, ok := read.Build.AsStarted()
	require.True(t, ok)

	ps := startPageServer(t, cp)
	runPageScript(t, ps, map[string]any{"startedAt": started.StartedAt}, viewsPageScriptHelpers+`
await control(origin, "reply", {
  key: "GET /team",
  status: 200,
  body: {
    team: "recover-team",
    channel: "#recover-team",
    chorus_status: "connected",
    roles: [
      { role: "guide", handle: "guide-recover", has_terminal: true, terminal_managed: true, state: "waiting", attention: "none", assignment: "no_work" },
      { role: "builder", handle: "builder-recover", has_terminal: false, terminal_managed: false, state: "ended", attention: "none", assignment: "unread" },
    ],
    saved_choices: {},
    dismissed_notices: [],
  },
});
const page = await openPage(origin, { link: input.link });
await until(
  () => page.$("#highbay-retry-build-setup") && !page.$("#highbay-retry-build-setup").disabled,
  "Change Workspace did not offer Retry build setup when leftover Builder from Build 1 was ended"
);
await control(origin, "reply", {
  key: "POST /changes/chg-build-recover/build",
  status: 200,
  body: { build: (await api(origin, "GET", "/changes/chg-build-recover/build", undefined, input.guide)).body.build },
});
page.$("#highbay-retry-build-setup").click();
await until(
  () => page.sent("POST", "/changes/chg-build-recover/build").length === 1,
  "clicking Retry build setup did not call start_build"
);
const sent = page.sent("POST", "/changes/chg-build-recover/build")[0];
expect(
  sent.body.replaces &&
    sent.body.replaces.change_id === "chg-build-recover" &&
    sent.body.replaces.started_at === input.startedAt,
  "Retry build setup did not pass replaces for the open build: " + JSON.stringify(sent.body)
);
page.close();
`)
}

// TestViewsPageValidatesDropTargetAndFindingsIdentity verifies that:
//  1. Replacing open_build.started_at while Drop confirmation is open closes
//     the dialog so the replacement build is never dropped without fresh consent.
//  2. Older TestFindings payloads never render under the current Tester verdict.
//  3. Reordering Up next preserves any queued updated revision of open_build.
func TestViewsPageValidatesDropTargetAndFindingsIdentity(t *testing.T) {
	for _, surface := range []string{"board", "change"} {
		t.Run("drop-"+surface, func(t *testing.T) {
			cp := newBuildControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
			cp.changesWait, cp.changesPoll = 400*time.Millisecond, 20*time.Millisecond
			user := asCaller(pageOwner, CallerUser)
			card := buildableChange(t, cp, "drop-original")
			buildableChange(t, cp, "later-change")
			first, err := cp.StartBuild(user, &genhighbay.StartBuildPayload{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision})
			require.NoError(t, err)
			ps := startPageServer(t, cp)
			ps.act("replace-open", func() {
				_, err := cp.StartBuild(user, &genhighbay.StartBuildPayload{
					ChangeID:        card.ChangeID,
					RequestRevision: card.RequestRevision,
					Replaces:        &genhighbay.ReplacedBuild{ChangeID: card.ChangeID, StartedAt: first.Build.StartedAt},
				})
				require.NoError(t, err)
			})
			runPageScript(t, ps, map[string]any{"original": first.Build.StartedAt, "surface": surface}, `
const page = await openPage(origin, { link: input.link });
await until(() => page.$("#highbay-open-change-drop-original"), "board did not show build card");
const listedStart = (r) => r.status === 200 ? JSON.parse(r.answer).open_build?.started_at : undefined;
await until(() => page.sent("GET", "/changes").some((r) => listedStart(r) === input.original), "page never read original build");
const isBoard = input.surface === "board";
if (!isBoard) {
  page.$("#highbay-open-change-drop-original").click();
}
const trigger = isBoard ? "#highbay-board-drop-build" : "#highbay-change-drop-build";
const submit = isBoard ? "#highbay-confirm-drop-build" : "#highbay-change-confirm-drop";
await until(() => page.$(trigger) && !page.$(trigger).disabled, "Drop button was not available");
page.$(trigger).click();
await until(() => page.$(submit) && page.$(submit).closest("dialog")?.hasAttribute("open"), "Drop dialog did not open");
await control(origin, "act", { key: "replace-open" });
const read = await api(origin, "GET", "/changes/drop-original/build", undefined, input.guide);
const next = read.body.build.started_at;
await until(() => page.sent("GET", "/changes").some((r) => listedStart(r) === next), "page did not observe replacement");
if (!isBoard) {
  await until(
    () => page.sent("GET", "/changes/drop-original/build").some((r) => r.status === 200 && JSON.parse(r.answer).build.started_at === next),
    "change workspace did not read replacement build"
  );
}
await until(
  () => !page.$(submit) || !page.$(submit).closest("dialog")?.hasAttribute("open"),
  "stale Drop dialog stayed open after started_at changed"
);
const state = await api(origin, "GET", "/changes/drop-original/build", undefined, input.guide);
expect(state.body.build.taking.state === "building", "replacement build stopped without consent");
page.close();
`)
		})
	}

	t.Run("findings-correlation-and-queue-preservation", func(t *testing.T) {
		cp := newBuildControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
		cp.changesWait, cp.changesPoll = 400*time.Millisecond, 20*time.Millisecond
		user := asCaller(pageOwner, CallerUser)
		card := buildableChange(t, cp, "verdict")
		saved := fixtureOpenBuild(t, cp, card, buildRolesBuilderAndTestWriter)
		saved.TestWriter = testWriterAssignment{
			State:     testsNeedChanges,
			CheckedAt: saved.StartedAt.Add(time.Second),
			Findings:  []string{"Current build verdict: cover manager refunds."},
		}
		cp.mu.Lock()
		err := cp.cards.saveOpenBuild(saved)
		cp.mu.Unlock()
		require.NoError(t, err)
		ps := startPageServer(t, cp)
		ps.act("queue-siblings", func() {
			refinedExamples := []*genhighbay.ExampleItem{{
				ID:               card.Examples[0].ID,
				Scenario:         card.Examples[0].Scenario,
				InputSummary:     card.Examples[0].InputSummary,
				ExpectedOutcome:  "Approved and logged for audit",
				VerificationKind: card.Examples[0].VerificationKind,
			}}
			_, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
				ChangeID:        card.ChangeID,
				RequestRevision: card.RequestRevision,
				Answers:         map[string]string{},
				Examples:        refinedExamples,
			})
			require.NoError(t, err)
			buildableChange(t, cp, "queued-1")
			buildableChange(t, cp, "queued-2")
			_, err = cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: true})
			require.NoError(t, err)
			_, err = cp.SetBuildQueue(user, &genhighbay.SetBuildQueuePayload{
				ChangeIds: []string{"verdict", "queued-1", "queued-2"},
			})
			require.NoError(t, err)
		})
		runPageScript(t, ps, map[string]any{
			"revision":      card.RequestRevision,
			"recentVerdict": saved.TestWriter.CheckedAt.Format(time.RFC3339Nano),
			"olderStart":    saved.StartedAt.Add(-time.Minute).Format(time.RFC3339Nano),
		}, viewsPageScriptHelpers+`
const path = "/changes/verdict/build/findings";
const older = "OLDER BUILD VERDICT: restore removed paper receipt.";
for (let i = 0; i < 3; i++) {
  await control(origin, "reply", {
    key: "GET " + path,
    status: 200,
    body: {
      change_id: "verdict",
      request_revision: input.revision,
      started_at: input.olderStart,
      report: 0,
      checked_at: input.recentVerdict,
      findings: [older],
    },
  });
}
const page = await openPage(origin, { link: input.link });
await until(() => page.$("#highbay-build-findings"), "current build verdict disclosure did not render");
await until(
  () => page.sent("GET", path).some((r) => r.status === 200 && JSON.parse(r.answer).started_at === input.olderStart),
  "fixture did not deliver older findings response"
);
await sleep(120);
expect(
  !page.text("#highbay-build-findings").includes(older),
  "previous build findings rendered under current verdict"
);

// Verify reordering Up next preserves an open_build change_id that is simultaneously queued.
await control(origin, "act", { key: "queue-siblings" });
await until(() => page.$("#highbay-nav-changes"), "Board button did not appear");
page.$("#highbay-nav-changes").click();
await until(
  () =>
    page.$("#highbay-queue-up-queued-2") &&
    page.text("#highbay-board-card-verdict").includes("Updated plan queued"),
  "Kanban board did not render Up next items and Updated plan queued badge"
);
page.$("#highbay-queue-up-queued-2").click();
await until(
  () => page.sent("PUT", "/builds/queue").length === 1,
  "reordering Up next did not send PUT /builds/queue"
);
expect(
  JSON.stringify(page.sent("PUT", "/builds/queue")[0].body.change_ids) ===
    JSON.stringify(["verdict", "queued-2", "queued-1"]),
  "reordering Up next dropped open_build's queued revision: " +
    JSON.stringify(page.sent("PUT", "/builds/queue")[0].body)
);
page.close();
`)
	})
}

// TestViewsPageBuildingAndSteeringUX verifies the dedicated post-Agree Building
// view, 4-step <progress> track, Agreed plan sibling tab + Diagram jump,
// active-build-only recipient steering (Message buttons, recipient selector,
// @role prefixes, and incompatible Change context clearing), and intuitive
// Stop build… recovery without dead-ending on dropped provenance.
func TestViewsPageBuildingAndSteeringUX(t *testing.T) {
	t.Parallel()
	builderStep := "Implementing refund cap"
	testerStep := "Writing manager approval test"
	team := &teamServiceFixture{
		snapshot: genhighbay.TeamSnapshot{
			Team: "build-team", Channel: "#build-team", ChorusStatus: "connected",
			Roles: []*genhighbay.TeamRoleState{
				{Role: "guide", Handle: "guide-b", State: "waiting", Attention: "none", Assignment: "no_work"},
				{Role: "builder", Handle: "builder-b", State: "working", Activity: &builderStep, Attention: "none", Assignment: "nothing_owed"},
				{Role: "test_writer", Handle: "tester-b", State: "working", Activity: &testerStep, Attention: "none", Assignment: "nothing_owed"},
			},
		},
		conversation: genhighbay.TeamConversation{
			Team: "build-team", Channel: "#build-team", ChorusStatus: "connected",
			Messages: []*genhighbay.TeamMessage{
				{
					ID: "#build-team:1", Target: "#build-team", Seq: 1,
					Sender: "builder-b", SenderRole: "builder",
					Text:     "Wired RefundOrder endpoint and checking edge cases.",
					SentAtMs: 1700000001000,
				},
			},
		},
	}
	nextSeq := 1
	team.send = func(_ context.Context, p *genhighbay.SendTeamMessagePayload) (*genhighbay.TeamMessage, error) {
		team.mu.Lock()
		defer team.mu.Unlock()
		nextSeq++
		prefix := "@guide-b "
		switch p.To {
		case "builder":
			prefix = "@builder-b "
		case "test_writer":
			prefix = "@tester-b "
		case "team":
			prefix = ""
		}
		msg := &genhighbay.TeamMessage{
			ID:         fmt.Sprintf("#build-team:%d", nextSeq),
			Target:     "#build-team",
			Seq:        nextSeq,
			Sender:     "you",
			SenderRole: "you",
			Text:       prefix + p.Text,
			SentAtMs:   int64(1700000000000 + nextSeq*1000),
		}
		team.conversation.Messages = append(append([]*genhighbay.TeamMessage(nil), team.conversation.Messages...), msg)
		return msg, nil
	}

	cp := newBuildControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: team}})
	cp.changesWait, cp.changesPoll = 400*time.Millisecond, 20*time.Millisecond
	card := saveBuildStoryCard(t, cp, "chg-building", StatusNeedsConfirmation, refundStory("Refund over the limit"))
	rec := loadMetadataRecord(t, cp, card.ChangeID)
	rec.architecture.SystemName = "Shop"
	rec.architecture.Containers = []*genhighbay.C4ContainerItem{
		{ID: "svc-shop", Name: "Shop API", Kind: "service", Description: "Handles order refunds"},
	}
	saveMetadataRecord(t, cp, rec)

	user := asCaller(pageOwner, CallerUser)
	_, err := cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: false})
	require.NoError(t, err)

	verifs := newPageVerifications(cp)
	verifs.set(&genhighbay.VerificationStatusResult{
		RunID:           "run-stale-prev",
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
		CandidateCommit: strings.Repeat("a", 40),
		SuiteCommit:     strings.Repeat("b", 40),
		AcceptedAt:      "2026-10-31T12:00:00Z",
		InputsCurrent:   false,
		TestSource:      genhighbay.NewTestSourceEvaluator(&genhighbay.OperatorEvaluatorTests{}),
		State: genhighbay.NewStateCompleted(&genhighbay.VerificationCompleted{
			SuiteID:     "refunds_acceptance",
			Environment: "sim",
			Report: &genhighbay.BuilderVerificationReport{
				ReportDigest: strings.Repeat("c", 64),
				Passed:       false,
				Counts:       &genhighbay.VerificationCounts{Required: 1, Failed: 1},
				Scenarios: []*genhighbay.VerificationScenario{
					{
						ID:      card.Examples[0].Scenario,
						Outcome: "failed",
						Checks:  []*genhighbay.VerificationCheck{{Name: "cap", Passed: false}},
					},
				},
			},
		}),
	})
	verifs.list(card.ChangeID, "run-stale-prev")

	ps := startPageServer(t, verifs)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+`
const page = await openPage(origin, { link: input.link });

// 1. Before Agree (no open_build), registered worker roles do NOT expose recipient routing in the composer,
//    and typing "@builder ..." sends to "guide" preserving the literal "@builder" text in the feed (#254).
await until(
  () => page.$(".highbay-change-workspace")?.dataset.changeId === "chg-building" && page.$("#highbay-confirm-intent"),
  "unconfirmed chg-building did not open with Agree button"
);
expect(
  !page.$("#highbay-confirmed-mode-tabs") && !page.$("#highbay-composer-recipients"),
  "unconfirmed card showed Building mode tabs or worker recipient selector without an open build"
);
const beforePreBuildSend = page.sent("POST", "/team/messages").length;
page.type(page.$("#highbay-composer-input"), "@builder pre-build check");
await until(() => !page.$("#highbay-composer-send").disabled, "pre-build Send button stayed disabled");
page.$("#highbay-composer-send").click();
await until(
  () =>
    page.sent("POST", "/team/messages").length === beforePreBuildSend + 1 &&
    page.sent("POST", "/team/messages")[beforePreBuildSend].status === 201 &&
    page.text("#highbay-conversation-messages").includes("@builder pre-build check"),
  "pre-build @builder message was misrouted or stripped '@builder' from the conversation feed: " +
    page.text("#highbay-conversation-messages")
);
expect(
  page.sent("POST", "/team/messages")[beforePreBuildSend].body.to === "guide" &&
    page.sent("POST", "/team/messages")[beforePreBuildSend].body.text === "@builder pre-build check",
  "pre-build @builder message did not target guide with intact text: " +
    JSON.stringify(page.sent("POST", "/team/messages")[beforePreBuildSend].body)
);

// 2. Clicking Agree switches immediately to the dedicated Building view and starts the queued build.
page.$("#highbay-confirm-intent").click();
await until(
  () =>
    page.$("#highbay-mode-building")?.getAttribute("aria-selected") === "true" &&
    page.$("#highbay-building-panel") &&
    !page.$("#highbay-building-panel").hasAttribute("hidden") &&
    page.$("#highbay-plan-panel")?.hasAttribute("hidden") &&
    !page.$("#highbay-examples-section"),
  "clicking Agree did not switch immediately to dedicated Building view hiding planning prose"
);
await until(
  () =>
    page.$("#highbay-build-overview-card") &&
    page.$("#highbay-build-progress-bar") &&
    page.$("#highbay-build-milestones") &&
    page.$("#highbay-change-drop-build")?.textContent.includes("Stop build") &&
    page.$("#highbay-rebuild-change")?.textContent.includes("Restart build") &&
    page.$("#highbay-worker-cards") &&
    page.text("#highbay-worker-cards").includes("Implementing refund cap") &&
    page.text("#highbay-worker-cards").includes("Writing manager approval test") &&
    page.text("#highbay-worker-cards").includes("Wired RefundOrder endpoint") &&
    page.$("#highbay-message-builder") &&
    page.$("#highbay-message-tester") &&
    page.$("#highbay-composer-recipients"),
  "active build did not render progress bar, Stop/Restart labels, live worker activity, Message buttons, and recipient selector"
);
// Step 4 (Verification) and Scenarios badges ignore stale historical verification runs (#255.3).
const verifyStepEl = page.$$("#highbay-build-milestones .highbay-milestone-step")[3];
expect(
  verifyStepEl?.dataset.state === "pending" &&
    verifyStepEl.textContent.includes("Runs after checks") &&
    !verifyStepEl.textContent.includes("failed") &&
    !page.text(".highbay-required-scenarios-row").includes("✕"),
  "Step 4 Verification or Scenarios badges leaked a stale historical run into the active build progress track: " +
    (verifyStepEl ? verifyStepEl.outerHTML : "missing")
);

// 3. Diagram button jumps to Agreed plan with architecture open; ArrowLeft on tablist returns to Building.
page.$("#highbay-view-architecture").click();
await until(
  () =>
    page.$("#highbay-mode-plan")?.getAttribute("aria-selected") === "true" &&
    page.$("#highbay-architecture-disclosure")?.hasAttribute("open") &&
    page.text("#highbay-architecture-disclosure").includes("Shop API"),
  "Diagram button did not switch to Agreed plan and render architecture preview"
);
page.$("#highbay-mode-plan").dispatchEvent(
  new page.win.KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true, cancelable: true })
);
await until(
  () =>
    page.$("#highbay-mode-building")?.getAttribute("aria-selected") === "true" &&
    !page.$("#highbay-building-panel").hasAttribute("hidden"),
  "ArrowLeft on Agreed plan tab did not switch back to Building view"
);

// 4. Active-build worker steering: attach Architect-only Change context, click Message on Builder card
//    (clears incompatible context, selects Builder, focuses composer), send to Builder, then use @tester prefix.
page.$("#highbay-composer-attach-btn").click();
await until(() => page.$("#highbay-composer-attach-menu"), "+ Attach menu did not open");
page.$('#highbay-composer-attach-menu [data-context-key="change:chg-building"]').click();
await until(() => page.$("#highbay-composer-context-chip"), "Change context chip did not attach");

page.$("#highbay-message-builder").click();
await until(
  () =>
    page.$("#highbay-recipient-builder")?.getAttribute("aria-checked") === "true" &&
    !page.$("#highbay-composer-context-chip") &&
    page.doc.activeElement === page.$("#highbay-composer-input"),
  "clicking Message on Builder card did not select Builder, clear incompatible Change context, and focus composer"
);

const beforeBuilderSend = page.sent("POST", "/team/messages").length;
page.type(page.$("#highbay-composer-input"), "Use integer cents for the refund cap");
await until(() => !page.$("#highbay-composer-send").disabled, "Send button stayed disabled");
page.$("#highbay-composer-send").click();
await until(
  () =>
    page.sent("POST", "/team/messages").length === beforeBuilderSend + 1 &&
    page.sent("POST", "/team/messages")[beforeBuilderSend].status === 201,
  "sending Builder steering message did not succeed"
);
const builderPayload = page.sent("POST", "/team/messages")[beforeBuilderSend].body;
expect(
  builderPayload.to === "builder" &&
    builderPayload.text === "Use integer cents for the refund cap" &&
    builderPayload.context === undefined,
  "Builder message payload mismatch: " + JSON.stringify(builderPayload)
);
await until(
  () => page.text("#highbay-conversation-messages").includes("Builder") && page.text("#highbay-conversation-messages").includes("Use integer cents"),
  "sent Builder message did not render recipient badge in conversation"
);

const beforeTesterSend = page.sent("POST", "/team/messages").length;
page.type(page.$("#highbay-composer-input"), "@tester cover negative refund amounts");
page.$("#highbay-composer-send").click();
await until(
  () =>
    page.sent("POST", "/team/messages").length === beforeTesterSend + 1 &&
    page.sent("POST", "/team/messages")[beforeTesterSend].status === 201,
  "sending @tester shorthand message did not succeed"
);
const testerPayload = page.sent("POST", "/team/messages")[beforeTesterSend].body;
expect(
  testerPayload.to === "test_writer" && testerPayload.text === "cover negative refund amounts",
  "@tester shorthand did not route to test_writer with stripped prefix: " + JSON.stringify(testerPayload)
);

// 5. Stop build… opens intuitive confirmation dialog, stops the build, hides worker recipient selector,
//    falls back a previously selected Builder draft to guide on send, and surfaces Ask Architect to refresh plan.
page.$("#highbay-recipient-builder").click();
await until(
  () => page.$("#highbay-recipient-builder")?.getAttribute("aria-checked") === "true",
  "Builder recipient did not select before stopping build"
);
page.type(page.$("#highbay-composer-input"), "Post-stop fallback check");
page.$("#highbay-change-drop-build").click();
await until(
  () =>
    page.$("#highbay-change-drop-dialog")?.hasAttribute("open") &&
    page.text("#highbay-change-drop-dialog").includes("Stop this build?") &&
    page.$("#highbay-change-confirm-drop")?.textContent.trim() === "Stop build",
  "Stop build… did not open Stop this build? confirmation dialog"
);
page.$("#highbay-change-confirm-drop").click();
await until(
  () =>
    page.sent("POST", "/changes/chg-building/build/drop").filter((r) => r.status === 200).length === 1 &&
    !page.$("#highbay-composer-recipients") &&
    Boolean(page.$("#highbay-ask-refresh-after-drop")),
  "confirming Stop build did not drop the build, hide worker recipient routing, and surface Ask Architect to refresh plan"
);
const beforePostStopSend = page.sent("POST", "/team/messages").length;
page.$("#highbay-composer-send").click();
await until(
  () =>
    page.sent("POST", "/team/messages").length === beforePostStopSend + 1 &&
    page.sent("POST", "/team/messages")[beforePostStopSend].status === 201,
  "sending post-stop message did not succeed"
);
expect(
  page.sent("POST", "/team/messages")[beforePostStopSend].body.to === "guide" &&
    page.sent("POST", "/team/messages")[beforePostStopSend].body.text === "Post-stop fallback check",
  "post-stop message with prior Builder selection did not fall back to guide: " +
    JSON.stringify(page.sent("POST", "/team/messages")[beforePostStopSend].body)
);
page.close();
`)
}
