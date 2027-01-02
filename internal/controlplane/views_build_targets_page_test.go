// These tests follow the served browser controls that change an exact build or proposal.
package controlplane

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// buildOperationsPageFixture exposes the visible results of the build actions.
// The control plane's operation tests exercise whether those actions are eligible.
type buildOperationsPageFixture struct {
	*ControlPlane
	mu               sync.Mutex
	progress         *genhighbay.BuildTargetProgress
	merged           *genhighbay.BuildTarget
	summaries        []*genhighbay.AgreedChangeSummary
	aside            bool
	waiting          bool
	untitledSetAside *genhighbay.BuildAgreement
	copyMissing      bool
	// slice is the saved service slice get_build reports, when the journey
	// has a Builder working on one; its files are readable while it works.
	slice *genhighbay.BuilderSliceProgress
}

// buildProposalPageFixture keeps the selected proposals on their saved revisions,
// with an observed build target whose acceptance the browser can read back.
type buildProposalPageFixture struct {
	*ControlPlane
	mu          sync.Mutex
	progress    *genhighbay.BuildTargetProgress
	summaries   []*genhighbay.AgreedChangeSummary
	earlier     *genhighbay.ChangeCard
	latest      *genhighbay.ChangeCard
	refuseStart bool
}

// earlierAgreementPageFixture changes an earlier Agreement just before the
// dependent confirmation arrives. All confirmations run through the server.
type earlierAgreementPageFixture struct {
	*buildProposalPageFixture
	beforeDependent func()
	fired           atomic.Bool
}

// ConfirmIntent lets the first dependent confirmation race with another tab.
func (fixture *earlierAgreementPageFixture) ConfirmIntent(
	ctx context.Context, payload *genhighbay.ConfirmIntentPayload,
) (*genhighbay.ChangeCard, error) {
	if payload.ChangeID == fixture.latest.ChangeID && fixture.fired.CompareAndSwap(false, true) {
		fixture.beforeDependent()
	}
	return fixture.ControlPlane.ConfirmIntent(ctx, payload)
}

// GetWorkspace leaves an earlier request's new title out of the separate
// workspace read, as when Studio sees the new Agreement first.
func (fixture *earlierAgreementPageFixture) GetWorkspace(
	ctx context.Context,
) (*genhighbay.WorkspaceOverview, error) {
	workspace, err := fixture.buildProposalPageFixture.GetWorkspace(ctx)
	if err != nil || !fixture.fired.Load() {
		return workspace, err
	}
	workspace.AgreementSummaries = slices.DeleteFunc(workspace.AgreementSummaries, func(item *genhighbay.AgreedChangeSummary) bool {
		return item.ChangeID == fixture.earlier.ChangeID
	})
	return workspace, nil
}

// newWorkingCopyPageFixture serves one unresolved review on an accepted target.
func newWorkingCopyPageFixture(t *testing.T) (*buildOperationsPageFixture, *genhighbay.WorkingCopyReview) {
	t.Helper()
	cp := pageControlPlane(t, Options{})
	guide, user := asCaller(pageOwner, CallerGuide), asCaller(pageOwner, CallerUser)
	const title = "Cap shipment refunds"
	card := mustPropose(t, cp, guide, "shipments", title, refundAnalysis(title))
	agreed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: map[string]string{}, Examples: card.Examples,
	})
	require.NoError(t, err)
	progress, summaries := viewsBuildTargetFixture(agreed.ChangeID, agreed.RequestRevision, title, "main")
	review := &genhighbay.WorkingCopyReview{
		ID: genhighbay.WorkingCopyReviewID(strings.Repeat("c", 32)), Folder: ".highbay-build",
		Checkout:       genhighbay.NewWorkingCopyCheckoutOnBranch(&genhighbay.WorkingCopyBranch{Name: "topic"}),
		Commit:         genhighbay.RepositoryCommit(strings.Repeat("a", 40)),
		ExpectedBranch: "highbay/build-1-shipments", ExpectedBase: genhighbay.RepositoryCommit(strings.Repeat("b", 40)),
		Paths: []string{"rate.txt", "prior/notes.txt"}, PathCount: 2, ObservedAt: time.Now().UTC().Format(time.RFC3339),
	}
	progress.WorkerBlockers = []*genhighbay.BuildWorkerBlocker{{
		Worker:  &genhighbay.BuildWorker{Role: "builder", Handle: "shipment-builder", ServiceKey: new("shipments")},
		Blocker: genhighbay.NewBuildWorkerBlockWorkingCopyReview(review),
	}}
	fixture := &buildOperationsPageFixture{
		ControlPlane: cp, progress: progress, merged: progress.Target, summaries: summaries,
		slice: &genhighbay.BuilderSliceProgress{
			ServiceKey: "shipments", State: "active", WorkerHandle: new("shipment-builder"), ConflictPaths: []string{},
		},
	}
	return fixture, review
}

// TestViewsPageRechecksTheBuilderCopy proves that Needs you and Build show
// the same saved review and that each action addresses the exact review.
func TestViewsPageRechecksTheBuilderCopy(t *testing.T) {
	t.Parallel()
	fixture, review := newWorkingCopyPageFixture(t)
	fixture.untitledSetAside = &genhighbay.BuildAgreement{
		ChangeID: "separate-request", RequestRevision: fixture.merged.Agreements[0].RequestRevision,
	}
	ps := startPageServer(t, fixture)
	ps.act("remove-working-copy", func() {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		fixture.copyMissing = true
	})
	ps.act("restore-working-copy", func() {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		fixture.copyMissing = false
	})
	runPageScript(t, ps, map[string]any{"target": fixture.progress.Target.ID, "review": review.ID}, `
const selector = '[data-copy-review="' + input.review + '"]';
const openBuild = link => openPage(origin, {link, search: "?view=build"});
const openReview = async page => {
  await until(() => page.$(selector)?.textContent.includes("Uncommitted changes block the branch switch"), "Build lost the working copy review");
  expect(page.text(selector).includes("2 paths from the last check") &&
    page.text(selector).includes("Commit or stash the changes, including new files. Then check again to resume."),
    "the review did not explain the blocking checkout and how to preserve the work");
  (await until(() => page.$("#highbay-team-toggle[data-has-requests]"), "the working copy review did not count in Team")).click();
  await until(() => page.text("#highbay-workspace-team-panel").includes("2 uncommitted files"), "Needs you lost the same review");
  expect(!page.$$("main button").some(item => item.textContent.trim() === "Start the agents"),
    "The copy review offered a worker restart");
  const link = page.$$("#highbay-workspace-team-panel a").find(item => item.textContent.trim() === "Review");
  expect(link !== undefined, "The review did not link to Build");
  link.click();
  await until(() => page.$(":focus") === page.$(selector + " [data-copy-review-heading]"),
    "Needs you did not focus the saved review");
};
let page = await openBuild(input.link);
await openReview(page);
page.close();
page = await openBuild(input.link + "-1");
await openReview(page);
const route = "/build/target/" + input.target + "/working-copy-reviews/" + input.review + "/check";
expect(page.sent("POST", route).length === 0, "opening the review modified it");
const findFileAction = label => page.$$(".dp button").find(item => item.textContent.trim() === label);
const lastCheck = name => page.$$(selector + ' [aria-label="Files from the last check"] button')
  .find(item => item.getAttribute("aria-label") === "Open " + name);
const closeFiles = () => page.$('.dp-head button[aria-label="Close Shipments Builder’s files"]').click();
const gone = lastCheck("prior/notes.txt");
expect(gone !== undefined, "the notice lost the name saved by the last check");
gone.focus();
gone.click();
await until(() => page.text(".dp").includes("Highbay couldn’t match prior/notes.txt to a single current file."),
  "the old path opened a file with the same basename in a different directory");
expect(!page.$(".build-copy-file-detail"), "the old path guessed a current file");
const otherNotes = '.dp button[aria-label="Open other/notes.txt"]';
expect(page.$(otherNotes)?.closest("[hidden]"), "the warning surfaced unrelated files without a separate action");
findFileAction("Browse current files").click();
await until(() => page.$(":focus") === page.$('.dp input[aria-label="Search files"]') &&
  page.$(otherNotes) && !page.$(otherNotes).closest("[hidden]"), "browsing did not reveal the current list and focus search");
closeFiles();
await until(() => page.$(":focus") === gone, "closing a missing match did not return to its last-check link");
const saved = lastCheck("rate.txt");
saved.focus();
saved.click();
await until(() => page.$('.build-copy-file-detail [role="tab"][aria-selected="true"]')?.textContent.trim() === "Current" &&
  page.$(".build-copy-file-detail pre code"),
  "the exact last-check match did not open its current file");
expect(page.text(".build-copy-file-detail h3") === "rate.txt", "the last-check link opened a different file");
page.$('.dp-head button[aria-label="Back to files"]').click();
await until(() => page.$(":focus") === page.$('.dp input[aria-label="Search files"]'),
  "Back from a last-check link did not focus the current list");
closeFiles();
await until(() => page.$(":focus") === saved, "closing the current list did not return to its last-check link");
const browse = page.$$("main button").find(item => item.textContent.trim() === "Review files");
expect(!page.$$(selector + " button").some(item => item.textContent.trim() === "Review files"),
  "the warning duplicated the service's Review files route");
expect(browse !== undefined && !browse.disabled, "the review had no way to open its files");
expect(page.text("main").includes("Highbay could not read all request titles."),
  "the unrelated missing title had no notice");
await control(origin, "act", {key: "remove-working-copy"});
browse.focus();
browse.click();
const missingCopy = await until(() => page.$$('.dp [role="status"]')
  .find(item => item.textContent.includes("Highbay can't find the Builder's working copy at .highbay-build in the project.")),
  "the file pane did not explain why the copy could not be read");
expect(page.$('.dp input[aria-label="Search files"]')?.closest("[hidden]") &&
  !findFileAction("Refresh") && page.$('.dp-head button[aria-label="Back to Build"]'),
  "the missing folder left stale controls visible or no way back to Build");
expect(missingCopy.textContent.includes("reopen the files from Build") && !missingCopy.textContent.includes("Refresh"),
  "the missing folder's message named a control the file pane hides");
page.$('.dp-head button[aria-label="Back to Build"]').click();
await until(() => !page.$(".dp") && page.$(":focus") === browse,
  "returning to Build lost the review and its focus");
await control(origin, "act", {key: "restore-working-copy"});
browse.click();
const file = await until(() => page.$('.dp button[aria-label="Open rate.txt"]'),
  "reopening the same review after external restoration did not list its files");
file.focus();
file.click();
await until(() => page.text(".dp pre code") === "7\n", "the file pane did not open the current file");
expect(!page.$$('.dp [role="tab"]').some(tab => tab.textContent.trim() === "Committed"),
  "an unchanged committed comparison offered an empty tab");
for (const [label, text] of [["Staged", "@@ -1 +1 @@\n-7\n+8\n"], ["Unstaged", "@@ -1 +1 @@\n-8\n+7\n"]]) {
  const tab = page.$$('.dp [role="tab"]').find(item => item.textContent.trim() === label);
  expect(tab !== undefined, "the pane lost the " + label + " comparison");
  tab.dispatchEvent(new page.win.KeyboardEvent("keydown", {key: "Enter", bubbles: true}));
  await until(() => tab.getAttribute("aria-selected") === "true" && page.text(".dp pre code") === text,
    "the pane changed or mixed the " + label + " comparison");
}
page.$('.dp-head button[aria-label="Back to files"]').click();
await until(() => page.$(":focus") === file, "Back did not return to the selected file");
page.$('.dp button[aria-label="Open services/shipments/testdata/sample15.txt"]').click();
await until(() => page.$(".dp")?.textContent.includes("the fixture file changed"), "a stale file did not ask to reopen the list");
page.$('.dp-head button[aria-label="Back to files"]').click();
await until(() => page.$(":focus") === page.$('.dp input[aria-label="Search files"]'),
  "a refreshed list did not place focus on search after losing the selected row");
const refreshedFile = name => page.$$('.dp [aria-label="Changed files"] button')
  .find(item => item.querySelector(".file-review-name")?.textContent.trim() === name && !item.disabled && !item.closest("[hidden]"));
const missingFile = await until(() => refreshedFile("sample14.txt"), "the refreshed list did not reopen");
missingFile.click();
await until(() => page.text(".dp").includes("This file is no longer in the current working-copy list."),
  "a vanished file did not show its own refusal");
expect(!findFileAction("Refresh"), "a vanished file was mistaken for a missing copy");
page.$('.dp-head button[aria-label="Back to files"]').click();
const emptyFile = await until(() => refreshedFile("sample13.txt"), "Back from the absent file did not reopen the list");
emptyFile.click();
await until(() => page.$('.dp [role="tabpanel"]:not([hidden])')?.textContent.trim() === "This file is empty.",
  "the empty file lost its Current view");
expect(!page.$('.dp [role="tabpanel"]:not([hidden]) pre code'),
  "the empty file rendered a placeholder code block");
expect(page.$$('.dp [role="tab"]').map(tab => tab.textContent.trim()).join("|") === "Current",
  "the empty file showed comparisons with no changes");
closeFiles();
await until(() => !page.$(".dp"), "the file pane remained open");
expect(page.sent("POST", route).length === 0, "reading files modified the review");
const button = page.$$(selector + " button").find(item => item.textContent.trim() === "Check again");
expect(button !== undefined && !button.disabled, "the saved review had no recheck action");
button.click();
await until(() => page.sent("POST", route).length === 1, "the check did not address the shown review");
await until(() => !page.$(selector) && !page.$("#highbay-team-toggle[data-has-requests]"), "the cleared review remained visible");
// The Builder still works on the service, so its files stay one click away.
const serviceFiles = await until(() => page.$$("main button")
  .find(item => item.textContent.trim() === "Review files" && !item.disabled),
  "the working service lost its files once the review cleared");
serviceFiles.click();
await until(() => refreshedFile("rate.txt"), "the service's files did not open after the review cleared");
expect(page.sent("GET", "/build/target/" + input.target + "/services/shipments/working-copy/files").length > 0,
  "the service's files were not read by service");
page.close();
`)
}

