// These tests follow saved verification, approval, and live-trial controls through the served page.
package controlplane

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// verificationPageFixture exposes saved run observations and the outcomes of
// exact-target actions. The operation tests cover the server's admission rules.
type verificationPageFixture struct {
	*ControlPlane
	mu       sync.Mutex
	target   *genhighbay.BuildTargetProgress
	current  *genhighbay.VerificationReviewResult
	earlier  *genhighbay.VerificationReviewResult
	previous *genhighbay.VerifiedBuildTarget
	tip      string
	approval *genhighbay.PromotionApproval
	merged   *genhighbay.MergedBranch
	live     genhighbay.LiveTargetLifecycle
	model    *genhighbay.ModelConnection
	roles    []*genhighbay.TeamRoleState

	// prepareUnavailable makes the first preparation fail before the destination is confirmed.
	prepareUnavailable bool

	// startFailure makes the next accepted live start fail with this message.
	startFailure string
}

// TestViewsPageKeepsApprovalOnTheExactRun selects an earlier report, then
// retries a refused merge using the saved approval and the newly observed tip.
func TestViewsPageKeepsApprovalOnTheExactRun(t *testing.T) {
	t.Parallel()
	fixture := newVerificationPageFixture(t)
	fixture.prepareUnavailable = true
	user := asCaller(pageOwner, CallerUser)
	guide := asCaller(pageOwner, CallerGuide)
	agreed := mustGetChange(t, fixture.ControlPlane, user, fixture.current.ChangeID)
	require.NotEmpty(t, agreed.Examples)
	payload := revisionPayload(agreed.ChangeID, agreed.RequestRevision, "Record the delivery location", agreed.Examples[0].ID)
	revised, err := testchange.OpenedDesignCard(fixture.ReviseChange(guide, payload))
	require.NoError(t, err)
	require.NotNil(t, revised.ProposedRevision)
	err = fixture.DeferProposal(user, &genhighbay.ChangeRevision{
		ChangeID: revised.ChangeID, RequestRevision: revised.ProposedRevision.RequestRevision,
	})
	require.NoError(t, err)
	failed, ok := fixture.earlier.State.AsCompleted()
	require.True(t, ok)
	failed.Report.Counts.Required, failed.Report.Counts.Passed = 2, 1
	failed.Report.Scenarios = []*genhighbay.VerificationScenario{
		{ID: "refund_limit", Outcome: "failed", Error: new("A refund above the limit was accepted.")},
		{ID: "holdout_01", Outcome: "passed"},
	}
	fixture.earlier.Review.StoryContext = genhighbay.NewRunStoryEvidenceRecorded(&genhighbay.RecordedRunStory{
		BuildNumber: 1, BuildStartedAt: fixture.earlier.AcceptedAt,
		Stories: []*genhighbay.StorySummary{}, CheckedServices: []string{}, ChangedFlowKeys: []string{},
		Mapping: genhighbay.NewRunStoryTestMappingNotRecordedForEvaluator(&genhighbay.RunEvaluatorMappingUnknown{}),
		TestCoverage: genhighbay.NewRunTestCoverageEvidenceRecorded(&genhighbay.RecordedTestCoverage{
			Report: 1, Answers: []*genhighbay.ConfirmedAnswer{}, Examples: []*genhighbay.AcceptanceExample{},
			CoverageStatements: []*genhighbay.TestCoverageStatement{{
				Scenario: "refund_limit", Explanation: "The refund limit is enforced.", QuestionIds: []genhighbay.TestCoverageReference{},
				ExampleIds: []genhighbay.TestCoverageReference{},
			}},
		}),
	})
	ps := startPageServer(t, fixture)
	runPageScript(t, ps, map[string]any{
		"change": fixture.current.ChangeID, "run": fixture.current.RunID, "earlier": fixture.earlier.RunID,
		"tip": fixture.tip, "newTip": strings.Repeat("e", 40),
		"review":      mergeReviewID(fixture.current.RunID, fixture.tip),
		"newReview":   mergeReviewID(fixture.current.RunID, strings.Repeat("e", 40)),
		"agreedTitle": agreed.Summary, "keptTitle": revised.ProposedRevision.Summary,
	}, `
const dialog = (page) => page.$('main[data-view="verdict"]');
// A button acts only when it is neither disabled nor waiting (aria-disabled).
const findButton = (page, text) => page.$$("button").find(button => button.textContent.trim() === text &&
  !button.disabled && button.getAttribute("aria-disabled") !== "true");
const link = (page, text) => page.$$("main a").find(item => item.textContent.trim() === text);
const search = "?change=" + input.change + "&verdict=" + input.run;
const prepare = "/verifications/" + input.run + "/merge-review";
let page = await openPage(origin, {link: input.link, search});
await until(() => page.text(".verification-destination").includes("Could not check the merge destination."),
  "the decision area did not explain the missing destination");
const recoverReview = findButton(page, "Retry comparison");
expect(recoverReview && recoverReview.closest(".verification-destination") && !findButton(page, "Approve and merge"),
  "the unprepared decision lost its inline review action or offered approval");
expect(page.sent("POST", prepare).length === 1, "automatic preparation started more than once");
const fetchPage = page.win.fetch;
let finishPreparation;
const heldPreparation = new Promise(resolve => { finishPreparation = resolve; });
page.win.fetch = async (url, init) => {
  const response = await fetchPage(url, init);
  if (init?.method === "POST" && new URL(url, page.win.location.href).pathname === prepare) await heldPreparation;
  return response;
};
recoverReview.focus();
recoverReview.click();
const closePending = await until(() => page.$('button[aria-label="Close Review changes"]'), "retry did not open the pane");
await until(() => page.text(".dp-body [role=status]").includes("Preparing the merge comparison"), "retry did not show its pending state");
// Until the comparison is read, Approve and merge waits, keeping focus. This
// press must send nothing; the approval count is checked once the comparison
// has been read.
const waitingApprove = page.$$("button").find(button => button.textContent.trim() === "Approve and merge");
expect(waitingApprove && !waitingApprove.disabled && waitingApprove.getAttribute("aria-disabled") === "true",
  "Approve and merge did not wait for the merge comparison");
waitingApprove.click();
const evidence = link(page, "Evidence & runs");
evidence.focus();
closePending.click();
await until(() => !page.$('button[aria-label="Close Review changes"]'), "closing during preparation left the pane open");
await new Promise(resolve => page.win.requestAnimationFrame(resolve));
expect(page.doc.activeElement === evidence, "closing during preparation took focus from Evidence & runs");
finishPreparation();
const readyReview = await until(() => findButton(page, "Review changes"), "the closed comparison did not finish preparing");
expect(page.doc.activeElement === evidence, "finishing preparation took focus from Evidence & runs");
readyReview.focus();
readyReview.click();
await until(() => page.$('button[aria-label="Open refund.txt"]'), "Review changes did not retry preparation");
expect(page.sent("POST", prepare).length === 2, "the explicit retry did not issue one preparation");
page.$('button[aria-label="Close Review changes"]').click();
await until(() => page.doc.activeElement === readyReview, "closing the recovered comparison lost the review button");
const approve = await until(() => findButton(page, "Approve and merge"), "the exact current passed result was not actionable");
expect(page.$(".verification-destination code").textContent === "main" &&
  approve.closest('[aria-label="Decision"]').querySelector("button") === readyReview,
  "the current destination and review must come before the merge action");
expect(page.text("main h1") === "1 scenario passed", "the verdict did not show the current result");
link(page, "Evidence & runs").click();
const picker = await until(() => page.$('main[data-view="verdict"] .verification-evidence [role="combobox"]'), "the run picker did not open");
picker.focus();
picker.dispatchEvent(new page.win.KeyboardEvent("keydown", {key: "Enter", bubbles: true}));
const earlierOption = await until(() => page.$$('[role="option"]').find(el => el.getAttribute("aria-selected") === "false"), "the earlier run option did not open");
earlierOption.focus();
earlierOption.dispatchEvent(new page.win.KeyboardEvent("keydown", {key: "Enter", bubbles: true}));
await until(() => page.text("main").includes("1 scenario failed"), "the earlier report did not reopen");
expect(page.win.location.search.includes("verdict=" + input.run) && page.win.location.search.includes("tab=evidence") && page.win.location.search.includes("run=" + input.earlier),
  "the evidence address lost the originating verdict or the selected check");
expect(!findButton(page, "Approve and merge"), "the earlier failed report offered approval");
expect(!page.text("main").includes("holdout_01"), "the report leaked the anonymous scenario identifier");
expect(page.text('li[data-outcome="failed"] div p:first-child') === "A refund above the limit was accepted.",
  "the failed scenario did not lead with its observed failure");
let attemptedDetails;
let refuseDetails;
Object.defineProperty(page.win.navigator, "clipboard", { configurable: true, value: {
  writeText(value) {
    attemptedDetails = value;
    return new Promise((_, reject) => { refuseDetails = () => reject(new page.win.DOMException("Clipboard unavailable", "NotAllowedError")); });
  },
}});
const copy = () => findButton(page, "Copy technical details");
const detailRecovery = '#highbay-verification-copy-recovery[open]';
expect(!page.$(detailRecovery), "technical details were exposed before an explicit copy attempt");
copy().focus();
copy().click();
refuseDetails();
const details = await until(() => page.$(detailRecovery), "a refused copy lost the technical details");
const selected = details.querySelector("textarea");
expect(selected?.readOnly && selected.value === attemptedDetails &&
  attemptedDetails.startsWith("Check: " + input.earlier + "\n") &&
  attemptedDetails.includes("Report digest:") && attemptedDetails.includes("Service binaries:"),
  "manual copy did not preserve the earlier run's exact attempted details");
expect(page.doc.activeElement === selected && selected.selectionStart === 0 && selected.selectionEnd === attemptedDetails.length,
  "manual copy did not select the earlier run's details");
details.querySelector('button[aria-label="Close Copy technical details"]').click();
await until(() => page.doc.activeElement === copy(), "closing manual copy did not return to the initiating button");
copy().click();
const selectedRun = page.$('.verification-evidence [role="combobox"]');
selectedRun.focus();
refuseDetails();
await until(() => page.text('.verification-evidence [role="status"]').includes("Couldn't copy technical details."),
  "the refused copy did not explain the failure beside the original action");
expect(!page.$(detailRecovery) && page.doc.activeElement === selectedRun,
  "a late refusal took focus away from the run picker on the same Evidence page");
copy().focus();
copy().click();
link(page, "Overview").click();
const restored = await until(() => findButton(page, "Approve and merge"), "returning to Overview did not reopen the current run");
expect(page.win.location.search === search, "returning to Overview changed which run was selected");
refuseDetails();
await new Promise(resolve => setTimeout(resolve, 0));
expect(!page.$(detailRecovery) && page.sent("POST", "/team/messages").length === 0,
  "a late refusal opened recovery on another screen or sent a message");
const open = await until(() => findButton(page, "Review changes"), "the comparison had no route from Validate");
const prepareCount = page.sent("POST", prepare).length;
open.focus();
open.click();
const path = await until(() => page.$('button[aria-label="Open refund.txt"]'), "the comparison did not open its first page");
expect(page.sent("POST", prepare).length === prepareCount, "opening a ready comparison prepared it again");
const searchField = page.$('input[aria-label="Search changed paths"]');
const setSearch = Object.getOwnPropertyDescriptor(page.win.HTMLInputElement.prototype, "value").set;
setSearch.call(searchField, "not-a-changed-file");
searchField.dispatchEvent(new page.win.Event("input", {bubbles: true}));
findButton(page, "Search").click();
const clear = await until(() => findButton(page, "Clear search"), "the empty search did not offer to clear its query");
expect(page.text(".file-review-list").includes("No changed files match this search.") && !path.isConnected,
  "the empty search kept showing paths from the earlier page");
clear.focus();
clear.click();
const restoredPath = await until(() => page.$('button[aria-label="Open refund.txt"]'), "clearing the query did not restore the first page");
expect(searchField.value === "" && page.doc.activeElement === searchField, "clearing the query lost focus on its search field");
restoredPath.focus();
restoredPath.click();
await until(() => page.text(".merge-review-file").includes("Apply the refund limit."), "the file diff did not show proposed text");
findButton(page, "Before").focus();
await until(() => page.text('[role="tabpanel"]:not([hidden])').includes("This file is added."), "Before did not show absence");
findButton(page, "After").focus();
await until(() => page.text('[role="tabpanel"]:not([hidden])').includes("Apply the refund limit."), "After did not show the proposed file");
page.$('button[aria-label="Back to files"]').click();
await until(() => page.doc.activeElement === restoredPath, "returning to the file list did not restore the opened path");
findButton(page, "Next files").click();
await until(() => page.$('button[aria-label="Open tests.txt"]'), "the next page of the same comparison did not open");
expect(!page.$('button[aria-label="Open refund.txt"]'), "moving forward appended the previous page");
findButton(page, "Previous files").click();
await until(() => page.$('button[aria-label="Open refund.txt"]'), "the previous page did not return");

async function staleNextPage(moveFocus) {
  let releaseList;
  const files = "/merge-reviews/" + input.review + "/files";
  const staleID = (input.review[0] === "0" ? "1" : "0") + input.review.slice(1);
  page.win.fetch = async (url, init) => {
    if (new URL(url, page.win.location.href).pathname.endsWith(files)) {
      await new Promise(resolve => { releaseList = resolve; });
      return fetchPage(String(url).replace(files, "/merge-reviews/" + staleID + "/files"), init);
    }
    return fetchPage(url, init);
  };
  const next = findButton(page, "Next files");
  next.focus();
  next.click();
  await until(() => releaseList !== undefined, "the next page request did not start");
  const outside = link(page, "Evidence & runs");
  if (moveFocus) outside.focus();
  releaseList();
  const blocked = await until(() => page.$$(".dp-body [role=status]").find(status =>
    status.textContent.includes("The merge comparison changed")), "the stale reply did not reach the pane");
  expect(page.doc.activeElement === (moveFocus ? outside : blocked),
    moveFocus ? "the stale reply took focus from Evidence & runs" : "the stale reply lost pane focus");

  let releaseRefresh;
  const heldRefresh = new Promise(resolve => { releaseRefresh = resolve; });
  page.win.fetch = async (url, init) => {
    const response = await fetchPage(url, init);
    if (init?.method === "POST" && new URL(url, page.win.location.href).pathname === prepare) await heldRefresh;
    return response;
  };
  const refresh = findButton(page, "Refresh comparison");
  refresh.focus();
  refresh.click();
  const preparing = await until(() => page.$$(".dp-body [role=status]").find(status =>
    status.textContent.includes("Preparing the merge comparison")), "Refresh did not show its pending state");
  expect(page.doc.activeElement === preparing, "Refresh lost focus when its button disappeared");
  if (moveFocus) outside.focus();
  releaseRefresh();
  await until(() => page.$('button[aria-label="Open refund.txt"]'), "Refresh did not restore the first page");
  expect(page.doc.activeElement === (moveFocus ? outside : page.$(".dp-body h3")),
    moveFocus ? "Refresh took focus from Evidence & runs" : "Refresh did not focus Changed files");
  page.win.fetch = fetchPage;
}

await staleNextPage(false);
await staleNextPage(true);
const closeReview = page.$('button[aria-label="Close Review changes"]');
closeReview.focus();
closeReview.click();
await until(() => page.doc.activeElement === open, "closing the comparison did not return to its opener");
expect(page.sent("POST", "/changes/" + input.change + "/approve-and-merge").length === 0,
  "pressing Approve and merge before the comparison was read, or reading the comparison, posted an approval");
open.click();
const openFile = await until(() => page.$('button[aria-label="Open refund.txt"]'), "the comparison did not reopen");
openFile.click();
await until(() => page.text(".merge-review-file").includes("Apply the refund limit."), "the comparison file did not reopen");
restored.click();
const initial = await until(() => page.sent("POST", "/changes/" + input.change + "/approve-and-merge")[0],
  "the current passed run was not sent for approval");
expect(initial.body.run_id === input.run && initial.body.review_id === input.review,
  "approval did not name the exact run and reviewed comparison");
await until(() => dialog(page) && page.text("main").includes("Your approval is saved.") &&
  page.text("main").includes("The branch moved"), "the refused merge did not retain the approval or explain the refusal");
await until(() => page.text("[data-detail-pane] .dp-sub").includes(input.newTip.slice(0, 8)) && page.$('button[aria-label="Open refund.txt"]'),
  "the open comparison did not show the new destination");
expect(!page.$(".merge-review-file"), "the new comparison carried over the old file selection");
expect(findButton(page, "Review changes") === open, "changing the destination replaced the review button");
page.$('button[aria-label="Close Review changes"]').click();
await until(() => page.doc.activeElement === open, "closing after the destination changed lost keyboard focus");
expect(!findButton(page, "Approve and merge"), "the saved approval offered to approve again");
page.close();

page = await openPage(origin, {link: input.link + "-1", search});
const merge = await until(() => findButton(page, "Merge"), "reopening the approved run lost its retry");
expect(page.text("main").includes(input.newTip.slice(0, 8)), "the retry did not show the new destination commit");
merge.click();
const retry = await until(() => page.sent("POST", "/changes/" + input.change + "/merge")[0], "retry did not send Merge");
expect(retry.body.run_id === input.run && retry.body.review_id === input.newReview,
  "retry did not use the new comparison with the saved approval");
expect(page.sent("POST", "/changes/" + input.change + "/approve-and-merge").length === 0,
  "retry recorded approval again");
await until(() => page.$('main[data-view="project"]') && page.text(".project-merge-notice").includes("Merged into main"),
  "the landed result did not return home to Project Home with merge confirmation");
const doc = link(page, "Read merged design doc");
expect(doc?.search.includes("section=review-and-verification"), "the merge confirmation did not link to its repository evidence");
page.close();

page = await openPage(origin, {link: input.link + "-2"});
const landed = await until(() => page.$('section[aria-label="Merged"] a[href="/views' + search + '"]'),
  "Project did not retain the exact landed verdict link");
expect(page.text('section[aria-label="Requests and designs"]').includes(input.keptTitle),
  "Work did not keep the newer proposal beside the merged result");
landed.click();
await until(() => page.text("main h1") === "Merged into main", "the saved merge was lost after reopening from Project");
expect(page.text(".workspace-subject") === input.agreedTitle,
  "the merged header named the newer kept proposal: " + page.text(".workspace-subject"));
expect(page.win.document.title.startsWith(input.agreedTitle + " · "),
  "the browser title did not name the exact merged agreement");
expect(link(page, "Back to project") && !link(page, "Review the next proposal"),
  "the merged verdict prompted for a proposal the person kept for later");
page.close();
`)
}

