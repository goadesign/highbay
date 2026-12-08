// These tests verify first-render stage handoffs and scroll resets across /views transitions.
package controlplane

import (
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestViewsPageAgreeAndBuildNeverBouncesThroughBrief verifies that clicking
// Agree and build transitions directly to BuildView on its canonical ?change=<id>
// address without rendering an intermediate BriefView frame while workspace
// reads catch up.
func TestViewsPageAgreeAndBuildNeverBouncesThroughBrief(t *testing.T) {
	t.Parallel()
	fixture := newBuildProposalPageFixture(t, false)
	ps := startPageServer(t, fixture)
	runPageScript(t, ps, map[string]any{
		"change":   fixture.latest.ChangeID,
		"revision": fixture.latest.RequestRevision,
		"title":    fixture.latest.Summary,
	}, `
const search = "?change=" + input.change + "&revision=" + input.revision + "&walk=scope";
const page = await openPage(origin, { link: input.link, search });
const agree = await until(() => page.$$("main button").find((btn) => btn.textContent.trim() === "Agree and build" && !btn.disabled),
  "Agree and build did not enable on scope view");
const seenViews = [page.$("main")?.dataset.view ?? "loading"];
const host = page.$("#highbay-workspace-view");
const observer = new page.win.MutationObserver(() => {
  const active = page.$("main")?.dataset.view ?? "loading";
  if (seenViews.at(-1) !== active) seenViews.push(active);
});
observer.observe(host, { childList: true, subtree: true, attributes: true, attributeFilter: ["data-view"] });
agree.click();
await until(() => page.$('main[data-view="build"]') && page.win.location.search === "?change=" + input.change,
  "Agree and build did not open BuildView on its canonical ?change=<id> URL");
observer.disconnect();
expect(seenViews.every((view) => view === "walk" || view === "build"),
  "Agree and build rendered an intermediate stage instead of transitioning directly to BuildView: " + seenViews.join(" -> "));
page.close();
`)
}

// TestViewsPageResetsScrollAcrossStageTransitions verifies that background
// Brief -> Proposal transitions at the same ?change=<id> URL and Proposal ->
// Question transitions reset scroll position to the top of the new stage.
func TestViewsPageResetsScrollAcrossStageTransitions(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{
		ChorusStatus: "connected",
		Roles: []*genhighbay.TeamRoleState{{
			Role: "guide", Handle: "guide-1", State: "working", Attention: "none", Assignment: "nothing_owed",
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
		_, propErr := cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
			ChangeID:         changeID,
			Prompt:           "Route delivery receipts.",
			StoryRefreshOpID: new(operationID),
			Analysis:         studioCP1Analysis(),
		})
		assert.NoError(t, propErr)
	})

	runPageScript(t, ps, map[string]any{"change": changeID}, `
const page = await openPage(origin, { link: input.link, search: "?change=" + input.change });
await control(origin, "act", { key: "record-outcomes" });
await until(() => page.text("main h1") === "What the proposal will cover", "recorded outcomes did not render");

const agentsToggle = await until(() => page.$(".workspace-crew"), "Agents dock toggle did not render");
agentsToggle.click();
await until(() => page.$("#highbay-workspace-view > .ui-dock"), "Agents dock did not open");

page.doc.documentElement.scrollTop = 260;
page.$("#highbay-workspace-view").scrollTop = 180;
page.$("main").scrollTop = 140;

await control(origin, "act", { key: "propose" });
const cta = await until(() => page.$$("main button").find((btn) => btn.textContent.trim() === "Answer 1 question"),
  "the first proposal did not expose the primary Answer 1 question button");
expect(page.doc.documentElement.scrollTop === 0 &&
  page.$("#highbay-workspace-view").scrollTop === 0 &&
  page.$("main").scrollTop === 0,
  "Brief -> Proposal background transition retained stale scrollTop");

page.doc.documentElement.scrollTop = 320;
page.$("main").scrollTop = 280;
cta.click();
await until(() => page.text(".ui-question-card h2") === "Where should receipts be delivered?", "primary CTA did not open the first question");
expect(page.doc.documentElement.scrollTop === 0 && page.$("main").scrollTop === 0,
  "Proposal -> Question transition with open dock retained stale main.scrollTop");
page.close();
`)
}