// TestViewsPageExplainsHowToPreserveDetachedWork checks the owner's decision
// when the last completed check found changes outside any branch.
func TestViewsPageExplainsHowToPreserveDetachedWork(t *testing.T) {
	t.Parallel()
	fixture, review := newWorkingCopyPageFixture(t)
	review.Checkout = genhighbay.NewWorkingCopyCheckoutDetached(&genhighbay.DetachedWorkingCopy{})
	runPageScript(t, startPageServer(t, fixture), map[string]any{}, `
const page = await openPage(origin, {link: input.link, search: "?view=build"});
const warning = await until(() => page.$("[data-copy-review]"), "Build did not show the detached copy review");
const details = page.$('[data-copy-review] button[aria-expanded]');
details.click();
await until(() => details.getAttribute("aria-expanded") === "true", "Folder and branches did not open");
expect(page.$$("[data-copy-review] .build-copy-location code").some(code => code.textContent === "a".repeat(40)) &&
  warning.textContent.includes("Create a branch and commit, or stash the changes, including new files."),
  "the detached copy did not name its commit and preserve the changes on a branch");
expect(warning.textContent.includes("stash the changes, including new files"),
  "the stash instruction omitted untracked work");
page.close();
`)
}

// TestViewsPageActsOnTheBuildItShows follows preparation, pause, set aside,
// restore, and another check of an earlier merge through the page.
func TestViewsPageActsOnTheBuildItShows(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{})
	guide, user := asCaller(pageOwner, CallerGuide), asCaller(pageOwner, CallerUser)
	const title = "Cap shipment refunds"
	card := mustPropose(t, cp, guide, "shipments", title, refundAnalysis(title))
	agreed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: map[string]string{}, Examples: card.Examples,
	})
	require.NoError(t, err)
	const laterTitle = "Notify customers about refunds"
	later := mustPropose(t, cp, guide, "notifications", laterTitle, refundAnalysis(laterTitle))
	laterAgreed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: later.ChangeID, RequestRevision: later.RequestRevision,
		Answers: map[string]string{}, Examples: later.Examples,
	})
	require.NoError(t, err)
	preparing, summaries := viewsBuildTargetFixture(agreed.ChangeID, agreed.RequestRevision, title, "main")
	preparing.Setup.Progress = genhighbay.NewBuildSetupStatePreparing(&genhighbay.BuildSetupPreparing{Step: "prepare_base"})
	merged := *preparing.Target
	merged.ID = genhighbay.BuildTargetID(strings.Repeat("e", 32))
	preparing.Target.Agreements = append(preparing.Target.Agreements, &genhighbay.BuildAgreement{
		ChangeID: laterAgreed.ChangeID, RequestRevision: laterAgreed.RequestRevision,
	})
	summaries = append(summaries, &genhighbay.AgreedChangeSummary{
		ChangeID: laterAgreed.ChangeID, RequestRevision: laterAgreed.RequestRevision, Summary: laterTitle,
	})
	fixture := &buildOperationsPageFixture{
		ControlPlane: cp, progress: preparing, merged: &merged, summaries: summaries,
	}
	ps := startPageServer(t, fixture)
	runPageScript(t, ps, map[string]any{
		"target": preparing.Target.ID, "mergedTarget": merged.ID,
		"change": agreed.ChangeID, "revision": agreed.RequestRevision, "title": title, "laterTitle": laterTitle,
	}, `
const button = (page, text, root = "") => page.$$(root + " button").find(b => b.textContent.trim() === text);
const clickButton = async (page, text, root) => {
  const action = await until(() => {
    const item = button(page, text, root);
    return item && !item.disabled && item;
  }, "the page did not offer " + text);
  action.click();
};
const menu = async (page, name, choice) => {
  const trigger = await until(() => page.$('button[aria-label="' + name + '"]'), name + " did not appear");
  trigger.focus();
  trigger.dispatchEvent(new page.win.KeyboardEvent("keydown", {key: "Enter", bubbles: true}));
  const item = await until(() => page.$$('[role="menuitem"]').find(el => el.textContent === choice), choice + " did not appear");
  item.click();
};
const openBuild = link => openPage(origin, {link, search: "?view=build"});
let page = await openBuild(input.link);
await until(() => page.text("main h1") === "Generating service contracts and code", "the unfinished target did not appear");
const pause = await until(() => page.$('button[aria-label="Pause build"]'), "the preparing build could not be paused");
pause.click();
const pausePath = "/build/target/" + input.target + "/pause";
expect(page.sent("POST", pausePath).length === 0, "opening the pause dialog paused the build");
await clickButton(page, "Pause build", "#pause-build[open]");
await until(() => page.sent("POST", pausePath).length === 1, "pause did not name the preparing target");
await until(() => page.text("main h1") === "Build paused", "the paused target did not appear");
const pausedPage = page.$("main").cloneNode(true);
for (const service of pausedPage.querySelectorAll('[data-build-stage="service"]')) service.closest("li").remove();
const words = [];
const text = page.win.document.createTreeWalker(pausedPage, page.win.NodeFilter.SHOW_TEXT);
while (text.nextNode()) words.push(text.currentNode.textContent);
expect((words.join(" ").match(/\bpaused\b/gi) ?? []).length === 1,
  "the paused build should show its state once outside the service rows");
expect(button(page, "Resume build", ".build-stage-actions") !== undefined,
  "Resume build did not take the Pause slot");
page.close();

const endingConfirmations = [];
const openSetAside = async page => {
  await menu(page, "Actions for " + input.title, "Set aside");
  const aside = await until(() => page.$("#build-set-aside[open]"), "set aside did not ask for confirmation");
  endingConfirmations.push(aside.textContent);
};
page = await openPage(origin, {link: input.link + "-1"});
await until(() => page.text('[aria-label="Requests in this build"]').includes(input.laterTitle), "Project lost the second request");
await openSetAside(page);
page.close();

page = await openBuild(input.link + "-2");
await until(() => page.text(".build-membership").includes(input.laterTitle), "Build lost the second agreement");
await openSetAside(page);
expect(endingConfirmations.every(text =>
  text.includes("This ends the build.") && text.includes("Existing project files and Git commits stay in place.") &&
  text.includes("depend on it")), "Project or Build misstated the consequence of setting aside the first agreement");
expect(page.sent("POST", "/build/set-aside").length === 0, "opening the confirmation set the agreement aside");
await clickButton(page, "Set aside", "#build-set-aside[open]");
const setAside = await until(() => page.sent("POST", "/build/set-aside")[0], "the browser did not set the agreement aside");
expect(setAside.body.agreement.change_id === input.change && setAside.body.agreement.request_revision === input.revision &&
  setAside.body.from.kind === "current_target" && setAside.body.from.target_id === input.target,
  "set aside did not name the exact agreement and the current target");
// The person waited on the confirmation, so the page follows the ended build
// to Work, and one notice there names the request as confirmed, with no link
// to the page it is on.
await until(() => page.$('main[data-view="project"]') && page.win.location.search === "" &&
  page.$$(".set-aside-notice").length === 1 &&
  page.$('.set-aside-notice[role="status"] p')?.textContent === "“" + input.title + "” was set aside from the build. The build ended." &&
  page.$(".set-aside-notice a") === null,
  "the page did not return to Work and report the ended build there");
page.close();

page = await openPage(origin, {link: input.link + "-3"});
await clickButton(page, "Set aside (1)");
const restore = await until(() => page.$('#project-set-aside:not([hidden]) button[aria-label="Resume ' + input.title + '"]'),
  "the saved agreement could not be resumed from the project");
const restorePath = "/build/set-aside/restore";
const fetchPage = page.win.fetch;
let resumeReplyReplaced = false;
let showExactAgreement = false;
const differentRevision = "d".repeat(64);
page.win.fetch = async (url, init) => {
  const path = new URL(url, page.win.location.href).pathname;
  const reply = await fetchPage(url, init);
  if (path === restorePath && init?.method === "POST") {
    await reply.text();
    resumeReplyReplaced = true;
    // This route declares no 503 refusal. The write was already saved.
    return { ...reply, status: 503, text: async () => JSON.stringify({
      name: "unavailable", id: "resume-read-failed", message: "The workspace read was interrupted.",
      fault: false, temporary: true, timeout: false,
    }) };
  }
  if (!resumeReplyReplaced || showExactAgreement || path !== "/workspace/overview" || reply.status !== 200) return reply;
  const workspace = JSON.parse(await reply.text());
  for (const list of ["waiting_agreements", "preparing_agreements", "ready_agreements"]) {
    workspace[list] = workspace[list].filter(item => item.change_id !== input.change);
  }
  workspace.waiting_agreements.push({change_id: input.change, request_revision: differentRevision});
  return {...reply, text: async () => JSON.stringify(workspace)};
};
restore.click();
const restored = await until(() => page.sent("POST", restorePath).find(item => item.status === 204), "resume did not acknowledge the saved agreement");
expect(restored.body.change_id === input.change && restored.body.request_revision === input.revision,
  "resume did not name the exact saved agreement");
const placementNotice = () => page.text("#highbay-workspace-notices");
await until(() => !button(page, "Set aside (1)") && placementNotice().includes("couldn’t confirm whether it resumed"),
  "a different waiting revision or disappearance from Set aside was treated as confirmation");
showExactAgreement = true;
page.win.dispatchEvent(new page.win.PopStateEvent("popstate"));
await until(() => !button(page, "Set aside (1)") && page.text('section[aria-label="Waiting requests"]').includes(input.title),
  "the restored agreement did not move to the project’s waiting list");
expect(!placementNotice().includes("couldn’t confirm") && page.sent("POST", restorePath).length === 1,
  "reading the resumed agreement left its outcome unconfirmed or resent the action");
// Run checks again keeps focus while its reply is outstanding. A reply the
// page can't read leaves the outcome unknown: the notice under the merge
// names it, and the page neither resends the press nor leaves Work.
const retryPath = "/build/target/" + input.mergedTarget + "/check-again";
const checksLabel = "Run checks again for " + input.title;
const answer = "Highbay opened a checks-only build for these changes, but a disk error means restarting this computer can undo it.";
const fetchChecks = page.win.fetch;
const refused = "Highbay couldn’t start these checks.";
let presses = 0;
let releaseUnreadable;
let hideMerge = false;
page.win.fetch = async (url, init) => {
  const path = new URL(url, page.win.location.href).pathname;
  if (hideMerge && path === "/workspace/overview") {
    const reply = await fetchChecks(url, init);
    if (reply.status !== 200) return reply;
    const workspace = JSON.parse(await reply.text());
    workspace.checkable_merges = [];
    return {...reply, text: async () => JSON.stringify(workspace)};
  }
  if (path !== retryPath || init?.method !== "POST") return fetchChecks(url, init);
  presses++;
  if (presses === 1) {
    // This press never reaches the server, and its reply can't be read.
    await new Promise(resolve => { releaseUnreadable = resolve; });
    return { status: 500, headers: new Headers(), text: async () => "upstream connection reset" };
  }
  if (presses === 2) {
    // This press never reaches the server either, which answers with a fault.
    return { status: 500, headers: new Headers({"Content-Type": "application/json"}), text: async () => JSON.stringify({
      name: "fault", id: "checks-not-started", message: refused, fault: true, temporary: false, timeout: false,
    }) };
  }
  // The third press reaches the server, which opens the checks build; its
  // reply says the save may not last.
  const reply = await fetchChecks(url, init);
  await reply.text();
  return { ...reply, status: 500, text: async () => JSON.stringify({
    name: "fault", id: "checks-save-unflushed", message: answer, fault: true, temporary: false, timeout: false,
  }) };
};
let checks = await until(() => { const item = button(page, checksLabel); return item && !item.disabled && item; },
  "the page did not offer " + checksLabel);
checks.focus();
checks.click();
await until(() => releaseUnreadable !== undefined && page.$(":focus") === checks && checks.getAttribute("aria-busy") === "true" &&
  !checks.disabled, "Run checks again dropped focus while its reply was outstanding");
releaseUnreadable();
const unknown = "Highbay couldn’t confirm whether checks started again for " + input.title + ".";
await until(() => page.$('section[aria-label="Merged"] [role="status"]')?.textContent === unknown &&
  page.$(":focus") === checks && checks.getAttribute("aria-busy") === null,
  "an unreadable reply did not leave its outcome unknown under the merge it named");
expect(page.$('main[data-view="project"]') && presses === 1 && page.sent("POST", retryPath).length === 0,
  "an unreadable reply left Work or sent the press again");
// A read that no longer offers the merge ends the unknown outcome, which
// stays gone when a later read offers the merge again. Showing the tab again
// reads the workspace without leaving the page.
hideMerge = true;
page.setHidden(true);
page.setHidden(false);
await until(() => !button(page, checksLabel) && !page.win.document.body.textContent.includes("couldn’t confirm"),
  "a read that no longer offered the merge kept its unknown outcome");
hideMerge = false;
page.setHidden(true);
page.setHidden(false);
checks = await until(() => { const item = button(page, checksLabel); return item && !item.disabled && item; },
  "the merge was not offered again");
expect(!page.win.document.body.textContent.includes("couldn’t confirm") && presses === 1,
  "an unknown outcome came back when a read showed its facts again");
checks.focus();
// The server's answer is kept in its own words. While the read shows no
// build for the merge, the answer stays under the merge it names and the
// page stays on Work.
checks.click();
await until(() => page.$('section[aria-label="Merged"] [role="status"]')?.textContent === checksLabel + ": " + refused &&
  page.$(":focus") === checks && checks.getAttribute("aria-busy") === null,
  "an answer about a press that opened no build did not stay under the merge it named");
expect(page.$('main[data-view="project"]') && presses === 2 && page.win.document.body.textContent.split(refused).length === 2,
  "an answer about a press that opened no build left Work or showed twice");
// Once the read shows the checks build for the merge, the page follows it to
// Build, as a confirmed press does, and shows the warning there once.
checks.click();
await until(() => page.sent("POST", retryPath).length === 1, "checking again did not use the earlier merged target");
await until(() => page.text("main h1") === "Running tests against the assembled build" &&
  page.$('.build-alerts [role="alert"]')?.textContent.includes(answer), "the answered checks did not open on Build with their warning");
expect(page.win.document.body.textContent.split(answer).length === 2 && !page.win.document.body.textContent.includes("couldn’t confirm"),
  "the server's warning showed more than once or beside an unknown outcome");
page.close();
`)

	// Each script below presses Run checks again on a fresh page, after the
	// Go side ends the checks build the script before it opened, so Merged
	// offers the merge again. The press reaches the server, which opens the
	// checks build; answer replaces the reply the page receives.
	const pressChecks = `
const retryPath = "/build/target/" + input.mergedTarget + "/check-again";
const checksLabel = "Run checks again for " + input.title;
const pressChecks = async (link, answer) => {
  const page = await openPage(origin, {link});
  const fetchPage = page.win.fetch;
  page.win.fetch = async (url, init) => {
    const path = new URL(url, page.win.location.href).pathname;
    return path === retryPath && init?.method === "POST" ? answer(await fetchPage(url, init)) : fetchPage(url, init);
  };
  const checks = await until(() => page.$$("button").find(item => item.textContent.trim() === checksLabel && !item.disabled),
    "the page did not offer " + checksLabel);
  checks.click();
  return page;
};
`
	offerChecksAgain := func() {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		fixture.progress, fixture.waiting = nil, false
	}
	checksInput := map[string]any{"mergedTarget": merged.ID, "title": title}
	offerChecksAgain()
	runPageScript(t, ps, checksInput, pressChecks+`
// The checks started, but their reply was lost. The read shows the build for
// the merge, so the page opens it, as it does after a confirmed press, with no
// notice and without pressing again.
const page = await pressChecks(input.link + "-4", async reply => {
  await reply.text();
  return {status: 500, headers: new Headers(), text: async () => "upstream connection reset"};
});
await until(() => page.text("main h1") === "Running tests against the assembled build",
  "a lost reply to checks that started did not open their build");
expect(page.sent("POST", retryPath).length === 1 && !page.win.document.body.textContent.includes("couldn’t confirm"),
  "a lost reply to checks that started sent them again or left their outcome unknown");
page.close();
`)
	offerChecksAgain()
	runPageScript(t, ps, checksInput, pressChecks+`
// The server confirmed a target the read doesn't show, as when another tab
// replaced it between the reply and the read. The page stays on Work rather
// than open a build the server didn't accept for this press.
const page = await pressChecks(input.link + "-5", async reply => {
  const accepted = JSON.parse(await reply.text());
  accepted.target.id = "f".repeat(32);
  return {...reply, text: async () => JSON.stringify(accepted)};
});
await until(() => page.sent("POST", retryPath).length === 1 && page.$('main[data-view="project"]') &&
  !page.$$("button").some(item => item.textContent.trim() === checksLabel),
  "a confirmed press of Run checks again followed a target the server didn't accept");
expect(page.win.location.search === "" && page.text("main h1") !== "Running tests against the assembled build" &&
  !page.win.document.body.textContent.includes("couldn’t confirm"),
  "a confirmed press left Work for a build it didn't open, or doubted its own reply");
page.close();
`)
}