// TestViewsPageKeepsSupersededApprovalReadable opens an earlier approval after
// a new verification has replaced that run as the target's merge choice.
func TestViewsPageKeepsSupersededApprovalReadable(t *testing.T) {
	t.Parallel()
	fixture := newVerificationPageFixture(t)
	original := fixture.current
	_, err := fixture.ApproveAndMerge(t.Context(), &genhighbay.ApproveAndMergePayload{RunID: original.RunID})
	require.ErrorContains(t, err, "The branch moved")
	fixture.earlier = original
	fixture.current = pageVerification("newer-result", original.TargetID, original.Agreements, true)
	fixture.target.Verification.LatestAttempt.RunID = fixture.current.RunID
	ps := startPageServer(t, fixture)
	runPageScript(t, ps, map[string]any{"change": original.ChangeID, "earlier": original.RunID}, `
const page = await openPage(origin, {link: input.link, search: "?change=" + input.change + "&verdict=" + input.earlier});
await until(() => page.$('main[data-view="verdict"]'), "the earlier approved result did not open");
expect(!page.$$("main button").some(button => button.textContent.trim() === "Merge"),
  "the superseded result still offered to retry its merge");
expect(page.text("main h1") === "Approval on record", "the earlier approval still claimed a pending merge");
const evidenceTab = page.$$(".verdict-tabs a").find(link => link.textContent.trim() === "Evidence & runs");
expect(evidenceTab !== undefined, "the superseded result lost its evidence tab");
evidenceTab.click();
const recorded = await until(() => page.$$(".verification-record").find(section =>
  section.querySelector("h2")?.textContent === "Approval on record"), "the superseded approval record could not be read");
expect(!recorded.textContent.includes("Approved by") && !recorded.textContent.includes("uid:"),
  "the approval evidence disclosed the owner's internal identifier");
page.close();
`)
}

