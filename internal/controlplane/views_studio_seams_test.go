// This file drives the seams between the views page and the Studio on the
// served page: which actions the Studio offers while what it shows may be
// stale, whose selection a request that settles late returns to, how a
// refused session or a failed read of the list or the team reaches the
// user, and how the page follows the Studio's unsent words.
package controlplane

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// studioSeamsSetup returns a page server whose project holds two Studio
// cards the user can agree to, chg-a and chg-b, with "touch" changing the
// list's version so that the page reads again.
func studioSeamsSetup(t *testing.T) (*ControlPlane, *pageServer) {
	t.Helper()
	cp := pageControlPlane(t, Options{})
	op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("c3", 16), "seams", agreeableStudioDesign())
	guide := asCaller(pageOwner, CallerGuide)
	for _, id := range []string{"chg-a", "chg-b"} {
		_, err := cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
			ChangeID:         id,
			Prompt:           "Correlate paging alerts for " + id,
			StoryRefreshOpID: &op,
			Analysis:         studioCP1Analysis(),
		})
		require.NoError(t, err)
	}
	ps := startPageServer(t, cp)
	touches := 0
	ps.act("touch", func() { touchChangeList(t, cp, &touches) })
	return cp, ps
}

// TestViewsPageStudioActsOnlyOnWhatItShows verifies that the Studio offers
// no action while what it shows may be stale: after a read of the shown
// change failed, while it opens another change (also when the shown
// change's read had failed), and that the page holds one main landmark.
func TestViewsPageStudioActsOnlyOnWhatItShows(t *testing.T) {
	_, ps := studioSeamsSetup(t)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+studioLandingScriptHelpers+`
const page = await openPage(origin, { link: input.link });
const agree = (id) => bar(page, id)?.textContent === "Agree without review";
const reading = (path) => page.requests.some((r) => r.path === path && r.status === undefined && !r.aborted);
await until(() => page.$(".studio-workstreams"), "the Studio did not show the project");
await openChange(page, "chg-a");
await until(() => agree("chg-a"), "chg-a offered no Agree");
expect(page.$$("main").length === 1, "the page holds " + page.$$("main").length + " main landmarks");

// While the Studio opens another change, it offers no action on the one
// it still shows.
await settled(page);
await control(origin, "hold", { key: "GET /changes/chg-b" });
page.$(".studio-workstreams").click();
await until(() => page.$('.studio-workstreams-drawer .studio-change[data-change-id="chg-b"] .studio-change-open'), "Workstreams did not list chg-b");
page.$('.studio-workstreams-drawer .studio-change[data-change-id="chg-b"] .studio-change-open').click();
await until(() => reading("/changes/chg-b"), "the page did not start reading chg-b");
expect(shows(page, "chg-a") && !bar(page, "chg-a"), "while it opened chg-b, the Studio offered chg-a's actions");
await control(origin, "release", { key: "GET /changes/chg-b" });
await until(() => shows(page, "chg-b") && agree("chg-b"), "chg-b did not open with its actions");

// A read of the shown change that fails withholds its actions; opening
// another change meanwhile does not bring them back.
await settled(page);
await control(origin, "reply", {
  key: "GET /changes/chg-b",
  status: 503,
  body: { name: "unavailable", id: "card-503", message: "Saved change card temporarily unreadable.", temporary: true, timeout: false, fault: false },
});
await control(origin, "act", { key: "touch" });
await until(() => readRefusal(page) && !bar(page, "chg-b"), "a failed read of chg-b left its actions offered");
await control(origin, "hold", { key: "GET /changes/chg-a" });
page.$(".studio-workstreams").click();
await until(() => page.$('.studio-workstreams-drawer .studio-change[data-change-id="chg-a"] .studio-change-open'), "Workstreams did not list chg-a");
page.$('.studio-workstreams-drawer .studio-change[data-change-id="chg-a"] .studio-change-open').click();
await until(() => reading("/changes/chg-a"), "the page did not start reading chg-a");
expect(shows(page, "chg-b") && !bar(page, "chg-b"), "opening chg-a brought back the actions of chg-b, whose read had failed");
await control(origin, "release", { key: "GET /changes/chg-a" });
await until(() => shows(page, "chg-a") && agree("chg-a"), "chg-a did not open with its actions");

// A change whose read failed stays without actions after the user went
// to another change whose read failed too and came back, until it is read.
await settled(page);
await control(origin, "reply", {
  key: "GET /changes/chg-a",
  status: 503,
  body: { name: "unavailable", id: "card-a-503", message: "Saved change card temporarily unreadable.", temporary: true, timeout: false, fault: false },
});
await control(origin, "act", { key: "touch" });
await until(() => readRefusal(page) && !bar(page, "chg-a"), "a failed read of chg-a left its actions offered");
await control(origin, "reply", {
  key: "GET /changes/chg-b",
  status: 503,
  body: { name: "unavailable", id: "card-b-503", message: "The card of chg-b is temporarily unreadable.", temporary: true, timeout: false, fault: false },
});
page.$(".studio-workstreams").click();
await until(() => page.$('.studio-workstreams-drawer .studio-change[data-change-id="chg-b"] .studio-change-open'), "Workstreams did not list chg-b");
page.$('.studio-workstreams-drawer .studio-change[data-change-id="chg-b"] .studio-change-open').click();
// The page has said that chg-b could not be read: it holds that failure,
// not chg-a's, when the user goes back.
await until(
  () => readRefusal(page)?.textContent.includes("The card of chg-b is temporarily unreadable."),
  "the failed read of chg-b was not said"
);
await control(origin, "hold", { key: "GET /changes/chg-a" });
page.win.history.back();
await until(
  () => page.$("#highbay-checkpoint-view").dataset.subject === "chg-a" && reading("/changes/chg-a"),
  "going back did not start reading chg-a"
);
expect(shows(page, "chg-a") && !bar(page, "chg-a"), "back on chg-a, whose read had failed, the Studio offered its actions before reading it");
await control(origin, "release", { key: "GET /changes/chg-a" });
await until(() => shows(page, "chg-a") && agree("chg-a"), "chg-a did not offer its actions once read");
page.close();
`)
}