// TestViewsPageRecoversAWaitingFix follows the existing set-aside and resume
// actions from Build and Work using the exact agreement shown in each row.
func TestViewsPageRecoversAWaitingFix(t *testing.T) {
	t.Parallel()
	f, _, older, fix := waitingFixMergeFixture(t)
	olderTitle, ok := loadMetadataRecord(t, f.cp, older.ChangeID).agreementSummary(older.RequestRevision)
	require.True(t, ok)
	fixTitle, ok := loadMetadataRecord(t, f.cp, fix.ChangeID).agreementSummary(fix.RequestRevision)
	require.True(t, ok)
	followUp := orderedAgreementFixture(t, f.cp, "refund-follow-up",
		buildAgreement{ChangeID: fix.ChangeID, RequestRevision: fix.RequestRevision},
	)
	followUpRecord := loadMetadataRecord(t, f.cp, followUp.ChangeID)
	followUpRecord.draftSeq = loadMetadataRecord(t, f.cp, fix.ChangeID).agreementOrder() + 1
	saveMetadataRecord(t, f.cp, followUpRecord)
	ps := startPageServer(t, f.cp)
	ps.act("set-aside-in-another-tab", func() {
		_, err := f.cp.SetAsideChange(f.ctx, &genhighbay.SetAsideChangePayload{
			Agreement: older, From: genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
		})
		require.NoError(t, err)
	})
	ps.act("restore-in-another-tab", func() {
		err := f.cp.RestoreSetAsideChange(f.ctx, older)
		require.NoError(t, err)
	})
	ps.act("set-aside-follow-up", func() {
		_, err := f.cp.SetAsideChange(f.ctx, &genhighbay.SetAsideChangePayload{
			Agreement: followUp.reference(), From: genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
		})
		require.NoError(t, err)
	})
	ps.act("restore-follow-up", func() {
		err := f.cp.RestoreSetAsideChange(f.ctx, followUp.reference())
		require.NoError(t, err)
	})
	ps.act("set-aside-fix", func() {
		_, err := f.cp.SetAsideChange(f.ctx, &genhighbay.SetAsideChangePayload{
			Agreement: fix, From: genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
		})
		require.NoError(t, err)
	})
	ps.act("restore-fix", func() {
		err := f.cp.RestoreSetAsideChange(f.ctx, fix)
		require.NoError(t, err)
	})
	runPageScript(t, ps, map[string]any{
		"older": older, "fix": fix, "olderTitle": olderTitle, "fixTitle": fixTitle,
		"followUp": followUp.reference(), "target": f.payload.TargetID,
	}, `
const route = "/build/set-aside";
// The page harness's project has no current design, so the page names Work
// by the project's name.
const home = "Refunds café";
const waiting = 'section[aria-label="Waiting requests"]';
const dialog = '#build-set-aside[open]';
const button = (page, text, selector = "main") =>
  page.$$(selector + " button").find(item => item.textContent.trim() === text);
const setAsideButton = (page, title) => page.$$(waiting + " button[aria-label]").find(item =>
  item.getAttribute("aria-label") === "Set aside " + title && item.textContent.trim() === "Set aside");
const openConfirmation = async (page, title) => {
  const trigger = await until(() => setAsideButton(page, title), "the waiting request has no visible action");
  trigger.focus();
  trigger.click();
  return until(() => page.$(dialog), "set aside did not ask for confirmation");
};
const readDecision = async page => {
  await until(() => page.text(waiting).includes('Waiting behind “' + input.olderTitle + '”'),
    "the waiting fix did not name its actual blocker");
  const olderRow = setAsideButton(page, input.olderTitle)?.closest("li");
  const fixRow = setAsideButton(page, input.fixTitle)?.closest("li");
  expect(olderRow?.textContent.includes("This design doesn’t include the requests in this build."),
    "the older request did not say why it cannot join the build");
  expect(fixRow?.textContent.includes("Before approval, include this fix or set it aside."),
    "the required fix did not say it blocks approval before the confirmation");
  const fixAction = setAsideButton(page, input.fixTitle);
  expect(page.win.document.getElementById(fixAction?.getAttribute("aria-describedby"))?.textContent.includes("Before approval, include this fix or set it aside."),
    "the action did not announce the approval effect with its accessible name");
};
let page = await openPage(origin, {link: input.link, search: "?view=build"});
await readDecision(page);
expect(!page.$('section[aria-label="Proposals"]'), "Build relabeled waiting requests as proposals");
await openConfirmation(page, input.fixTitle);
expect(page.text(dialog).includes("If you merge this build, it will leave out this fix."),
  "the required fix did not explain the effect on approval");
expect(page.text(dialog).includes("You can resume this request under Set aside in " + home + "."),
  "the waiting request's confirmation did not say where to resume it");
button(page, "Keep waiting", dialog).click();
await until(() => !page.$(dialog), "the confirmation did not dismiss");
expect(page.sent("POST", route).length === 0, "dismissing the confirmation changed placement");
await openConfirmation(page, input.olderTitle);
expect(!page.text(dialog).includes("approval"), "the unrelated request claimed to control approval");
await control(origin, "act", {key: "set-aside-in-another-tab"});
await until(() => page.text(dialog).includes("This option is no longer available") && !button(page, "Set aside", dialog),
  "the old confirmation still offered to change a placement that moved");
button(page, "Close", dialog).click();
await control(origin, "act", {key: "restore-in-another-tab"});
await until(() => page.text(waiting).includes('Waiting behind “' + input.olderTitle + '”'),
  "Build did not pick up the restored blocker through the workspace wait");
// Closing a pending Set aside stops waiting and cancels nothing. Its outcome
// then shows once in the page's notice, naming the request as confirmed,
// with a link to Work and with the view where the person left it, and
// nothing is sent again. Focus stays on the request's Set aside while the
// request stays; when the request leaves, the request in its place takes it.
const notice = ".set-aside-notice";
const requestLink = (title) => page.$$(waiting + " li a").find((link) => link.textContent.trim() === title);
const closedWhilePending = async (reply, role, text, problem, focusAfter = (focused) => focused) => {
  const posted = page.sent("POST", route).length;
  await openConfirmation(page, input.olderTitle);
  await control(origin, "hold", {key: "POST " + route});
  button(page, "Set aside", dialog).click();
  await control(origin, "wait-held", {key: "POST " + route});
  button(page, "Close", dialog).click();
  await until(() => !page.$(dialog), "Close did not dismiss the pending confirmation");
  const focused = page.win.document.activeElement;
  const view = page.win.location.search;
  if (reply !== undefined) await control(origin, "reply", {key: "POST " + route, ...reply});
  await control(origin, "release", {key: "POST " + route});
  await until(() => page.$(notice + '[role="' + role + '"] p')?.textContent === text, problem);
  expect(page.$$(notice).length === 1 && page.$(notice + " a")?.textContent.trim() === "Open " + home,
    "the notice did not show once with its link to " + home);
  expect(page.sent("POST", route).length === posted + 1, "a closed Set aside was sent again");
  const now = page.win.document.activeElement;
  expect(now === focusAfter(focused) && page.win.location.search === view && !page.$(dialog),
    "the page notice moved focus, changed the view or reopened the confirmation: focus on " + now?.tagName + " " +
    (now?.getAttribute("aria-label") ?? now?.textContent?.trim().slice(0, 60)) + ", view " + page.win.location.search);
};
await closedWhilePending({
  status: 500, body: {name: "fault", id: "x", message: "Disconnected.", temporary: false, timeout: false, fault: true},
}, "alert", "Highbay couldn’t confirm whether “" + input.olderTitle + "” was set aside. It’s now under Waiting requests.",
  "a lost reply after Close did not say on the page where the fresh read lists the request");
expect(setAsideButton(page, input.olderTitle) !== undefined, "the request left Waiting after a lost Set aside reply");
await closedWhilePending({
  status: 409, body: {name: "conflict", id: "x", message: "Refused for the test.", temporary: false, timeout: false, fault: false},
}, "alert", "Couldn’t set “" + input.olderTitle + "” aside from Waiting requests. Refused for the test.",
  "a refusal after Close did not show the server's reason on the page");
expect(setAsideButton(page, input.olderTitle) !== undefined, "the request left Waiting after a refused Set aside");
// Pressing the same request again replaces the refusal. This time the server
// sets it aside after the person closed the confirmation.
const posted = page.sent("POST", route).length;
await closedWhilePending(undefined, "status", "“" + input.olderTitle + "” was set aside from Waiting requests.",
  "a Set aside that succeeded after Close did not say so on the page", () => requestLink(input.fixTitle));
const action = page.sent("POST", route).slice(posted).find(item => item.status !== undefined);
expect(action !== undefined, "the Set aside request did not finish");
expect(action.body.agreement.change_id === input.older.ChangeID &&
  action.body.agreement.request_revision === input.older.RequestRevision &&
  action.body.from.kind === "waiting" && action.body.from.target_id === undefined,
  "Build did not send the exact revision from waiting");
// A waiting request leaves no build, so the server reports no build effect.
expect(action.status === 200 && JSON.parse(action.answer).build === "unchanged",
  "Build did not save Set aside from waiting: " + action.status + " " + action.answer);
// The page keeps reading the workspace, so its newest read can still be
// unanswered while it shows the list from an earlier one. The check takes
// the newest read once it is answered, together with the list it shows, and
// never an older answer in its place.
let read;
try {
  await until(() => {
    read = page.sent("GET", "/workspace/overview").at(-1);
    return read?.status !== undefined && page.text(waiting).includes(input.fixTitle) &&
      !page.text(waiting).includes(input.olderTitle) &&
      page.text(waiting).includes("Before approval, include this fix or set it aside.") &&
      button(page, "Add 2 requests to this build", waiting) !== undefined;
  }, "the waiting list did not update after setting aside the blocker");
} catch (error) {
  const overview = read?.status === 200 ? JSON.parse(read.answer) : null;
  throw new Error(error.message + ": " + JSON.stringify({ status: read?.status ?? "unanswered",
    ready: overview?.ready_agreements, waiting: overview?.waiting_agreements, page: page.text("main") }));
}
// That read, made after the Set aside, keeps the required fix and lists the
// saved placement.
const current = read.status === 200 ? JSON.parse(read.answer) : null;
expect(current?.waiting_agreement_details.approval_blockers.some(item =>
  item.change_id === input.fix.ChangeID && item.request_revision === input.fix.RequestRevision) &&
  current.set_aside_agreements.some(item => item.change_id === input.older.ChangeID),
  "the workspace read after Set aside did not keep the required fix and the saved placement: " + read.status);
// The notice's link opens Work, which lists the request under Set aside; the
// notice stays there, now without a link to the page it is on.
page.$(notice + " a").click();
await until(() => page.$('main[data-view="project"]') && button(page, "Set aside (1)") &&
  page.$(notice + '[role="status"] p')?.textContent === "“" + input.olderTitle + "” was set aside from Waiting requests." &&
  page.$(notice + " a") === null, "the notice's link did not open Work with the request under Set aside");
page.close();

page = await openPage(origin, {link: input.link + "-2"});
const aside = await until(() => button(page, "Set aside (1)"), "Work did not show the saved placement");
aside.click();
const resume = await until(() => page.$$('#project-set-aside button').find(item =>
  item.getAttribute("aria-label") === "Resume " + input.olderTitle), "Work could not resume the older agreement");
resume.click();
const restored = await until(() => page.sent("POST", route + "/restore")[0], "Work did not resume the saved agreement");
expect(restored.body.change_id === input.older.ChangeID && restored.body.request_revision === input.older.RequestRevision,
  "Work did not resume the exact saved revision");
await readDecision(page);
const readyRoute = '/views?view=build&focus=waiting-requests';
const readyLinkSelector = waiting + ' a[href="' + readyRoute + '"]';
expect(!page.$(readyLinkSelector), "Work offered the add route while the fix was blocked");
await control(origin, "act", {key: "set-aside-in-another-tab"});
const readyLink = await until(() => page.$(readyLinkSelector),
  "Work did not link the ready requests to the Build action");
expect(readyLink.textContent.trim() === "Review 2 requests in Build", "Work did not name the group that opens in Build");
const focusedAdd = () => until(() => {
  const focused = page.doc.activeElement;
  return focused?.textContent.trim() === "Add 2 requests to this build" && focused.closest(waiting) ? focused : null;
}, "Build did not focus the action that adds both ready requests");
readyLink.focus();
readyLink.click();
await focusedAdd();
await control(origin, "act", {key: "set-aside-follow-up"});
await until(() => page.doc.activeElement === page.$(waiting + " h2") && button(page, "Add to this build now", waiting),
  "Build kept focus on Add when its group changed");
page.win.history.back();
await until(() => page.doc.activeElement === page.$(readyLinkSelector),
  "Back did not restore the waiting link focus in Work");
page.win.history.forward();
await until(() => page.doc.activeElement === page.$(waiting + " h2"),
  "opening the saved Build address did not focus the current group's heading");
page.win.history.back();
await until(() => page.doc.activeElement === page.$(readyLinkSelector),
  "Back from the saved Build address did not restore Work focus");
await control(origin, "act", {key: "restore-follow-up"});
await until(() => page.$(readyLinkSelector)?.textContent.trim() === "Review 2 requests in Build",
  "Work did not pick up the restored ready group");
const reviewWaiting = page.$(readyLinkSelector);
reviewWaiting.focus();
reviewWaiting.click();
await focusedAdd();
await control(origin, "act", {key: "set-aside-follow-up"});
await control(origin, "act", {key: "set-aside-fix"});
await until(() => page.$(waiting) === null, "Build still showed the waiting group after both requests were set aside");
page.win.history.back();
const asideWithoutWaiting = await until(() => page.$('main[data-view="project"]') && page.$(waiting) === null &&
  button(page, "Set aside (3)"), "Back did not open Work without a waiting group");
asideWithoutWaiting.focus();
await control(origin, "act", {key: "restore-fix"});
await until(() => page.$(readyLinkSelector)?.textContent.trim() === "Review request in Build",
  "the restored fix did not appear in Work's waiting group");
expect(page.doc.activeElement === asideWithoutWaiting, "a later waiting request stole focus after Back returned to empty Work");
await control(origin, "act", {key: "restore-follow-up"});
await until(() => page.$(readyLinkSelector)?.textContent.trim() === "Review 2 requests in Build",
  "Work did not restore both ready requests");
page.$(readyLinkSelector).click();
const add = await focusedAdd();
const addPath = "/build/target";
expect(page.sent("POST", addPath).length === 0, "opening Build added requests without confirmation");
add.click();
const admission = await until(() => page.sent("POST", addPath)[0], "Build did not send the ready group");
expect(admission.body.base.kind === "current_target" && admission.body.base.target_id === input.target &&
  admission.body.agreements.length === 2 &&
  admission.body.agreements[0].change_id === input.fix.ChangeID &&
  admission.body.agreements[0].request_revision === input.fix.RequestRevision &&
  admission.body.agreements[1].change_id === input.followUp.ChangeID &&
  admission.body.agreements[1].request_revision === input.followUp.RequestRevision,
  "Build did not add the exact ready revisions in order to the current target");
page.close();
`)
}