// TestViewsPageKeepsApprovedRunOpenWhenNewCheckStarts keeps the addressed
// approval visible through a live refresh and reopening the same link.
func TestViewsPageKeepsApprovedRunOpenWhenNewCheckStarts(t *testing.T) {
	t.Parallel()
	fixture := newVerificationPageFixture(t)
	original := fixture.current
	_, err := fixture.ApproveAndMerge(t.Context(), &genhighbay.ApproveAndMergePayload{RunID: original.RunID})
	require.ErrorContains(t, err, "The branch moved")
	ps := startPageServer(t, fixture)
	ps.act("start-check", func() {
		fixture.mu.Lock()
		fixture.earlier = original
		fixture.mu.Unlock()
		_, startErr := fixture.VerifyBuildTarget(t.Context(), &genhighbay.VerifyBuildTargetPayload{
			TargetID: original.TargetID,
		})
		assert.NoError(t, startErr)
	})
	runPageScript(t, ps, map[string]any{"change": original.ChangeID, "run": original.RunID}, `
const search = "?change=" + input.change + "&verdict=" + input.run;
const page = await openPage(origin, {link: input.link, search});
await until(() => page.text("main h1") === "Approved. Merge pending.", "the current approval did not open");
await control(origin, "act", {key: "start-check"});
await page.projectOption("Activity");
await until(() => page.text("main h1") === "Approval on record",
  "starting a new check did not keep the addressed approval visible");
expect(page.win.location.search === search, "the active check changed the approval address");
const reopened = await openPage(origin, {search, storage: page.win.localStorage});
page.close();
await until(() => reopened.text("main h1") === "Approval on record",
  "reopening showed the active check in place of the approval");
reopened.close();
`)
}

// TestViewsPageTracksVerificationProgress reads the accepted check's actual
// stage through Validate and keeps the earlier saved result within reach.
func TestViewsPageTracksVerificationProgress(t *testing.T) {
	t.Parallel()
	fixture := newVerificationPageFixture(t)
	original := fixture.current
	ps := startPageServer(t, fixture)
	stages := map[string]genhighbay.VerificationProgress{
		"compile": genhighbay.NewVerificationProgressPreparing(
			&genhighbay.VerificationPreparation{Stage: "compile"}),
		"describe": genhighbay.NewVerificationProgressPreparing(
			&genhighbay.VerificationPreparation{Stage: "describe"}),
		"suite": genhighbay.NewVerificationProgressRunningScenarios(
			&genhighbay.VerificationScenarios{Stage: "suite", ScenarioTotal: 14}),
		"report": genhighbay.NewVerificationProgressRunningScenarios(
			&genhighbay.VerificationScenarios{Stage: "report", ScenarioTotal: 14}),
	}
	for stage, progress := range stages {
		ps.act(stage, func() {
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			run, target := *fixture.current, *fixture.target
			run.State = genhighbay.NewVerificationRunStateRunning(&genhighbay.VerificationRunning{
				StartedAt: run.AcceptedAt, Progress: progress,
			})
			attempt := *target.Verification.LatestAttempt
			attempt.Progress = progress
			setFixtureVerification(&target, attempt)
			fixture.current, fixture.target = &run, &target
		})
	}
	runPageScript(t, ps, map[string]any{
		"change": original.ChangeID, "run": original.RunID, "earlier": fixture.earlier.RunID,
	}, `
const page = await openPage(origin, {link: input.link, search: "?change=" + input.change + "&verdict=" + input.run + "&tab=evidence"});
const again = await until(() => page.$$("main button").find(button => button.textContent.trim() === "Check again"),
  "the current result did not offer another check");
again.click();
const check = '[aria-label="Current check"]';
const earlier = '[aria-label="Previous run"]';
const titles = () => page.$$(check + " li").map(row => row.querySelector(".progress-step-copy span").textContent);
const activeRow = () => page.$(check + ' [aria-current="step"]');
await until(() => activeRow()?.textContent.includes("Build the services"), "the accepted check did not show the first step");
expect(titles().join("|") === "Build the services|Compile the tests|Run the scenarios|Check what the scenarios prove",
  "the progress list did not show the four verification steps");
expect(page.text(earlier).includes("1 scenario failed"), "the earlier failure disappeared when a new check started");
expect(activeRow().dataset.currentMark === "working", "the running step did not show the working indicator");
const request = page.$('[aria-label="In this build"] a');
const requested = new page.win.URL(request.href);
expect(requested.searchParams.get("change") === input.change && requested.searchParams.get("version") === "saved",
  "the build scope did not link to the request's saved agreement");
const search = page.win.location.search;
for (const [stage, title, completed] of [
  ["compile", "Compile the tests", 1],
  ["describe", "Read the scenario list", 1],
  ["suite", "Run 14 scenarios", 2],
  ["report", "Check what the scenarios prove", 3],
]) {
  await control(origin, "act", {key: stage});
  await control(origin, "reply", {key: "GET /change-updates", status: 200, body: {version: stage}});
  await until(() => activeRow()?.textContent.includes(title), "the recorded step did not appear: " + stage);
  expect(page.$$(check + ' [data-status="done"]').length === completed, "the checklist marked the wrong steps done");
  expect(page.win.location.search === search && page.text(earlier).includes("1 scenario failed"),
    "progress changed the current address or erased the earlier failure");
}
expect(titles()[2] === "Run 14 scenarios" && !page.text(check).includes("14 of"),
  "only the declared total may appear in the checklist");
await control(origin, "hold", {key: "GET /workspace/overview"});
await control(origin, "reply", {
  key: "GET /change-updates", status: 500,
  body: {name: "fault", id: "offline", message: "Disconnected.", temporary: false, timeout: false, fault: true},
});
await until(() => activeRow()?.textContent.includes("Check what the scenarios prove") &&
  activeRow().dataset.currentMark === "held", "the last observed step kept animating while disconnected");
await control(origin, "release", {key: "GET /workspace/overview"});
page.$(earlier + " a").click();
await until(() => new page.win.URLSearchParams(page.win.location.search).get("run") === input.earlier,
  "the previous result link did not address the earlier check");
page.close();
`)
}