// TestViewsPageStudioKeepsWordsItCannotSend verifies that while the Studio
// offers no action, the words the user wrote stay: an answer of their own to
// a decision and a question asked on a step are kept on screen, cannot be
// sent, send nothing, and still guard leaving the page.
func TestViewsPageStudioKeepsWordsItCannotSend(t *testing.T) {
	cp := pageControlPlane(t, Options{})
	// A real evaluation lists each decision in its flow as well as in the
	// design; the Flows view shows a flow's own.
	design := baseStudioSystemEval()
	for _, flow := range design.Flows {
		for _, decision := range design.Decisions {
			if decision.FlowKey == flow.Key {
				flow.Decisions = append(flow.Decisions, decision)
			}
		}
	}
	op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("e5", 16), "decisions", design)
	_, err := cp.ProposeChange(asCaller(pageOwner, CallerGuide), &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-d",
		Prompt:           "Gate canary rollbacks on responder confirmation",
		StoryRefreshOpID: &op,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	ps := startPageServer(t, cp)
	touches := 0
	ps.act("touch", func() { touchChangeList(t, cp, &touches) })
	runPageScript(t, ps, nil, viewsPageScriptHelpers+studioLandingScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(() => shows(page, "chg-d"), "chg-d did not open");
// The decision opens from its row in the panel under the flow.
const row = '.studio-queue-row[data-item$="/rollback_gate"]';
await until(() => page.$(row), "the panel under the flow listed no rollback_gate decision");
page.$(row).click();
const decision = '.studio-decision[data-decision-key="rollback_gate"]';
const own = () => page.$(decision + ' input[aria-label="Your own answer"]');
await until(own, "the decision offered no answer of the user's own");
page.type(own(), "Keep audits in the commander's own table");
await until(() => !page.$(decision + " .studio-decision-answer-button").disabled, "the user's own answer could not be sent");
page.$(".studio-step-change").click();
await until(() => page.$('.studio-step-actions [data-change="ask"]'), "the step's change panel did not open");
page.$('.studio-step-actions [data-change="ask"]').click();
await until(() => page.$(".studio-step-actions-words"), "the step's change panel took no question");
page.type(page.$(".studio-step-actions-words"), "Should the webhook be retried?");
await until(() => !page.$(".studio-step-actions-send").disabled, "the step's question could not be sent");

// The read of chg-d fails: the Studio offers no action.
await settled(page);
await control(origin, "reply", {
  key: "GET /changes/chg-d",
  status: 503,
  body: { name: "unavailable", id: "card-d-503", message: "Saved change card temporarily unreadable.", temporary: true, timeout: false, fault: false },
});
await control(origin, "act", { key: "touch" });
await until(() => readRefusal(page), "the failed read of chg-d was not said");
expect(page.$(decision + " .studio-decision-answer-button").disabled, "the decision offered Answer while the Studio could not send it");
expect(page.$(".studio-step-actions-send").disabled, "the step's panel offered Send while the Studio could not send it");
const sentBefore = page.requests.filter((r) => r.method === "POST").length;
page.$(decision + " form").dispatchEvent(new page.win.Event("submit", { bubbles: true, cancelable: true }));
page.$(".studio-step-actions-form").dispatchEvent(new page.win.Event("submit", { bubbles: true, cancelable: true }));
await sleep(150);
expect(page.requests.filter((r) => r.method === "POST").length === sentBefore, "the Studio sent a request while it offered no action");
expect(
  own()?.value === "Keep audits in the commander's own table" &&
    page.$(".studio-step-actions-words")?.value === "Should the webhook be retried?",
  "the Studio dropped words it could not send"
);
expect(page.beforeUnload(), "leaving the page did not ask about the words not sent");
page.close();
`)
}

// TestViewsPageStudioWaitsForItsReadAfterAnOutage verifies that once the
// page follows the server again after a wait outage, the Studio offers no
// action on what it read before the outage until its read after it
// completes, and says it reads the design again meanwhile.
func TestViewsPageStudioWaitsForItsReadAfterAnOutage(t *testing.T) {
	_, ps := studioSeamsSetup(t)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+studioLandingScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(() => page.$(".studio-workstreams"), "the Studio did not show the project");
await openChange(page, "chg-a");
await until(() => bar(page, "chg-a")?.textContent === "Agree without review", "chg-a offered no Agree");
await settled(page);
await control(origin, "hold", { key: "GET /changes/chg-a" });
const firstRetry = page.holdTimeout(5000);
await control(origin, "reply", {
  key: "GET /change-updates",
  status: 503,
  body: { name: "unavailable", id: "wait-503", message: "The update channel is temporarily unavailable.", temporary: true, timeout: false, fault: false },
});
await until(() => page.status().includes("Reconnecting") && !bar(page, "chg-a"), "the outage left the Studio's actions offered");
await firstRetry();
await until(
  () => page.status() === "This page is up to date with the Highbay server again." &&
    page.requests.some((r) => r.path === "/changes/chg-a" && r.status === undefined && !r.aborted),
  "the page did not follow the server again and read chg-a after the first outage"
);
expect(!bar(page, "chg-a"), "following the server again offered chg-a's actions before reading it");
expect(page.text(".studio-page-lines").includes("Reading the design again"), "the Studio did not say it reads the design again");
await control(origin, "release", { key: "GET /changes/chg-a" });
await until(() => bar(page, "chg-a")?.textContent === "Agree without review", "chg-a did not offer its actions once read after the outage");

// A read under way when an outage begins, which ends during it, does not
// make what the Studio shows current again.
const unavailable = { name: "unavailable", id: "wait-503-again", message: "The update channel is temporarily unavailable.", temporary: true, timeout: false, fault: false };
const readingA = () => page.requests.some((r) => r.path === "/changes/chg-a" && r.status === undefined && !r.aborted);
await settled(page);
await control(origin, "hold", { key: "GET /changes/chg-a" });
await control(origin, "act", { key: "touch" });
await until(readingA, "the page did not read chg-a again");
const secondRetry = page.holdTimeout(5000);
await control(origin, "reply", { key: "GET /change-updates", status: 503, body: unavailable });
await until(() => page.status().includes("Reconnecting"), "the second outage did not begin");
await control(origin, "release", { key: "GET /changes/chg-a" });
await until(() => !readingA(), "the read under way did not end during the outage");
await control(origin, "hold", { key: "GET /changes/chg-a" });
await secondRetry();
await until(
  () => page.status() === "This page is up to date with the Highbay server again." && readingA(),
  "the page did not follow the server again and read chg-a after the second outage"
);
expect(!bar(page, "chg-a"), "a read that ended during the outage made the Studio offer chg-a's actions after it");
await control(origin, "release", { key: "GET /changes/chg-a" });
await until(() => bar(page, "chg-a")?.textContent === "Agree without review", "chg-a did not offer its actions once read after the second outage");

// An outage during which the server's version changed: the page follows
// the server again only once it has read the list of that version, and the
// Studio offers no action until then.
const readingList = () => page.requests.some((r) => r.path === "/changes" && r.status === undefined && !r.aborted);
await settled(page);
const thirdRetry = page.holdTimeout(5000);
await control(origin, "reply", { key: "GET /change-updates", status: 503, body: { ...unavailable, id: "wait-503-changed" } });
await until(() => page.status().includes("Reconnecting") && !bar(page, "chg-a"), "the third outage did not begin");
await control(origin, "hold", { key: "GET /changes" });
await control(origin, "act", { key: "touch" });
await thirdRetry();
await until(readingList, "the page did not read the list after the outage");
// The user opens another change meanwhile: it is read, but offers no
// action on the list from before the outage.
page.$(".studio-workstreams").click();
await until(() => page.$('.studio-workstreams-drawer .studio-change[data-change-id="chg-b"] .studio-change-open'), "Workstreams did not list chg-b");
page.$('.studio-workstreams-drawer .studio-change[data-change-id="chg-b"] .studio-change-open').click();
await until(() => shows(page, "chg-b"), "chg-b was not read while the list after the outage was");
expect(!bar(page, "chg-b"), "the Studio offered chg-b's actions before the list after the outage was read");
expect(page.status().includes("Reconnecting"), "the page said it follows the server before reading the list after the outage");
await control(origin, "release", { key: "GET /changes" });
await until(
  () => page.status() === "This page is up to date with the Highbay server again." && bar(page, "chg-b")?.textContent === "Agree without review",
  "the page did not follow the server again once the list was read"
);
page.close();
`)
}