// TestViewsPageKeepsASeparateProposalInWork reopens a ready proposal whose
// change is outside the active build after the owner chooses Not now.
func TestViewsPageKeepsASeparateProposalInWork(t *testing.T) {
	t.Parallel()
	fixture := newBuildProposalPageFixture(t, true)
	latest := fixture.latest
	ps := startPageServer(t, fixture)
	runPageScript(t, ps, map[string]any{
		"change": latest.ChangeID, "revision": latest.RequestRevision, "title": latest.Summary,
	}, `
const proposalURL = "?change=" + input.change + "&revision=" + input.revision;
let page = await openPage(origin, {link: input.link, search: proposalURL});
const notNow = await until(() => page.$$("main button").find(button => button.textContent === "Not now"),
  "the ready proposal offered no way to postpone review");
const consequence = page.win.document.getElementById(notNow.getAttribute("aria-describedby"));
expect(consequence?.textContent === "This proposal stays in Work and leaves Needs you.",
  "the person could not tell where to find the proposal after choosing Not now");
await until(() => (page.text("#highbay-team-toggle").match(/Needs you (\d+)/)?.[1] ?? "") !== "", "the proposal did not appear in Needs you before deferral");
const deferPath = "/changes/" + input.change + "/defer";
const fetchPage = page.win.fetch;
let saved = false;
let interruptRead = true;
page.win.fetch = async (url, init) => {
  const path = new URL(url, page.win.location.href).pathname;
  if (saved && interruptRead && path === "/workspace/overview") throw new Error("The workspace read was interrupted.");
  const reply = await fetchPage(url, init);
  if (path === deferPath && init?.method === "POST") saved = reply.status === 204;
  return reply;
};
notNow.click();
const request = await until(() => page.sent("POST", deferPath).find(item => item.status === 204), "Not now did not acknowledge the saved deferral");
expect(request.body.request_revision === input.revision, "Not now did not name the revision being read");
expect(page.sent("POST", "/changes/confirm").length === 0 && page.sent("POST", "/build/target").length === 0,
  "postponing the review agreed to the proposal or changed the build");
await until(() => {
  const notice = page.text("#highbay-workspace-notices");
  const reconnect = page.$('.workspace-top [data-tone="reconnecting"]');
  return notice.includes("Highbay kept the proposal for later.") && reconnect?.textContent.includes("Reconnecting");
}, "the failed workspace read erased the acknowledged deferral");
interruptRead = false;
page.setHidden(true);
page.setHidden(false);
await until(() => {
  const card = page.win.document.activeElement;
  return card?.closest('section[aria-label="Requests and designs"]') &&
    card.textContent.includes("Kept for later · Ready to review") && card.textContent.includes(input.title);
}, "deferral did not focus the kept proposal row in Work");
expect(page.sent("POST", deferPath).length === 1, "catching up after the read failure sent Not now again");
page.close();

page = await openPage(origin, {link: input.link + "-1", search: ""});
const proposal = await until(() => page.$('.workspace-rows a[href="/views' + proposalURL + '"]'),
  "the same proposal could not be reopened after deferral");
expect(!page.$("#highbay-team-toggle[data-has-requests]"), "the postponed proposal returned to Needs you after reload");
proposal.click();
await until(() => page.text("main h1") === input.title, "the exact deferred proposal did not reopen");
page.close();
`)
}