// TestViewsPageOnlyTriesTheObservedCandidate starts the selected result from
// the page without posting a message: it asks before discarding the prompt
// wording another result tries, shows none of that result's services, asks for
// a model only after the server requires one, keeps a failed start's reason
// across a reload, and names the candidate and the wording the owner saw when
// it stops.
func TestViewsPageOnlyTriesTheObservedCandidate(t *testing.T) {
	t.Parallel()
	fixture := newVerificationPageFixture(t)
	fixture.current.TestSource = genhighbay.NewVerificationTestSourceWrittenTests(&genhighbay.AgentWrittenTests{
		Commit: fixture.current.SuiteCommit, Notice: writtenTestsNotice,
	})
	fixture.live = genhighbay.NewLiveTargetLifecycleRunning(&genhighbay.RunningLiveTarget{
		CandidateCommit: strings.Repeat("f", 40), AppID: genhighbay.LiveAppID(strings.Repeat("f", 64)),
		URL: "http://127.0.0.1:8100", StartedAt: fixture.current.AcceptedAt,
		ActiveModel: fixture.model,
		Prompts:     []*genhighbay.LivePrompt{{PromptID: "chat-assist", Version: "rev-one", SentAt: fixture.current.AcceptedAt, Confirmed: true}},
	})
	fixture.model = &genhighbay.ModelConnection{Connection: genhighbay.NewModelEndpointNone(&genhighbay.ModelNone{})}
	fixture.startFailure = "The service or accepted test module did not build."
	ps := startPageServer(t, fixture)
	runPageScript(t, ps, map[string]any{
		"change": fixture.current.ChangeID, "run": fixture.current.RunID, "failure": fixture.startFailure,
		"target": fixture.current.TargetID, "candidate": fixture.current.CandidateCommit, "app": fixture.current.AppID,
	}, `
const page = await openPage(origin, {link: input.link, search: "?change=" + input.change + "&verdict=" + input.run});
const button = (text, root = "") => page.$$(root + " button").find(item => item.textContent.trim() === text && !item.disabled);
const panel = '#live-trial-panel';
const open = await until(() => page.$$(".verdict-tabs a").find(link => link.textContent.trim() === "Try it live"),
  "the passed verdict did not offer to try its result");
open.click();
await until(() => page.$(panel) && page.text(panel).includes("Another result is running locally. Starting this one stops it."),
  "the different running candidate was not distinguished");
expect(!page.text(panel).includes("127.0.0.1") && !button("Stop", panel), "the trial exposed another candidate");
const describedText = (control) => page.doc.getElementById(control?.getAttribute("aria-describedby") ?? "")?.textContent;
const starts = () => page.sent("POST", "/live-target/result");
button("Start locally", panel).click();
// The closed question stays in the document, so only an open one counts.
const question = "#live-trial-question[open]";
await until(() => page.text(question).includes("chat-assist") && page.text(question).includes("isn’t committed"),
  "starting over another result's prompt wording did not ask first");
button("Cancel", question).click();
await until(() => page.$(question) === null, "Cancel did not close the question");
expect(starts().length === 0, "opening or cancelling the question started the result");
button("Start locally", panel).click();
(await until(() => button("Start this result", question), "the question did not open again")).click();
const request = await until(() => starts()[0], "the browser did not start the result");
expect(request.body.run_id === input.run, "the start did not name the check whose result is on screen");
expect(JSON.stringify(request.body.discard_prompts) === JSON.stringify([{prompt_id: "chat-assist", version: "rev-one"}]),
  "the start did not list the wording the question showed");

// The server refuses the first start because the app needs a model. Saving
// one continues the start. That start then fails on the server.
const modelName = await until(() => page.$(panel + " .trial-model input"), "the required model could not be chosen");
expect(page.text(panel).includes("This app uses a model. Choose one to start it.") && !button("Start locally", panel),
  "the tab did not say that the start waits for a model");
const setValue = Object.getOwnPropertyDescriptor(page.win.HTMLInputElement.prototype, "value").set;
setValue.call(modelName, "test-model");
modelName.dispatchEvent(new page.win.Event("input", {bubbles: true}));
// A browser focuses the button a person presses; this document does not.
const press = (control) => { control.focus(); control.click(); };
press(await until(() => button("Use this model and start", panel), "the chosen model could not be saved"));
press(await until(() => button("Start this result", question),
  "the other result still runs with its changed wording, so continuing the start did not ask again"));
await until(() => page.sent("POST", "/cp1/model").length === 1 && starts().length === 2, "saving the model did not continue the start");
await until(() => page.doc.activeElement === button("Try again", panel), "closing the model form lost the keyboard's place");
await until(() => page.text(panel).includes("Couldn’t start locally") && page.text(panel).includes(input.failure) && button("Try again", panel),
  "the failed start did not say why");
const reopened = await openPage(origin, {search: page.win.location.search, storage: page.win.localStorage});
await until(() => reopened.text(panel).includes(input.failure), "reopening the page lost why the start failed");
reopened.close();
button("Try again", panel).click();
await until(() => starts().length === 3, "Try again did not start the result");
expect(page.sent("POST", "/team/messages").length === 0, "starting the result posted a message in the person's name");
await until(() => page.text(panel).includes("http://127.0.0.1:8101") && page.text(panel).includes("chat-assist") &&
  page.text(panel).includes("rev-two") && page.text(panel).includes("test-model"), "the observed result's service, prompt and active model did not appear");
const service = await until(() => page.$(panel + ' .trial-form [role="combobox"][aria-label="Service"]'), "the running services could not be selected");
service.focus();
service.dispatchEvent(new page.win.KeyboardEvent("keydown", {key: "Enter", bubbles: true}));
const receiptsOption = await until(() => page.$$('[role="option"]').find(el => el.textContent.trim() === "receipts"), "the receipts service option did not open");
receiptsOption.focus();
receiptsOption.dispatchEvent(new page.win.KeyboardEvent("keydown", {key: "Enter", bubbles: true}));
const message = page.$(panel + " textarea");
const setWords = Object.getOwnPropertyDescriptor(page.win.HTMLTextAreaElement.prototype, "value").set;
setWords.call(message, "Try sending a receipt.");
message.dispatchEvent(new page.win.Event("input", {bubbles: true}));
const ask = await until(() => button("Ask Builder", panel), "the specific service request was unavailable");
expect(page.text(panel + " .trial-form .ui-channel-audience") ===
  "Notify Builder · receipts and anyone you @mention. Everyone in Project channel can read your message." &&
  describedText(message) === page.text(panel + " .trial-form .ui-channel-audience"),
  "the request did not name the selected service's Builder or describe the field with it");
ask.click();
const selected = await until(() => page.sent("POST", "/team/messages")[0], "the selected service was not sent");
expect(selected.body.to === "builder" && selected.body.context.type === "live_target" &&
  selected.body.context.value.target_id === input.target && selected.body.context.value.candidate_commit === input.candidate,
  "the trial request did not name the selected build and candidate");
expect(selected.body.service_key === undefined && selected.body.context.value.service_key === "receipts",
  "the trial request must select its service only inside the trial context");
await until(() => page.text(panel).includes("Request sent to the Builder.") &&
  page.text(panel).includes("Open Project channel"), "the selected service request was refused");
expect(page.$(panel + " .trial-model input") === null, "the model form opened without a request to change it");
button("Change", panel + " .trial-model").click();
const model = await until(() => page.$(panel + " .trial-model input"), "the next-start model form did not open");
setValue.call(model, "next-model");
model.dispatchEvent(new page.win.Event("input", {bubbles: true}));
const saveModel = await until(() => button("Use for next start", panel), "the next-start model could not be saved");
saveModel.click();
const configured = await until(() => page.sent("POST", "/cp1/model")[1], "the next-start model was not sent");
expect(configured.body.model_name === "next-model" && configured.body.provider === "anthropic",
  "the model form did not send the selected provider and model");
await until(() => page.text(panel).includes("Model saved for the next start.") &&
  page.text(panel).includes("In use · Anthropic · test-model") &&
  page.text(panel).includes("Next start · Anthropic · next-model"), "saving the next model changed the running model");
const stop = await until(() => button("Stop", panel), "the observed candidate could not be stopped");
stop.click();
await until(() => page.text(question).includes("Stop this app?") && page.text(question).includes("rev-two"),
  "stopping an app with changed wording did not ask first");
const stops = () => page.sent("POST", "/live-target/result/stop");
expect(stops().length === 0, "opening the question stopped the app");
button("Stop", question).click();
const requestStop = await until(() => stops()[0], "the browser did not send Stop");
expect(requestStop.body.app_id === input.app &&
  JSON.stringify(requestStop.body.discard_prompts) ===
  JSON.stringify([{service_key: "refunds", prompt_id: "chat-assist", version: "rev-two"}]),
  "Stop did not name the observed result and the wording the question showed");
await until(() => !page.text(panel).includes("http://127.0.0.1:8101") && button("Start locally", panel),
  "the stopped candidate remained visible as running");
page.close();
`)
}