// TestViewsPageStudioRecoversAfterSelfUpdate holds the ordinary outage retry
// while the new server comes up. The updated server can restore the Studio
// as soon as it answers the fresh list and change reads.
func TestViewsPageStudioRecoversAfterSelfUpdate(t *testing.T) {
	_, ps := studioSeamsSetup(t)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+studioLandingScriptHelpers+`
const session = { session: "page-test-session", project_name: "Refunds café", version: "v0.4.0", ui_build: "before" };
await control(origin, "reply", { key: "POST /project/browser-session", status: 201, body: session });
await control(origin, "reply", { key: "GET /project/update", status: 200, body: {
  current_version: "v0.4.0", latest_version: "v0.5.0", update_available: true, can_auto_update: true,
  release_url: "https://github.com/goadesign/highbay/releases/tag/v0.5.0",
} });
await control(origin, "hold", { key: "GET /change-updates" });
const page = await openPage(origin, { link: input.link });
const agree = () => bar(page, "chg-a")?.textContent === "Agree without review";
await until(() => page.$(".studio-workstreams") && page.$("#highbay-update-install"), "the Studio did not open with an update");
await openChange(page, "chg-a");
await until(agree, "chg-a offered no Agree");
const draft = "Keep this question through the update";
page.type(page.$("#highbay-composer-input"), draft);

await control(origin, "hold", { key: "POST /project/update" });
page.$("#highbay-update-install").click();
await control(origin, "wait-held", { key: "POST /project/update" });
// The background read fails before the update acknowledgement reaches the
// browser. Keep its normal retry from firing throughout the test.
page.holdTimeout(5000);
await control(origin, "reply", { key: "GET /change-updates", status: 503, body: {
  name: "unavailable", id: "wait-503-update", message: "The old server has stopped.",
  temporary: true, timeout: false, fault: false,
} });
await control(origin, "release", { key: "GET /change-updates" });
await until(() => page.status().includes("Reconnecting") && !agree(), "the old server's failed read did not make the Studio stale");
const waitsBeforeRestart = page.sent("GET", "/change-updates").length;

await control(origin, "hold", { key: "GET /project/browser-session" });
await control(origin, "reply", { key: "POST /project/update", status: 200, body: { status: "restarting", version: "v0.5.0" } });
await control(origin, "release", { key: "POST /project/update" });
await control(origin, "wait-held", { key: "GET /project/browser-session" });
expect(page.text("#highbay-update-message").includes("to restart") && !agree(), "the Studio was actionable before the updated server answered");
expect(page.sent("GET", "/change-updates").length === waitsBeforeRestart, "the page kept polling the old server during restart");

await control(origin, "hold", { key: "GET /changes" });
await control(origin, "hold", { key: "GET /changes/chg-a" });
await control(origin, "reply", { key: "GET /project/browser-session", status: 200, body: {
  ...session, version: "v0.5.0", ui_build: "after",
} });
await control(origin, "release", { key: "GET /project/browser-session" });
await until(() => page.$("#highbay-update-reload"), "the page did not offer Reload for the updated server");
expect(!page.status().includes("Reconnecting"), "the page still says Reconnecting after offering Reload");
await control(origin, "wait-held", { key: "GET /changes" });
expect(!agree(), "the Studio offered Agree on the old list");
page.setHidden(true);
page.setHidden(false);
expect(page.sent("GET", "/change-updates").length === waitsBeforeRestart, "showing the tab resumed the wait before reading the new list");
await control(origin, "release", { key: "GET /changes" });
await control(origin, "wait-held", { key: "GET /changes/chg-a" });
expect(!agree(), "the Studio offered Agree on the old change");
await control(origin, "release", { key: "GET /changes/chg-a" });
await until(agree, "the fresh change did not restore Agree without a retry timer");
await until(() => page.sent("GET", "/change-updates").length > waitsBeforeRestart, "the page did not resume following changes");
expect(page.$("#highbay-composer-input").value === draft && page.beforeUnload(), "the update lost the unsent question or its reload guard");
page.close();
`)
}