// TestViewsPageKeepsProposalQuestionsAnswerable leaves an unrelated review in
// Needs you while the kept change reopens with both of its questions.
func TestViewsPageKeepsProposalQuestionsAnswerable(t *testing.T) {
	t.Parallel()
	fixture := newBuildProposalPageFixture(t, true)
	const title = "Decide how to notify customers"
	card := mustPropose(t, fixture.ControlPlane, asCaller(pageOwner, CallerGuide), "notices", title,
		refundAnalysis(title, answerQuestions(payoutDraft)...))
	ps := startPageServer(t, fixture)
	ps.act("replace-page-build", func() {
		ps.mu.Lock()
		ps.browserBuild = "replacement-build"
		ps.mu.Unlock()
	})
	ps.act("restore-page-build", func() {
		ps.mu.Lock()
		ps.browserBuild = ""
		ps.mu.Unlock()
	})
	runPageScript(t, ps, map[string]any{
		"change": card.ChangeID, "revision": card.RequestRevision, "title": card.Summary,
		"question": card.Ambiguities[0].ID, "first": payoutQuestion, "second": noticeQuestion,
	}, `
const proposal = "?change=" + input.change + "&revision=" + input.revision;
let page = await openPage(origin, {link: input.link, search: proposal + "&decision=" + input.question});
await until(() => (page.text("#highbay-team-toggle").match(/Needs you (\d+)/)?.[1] ?? "") === "3", "both questions and the unrelated review were not present");
const notNow = await until(() => page.$$("main button").find(button => button.textContent === "Not now" && !button.disabled),
  "the active question offered no way to keep the proposal");
const deferPath = "/changes/" + input.change + "/defer";
const fetchPage = page.win.fetch;
page.win.fetch = async (url, init) => {
  const reply = await fetchPage(url, init);
  if (init?.method !== "POST" || new URL(url, page.win.location.href).pathname !== deferPath) return reply;
  await reply.text();
  throw new Error("The saved Not now reply was lost.");
};
notNow.click();
await until(() => (page.text("#highbay-team-toggle").match(/Needs you (\d+)/)?.[1] ?? "") === "1" &&
  page.win.document.activeElement?.textContent.includes("Kept for later · 2 questions"),
  "the saved deferral was not observed after the reply was lost");
expect(page.sent("POST", deferPath).length === 1, "reading the saved deferral sent Not now again");
expect(page.sent("POST", "/team/messages").length === 0, "Not now posted a message");
page.close();

page = await openPage(origin, {link: input.link + "-1"});
const open = await until(() => page.$('.workspace-rows a[href="/views' + proposal + '"]'),
  "the deferred change did not survive reopening Work");
open.click();
await until(() => page.text(".decision-stepper h2") === input.first && page.text(".proposal-deferred") === "Kept for later",
  "reopening did not show the first kept question");
const answer = await until(() => page.$$(".ui-question-pick").find(button => button.textContent.trim().startsWith("Original payment") && !button.disabled),
  "the kept question could not be answered");
const answerWords = "Use the original payment method.";
page.type(page.$(".ui-question-card textarea"), answerWords);
const key = Object.keys(page.win.localStorage).find(key => key.includes(".proposal-answer:"));
const siblingWords = "Ask the customer to choose.";
const sibling = JSON.stringify({ choice: "custom", words: siblingWords });
page.win.localStorage.setItem(key, sibling);
await control(origin, "act", { key: "replace-page-build" });
page.setHidden(false);
const reload = await until(() => page.$(".workspace-top #highbay-update-reload"), "the inline answer did not offer reload");
expect(answer.disabled && !page.$(".ui-question-card textarea").readOnly, "the stale question still sent answers or stopped editing");
answer.click();
expect(page.sent("POST", "/changes/" + input.change + "/decisions/answers").length === 0, "a stale choice sent an answer");
reload.click();
const recovery = await until(() => page.$('#highbay-update-reload-confirmation[open] textarea[aria-label="Unsent text"]'),
  "reload lost the mounted inline answer after the sibling saved");
expect(recovery.value === input.first + "\n" + answerWords, "reload recovered the wrong question or a sibling's answer");
page.$$("#highbay-update-reload-confirmation button").find((button) => button.textContent === "Keep editing").click();
await control(origin, "act", { key: "restore-page-build" });
page.setHidden(false);
await until(() => !answer.disabled && !page.$("#highbay-update-reload-confirmation[open]"), "the inline choice did not resume on its served build");
answer.click();
await until(() => page.text(".decision-stepper h2") === input.second && (page.text("#highbay-team-toggle").match(/Needs you (\d+)/)?.[1] ?? "") === "2",
  "saving the answer did not clear the deferral and restore the remaining question to Needs you");
expect(page.$(".proposal-deferred") === null, "the proposal stayed kept after recording an answer");
expect(key && page.win.localStorage.getItem(key) === sibling, "answering the question erased a sibling tab's different draft");
const reopened = await openPage(origin, { search: proposal, storage: page.win.localStorage });
await until(() => reopened.text(".decision-stepper h2") === input.first &&
  reopened.$(".ui-question-card textarea")?.value === siblingWords,
  "reopening the other tab did not show its unsent words with the original question");
expect(reopened.text(".ui-question-current").includes("Original payment"),
  "the unsent draft displaced the answer saved by the first tab");
expect(reopened.win.localStorage.getItem(key) === sibling, "reopening changed the sibling tab's unsent draft");
expect(reopened.sent("POST", "/changes/" + input.change + "/decisions/answers").length === 0 &&
  reopened.sent("POST", "/team/messages").length === 0, "reopening sent the sibling draft");
reopened.win.localStorage.removeItem(key);
const renewedWords = "Ask the customer to choose after confirming their address.";
reopened.type(reopened.$(".ui-question-card textarea"), renewedWords);
await until(() => JSON.parse(reopened.win.localStorage.getItem(key))?.words === renewedWords,
  "a deliberate edit did not save after the other tab cleared the old draft");
const refreshed = await openPage(origin, { search: proposal, storage: reopened.win.localStorage });
await until(() => refreshed.$(".ui-question-card textarea")?.value === renewedWords,
  "refresh lost the deliberate new edit");
expect(refreshed.sent("POST", "/changes/" + input.change + "/decisions/answers").length === 0 &&
  refreshed.sent("POST", "/team/messages").length === 0, "reloading sent the new draft");
refreshed.close();
reopened.close();
page.close();
`)
}

// TestViewsPageLandsOnTheBuildUpdate follows Not now and Discard update for
// the active build's own change, including a reload after the discard.
func TestViewsPageLandsOnTheBuildUpdate(t *testing.T) {
	t.Parallel()
	fixture := newBuildProposalPageFixture(t, true)
	user := asCaller(pageOwner, CallerUser)
	guide := asCaller(pageOwner, CallerGuide)
	agreed := fixture.progress.Target.Agreements[0]
	card := mustGetChange(t, fixture.ControlPlane, user, agreed.ChangeID)
	payload := revisionPayload(card.ChangeID, card.RequestRevision, "Change the shipment receipt", card.Examples[0].ID)
	proposed, err := testchange.OpenedDesignCard(fixture.ReviseChange(guide, payload))
	require.NoError(t, err)
	require.NotNil(t, proposed.ProposedRevision)
	ps := startPageServer(t, fixture)
	runPageScript(t, ps, map[string]any{
		"change": card.ChangeID, "revision": proposed.ProposedRevision.RequestRevision, "title": proposed.ProposedRevision.Summary,
		"agreed": card.Summary,
	}, `
const proposal = "?change=" + input.change + "&revision=" + input.revision;
let page = await openPage(origin, {link: input.link, search: proposal});
const notNow = await until(() => page.$$("main button").find(button => button.textContent === "Not now" && !button.disabled),
  "the update offered no way to keep it for later");
const consequence = page.win.document.getElementById(notNow.getAttribute("aria-describedby"));
expect(consequence?.textContent === "This update stays in Build and leaves Needs you.",
  "the person could not tell where to find their build update after choosing Not now");
notNow.click();
const card = await until(() => {
  const active = page.win.document.activeElement;
  return active?.closest('section[aria-label="Proposals"]') &&
    active.textContent.includes("Kept for later") && active.textContent.includes(input.title) && active;
}, "deferral did not focus the kept update card on Build").catch(error => {
  const request = page.sent("POST", "/changes/" + input.change + "/defer")[0];
  const active = page.win.document.activeElement;
  throw new Error(error.message + "\n" + JSON.stringify({
    view: page.win.location.search, step: page.text("main h1"),
    active: active?.outerHTML.slice(0, 320), rail: page.text(".build-waiting").slice(0, 500),
    response: request?.status,
  }));
});
card.querySelector("a").click();
const discard = await until(() => page.$$("main button").find(button => button.textContent === "Discard update" && !button.disabled),
  "the kept update could not be discarded");
discard.click();
const confirm = await until(() => page.$$("dialog[open] button").find(button => button.textContent === "Discard update" && !button.disabled),
  "discard did not ask for confirmation");
confirm.click();
await until(() => {
  const active = page.win.document.activeElement;
  return active?.closest('section[aria-label="Proposals"]') &&
    active.textContent.includes("Discarded") && active.textContent.includes("This build doesn’t change.");
}, "discard did not focus the confirmation card on Build");
expect(page.text('section[aria-label="In this build"]').includes(input.agreed),
  "discard changed the build's saved agreement");
page.close();

page = await openPage(origin, {link: input.link + "-1", search: "?view=build"});
await until(() => page.text('section[aria-label="In this build"]').includes(input.agreed),
  "reopening did not show the original agreement");
expect(!page.text('section[aria-label="Proposals"]').includes("Discarded"),
  "discard confirmation was saved across visits");
page.close();
`)
}