// TestViewsPageLiveTrialRefusesUnassignedBuilderService verifies that when
// multiple service-scoped Builders exist, Live Trial never guesses a fallback
// Builder for a running service that has no assigned Builder, and routes
// directly to the chosen service's own Builder when one is assigned.
func TestViewsPageLiveTrialRefusesUnassignedBuilderService(t *testing.T) {
	t.Parallel()
	fixture := newVerificationPageFixture(t)
	waiting := genhighbay.NewAgentStateIdle(&genhighbay.AgentIdle{Session: "waiting"})
	attached := genhighbay.NewAgentLaunchActionBlocked(&genhighbay.AgentLaunchBlocked{Reason: "attached_session"})
	fixture.roles = []*genhighbay.TeamRoleState{
		{Role: "guide", Handle: "guide-1", Availability: "connected", State: "waiting", Attention: "none", Assignment: "no_work", AgentState: waiting, LaunchAction: attached},
		{Role: "builder", Handle: "builder-intake", ServiceKey: new("intake"), Availability: "connected", State: "waiting", Attention: "none", Assignment: "nothing_owed", AgentState: waiting, LaunchAction: attached},
		{Role: "builder", Handle: "builder-correlator", ServiceKey: new("correlator"), Availability: "connected", State: "waiting", Attention: "none", Assignment: "nothing_owed", AgentState: waiting, LaunchAction: attached},
	}
	fixture.live = genhighbay.NewLiveTargetLifecycleRunning(&genhighbay.RunningLiveTarget{
		CandidateCommit: fixture.current.CandidateCommit,
		AppID:           fixture.current.AppID,
		URL:             "http://127.0.0.1:8101",
		StartedAt:       fixture.current.AcceptedAt,
		Prompts:         []*genhighbay.LivePrompt{},
		ActiveModel:     fixture.model,
		Services: []*genhighbay.LiveServiceTarget{
			{ServiceKey: "intake", URL: "http://127.0.0.1:8101", AvailablePrompts: []string{}},
			{ServiceKey: "correlator", URL: "http://127.0.0.1:8102", AvailablePrompts: []string{}},
			{ServiceKey: "commander", URL: "http://127.0.0.1:8103", AvailablePrompts: []string{}},
		},
	})
	ps := startPageServer(t, fixture)
	runPageScript(t, ps, map[string]any{
		"change": fixture.current.ChangeID,
		"run":    fixture.current.RunID,
	}, `
const page = await openPage(origin, {link: input.link, search: "?change=" + input.change + "&verdict=" + input.run});
const button = (text, root = "") => page.$$(root + " button").find(item => item.textContent.trim() === text && !item.disabled);
const panel = '#live-trial-panel';
(await until(() => page.$$(".verdict-tabs a").find(link => link.textContent.trim() === "Try it live"),
  "Try it live tab missing")).click();
const service = await until(() => page.$(panel + ' .trial-form [role="combobox"][aria-label="Service"]'), "Service selector missing");
service.focus();
service.dispatchEvent(new page.win.KeyboardEvent("keydown", {key: "Enter", bubbles: true}));
const commanderOpt = await until(() => page.$$('[role="option"]').find(el => el.textContent.trim() === "commander"), "commander option missing");
commanderOpt.focus();
commanderOpt.dispatchEvent(new page.win.KeyboardEvent("keydown", {key: "Enter", bubbles: true}));
await until(() => page.text(panel).includes("No Builder is assigned to commander in this build.") &&
  page.text(panel).includes("Ask in Project channel"), "unassigned service did not explain missing Builder or offer Project channel");
expect(button("Ask Builder", panel) === undefined, "Ask Builder stayed enabled for a service with no assigned Builder");
expect(page.sent("POST", "/team/messages").length === 0, "selecting an unassigned service must not send a message");

// Selecting an assigned Builder service enables Ask Builder and targets its exact service_key.
service.focus();
service.dispatchEvent(new page.win.KeyboardEvent("keydown", {key: "Enter", bubbles: true}));
const correlatorOpt = await until(() => page.$$('[role="option"]').find(el => el.textContent.trim() === "correlator"), "correlator option missing");
correlatorOpt.focus();
correlatorOpt.dispatchEvent(new page.win.KeyboardEvent("keydown", {key: "Enter", bubbles: true}));
const words = await until(() => {
  const el = page.$(panel + " textarea");
  return el && !el.disabled ? el : null;
}, "textarea stayed disabled for an assigned Builder service");
const setWords = Object.getOwnPropertyDescriptor(page.win.HTMLTextAreaElement.prototype, "value").set;
setWords.call(words, "Check correlation bundle latency.");
words.dispatchEvent(new page.win.Event("input", {bubbles: true}));
(await until(() => button("Ask Builder", panel), "Ask Builder did not enable for correlator")).click();
const sent = await until(() => page.sent("POST", "/team/messages")[0], "correlator Builder request did not send");
expect(sent.body.to === "builder" && sent.body.service_key === undefined &&
  sent.body.context.value.service_key === "correlator",
  "Live Trial did not target the exact assigned Builder service");
page.close();
`)
}

