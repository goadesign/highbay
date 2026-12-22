// This test follows proposal reading links through a live publication and Back.
package controlplane

import (
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/require"
)

// TestViewsPageRestoresOverviewAfterPublication returns the reader to the exact
// Walk or document link even when the selected flow disappears from the latest design.
func TestViewsPageRestoresOverviewAfterPublication(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(pageOwner, CallerGuide)
	evaluation := baseStudioSystemEval()
	evaluation.Decisions = nil
	evaluation.ModelJSON = `{"name":"Incidents","model":{"softwareSystems":[{"id":"incidents","name":"Incidents"}]},
			"views":{"systemContextViews":[{"key":"incident-context","softwareSystemId":"incidents","elements":[{"id":"incidents"}]}]}}`
	flow := evaluation.Flows[0]
	flow.Title = "Respond to an incident"
	flow.Examples = []*genhighbay.StudioFlowExample{
		{Key: "after_hours", Title: "After-hours response", Input: "The responder confirms a rollback.",
			Expect: "The canary rolls back.", VerificationKind: "deterministic", StepValues: map[string]string{}},
		{Key: "day_shift", Title: "Day shift response", Input: "The incident lead confirms a rollback.",
			Expect: "The day shift sees the rollback.", VerificationKind: "deterministic", StepValues: map[string]string{}},
	}
	const oldFile = "docs/design/rollback.md"
	op := seedStudioAuthoredRefreshOp(t, cp, pageOwner, strings.Repeat("4", 32), "read-flow", evaluation,
		map[string]string{oldFile: "# Rollback\n\nReview the rollback request."})
	card, err := proposeWithBriefFixture(t, cp, guide, "Clarify incident rollback.", &genhighbay.ProposeChangePayload{
		ChangeID: "overview-reading", StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)

	server := startPageServer(t, cp)
	server.act("publish-without-read-flow", func() {
		next := *evaluation
		next.Flows = []*genhighbay.StudioFlow{{
			Key: "record_incident", Title: "Record the incident", Story: flow.Story,
		}}
		next.TraceTicks = nil
		nextOp := seedStudioAuthoredRefreshOp(t, cp, pageOwner, strings.Repeat("5", 32), "removed-read-flow", &next,
			map[string]string{"docs/design/incidents.md": "# Incidents\n\nRecord each responder's report."})
		saved, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
			RevisionNote: "Record incidents instead of describing rollback.", StoryRefreshOpID: &nextOp,
			Analysis: studioCP1RevisionAnalysis(card.Examples),
		})
		require.NoError(t, err)
		require.NotEqual(t, card.RequestRevision, saved.RequestRevision)
	})
	runPageScript(t, server, map[string]any{"change": card.ChangeID, "revision": card.RequestRevision, "oldFile": oldFile}, `
const search = "?change=" + input.change + "&revision=" + input.revision;
const casePage = await openPage(origin, { link: input.link, search });
const rootOf = (page) => page.win.document.scrollingElement ?? page.win.document.documentElement;
const dayShift = () => casePage.$('section[aria-label="Cases to check"] a[href*="example=day_shift"]');
const dayShiftPicker = () => casePage.$$('section[aria-label="Cases to check"] button')
  .find(button => button.textContent === "Day shift response");
(await until(dayShiftPicker, "the second case was not selectable")).click();
const caseLink = await until(dayShift, "the second case did not have a Walk link");
rootOf(casePage).scrollTop = 173;
caseLink.click();
await until(() => casePage.text(".walk-case").includes("The day shift sees the rollback."), "the second case did not open");

const docPage = await openPage(origin, { search: "?change=" + input.change, storage: casePage.win.localStorage });
const doc = () => docPage.$$('main a[data-proposal-link]').find(link => link.textContent.trim() === "Design doc");
const docLink = await until(doc, "the proposal did not show its Design doc");
rootOf(docPage).scrollTop = 135;
docLink.click();
await until(() => docPage.$('main[data-view="inspect"][data-section="document"]'), "Design doc did not open");

const architectureTab = page => page.$$('main nav a[data-proposal-link]').find(link => link.textContent.trim() === "Architecture");
const architecturePane = page => page.$('main .overview-pane-head a[data-proposal-link]');
const tabPage = await openPage(origin, { search, storage: casePage.win.localStorage });
const panePage = await openPage(origin, { search, storage: casePage.win.localStorage });
const tabLink = await until(() => architectureTab(tabPage), "the Architecture tab did not offer a reading link");
const paneLink = await until(() => architecturePane(panePage), "the architecture pane did not offer a reading link");
expect(tabLink.href === paneLink.href, "the two Architecture links do not open the same address");
tabLink.click();
paneLink.click();
for (const page of [tabPage, panePage]) {
  await until(() => page.$('main[data-view="inspect"][data-section="architecture"]'), "Architecture did not open");
}

// The overview launcher and the first flow title open the same address. Each
// source link must get its own focus back when the reader returns.
const mainWalk = page => page.$('main .proposal-decision a[data-proposal-link][href*="walk="]');
const flowTitle = page => page.$('main .overview-lanes a[data-proposal-link][href*="walk="]');
const walkPage = await openPage(origin, { search, storage: casePage.win.localStorage });
const flowPage = await openPage(origin, { search, storage: casePage.win.localStorage });
const mainWalkLink = await until(() => mainWalk(walkPage), "the proposal did not show the main Walk link");
const flowTitleLink = await until(() => flowTitle(flowPage), "the proposal did not show its first flow title link");
expect(mainWalkLink.href === flowTitleLink.href, "the two Walk links do not share an address");
mainWalkLink.click();
flowTitleLink.click();
for (const page of [walkPage, flowPage]) {
  await until(() => page.$('main[data-view="walk"]'), "the design did not open in Walk");
}

await control(origin, "act", { key: "publish-without-read-flow" });
casePage.win.history.back();
docPage.win.history.back();
walkPage.win.history.back();
flowPage.win.history.back();
tabPage.win.history.back();
panePage.win.history.back();
for (const [page, link, scroll] of [
  [walkPage, () => mainWalk(walkPage), 0], [flowPage, () => flowTitle(flowPage), 0],
  [casePage, dayShift, 173], [docPage, doc, 135],
  [tabPage, () => architectureTab(tabPage), 0], [panePage, () => architecturePane(panePage), 0],
]) {
  await until(() => link() && page.win.document.activeElement === link(),
    "Back did not restore the exact Overview link after publication");
  const address = new URL(page.win.location.href).searchParams;
  expect(address.get("revision") === input.revision && address.get("version") === "saved",
    "Back did not reopen the original proposal");
  expect(rootOf(page).scrollTop === scroll, "Back did not restore the reading scroll position");
  const historyLink = page.$('.workspace-bar a[data-variant="accent"]');
  expect(historyLink?.textContent.includes("Earlier version") && historyLink.textContent.includes("Go to latest"),
    "the earlier Overview must identify its version and offer the latest in the pinned workspace bar");
  expect(!page.$$("main a").some(link => link.textContent.includes("Go to latest")),
    "the earlier Overview offered a duplicate link in the page body");
  expect(!page.$("main .proposal-agreement") && !page.$$('main button').some(
    button => /^(Change what happens|Request a change|Ask the Architect)/.test(button.getAttribute("aria-label") ?? button.textContent.trim())),
    "the earlier Overview offered an edit or approval");
  expect(!page.$("main .row-request-legend"), "the earlier Overview named a request icon it does not offer");
}

const savedOverview = new URL(walkPage.win.location.href);
const trackVersion = async (view, walk) => {
  const requested = new URL(savedOverview);
  if (view !== undefined) requested.searchParams.set("view", view);
  if (walk !== undefined) {
    const endpoint = new URL(walk);
    for (const [key, value] of endpoint.searchParams) requested.searchParams.set(key, value);
    requested.searchParams.set("version", "saved");
  }
  const earlier = await openPage(origin, { search: requested.search, storage: casePage.win.localStorage });
  await until(() => earlier.$('main[data-view]'), "the explicit earlier design did not open");
  const latest = earlier.$$('a').filter(link => link.textContent.includes("Go to latest"));
  expect(latest.length === 1 && latest[0].closest(".workspace-bar"),
    "the earlier design did not keep one latest link in the workspace bar");
  expect(earlier.text(".workspace-earlier-name") !== "" && earlier.text(".workspace-earlier-action") === "Earlier version Go to latest",
    "the workspace bar did not identify the change and its earlier version");
  const latestAddress = new URL(latest[0].href).searchParams;
  expect(latestAddress.get("version") === null && latestAddress.get("view") === (view ?? null),
    "Go to latest did not open the same design tab on the latest version");
  if (walk !== undefined) {
    const design = earlier.$(".walk-bar a");
    expect(design?.textContent.trim() === "‹ Design" && new URL(design.href).searchParams.get("version") === "saved",
      "the Walk design link did not return to the saved proposal");
    design.click();
    await until(() => earlier.$('main[data-view="proposal"]') && earlier.$('.overview-lanes'),
      "the Walk design link did not open the saved Overview");
    const returned = new URL(earlier.win.location.href).searchParams;
    expect(returned.get("revision") === input.revision && returned.get("version") === "saved",
      "Walk did not return to the original proposal revision");
    expect(earlier.win.document.activeElement?.id === "highbay-workspace-view",
      "Walk did not focus the reopened Overview");
    const pickCase = earlier.$$('section[aria-label="Cases to check"] button')
      .find(button => button.textContent === "Day shift response");
    expect(pickCase, "the saved Overview did not offer its original case");
    pickCase.click();
    await until(() => earlier.$('section[aria-label="Cases to check"] a[href*="example=day_shift"]'),
      "selecting the original case did not restore its Walk link");
  }
  earlier.close();
};
await trackVersion();
await trackVersion("architecture");
await trackVersion("contracts");
await trackVersion("document");
await trackVersion(undefined, caseLink.href);

const deletedAddress = new URL(savedOverview);
deletedAddress.searchParams.set("view", "document");
deletedAddress.searchParams.set("file", input.oldFile);
deletedAddress.searchParams.set("section", "rollback");
const deletedDoc = await openPage(origin, { search: deletedAddress.search, storage: casePage.win.localStorage });
await until(() => deletedDoc.text("main").includes("Review the rollback request."), "the saved document did not open its old file");
deletedDoc.$(".workspace-subject a").click();
await until(() => deletedDoc.text("main").includes("Record each responder's report."),
  "Go to latest did not open the current proposal's readable Design doc");
const newDocument = new URL(deletedDoc.win.location.href).searchParams;
expect(newDocument.get("revision") !== input.revision && newDocument.get("view") === "document" &&
  !newDocument.has("file") && !newDocument.has("section"), "Go to latest reused the earlier file or section");
deletedDoc.close();

const current = await openPage(origin, { search, storage: casePage.win.localStorage });
await until(() => current.text("main").includes("Record the incident"), "ordinary navigation did not follow publication");
expect(new URL(current.win.location.href).searchParams.get("version") !== "saved",
  "ordinary navigation was pinned to the old proposal");
expect(!current.$$(".workspace-bar a").some(link => link.textContent.includes("Go to latest")),
  "the latest proposal was labeled as an earlier version");
const latest = casePage.$$(".workspace-bar a").filter(link => link.textContent.includes("Go to latest"));
expect(latest.length === 1, "the earlier Overview must offer one route to the latest proposal");
latest[0].click();
await until(() => casePage.text("main").includes("Record the incident"), "Go to latest did not open the new design");
expect(!casePage.$$(".workspace-bar a").some(link => link.textContent.includes("Go to latest")),
  "the earlier version link remained after opening the latest proposal");
current.close();
casePage.close();
docPage.close();
walkPage.close();
flowPage.close();
tabPage.close();
panePage.close();
`)
}