// TestViewsPageAgreesBeforeAddingACombinedDesign confirms each proposal in
// design order and adds the revisions returned by those confirmations.
func TestViewsPageAgreesBeforeAddingACombinedDesign(t *testing.T) {
	t.Parallel()
	fixture := newBuildProposalPageFixtureWithEarlier(t, true, "Send a pickup receipt")
	latest, earlier := fixture.latest, fixture.earlier
	ps := startPageServer(t, fixture)
	runPageScript(t, ps, map[string]any{
		"change": latest.ChangeID, "revision": latest.RequestRevision, "title": latest.Summary,
		"earlierChange": earlier.ChangeID, "earlierRevision": earlier.RequestRevision, "earlierTitle": earlier.Summary,
		"target": fixture.progress.Target.ID,
	}, `
const page = await openPage(origin, {link: input.link, search: "?change=" + input.change + "&revision=" + input.revision});
const agree = await until(() => page.$$("main button").find(button => button.textContent === "Agree and update build" && !button.disabled),
  "the combined design did not offer agreement");
const earlier = page.$$('.proposal-agreement a').find(link => link.textContent === input.earlierTitle);
expect(earlier && earlier.search.includes(input.earlierRevision), "the included earlier proposal did not link to its exact revision");
agree.click();
const add = await until(() => {
  const refused = page.sent("POST", "/changes/confirm").find(item => item.status >= 400);
  return refused || page.sent("POST", "/build/target")[0];
}, "the agreements were not added");
expect(add.path === "/build/target", "confirmation was refused: " + add.answer);
const confirm = page.sent("POST", "/changes/confirm");
expect(confirm.length === 2 && confirm[0].body.change_id === input.earlierChange && confirm[1].body.change_id === input.change &&
  confirm[0].body.request_revision === input.earlierRevision && confirm[1].body.request_revision === input.revision,
  "the browser did not confirm the exact proposals in design order");
expect(add.body.base.kind === "current_target" && add.body.base.target_id === input.target,
  "the combined add did not compare the target the proposal was read against");
const saved = confirm.map(item => JSON.parse(item.answer));
expect(confirm[0].body.reviewed_predecessors.length === 0 &&
  confirm[1].body.reviewed_predecessors.length === 1 &&
  confirm[1].body.reviewed_predecessors[0].change_id === saved[0].change_id &&
  confirm[1].body.reviewed_predecessors[0].request_revision === saved[0].request_revision,
  "the dependent confirmation must name the exact earlier agreement the server returned");
expect(add.body.agreements.length === 2 && add.body.agreements.every((agreement, i) =>
  agreement.change_id === saved[i].change_id && agreement.request_revision === saved[i].request_revision),
  "add did not use the exact agreements returned by confirmation");
await until(() => page.text(".build-membership").includes(input.title) && page.text(".build-membership").includes(input.earlierTitle),
  "the active build did not show both new agreements");
page.close();
`)
}

// TestViewsPageReviewsChangedEarlierAgreement confirms the first request,
// refuses the dependent request against a stale Agreement, and shows the
// current choice in both views before a new confirmation can start Build.
func TestViewsPageReviewsChangedEarlierAgreement(t *testing.T) {
	t.Parallel()
	f := newDeclinedAnswersFixture(t)
	require.NoError(t, f.cp.Close())
	f.cp = pageControlPlane(t, f.options)
	key := declinedNewKey
	choice := *f.decisions[key]
	choice.FlowKey = declinedLaterFlow
	choice.Options = append(choice.Options[:1:1], decisionOption("Text the summary", "Text the summary when the incident closes."))
	f.decisions[key] = &choice
	propose := func(id, title string) *genhighbay.ChangeCard {
		analysis := studioCP1Analysis()
		analysis.Summary = title
		card, err := proposeWithBriefFixture(t, f.cp, f.guide, title, &genhighbay.ProposeChangePayload{
			ChangeID: id, StoryRefreshOpID: f.evaluate(id, key), Analysis: analysis,
		})
		require.NoError(t, err)
		f.card = card
		return card
	}
	review := func(card *genhighbay.ChangeCard) {
		_, err := submitDesignReviewFixture(t, f.cp, asCaller(pageOwner, CallerSkeptic), &genhighbay.SubmitDesignReviewPayload{
			ChangeID: card.ChangeID, ReviewedRevision: card.RequestRevision,
			Findings: []*genhighbay.ReportedSkepticFinding{}, Rechecks: []*genhighbay.ReportedSkepticRecheck{},
		})
		require.NoError(t, err)
	}
	earlier := propose("summary", "Send an incident summary")
	f.answer(key, 0)
	review(earlier)
	f.earlier = earlier
	latest := propose("returns", "Notify customers about returns")
	review(latest)
	f.earlier = nil
	fixture := &earlierAgreementPageFixture{
		buildProposalPageFixture: &buildProposalPageFixture{ControlPlane: f.cp, earlier: earlier, latest: latest},
		beforeDependent: func() {
			card := mustGetChange(t, f.cp, f.user, earlier.ChangeID)
			require.Equal(t, StatusConfirmed, card.Status)
			f.card = card
			revise := func(tag string) {
				analysis := studioCP1RevisionAnalysis(f.card.Examples)
				analysis.Summary = earlier.Summary
				card, err := testchange.OpenedDesignCard(f.cp.ReviseChange(f.guide, &genhighbay.ReviseChangePayload{
					ChangeID: earlier.ChangeID, RequestRevision: f.latest(), Prompt: f.card.Prompt,
					RevisionNote: "Update the summary.", StoryRefreshOpID: f.evaluate(tag, key), Analysis: analysis,
				}))
				require.NoError(t, err)
				f.card = card
			}
			revise("another design")
			require.NoError(t, f.agree())
			revise("summary")
			f.answer(key, 1)
			require.NoError(t, f.agree())
		},
	}
	path := f.cp.cards.path(latest.ChangeID)
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	ps := startPageServer(t, fixture)
	ps.act("check-refusal", func() {
		after, err := os.ReadFile(path)
		assert.NoError(t, err)
		assert.Equal(t, before, after, "the refused dependent Agreement mutated its proposal")
	})
	runPageScript(t, ps, map[string]any{
		"change": latest.ChangeID, "revision": latest.RequestRevision,
		"earlier": earlier.ChangeID, "earlierTitle": earlier.Summary,
	}, `
const search = "?change=" + input.change + "&revision=" + input.revision;
const page = await openPage(origin, {link: input.link, search: search + "&walk=scope"});
const panel = ".proposal-agreement";
const walkPanel = ".walk-story " + panel;
const button = (label, root = panel) => page.$$(root + " button").find(item => item.textContent.trim() === label && !item.disabled);
const confirmations = () => page.sent("POST", "/changes/confirm");
const additions = () => page.sent("POST", "/build/target");
(await until(() => page.$('main a[aria-label^="Previous flow"]'), "Walk scope did not link to the last flow")).click();
const agree = await until(() => button("Agree and build", walkPanel), "the last Walk flow did not offer the combined agreement");
agree.focus();
agree.click();
await until(() => confirmations()[1]?.status === 409, "the dependent confirmation did not refuse the stale Agreement");
await control(origin, "act", {key: "check-refusal"});
const saved = JSON.parse(confirmations()[0].answer);
expect(confirmations()[0].status === 200 && saved.change_id === input.earlier, "the earlier request did not save");
expect(confirmations()[1].body.reviewed_predecessors[0].request_revision === saved.request_revision,
  "the refused request did not name the exact earlier Agreement from the first confirmation");
const reviewChanges = await until(() => button("Show updated choices", walkPanel), "the last Walk flow did not keep Show updated choices beside the attempted agreement");
expect(!button("Agree and build") && !agree.isConnected && additions().length === 0, "the stale Agree control survived the refusal");
expect(page.win.document.activeElement === page.$(walkPanel + " [role=alert] h3"),
  "the interruption did not focus the review notice in the Walk flow");
expect(page.text(walkPanel).includes("No build started."), "Walk did not explain the result of the partial save");
expect(page.$$(walkPanel + " [role=alert] a").some(link =>
  link.textContent === input.earlierTitle && new URL(link.href).searchParams.get("revision") === saved.request_revision),
  "partial progress did not link to the exact Agreement that was saved");
expect(page.win.location.search.includes(input.revision) && !page.$$(walkPanel + " [role=alert] a").some(link =>
  new URL(link.href).searchParams.get("revision") === input.revision),
  "the notice moved away from or added a link back to the proposal already open");

page.$(".walk-bar a").click();
await until(() => page.$("main")?.dataset.view === "proposal" && button("Show updated choices"),
  "Overview lost the review gate after leaving Walk");
const reviewOnOverview = button("Show updated choices");
expect(!reviewChanges.isConnected && !button("Agree and build"), "reopening Overview offered approval before review");
reviewOnOverview.focus();
expect(reviewOnOverview.isConnected && page.win.document.activeElement === reviewOnOverview,
  "the Overview review control could not receive focus: " + reviewOnOverview.outerHTML);
reviewOnOverview.click();
const heading = await until(() => {
  const title = page.$(panel + " [role=status] h3");
  return title?.textContent === "Updated choices" && title;
}, "Show updated choices did not reveal the current choices");
expect(page.win.document.activeElement === heading,
  "Show updated choices left focus on " + page.win.document.activeElement?.outerHTML.slice(0, 200));
expect(page.text(panel).includes("Text the summary when the incident closes."), "the person could not read the current commitment");
expect(!page.text(panel).includes("Email the summary") && confirmations().length === 2 && additions().length === 0,
  "review showed the superseded choice or sent an approval on its own");
const read = page.sent("GET", "/studio/snapshot").filter(item =>
  item.search.includes(input.change) && item.status === 200).at(-1);
const current = JSON.parse(read.answer).based_on.find(item => item.change_id === input.earlier).state.agreed_revision;
expect(page.sent("GET", "/studio/snapshot").some(item => item.status === 200 &&
  new URLSearchParams(item.search).get("change_id") === input.earlier &&
  new URLSearchParams(item.search).get("request_revision") === current),
  "showing the new promise did not read the exact saved earlier revision");
expect(current !== saved.request_revision && page.$$(panel + " [role=status] a").some(link =>
  link.textContent.trim() === "Current version of " + input.earlierTitle && new URL(link.href).searchParams.get("revision") === current),
  "the evidence did not name and link the distinct, current earlier Agreement");
(await until(() => button("Agree and build"), "review did not restore the separate Agree action")).click();
const add = await until(() => additions()[0]?.status === 200 && additions()[0], "the reviewed Agreements were not added");
expect(confirmations().length === 3 && confirmations()[2].body.reviewed_predecessors[0].request_revision === current &&
  add.body.agreements[0].request_revision === current, "Agree or Build sent a revision different from the review");
await until(() => page.$("main")?.dataset.view === "build", "Build did not open with the new Agreements");
page.close();
`)
}