// TestViewsPageTriesAnEarlierResult stops and starts the app of an earlier
// result, then opens the current one. Both results checked the same commit, the
// later one with a service startup the user approved in between. The page is
// open at Try it live, as it is for a user who was there when the later check
// passed: the overview would show the current result. The tab says throughout
// that this is an earlier version, with the current result one press away, and
// its requests name the earlier result.
func TestViewsPageTriesAnEarlierResult(t *testing.T) {
	t.Parallel()
	fixture := newVerificationPageFixture(t)
	fixture.earlier = pageVerification("earlier-pass", fixture.current.TargetID, fixture.current.Agreements, true)
	fixture.earlier.AppID = genhighbay.LiveAppID(strings.Repeat("e", 64))
	fixture.earlier.InputsCurrent = false
	fixture.earlier.Review.Approval = genhighbay.NewRunApprovalObservationBlocked(&genhighbay.RunApprovalBlocked{
		Reason: "Review the current result for approval.",
	})
	fixture.live = genhighbay.NewLiveTargetLifecycleRunning(&genhighbay.RunningLiveTarget{
		CandidateCommit: fixture.earlier.CandidateCommit, AppID: fixture.earlier.AppID, URL: "http://127.0.0.1:8103",
		StartedAt: fixture.earlier.AcceptedAt, Prompts: []*genhighbay.LivePrompt{}, ActiveModel: fixture.model,
		Services: []*genhighbay.LiveServiceTarget{{ServiceKey: "refunds", URL: "http://127.0.0.1:8103", AvailablePrompts: []string{}}},
	})
	ps := startPageServer(t, fixture)
	runPageScript(t, ps, map[string]any{
		"change": fixture.earlier.ChangeID, "run": fixture.earlier.RunID, "current": fixture.current.RunID,
		"app": fixture.earlier.AppID,
	}, `
const page = await openPage(origin, {link: input.link, search: "?change=" + input.change + "&verdict=" + input.run + "&tab=try"});
const button = (text, root = "") => page.$$(root + " button").find(item => item.textContent.trim() === text && !item.disabled);
const panel = '#live-trial-panel';
const current = () => page.$$(panel + " a").find(link => link.textContent.trim() === "Open current result");
// A browser focuses the button a person presses; this document does not.
const press = (control) => { control.focus(); control.click(); };
await until(() => page.$(panel) && (page.text(panel).includes("http://127.0.0.1:8103") ||
  page.text(panel).includes("Another result is running locally.")), "the browser never observed the running app");
expect(page.text(panel).includes("http://127.0.0.1:8103") && button("Stop", panel),
  "the earlier result's running app did not show its services and Stop");
expect(page.text(panel).includes("An earlier version of this build is running locally") && current(),
  "the tab did not say that an earlier version runs, or link the current one");

press(button("Stop", panel));
const start = await until(() => button("Start locally", panel), "the stopped earlier result could not be started again");
const stopped = page.sent("POST", "/live-target/result/stop");
expect(stopped.length === 1 && stopped[0].body.app_id === input.app,
  "Stop did not name the earlier result");
expect(page.text(panel).includes("This is an earlier version of the build. It isn’t running.") && current(),
  "the stopped earlier result did not say what it is, or link the current one");
expect(page.doc.activeElement === start, "stopping the app lost the keyboard's place");

press(start);
await until(() => button("Stop", panel), "the earlier result did not start");
const started = page.sent("POST", "/live-target/result");
expect(started.length === 1 && started[0].body.run_id === input.run, "the start did not name the earlier result's check");
expect(page.text(panel).includes("An earlier version of this build is running locally"),
  "the started app was not shown as the earlier version");

current().click();
await until(() => button("Start locally", panel) &&
  new page.win.URLSearchParams(page.win.location.search).get("verdict") === input.current,
  "the link did not open the current result's trial");
expect(page.text(panel).includes("Another result is running locally. Starting this one stops it.") &&
  !page.text(panel).includes("earlier version"), "the current result took the earlier one's running app for its own");
page.close();
`)
}

// TestViewsPageChecksTheCurrentTargetFromHistoricalEvidence starts a new check
// of the current target while the selected report is from the previous target.
func TestViewsPageChecksTheCurrentTargetFromHistoricalEvidence(t *testing.T) {
	t.Parallel()
	fixture := newVerificationPageFixture(t)
	fixture.earlier.TargetID = genhighbay.BuildTargetID(strings.Repeat("b", 32))
	ps := startPageServer(t, fixture)
	runPageScript(t, ps, map[string]any{
		"change": fixture.current.ChangeID, "run": fixture.current.RunID,
		"earlier": fixture.earlier.RunID, "target": fixture.current.TargetID,
	}, `
const page = await openPage(origin, {link: input.link,
  search: "?change=" + input.change + "&verdict=" + input.run + "&tab=evidence&run=" + input.earlier});
const check = await until(() => page.$$("main button").find(button => button.textContent === "Check current build" && !button.disabled),
  "earlier evidence could not start a fresh check of the current target");
expect(page.text("main").includes("1 scenario failed"), "the check action displaced the earlier evidence");
check.click();
await until(() => page.sent("POST", "/build/target/" + input.target + "/verify").length === 1,
  "Check again did not send the current target");
await until(() => page.text("main h1") === "Checking your build" &&
  new URLSearchParams(page.win.location.search).get("verdict") === "fresh-check",
  "Validate did not open the exact run accepted for the current build");
page.close();
`)
}

// TestViewsPageMergesTheExplicitEarlierResult confirms the saved passed run
// before sending its identity from a failed verdict on the newer target.
func TestViewsPageMergesTheExplicitEarlierResult(t *testing.T) {
	t.Parallel()
	fixture := newVerificationPageFixture(t)
	failedRun := pageVerification(fixture.current.RunID, fixture.current.TargetID, fixture.current.Agreements, false)
	fixture.current = failedRun
	earlierTarget := *fixture.target.Target
	earlierTarget.ID = genhighbay.BuildTargetID(strings.Repeat("b", 32))
	fixture.earlier = pageVerification("earlier-pass", earlierTarget.ID, failedRun.Agreements, true)
	fixture.previous = &genhighbay.VerifiedBuildTarget{
		Target: &earlierTarget, RunID: fixture.earlier.RunID, CandidateCommit: fixture.earlier.CandidateCommit,
		ReportDigest: strings.Repeat("c", 64),
	}
	fixture.target.Verification.LatestAttempt.State = "failed"
	fixture.target.Phase = "verification_failed"
	ps := startPageServer(t, fixture)
	runPageScript(t, ps, map[string]any{
		"change": failedRun.ChangeID, "run": failedRun.RunID, "earlier": fixture.earlier.RunID,
		"review": mergeReviewID(fixture.earlier.RunID, fixture.tip),
	}, `
const page = await openPage(origin, {link: input.link, search: "?change=" + input.change + "&verdict=" + input.run});
// A button acts only when it is neither disabled nor waiting (aria-disabled).
const find = (text, root = "") => page.$$(root + " button").find(button => button.textContent === text &&
  !button.disabled && button.getAttribute("aria-disabled") !== "true");
const previous = await until(() => find("Merge last verified result", "main"), "the eligible earlier verification was unavailable");
const review = find("Review changes", "main");
expect(review && review.closest(".verification-destination")?.textContent.includes("Merges the earlier verified result into main") &&
  previous.closest('[aria-label="Decision"]').querySelector("button") === review,
  "the earlier result's destination and review must come before the merge action");
review.click();
await until(() => page.text(".dp-sub").includes("last verified result"), "the comparison did not identify the earlier verified result");
expect(page.sent("POST", "/verifications/" + input.earlier + "/merge-review").length > 0 &&
  page.sent("POST", "/verifications/" + input.run + "/merge-review").length === 0,
  "opening Review changes prepared the failed run instead of the earlier result");
page.$('button[aria-label="Close Review changes"]').click();
previous.click();
const panel = "#verification-merge-earlier[open]";
const confirm = await until(() => find("Merge verified result", panel), "the earlier result was not named for confirmation");
expect(page.text(panel).includes("Apply the refund limit") && page.text(panel).includes("main"), "the confirmation omitted the agreements or destination");
const post = "/changes/" + input.change + "/approve-and-merge";
expect(page.sent("POST", post).length === 0, "opening the confirmation approved the result");
confirm.click();
const request = await until(() => page.sent("POST", post)[0], "the earlier verification was not sent");
expect(request.body.run_id === input.earlier && request.body.review_id === input.review,
  "the failed target's identity replaced the earlier result's comparison");
await until(() => page.$('main[data-view="project"]') && page.text(".project-merge-notice").includes("Merged into main") &&
  page.$('section[aria-label="Merged"] a[href="/views?change=' + input.change + '&verdict=' + input.earlier + '"]'),
  "the earlier result did not return home to Project Home with its landed verdict link");
page.close();
`)
}

// newVerificationPageFixture saves the agreement used by the project's open target.
func newVerificationPageFixture(t *testing.T) *verificationPageFixture {
	t.Helper()
	cp := pageControlPlane(t, Options{})
	const title = "Apply the refund limit"
	card := mustPropose(t, cp, asCaller(pageOwner, CallerGuide), "refunds", title, refundAnalysis(title))
	agreed, err := cp.ConfirmIntent(asCaller(pageOwner, CallerUser), &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: map[string]string{}, Examples: card.Examples,
	})
	require.NoError(t, err)
	target, summaries := viewsBuildTargetFixture(agreed.ChangeID, agreed.RequestRevision, title, "main")
	current := pageVerification("passed-result", target.Target.ID, summaries, true)
	earlier := pageVerification("earlier-failure", target.Target.ID, summaries, false)
	earlier.AcceptedAt = time.Unix(1, 0).UTC().Format(time.RFC3339)
	target.AssembledCommit = &current.CandidateCommit
	setFixtureVerification(target, genhighbay.VerificationAttempt{RunID: current.RunID, State: "passed", AcceptedAt: current.AcceptedAt, InputsCurrent: true})
	model := &genhighbay.ModelConnection{Connection: genhighbay.NewModelEndpointDirect(&genhighbay.ModelDirect{
		Provider: "anthropic", ModelName: "test-model",
	})}
	return &verificationPageFixture{
		ControlPlane: cp, target: target, current: current, earlier: earlier, tip: strings.Repeat("b", 40), model: model,
		live: genhighbay.NewLiveTargetLifecycleRunning(&genhighbay.RunningLiveTarget{
			CandidateCommit: strings.Repeat("f", 40), AppID: genhighbay.LiveAppID(strings.Repeat("f", 64)),
			URL: "http://127.0.0.1:8100", StartedAt: current.AcceptedAt,
			Prompts: []*genhighbay.LivePrompt{}, ActiveModel: model,
		}),
	}
}