// TestViewsPageKeepsOverviewWhenBuildOpens returns a reader from a bookmarked
// design tab to the revision they were reading after someone starts its build.
func TestViewsPageKeepsOverviewWhenBuildOpens(t *testing.T) {
	t.Parallel()
	fixture := newBuildProposalPageFixture(t, false)
	card := fixture.latest
	server := startPageServer(t, fixture)
	server.act("agree-and-start-build", func() {
		agreed, err := fixture.ConfirmIntent(asCaller(pageOwner, CallerUser), &genhighbay.ConfirmIntentPayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Answers: map[string]string{},
			Examples: card.Examples,
		})
		require.NoError(t, err)
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		fixture.progress, fixture.summaries = viewsBuildTargetFixture(agreed.ChangeID, agreed.RequestRevision, agreed.Summary, "main")
	})
	runPageScript(t, server, map[string]any{"change": card.ChangeID, "revision": card.RequestRevision}, `
const search = "?change=" + input.change;
const reader = await openPage(origin, { link: input.link, search });
const tab = () => reader.$$('main a[data-proposal-link]').find(link => link.textContent.trim() === "Design doc");
(await until(tab, "the bare Overview did not load")).click();
await until(() => reader.$('main[data-view="inspect"][data-section="document"]'), "Design doc did not open");
await control(origin, "act", { key: "agree-and-start-build" });
reader.win.history.back();
await until(() => tab() && reader.win.document.activeElement === tab(), "Back did not restore the Overview's Design doc link");
const returned = new URL(reader.win.location.href).searchParams;
expect(returned.get("change") === input.change && !returned.has("view") && reader.$('main[data-view="proposal"]') &&
  new URL(tab().href).searchParams.get("revision") === input.revision,
  "the recovered entry did not keep the original Overview and revision: " + reader.win.location.search + " " +
    reader.$("main")?.getAttribute("data-view") + " " + tab().search);
const ordinary = await openPage(origin, { search, storage: reader.win.localStorage });
await until(() => ordinary.$('#highbay-workspace-view[data-stage="build"]'), "ordinary navigation did not follow the active build");
ordinary.close();
reader.close();
`)
}
