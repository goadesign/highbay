// These tests verify first-render stage handoffs and scroll resets across /views transitions.
package controlplane

import (
	"context"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// preparingBuildPageFixture simulates the window between admitting an open build
// and publishing its target progress, where workspace reads expose OpenBuild
// with TargetProgress == nil.
type preparingBuildPageFixture struct {
	*buildProposalPageFixture
	preparing bool
}

// GetWorkspace clears TargetProgress and AgreementSummaries while the build is
// still preparing so /views must resolve the canonical ?change=<id> URL from
// OpenBuild alone without falling back to BriefView.
func (f *preparingBuildPageFixture) GetWorkspace(ctx context.Context) (*genhighbay.WorkspaceOverview, error) {
	workspace, err := f.buildProposalPageFixture.GetWorkspace(ctx)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	preparing := f.preparing
	f.mu.Unlock()
	if preparing && workspace.OpenBuild != nil {
		copyBuild := *workspace.OpenBuild
		copyBuild.TargetProgress = nil
		workspace.OpenBuild = &copyBuild
		workspace.AgreementSummaries = nil
	}
	return workspace, nil
}

// TestViewsPageAgreeAndBuildNeverBouncesThroughBrief verifies that clicking
// Agree and build transitions directly to BuildView ("Preparing the build") on
// its canonical ?change=<id> address, even when a background read and then
// opening the Agents dock replace its workspace refresh. Opening ?change=<id>
// directly while TargetProgress is still nil also renders BuildView.
func TestViewsPageAgreeAndBuildNeverBouncesThroughBrief(t *testing.T) {
	t.Parallel()
	fixture := &preparingBuildPageFixture{
		buildProposalPageFixture: newBuildProposalPageFixture(t, false),
		preparing:                true,
	}
	ps := startPageServer(t, fixture)
	runPageScript(t, ps, map[string]any{
		"change":   fixture.latest.ChangeID,
		"revision": fixture.latest.RequestRevision,
	}, `
const search = "?change=" + input.change + "&revision=" + input.revision + "&walk=flow&flow=auto_triage_and_rollback";
const wait = { key: "GET /change-updates" };
const overview = { key: "GET /workspace/overview" };
await control(origin, "hold", wait);
const page = await openPage(origin, { link: input.link, search });
const agree = await until(() => page.$$(".walk-story button").find((btn) => btn.textContent.trim() === "Agree and build" && !btn.disabled),
  "Agree and build did not enable after the final flow");
await control(origin, "wait-held", wait);
const workspaceReads = () => page.sent("GET", "/workspace/overview");
const firstRead = workspaceReads().length;
await control(origin, "hold", overview);
const seenViews = [page.$("main")?.dataset.view ?? "loading"];
const host = page.$("#highbay-workspace-view");
agree.focus();
const observer = new page.win.MutationObserver(() => {
  const active = page.$("main")?.dataset.view ?? "loading";
  if (seenViews.at(-1) !== active) seenViews.push(active);
});
observer.observe(host, { childList: true, subtree: true, attributes: true, attributeFilter: ["data-view"] });
agree.click();
await control(origin, "wait-held", overview);
expect(page.win.location.search === search && page.$('main[data-view="walk"]') && page.win.document.activeElement === agree,
  "the saved agreement replaced the Walk or moved focus before the build could be shown");
const afterWrite = workspaceReads()[firstRead];
await control(origin, "release", wait);
const afterChange = await until(() => afterWrite.aborted && workspaceReads()[firstRead + 1],
  "background refresh did not supersede the read after agreeing");
page.$("#highbay-agents-toggle").click();
await until(() => afterChange.aborted && workspaceReads()[firstRead + 2],
  "opening Agents did not supersede the held background read");
await control(origin, "release", overview);
await until(() => page.$('main[data-view="build"]') &&
  page.text("main h1") === "Preparing the build" &&
  page.win.location.search === "?change=" + input.change && page.win.document.activeElement === page.$("main h1"),
  "Agree and build did not open Preparing the build on its canonical ?change=<id> URL");
observer.disconnect();
expect(seenViews.every((view) => view === "walk" || view === "build"),
  "Agree and build rendered an intermediate stage instead of transitioning directly to BuildView: " + seenViews.join(" -> "));
page.close();

const direct = await openPage(origin, { link: input.link + "-direct", search: "?change=" + input.change });
await until(() => direct.$('main[data-view="build"]') && direct.text("main h1") === "Preparing the build",
  "direct ?change=<id> open while TargetProgress is nil fell through instead of rendering BuildView");
direct.close();
`)
}

// TestViewsPageKeepsPendingAgreementAfterSavedWorkspaceRead verifies that a
// refresh can show the saved agreement before the held Add starts. The
// pending button and its focus must survive that overview.
func TestViewsPageKeepsPendingAgreementAfterSavedWorkspaceRead(t *testing.T) {
	t.Parallel()
	fixture := newBuildProposalPageFixture(t, false)
	ps := startPageServer(t, fixture)
	runPageScript(t, ps, map[string]any{
		"change": fixture.latest.ChangeID, "revision": fixture.latest.RequestRevision,
	}, `
const search = "?change=" + input.change + "&revision=" + input.revision + "&walk=scope";
const wait = { key: "GET /change-updates" };
const add = { key: "POST /build/target" };
await control(origin, "hold", wait);
await control(origin, "hold", add);
const page = await openPage(origin, { link: input.link, search });
const agree = await until(() => page.$$(".walk-agreement-review button").find(button => button.textContent === "Agree and build" && !button.disabled),
  "the current Scope bookmark did not offer agreement");
await control(origin, "wait-held", wait);
const before = page.sent("GET", "/workspace/overview").length;
agree.focus();
agree.click();
await control(origin, "wait-held", add);
await control(origin, "release", wait);
await until(() => page.sent("GET", "/workspace/overview").slice(before).some(item => item.status === 200 &&
  JSON.parse(item.answer).ready_agreements?.some(agreement => agreement.change_id === input.change)),
  "no overview showed the saved agreement while Add was held");
await new Promise(resolve => page.win.requestAnimationFrame(() => page.win.requestAnimationFrame(resolve)));
expect(page.win.location.search === search && agree.isConnected && agree.textContent === "Adding to build…" &&
  page.win.document.activeElement === agree && !page.text("main").includes("Open Work"),
  "a saved-agreement refresh replaced the pending Add or dropped its focus");
await control(origin, "release", add);
await until(() => page.$('main[data-view="build"]'), "Build did not open after releasing Add");
page.close();
`)
}

// TestViewsPageKeepsManualNavigationWhenAddCompletes keeps the reader's visit
// while a saved admission or a refusal is waiting to reach the page.
func TestViewsPageKeepsManualNavigationWhenAddCompletes(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name    string
		refused bool
	}{{name: "accepted"}, {name: "refused", refused: true}} {
		t.Run(scenario.name, func(t *testing.T) {
			fixture := newBuildProposalPageFixture(t, false)
			fixture.refuseStart = scenario.refused
			ps := startPageServer(t, fixture)
			runPageScript(t, ps, map[string]any{
				"change": fixture.latest.ChangeID, "revision": fixture.latest.RequestRevision, "refused": scenario.refused,
			}, `
const search = "?change=" + input.change + "&revision=" + input.revision + "&walk=scope";
const add = { key: "POST /build/target" };
const page = await openPage(origin, { link: input.link, search });
const agree = await until(() => page.$$(".walk-agreement-review button").find(button => button.textContent === "Agree and build" && !button.disabled),
  "the current Scope bookmark did not offer agreement");
await control(origin, "answer-later", add);
agree.click();
await control(origin, "wait-held", add);
page.$('.workspace-where a[href="/views"]').click();
const selected = await until(() => page.$('main[data-view="project"]') && page.$(input.refused
  ? '.workspace-where a[href="/views"]' : 'a[title="Open active build"]'), "Project did not open while the Add reply was held");
selected.focus();
const before = page.sent("GET", "/workspace/overview").length;
await control(origin, "release", add);
await until(() => page.sent("GET", "/workspace/overview").slice(before).some(item => item.status === 200),
  "the successful Add did not refresh the chosen view");
expect(page.win.location.search === "" && !page.$('main[data-view="build"]') && page.win.document.activeElement === selected,
  "the Add outcome replaced the reader's chosen Project view or focus");
if (input.refused) {
  page.win.history.back();
  await until(() => page.$('main[data-view="walk"]') && page.text("main").includes("Retry build now"),
    "going Back lost the refusal received on another view");
  const reason = page.text(".proposal-agreement [role=status] p:last-child");
  expect(reason !== "" && reason !== "Your agreement is saved.", "going Back hid the reason for the refusal");
  const duplicate = page.$$(".recovery-banner").some(element => element.textContent === reason);
  expect(!duplicate, "going Back announced the same build refusal beside the Walk and above it");
}
page.close();
`)
		})
	}
}