// pageVerification supplies a saved result with a public or anonymous scenario identifier.
func pageVerification(
	runID string, targetID genhighbay.BuildTargetID, agreements []*genhighbay.AgreedChangeSummary, passed bool,
) *genhighbay.VerificationReviewResult {
	latest := agreements[len(agreements)-1]
	counts := &genhighbay.VerificationCounts{Required: 1}
	outcome, scenario := "failed", "holdout_01"
	approval := genhighbay.NewRunApprovalObservationBlocked(&genhighbay.RunApprovalBlocked{Reason: "This check failed."})
	if passed {
		counts.Passed, outcome, scenario = 1, "passed", "refund_limit"
		approval = genhighbay.NewRunApprovalObservationAvailable(&genhighbay.RunApprovalAvailable{})
	} else {
		counts.Failed = 1
	}
	return &genhighbay.VerificationReviewResult{
		RunID: runID, ChangeID: latest.ChangeID, RequestRevision: latest.RequestRevision, TargetID: targetID,
		Agreements: agreements, AcceptedAt: time.Unix(2, 0).UTC().Format(time.RFC3339),
		CandidateCommit: strings.Repeat("c", 40), SuiteCommit: strings.Repeat("d", 40), InputsCurrent: passed,
		AppID:      genhighbay.LiveAppID(strings.Repeat("c", 64)),
		TestSource: genhighbay.NewVerificationTestSourceEvaluator(&genhighbay.OperatorEvaluatorTests{}),
		State: genhighbay.NewVerificationRunStateCompleted(&genhighbay.VerificationCompleted{
			SuiteID: "refund-tests", Environment: "simulated devices", MissingRequiredTests: []*genhighbay.MissingStoryTest{},
			Report: &genhighbay.BuilderVerificationReport{
				ReportDigest: strings.Repeat("c", 64), Passed: passed, Counts: counts,
				Scenarios: []*genhighbay.VerificationScenario{{ID: scenario, Outcome: outcome}},
			},
		}),
		Review: &genhighbay.VerificationReview{
			StoryContext:       genhighbay.NewRunStoryEvidenceNotRecorded(&genhighbay.RunStoryNotRecorded{}),
			BinaryDigests:      map[string]string{"refunds": strings.Repeat("b", 64)},
			Approval:           approval,
			IndependentReviews: []*genhighbay.AgreementIndependentReview{},
		},
	}
}

// pageRunSummary converts the fixture's review to the general run list representation.
func pageRunSummary(review *genhighbay.VerificationReviewResult) *genhighbay.VerificationRun {
	return &genhighbay.VerificationRun{
		RunID: review.RunID, ChangeID: review.ChangeID, RequestRevision: review.RequestRevision,
		TargetID: review.TargetID, Agreements: review.Agreements, AcceptedAt: review.AcceptedAt,
		CandidateCommit: review.CandidateCommit, SuiteCommit: review.SuiteCommit,
		State: review.State, InputsCurrent: review.InputsCurrent, TestSource: review.TestSource,
	}
}

