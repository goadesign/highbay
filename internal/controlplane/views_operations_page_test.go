// These tests exercise help, support info, and the unsent-work reload guard.
package controlplane

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/require"
)

// supportPageFixture gives the page observed build and operation data to refresh.
type supportPageFixture struct {
	*ControlPlane
	latest atomic.Bool
}

// GetWorkspace returns the project entry alongside a build with checked services.
func (fixture *supportPageFixture) GetWorkspace(ctx context.Context) (*genhighbay.WorkspaceOverview, error) {
	workspace, err := fixture.ControlPlane.GetWorkspace(ctx)
	if err != nil {
		return nil, err
	}
	branch := "main"
	if fixture.latest.Load() {
		branch = "release"
	}
	workspace.TargetBranch = &branch
	revision := strings.Repeat("a", 64)
	workspace.OpenBuild = &genhighbay.WorkspaceOpenBuild{
		ChangeID: "shipment", RequestRevision: revision, StartedAt: time.Unix(1, 0).UTC().Format(time.RFC3339),
		CheckedSlices: new(2), TotalSlices: new(3),
	}
	workspace.OpenBuild.TargetProgress, workspace.AgreementSummaries = viewsBuildTargetFixture("shipment", revision, "Track shipments", branch)
	workspace.Team.Roles = []*genhighbay.TeamRoleState{{
		Role: "builder", Handle: "shipment-builder", ServiceKey: new("shipment"),
		Assignment: "unread", Availability: "running", State: "working", Attention: "none", TerminalManaged: true, HasTerminal: true,
		ManagedTerminalIDs: []string{"shipment-worker-terminal"},
		AgentState:         genhighbay.NewAgentStateWorking(&genhighbay.AgentWorking{}),
		LaunchAction:       genhighbay.NewAgentLaunchActionRestart(&genhighbay.AgentRestart{}),
	}}
	return workspace, nil
}

// viewsBuildTargetFixture describes a ready owner-visible target in browser tests.
func viewsBuildTargetFixture(changeID, revision, summary, branch string) (*genhighbay.BuildTargetProgress, []*genhighbay.AgreedChangeSummary) {
	return &genhighbay.BuildTargetProgress{
		Target: &genhighbay.BuildTarget{
			ID: genhighbay.BuildTargetID(strings.Repeat("a", 32)), ProjectBranch: &branch, ProjectCommit: strings.Repeat("b", 40),
			Agreements: []*genhighbay.BuildAgreement{{ChangeID: changeID, RequestRevision: revision}},
		},
		Setup:                  &genhighbay.BuildTargetSetup{Progress: genhighbay.NewBuildSetupStateReady(&genhighbay.BuildSetupReady{})},
		Phase:                  "implementing",
		RunningAttachedWorkers: []*genhighbay.BuildWorker{},
		WorkerBlockers:         []*genhighbay.BuildWorkerBlocker{},
	}, []*genhighbay.AgreedChangeSummary{{ChangeID: changeID, RequestRevision: revision, Summary: summary}}
}

// setFixtureVerification supplies a valid verification attempt and its phase to the browser.
func setFixtureVerification(target *genhighbay.BuildTargetProgress, attempt genhighbay.VerificationAttempt) {
	attempt.Number, attempt.TargetID = 1, target.Target.ID
	attempt.FailureReasons = []*genhighbay.VerificationFailure{}
	target.Verification = &genhighbay.BuildVerificationProgress{LatestAttempt: &attempt}
	switch attempt.State {
	case "running":
		target.Phase = "verifying"
	case "passed":
		target.Phase = "review_ready"
	default:
		target.Phase = "verification_failed"
	}
}

// ListTraces returns one observed operation with a new version after refresh.
func (fixture *supportPageFixture) ListTraces(context.Context, *genhighbay.ListTracesPayload) (*genhighbay.TraceList, error) {
	summary := "Read the current build."
	if fixture.latest.Load() {
		summary = "Read the new target branch."
	}
	now := time.Unix(1, 0).UTC().Format(time.RFC3339)
	return &genhighbay.TraceList{Spans: []*genhighbay.TraceSpan{{
		Name: "Read project status", Summary: summary, Status: "ok", DurationMs: 18,
		TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("a", 16), StartTime: now, EndTime: now,
		Attributes: map[string]string{},
	}}}, nil
}