// TestViewsPageResetsScrollAcrossStageTransitions verifies that background
// Brief -> Proposal transitions at the same ?change=<id> URL and Proposal ->
// Question transitions reset scroll position to the top of the new stage.
func TestViewsPageResetsScrollAcrossStageTransitions(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{
		ChorusStatus: "connected",
		Roles: []*genhighbay.TeamRoleState{{
			Role: "guide", Handle: "guide-1", Availability: "connected", State: "working", Attention: "none", Assignment: "nothing_owed",
		}},
	}}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: team}})
	guide := WithPrincipal(t.Context(), Principal{ID: pageOwner, CallerID: "guide", Kind: CallerGuide})
	const changeID = "scroll-reset"
	saveBriefFixture(t, cp, pageOwner, changeID, "Route delivery receipts.")

	evaluation := baseStudioSystemEval()
	evaluation.Decisions = []*genhighbay.StudioDecision{{
		Key:     "receipt_channel",
		FlowKey: evaluation.Flows[0].Key,
		Prompt:  "Where should receipts be delivered?",
		Options: []*genhighbay.StudioDecisionOption{
			{Label: "Dashboard inbox", NoStructuralChange: true, Commitment: new("Deliver receipts in the dashboard inbox.")},
			{Label: "Webhook export", NoStructuralChange: false, Draft: true},
		},
	}}
	source, err := designSourceFromModuleSnapshot(map[string]string{
		"docs/design/boundary/report.md": "Delivery events arrive internally.",
	})
	require.NoError(t, err)
	directory, dev, ino := cp.currentWorkspaceTarget()
	const operationID = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	provenance := fixtureStoryProvenance(t, cp)
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes = map[storyRefreshKey]*storyRefreshOp{
		{owner: pageOwner, workspaceDir: directory, workspaceDev: dev, workspaceIno: ino}: {
			id: operationID, state: storyRefreshStateSucceeded, evalOutcome: evaluation.Outcome,
			snapshotDigest: "studio-scroll-reset-fixture", systemEval: evaluation,
			files:        decodeFixtureDesign(t, source, "module example.com/receipts\n"),
			architecture: &savedArchitecture{DesignDigest: strings.Repeat("c", 64)}, madeFrom: provenance,
		},
	}
	cp.storyRefreshMu.Unlock()

	ps := startPageServer(t, cp)
	ps.act("record-outcomes", func() {
		_, readErr := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: changeID})
		assert.NoError(t, readErr)
		_, outErr := cp.RecordBriefOutcomes(guide, &genhighbay.RecordBriefOutcomesPayload{
			ChangeID:  changeID,
			Direction: &genhighbay.BriefDesignDirection{SystemScope: "Receipt delivery service", Outcomes: []string{"Buyers see each delivery receipt."}},
		})
		assert.NoError(t, outErr)
	})
	ps.act("propose", func() {
		brief, err := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: changeID})
		if !assert.NoError(t, err) || !assert.NotNil(t, brief.Outcomes) {
			return
		}
		_, propErr := cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
			ChangeID:         changeID,
			StoryRefreshOpID: new(operationID),
			OutcomesRevision: brief.Outcomes.Revision,
			Analysis:         studioCP1Analysis(),
		})
		assert.NoError(t, propErr)
	})

	runPageScript(t, ps, map[string]any{"change": changeID}, `
const page = await openPage(origin, { link: input.link, search: "?change=" + input.change });
await control(origin, "act", { key: "record-outcomes" });
await until(() => page.text("main h1") === "What the proposal will cover", "recorded outcomes did not render");

const agentsToggle = await until(() => page.$("#highbay-agents-toggle"), "the Agents box did not render");
agentsToggle.click();
await until(() => page.$("#highbay-workspace-view > .ui-dock"), "Agents dock did not open");

page.doc.documentElement.scrollTop = 260;
page.$("#highbay-workspace-view").scrollTop = 180;
page.$("main").scrollTop = 140;

await control(origin, "act", { key: "propose" });
await until(() => page.text(".ui-question-card h2") === "Where should receipts be delivered?",
  "the first proposal did not render its inline decision stepper");
expect(page.doc.documentElement.scrollTop === 0 &&
  page.$("#highbay-workspace-view").scrollTop === 0 &&
  page.$("main").scrollTop === 0,
  "Brief -> Proposal background transition retained stale scrollTop");

page.doc.documentElement.scrollTop = 320;
page.$("main").scrollTop = 280;
const archTab = await until(() => page.$$("main nav.overview-tabs a").find((link) => link.textContent.trim() === "Architecture"),
  "the Design studio header did not expose the Architecture tab");
archTab.click();
await until(() => page.$("main nav.overview-tabs a[aria-current='page']")?.textContent.trim() === "Architecture",
  "clicking Architecture did not open the Architecture tab");
expect(page.doc.documentElement.scrollTop === 0 && page.$("main").scrollTop === 0,
  "Proposal -> Architecture transition with open dock retained stale main.scrollTop");
page.close();
`)
}
