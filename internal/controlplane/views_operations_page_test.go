// These tests exercise help, support info, and the unsent-work reload guard.
package controlplane

import (
	"context"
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
func (fixture *supportPageFixture) GetWorkspace(ctx context.Context, _ *genhighbay.GetWorkspacePayload) (*genhighbay.WorkspaceOverview, error) {
	workspace, err := fixture.ControlPlane.GetWorkspace(ctx, nil)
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

// TestViewsPageProtectsUnsentWorkOnReload verifies that only selected files require confirmation.
func TestViewsPageProtectsUnsentWorkOnReload(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	ps := startPageServer(t, cp)
	ps.act("updated-bundle", func() {
		ps.mu.Lock()
		ps.browserBuild = strings.Repeat("f", 64)
		ps.mu.Unlock()
	})
	runPageScript(t, ps, nil, `
const page = await openPage(origin, { link: input.link });
const field = await until(() => page.$('textarea[name="brief"]'), "the brief did not open");
const words = "Keep this unsent change.";
page.type(field, words);
await control(origin, "act", { key: "updated-bundle" });
page.setHidden(false);
const reload = await until(() => page.$("#highbay-update-reload"), "the new page build did not offer Reload");
const attachment = "example.txt";
const otherAttachment = "details.txt";
const picker = page.$('[data-brief-form] input[type="file"]');
Object.defineProperty(picker, "files", { value: [new page.win.File(["example"], attachment), new page.win.File(["details"], otherAttachment)] });
picker.dispatchEvent(new page.win.Event("change", { bubbles: true }));
await until(() => page.text(".brief-files").includes(attachment), "the file was not selected");
reload.click();
const confirmation = await until(() => page.$("#highbay-update-reload-confirmation[open]"), "Reload did not warn about the selected file");
expect(confirmation.textContent.includes(attachment), "the reload warning did not name the selected file");
const choose = (text) => [...confirmation.querySelectorAll("button")].find((entry) => entry.textContent === text).click();
choose("Keep editing");
await until(() => !confirmation.open, "Keep editing did not close the confirmation");
expect(field.value === words && page.text(".brief-files").includes(attachment), "Keep editing lost draft text or its attached file");
reload.click();
await until(() => confirmation.open, "the second reload did not ask again");
choose("Reload");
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
reopened.close();
page.close();
`)
}