// TestViewsPageStudioKeepsWordsAcrossABackgroundRevision verifies that a
// revision the Architect saves while the user writes an answer keeps the
// answer on screen.
func TestViewsPageStudioKeepsWordsAcrossABackgroundRevision(t *testing.T) {
	cp := pageControlPlane(t, Options{})
	withFlowDecisions := func(design *designeval.SystemEvaluation) *designeval.SystemEvaluation {
		for _, flow := range design.Flows {
			for _, decision := range design.Decisions {
				if decision.FlowKey == flow.Key {
					flow.Decisions = append(flow.Decisions, decision)
				}
			}
		}
		return design
	}
	op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("f6", 16), "decisions", withFlowDecisions(baseStudioSystemEval()))
	guide := asCaller(pageOwner, CallerGuide)
	card, err := cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-r",
		Prompt:           "Gate canary rollbacks on responder confirmation",
		StoryRefreshOpID: &op,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	ps := startPageServer(t, cp)
	ps.act("revise", func() {
		revised := withFlowDecisions(baseStudioSystemEval())
		revised.Flows[0].Title = "Correlate alert spike, gate rollback and page the secondary"
		next := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("a7", 16), "decisions-revised", revised)
		_, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID:         card.ChangeID,
			RequestRevision:  card.RequestRevision,
			Prompt:           "Page the secondary on-call too",
			RevisionNote:     "Adds the secondary page.",
			StoryRefreshOpID: &next,
			Analysis:         studioCP1RevisionAnalysis(card.Examples),
		})
		require.NoError(t, err)
	})
	runPageScript(t, ps, map[string]any{"revision": card.RequestRevision}, viewsPageScriptHelpers+studioLandingScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(() => shows(page, "chg-r"), "chg-r did not open");
// The decision opens from its row in the panel under the flow.
const row = '.studio-queue-row[data-item$="/rollback_gate"]';
await until(() => page.$(row), "the panel under the flow listed no rollback_gate decision");
page.$(row).click();
const own = () => page.$('.studio-decision[data-decision-key="rollback_gate"] input[aria-label="Your own answer"]');
await until(own, "the decision offered no answer of the user's own");
page.type(own(), "Keep audits in the commander's own table");
own().focus();
await control(origin, "act", { key: "revise" });
await until(
  () => page.text(".studio-flow-title").includes("page the secondary"),
  "the Studio did not show the revision the Architect saved"
);
expect(
  own()?.value === "Keep audits in the commander's own table",
  "a revision saved in the background dropped the answer the user was writing"
);
page.close();
`)
}

// TestViewsPageStudioKeepsTheUsersSelection verifies that declining a
// proposal returns to its change only while the user stays on it: a
// decline that settles after the user opened another change leaves that
// change on screen.
func TestViewsPageStudioKeepsTheUsersSelection(t *testing.T) {
	cp, ps := studioSeamsSetup(t)
	user := WithPrincipal(t.Context(), Principal{ID: pageOwner, CallerID: pageUserID, Kind: CallerUser})
	guide := asCaller(pageOwner, CallerGuide)
	card, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: "chg-a"})
	require.NoError(t, err)
	agreed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: map[string]string{}, Examples: card.Examples, WaiveSkeptic: true,
	})
	require.NoError(t, err)
	revised := agreeableStudioDesign()
	revised.Flows[0].Title = "Correlate alert spike, gate rollback and page the secondary"
	op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("d4", 16), "seams-revised", revised)
	proposed, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID:         agreed.ChangeID,
		RequestRevision:  agreed.RequestRevision,
		Prompt:           "Page the secondary on-call too",
		RevisionNote:     "Adds the secondary page.",
		StoryRefreshOpID: &op,
		Analysis:         studioCP1RevisionAnalysis(agreed.Examples),
	})
	require.NoError(t, err)
	require.NotNil(t, proposed.ProposedRevision)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+studioLandingScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(() => page.$(".studio-workstreams"), "the Studio did not show the project");
await openChange(page, "chg-a");
await until(() => page.$(".studio-revision-decline"), "the proposal of chg-a offered no Decline");
await control(origin, "hold", { key: "POST /changes/decline" });
page.$(".studio-revision-decline").click();
await until(() => page.sent("POST", "/changes/decline").length === 1, "Decline was not sent");
await openChange(page, "chg-b");
await control(origin, "release", { key: "POST /changes/decline" });
await until(() => page.sent("POST", "/changes/decline").some((r) => r.status === 200), "Decline was not taken");
await settled(page);
expect(
  shows(page, "chg-b") && page.$("#highbay-checkpoint-view").dataset.subject === "chg-b",
  "a decline that settled after the user opened chg-b took the page back to chg-a"
);
page.close();
`)
}