// TestViewsPageSupportsProjectOperations verifies that copy and refresh use the shown facts.
func TestViewsPageSupportsProjectOperations(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	evaluation := baseStudioSystemEval()
	flow := evaluation.Flows[0]
	flow.Steps[0].Summary = "An alert arrived."
	flow.Steps[1].Summary, flow.Steps[1].IsOutcome = "The team saw the resolved incident.", true
	flow.Examples = []*genhighbay.StudioFlowExample{{
		Key: "response", Title: "Review the mitigation", Input: "An incident was reported.",
		Expect: "The team sees the result.", VerificationKind: "deterministic", StepValues: map[string]string{},
	}}
	evaluation.ServiceContracts[0].Description = new("Records incident reports.")
	op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("e", 32), "help", evaluation)
	card, err := proposeWithBriefFixture(t, cp, asCaller(pageOwner, CallerGuide), "Record incidents.", &genhighbay.ProposeChangePayload{
		ChangeID: "incident-ops", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	fixture := &supportPageFixture{ControlPlane: cp}
	ps := startPageServer(t, fixture)
	ps.act("updated", func() { fixture.latest.Store(true) })
	runPageScript(t, ps, map[string]any{"change": card.ChangeID, "revision": card.RequestRevision}, `
const page = await openPage(origin, { link: input.link, search: "?change=" + input.change + "&revision=" + input.revision + "&view=document" });
function button(text, within = "") {
  return page.$$(within + " button").find((entry) => entry.textContent.trim() === text);
}
await until(() => page.$('main[data-section="document"]') || page.$('main [role="alert"]'), "the evaluated design request did not settle");
expect(page.$('main[data-section="document"]'), "the evaluated design did not open: " + page.text("main"));
page.$('button.workspace-help').click();
const help = await until(() => page.$('.dp[data-place="side"] .workspace-reference'), "project help did not open");
const examples = [...help.querySelectorAll(".reference-example")].map((entry) => entry.textContent);
expect(examples.length === 4 && examples.some((entry) => entry.includes("An alert arrived.")) &&
  examples.some((entry) => entry.includes("The team saw the resolved incident.")) &&
  examples.some((entry) => entry.includes("An incident was reported. → The team sees the result.")) &&
  examples.some((entry) => entry.includes("Records incident reports.")), "help did not use the evaluated design");
button("Support info", '.dp[data-place="side"]').click();
await until(() => page.text("#workspace-support").includes("Read the current build."), "support did not read the operations");
expect(page.$$("#workspace-support dt").map((entry) => entry.textContent).join("|") ===
  "Project|Highbay version|Target branch|Requests|Active build|Roles", "support did not label its facts");
expect(page.text("#workspace-support").includes("2 of 3 services checked") && page.text("#workspace-support").includes("Builder · shipment"), "support lost the active build or role");
let copied = "";
Object.defineProperty(page.win.navigator, "clipboard", { configurable: true, value: { async writeText(text) { copied = text; } } });
button("Copy support info", "#workspace-support").click();
await until(() => page.text("#workspace-support").includes("Support info copied."), "the copy was not acknowledged");
for (const value of page.$$("#workspace-support dd")) expect(copied.includes(value.textContent), "a shown fact was missing from the copy");
expect(copied.includes("Read the current build."), "the copy left out the operation summary");
await control(origin, "act", { key: "updated" });
button("Refresh operations", "#workspace-support").click();
await until(() => page.text("#workspace-support").includes("Operations refreshed.") &&
  page.text("#workspace-support").includes("release") && page.text("#workspace-support").includes("Read the new target branch."),
  "refresh did not return both the workspace and operation data");
page.close();
`)
}

// TestViewsPageProtectsUnsentWorkOnReload keeps draft words and selected files
// available before reloading, including when the browser cannot save a draft.
func TestViewsPageProtectsUnsentWorkOnReload(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	ps := startPageServer(t, cp)
	ps.act("updated-bundle", func() {
		ps.mu.Lock()
		ps.browserBuild = strings.Repeat("f", 64)
		ps.mu.Unlock()
	})
	ps.act("served-bundle", func() {
		ps.mu.Lock()
		ps.browserBuild = ""
		ps.mu.Unlock()
	})
	runPageScript(t, ps, nil, `
const page = await openPage(origin, { link: input.link });
const field = await until(() => page.$('textarea[name="brief"]'), "the brief did not open");
const words = "Keep this unsent change.";
page.type(field, words);
await control(origin, "act", { key: "updated-bundle" });
page.setHidden(false);
const reload = await until(() => page.$(".workspace-top #highbay-update-reload"), "the workspace bar did not offer Reload");
const form = page.$("[data-brief-form]");
const send = form.querySelector('button[type="submit"]');
expect(send.disabled && form.textContent.includes("Reload before sending this request."), "the stale Send still looked available");
send.click();
field.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true, cancelable: true }));
form.dispatchEvent(new page.win.Event("submit", { bubbles: true, cancelable: true }));
expect(page.sent("POST", "/changes/briefs").length === 0 && !form.textContent.includes("Check saved request"),
  "a stale submit sent or marked the request as attempted");
const attachment = "example.txt";
const otherAttachment = "details.txt";
const picker = page.$('[data-brief-form] input[type="file"]');
Object.defineProperty(picker, "files", { value: [new page.win.File(["example"], attachment), new page.win.File(["details"], otherAttachment)] });
picker.dispatchEvent(new page.win.Event("change", { bubbles: true }));
await until(() => page.text(".brief-files").includes(attachment), "the file was not selected");
reload.click();
const dialog = () => page.$("#highbay-update-reload-confirmation[open]");
let confirmation = await until(dialog, "Reload did not warn about the selected file");
expect(confirmation.textContent.includes(attachment), "the reload warning did not name the selected file");
expect(!confirmation.querySelector('textarea[aria-label="Unsent text"]'), "the file warning asked to copy words the draft could reopen");
const choose = (text) => [...confirmation.querySelectorAll("button")].find((entry) => entry.textContent === text).click();
choose("Keep editing");
await until(() => !dialog(), "Keep editing did not close the confirmation");
expect(field.value === words && page.text(".brief-files").includes(attachment), "Keep editing lost draft text or its attached file");
reload.click();
confirmation = await until(dialog, "the second reload did not ask again");
const store = page.win.localStorage;
const draftKey = Array.from({ length: store.length }, (_, index) => store.key(index)).find((key) => key.endsWith(".request"));
const savedDraft = store.getItem(draftKey);
const sibling = await openPage(origin, { storage: store });
const siblingField = await until(() => sibling.$('textarea[name="brief"]'), "the sibling draft did not open");
sibling.type(siblingField, "The sibling tab's own draft.");
const siblingDraft = await until(() => {
  const saved = sibling.win.localStorage.getItem(draftKey);
  return saved !== savedDraft ? saved : undefined;
}, "the sibling did not save its own draft");
// The DOM harness copies browser storage into each window at open. Publish
// the sibling's write to the first window as the browser would.
store.setItem(draftKey, siblingDraft);
sibling.close();
choose("Reload");
const changedCopy = await until(() => confirmation.querySelector('textarea[aria-label="Unsent text"]'),
  "the confirmation did not recheck the lost draft after the sibling saved");
expect(changedCopy.value === words && page.beforeUnload(), "the changed warning discarded this tab's draft or copied the sibling's");
store.setItem(draftKey, savedDraft);
choose("Reload");
await control(origin, "act", { key: "served-bundle" });
const reopened = await openPage(origin, { storage: page.win.localStorage });
const restored = await until(() => reopened.$('textarea[name="brief"]'), "the brief did not reopen");
expect(restored.value === words && reopened.text(".brief-file-message").includes(attachment), "reload lost draft text or the file to reattach");
expect(!reopened.$(".brief-files"), "reload still claimed the file bytes were attached");
const reopenedPicker = reopened.$('[data-brief-form] input[type="file"]');
Object.defineProperty(reopenedPicker, "files", { value: [new reopened.win.File(["example"], attachment)] });
reopenedPicker.dispatchEvent(new reopened.win.Event("change", { bubbles: true }));
await until(() => reopened.text(".brief-files").includes(attachment), "the selected file was not reattached");
expect(reopened.text(".brief-file-message").includes(otherAttachment) &&
  !reopened.text(".brief-file-message").includes(attachment), "partial reattachment lost the remaining file or still marked the recovered file missing");
reopened.$$(".brief-file-message button").find((entry) => entry.textContent === "Remove missing files").click();
await until(() => !reopened.$(".brief-file-message"), "removing the missing file did not clear the notice");
expect(reopened.text(".brief-files").includes(attachment), "removing the missing file also discarded the recovered attachment");
reopened.$('.brief-files button[aria-label="Remove ' + attachment + '"]').click();
await until(() => !reopened.$(".brief-files"), "the file was not removed from the draft");
const storage = reopened.win.Storage.prototype;
const persist = storage.setItem;
storage.setItem = function (key, value) {
  if (key.endsWith(".request")) throw new reopened.win.DOMException("Draft storage is blocked", "SecurityError");
  return persist.call(this, key, value);
};
const unsaved = "These words only exist in this tab.";
reopened.type(restored, unsaved);
await control(origin, "act", { key: "updated-bundle" });
reopened.setHidden(false);
(await until(() => reopened.$("#highbay-update-reload"), "the reopened tab did not observe the update")).click();
const copy = await until(() => reopened.$('#highbay-update-reload-confirmation[open] textarea[aria-label="Unsent text"]'),
  "Reload did not show unsent text after a storage failure");
expect(copy.value === unsaved && copy.readOnly, "the reload dialog did not keep the exact text available to copy");
expect(reopened.doc.activeElement === copy && copy.selectionStart === 0 && copy.selectionEnd === unsaved.length,
  "the reload dialog did not select the exact unsaved text to copy");
Object.defineProperty(reopened.win.navigator, "clipboard", { value: { writeText: async () => { throw new Error("Clipboard unavailable"); } } });
const copyButton = reopened.$$("#highbay-update-reload-confirmation button").find((entry) => entry.textContent === "Copy unsent text");
copyButton.focus();
copyButton.click();
await until(() => reopened.text("#highbay-update-reload-confirmation").includes("Copy the text with your keyboard or browser controls."),
  "clipboard failure did not offer a manual copy");
expect(reopened.doc.activeElement === copy && copy.value === unsaved, "manual copying did not return focus to the exact text");
reopened.$$("#highbay-update-reload-confirmation button").find((entry) => entry.textContent === "Keep editing").click();
await until(() => !reopened.$("#highbay-update-reload-confirmation[open]"), "the draft could not stay in the current tab");
expect(restored.value === unsaved && reopened.beforeUnload(), "closing the dialog lost the unsaved draft");
expect(reopened.sent("POST", "/changes/briefs").length === 0, "reload recovery tried to send the request");
const savedTab = await openPage(origin, { storage: reopened.win.localStorage });
const savedField = await until(() => savedTab.$('textarea[name="brief"]'), "the saved draft did not open in a new tab");
expect(savedField.value === words && savedTab.beforeUnload(), "the new tab did not open the stored draft");
(await until(() => savedTab.$(".workspace-top #highbay-update-reload"), "the saved tab did not offer Reload")).click();
expect(!savedTab.$("#highbay-update-reload-confirmation[open]") && !savedTab.beforeUnload(),
  "a fully restorable draft still required confirmation");
savedTab.close();
reopened.close();
page.close();
`)

	// A saved request in an existing Go repository shows its Start and Plan
	// actions, a commit test and the Project channel on one page. After the build
	// changes, all stay visibly unavailable, send nothing and keep the draft,
	// while the request still opens.
	repo := realTempDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/service\n\ngo 1.27\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\nfunc main() {}\n"), 0o600))
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "go.mod", "main.go")
	adoptionTestGit(t, repo, "commit", "-m", "Existing Go service")
	repository := pageControlPlane(t, Options{
		WorkspaceDir: repo, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: newFakeCheckGo(t).checkHelper(t), CheckTimeout: time.Minute,
		Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}},
	})
	owner := WithPrincipal(t.Context(), Principal{ID: pageOwner, Kind: CallerUser})
	workspace, err := repository.GetWorkspace(owner)
	require.NoError(t, err)
	require.NotNil(t, workspace.Adoption)
	saved, err := repository.StartRepositoryBrief(owner, &genhighbay.StartRepositoryBriefPayload{
		Progress: "save", SubmissionKey: "7d2f4c1a-8b3e-4f6a-9c5d-1e2f3a4b5c6d",
		Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
		Commit:   *workspace.Adoption.Repository.Commit, Brief: "Add a health page.",
		Attachments: []*genhighbay.TeamMessageAttachment{},
		Service:     genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "."}),
	})
	require.NoError(t, err)
	repositoryPage := startPageServer(t, repository)
	repositoryPage.act("updated-bundle", func() {
		repositoryPage.mu.Lock()
		repositoryPage.browserBuild = strings.Repeat("f", 64)
		repositoryPage.mu.Unlock()
	})
	runPageScript(t, repositoryPage, map[string]any{"change": saved.ChangeID}, `
const page = await openPage(origin, { link: input.link, search: "?change=" + input.change });
const testCommit = () => page.$$("button").find((entry) => entry.textContent === "Test this commit");
await until(() => testCommit() !== undefined && !testCommit().disabled, "the saved request did not offer its commit test");
const savedAction = (label) => page.$$("button").find((entry) => entry.textContent === label);
expect(savedAction("Start designing")?.disabled === false && savedAction("Plan change")?.disabled === false,
  "the saved request did not offer Start designing and Plan change before the build changed");
await page.projectOption("Project channel");
const note = await until(() => page.$(".workspace-channel textarea"), "the Project channel composer did not open");
const words = "Keep this channel draft.";
page.type(note, words);
const send = () => page.$(".workspace-channel button[type=submit]");
await until(() => !send().disabled, "the channel draft could not be sent before the build changed");
await control(origin, "act", { key: "updated-bundle" });
page.setHidden(false);
await until(() => page.$(".workspace-top #highbay-update-reload"), "the request page did not offer Reload");
expect(testCommit().disabled, "the stale commit test still looked available");
expect(send().disabled, "the stale channel Send still looked available");
expect(savedAction("Start designing")?.disabled === true, "the stale Start designing still looked available");
expect(savedAction("Plan change")?.disabled === true, "the stale Plan change still looked available");
savedAction("Start designing").click();
savedAction("Plan change").click();
testCommit().click();
send().click();
note.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true, cancelable: true }));
note.closest("form").dispatchEvent(new page.win.Event("submit", { bubbles: true, cancelable: true }));
expect(page.sent("POST", "/workspace/adoption/briefs/" + input.change + "/start").length === 0,
  "a stale page started or planned the saved request");
expect(page.sent("POST", "/workspace/adoption/baseline").length === 0, "a stale page started a commit test");
expect(page.sent("POST", "/team/messages").length === 0, "a stale page sent the channel draft");
expect(note.value === words, "the stale page lost the channel draft");
page.$$("button").find((entry) => entry.textContent.trim() === "Read your submitted request").click();
const request = page.doc.activeElement;
expect(request.id === "highbay-saved-request" && request.closest(".brief-original").textContent.includes("Add a health page."),
  "the saved request did not open on the stale page");
page.close();
`)
}