// TestViewsPageFollowsARevisedEarlierRequest keeps a proposal open while the
// request it was designed on gets a new revision. The next workspace change
// rereads the proposal and makes Agree unavailable, without a reload. The page
// links the changed request and promises no Architect update, since one would
// keep the earlier revision and leave Agree unavailable.
func TestViewsPageFollowsARevisedEarlierRequest(t *testing.T) {
	t.Parallel()
	fixture := newBuildProposalPageFixtureWithEarlier(t, false, "Send a pickup receipt")
	latest, earlier := fixture.latest, fixture.earlier
	ps := startPageServer(t, fixture)
	ps.act("revise-earlier", func() {
		_, err := fixture.ReviseChange(asCaller(pageOwner, CallerGuide), revisionPayload(
			earlier.ChangeID, earlier.RequestRevision, "Send a pickup receipt by text message", earlier.Examples[0].ID))
		assert.NoError(t, err)
	})
	runPageScript(t, ps, map[string]any{
		"change": latest.ChangeID, "revision": latest.RequestRevision,
		"earlier": earlier.ChangeID, "earlierTitle": earlier.Summary,
	}, `
const search = "?change=" + input.change + "&revision=" + input.revision;
const page = await openPage(origin, {link: input.link, search});
const agree = () => page.$$("main button").find(button => button.textContent === "Agree and build");
await until(() => agree() && !agree().disabled, "the design built on a ready proposal did not offer agreement");
expect(page.$$(".proposal-agreement a").some(link => link.textContent === input.earlierTitle),
  "Agree did not include the earlier proposal");
const reads = () => page.sent("GET", "/studio/snapshot").filter(read => read.search.includes(input.change));
const before = reads().length;
await control(origin, "act", {key: "revise-earlier"});
await until(() => page.text(".proposal-agreement-earlier").includes("Revised since this design"),
  "the open proposal did not show that its earlier request was revised");
expect(reads().length > before, "the workspace change did not reread the proposal");
expect(agree() === undefined || agree().disabled, "Agree stayed available after the earlier request was revised");
expect(page.text(".proposal-agreement-earlier").includes("You can’t agree because an earlier request below changed after this design."),
  "the panel did not say why Agree is unavailable");
expect(!page.text("main").includes("The Architect needs to update this design before you can agree."),
  "the page promised an update that leaves Agree unavailable");
expect(page.$$(".proposal-agreement-earlier a").some(link =>
  new URL(link.href, origin).searchParams.get("change") === input.earlier),
  "the panel did not link the request that changed");
expect(page.win.location.search === search && page.sent("POST", "/changes/confirm").length === 0,
  "the reader left the proposal or the page agreed on its own");
page.close();
`)
}

// TestViewsPageRetriesARefusedStartWithoutAgreeingAgain checks that a known
// pre-admission refusal keeps the saved design and retries only Add.
func TestViewsPageRetriesARefusedStartWithoutAgreeingAgain(t *testing.T) {
	t.Parallel()
	fixture := newBuildProposalPageFixture(t, false)
	fixture.refuseStart = true
	latest := fixture.latest
	ps := startPageServer(t, fixture)
	runPageScript(t, ps, map[string]any{"change": latest.ChangeID, "revision": latest.RequestRevision}, `
const page = await openPage(origin, {link: input.link, search: "?change=" + input.change + "&revision=" + input.revision});
const agree = await until(() => page.$$("main button").find(button => button.textContent === "Agree and build" && !button.disabled),
  "the first build could not be started");
agree.click();
const retry = await until(() => page.sent("POST", "/changes/confirm").find(item => item.status >= 400) ||
    page.$$("main button").find(button => button.textContent === "Retry build now" && !button.disabled),
  "the refused admission did not offer a retry");
expect(retry.textContent, "confirmation was refused: " + retry.answer);
expect(page.$('main[data-view="proposal"]') &&
  page.text("main").includes("Your agreement is saved.") && page.text("main").includes("Start the build again when that has ended."),
  "the refusal did not leave the saved agreement visible with the next step");
const first = page.sent("POST", "/build/target")[0];
const [confirmation] = page.sent("POST", "/changes/confirm");
expect(first?.body.base.kind === "no_open_build" &&
  first.body.agreements[0].request_revision === JSON.parse(confirmation.answer).request_revision,
  "the refused start did not name the saved agreement");
const findRetry = (tab) => tab.$$("main button").find(button => button.textContent === "Retry build now" && !button.disabled);
const walk = await until(() => page.$$('.proposal-agreement a').find(link => link.textContent.startsWith("Walk the design")),
  "the saved proposal did not offer its Walk");
walk.click();
try {
  await until(() => page.$('main[data-view="walk"]') && findRetry(page), "opening Walk lost the retry for this agreement");
} catch (error) {
  throw new Error(error.message + " at " + page.win.location.search + ": " + page.text("main"));
}
page.win.history.back();
await until(() => page.$('main[data-view="proposal"]') && findRetry(page), "Back lost the retry for this agreement");
const reopened = await openPage(origin, {search: page.win.location.search, storage: page.win.localStorage});
const work = await until(() => reopened.$$('.proposal-agreement a').find(link => link.textContent === "Open Work"),
  "reloading a saved ready agreement did not show where to start it");
work.click();
await until(() => reopened.$$("main button").some(button => button.textContent === "Start build" || button.textContent === "Start build now"),
  "the recovery link did not open Work with its start action");
reopened.close();
const retryAdd = { key: "POST /build/target" };
await control(origin, "answer-later", retryAdd);
const retryButton = findRetry(page);
retryButton.focus();
retryButton.click();
await control(origin, "wait-held", retryAdd);
const readsBeforeRetry = page.sent("GET", "/workspace/overview").length;
await control(origin, "reply", {key: "GET /change-updates", status: 200, body: {version: "retry-target-saved"}});
await until(() => page.sent("GET", "/workspace/overview").slice(readsBeforeRetry).some(item => item.status === 200 &&
  JSON.parse(item.answer).open_build?.target_progress?.target.agreements.some(agreement =>
    agreement.change_id === input.change && agreement.request_revision === first.body.agreements[0].request_revision)),
  "no overview showed the exact Build before the held retry reply");
await until(() => page.$$(".workspace-journey a").some(link => link.textContent.trim() === "Build"),
  "the workspace did not render the observed Build while retry was pending");
expect(page.$('main[data-view="proposal"]') && retryButton.isConnected &&
  retryButton.getAttribute("aria-disabled") === "true" && page.win.document.activeElement === retryButton,
  "the exact Build overview replaced the pending retry or dropped its focus");
await control(origin, "release", retryAdd);
await until(() => page.$('main[data-view="build"]') && page.sent("POST", "/build/target").length === 2,
  "the retry did not start the agreed build");
expect(JSON.stringify(page.sent("POST", "/build/target")[1].body) === JSON.stringify(first.body),
  "retry did not send the same agreement and launch choices");
expect(page.sent("POST", "/changes/confirm").length === 1, "retry confirmed the already-saved proposal again");
page.close();
`)
}