// TestViewsPageEndsTheSessionTheStudioWasRefused verifies that a request
// of the Studio the server refuses for the session ends the page's session,
// listing the words the user had not sent, and that while the page cannot
// read the list of changes the Studio offers no action.
func TestViewsPageEndsTheSessionTheStudioWasRefused(t *testing.T) {
	_, ps := studioSeamsSetup(t)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+studioLandingScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(() => page.$(".studio-workstreams"), "the Studio did not show the project");
await openChange(page, "chg-a");
await until(() => bar(page, "chg-a")?.textContent === "Agree without review", "chg-a offered no Agree");

// While the list of changes cannot be read, the Studio offers no action;
// once it is read again, it does.
await settled(page);
await control(origin, "reply", {
  key: "GET /changes",
  status: 503,
  body: { name: "unavailable", id: "list-503", message: "The list is temporarily unreadable.", temporary: true, timeout: false, fault: false },
});
await control(origin, "act", { key: "touch" });
await until(
  () => page.sent("GET", "/changes").some((r) => r.status === 503) && !bar(page, "chg-a"),
  "a failed read of the list of changes left the Studio's actions offered"
);
await until(() => bar(page, "chg-a")?.textContent === "Agree without review", "the Studio did not offer its actions once the list was read again");

// The server refuses the session of the Studio's request: the session
// ends, and the words the user had not sent are listed.
page.$(".studio-workstreams").click();
await until(() => page.$(".studio-new-change"), "Workstreams offered no new change");
page.$(".studio-new-change").click();
await until(() => page.$(".studio-new-change-text"), "the new change form did not open");
page.type(page.$(".studio-new-change-text"), "Page the secondary on-call");
page.$(".studio-workstreams-drawer").dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
await control(origin, "reply", {
  key: "POST /changes/confirm",
  status: 401,
  body: { name: "unauthorized", id: "session-401", message: "The session ended.", temporary: false, timeout: false, fault: false },
});
bar(page, "chg-a").click();
await until(() => page.$("#highbay-session-ended"), "a Studio request refused for the session did not end the page's session");
expect(
  page.text("#highbay-session-ended-edits").includes("Page the secondary on-call"),
  "the ended session did not list the Studio's unsent words: " + page.text("#highbay-session-ended-edits")
);
expect(!bar(page, "chg-a"), "the Studio offered actions after its session ended");
page.close();
`)
}

// TestViewsPageSaysTheTeamCouldNotBeRead verifies that a first read of the
// team that fails says why with Retry, and that Retry opens the Studio.
func TestViewsPageSaysTheTeamCouldNotBeRead(t *testing.T) {
	_, ps := studioSeamsSetup(t)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+studioLandingScriptHelpers+`
await control(origin, "reply", {
  key: "GET /team",
  status: 503,
  body: { name: "unavailable", id: "team-503", message: "The team is temporarily unreadable.", temporary: true, timeout: false, fault: false },
});
const page = await openPage(origin, { link: input.link });
const refusal = () => page.$$("[role=alert]").find((el) => el.textContent.includes("The team could not be read"));
await until(refusal, "a failed first read of the team was not said");
expect(refusal().textContent.includes("The team is temporarily unreadable."), "the team's refusal did not say why");
refusal().querySelector("button").click();
await until(() => page.$(".studio-workstreams"), "Retry did not read the team and show the Studio");
page.close();
`)
}

// TestViewsPageOffersTheLinkOnceStudioWordsAreGone verifies that a new
// link held while the Studio held words not sent can be opened as soon as
// those words are gone.
func TestViewsPageOffersTheLinkOnceStudioWordsAreGone(t *testing.T) {
	_, ps := studioSeamsSetup(t)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+studioLandingScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(() => page.$(".studio-workstreams"), "the Studio did not show the project");
page.$(".studio-workstreams").click();
await until(() => page.$(".studio-new-change"), "Workstreams offered no new change");
page.$(".studio-new-change").click();
await until(() => page.$(".studio-new-change-text"), "the new change form did not open");
page.type(page.$(".studio-new-change-text"), "Page the secondary on-call");
page.win.location.hash = "link=another-link";
await until(() => page.$("#highbay-pending-link") && page.$("#highbay-open-pending-link").disabled, "the new link was not held while the Studio held words not sent");
page.$(".studio-new-change-form .studio-new-change-cancel").click();
await until(() => !page.$("#highbay-open-pending-link").disabled, "the held link could not be opened once the Studio's words were gone");
page.close();
`)
}