// GetWorkspace reports either the open target or the saved landed result.
func (fixture *verificationPageFixture) GetWorkspace(ctx context.Context) (*genhighbay.WorkspaceOverview, error) {
	workspace, err := fixture.ControlPlane.GetWorkspace(ctx)
	if err != nil {
		return nil, err
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	run := fixture.current
	workspace.TargetBranch, workspace.TargetBranchCommit = new("main"), new(fixture.tip)
	workspace.AgreementSummaries = run.Agreements
	workspace.ReadyAgreements, workspace.WaitingAgreements = nil, nil
	if len(fixture.roles) > 0 {
		workspace.Team.Roles = fixture.roles
	}
	if fixture.merged != nil {
		if fixture.merged.RunID == fixture.earlier.RunID {
			run = fixture.earlier
		}
		workspace.Merged = []*genhighbay.MergedChange{{
			ChangeID: run.ChangeID, RequestRevision: run.RequestRevision, TargetID: run.TargetID, RunID: run.RunID,
			Summary: run.Agreements[0].Summary, Landing: &genhighbay.BranchCommit{
				Branch: fixture.merged.Branch, HeadCommit: fixture.merged.HeadCommit,
			},
		}}
		return workspace, nil
	}
	workspace.OpenBuild = &genhighbay.WorkspaceOpenBuild{
		TargetProgress: fixture.target, ChangeID: run.ChangeID, RequestRevision: run.RequestRevision, StartedAt: run.AcceptedAt,
	}
	return workspace, nil
}

// ReviewVerification returns the requested immutable report and observed approval.
func (fixture *verificationPageFixture) ReviewVerification(
	_ context.Context, payload *genhighbay.ReviewVerificationPayload,
) (*genhighbay.VerificationReviewResult, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	run := fixture.current
	if payload.RunID != run.RunID {
		run = fixture.earlier
	}
	if payload.RunID != run.RunID {
		return nil, genhighbay.MakeNotFound(errors.New("The selected run does not exist."))
	}
	result, review := *run, *run.Review
	if fixture.approval != nil && fixture.approval.RunID == run.RunID {
		review.Approval = genhighbay.NewRunApprovalObservationRecorded(fixture.approval)
	}
	result.Review = &review
	return &result, nil
}

// ListTargetVerifications reports both selected runs and the saved landing.
func (fixture *verificationPageFixture) ListTargetVerifications(
	context.Context, *genhighbay.ListTargetVerificationsPayload,
) (*genhighbay.BuildVerificationList, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	list := &genhighbay.BuildVerificationList{
		Runs:           []*genhighbay.VerificationRun{pageRunSummary(fixture.current), pageRunSummary(fixture.earlier)},
		UnreadableRuns: []*genhighbay.UnreadableRun{},
		MergedBranch:   fixture.merged, MergeablePreviousTarget: fixture.previous,
	}
	if fixture.merged == nil {
		list.CurrentTargetID = &fixture.current.TargetID
	}
	return list, nil
}

// VerifyBuildTarget saves a new running observation for the current target.
func (fixture *verificationPageFixture) VerifyBuildTarget(
	context.Context, *genhighbay.VerifyBuildTargetPayload,
) (*genhighbay.VerificationRun, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	run := *fixture.current
	run.RunID = "fresh-check"
	active := genhighbay.NewVerificationProgressPreparing(&genhighbay.VerificationPreparation{Stage: "checkout"})
	run.State = genhighbay.NewVerificationRunStateRunning(&genhighbay.VerificationRunning{
		StartedAt: run.AcceptedAt, Progress: active,
	})
	progress := *fixture.target
	setFixtureVerification(&progress, genhighbay.VerificationAttempt{
		RunID: run.RunID, State: "running", InputsCurrent: true, AcceptedAt: run.AcceptedAt, Progress: active,
	})
	fixture.target, fixture.current = &progress, &run
	return pageRunSummary(&run), nil
}

// PrepareMergeReview supplies the same deterministic browser fixture for the
// selected run and tip, with an optional first refusal.
func (fixture *verificationPageFixture) PrepareMergeReview(
	_ context.Context, payload *genhighbay.PrepareMergeReviewPayload,
) (*genhighbay.MergeReview, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.prepareUnavailable {
		fixture.prepareUnavailable = false
		return nil, genhighbay.MakeUnavailable(errors.New("Could not check the merge destination."))
	}
	return &genhighbay.MergeReview{
		ID:          genhighbay.MergeReviewID(mergeReviewID(payload.RunID, fixture.tip)),
		Destination: &genhighbay.BranchCommit{Branch: "main", HeadCommit: fixture.tip},
	}, nil
}

// ListMergeReviewFiles supplies two separate pages of the prepared path list.
func (fixture *verificationPageFixture) ListMergeReviewFiles(
	_ context.Context, payload *genhighbay.ListMergeReviewFilesPayload,
) (*genhighbay.MergeReviewFiles, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if string(payload.ReviewID) != mergeReviewID(payload.RunID, fixture.tip) {
		return nil, staleMergeReview()
	}
	if payload.Query != nil && *payload.Query == "not-a-changed-file" {
		return &genhighbay.MergeReviewFiles{Files: []*genhighbay.MergeReviewFile{}, TotalCount: new(0)}, nil
	}
	if payload.Offset == 0 {
		return &genhighbay.MergeReviewFiles{
			Files:      []*genhighbay.MergeReviewFile{{File: "cmVmdW5kLnR4dA", Name: "refund.txt", Change: "added"}},
			NextOffset: new(1),
			TotalCount: new(2),
		}, nil
	}
	return &genhighbay.MergeReviewFiles{Files: []*genhighbay.MergeReviewFile{
		{File: "dGVzdHMudHh0", Name: "tests.txt", Change: "modified"},
	}, PreviousOffset: new(0)}, nil
}

// GetMergeReviewFile supplies one added file with its exact text and patch.
func (fixture *verificationPageFixture) GetMergeReviewFile(
	_ context.Context, payload *genhighbay.GetMergeReviewFilePayload,
) (*genhighbay.FileChangeDetail, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if string(payload.ReviewID) != mergeReviewID(payload.RunID, fixture.tip) {
		return nil, staleMergeReview()
	}
	before, after, patch := &genhighbay.FileText{}, &genhighbay.FileText{}, &genhighbay.FilePatch{}
	before.Content.SetAbsent(&genhighbay.AbsentFile{})
	after.Content.SetText("Apply the refund limit.\n")
	patch.Content.SetPatch("@@ -0,0 +1 @@\n+Apply the refund limit.\n")
	return &genhighbay.FileChangeDetail{Before: before, After: after, Patch: patch}, nil
}

// ApproveAndMerge records the approval and simulates a branch movement for the current result.
func (fixture *verificationPageFixture) ApproveAndMerge(
	_ context.Context, payload *genhighbay.ApproveAndMergePayload,
) (*genhighbay.MergedBranch, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	run := fixture.current
	if payload.RunID == fixture.earlier.RunID {
		run = fixture.earlier
		fixture.merged = &genhighbay.MergedBranch{
			TargetID: run.TargetID, RunID: run.RunID, MergedAgreements: run.Agreements, Branch: "main",
			HeadCommit: strings.Repeat("a", 40), DesignDocPath: new("docs/design/index.md"),
		}
		return fixture.merged, nil
	}
	fixture.approval = &genhighbay.PromotionApproval{
		RunID: run.RunID, TargetID: run.TargetID, Agreements: run.Agreements, ApprovedBy: pageOwner,
		CandidateCommit: run.CandidateCommit, SuiteCommit: run.SuiteCommit, SuiteID: "refund-tests",
		Environment: "simulated devices", ReportDigest: strings.Repeat("c", 64), ScenarioCount: 1,
		Artifacts: map[string]string{}, TestSource: run.TestSource,
	}
	fixture.tip = strings.Repeat("e", 40)
	return nil, genhighbay.MakeBranchChanged(errors.New("The branch moved before integration. Review the destination again."))
}

// MergeChange records where the approved target landed.
func (fixture *verificationPageFixture) MergeChange(
	context.Context, *genhighbay.MergeChangePayload,
) (*genhighbay.MergedBranch, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	run := fixture.current
	fixture.merged = &genhighbay.MergedBranch{
		TargetID: run.TargetID, RunID: run.RunID, MergedAgreements: run.Agreements, Branch: "main",
		HeadCommit: strings.Repeat("a", 40), DesignDocPath: new("docs/design/index.md"),
	}
	return fixture.merged, nil
}

// GetLiveTarget reports the candidate observed by the owner after a trial action.
func (fixture *verificationPageFixture) GetLiveTarget(context.Context) (*genhighbay.LiveTargetStatus, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	return &genhighbay.LiveTargetStatus{LiveTarget: fixture.live}, nil
}

// GetModelConnection reports the model choice for the next start.
func (fixture *verificationPageFixture) GetModelConnection(context.Context) (*genhighbay.ModelConnection, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	return fixture.model, nil
}

// ConfigureModel changes the requested choice for later launches only.
func (fixture *verificationPageFixture) ConfigureModel(
	_ context.Context, payload *genhighbay.ConfigureModelPayload,
) (*genhighbay.ModelConfig, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if payload.Provider == nil || payload.ModelName == nil {
		return nil, errors.New("the fixture expects a direct model")
	}
	fixture.model = &genhighbay.ModelConnection{Connection: genhighbay.NewModelEndpointDirect(&genhighbay.ModelDirect{
		Provider: *payload.Provider, ModelName: *payload.ModelName,
	})}
	return &genhighbay.ModelConfig{Provider: payload.Provider, ModelName: payload.ModelName}, nil
}

// SendTeamMessage acknowledges a request to try something in the running result.
func (fixture *verificationPageFixture) SendTeamMessage(
	_ context.Context, payload *genhighbay.SendTeamMessagePayload,
) (*genhighbay.TeamMessage, error) {
	if payload.ServiceKey != nil {
		return nil, genhighbay.MakeUnprocessable(errors.New("Select the service in the trial context."))
	}
	return fixtureTeamMessage(payload.Text), nil
}

// StartResult refuses a start without a model, as an app with agents does,
// keeps startFailure readable once, then runs the selected result.
func (fixture *verificationPageFixture) StartResult(
	_ context.Context, payload *genhighbay.StartResultPayload,
) (*genhighbay.LiveTargetRecord, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	run := fixture.current
	if fixture.earlier != nil && payload.RunID == fixture.earlier.RunID {
		run = fixture.earlier
	}
	if payload.RunID != run.RunID {
		return nil, genhighbay.MakeNotFound(errors.New("No such result."))
	}
	if fixture.model.Connection.Kind() == genhighbay.ModelEndpointKindNone {
		return nil, genhighbay.MakeLiveModelRequired(errors.New(msgLiveModelRequired))
	}
	if message := fixture.startFailure; message != "" {
		fixture.startFailure = ""
		fixture.live = genhighbay.NewLiveTargetLifecycleStartFailed(&genhighbay.LiveTargetStartFailure{
			CandidateCommit: run.CandidateCommit, AppID: run.AppID,
			FailedAt: run.AcceptedAt, FailedStep: "start", Message: message,
		})
		return nil, genhighbay.MakeLiveTargetFailed(errors.New(message))
	}
	const service = "refunds"
	fixture.live = genhighbay.NewLiveTargetLifecycleRunning(&genhighbay.RunningLiveTarget{
		CandidateCommit: run.CandidateCommit, AppID: run.AppID, URL: "http://127.0.0.1:8101",
		StartedAt: run.AcceptedAt, ActiveModel: fixture.model, Environment: new("simulation"),
		Services: []*genhighbay.LiveServiceTarget{
			{ServiceKey: service, URL: "http://127.0.0.1:8101", AvailablePrompts: []string{"chat-assist"}},
			{ServiceKey: "receipts", URL: "http://127.0.0.1:8102", AvailablePrompts: []string{}},
		},
		Prompts: []*genhighbay.LivePrompt{{ServiceKey: new(service), PromptID: "chat-assist", Version: "rev-two", SentAt: run.AcceptedAt, Confirmed: true}},
	})
	return &genhighbay.LiveTargetRecord{
		CandidateCommit: run.CandidateCommit, URL: "http://127.0.0.1:8101", Message: "The selected result is running.",
	}, nil
}

// StopResult removes the observed process from the fixture's subsequent reads,
// once the page names exactly that process.
func (fixture *verificationPageFixture) StopResult(
	_ context.Context, payload *genhighbay.StopResultPayload,
) (*genhighbay.StopLiveTargetResult, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	running, ok := fixture.live.AsRunning()
	if !ok || running.AppID != payload.AppID {
		return nil, genhighbay.MakeConflict(errors.New("That result isn't running."))
	}
	fixture.live = genhighbay.NewLiveTargetLifecycleNone(&genhighbay.LiveTargetNone{})
	return &genhighbay.StopLiveTargetResult{Stopped: true, Message: "Stopped the selected result."}, nil
}