// GetWorkspace reports the saved placement of the agreement and the target
// after each action. The merged target remains available while Build is closed.
func (fixture *buildOperationsPageFixture) GetWorkspace(ctx context.Context) (*genhighbay.WorkspaceOverview, error) {
	workspace, err := fixture.ControlPlane.GetWorkspace(ctx)
	if err != nil {
		return nil, err
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	agreement := fixture.merged.Agreements[0]
	workspace.AgreementSummaries = fixture.summaries
	workspace.ReadyAgreements, workspace.WaitingAgreements = nil, nil
	if fixture.progress != nil {
		members := fixture.progress.Target.Agreements
		last := members[len(members)-1]
		workspace.OpenBuild = &genhighbay.WorkspaceOpenBuild{
			ChangeID: last.ChangeID, RequestRevision: last.RequestRevision,
			StartedAt: time.Unix(1, 0).UTC().Format(time.RFC3339), TargetProgress: fixture.progress,
		}
		for _, blocker := range fixture.progress.WorkerBlockers {
			if review, ok := blocker.Blocker.AsWorkingCopyReview(); ok {
				workspace.Waiting = append(workspace.Waiting, &genhighbay.WorkspaceAttention{
					Request: genhighbay.NewWorkspaceRequestWorkingCopyReview(&genhighbay.WorkspaceWorkingCopyReview{
						TargetID: fixture.progress.Target.ID, ReviewID: review.ID,
					}),
				})
			}
		}
	} else {
		workspace.CheckableMerges = []*genhighbay.BuildTarget{fixture.merged}
	}
	if fixture.aside {
		workspace.SetAsideAgreements = []*genhighbay.BuildAgreement{agreement}
	}
	if fixture.waiting {
		workspace.WaitingAgreements = []*genhighbay.BuildAgreement{agreement}
	}
	if fixture.untitledSetAside != nil {
		workspace.SetAsideAgreements = append(workspace.SetAsideAgreements, fixture.untitledSetAside)
	}
	return workspace, nil
}

// CheckBuildWorkingCopy returns the cleared fixture only for the shown review.
func (fixture *buildOperationsPageFixture) CheckBuildWorkingCopy(
	_ context.Context, p *genhighbay.CheckBuildWorkingCopyPayload,
) (*genhighbay.BuildTargetProgress, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.progress.Target.ID != p.TargetID || len(fixture.progress.WorkerBlockers) == 0 {
		return nil, genhighbay.MakeConflict(errors.New("the fixture review changed"))
	}
	review, ok := fixture.progress.WorkerBlockers[0].Blocker.AsWorkingCopyReview()
	if !ok || review.ID != p.ReviewID {
		return nil, genhighbay.MakeConflict(errors.New("the fixture review changed"))
	}
	cleared := *fixture.progress
	cleared.WorkerBlockers = []*genhighbay.BuildWorkerBlocker{}
	fixture.progress = &cleared
	return fixture.progress, nil
}

// GetBuild reports the fixture's working slice on the shown target, so Build
// offers that service's files with or without a copy review.
func (fixture *buildOperationsPageFixture) GetBuild(
	ctx context.Context, p *genhighbay.GetBuildPayload,
) (*genhighbay.ChangeBuild, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.slice == nil || fixture.progress == nil {
		return fixture.ControlPlane.GetBuild(ctx, p)
	}
	last := fixture.progress.Target.Agreements[len(fixture.progress.Target.Agreements)-1]
	build := &genhighbay.ChangeBuild{ChangeID: p.ChangeID}
	build.Build.SetStarted(&genhighbay.StartedBuild{
		TargetProgress: fixture.progress, RequestRevision: last.RequestRevision,
		StartedAt: time.Unix(1, 0).UTC().Format(time.RFC3339), InForce: true,
		Slices: []*genhighbay.BuilderSliceProgress{fixture.slice}, Builder: &genhighbay.BuilderProgress{Read: true},
		TestWriter: &genhighbay.TestWriterProgress{
			Tests: genhighbay.NewWrittenTestProgressNotUsed(&genhighbay.TestsNotUsed{}), Read: true,
		},
		RequiredTests: []*genhighbay.RequiredTest{}, Answers: []*genhighbay.ConfirmedAnswer{},
		Examples: []*genhighbay.AcceptanceExample{}, CoverageStatements: []*genhighbay.TestCoverageStatement{},
		Approval: "none", Taking: genhighbay.NewBuildDispositionBuilding(&genhighbay.BuildBuilding{}),
	})
	return build, nil
}

// ListBuildWorkingCopyFiles returns a current path outside the saved
// observation while the fixture's service is working.
func (fixture *buildOperationsPageFixture) ListBuildWorkingCopyFiles(
	_ context.Context, p *genhighbay.ListBuildWorkingCopyFilesPayload,
) (*genhighbay.WorkingCopyFiles, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.progress.Target.ID != p.TargetID || fixture.slice == nil || fixture.slice.ServiceKey != p.ServiceKey {
		return nil, genhighbay.MakeNotFound(errors.New("the fixture service changed"))
	}
	if !isWorkingSliceState(fixture.slice.State) {
		return nil, genhighbay.MakeServiceNotInProgress(errors.New("The Builder finished this service."))
	}
	if fixture.copyMissing {
		return nil, genhighbay.MakeNotFound(missingWorkingCopy("Builder", ".highbay-build", reopenFilesFromBuild))
	}
	files := []*genhighbay.WorkingCopyFile{
		{Key: "cmF0ZS50eHQ", Name: "rate.txt", CommittedStatus: " ", IndexStatus: "M", WorktreeStatus: "M"},
		{
			Key: gitPathKey("other/notes.txt"), Name: "other/notes.txt",
			CommittedStatus: " ", IndexStatus: "?", WorktreeStatus: "?",
		},
	}
	// A tab name and a typed backslash-t name, whose labels differ only by one backslash.
	for _, path := range []string{"other/notes\tone.txt", `other/notes\tone.txt`} {
		files = append(files, &genhighbay.WorkingCopyFile{
			Key: gitPathKey(path), Name: workingCopyDisplayName(path),
			CommittedStatus: " ", IndexStatus: "?", WorktreeStatus: "?",
		})
	}
	for n := range 16 {
		path := fmt.Sprintf("services/shipments/testdata/sample%02d.txt", n)
		files = append(files, &genhighbay.WorkingCopyFile{
			Key: genhighbay.GitPathKey(base64.RawURLEncoding.EncodeToString([]byte(path))), Name: path,
			CommittedStatus: " ", IndexStatus: "?", WorktreeStatus: "?",
		})
	}
	matches := []*genhighbay.WorkingCopyPathMatch{}
	if (p.Query == nil || *p.Query == "") && p.Cursor == nil {
		matches = append(matches, &genhighbay.WorkingCopyPathMatch{Name: files[0].Name, Key: files[0].Key})
	}
	committed := &genhighbay.CommittedChanges{}
	committed.State.SetCompared(&genhighbay.ComparedCommits{})
	return &genhighbay.WorkingCopyFiles{
		Revision: genhighbay.WorkingCopyListingRevision(strings.Repeat("d", 64)), Builder: *fixture.slice.WorkerHandle,
		Branch: "highbay/build-1-shipments", Base: genhighbay.RepositoryCommit(strings.Repeat("b", 40)),
		Head: genhighbay.RepositoryCommit(strings.Repeat("a", 40)), ReadAt: time.Unix(2, 0).UTC().Format(time.RFC3339Nano),
		Committed: committed, Total: len(files), Files: files, LastCheckMatches: matches,
	}, nil
}

// GetBuildWorkingCopyFile accepts the exact listing and file selected by the page.
func (fixture *buildOperationsPageFixture) GetBuildWorkingCopyFile(
	ctx context.Context, p *genhighbay.GetBuildWorkingCopyFilePayload,
) (*genhighbay.WorkingCopyFileDetail, error) {
	list, err := fixture.ListBuildWorkingCopyFiles(ctx,
		&genhighbay.ListBuildWorkingCopyFilesPayload{TargetID: p.TargetID, ServiceKey: p.ServiceKey})
	if err != nil {
		return nil, err
	}
	index := slices.IndexFunc(list.Files, func(file *genhighbay.WorkingCopyFile) bool { return file.Key == p.File })
	if p.Revision != list.Revision || index < 0 || list.Files[index].Name == "services/shipments/testdata/sample15.txt" {
		return nil, genhighbay.MakeConflict(errors.New("the fixture file changed"))
	}
	file := list.Files[index]
	switch file.Name {
	case "services/shipments/testdata/sample14.txt":
		return nil, genhighbay.MakeWorkingCopyFileMissing(errors.New("This file is no longer in the current working-copy list."))
	}
	detail := &genhighbay.WorkingCopyFileDetail{
		File: file, Head: genhighbay.RepositoryCommit(strings.Repeat("a", 40)), Current: &genhighbay.FileText{},
		Committed: &genhighbay.CommittedFileChange{},
	}
	detail.Committed.Content.SetCompared(unchangedFilePatch())
	changes := &genhighbay.ResolvedWorkingCopyIndex{Staged: &genhighbay.FilePatch{}, Unstaged: &genhighbay.FilePatch{}}
	detail.Index.SetResolved(changes)
	if file.IndexStatus == "?" {
		text := "fixture text for " + file.Name + "\n"
		if file.Name == "services/shipments/testdata/sample13.txt" {
			text = ""
		}
		detail.Current.Content.SetText(genhighbay.FileTextContentBranchText(text))
		changes.Staged.Content.SetUnchanged(&genhighbay.UnchangedFile{})
		changes.Unstaged.Content.SetUnchanged(&genhighbay.UnchangedFile{})
		return detail, nil
	}
	detail.Current.Content.SetText("7\n")
	changes.Staged.Content.SetPatch("@@ -1 +1 @@\n-7\n+8\n")
	changes.Unstaged.Content.SetPatch("@@ -1 +1 @@\n-8\n+7\n")
	return detail, nil
}

// PauseBuild makes the existing preparation target read back as paused.
func (fixture *buildOperationsPageFixture) PauseBuild(
	context.Context, *genhighbay.PauseBuildPayload,
) (*genhighbay.BuildTargetProgress, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	paused := *fixture.progress
	paused.Paused = true
	fixture.progress = &paused
	return fixture.progress, nil
}

// SetAsideChange ends the one-agreement target.
func (fixture *buildOperationsPageFixture) SetAsideChange(
	context.Context, *genhighbay.SetAsideChangePayload,
) (*genhighbay.SetAsideChangeResult, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	fixture.aside, fixture.progress = true, nil
	return &genhighbay.SetAsideChangeResult{Build: "ended"}, nil
}

// RestoreSetAsideChange puts the agreement back in the waiting list.
func (fixture *buildOperationsPageFixture) RestoreSetAsideChange(
	context.Context, *genhighbay.BuildAgreement,
) error {
	fixture.mu.Lock()
	fixture.aside, fixture.waiting = false, true
	fixture.mu.Unlock()
	return nil
}

// RunChecksAgain exposes a verifying target for the earlier merge.
func (fixture *buildOperationsPageFixture) RunChecksAgain(
	context.Context, *genhighbay.RunChecksAgainPayload,
) (*genhighbay.BuildTargetProgress, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	summary := fixture.summaries[0]
	checking, _ := viewsBuildTargetFixture(summary.ChangeID, summary.RequestRevision, summary.Summary, "main")
	checking.Target.ID = genhighbay.BuildTargetID(strings.Repeat("c", 32))
	setFixtureVerification(checking, genhighbay.VerificationAttempt{RunID: "run-for-earlier-merge", State: "running", AcceptedAt: "2026-12-01T00:00:00Z"})
	fixture.progress = checking
	fixture.waiting = false
	return fixture.progress, nil
}

// newBuildProposalPageFixture provides an evaluated proposal, with an optional
// separate earlier agreement already in the build.
func newBuildProposalPageFixture(t *testing.T, withBuild bool) *buildProposalPageFixture {
	t.Helper()
	return newBuildProposalPageFixtureWithEarlier(t, withBuild, "")
}

// newBuildProposalPageFixtureWithEarlier records the earlier design before the
// latest proposal is evaluated and saved.
func newBuildProposalPageFixtureWithEarlier(
	t *testing.T, withBuild bool, earlierTitle string,
) *buildProposalPageFixture {
	t.Helper()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	fixture := &buildProposalPageFixture{ControlPlane: cp}
	if withBuild {
		const title = "Track shipments"
		initial := mustPropose(t, cp, asCaller(pageOwner, CallerGuide), "shipments", title, refundAnalysis(title))
		agreed, err := cp.ConfirmIntent(asCaller(pageOwner, CallerUser), &genhighbay.ConfirmIntentPayload{
			ChangeID: initial.ChangeID, RequestRevision: initial.RequestRevision, Examples: initial.Examples,
			Answers: map[string]string{},
		})
		require.NoError(t, err)
		fixture.progress, fixture.summaries = viewsBuildTargetFixture(agreed.ChangeID, agreed.RequestRevision, title, "main")
	}
	if earlierTitle != "" {
		fixture.earlier = saveBuildPageProposal(t, cp, "pickup", earlierTitle, "b", nil)
	}
	fixture.latest = saveBuildPageProposal(t, cp, "returns", "Notify customers about returns", "c", fixture.earlier)
	return fixture
}

// saveBuildPageProposal attaches an evaluated Story and any earlier proposal
// that supplies its design before the control plane stores the proposal.
func saveBuildPageProposal(
	t *testing.T, cp *ControlPlane, id, title, key string, earlier *genhighbay.ChangeCard,
) *genhighbay.ChangeCard {
	t.Helper()
	evaluation := baseStudioSystemEval()
	evaluation.Decisions = nil
	op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat(key, 32), id, evaluation)
	if earlier != nil {
		dir, dev, ino := cp.currentWorkspaceTarget()
		refresh := storyRefreshKey{owner: pageOwner, workspaceDir: dir, workspaceDev: dev, workspaceIno: ino}
		cp.storyRefreshMu.Lock()
		cp.storyRefreshes[refresh].revisions = []draftDesignRevision{{
			Ref:     changeRevision{ChangeID: earlier.ChangeID, RequestRevision: earlier.RequestRevision},
			InDraft: true,
		}}
		cp.storyRefreshMu.Unlock()
	}
	analysis := studioCP1Analysis()
	analysis.Summary = title
	card, err := proposeWithBriefFixture(t, cp, asCaller(pageOwner, CallerGuide), title, &genhighbay.ProposeChangePayload{
		ChangeID: id, Analysis: analysis, StoryRefreshOpID: &op,
	})
	require.NoError(t, err)
	_, err = submitDesignReviewFixture(t, cp, asCaller(pageOwner, CallerSkeptic), &genhighbay.SubmitDesignReviewPayload{
		ChangeID: id, ReviewedRevision: card.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)
	return card
}

// GetWorkspace exposes the accepted target alongside the owner’s real saved
// proposal and agreement lists.
func (fixture *buildProposalPageFixture) GetWorkspace(ctx context.Context) (*genhighbay.WorkspaceOverview, error) {
	workspace, err := fixture.ControlPlane.GetWorkspace(ctx)
	if err != nil {
		return nil, err
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.progress != nil {
		agreements := fixture.progress.Target.Agreements
		latest := agreements[len(agreements)-1]
		workspace.OpenBuild = &genhighbay.WorkspaceOpenBuild{
			ChangeID: latest.ChangeID, RequestRevision: latest.RequestRevision, TargetProgress: fixture.progress,
			StartedAt: time.Unix(1, 0).UTC().Format(time.RFC3339),
		}
		workspace.AgreementSummaries = append(workspace.AgreementSummaries, fixture.summaries...)
		workspace.ReadyAgreements = nil
		workspace.WaitingAgreements = nil
	}
	return workspace, nil
}

// AddToBuild refuses the first start when requested and exposes the exact
// membership of a successful addition in subsequent workspace reads.
func (fixture *buildProposalPageFixture) AddToBuild(
	ctx context.Context, payload *genhighbay.AddToBuildPayload,
) (*genhighbay.BuildTargetProgress, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.refuseStart {
		fixture.refuseStart = false
		return nil, genhighbay.MakeWorkingCopyBusy(errors.New("Another build is starting. Start the build again when that has ended."))
	}
	latest := payload.Agreements[len(payload.Agreements)-1]
	progress, _ := viewsBuildTargetFixture(latest.ChangeID, latest.RequestRevision, fixture.latest.Summary, "main")
	progress.Target.ID = genhighbay.BuildTargetID(strings.Repeat("d", 32))
	progress.Target.Agreements = payload.Agreements
	if fixture.progress != nil {
		progress.Target.Agreements = append(append([]*genhighbay.BuildAgreement{}, fixture.progress.Target.Agreements...), payload.Agreements...)
	}
	for _, agreement := range payload.Agreements {
		detail, err := fixture.ControlPlane.GetChange(ctx, &genhighbay.GetChangePayload{ChangeID: agreement.ChangeID})
		if err != nil {
			return nil, err
		}
		card := detail.Card
		fixture.summaries = append(fixture.summaries, &genhighbay.AgreedChangeSummary{
			ChangeID: agreement.ChangeID, RequestRevision: agreement.RequestRevision, Summary: card.Summary,
		})
	}
	fixture.progress = progress
	return fixture.progress, nil
}
