// These tests drive the guided workspace through its generated HTTP entrypoints.
package controlplane

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestViewsPageShowsDiscardAfterCheckoutReplacement follows a real discard
// through the failed refresh on the old server and a fresh project page.
func TestViewsPageShowsDiscardAfterCheckoutReplacement(t *testing.T) {
	parent := realTempDir(t)
	repo := filepath.Join(parent, "checkout")
	original := filepath.Join(parent, "original")
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": "module example.com/service\n", "service.go": "package service\n"})
	adoptionTestGit(t, repo, "init", "--initial-branch=main")
	adoptionTestGit(t, repo, "add", "--", "go.mod", "service.go")
	adoptionTestGit(t, repo, "commit", "-m", "Starting module")
	options := Options{
		WorkspaceDir: repo, CardsDir: t.TempDir(), ObserveWorkspace: ObserveLocalWorkspace,
		Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}},
	}
	cp := pageControlPlane(t, options)
	_, target, err := cp.inspectAdoption(t.Context())
	require.NoError(t, err)
	repair := testRepairRecord{
		ID: genhighbay.TestRepairID(newOperationID()), Repo: repo, Target: target,
		TargetRef: "refs/heads/main", State: "setup_failed", Message: "The check could not start.",
		Baseline: &genhighbay.BaselineCheck{
			OpID: newOperationID(), Commit: target.Commit, ModulePath: target.Module, State: "tests_failed",
		},
	}
	checkout := repair.checkout(cp.cards.dir)
	require.NoError(t, checkout.create(t.Context(), string(target.Commit)))
	require.NoError(t, cp.cards.saveTestRepair(repair))
	page := startPageServer(t, cp)
	page.act("replace-checkout", func() {
		if !assert.NoError(t, os.Rename(repo, original)) {
			return
		}
		out, err := inPlaceTestGit(t.Context(), parent, "clone", "--quiet", "--no-local", "--", original, repo).CombinedOutput()
		assert.NoError(t, err, "%s", out)
	})
	runPageScript(t, page, map[string]any{
		"discard": "/workspace/adoption/repairs/" + string(repair.ID) + "/discard", "retained": checkout.Directory,
	}, `
const page = await openPage(origin, { link: input.link });
const discard = () => page.$$("button").find((button) => button.textContent.trim() === "Discard repair");
const button = await until(discard, "Discover did not offer Discard for the failed repair");
const key = "POST " + input.discard;
await control(origin, "reply", {
  key, status: 409,
  body: { name: "conflict", id: "discard-conflict", message: "The repair is merging.", fault: false, temporary: false, timeout: false },
});
button.click();
await until(() => page.text("main").includes("The repair is merging."), "the rejected discard did not explain the error");
expect(discard() !== undefined && page.$(".repair-discard-notice") === null,
  "the rejected discard looked like a saved result");
await control(origin, "hold", { key });
discard().click();
await control(origin, "wait-held", { key });
let recoveryOverlap = false;
const observeOverlap = (tab) => {
  const host = tab.$("#highbay-workspace-root");
  const observer = new tab.win.MutationObserver(() => {
    const replaced = tab.text(".recovery-banner strong") === "The project folder changed";
    const reconnecting = tab.$$(".recovery-banner").some((banner) => !banner.hidden && banner.textContent.includes("Reconnecting"));
    if (replaced && reconnecting) recoveryOverlap = true;
  });
  observer.observe(host, { childList: true, subtree: true, attributes: true });
  return observer;
};
const overlapObserver = observeOverlap(page);
await control(origin, "act", { key: "replace-checkout" });
await control(origin, "release", { key });
await until(() => page.sent("POST", input.discard).some((request) => request.status === 200),
  "the accepted Discard did not return its saved result");
const checkRecovery = async (tab) => {
  await until(() => tab.text(".recovery-banner strong") === "The project folder changed",
    "the old server did not explain why it cannot read this folder");
  expect(tab.$$(".recovery-banner code").map((item) => item.textContent).join(",") === "highbay stop,highbay",
    "Discover did not show the commands for reopening this project in order");
  expect(!tab.$$(".recovery-banner").some((banner) => banner.textContent.includes("Reconnecting")),
    "the old server appeared to be reconnecting");
};
await checkRecovery(page);
overlapObserver.disconnect();
expect(!recoveryOverlap, "the replaced-folder notice overlapped with the reconnecting banner");
await until(() => page.$$(".repair-discard-notice").length === 1 &&
  page.text(".repair-discard-notice").includes("\n" + input.retained) &&
  page.text(".repair-discard-notice a") === "Discarded repairs",
  "the old page did not show exactly one saved recovery notice after its refresh failed");
expect(discard() === undefined, "the old page still shows a discard action for the completed repair");
const reloaded = await openPage(origin, { storage: page.win.localStorage });
await checkRecovery(reloaded);
expect(reloaded.$("[data-brief-form]") === null, "the old server supplied an actionable workspace after reload");
reloaded.close();
page.close();
`)

	require.NoError(t, cp.Close())
	page = startPageServer(t, pageControlPlane(t, options))
	runPageScript(t, page, map[string]any{"retained": checkout.Directory}, `
const page = await openPage(origin, { link: input.link });
await until(() => page.$$(".repair-discard-notice").filter((notice) => notice.textContent.endsWith("\n" + input.retained)).length === 1,
  "reopening the project did not show exactly one saved recovery notice");
expect(page.$(".recovery-banner") === null, "the reopened project was still disconnected");
expect(!page.$$("button").some((button) => button.textContent.trim() === "Discard repair") &&
  !page.text("main").includes("The check could not start."), "the reopened checkout still shows the old repair as current");
const goal = await until(() => page.$$(".discover-goals button")
  .find((button) => button.querySelector("strong")?.textContent.trim() === "Request a change"),
  "reopening the project did not offer to request a change");
const baseline = page.$$("button").find((button) => button.textContent.trim() === "Run tests now");
expect(baseline !== undefined && Boolean(goal.compareDocumentPosition(baseline) & page.win.Node.DOCUMENT_POSITION_FOLLOWING),
  "optional repository readiness appeared ahead of the Discover goals");
expect(page.$("[data-brief-form]") === null, "Discover opened the request form before the owner chose it");
expect(!baseline.disabled, "the previous discard still disabled the baseline check");
goal.click();
const form = await until(() => page.$("[data-brief-form]"), "choosing Request a change did not open the form");
expect(Boolean(form.compareDocumentPosition(baseline) & page.win.Node.DOCUMENT_POSITION_FOLLOWING),
  "optional repository readiness appeared ahead of the selected request form");
page.type(form.querySelector("textarea[name=brief]"), "Track parcels.");
const startDesigning = () => Array.from(form.querySelectorAll(".brief-submit-actions button"))
  .find((button) => button.textContent.trim() === "Start designing");
await until(startDesigning, "the reopened request form did not offer Start designing");
await until(() => startDesigning()?.disabled === false,
  "the previous discard still prevented starting a new request");
page.close();
`)
}

// TestViewsPageKeepsProposalOpenDuringRepair keeps a new defect visible on the
// same proposal when a change request already holds Agreement.
func TestViewsPageKeepsProposalOpenDuringRepair(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(pageOwner, CallerGuide)
	skeptic := asCaller(pageOwner, CallerSkeptic)
	design := baseStudioSystemEval()
	design.Decisions = nil
	op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("a", 32), "approval", design)
	card, err := proposeWithBriefFixture(t, cp, guide, "Require an unexpired approval before rollback.", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-approval",
		StoryRefreshOpID: &op, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	ps := startPageServer(t, cp)
	ps.act("request-design-change", func() {
		_, err := cp.SubmitDesignChangeRequest(asCaller(pageOwner, CallerUser), &genhighbay.SubmitDesignChangeRequestPayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, IdempotencyKey: "rollback-approval-request",
			Subject: &genhighbay.DesignChangeSubject{Target: genhighbay.NewDesignChangeTargetScope(&genhighbay.DesignChangeScope{})},
			Text:    "Show how the responder checks the approval.",
		})
		assert.NoError(t, err)
	})
	ps.act("file-defect", func() {
		_, err := submitDesignReviewFixture(t, cp, skeptic, &genhighbay.SubmitDesignReviewPayload{
			ChangeID: card.ChangeID, ReviewedRevision: card.RequestRevision,
			Findings: []*genhighbay.ReportedSkepticFinding{{
				TargetKey: "commander", Kind: "defect", Title: "Expired approval can trigger rollback",
				SkepticView: "The receiver accepts approval after it expires.",
			}},
			Rechecks: []*genhighbay.ReportedSkepticRecheck{},
		})
		assert.NoError(t, err)
	})
	runPageScript(t, ps, map[string]any{"change": card.ChangeID, "revision": card.RequestRevision, "summary": card.Summary}, `
const page = await openPage(origin, { link: input.link });
const proposal = await until(() => page.$('section[aria-label="Requests and designs"] a[href="/views?change=' + input.change + '&revision=' + input.revision + '"]'),
  "Work did not list the proposal under review");
expect(!page.$('#highbay-needs-you-toggle'), "the pending review asked the owner to act");
proposal.click();
await until(() => page.text("main h1") === input.summary, "the proposal did not open for review");
const openedProposal = page.win.location.search;
await control(origin, "act", { key: "request-design-change" });
await until(() => page.$('main[data-ready-walk="true"]') && page.text('.proposal-agreement').includes("withdraw this request in History"),
  "the pending request did not keep the proposal preview and hold Agreement");
await control(origin, "act", { key: "file-defect" });
await until(() => page.text('.review-summary').includes("The Architect needs to address these findings"),
  "the pending request hid a defect that still needs action");
expect(!page.$('#highbay-needs-you-toggle'), "the filed defect invited review from Needs you");
expect(!page.$('main[data-ready-walk="true"]'), "the request moved the active repair into the preview layout");
const reviewFindings = await until(() => Array.from(page.$$("main button")).find((button) => button.textContent.trim() === "1 review finding"),
  "the open proposal did not count its recorded review finding");
reviewFindings.click();
await until(() => page.text(".dp").includes("Expired approval can trigger rollback"),
  "the defect did not show in the review pane on the open proposal");
expect(page.$("dialog[open]") === null, "the review record opened as a modal dialog instead of a pane");
expect(page.win.location.search === openedProposal && page.text("main h1") === input.summary, "the issue displaced the selected proposal");
page.close();
`)
}

// TestViewsPageRefreshesTheSelectedProposalBeforeSending keeps the channel
// draft while a selected change receives a newer proposal during an outage.
func TestViewsPageRefreshesTheSelectedProposalBeforeSending(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: team}})
	guide := WithPrincipal(t.Context(), Principal{ID: pageOwner, CallerID: "guide", Kind: CallerGuide})
	first := mustPropose(t, cp, guide, "refunds", "Cap refunds", refundAnalysis("Cap refunds"))
	ps := startPageServer(t, cp)
	ps.act("revise", func() {
		_, err := cp.ReviseChange(guide, revisionPayload(first.ChangeID, first.RequestRevision, "Confirm large refunds", first.Examples[0].ID))
		assert.NoError(t, err)
	})
	runPageScript(t, ps, map[string]any{"change": first.ChangeID, "revision": first.RequestRevision}, `
const page = await openPage(origin, { link: input.link, search: "?change=" + input.change + "&revision=" + input.revision });
await until(() => page.text("main h1") === "Cap refunds", "the selected proposal did not open");
const historyLength = page.win.history.length;
const previousRead = "GET /studio/snapshot";
await control(origin, "answer-later", { key: previousRead });
page.$("#highbay-agents-toggle").click();
await control(origin, "wait-held", { key: previousRead });
const note = await until(() => page.$(".workspace-channel textarea"), "the channel composer did not open");
page.type(note, "Show how the refund limit applies.");
note.focus();
const view = page.$("#highbay-workspace-view");
view.scrollTop = 36;
const send = () => page.$(".workspace-channel button[type=submit]");
await until(() => !send().disabled, "the draft could not be sent before disconnecting");
const retry = page.holdTimeout(4000);
await control(origin, "reply", {
  key: "GET /change-updates", status: 500,
  body: { name: "fault", id: "x", message: "Disconnected.", temporary: false, timeout: false, fault: true },
});
const showingReconnect = () => page.$$(".recovery-banner").some((banner) => !banner.hidden && banner.textContent.includes("Reconnecting"));
await until(() => send().disabled && showingReconnect(),
  "the outage did not pause sending");
await control(origin, "release", { key: previousRead });
await new Promise((resolve) => page.win.requestAnimationFrame(() => page.win.requestAnimationFrame(resolve)));
expect(send().disabled && showingReconnect(), "a proposal read already in flight before the outage restored sending");
await control(origin, "act", { key: "revise" });
const key = "GET /changes/" + input.change;
await control(origin, "hold", { key });
await retry();
await control(origin, "wait-held", { key });
await new Promise((resolve) => page.win.requestAnimationFrame(() => page.win.requestAnimationFrame(resolve)));
expect(send().disabled && note.value === "Show how the refund limit applies.",
  "the workspace enabled sending or changed the draft before reading the selected proposal");
expect(page.sent("POST", "/team/messages").length === 0, "the workspace sent the draft while reconnecting");
await control(origin, "release", { key });
await until(() => page.text(".workspace-subject") === "Confirm large refunds" && !send().disabled && !showingReconnect(),
  "the fresh proposal did not restore the channel action");
expect(note.value === "Show how the refund limit applies.", "reconnection changed the draft");
expect(page.doc.activeElement === note && page.win.history.length === historyLength && view.scrollTop === 36,
  "following a live proposal moved focus, reset scroll or added a browser history entry");
expect(new URLSearchParams(page.win.location.search).get("revision") !== input.revision &&
  !page.$("main [role=alert]"), "the older proposal remained as an error");
await control(origin, "answer-later", { key: "POST /team/messages" });
send().click();
await control(origin, "wait-held", { key: "POST /team/messages" });
const siblingDraft = "Explain the limit in the next design.";
const keyPrefix = "highbay." + input.draftScope + ".channel-";
page.win.localStorage.setItem(keyPrefix + "draft", siblingDraft);
page.win.localStorage.setItem(keyPrefix + "recipient", "guide");
await control(origin, "release", { key: "POST /team/messages" });
await until(() => note.value === "", "the send did not clear the draft");
expect(page.win.localStorage.getItem(keyPrefix + "draft") === siblingDraft &&
  page.win.localStorage.getItem(keyPrefix + "recipient") === "guide",
  "a delayed send cleared the sibling tab's next message or recipient");
page.close();
`)
	team.mu.Lock()
	defer team.mu.Unlock()
	require.NotNil(t, team.sent)
	assert.Equal(t, "Show how the refund limit applies.", team.sent.Text)
}

// TestViewsPageKeepsTheQuestionOnItsProposal reads a question from Needs you
// and preserves its draft when the Architect replaces the proposal.
func TestViewsPageKeepsTheQuestionOnItsProposal(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{})
	guide := WithPrincipal(t.Context(), Principal{ID: pageOwner, CallerID: "guide", Kind: CallerGuide})
	first := mustPropose(t, cp, guide, "refunds", "Cap refunds", refundAnalysis(
		"Cap refunds", &genhighbay.CP1AnalysisAmbiguity{
			Question:    "How are large refunds handled?",
			Options:     []string{"Approve automatically", "Ask a manager"},
			DraftOption: new("Ask a manager"),
		}, &genhighbay.CP1AnalysisAmbiguity{
			Question: "Who tells the customer?",
			Options:  []string{"The manager", "The billing team"},
		},
	))
	ps := startPageServer(t, cp)
	ps.act("revise", func() {
		_, err := cp.ReviseChange(guide, revisionPayload(
			first.ChangeID, first.RequestRevision, "Review large refunds", first.Examples[0].ID,
		))
		assert.NoError(t, err)
	})
	runPageScript(t, ps, map[string]any{"revision": first.RequestRevision}, `
const page = await openPage(origin, { link: input.link });
const request = await until(() => page.$('#highbay-needs-you-toggle'), "Needs you did not open");
request.click();
const question = await until(() => page.$('#highbay-needs-you-tray a[href*="decision="]'), "the question was not listed");
expect(question.href.includes("revision=" + input.revision), "the question link omitted the displayed proposal revision");
question.click();
await until(() => page.text(".ui-question-card h2") === "How are large refunds handled?", "the named question did not open");
expect(page.text(".ui-question-card").includes("Question 1 of 2"), "the first question did not show its progress");
expect(page.text(".ui-question-card").includes("In this draft"), "the draft choice was not identified");
expect(page.$(".ui-question-pick") !== null && page.sent("POST", "/team/messages").length === 0,
  "opening the question must show options without sending an answer");
page.$$(".ui-question-card button").find((item) => item.textContent === "Skip for now").click();
await until(() => page.text(".ui-question-card h2") === "Who tells the customer?", "skipping did not open the next question");
expect(page.text(".ui-question-card").includes("Question 2 of 2"), "the second question did not show its progress");
expect(page.sent("POST", "/team/messages").length === 0, "skipping sent an answer");
expect(!page.$$(".ui-question-card button").some((item) => item.textContent === "Skip for now"),
  "the final question offered to skip to a question that does not exist");
page.$$(".ui-question-card button").find((item) => item.textContent === "Back to design").click();
await until(() => page.text(".ui-question-card h2") === "How are large refunds handled?",
  "returning to Overview did not reopen the skipped question");
const field = await until(() => page.$(".ui-question-card textarea"), "the custom answer did not open");
page.type(field, "Ask the manager who approved the order.");
const search = page.win.location.search;
page.win.location.hash = "link=" + input.link + "-question";
await until(() => page.sent("POST", "/project/browser-session")[1]?.status === 201 &&
  page.sent("GET", "/workspace/overview").slice(1).some(({ status }) => status === 200),
  "the new link did not open over the answer");
expect(page.$(".ui-question-card textarea") === field && field.value === "Ask the manager who approved the order." &&
  page.win.location.search === search && page.sent("POST", "/team/messages").length === 0,
  "the new link changed or sent the answer");
const reopened = await openPage(origin, { search, storage: page.win.localStorage });
const reopenedField = await until(() => reopened.$(".ui-question-card textarea"), "reopening the exact question did not restore its answer");
expect(reopenedField.value === "Ask the manager who approved the order.", "reopening the exact question lost the answer draft");
reopenedField.focus();
reopenedField.setSelectionRange(3, 8);
page.close();
await control(origin, "act", { key: "revise" });
const review = () => reopened.$$("main button").find((button) => button.textContent === "Review updated proposal");
await until(review, "the editor did not offer the new proposal");
expect(reopenedField.value === "Ask the manager who approved the order." && reopened.doc.activeElement === reopenedField &&
  reopenedField.selectionStart === 3 && reopenedField.selectionEnd === 8, "the portal changed the focused answer");
expect(!reopened.$("main [role=alert]"), "the publication appeared as a design error");
expect(reopened.$('.ui-question-card button[type=submit]').disabled, "the stale question still accepted an answer");
const stale = await openPage(origin, { search, storage: reopened.win.localStorage });
const recovered = await until(() => stale.$('main .unsent-answer-words'), "the obsolete question lost its unsent answer on reload");
expect(recovered.textContent === "Ask the manager who approved the order." && !stale.$("main textarea"),
  "the preserved answer did not open as a quotation");
stale.close();
review().click();
await until(() => reopened.text("main h1") === "Review large refunds", "the current proposal did not open");
reopened.close();
`)
}

// TestViewsPageCarriesAnswerWhenReviewingRevision checks that reviewing a
// revision keeps an unsent answer visible, whether its question remains or leaves.
func TestViewsPageCarriesAnswerWhenReviewingRevision(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name          string
		keepQuestion  bool
		changeWording bool
		openFromWork  bool
		hasNewDraft   bool
	}{
		{name: "kept", keepQuestion: true},
		{name: "removed"},
		{name: "changed_question", changeWording: true},
		{name: "from_work", keepQuestion: true, openFromWork: true},
		{name: "newer_draft", keepQuestion: true, openFromWork: true, hasNewDraft: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			team := &teamServiceFixture{}
			team.conversation.Messages = []*genhighbay.TeamMessage{fixtureTeamMessage("A different saved message.")}
			team.send = func(_ context.Context, p *genhighbay.SendTeamMessagePayload) (*genhighbay.TeamMessage, error) {
				team.mu.Lock()
				defer team.mu.Unlock()
				message := fixtureTeamMessage(p.Text)
				message.Seq = len(team.conversation.Messages) + 1
				message.ID = fmt.Sprintf("%s:%d", message.Target, message.Seq)
				message.SentAtMs = int64(message.Seq)
				team.conversation.Messages = append(team.conversation.Messages, message)
				return message, nil
			}
			cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: team}})
			guide := asCaller(pageOwner, CallerGuide)
			const question = "When should customers receive delivery updates?"
			evaluation := baseStudioSystemEval()
			evaluation.Decisions = []*genhighbay.StudioDecision{{
				Key: "notify_delay", FlowKey: evaluation.Flows[0].Key, Prompt: question,
				Options: []*genhighbay.StudioDecisionOption{{
					Label: "After 15 minutes", NoStructuralChange: true, Commitment: new("Notify after 15 minutes."),
				}},
			}}
			initial := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("d", 32), "delivery", evaluation)
			card, err := proposeWithBriefFixture(t, cp, guide, "Show customers when their delivery status changes.",
				&genhighbay.ProposeChangePayload{ChangeID: "delivery", StoryRefreshOpID: &initial, Analysis: studioCP1Analysis()})
			require.NoError(t, err)
			revised := baseStudioSystemEval()
			revised.Decisions = nil
			if scenario.keepQuestion {
				revised.Decisions = evaluation.Decisions
			} else if scenario.changeWording {
				changed := *evaluation.Decisions[0]
				changed.Prompt = "When should the carrier start sending delivery updates?"
				revised.Decisions = []*genhighbay.StudioDecision{&changed}
			}
			ps := startPageServer(t, cp)
			ps.act("revise", func() {
				op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("e", 32), "delivery-revised", revised)
				analysis := studioCP1RevisionAnalysis(card.Examples)
				analysis.Summary = "Notify after the package leaves the depot"
				_, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
					ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
					StoryRefreshOpID: &op, RevisionNote: "Use the depot departure event.", Analysis: analysis,
				})
				assert.NoError(t, err)
			})
			ps.act("revise-again", func() {
				current := mustGetChange(t, cp, guide, card.ChangeID)
				op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("f", 32), "delivery-third", revised)
				analysis := studioCP1RevisionAnalysis(current.Examples)
				analysis.Summary = "Make delivery updates clearer"
				_, err = cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
					ChangeID: current.ChangeID, RequestRevision: current.RequestRevision, Prompt: current.Prompt,
					StoryRefreshOpID: &op, RevisionNote: "Clarify the customer's delivery updates.", Analysis: analysis,
				})
				assert.NoError(t, err)
			})
			runPageScript(t, ps, map[string]any{
				"change": card.ChangeID, "revision": card.RequestRevision, "question": question,
				"keep": scenario.keepQuestion, "changed": scenario.changeWording, "fromWork": scenario.openFromWork,
				"hasNewDraft": scenario.hasNewDraft,
			}, `
const words = "Send delivery updates after the carrier confirms pickup.";
const path = "/changes/" + input.change + "/decisions/answers";
await control(origin, "hold", { key: "GET /change-updates" });
await control(origin, "hold", { key: "POST " + path });
const search = "?change=" + input.change + "&revision=" + input.revision + "&decision=notify_delay";
const page = await openPage(origin, { link: input.link, search });
const field = await until(() => page.$('.ui-question-card textarea'), "the question did not open");
const status = page.$('#proposal-update-status');
const announcement = "A new proposal is available. Use Review updated proposal to open it.";
page.type(field, words);
page.$('.ui-question-card button[type=submit]').click();
await control(origin, "wait-held", { key: "POST " + path });
field.focus();
await control(origin, "act", { key: "revise" });
await control(origin, "release", { key: "POST " + path });
const review = await until(() => page.$$("main button").find((button) => button.textContent === "Review updated proposal"),
  "the refused answer did not offer the new proposal");
const refusal = page.sent("POST", path)[0];
expect(refusal?.status === 409 && JSON.parse(refusal.answer).name === "conflict", "the answer did not reach the version check");
expect(field.value === words && page.win.document.activeElement === field, "the conflict cleared the answer or moved focus");
expect(page.$('#proposal-update-status') === status && status?.textContent === announcement,
  "the persistent status did not announce the arriving proposal");
const draftKey = (revision) => "highbay." + input.draftScope + ".proposal-answer:" + JSON.stringify([input.change, revision, "notify_delay"]);
const newerWords = "Send an update when the parcel leaves the depot.";
if (input.hasNewDraft) {
  const latest = page.sent("GET", "/changes/" + input.change).filter((read) => read.status === 200).at(-1);
  const revision = JSON.parse(latest.answer).card.request_revision;
  expect(revision !== input.revision, "the page did not read the latest revision");
  page.win.localStorage.setItem(draftKey(revision), JSON.stringify({choice:"custom", words:newerWords}));
}
const current = input.fromWork
  ? await openPage(origin, { search: "?change=" + input.change, storage: page.win.localStorage })
  : page;
if (!input.fromWork) review.click();
await until(() => current.text("main h1") === "Notify after the package leaves the depot", "the new proposal did not open");
const draftCard = 'main section[aria-label="Saved answer draft"]';
const hasDraft = (tab) => input.keep ? tab.$('.ui-question-card textarea')?.value === (input.hasNewDraft ? newerWords : words)
  : tab.$(draftCard)?.textContent.includes(input.question) &&
    tab.text(draftCard + " figcaption") === "Your answer" && tab.text(draftCard + " .unsent-answer-words") === words;
expect(hasDraft(current), "the new proposal hid the unsent answer");
expect(current.$('#proposal-update-status')?.textContent === "",
  "opening the new proposal kept the announcement that it had arrived");
expect(JSON.parse(current.win.localStorage.getItem(draftKey(input.revision)))?.words === words,
  "reading another proposal moved the original draft");
if (input.hasNewDraft) {
  const prior = current.$(draftCard + " a");
  expect(prior && new URL(prior.href).searchParams.get("revision") === input.revision,
    "a current draft hid the link to the original proposal");
}
expect(page.sent("POST", path).length === 1, "reviewing sent the answer again");
const reopened = await openPage(origin, { search: current.win.location.search, storage: current.win.localStorage });
await until(() => hasDraft(reopened), "reopening the new proposal lost the answer");
expect(reopened.sent("POST", path).length === 0 && reopened.sent("POST", "/team/messages").length === 0,
  "reopening sent the refused answer without a new choice");
if (input.keep && !input.hasNewDraft) {
  const source = reopened.$('.ui-question-card a');
  expect(source && new URL(source.href).searchParams.get("revision") === input.revision,
    "the carried answer did not identify its source proposal");
}
if (input.keep && !input.fromWork) {
  const previousKey = draftKey(input.revision);
  const latestRevision = new URL(reopened.win.location.href).searchParams.get("revision");
  const latestKey = draftKey(latestRevision);
  const edited = words + " Weekdays only.";
  const retry = edited + " Include holidays.";
  const inputField = (tab) => tab.$(".ui-question-card textarea");
  const savedWords = (tab, key) => JSON.parse(tab.win.localStorage.getItem(key))?.words;
  const saveWarning = (tab) => {
    const warning = inputField(tab)?.getAttribute("aria-describedby");
    return warning && tab.win.document.getElementById(warning)?.textContent.trim();
  };
  const storageWarning = "This browser couldn’t save this draft. Copy your text before leaving this page.";
  const changedWarning = "This draft changed elsewhere and isn’t saved here. Copy your text before leaving this page.";
  expect(!saveWarning(reopened), "reading a saved draft showed a save warning");
  const openLatest = () => openPage(origin, { search: current.win.location.search, storage: current.win.localStorage });
  const prototype = Object.getPrototypeOf(reopened.win.localStorage);
  const write = prototype.setItem;
  prototype.setItem = function (key, value) {
    if (key === latestKey) throw new reopened.win.DOMException("Test storage quota", "QuotaExceededError");
    return write.call(this, key, value);
  };
  reopened.type(inputField(reopened), edited);
  await until(() => inputField(reopened)?.value === edited, "a refused save lost the in-memory edit");
  expect(saveWarning(reopened) === storageWarning, "a refused write did not tell the person to copy the edit");
  expect(savedWords(reopened, previousKey) === words && savedWords(reopened, latestKey) === undefined,
    "a failed move cleared the only saved draft");
  prototype.setItem = write;
  reopened.type(inputField(reopened), retry);
  await until(() => savedWords(reopened, latestKey) === retry, "the retry did not save the carried edit");
  await until(() => !saveWarning(reopened), "saving the edit left the warning beside it");
  expect(savedWords(reopened, previousKey) === undefined &&
    !reopened.$(draftCard), "the edit left an earlier copy of the draft");

  const racing = await openLatest();
  await until(() => hasDraft(racing), "the concurrent editor did not show the carried answer");
  racing.win.localStorage.setItem(latestKey, JSON.stringify({ choice: "custom", words: newerWords, question: input.question }));
  racing.type(inputField(racing), edited);
  await until(() => saveWarning(racing) === changedWarning, "a competing draft did not raise the save warning");
  expect(savedWords(racing, latestKey) === newerWords && savedWords(racing, previousKey) === words,
    "taking over a carried draft overwrote another tab's new draft");
  racing.win.localStorage.removeItem(latestKey);
  const concurrentWords = "Another tab kept the updates for weekends.";
  racing.win.localStorage.setItem(previousKey, JSON.stringify({ choice: "custom", words: concurrentWords, question: input.question }));
  racing.type(inputField(racing), retry);
  await until(() => savedWords(racing, latestKey) === retry, "the concurrent editor did not save the displayed edit");
  expect(savedWords(racing, previousKey) === concurrentWords, "the move removed another tab's changed source");
  racing.close();

  const clearing = await openLatest();
  await until(() => hasDraft(clearing), "the editor did not show the carried answer before clearing");
  clearing.win.localStorage.setItem(latestKey, JSON.stringify({ choice: "custom", words: newerWords, question: input.question }));
  clearing.type(inputField(clearing), edited);
  await until(() => saveWarning(clearing) === changedWarning, "a blocked carried edit did not show its save warning");
  clearing.type(inputField(clearing), "");
  await until(() => !saveWarning(clearing), "clearing the unsaved edit left the warning beside it");
  expect(savedWords(clearing, previousKey) === undefined && savedWords(clearing, latestKey) === newerWords,
    "clearing the borrowed words kept the old draft or changed the competing draft");
  clearing.win.localStorage.removeItem(latestKey);
  clearing.close();

  await control(origin, "act", { key: "revise-again" });
  const later = await openPage(origin, { search: "?change=" + input.change, storage: reopened.win.localStorage });
  await until(() => later.text("main h1") === "Make delivery updates clearer",
    "the next proposal did not open");
  expect(inputField(later)?.value === retry && !later.$(draftCard),
    "another publication lost or split the edited draft");
  const latestRead = later.sent("GET", "/changes/" + input.change).filter(({ status }) => status === 200).at(-1);
  const laterRevision = JSON.parse(latestRead.answer).card.request_revision;
  const focused = await openPage(origin, {
    search: "?change=" + input.change + "&revision=" + laterRevision + "&decision=notify_delay",
    storage: later.win.localStorage,
  });
  await until(() => inputField(focused)?.value === retry, "the focused question lost the carried edit");
  const finalWords = retry + " Confirm by email.";
  focused.type(inputField(focused), finalWords);
  await until(() => savedWords(focused, draftKey(laterRevision)) === finalWords, "the focused editor did not save its edit");
  expect(savedWords(focused, latestKey) === undefined, "the focused editor retained the draft it replaced");
  // A discarded editor's empty value must not shadow a newer draft on the next visit.
  const focusButton = (label) => focused.$$("main button").find((button) => button.textContent.trim() === label);
  await control(origin, "reply", { key: "POST " + path, status: 409, body: {
    name: "answer_changed", message: "Review the saved answer.", update_id: "b".repeat(32), decision_key: "notify_delay",
    current_answer: { seen_revision: laterRevision, choice: { type: "custom_answer", value: "Use the scheduled delivery time." } },
  } });
  focused.$('.ui-question-card button[type=submit]').click();
  await until(() => focusButton("Discard draft"), "the refused answer did not open its comparison");
  const refusedDraft = focused.win.localStorage.getItem(draftKey(laterRevision));
  focusButton("Discard draft").click();
  await until(() => focusButton("Undo") && inputField(focused)?.value === "", "discard did not clear the focused question or offer Undo");
  expect(savedWords(focused, draftKey(laterRevision)) === undefined, "discard kept the focused question's draft");
  focusButton("Undo").click();
  await until(() => focusButton("Review saved answer"), "Undo did not bring back the refused answer and its comparison");
  expect(focused.win.localStorage.getItem(draftKey(laterRevision)) === refusedDraft, "Undo changed the refused draft");
  const discard = focusButton("Discard draft");
  focused.win.localStorage.setItem(draftKey(laterRevision), JSON.stringify({ choice: "custom", words: newerWords, question: input.question }));
  discard.click();
  await until(() => !focusButton("Review saved answer") && inputField(focused)?.value === "", "discard kept the previous answer editable");
  focusButton("Back to design").click();
  await until(() => !focused.$("main[data-question]") && inputField(focused)?.value === newerWords, "the proposal overview lost the newer draft");
  focused.win.history.back();
  await until(() => focused.$("main[data-question]") && inputField(focused)?.value === newerWords, "returning to the question hid the newer draft");
  focused.type(inputField(focused), finalWords);
  focused.$('.ui-question-card button[type=submit]').click();
  await until(() => focused.sent("POST", path).some(request => request.status === 200),
    "the edited answer did not submit");
  const sent = focused.sent("POST", path).find(({ status }) => status === 200);
  expect(sent?.body.answers[0].answer.value === finalWords, "the saved answer lost the edited words");
  const answered = await openPage(origin, { search: "?change=" + input.change, storage: focused.win.localStorage });
  await until(() => answered.text("main h1") === "Make delivery updates clearer", "the answered proposal did not reopen");
  expect(savedWords(answered, draftKey(laterRevision)) === undefined &&
    !answered.$(draftCard), "submission left a recovery copy of the edited answer");
  answered.close();
  focused.close();
  later.close();
}
if (input.fromWork && !input.hasNewDraft) {
  await control(origin, "hold", { key: "POST " + path });
  reopened.$('.ui-question-card button[type=submit]').click();
  await control(origin, "wait-held", { key: "POST " + path });
  const key = draftKey(input.revision);
  const other = { ...JSON.parse(reopened.win.localStorage.getItem(key)), words: words + " Text me too." };
  reopened.win.localStorage.setItem(key, JSON.stringify(other));
  await control(origin, "release", { key: "POST " + path });
  await until(() => reopened.sent("POST", path).some(request => request.status === 200),
    "submitting the reused answer did not succeed");
  expect(reopened.win.localStorage.getItem(key) === JSON.stringify(other),
    "submitting cleared a different answer another tab saved");
  const answered = await openPage(origin, { search: current.win.location.search, storage: reopened.win.localStorage });
  await until(() => answered.text("main h1") === "Notify after the package leaves the depot",
    "reopening did not show the answered proposal");
  expect(answered.$('.ui-question-card textarea')?.value !== words,
    "an older unsent answer repopulated the question just answered");
  answered.close();
}
if (!input.keep) {
  if (!input.changed) expect(current.$$(".proposal-agreement").length === 1 && current.$(".proposal-decision .proposal-agreement") !== null,
    "the proposal did not keep its agreement action in the leading decision");
  const answerButton = (tab, label) => tab.$$(draftCard + " button")
    .find((button) => button.textContent === label);
  const sendDraft = (tab) => tab.$$(draftCard + " button[aria-describedby]").find((button) =>
    tab.doc.getElementById(button.getAttribute("aria-describedby"))?.classList.contains("ui-channel-audience"));
  expect(reopened.text(draftCard + " .ui-channel-audience") ===
    "Notify Architect and anyone you @mention. Everyone in Project channel can read your message.",
    "the unsent answer did not say who reads and is notified by the post");
  expect(sendDraft(reopened), "the draft's send button was not described by its audience");
  const key = draftKey(input.revision);
  const postPath = "/team/messages";
  if (input.changed) {
    const uncertain = await openPage(origin, { search: current.win.location.search, storage: current.win.localStorage });
    await until(() => hasDraft(uncertain), "the saved draft did not reopen for the delivery check");
    const saved = uncertain.win.localStorage.getItem(key);
    const message = "Highbay could not confirm that your message was posted. Check Project channel before sending again.";
    await control(origin, "reply", { key: "POST " + postPath, status: 502,
      body: { name: "delivery_unknown", id: "draft-delivery", message, fault: false, temporary: false, timeout: false } });
    sendDraft(uncertain).click();
    await until(() => uncertain.text(draftCard + ' [role="status"]').includes("Your message may already have been sent."),
      "unknown delivery did not offer the truthful Project channel recovery notice");
    expect(hasDraft(uncertain) && uncertain.win.localStorage.getItem(key) === saved &&
      uncertain.sent("POST", postPath).length === 1 && answerButton(uncertain, "Discard draft") &&
      sendDraft(uncertain)?.textContent === "Send again" && sendDraft(uncertain)?.dataset.variant === "secondary",
      "unknown delivery discarded the draft or sent it again");
    answerButton(uncertain, "Open Project channel").click();
    await until(() => uncertain.text('#highbay-agents [role="tab"][aria-selected="true"]').includes("Project channel"),
      "the notice did not open Project channel");
    expect(uncertain.win.localStorage.getItem(key) === saved && uncertain.sent("POST", postPath).length === 1,
      "opening Project channel discarded the draft or sent it again");
    uncertain.close();
  }
  const denyRemoval = (tab) => {
    const storage = tab.win.Storage.prototype;
    const removeItem = storage.removeItem;
    storage.removeItem = function (target) {
      if (target === key) throw new tab.win.DOMException("Draft removal is blocked", "SecurityError");
      return removeItem.call(this, target);
    };
    return () => { storage.removeItem = removeItem; };
  };
  const restoreAfterSend = denyRemoval(reopened);
  try {
    sendDraft(reopened).click();
    await until(() => reopened.text('.unsent-answer [role="status"]') ===
      "Sent to the Architect. This browser couldn’t clear the draft, so it may reappear when you reopen this proposal.",
      "the accepted message did not keep its sent status after a storage failure");
    expect(hasDraft(reopened) && !sendDraft(reopened) && !reopened.$(draftCard + " .ui-channel-audience"),
      "the accepted message lost its local draft or still showed sending controls or guidance");
    const localCopy = await openPage(origin, { search: reopened.win.location.search, storage: reopened.win.localStorage });
    await until(() => hasDraft(localCopy), "reopening before retry did not recover the local copy as a draft");
    expect(localCopy.sent("POST", "/team/messages").length === 0, "reopening posted the draft automatically");
    localCopy.close();
  } finally {
    restoreAfterSend();
  }
  const [sent] = reopened.sent("POST", "/team/messages");
  const delivery = JSON.parse(sent.answer);
  const posted = await until(() => reopened.doc.getElementById("channel-message-" + delivery.id),
    "Project channel did not show the exact accepted message");
  await until(() => reopened.doc.activeElement === posted, "the accepted message did not receive focus");
  // The Architect's question travels as the quoted design reference, never in the person's words.
  const reference = sent?.body.context?.type === "design_note" ? sent.body.context.value : undefined;
  const linked = reference === undefined ? undefined
    : new URL(reference.reference.replace("Earlier proposal question: ", ""), origin).searchParams;
  expect(sent?.body.to === "guide" && sent.body.text === words && reference?.quotation === input.question &&
    linked?.get("revision") === input.revision && linked?.get("decision") === "notify_delay",
    "the message lost the original question, its saved proposal, or the person's words");
  answerButton(reopened, "Discard draft").click();
  await until(() => !hasDraft(reopened), "retrying cleanup after sending did not clear the local draft");
  expect(reopened.win.localStorage.getItem(key) === null && reopened.sent("POST", "/team/messages").length === 1,
    "retrying cleanup kept the local draft or repeated the accepted message");
  const sentAndCleared = await openPage(origin, { search: reopened.win.location.search, storage: reopened.win.localStorage });
  await until(() => sentAndCleared.text("main h1") === "Notify after the package leaves the depot",
    "the proposal did not reopen after sending and retrying cleanup");
  expect(!hasDraft(sentAndCleared) && sentAndCleared.sent("POST", "/team/messages").length === 0,
    "reopening after cleanup restored the sent draft or repeated the message");
  sentAndCleared.close();
  const draftStorage = current.win.localStorage;
  const original = draftStorage.getItem(key);
  const changed = await openPage(origin, { search: current.win.location.search, storage: draftStorage });
  const originalArticle = await until(() => hasDraft(changed) && changed.$(draftCard),
    "the original answer did not open before replacing its saved value");
  await until(() => changed.sent("GET", "/change-updates").some(request => !request.aborted),
    "the reader did not start waiting for the held workspace update");
  await control(origin, "hold", { key: "GET /workspace/overview" });
  const replacementWords = "The newer answer from another editor.";
  const replacement = JSON.stringify({ ...JSON.parse(original), words: replacementWords });
  const staleDiscard = answerButton(changed, "Discard draft");
  expect(originalArticle.isConnected && staleDiscard && originalArticle.contains(staleDiscard) && !staleDiscard.disabled,
    "the reader was no longer showing the original discard control");
  staleDiscard.focus();
  expect(changed.doc.activeElement === staleDiscard && changed.text(draftCard + " .unsent-answer-words") === words,
    "the reader was no longer showing the original draft at Discard");
  changed.win.localStorage.setItem(key, replacement);
  const redraw = (tab) => {
    for (const hidden of [true, false]) {
      Object.defineProperty(tab.doc, "hidden", { configurable: true, value: hidden });
      Object.defineProperty(tab.doc, "visibilityState", { configurable: true, value: hidden ? "hidden" : "visible" });
      tab.doc.dispatchEvent(new tab.win.Event("visibilitychange"));
    }
  };
  const keptNewerDraft = () => {
    const status = originalArticle.querySelector('[role="status"]');
    const earlierProposal = originalArticle.querySelector("a");
    return originalArticle.isConnected && status?.textContent === "The newer draft is still saved." &&
      !status.closest('[hidden], [aria-hidden="true"]') && changed.win.getComputedStyle(status).display !== "none" &&
      changed.text(draftCard + " .unsent-answer-words") === replacementWords && !changed.$(draftCard + ' [role="alert"]') &&
      sendDraft(changed)?.disabled === false && answerButton(changed, "Discard draft")?.disabled === false &&
      earlierProposal?.textContent === "Read the earlier proposal" && changed.doc.activeElement === earlierProposal;
  };
  // The page can redraw in the same moment as the click, and again later.
  staleDiscard.click();
  redraw(changed);
  expect(changed.win.localStorage.getItem(key) === replacement, "discard removed or changed the replacement bytes");
  await until(keptNewerDraft, "the refused Discard did not show the kept draft, its notice and the earlier proposal link");
  redraw(changed);
  await new Promise((resolve) => changed.win.requestAnimationFrame(() => changed.win.requestAnimationFrame(resolve)));
  expect(keptNewerDraft(), "a redraw lost the kept draft, its notice or the reader's focus");
  const sentDraft = (tab) => tab.sent("POST", postPath).length > 0 || tab.sent("POST", path).length > 0;
  expect(changed.win.localStorage.getItem(key) === replacement && !sentDraft(changed),
    "discard changed the newer draft or posted it");

  await control(origin, "release", { key: "GET /workspace/overview" });
  let latestTitle = "Notify after the package leaves the depot";
  if (!input.changed) {
    // Release a real proposal update after checking the visible confirmation.
    await control(origin, "act", { key: "revise-again" });
    await control(origin, "release", { key: "GET /change-updates" });
    latestTitle = "Make delivery updates clearer";
    await until(() => changed.text("main h1") === latestTitle && current.text("main h1") === latestTitle && keptNewerDraft(),
      "refreshing the proposal lost the newer draft, its notice or the reader's focus");
    expect(changed.win.localStorage.getItem(key) === replacement && !sentDraft(changed),
      "refreshing changed the replacement bytes or posted the draft");
  }

  const sending = await openPage(origin, { search: changed.win.location.search, storage: changed.win.localStorage });
  changed.close();
  await until(() => sending.text("main h1") === latestTitle &&
    sending.text(draftCard + " .unsent-answer-words") === replacementWords,
    "reopening did not show the newer draft");
  expect(sending.win.localStorage.getItem(key) === replacement && !sentDraft(sending),
    "reopening changed the replacement bytes or posted the draft");
  const postKey = "POST " + postPath;
  await control(origin, "hold", { key: postKey });
  sendDraft(sending).click();
  await control(origin, "wait-held", { key: postKey });
  const latestWords = "The other editor saved again during delivery.";
  const latest = JSON.stringify({ ...JSON.parse(replacement), words: latestWords });
  sending.win.localStorage.setItem(key, latest);
  await control(origin, "release", { key: postKey });
  await until(() => sending.sent("POST", postPath).some(({ status }) => status === 201), "the in-flight message was not accepted");
  await until(() => sending.text(draftCard + " .unsent-answer-words") === latestWords,
    "the accepted message hid the draft saved during delivery");
  const accepted = sending.sent("POST", postPath);
  expect(accepted.length === 1 && accepted[0].body.text === replacementWords && sending.win.localStorage.getItem(key) === latest,
    "delivery changed the newer draft, changed the sent words, or posted twice");
  // The draft changes and returns to the same words while they are being sent.
  await control(origin, "hold", { key: postKey });
  sendDraft(sending).click();
  await control(origin, "wait-held", { key: postKey });
  for (const [saved, shown] of [[replacement, replacementWords], [latest, latestWords]]) {
    sending.win.localStorage.setItem(key, saved);
    redraw(sending);
    await until(() => sending.text(draftCard + " .unsent-answer-words") === shown && sendDraft(sending)?.disabled === false,
      "a draft saved during delivery did not become the one to act on");
  }
  await control(origin, "release", { key: postKey });
  await until(() => sending.sent("POST", postPath).filter(({ status }) => status === 201).length === 2,
    "the second message was not accepted");
  await new Promise((resolve) => sending.win.requestAnimationFrame(() => sending.win.requestAnimationFrame(resolve)));
  expect(sending.win.localStorage.getItem(key) === latest && sending.text(draftCard + " .unsent-answer-words") === latestWords &&
    sendDraft(sending)?.disabled === false, "a late answer settled a draft saved after the message was sent");
  sending.close();

  const restoreAfterDiscard = denyRemoval(current);
  const discard = answerButton(current, "Discard draft");
  discard.focus();
  try {
    discard.click();
    await until(() => current.text('.unsent-answer [role="alert"]') ===
      "This browser couldn’t discard your draft.", "the failed discard did not explain why the draft remained");
    expect(hasDraft(current) && draftStorage.getItem(key) === original && current.doc.activeElement === discard,
      "the failed discard changed the draft or moved focus from its retry");
  } finally {
    restoreAfterDiscard();
  }
  discard.click();
  await until(() => !hasDraft(current), "Discard did not remove the draft");
  expect(draftStorage.getItem(key) === null && current.sent("POST", "/team/messages").length === 0,
    "Discard kept the stored draft or sent a message");
  const undo = current.$$("main button").find((button) => button.textContent === "Undo");
  expect(undo && current.doc.activeElement === undo, "the discarded draft did not leave the focus on Undo");
  undo.click();
  await until(() => hasDraft(current), "Undo did not bring the draft back");
  expect(draftStorage.getItem(key) === original && current.doc.activeElement === current.$(draftCard),
    "Undo changed the saved draft or did not focus it");
  answerButton(current, "Discard draft").click();
  await until(() => !hasDraft(current), "the restored draft could not be discarded");
  const discarded = await openPage(origin, { search: current.win.location.search, storage: draftStorage });
  await until(() => discarded.text("main h1") === latestTitle,
    "the new proposal did not reopen after discard");
  expect(!hasDraft(discarded), "the discarded draft returned after reopening");
  discarded.close();
}
reopened.close();
if (current !== page) current.close();
page.close();
`)
		})
	}
}

// TestViewsPageRestoresArchivedQuestionContext keeps the original question
// with its unsent answer when a published revision removes the question.
func TestViewsPageRestoresArchivedQuestionContext(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{})
	guide := asCaller(pageOwner, CallerGuide)
	const question = "How should undeliverable receipts be handled?"
	const otherQuestion = "When should senders hear about undeliverable receipts?"
	initial := baseStudioSystemEval()
	initial.Decisions = []*genhighbay.StudioDecision{
		{
			Key: "undeliverable_receipts", FlowKey: initial.Flows[0].Key, Prompt: question,
			Options: []*genhighbay.StudioDecisionOption{{
				Label: "Keep them available", NoStructuralChange: true, Commitment: new("Keep undeliverable receipts available for follow-up."),
			}},
		},
		{
			Key: "receipt_notice", FlowKey: initial.Flows[0].Key, Prompt: otherQuestion,
			Options: []*genhighbay.StudioDecisionOption{{
				Label: "After the retries finish", NoStructuralChange: true, Commitment: new("Notify senders once all retries finish."),
			}},
		},
	}
	initialOp := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("a", 32), "receipt-question", initial)
	card, err := proposeWithBriefFixture(t, cp, guide, "Handle undeliverable receipts.", &genhighbay.ProposeChangePayload{
		ChangeID: "chg-receipts", StoryRefreshOpID: &initialOp, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	ps := startPageServer(t, cp)
	ps.act("remove-question", func() {
		updated := baseStudioSystemEval()
		updated.Decisions = nil
		op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("b", 32), "receipt-revision", updated)
		revision := studioCP1RevisionAnalysis(card.Examples)
		revision.Summary = "Retain undeliverable receipts"
		_, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
			RevisionNote: revision.Summary, Analysis: revision, StoryRefreshOpID: &op,
		})
		assert.NoError(t, err)
	})
	runPageScript(t, ps, map[string]any{
		"change": card.ChangeID, "revision": card.RequestRevision, "question": question, "otherQuestion": otherQuestion,
	}, `
const search = "?change=" + input.change + "&revision=" + input.revision + "&decision=undeliverable_receipts";
const words = "Keep them available for five days.";
const reviewAction = (tab) => tab.$$("main button").find(button => button.textContent === "Review updated proposal");
const page = await openPage(origin, { link: input.link, search });
await until(() => page.text(".ui-question-card h2") === input.question, "the question did not open");
const answer = await until(() => page.$(".ui-question-card textarea"), "the answer field did not open");
page.type(answer, words);
const overviewSearch = "?change=" + input.change;
const reader = await openPage(origin, { search: overviewSearch, storage: page.win.localStorage });
const designDoc = await until(() => reader.$$('main a[data-proposal-link]')
  .find(link => link.textContent.trim() === "Design doc"), "the bare overview did not offer its design document");
designDoc.click();
await until(() => reader.$('main[data-view="inspect"][data-section="document"]'), "the design document did not open");
await control(origin, "act", { key: "remove-question" });
reader.win.history.back();
await until(() => reader.win.location.search === overviewSearch && reviewAction(reader) && reader.$("main .unsent-answer-words"),
  "Back did not restore the unsent answer's address and offer the new proposal");
expect(reader.text("main .unsent-answer-words") === words && !reader.$("main textarea"),
  "Back did not keep the original unsent answer as a quotation");
expect(reader.text("main h1") === input.question, "Back lost the original question shown with the unsent answer");
const quote = reader.$("main figure.unsent-answer-quote");
expect(quote?.getAttribute("tabindex") === null &&
  reader.doc.getElementById(quote.getAttribute("aria-describedby"))?.textContent === input.question,
  "the quotation did not preserve its question without adding a tab stop");
expect(!reader.text("main").includes("New proposal available"), "Back repeated the review button's message");
expect(reader.sent("POST", "/changes/" + input.change + "/decisions/answers").length === 0, "Back sent the unsent answer");
const key = "highbay." + input.draftScope + ".proposal-answer:" +
  JSON.stringify([input.change, input.revision, "undeliverable_receipts"]);
const sibling = await openPage(origin, { search: overviewSearch, storage: reader.win.localStorage });
await until(() => sibling.text(".unsent-answer-words") === words,
  "opening the latest proposal in another tab lost the earlier answer");
expect(JSON.parse(sibling.win.localStorage.getItem(key))?.words === words,
  "another tab silently moved the earlier draft to the latest revision");
expect(sibling.sent("POST", "/changes/" + input.change + "/decisions/answers").length === 0, "opening the sibling sent an answer");
const reloaded = await openPage(origin, { search: reader.win.location.search, historyState: reader.win.history.state,
  storage: sibling.win.localStorage });
await until(() => reviewAction(reloaded),
  "reloading the same history entry did not offer the new proposal");
expect(reloaded.text("#proposal-update-status") === "", "reloading announced an update that had already arrived");
expect(reloaded.win.location.search === overviewSearch &&
  reloaded.text("main .unsent-answer-words") === words && !reloaded.$("main textarea") &&
  reloaded.text("main h1") === input.question &&
  JSON.parse(reloaded.win.localStorage.getItem(key))?.words === words,
  "reloading Back lost the original proposal's question or unsent answer");
const review = reviewAction(reloaded);
expect(review, "the original entry did not offer an explicit review");
review.click();
await until(() => reloaded.text("main h1") === "Retain undeliverable receipts",
  "Review updated proposal did not open the new proposal");
await until(() => reloaded.text(".unsent-answer-words") === words,
  "reviewing the new proposal hid the answer to the removed question");
expect(reloaded.text('section[aria-label="Saved answer draft"]').includes(input.question) &&
  new URL(reloaded.win.location.href).searchParams.get("revision") !== input.revision,
  "reviewing lost the removed question or stayed on the earlier revision");
const originLink = reloaded.$('section[aria-label="Saved answer draft"] a');
expect(originLink && new URL(originLink.href).searchParams.get("revision") === input.revision &&
  JSON.parse(reloaded.win.localStorage.getItem(key))?.words === words,
  "reviewing detached the unsent answer from its original revision");
expect(reloaded.sent("POST", "/changes/" + input.change + "/decisions/answers").length === 0 &&
  reloaded.sent("POST", "/team/messages").length === 0, "reload or review sent the unsent answer");
reloaded.close();
const otherKey = "highbay." + input.draftScope + ".proposal-answer:" +
  JSON.stringify([input.change, input.revision, "receipt_notice"]);
const otherWords = "Notify the sender after all retries finish. If the mailbox remains unavailable, record the notification in the delivery history.\n\nKeep those records available for the next support review.";
sibling.win.localStorage.setItem(otherKey, JSON.stringify({ choice: "custom", words: otherWords, question: input.otherQuestion }));
const both = await openPage(origin, { search: overviewSearch, historyState: reader.win.history.state, storage: sibling.win.localStorage });
await until(() => reviewAction(both), "the original entry with two drafts did not offer an explicit review");
const paired = both.$$("main section.unsent-answer").map(section => [
  section.querySelector("h2")?.textContent, section.querySelector(".unsent-answer-words")?.textContent,
]);
expect(both.text("main h1") === "Your answer drafts" && paired.length === 2 &&
  paired.some(([question, answer]) => question === input.question && answer === words) &&
  paired.some(([question, answer]) => question === input.otherQuestion && answer === otherWords),
  "the earlier Overview did not keep both questions paired with their own draft");
expect(JSON.parse(both.win.localStorage.getItem(key))?.words === words &&
  JSON.parse(both.win.localStorage.getItem(otherKey))?.words === otherWords &&
  both.sent("POST", "/changes/" + input.change + "/decisions/answers").length === 0 &&
  both.sent("POST", "/team/messages").length === 0, "reading both drafts moved or sent a draft");
both.close();
sibling.close();
const reopened = await openPage(origin, { search, storage: page.win.localStorage });
await until(() => reviewAction(reopened), "reload did not offer the new proposal");
expect(reopened.text("main h1") === input.question && reopened.text("main .unsent-answer-words") === words,
  "reload did not preserve the saved question and its unsent answer");
expect(reopened.win.location.search === search, "reload moved the draft to the new proposal");
reopened.close();
reader.close();
page.close();
`)
}

// TestViewsPageAgreesEarlyWithBuildChoices checks that early agreement saves the
// proposal and the following build request carries the selected worker preferences.
func TestViewsPageAgreesEarlyWithBuildChoices(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{}
	cp := pageControlPlane(t, Options{
		Team: &TeamBinding{Owner: pageOwner, Service: team}, RunsDir: t.TempDir(), BuildCacheDir: t.TempDir(),
		WrittenTestRuns: &WrittenTestRuns{ReportDir: t.TempDir(), Timeout: time.Minute},
	})
	guide := WithPrincipal(t.Context(), Principal{ID: pageOwner, CallerID: "guide", Kind: CallerGuide})
	evaluation := baseStudioSystemEval()
	evaluation.Decisions = nil
	source, err := designSourceFromModuleSnapshot(map[string]string{
		"docs/design/boundary/report.md": "The carrier reports arrivals. This project tracks late arrivals.",
	})
	require.NoError(t, err)
	directory, dev, ino := cp.currentWorkspaceTarget()
	const operationID = "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0"
	provenance := fixtureStoryProvenance(t, cp)
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes = map[storyRefreshKey]*storyRefreshOp{
		{owner: pageOwner, workspaceDir: directory, workspaceDev: dev, workspaceIno: ino}: {
			id: operationID, state: storyRefreshStateSucceeded, evalOutcome: evaluation.Outcome,
			snapshotDigest: "proposal-browser-fixture", systemEval: evaluation, files: decodeFixtureDesign(t, source, "module example.com/arrivals\n"),
			architecture: &savedArchitecture{DesignDigest: strings.Repeat("a", 64)}, madeFrom: provenance,
		},
	}
	cp.storyRefreshMu.Unlock()
	change, err := proposeWithBriefFixture(t, cp, guide, "Track late arrivals.", &genhighbay.ProposeChangePayload{
		ChangeID:         "arrivals",
		StoryRefreshOpID: new(operationID), Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	ps := startPageServer(t, cp)
	runPageScript(t, ps, map[string]any{
		"change": change.ChangeID, "revision": change.RequestRevision,
		"review": fixtureReviewID(t, cp, change.ChangeID, change.RequestRevision),
	}, `
const page = await openPage(origin, { link: input.link });
const workLink = () => page.$$('section[aria-label="Requests and designs"] a').find((row) =>
  new page.win.URL(row.href).searchParams.get("change") === input.change);
const link = await until(workLink, "Work did not list the proposal under review");
expect(!page.$('#highbay-needs-you-toggle'), "the optional waiver appeared in Needs you");
expect(!link.textContent.includes("Ready to review"), "Work implied that the independent review was finished");
link.click();
const focusedProposal = () => page.doc.activeElement === page.$('main[data-view="proposal"] h1') &&
  page.text("main").includes("The carrier reports arrivals.");
await until(focusedProposal, "opening Work did not focus the proposal heading");
expect(new page.win.URLSearchParams(page.win.location.search).get("revision") === input.revision,
  "Work did not open the proposal's exact revision");
page.win.history.back();
const returned = await until(() => workLink() && page.doc.activeElement === workLink() && workLink(),
  "Back did not restore focus to the Work row that opened the proposal");
returned.click();
await until(focusedProposal, "reopening from Work did not focus the proposal heading");
const designDoc = () => page.$$('nav[aria-label="Design studio"] a').find((entry) => entry.textContent === "Design doc");
designDoc().click();
await until(() => page.win.location.search.includes("view=document") && page.$("main[data-layout=inspect]"), "Design doc did not open");
page.win.history.back();
await until(() => designDoc() && page.win.document.activeElement === designDoc(),
  "Back did not restore focus to the Design doc link on the decision");
const early = await until(() => page.$$("main button").find((button) => button.textContent === "Agree without the Skeptic’s review"),
  "the proposal did not offer early agreement");
early.click();
const dialog = () => page.$('#workspace-agree-early[open]');
const wait = await until(() => dialog()?.querySelector('.highbay-modal-footer [data-primary-action="true"]'),
  "the early agreement confirmation did not open");
expect(dialog().textContent.includes("Start the build without the Skeptic’s review?"), "the confirmation did not name the review and the build");
expect(wait.textContent === "Back to proposal", "the default action did not return to the design");
wait.click();
await until(() => !dialog(), "waiting left the dialog open");
expect(page.sent("POST", "/changes/confirm").length === 0, "waiting agreed to the design");
early.click();
const form = await until(dialog, "the early agreement confirmation did not reopen");
const agree = () => page.$$("#workspace-agree-early .highbay-modal-footer button").find((button) => button.textContent === "Start build");
const buildAgents = await until(() => Array.from(form.querySelectorAll("button")).find((button) => button.textContent.trim() === "Build agents"),
  "the Build agents settings did not load");
const catalog = "/team/agent-options";
expect(page.sent("GET", catalog).length === 0, "opening Agreement requested the catalog");
await until(() => !agree().disabled, "Agreement did not become actionable before checking the catalog");
await control(origin, "hold", { key: "GET " + catalog });
buildAgents.click();
const launch = await until(() => page.$('[role=dialog][aria-label="Build agents"]'), "the Build agents settings did not open");
await control(origin, "wait-held", { key: "GET " + catalog });
expect(!agree().disabled, "a pending catalog disabled Agreement");
await control(origin, "release", { key: "GET " + catalog });
expect(!launch.querySelector(".model-permissions input"), "Build agents exposed a shared permission toggle");
const builder = await until(() => launch.querySelector('.model-control-row[aria-label="Builders"] .model-picker button'),
  "the Builder options did not appear after discovery");
builder.click();
const claude = await until(() => page.$('[role="group"][aria-label="Claude Code"] [role="option"]'),
  "the Builder could not choose Claude Code");
claude.click();
buildAgents.click();
await until(() => !agree().disabled, "the browser could not agree on the installed options");
await control(origin, "reply", {
  key: "POST /build/target", status: 409,
  body: { name: "conflict", id: "build-refused", message: "Commit the project work before starting the build.",
    temporary: false, timeout: false, fault: false },
});
agree().click();
const write = await until(() => page.sent("POST", "/changes/confirm")[0], "agreement did not send");
expect(write.body.request_revision === input.revision && write.body.waive_skeptic && write.body.waive_review_id === input.review,
  "agreement did not name the displayed proposal and exact review waiver");
expect(write.body.build_choices === undefined, "agreement sent worker settings before starting a build");
await until(() => write.status === 200, "the server did not save the early agreement");
const confirmed = JSON.parse(write.answer);
const build = await until(() => page.sent("POST", "/build/target")[0], "the browser did not try to start the build");
expect(build.body.agreements.length === 1 && build.body.agreements[0].change_id === input.change &&
  build.body.agreements[0].request_revision === confirmed.request_revision, "the build did not name the returned agreement");
expect(build.body.base.kind === "no_open_build", "the build request did not name the workspace state the user saw");
const choices = build.body.base.choices;
expect(choices?.builder?.client === "claude" && choices.builder.program === "/fixture/claude",
  "the build did not send the Builder's selected executable");
expect(choices.builder.yolo === undefined && choices.test_writer === undefined,
  "the build sent a permission or a role the person never changed");
await until(() => build.status === 409, "the fixture did not refuse the build");
try {
  await until(() => page.$('main[data-view="proposal"]') && page.text("main").includes("Your agreement is saved.") &&
    page.text("main").includes("Commit the project work before starting the build."),
    "a build refusal did not leave the saved early agreement available");
} catch (error) {
  throw new Error(error.message + ". The page shows: " + page.text("main") + " Response: " + build.answer);
}
page.close();
`)
	saved := mustGetChange(t, cp, guide, change.ChangeID)
	assert.Equal(t, StatusConfirmed, saved.Status)
	team.mu.Lock()
	defer team.mu.Unlock()
	assert.Empty(t, team.choices)
}

// TestViewsPageDeclinesOnlyTheWaitingProposal follows the browser back to
// the agreement that was in force before the newer proposal arrived.
func TestViewsPageDeclinesOnlyTheWaitingProposal(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{})
	guide, user := asCaller(pageOwner, CallerGuide), asCaller(pageOwner, CallerUser)
	first := mustPropose(t, cp, guide, "refunds", "Cap refunds", refundAnalysis("Cap refunds"))
	agreed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision,
		Answers: map[string]string{}, Examples: first.Examples,
	})
	require.NoError(t, err)
	newer, err := testchange.OpenedDesignCard(cp.ReviseChange(guide, revisionPayload(
		first.ChangeID, agreed.RequestRevision, "Ask before large refunds", first.Examples[0].ID,
	)))
	require.NoError(t, err)
	require.NotNil(t, newer.ProposedRevision)
	ps := startPageServer(t, cp)
	runPageScript(t, ps, map[string]any{
		"change": first.ChangeID, "revision": newer.ProposedRevision.RequestRevision, "agreed": agreed.RequestRevision,
	}, `
const page = await openPage(origin, { link: input.link });
const row = await until(() => page.$('section[aria-label="Requests and designs"] a[href="/views?change=' + input.change + '&revision=' + input.revision + '"]'),
  "the change was not listed");
row.click();
await until(() => page.text("main h1") === "Ask before large refunds", "the waiting proposal did not open");
const decline = await until(() => page.$$("main button").find((button) => button.textContent === "Decline proposal"),
  "the waiting proposal did not offer a decline action");
decline.click();
const confirmation = await until(() => page.$('#workspace-decline-proposal[open] .highbay-modal-footer button'),
  "the decline confirmation did not open");
expect(page.sent("POST", "/changes/decline").length === 0, "opening the confirmation declined the proposal");
confirmation.click();
const write = await until(() => page.sent("POST", "/changes/decline")[0], "declining did not send");
expect(write.body.request_revision === input.revision, "declining did not name the proposal just shown");
await until(() => page.text("main h1") === "Cap refunds", "the agreement in force did not reopen");
expect(new page.win.URLSearchParams(page.win.location.search).get("revision") === input.agreed,
  "declining did not reopen the exact saved agreement");
page.close();
`)
	current := mustGetChange(t, cp, user, first.ChangeID)
	assert.Nil(t, current.ProposedRevision)
	assert.Equal(t, agreed.RequestRevision, current.RequestRevision)
}

// TestViewsPageKeepsPlaceInProjectChannel keeps the transcript at the reader's
// position and requests a new transcript when the conversation changes. The
// reader saw the first 240 posts at the bottom, so the one that arrives while
// they read earlier posts is the one new post.
func TestViewsPageKeepsPlaceInProjectChannel(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{}
	for seq := 1; seq <= 240; seq++ {
		message := fixtureTeamMessage(fmt.Sprintf("Architect update %d", seq))
		message.ID, message.Seq = fmt.Sprintf("%s:%d", fixtureTeamChannel, seq), seq
		message.Sender, message.SenderRole = "architect", "guide"
		message.IncomingGeneration = new(fixtureChannelGeneration)
		team.conversation.Messages = append(team.conversation.Messages, message)
	}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: team}})
	saveBriefFixture(t, cp, pageOwner, "refunds", "Cap refunds")
	ps := startPageServer(t, cp)
	ps.act("role-started", func() {
		team.mu.Lock()
		defer team.mu.Unlock()
		team.snapshot.Roles = []*genhighbay.TeamRoleState{{
			Handle: "skeptic", Role: "skeptic", HasTerminal: true,
			Availability: "connected", State: "working", Attention: "none", Assignment: "nothing_owed",
		}, {
			Handle: "billing-builder", Role: "builder", ServiceKey: new("billing"), HasTerminal: true,
			Availability: "connected", State: "working", Attention: "none", Assignment: "nothing_owed",
		}}
	})
	ps.act("new-message", func() {
		team.mu.Lock()
		defer team.mu.Unlock()
		message := fixtureTeamMessage("**The refund rule is ready for review.**\n\n" +
			"```text\nrefund limit\n```\n\n" +
			"**Attached files** (read from disk if needed):\n" +
			"- `policy.txt` (text/plain, 12 B) — saved at `/fixture/files/policy.txt`")
		message.ID, message.Seq = fixtureTeamChannel+":241", 241
		message.Sender, message.SenderRole = "skeptic", "skeptic"
		message.IncomingGeneration = new(fixtureChannelGeneration)
		team.conversation.Messages = append(team.conversation.Messages, message)
	})
	runPageScript(t, ps, nil, `
const page = await openPage(origin, { link: input.link });
const agents = await until(() => page.$("#highbay-agents-toggle"),
  "the project channel was unavailable");
expect(page.sent("GET", "/team/conversation").length === 0, "the closed channel loaded its transcript");
const dockTab = (name) => page.$('#highbay-agents [role=tab][aria-controls$="content-' + name + '"]');
const focusedTab = (name) => {
  const tab = dockTab(name);
  return tab && tab === page.doc.activeElement && tab.getAttribute("aria-selected") === "true" && tab;
};
async function openChannel(opener) {
  opener.focus();
  opener.click();
  const activity = await until(() => focusedTab("activity"), "opening Agents did not focus Activity");
  activity.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }));
  await until(() => focusedTab("channel"), "moving from Activity did not focus and select Project channel");
}
await openChannel(agents);
const messages = () => page.$$(".workspace-messages > li");
await until(() => messages().length === 20, "opening a long channel did not start with the latest messages");
expect(messages()[0].textContent.includes("221") && messages().at(-1).textContent.includes("240"), "the latest message window is wrong");
let transcript = page.$(".workspace-transcript");
function measureTranscript(pane) {
  Object.defineProperty(pane, "scrollHeight", { get: () => messages().length * 40 });
  Object.defineProperty(pane, "clientHeight", { value: 200 });
}
measureTranscript(transcript);
await until(() => page.$(".workspace-transcript button"), "the channel omitted earlier messages");
page.$(".workspace-transcript button").click();
await until(() => messages().length === 40, "the earlier messages did not open");
transcript.scrollTop = 160;
transcript.dispatchEvent(new page.win.Event("scroll"));
page.$("#highbay-dock-close").click();
await until(() => !page.$("#highbay-agents"), "the Agents dock did not close");
// The Agents box comes back as a new element when the panel closes.
const reopenedAgents = await until(() => page.$("#highbay-agents-toggle"), "the Agents box did not return");
await openChannel(reopenedAgents);
await until(() => page.$(".workspace-transcript"), "the Project channel did not reopen");
transcript = page.$(".workspace-transcript");
measureTranscript(transcript);
expect(transcript.scrollTop === 160 && messages()[0].textContent.includes("201"), "reopening the dock lost the reader's place");
expect(page.$(".channel-jump button"), "the channel did not offer a way back to the latest message");
expect(!page.$('button[aria-label="Switch terminal"]'), "Project channel keeps terminal switching in Activity");
const conversationReads = () => page.sent("GET", "/team/conversation").length;
const originalReadCount = conversationReads();
await control(origin, "act", { key: "role-started" });
dockTab("activity").focus();
await until(() => dockTab("activity").getAttribute("aria-selected") === "true", "Activity did not open");
const overviewReads = page.sent("GET", "/workspace/overview").length;
dockTab("channel").focus();
await until(() => dockTab("channel").getAttribute("aria-selected") === "true" &&
  page.sent("GET", "/workspace/overview").length > overviewReads &&
  page.sent("GET", "/workspace/overview").at(-1)?.status === 200,
  "Project channel tab did not reopen and settle its refresh");
expect(conversationReads() === originalReadCount, "the unrelated workspace change reread the conversation");
await control(origin, "act", { key: "new-message" });
await until(() => page.$(".channel-jump button")?.textContent === "Jump to latest · 1 new",
  "the channel did not show a new-message control while reading earlier messages");
expect(conversationReads() === originalReadCount + 1, "the new conversation version did not fetch the transcript once");
expect(transcript.scrollTop === 160 && messages()[0].textContent.includes("201"), "the new reply displaced the reader");
page.$(".channel-jump button").click();
await until(() => messages().length === 20 && messages().at(-1).textContent.includes("ready for review"),
  "jumping to the latest message did not restore the short message window");
const latest = messages().at(-1);
expect(latest.querySelector("p strong") && latest.querySelector("pre code").textContent === "refund limit",
  "the message did not render Markdown and code");
expect(latest.querySelector(".channel-attachments").textContent.includes("policy.txt") &&
  !latest.textContent.includes("/fixture/files"), "the channel did not show cleaned attachment metadata");
expect(latest.querySelector(".channel-message-head").textContent.includes("Skeptic"), "the review message did not identify the Skeptic");
latest.querySelector('button[aria-label="Reply to Skeptic"]').click();
await until(() => page.text(".channel-reply-draft").includes("ready for review"), "reply context did not identify the review message");
const picker = page.$(".workspace-channel input[type=file]");
Object.defineProperty(picker, "files", { value: [new page.win.File(["limit"], "rule.txt", { type: "text/plain" })] });
picker.dispatchEvent(new page.win.Event("change", { bubbles: true }));
const earlierReply = messages().at(-2).querySelector('button[aria-label^="Reply to "]');
earlierReply.click();
const send = await until(() => {
  const button = page.$(".workspace-channel button[type=submit]");
  return button && !button.disabled && button.textContent.includes("Send current draft") && button;
}, "the attachment alone did not enable sending the current draft while a switch was offered");
send.click();
await until(() => !page.$(".workspace-channel .brief-files"), "sending the attachment did not clear it from the draft");
page.close();
`)
	team.mu.Lock()
	defer team.mu.Unlock()
	require.NotNil(t, team.sent)
	assert.Empty(t, team.sent.Text)
	require.NotNil(t, team.sent.ReplyTo)
	assert.Equal(t, 241, *team.sent.ReplyTo)
	require.Len(t, team.sent.Attachments, 1)
	assert.Equal(t, "rule.txt", team.sent.Attachments[0].Name)
	assert.Equal(t, []byte("limit"), team.sent.Attachments[0].Data)
}

// TestViewsPageReportsUnreadableWorkspace checks the visible count, the
// readable proposal, and recovery on the same page after a card is repaired.
func TestViewsPageReportsUnreadableWorkspace(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{})
	guide := WithPrincipal(t.Context(), Principal{ID: pageOwner, CallerID: "guide", Kind: CallerGuide})
	first := mustPropose(t, cp, guide, "refunds", "Cap refunds", refundAnalysis("Cap refunds"))
	second := mustPropose(t, cp, guide, "credits", "Record credits", refundAnalysis("Record credits"))
	path := cp.cards.path(second.ChangeID)
	good, err := os.ReadFile(path)
	require.NoError(t, err)
	ps := startPageServer(t, cp)
	ps.act("damage-card", func() {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		assert.NoError(t, os.WriteFile(path, []byte("{"), 0o600))
	})
	ps.act("repair-card", func() {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		assert.NoError(t, os.WriteFile(path, good, 0o600))
	})
	runPageScript(t, ps, map[string]any{
		"readable": first.ChangeID, "revision": first.RequestRevision, "unreadable": second.ChangeID,
	}, `
const page = await openPage(origin, { link: input.link });
const count = () => page.text(".workspace-count");
await until(() => count() === "2", "the bar did not show both proposals");
page.$('#highbay-needs-you-toggle').click();
await until(() => page.$$("#highbay-needs-you-tray .needs-you-tray-list li").length === 2,
  "the displayed requests disagreed with the bar");
await control(origin, "act", { key: "damage-card" });
await until(() => count() === "?" && page.$$("#highbay-needs-you-tray .needs-you-tray-list li").length === 1,
  "the warning replaced readable requests");
expect(page.text("#highbay-needs-you-tray").includes("Cap refunds") &&
  page.text("#highbay-needs-you-tray").includes("Could not read one request."),
  "the workspace omitted a readable proposal or the warning");
page.$('#highbay-needs-you-tray a[href="/views?change=' + input.unreadable + '"]').click();
const damaged = "Highbay can’t read “Record credits”";
const showsNotice = () => page.text("main h1") === damaged && page.text("main [role=alert]") === damaged &&
  page.text("main pre") === "highbay reset" &&
  page.$$("main button").map((button) => button.textContent).join() === "Copy";
await until(showsNotice, "the damaged request did not name the reset as its only step");
await control(origin, "act", { key: "repair-card" });
await until(() => count() === "2" && page.text("main h1") === "Record credits", "repair did not restore the selected change and both requests");
await control(origin, "act", { key: "damage-card" });
await until(showsNotice, "damage under an open design did not show the same notice");
await control(origin, "act", { key: "repair-card" });
await until(() => count() === "2" && page.text("main h1") === "Record credits", "the second repair did not restore the design");
page.$('#highbay-needs-you-toggle').click();
await until(() => page.$('#highbay-needs-you-tray a[href="/views?change=' + input.readable + '&revision=' + input.revision + '"]') &&
  page.$$("#highbay-needs-you-tray .needs-you-tray-list li").length === 2,
  "the workspace lost the other change after repair");
page.close();
`)
}

// TestViewsPageExplainsMissingRequest opens a missing request through the
// browser and checks that recovery uses its own wording for the named error.
func TestViewsPageExplainsMissingRequest(t *testing.T) {
	t.Parallel()
	ps := startPageServer(t, pageControlPlane(t, Options{}))
	runPageScript(t, ps, nil, `
const page = await openPage(origin, { link: input.link, search: "?change=missing-request" });
await until(() => page.text("main h1") === "Could not read the design for this request.",
  "the missing request did not open its recovery view");
const failure = page.requests.find((request) => request.path.endsWith("/changes/briefs/missing-request"));
expect(failure?.status === 404 && JSON.parse(failure.answer).name === "not_found",
  "the server did not return the declared missing-request error");
expect(page.text("main [role=alert]") === "Highbay could not find a saved request at this link.",
  "the recovery view did not explain the missing request");
page.close();
`)
}

// TestViewsPageRecoversFromMissingDesignVersion opens an invalid saved version
// and follows the recovery action to the current proposal.
func TestViewsPageRecoversFromMissingDesignVersion(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: &teamServiceFixture{}}})
	guide := asCaller(pageOwner, CallerGuide)
	card := mustPropose(t, cp, guide, "refunds", "Cap refunds", refundAnalysis("Cap refunds"))
	ps := startPageServer(t, cp)
	runPageScript(t, ps, map[string]any{"change": card.ChangeID, "summary": card.Summary}, `
const search = "?change=" + input.change + "&revision=missing-version&version=saved";
const page = await openPage(origin, { link: input.link, search });
await until(() => page.text("main h1") === "Could not read the design for this request.",
  "the missing version did not open the design recovery view");
const failure = page.requests.find((request) => request.path.endsWith("/studio/snapshot") &&
  new URLSearchParams(request.search).get("request_revision") === "missing-version");
expect(failure?.status === 409 && JSON.parse(failure.answer).name === "conflict",
  "the server did not return the declared missing-version error");
expect(page.text("main [role=alert]") === "This link points to a design version that Highbay could not find.",
  "the recovery view did not explain the missing design version");
const current = page.$$("main button").find((button) => button.textContent === "Open the proposal");
expect(current && !current.disabled, "the missing version had no recovery action");
current.click();
await until(() => page.text("main h1") === input.summary, "the current proposal did not open");
page.close();
`)
}

// TestViewsPagePolicyAllowsOnlyTheServedScript verifies that the CSP allows
// only the script an HTML parser finds in the served page. The other page
// tests run the text openPage cuts from that page, so the opened page must
// hold the same script.
func TestViewsPagePolicyAllowsOnlyTheServedScript(t *testing.T) {
	ps := startPageServer(t, pageControlPlane(t, Options{}))
	runPageScript(t, ps, nil, `
const crypto = require("crypto");
const served = await harness.parsePage(origin);
const opened = await openPage(origin);
const directives = served.headers.get("content-security-policy").split(";").map((d) => d.trim());
const scriptPolicy = directives.filter((d) => d.startsWith("script-src"));
for (const [name, doc] of [["served", served.doc], ["opened", opened.doc]]) {
  const scripts = doc.querySelectorAll("script");
  expect(scripts.length === 1, "the " + name + " page holds " + scripts.length + " scripts");
  const digest = crypto.createHash("sha256").update(scripts[0].textContent, "utf8").digest("base64");
  expect(
    JSON.stringify(scriptPolicy) === JSON.stringify(["script-src 'sha256-" + digest + "'"]),
    "the script policy is not the " + name + " page's script digest alone: " + JSON.stringify(scriptPolicy)
  );
}
opened.close();
`)
}

// TestViewsPageRecoversTheAcceptedBrief closes the tab after the server
// accepts its words and file but before the reply arrives.
func TestViewsPageRecoversTheAcceptedBrief(t *testing.T) {
	t.Parallel()
	ps := startPageServer(t, pageControlPlane(t, Options{}))
	runPageScript(t, ps, nil, `
const first = await openPage(origin, { link: input.link });
const field = await until(() => first.$("textarea[name=brief]"), "cold start did not show the brief field");
expect(first.text("main h1") === "What do you want to build?", "cold start uses the project name");
expect(first.$("[data-brief-form] button[type=submit]").disabled, "an empty brief can be submitted");
first.type(field, "Track parcels as they move between carriers.");
const picker = first.$("input[type=file]");
const file = new first.win.File(["Every parcel has a carrier."], "notes.txt", { type: "text/plain" });
Object.defineProperty(picker, "files", { value: [file] });
picker.dispatchEvent(new first.win.Event("change", { bubbles: true }));
await until(() => first.text(".brief-files").includes("notes.txt"), "the selected file was not shown");
expect(first.beforeUnload(), "the unsent draft can be discarded without a browser warning");

await control(origin, "answer-later", { key: "POST /changes/briefs" });
await until(() => !first.$("[data-brief-form] button[type=submit]").disabled, "installed agent discovery did not enable Start designing");
first.$("[data-brief-form] button[type=submit]").click();
await control(origin, "wait-held", { key: "POST /changes/briefs" });
const writes = first.sent("POST", "/changes/briefs");
expect(writes.length === 1 && writes[0].body.attachments.length === 1, "the browser did not submit the file with the brief");
expect(writes[0].body.architect_choice === undefined && writes[0].body.skeptic_choice === undefined,
  "Start designing saved settings the person never changed");
const savedStorage = {};
const keys = [];
for (let i = 0; i < first.win.localStorage.length; i++) {
  const key = first.win.localStorage.key(i);
  keys.push(key);
  savedStorage[key] = first.win.localStorage.getItem(key);
}
first.close();
await control(origin, "release", { key: "POST /changes/briefs" });
const second = await openPage(origin, { storage: {
  length: keys.length,
  key: (index) => keys[index],
  getItem: (key) => savedStorage[key],
} });
// A fresh link can finish recovering this request while the first read is
// still travelling back to the browser. Hold only that first real response.
const recovery = "/changes/brief-submissions/" + writes[0].body.submission_key;
const send = second.win.fetch;
let release;
second.win.fetch = async (path, init) => {
  const response = await send(path, init);
  if (path === recovery && !release) await new Promise((resolve) => { release = resolve; });
  return response;
};
await until(() => release, "the browser did not check the interrupted request");
second.win.location.hash = "link=" + input.link + "-replacement";
await until(() => second.text("main h1") === "Your request", "the browser did not reopen the accepted brief");
expect(second.text("#highbay-workspace-status") === "Request was already saved.", "recovering the saved request claimed Architect delivery");
expect(second.win.document.activeElement === second.$("main h1"), "recovering an ordinary brief did not focus its heading");
expect(second.sent("POST", "/changes/briefs").length === 0, "reloading submitted another brief");
expect(second.sent("GET", recovery).length === 2, "both recoveries must use the interrupted submission key");
expect(second.text(".brief-original").includes("notes.txt"), "recovery lost the submitted file");
expect(second.win.location.search.startsWith("?change="), "the saved brief has no stable address");
expect(!second.beforeUnload(), "a saved brief still triggers the unsaved warning");
const id = new second.win.URLSearchParams(second.win.location.search).get("change");
const opened = await api(origin, "POST", "/changes/briefs/" + id + "/open", undefined, input.guide);
expect(opened.status === 200, "the Architect could not open the saved brief");
await until(() => second.text("main .stage-subtitle") === "The Architect read this request.", "the brief did not show that the Architect opened it");
expect(second.text("main h1") === "Your request", "the brief heading changed when the Architect opened it");
expect(second.text(".brief-original").includes("Track parcels") && !second.$(".brief-original details"),
  "the Architect read changed the submitted words");

second.$(".workspace-where a").click();
await until(() => second.text(".workspace-rows").includes("Being drafted"), "the project did not show the same brief as Being drafted");
const next = await until(() => second.$("textarea[name=brief]"), "the project did not offer another change");
second.type(next, "Notify the warehouse when a parcel arrives.");
const nextPicker = second.$("[data-brief-form] input[type=file]");
const instructions = new second.win.File(["Confirm delivery."], "arrival.txt", { type: "text/plain" });
Object.defineProperty(nextPicker, "files", { value: [instructions] });
nextPicker.dispatchEvent(new second.win.Event("change", { bubbles: true }));
await until(() => second.text(".brief-files").includes("arrival.txt"), "the new file was not selected");
release();
await until(() => second.sent("GET", recovery)[0].status === 200, "the original saved reply did not arrive");
await new Promise((resolve) => second.win.requestAnimationFrame(() => second.win.requestAnimationFrame(resolve)));
expect(second.$("textarea[name=brief]")?.value === "Notify the warehouse when a parcel arrives." &&
  second.text(".brief-files").includes("arrival.txt") && second.beforeUnload(),
  "the earlier saved reply replaced the new request and its selected file");
// Two tabs start from the same words and file name. Replacing the bytes
// in one must not turn the other tab's save into a conflicting replay.
const sibling = await openPage(origin, { storage: second.win.localStorage });
const siblingPicker = await until(() => sibling.$("[data-brief-form] input[type=file]"), "the sibling did not restore the brief");
Object.defineProperty(siblingPicker, "files", { value: [new sibling.win.File(["Confirm pickup."], "arrival.txt", { type: "text/plain" })] });
siblingPicker.dispatchEvent(new sibling.win.Event("change", { bubbles: true }));
await until(() => !sibling.$("[data-brief-form] button[type=submit]").disabled, "the sibling was not ready to save");
// Sign in while the upload is still on its way to the server. At this
// point a lookup would correctly say the request has not arrived yet.
const upload = "POST /changes/briefs";
await control(origin, "hold", { key: upload });
sibling.$("[data-brief-form] button[type=submit]").click();
await control(origin, "wait-held", { key: upload });
const pending = "/changes/brief-submissions/" + sibling.sent("POST", "/changes/briefs")[0].body.submission_key;
const reads = sibling.sent("GET", "/workspace/overview").length;
sibling.win.location.hash = "link=" + input.link + "-upload";
await until(() => sibling.sent("GET", "/workspace/overview").slice(reads).some((read) => read.status === 200) &&
  sibling.sent("GET", pending).every((read) => read.status === 200), "the replacement session did not refresh");
await control(origin, "release", { key: upload });
// The accepted upload opens the saved request. An upload the server refused
// has its answer recorded, so the checks below name that answer at once.
await until(() => sibling.text("main h1") === "Your request" ||
  sibling.sent("POST", "/changes/briefs").some((write) => write.status !== undefined && write.status !== 201),
  "the accepted upload did not open the saved request");
expect(sibling.sent("POST", "/changes/briefs").length === 1 && sibling.sent("POST", "/changes/briefs")[0].status === 201,
  "the server did not accept exactly one upload");
expect(sibling.text("main h1") === "Your request" && sibling.text(".brief-original").includes("arrival.txt") && !sibling.beforeUnload(),
  "signing in during upload left the accepted request editable or lost its file");
const siblingID = sibling.win.location.search;
sibling.close();
await until(() => !second.$("[data-brief-form] button[type=submit]").disabled, "the later brief did not become ready to send");
// Once the local upload has ended without an answer, checking the saved
// request must still work without sending the attachment again.
second.win.fetch = async (path, init) => {
  const response = await send(path, init);
  if (path !== "/changes/briefs" || init.method !== "POST") return response;
  await response.text();
  throw new Error("Connection lost before the reply");
};
second.$("[data-brief-form] button[type=submit]").click();
const check = await until(() => second.$$("button").find((button) => button.textContent === "Check saved request" && !button.disabled),
  "the original tab could not check an interrupted save");
check.click();
expect(second.sent("POST", "/changes/briefs")[0].status !== 409, "different files reused a sibling's submission key");
await until(() => second.win.location.search !== siblingID && second.win.location.search !== "?change=" + id && second.text("main h1") === "Your request", "the later request did not open a different brief");
expect(second.sent("POST", "/changes/briefs").length === 1, "checking the saved request submitted it again");
second.close();
`)
}

// TestViewsPageKeepsLaunchChoicesDuringDiscovery illustrates the empty host,
// an installation, and a failed refresh while editing the brief's choices.
func TestViewsPageKeepsLaunchChoicesDuringDiscovery(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{installedOptions: func(context.Context) ([]*genhighbay.InstalledAgentOption, error) {
		return []*genhighbay.InstalledAgentOption{}, nil
	}}
	ps := startPageServer(t, pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: team}}))
	ps.act("install-client", func() {
		team.mu.Lock()
		defer team.mu.Unlock()
		team.installedOptions = nil
	})
	runPageScript(t, ps, nil, `
const page = await openPage(origin, { link: input.link });
const catalog = "/team/agent-options";
const brief = await until(() => page.$("textarea[name=brief]"), "the brief did not open");
page.type(brief, "Track parcels.");
const submit = () => page.$("[data-brief-form] button[type=submit]");
const button = (text) => page.$$("button").find((control) => control.textContent.trim() === text);
await until(() => page.text(".model-install").includes("Highbay found no supported coding agents"), "empty discovery was not shown");
expect(submit().disabled, "a missing Architect could start without an installed client");
await control(origin, "act", { key: "install-client" });
button("Check installed agents").click();
await until(() => !submit().disabled, "refresh did not discover the installed agents");
expect(page.sent("GET", catalog).length === 0, "Work requested the catalog before the picker opened");
const designAgents = await until(() => button("Design agents"), "the Design agents settings did not load");
await control(origin, "hold", { key: "GET " + catalog });
designAgents.click();
const dialog = '[role=dialog][aria-label="Design agents"]';
await until(() => page.text(dialog + " .model-discovery-progress").includes("Checking available models"),
  "the open picker did not show its progress");
await control(origin, "wait-held", { key: "GET " + catalog });
expect(!page.$$(dialog + " button").some((control) => control.textContent.trim() === "Checking for agents…"),
  "the picker showed two loading messages");
expect(!submit().disabled, "a pending catalog blocked the Work action");
expect(brief.value === "Track parcels.", "opening the picker changed the draft");
const reopened = await openPage(origin, { storage: page.win.localStorage });
await until(() => reopened.$("[data-brief-form] button[type=submit]")?.disabled === false,
  "reopening Work while discovery was pending blocked the saved draft");
expect(reopened.$("textarea[name=brief]").value === "Track parcels." && reopened.sent("GET", catalog).length === 0,
  "reopening changed the draft or started another catalog read");
reopened.close();
await control(origin, "release", { key: "GET " + catalog });
const architect = () => page.$('[aria-label="Design agents"] [aria-label="Architect"] .model-picker');
const picker = await until(() => architect()?.querySelector("button"), "the Architect’s client picker did not open");
picker.click();
const claude = await until(() => page.$('[role=group][aria-label="Claude Code"] [role=option]'), "Claude Code was not listed");
claude.click();
await until(() => architect()?.textContent.includes("Claude Code"), "the draft did not display the updated client");
await control(origin, "reply", {
  key: "GET /team/agent-options", status: 503,
  body: { name: "team_unavailable", id: "options-503", message: "Discovery failed.", fault: false, temporary: true, timeout: false },
});
button("Check installed agents").click();
await until(() => page.sent("GET", catalog).length === 2, "the picker did not retry discovery");
await until(() => !button("Check installed agents").disabled, "the failed refresh never completed");
expect(architect()?.textContent.includes("Claude Code") && brief.value === "Track parcels.",
  "refresh overwrote the user's draft or client choice");
expect(!submit().disabled, "failed refresh removed the last known installed choices");
page.close();
`)
}

// TestViewsPageWaitsBeforeReadingAFailedListAgain keeps an unsent draft during
// a network failure and re-enables its action after a fresh read.
func TestViewsPageWaitsBeforeReadingAFailedListAgain(t *testing.T) {
	t.Parallel()
	ps := startPageServer(t, pageControlPlane(t, Options{}))
	runPageScript(t, ps, nil, `
const page = await openPage(origin, { link: input.link });
const field = await until(() => page.$("textarea[name=brief]"), "the workspace did not open");
page.type(field, "Track parcels.");
const retry = page.holdTimeout(4000);
await control(origin, "reply", {
  key: "GET /change-updates", status: 500,
  body: { name: "fault", id: "x", message: "The connection failed.", temporary: false, timeout: false, fault: true },
});
const showingReconnect = () => page.$$(".recovery-banner").some((banner) => !banner.hidden && banner.textContent.includes("Reconnecting"));
await until(() => showingReconnect() &&
  page.$("[data-brief-form] button[type=submit]").disabled, "the outage did not disable sending");
expect(field.value === "Track parcels.", "the draft changed during the outage");
const reads = page.sent("GET", "/workspace/overview").length;
await sleep(200);
expect(page.sent("GET", "/workspace/overview").length === reads, "the workspace retried the overview without waiting");
await retry();
await until(() => !showingReconnect() && !page.$("[data-brief-form] button[type=submit]").disabled, "the draft was not enabled after reconnecting");
expect(page.sent("GET", "/workspace/overview").length > reads, "the draft was enabled before reading fresh project state");
expect(field.value === "Track parcels.", "the draft changed during recovery");
expect(page.sent("POST", "/changes/briefs").length === 0, "reconnection submitted the draft");
page.close();
`)
}

// TestViewsPageIdleAddsNothingToDiagnostics keeps a page open across
// several waiting reads, then hides and reopens the tab.
func TestViewsPageIdleAddsNothingToDiagnostics(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	ps := startPageServer(t, pageControlPlane(t, Options{TracerProvider: provider}))
	runPageScript(t, ps, nil, `
const page = await openPage(origin, { link: input.link });
await until(() => page.$("textarea[name=brief]"), "the cold start did not open");
await until(() => page.sent("GET", "/change-updates").length >= 1, "the page did not wait for changes");
const history = async () => {
  const out = await api(origin, "GET", "/traces?status=all&limit=100", undefined, input.guide);
  expect(out.status === 200, "diagnostics could not be read");
  return out.body.spans;
};
const before = await history();
const waits = page.sent("GET", "/change-updates").length;
await until(() => page.sent("GET", "/change-updates").length >= waits + 3, "the idle page stopped waiting");
const after = await history();
const added = after.slice(0, after.length - before.length).map((span) => span.name).sort();
expect(JSON.stringify(added) === JSON.stringify(["highbay.controlplane.list_traces", "highbay.request.list_traces"]),
  "an idle page added diagnostics beyond the history read: " + JSON.stringify(added));
expect(page.sent("GET", "/workspace/overview").length === 1, "an idle page re-read the project");
page.setHidden(true);
const hiddenWaits = page.sent("GET", "/change-updates").length;
await sleep(650);
expect(page.sent("GET", "/change-updates").length === hiddenWaits, "a hidden tab kept polling");
page.setHidden(false);
await until(() => page.sent("GET", "/change-updates").length > hiddenWaits, "showing the tab again did not resume waiting");
page.close();
`)
	exported := map[string]int{}
	for _, span := range exporter.GetSpans() {
		exported[span.Name]++
	}
	assert.GreaterOrEqual(t, exported["highbay.request.wait_for_changes"], 3, "each waiting read keeps its exported request span")
	assert.GreaterOrEqual(t, exported[waitForChangesSpan], 3, "each waiting read keeps its exported domain span")
}

// TestViewsPageStudioDecisionDraftBadgeAndBriefStartupStatus verifies that a
// newly submitted brief with a running Architect withholds Send to Architect
// again during healthy startup, shows saved outcomes in Discover,
// marks only the implemented Studio option In this draft, and explains
// pending_architect blockers on ProposalView.
func TestViewsPageStudioDecisionDraftBadgeAndBriefStartupStatus(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{snapshot: genhighbay.TeamSnapshot{
		ChorusStatus: "connected",
		Roles: []*genhighbay.TeamRoleState{{
			Role:         "guide",
			Availability: "connected",
			Handle:       "guide-1",
			State:        "working",
			Attention:    "none",
			Assignment:   "nothing_owed",
		}},
	}}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: team}})
	guide := WithPrincipal(t.Context(), Principal{ID: pageOwner, CallerID: "guide", Kind: CallerGuide})
	const changeID = "receipts"
	requestWords := "Route delivery receipts." + strings.Repeat(
		"\n\nWarehouse staff can check each carrier, parcel number, arrival window, and any exception.", 30,
	)
	saveBriefFixture(t, cp, pageOwner, changeID, requestWords)

	evaluation := baseStudioSystemEval()
	evaluation.Decisions = []*genhighbay.StudioDecision{{
		Key:     "receipt_channel",
		FlowKey: evaluation.Flows[0].Key,
		Prompt:  "Where should receipts be delivered?",
		Options: []*genhighbay.StudioDecisionOption{
			{
				Label:              "Dashboard inbox",
				NoStructuralChange: true,
				Draft:              false,
				Commitment:         new("Deliver receipts in the dashboard inbox."),
			},
			{
				Label:              "Explore webhook export",
				NoStructuralChange: false,
				Draft:              true,
			},
		},
	}}
	source, err := designSourceFromModuleSnapshot(map[string]string{
		"docs/design/boundary/report.md": "Delivery events arrive internally.",
	})
	require.NoError(t, err)
	directory, dev, ino := cp.currentWorkspaceTarget()
	const operationID = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
	provenance := fixtureStoryProvenance(t, cp)
	cp.storyRefreshMu.Lock()
	cp.storyRefreshes = map[storyRefreshKey]*storyRefreshOp{
		{owner: pageOwner, workspaceDir: directory, workspaceDev: dev, workspaceIno: ino}: {
			id: operationID, state: storyRefreshStateSucceeded, evalOutcome: evaluation.Outcome,
			snapshotDigest: "studio-decision-badge-fixture", systemEval: evaluation,
			files:        decodeFixtureDesign(t, source, "module example.com/receipts\n"),
			architecture: &savedArchitecture{DesignDigest: strings.Repeat("b", 64)}, madeFrom: provenance,
		},
	}
	cp.storyRefreshMu.Unlock()

	ps := startPageServer(t, cp)
	ps.act("open-brief", func() {
		_, readErr := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: changeID})
		assert.NoError(t, readErr)
	})
	ps.act("record-outcomes", func() {
		_, outErr := cp.RecordBriefOutcomes(guide, &genhighbay.RecordBriefOutcomesPayload{
			ChangeID: changeID,
			Direction: &genhighbay.BriefDesignDirection{
				SystemScope: "Receipt delivery service",
				Outcomes:    []string{"Buyers see each delivery receipt."},
			},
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
const page = await openPage(origin, { link: input.link });
const row = await until(() => page.$('a[href="/views?change=' + input.change + '"]'), "the saved brief was not listed");
row.click();
const waitingLabel = "Waiting to open your request";
await until(() => page.text(".brief-original").includes("Route delivery receipts."), "the submitted request did not open");
const discover = await until(() => page.$('.workspace-journey a[aria-current="step"]'), "the submitted request did not open in Discover");
expect(!page.$('main [aria-label="Design stages"]'), "the brief showed a second stage selector with no destinations");
expect(page.text("main h1") === "Your request", "the submitted request did not show its stable heading");
expect(discover.textContent.trim() === "Discover" && page.$$(".workspace-journey a").length === 1,
  "Discover must link to the submitted request while unready stages are plain text");
expect(!page.text("main").includes(waitingLabel), "startup status belongs to the activity panel");
expect(!page.text("main").includes("inspecting the workspace"), "the brief claimed work that had not been observed");
expect(!page.$$("main button").some((btn) => btn.textContent.includes("Send to Architect")),
  "healthy brief startup exposed a premature resend button");
const discoverSearch = new URL(discover.href).search;
const request = await openPage(origin, { storage: page.win.localStorage, search: discoverSearch });
await until(() => request.text("main h1") === "Your request", "the explicit Discover link did not reopen the request");
const canonicalWords = page.$(".brief-original");
const discoverWords = request.$(".brief-original");
expect(discoverWords.textContent === canonicalWords.textContent, "both addresses must show the same long request");
for (const view of [page, request]) {
  expect(view.text(".brief-delivery-status") === "Saved. Waiting to reach the Architect." &&
    view.$(".brief-delivery-status").nextElementSibling === view.$(".brief-original"),
    "the saved status must appear before the submitted words on both addresses");
}
await control(origin, "act", { key: "open-brief" });
for (const [view, original] of [[page, canonicalWords], [request, discoverWords]]) {
  await until(() => view.text(".brief-delivery-status") === "The Architect read this request.",
    "the delivered status did not update where the person began reading");
  expect(view.$(".brief-original") === original, "the first read replaced the submitted words");
}

await control(origin, "act", { key: "record-outcomes" });
await until(() => page.text("main h1") === "What the proposal will cover", "the recorded outcomes did not appear");
expect(!page.$(".brief-activity"), "Discover must not copy live activity into the stage");
const correction = await until(() => request.$('button[aria-label="Request a change to system scope"]'), "the saved direction did not offer Request a change in Discover");
correction.click();
const field = await until(() => request.$(".row-request textarea"), "the saved direction did not open an inline correction");
const words = "Include receipts sent to warehouse operators.";
request.type(field, words);

await control(origin, "act", { key: "propose" });
await until(() => page.text(".ui-question-card h2") === "Where should receipts be delivered?", "the Studio decision did not open inline on the proposal");
await until(() => request.text("main h1") === "What the design covers", "the explicit Discover view did not offer the published design");
expect(request.win.location.search === discoverSearch && request.text(".brief-original").includes("Route delivery receipts.") &&
  request.$(".row-request textarea")?.value === words, "publishing moved Discover away or cleared its unsent correction");
expect(request.$$("main a").some((link) => link.textContent.trim() === "Open design"), "the saved request did not link to its first proposal");
request.close();
const options = page.$$(".ui-question-option");
expect(options[0].textContent.includes("Dashboard inbox") && options[0].textContent.includes("In this draft"),
  "the implemented NoStructuralChange option was missing In this draft");
expect(options[1].textContent.includes("Explore webhook export") && !options[1].textContent.includes("In this draft"),
  "an exploratory DraftOption was falsely labeled In this draft");
const draftPrefix = "highbay." + input.draftScope + ".proposal-answer:";
const previousKey = draftPrefix + JSON.stringify([input.change, "0".repeat(64), "receipt_channel"]);
const previousDraft = JSON.stringify({ choice: "custom", words: "Earlier notes." });
page.win.localStorage.setItem(previousKey, previousDraft);

const picks = page.$$(".ui-question-pick");
picks[0].focus();
picks[0].dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }));
expect(page.win.document.activeElement === picks[1], "ArrowDown did not move choice focus");
expect(page.requests.every(({ method, path }) => method !== "POST" || !path.includes("/decisions/")),
  "moving focus submitted a choice");
picks[1].click();
await until(() => page.text(".answer-receipt").includes("Explore webhook export"),
  "one click did not replace the question with its saved answer");
const receipt = page.$(".answer-receipt").dataset.answerUpdate;
expect(receipt && !page.$("[data-activity-update='" + receipt + "']"),
  "the exact saved answer also appeared in Activity");
const submissions = page.requests.filter(({ method, path }) => method === "POST" && path.includes("/decisions/"));
expect(submissions.length === 1 && submissions[0].path.endsWith("/decisions/answers"),
  "a single answer must use the same endpoint as multiple answers");
const submitted = submissions[0].body;
expect(submitted.answers?.length === 1 && submitted.answers[0].decision_key === "receipt_channel" &&
  submitted.answers[0].answer.type === "selected_option" && submitted.answers[0].answer.value === "Explore webhook export",
  "the one-item request did not include the chosen option");
const acceptedKey = draftPrefix + JSON.stringify([input.change, submitted.request_revision, "receipt_channel"]);
expect(page.win.localStorage.getItem(acceptedKey) === null &&
  page.win.localStorage.getItem(previousKey) === previousDraft,
  "submitting cleared the wrong revision's draft");

expect(!page.text("main").includes("pending_architect") && !page.text("main").includes("receipt_delivery"),
  "proposal view leaked internal decision status code or key");
const receiptURL = page.win.location.search;
const reopened = await openPage(origin, { search: receiptURL, storage: page.win.localStorage });
page.close();
await until(() => reopened.text(".answer-receipt").includes("Explore webhook export"),
  "opening the receipt again lost the accepted answer");
expect(reopened.$(".answer-receipt").dataset.answerUpdate === receipt, "the receipt reopened a different update");
reopened.close();
`)
}

// TestViewsPageYouCalloutChannelAutocompleteAndInlineRowRequest proves:
//  1. Open person questions surface in the anchored Needs you tray
//     without injecting an in-flow banner or LiveTeamCard above Proposal reading;
//  2. Respond sends a reply to the saved question's original Project channel post.
//     Dismiss closes the question without posting and Activity keeps its unsent draft.
//  3. Clicking a Proposal flow's edit pen opens an inline .row-request box
//     beneath that flow lane (submitting on Cmd/Ctrl+Enter) rather than a modal;
//  4. Opening Project channel on a fresh composer sends manual @Skeptic with
//     to:"team", and replying to a departed Builder's channel post sends
//     to:"team" plus reply_to with @mention autocomplete.
func TestViewsPageYouCalloutChannelAutocompleteAndInlineRowRequest(t *testing.T) {
	t.Parallel()
	const repairHandle = "repair-0123456789abcdef12345678"
	const cleanupHandle = "cleanup-0123456789abcdef12345678"
	const builderHandle = "builder-1-0123456789ab"
	messages := []*genhighbay.TeamMessage{
		{
			ID:         fixtureTeamChannel + ":1",
			Seq:        1,
			Sender:     "builder-departed",
			SenderRole: "builder",
			Target:     fixtureTeamChannel,
			Text:       "Finished the initial schema migration slice.",
			Mentions:   []*genhighbay.TeamMessageMention{},
			Recipient:  genhighbay.NewMessageRecipientNone(&genhighbay.NoRecipient{}),
			SentAtMs:   1_700_000_000_000,
		},
		{
			ID:         fixtureTeamChannel + ":2",
			Seq:        2,
			Sender:     "guide-1",
			SenderRole: "guide",
			Target:     fixtureTeamChannel,
			Text:       "Drafted **checkout rollback** flows and C4 boundaries.\n\nThe responder sees the approval step.",
			Mentions:   []*genhighbay.TeamMessageMention{},
			Recipient:  genhighbay.NewMessageRecipientNone(&genhighbay.NoRecipient{}),
			SentAtMs:   1_700_000_001_000,
		},
		{
			ID:         fixtureTeamChannel + ":3",
			Seq:        3,
			Sender:     "skeptic-1",
			SenderRole: "skeptic",
			Target:     fixtureTeamChannel,
			Text:       "Should **Sev-1 canary** rollbacks require responder sign-off?\n\n- Option A: always require on-call approval.\n- Option B: auto-rollback canaries under 5 minutes.",
			Mentions:   []*genhighbay.TeamMessageMention{},
			Recipient:  genhighbay.NewMessageRecipientNone(&genhighbay.NoRecipient{}),
			SentAtMs:   1_700_000_002_000,
		},
	}
	team := &teamServiceFixture{
		snapshot: genhighbay.TeamSnapshot{
			ChorusStatus:   "connected",
			RecentMessages: messages,
			Roles: []*genhighbay.TeamRoleState{
				{Role: "guide", Handle: "guide-1", Availability: "running", State: "working", Attention: "none", Assignment: "nothing_owed", HasTerminal: true, TerminalManaged: true},
				{Role: "skeptic", Handle: "skeptic-1", Availability: "running", State: "waiting", Attention: "none", Assignment: "nothing_owed", HasTerminal: true, TerminalManaged: true},
				{Role: "builder", Handle: builderHandle, ServiceKey: new("intake"), Availability: "running", State: "waiting", Attention: "none", Assignment: "nothing_owed", HasTerminal: true, TerminalManaged: true},
				{Role: "builder", Handle: "builder-correlator", ServiceKey: new("correlator"), Availability: "running", State: "waiting", Attention: "none", Assignment: "nothing_owed", HasTerminal: true, TerminalManaged: true},
				{Role: "test_repair", Handle: repairHandle, Availability: "running", State: "waiting", Attention: "none", Assignment: "nothing_owed", HasTerminal: true, TerminalManaged: true},
				{Role: "legacy_cleanup", Handle: cleanupHandle, Availability: "running", State: "waiting", Attention: "none", Assignment: "nothing_owed", HasTerminal: true, TerminalManaged: true},
			},
		},
		personQuestions: []*genhighbay.PersonQuestionRequest{{
			QuestionID: "q-skeptic-1",
			Context:    "The first deploy uses **two regions**.\n\nOn-call owns the rollback in both regions.",
			Role:       "skeptic",
			Handle:     "skeptic-1",
			Subject:    &genhighbay.PersonQuestionSubject{Subject: genhighbay.NewQuestionSubjectProject(&genhighbay.ProjectSubject{})},
			Question:   "Should Sev-1 canary rollbacks require responder sign-off?\n\n- Option A: always require on-call approval.\n- Option B: auto-rollback canaries under 5 minutes.",
			AskedAt:    "2026-01-01T00:00:00Z",
			Message: &genhighbay.TeamMessageRef{
				Channel:  fixtureTeamChannel,
				Seq:      3,
				SentAtMs: 1_700_000_002_000,
			},
		}},
		conversation: genhighbay.TeamConversation{
			ChorusStatus: "connected",
			Messages:     messages,
		},
	}
	nextSeq := len(messages) + 1
	team.send = func(_ context.Context, p *genhighbay.SendTeamMessagePayload) (*genhighbay.TeamMessage, error) {
		team.mu.Lock()
		defer team.mu.Unlock()
		message := fixtureTeamMessage(p.Text)
		message.ID, message.Seq, message.ReplyTo = fmt.Sprintf("%s:%d", fixtureTeamChannel, nextSeq), nextSeq, p.ReplyTo
		nextSeq++
		return message, nil
	}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: team}})
	guide := asCaller(pageOwner, CallerGuide)
	design := baseStudioSystemEval()
	design.Decisions = nil
	flowTitle := design.Flows[0].Title
	op := seedStudioRefreshOp(t, cp, pageOwner, strings.Repeat("c", 32), "callout-ux", design)
	card, err := proposeWithBriefFixture(t, cp, guide, "Require responder confirmation before production rollback.", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-callout-ux",
		StoryRefreshOpID: &op,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)
	ps := startPageServer(t, cp)

	runPageScript(t, ps, map[string]any{
		"change":    card.ChangeID,
		"revision":  card.RequestRevision,
		"flowTitle": flowTitle,
		"flowKey":   design.Flows[0].Key,
		"channel":   fixtureTeamChannel,
	}, `
const page = await openPage(origin, {
  link: input.link,
  search: "?change=" + input.change + "&revision=" + input.revision,
});
const needsBtn = await until(() => page.$("#highbay-needs-you-toggle"), "Needs you toggle did not appear");
expect(page.$(".agent-you-callout") === null && page.$(".live-team-card") === null,
  "Proposal surface must not inject in-flow AgentMessageCallout or duplicate LiveTeamCard");
expect(page.$("#highbay-agents-toggle .activity-panel-dot")?.dataset.beacon === "attention",
  "the Agents box did not show its attention indicator");

// Open anchored Needs you tray directly over the active Proposal.
needsBtn.click();
const tray = await until(() => page.$("#highbay-needs-you-tray"), "anchored Needs you tray did not open");
expect(page.text("main h1").length > 0, "opening Needs you tray wiped out the active Proposal");
expect(tray.textContent.includes("Skeptic") && tray.textContent.includes("Should Sev-1 canary"),
  "Needs you tray did not display the Skeptic's question");
expect(tray.querySelector(".needs-you-tray-summary").textContent.includes("Sev-1 canary rollbacks require responder sign-off"),
  "Needs you must preview the question");
expect(!tray.textContent.includes("@You") && !tray.textContent.includes("Got it") && !tray.textContent.includes("Show full message"),
  "Needs you tray leaked @You, ambiguous Got it copy, or inline Show full message toggle");
const readBtn = Array.from(tray.querySelectorAll("button")).find((btn) => btn.textContent.trim() === "Read message");
expect(readBtn !== undefined, "multi-line Skeptic question had no labeled Read message action in Needs you tray");
readBtn.click();
await until(() => page.$("#highbay-needs-you-tray") === null, "Read message did not close Needs you tray");
await until(() => page.text(".workspace-messages").includes("Option A: always require on-call approval."),
  "Read message did not open Project channel to the full Skeptic question");
expect(page.sent("POST", "/team/messages").length === 0, "Read message must not send a chat message");
page.$("#highbay-dock-close").click();
await until(() => page.$(".workspace-channel") === null, "closing Project channel dock did not return to unobstructed Proposal");

const request = await until(() => page.$$("main button").find((button) => button.textContent.trim() === "Read your request"),
  "the Proposal did not offer its submitted request");
request.click();
await until(() => page.$(".dp h2")?.textContent === "Your request" && page.text(".dp").includes("Require responder confirmation before production rollback."),
  "the submitted request pane did not open with the original request");
expect(page.$("dialog[open]") === null, "the submitted request opened as a modal dialog instead of a pane");
page.$(".dp").querySelector('button[aria-label="Back to the diagram"]').click();
await until(() => page.$(".dp") === null, "closing the submitted request pane did not return to the diagram");

// Inline row-request correction on a Proposal flow lane (no #workspace-design-note modal).
const flowLaneRequest = await until(() => page.$('.overview-lane button[aria-label="Request a change to ' + input.flowTitle + '"]'),
  "the Proposal flow lane did not offer Request a change");
flowLaneRequest.click();
const inlineBox = await until(() => page.$(".overview-lane .row-request textarea"),
  "Request a change on the flow lane did not open an inline .row-request box");
expect(!page.$("#workspace-design-note[open]"), "flow correction opened the old center modal instead of inline RowRequest");
page.type(inlineBox, "Also log the responder ID on denial.");
const refreshes = page.sent("GET", "/workspace/overview").length;
const sendCorrection = () => page.$('.overview-lane .row-request button[type="submit"]');
const correctionSends = () => page.sent("POST", "/changes/" + input.change + "/design-change-requests");
const pressCmdEnter = () => inlineBox.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true }));
// The new sign-in reconnects until the selected proposal is read again.
const selectedRead = "GET /changes/" + input.change;
await control(origin, "hold", { key: selectedRead });
page.win.location.hash = "link=" + input.link + "-note";
await control(origin, "wait-held", { key: selectedRead });
await until(() => page.sent("POST", "/project/browser-session")[1]?.status === 201 &&
  sendCorrection()?.getAttribute("aria-disabled") === "true", "the new link did not keep the correction waiting while reconnecting");
pressCmdEnter();
await new Promise((resolve) => page.win.requestAnimationFrame(() => page.win.requestAnimationFrame(resolve)));
expect(correctionSends().length === 0 && page.$(".overview-lane .row-request textarea") === inlineBox &&
  inlineBox.value === "Also log the responder ID on denial.", "Cmd+Enter sent or changed the correction while reconnecting");
await control(origin, "release", { key: selectedRead });
await until(() => page.sent("GET", "/workspace/overview").slice(refreshes).some(({ status }) => status === 200) &&
  sendCorrection()?.disabled === false && sendCorrection().getAttribute("aria-disabled") !== "true",
  "the new link did not reopen the correction");
expect(page.$(".overview-lane .row-request textarea") === inlineBox && inlineBox.value === "Also log the responder ID on denial." &&
  correctionSends().length === 0 && page.sent("POST", "/team/messages").length === 0,
  "signing back in replaced or sent the correction");
pressCmdEnter();
const flowRequest = await until(() => correctionSends().find(({ status }) => status === 202),
  "Cmd+Enter did not submit the inline flow request");
expect(correctionSends().length === 1, "one Cmd+Enter sent the inline flow request more than once");
expect(flowRequest.body.request_revision === input.revision && flowRequest.body.subject.target.kind === "flow" &&
  flowRequest.body.subject.target.flow_key === input.flowKey && flowRequest.body.text === "Also log the responder ID on denial.",
  "the inline request lost its revision, flow or words");
expect(page.sent("POST", "/team/messages").length === 0, "the inline request also posted a Project channel message");

// 1. Fresh composer first send: manual typed @Skeptic (without autocomplete) sends to:"team"
//    so the server routes only to Skeptic without waking the Architect.
page.$("#highbay-agents-toggle").click();
const projectChannel = await until(() => page.$('#highbay-agents [role=tab][aria-controls$="content-channel"]'),
  "Agents did not reveal the Project channel tab");
projectChannel.focus();
const composer = await until(() => page.$(".workspace-channel textarea"),
  "Project channel did not open the composer");
expect(page.text('.channel-recipient-select [role="combobox"]') === "Notify automatically",
  "the fresh composer did not offer the default notification choice");
page.type(composer, "@Skeptic double-check the error rate");
composer.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true }));
const freshReq = await until(() => page.sent("POST", "/team/messages")[0], "fresh composer manual @Skeptic message did not send");
expect(freshReq.body.to === "team" && freshReq.body.reply_to === undefined &&
  freshReq.body.text === "@Skeptic double-check the error rate",
  "fresh composer manual mention must send to:team so the server owns default routing");
await until(() => composer.value === "", "fresh composer did not clear after send");

// 2. Replying to a departed Builder quotes the retained post, sends to:"team"
//    with reply_to:1, and allows @mention autocomplete.
const builderReplyQuote = "“Finished the initial schema migration slice.”";
const replyParentButton = ".channel-reply-message button";
const departedReply = await until(() => page.$('[id="channel-message-' + input.channel + ':1"] button[aria-label="Reply to Builder"]'),
  "departed Builder channel message did not expose Reply");
departedReply.click();
await until(() => page.text(".channel-reply-draft " + replyParentButton) === builderReplyQuote,
  "the reply banner did not quote the departed Builder's post");
expect(page.text('.channel-recipient-select [role="combobox"]') === "Notify automatically",
  "reply to a departed Builder did not keep the default notification choice");
page.type(composer, "Following up @ar");
composer.selectionStart = composer.value.length;
composer.selectionEnd = composer.value.length;
composer.dispatchEvent(new page.win.Event("select", { bubbles: true }));
const listbox = await until(() => page.$(".channel-mention-menu"), "typing @ar did not open the @mention autocomplete menu");
expect(listbox.textContent.includes("@Architect"), "autocomplete did not match @Architect");
composer.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
await until(() => composer.value === "Following up @Architect ", "pressing Enter did not insert @Architect");
page.type(composer, "Following up @Architect on that migration.");
const mentionWorker = async (query, token) => {
  page.type(composer, composer.value.trimEnd() + " " + query);
  composer.selectionStart = composer.value.length;
  composer.selectionEnd = composer.value.length;
  composer.dispatchEvent(new page.win.Event("select", { bubbles: true }));
  await until(() => page.$(".channel-mention-menu"), "autocomplete did not offer the worker for " + query);
  composer.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
  await until(() => composer.value.endsWith(token + " "), "autocomplete did not insert " + token);
};
await mentionWorker("@test", "@Test repair");
await mentionWorker("@legacy", "@Legacy cleanup");
await mentionWorker("@intake", "@Builder · intake");
const addressedReply = "Following up @Architect on that migration. @Test repair @Legacy cleanup @Builder · intake ";
expect(composer.value === addressedReply, "the mentions replaced words or exposed a handle");
composer.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true }));
const departedReq = await until(() => page.sent("POST", "/team/messages")[1], "departed Builder reply did not send");
expect(departedReq.body.to === "team" && departedReq.body.reply_to === 1 && departedReq.body.service_key === undefined &&
  departedReq.body.text === addressedReply,
  "channel reply must keep the reply and all addressed workers without picking a different recipient");
await until(() => composer.value === "", "composer did not clear after departed Builder reply");

// 3. Close dock, open Needs you tray, and Respond to the exact question post.
//    and verify silent Dismiss via the server-owned endpoint posts zero messages.
page.$("#highbay-dock-close").click();
await until(() => page.$(".workspace-channel textarea") === null, "Agents dock did not close");
page.$("#highbay-needs-you-toggle").click();
const trayForReply = await until(() => page.$("#highbay-needs-you-tray"), "Needs you tray did not reopen");
expect(trayForReply.querySelector(".needs-you-tray-summary").textContent.includes("Option A: always require on-call approval."),
  "Needs you tray must show the typed question with its options, unchanged by loading Project channel");
const replyBtn = Array.from(trayForReply.querySelectorAll("button")).find((btn) => btn.textContent.trim() === "Respond");
expect(replyBtn !== undefined, "Needs you tray message item had no Respond button");
replyBtn.click();
const respondPane = '[data-response-kind="question"]';
const replyComposer = await until(() => page.$(respondPane + " textarea"),
  "Needs you did not open the Skeptic's question in Respond");
expect(page.win.document.activeElement === replyComposer,
  "focus did not move to the exact question's reply field");
expect(page.$(respondPane + " .channel-body strong").textContent === "two regions",
  "Respond did not show the complete saved Markdown context");
expect(page.text(respondPane).includes("On-call owns the rollback in both regions."),
  "Respond hid the second context paragraph");
page.type(replyComposer, "Always require responder approval.");
replyComposer.focus();
replyComposer.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true }));
const replyReq = await until(() => page.sent("POST", "/team/messages")[2], "Cmd+Enter did not submit the Skeptic reply");
expect(replyReq.body.to === "team" && replyReq.body.reply_to === 3 &&
  replyReq.body.text === "Always require responder approval.",
  "Respond did not preserve to:team and reply_to=3");
await until(() => page.text(".response-confirmation")?.includes("Sent to Skeptic"),
  "submitting the reply did not confirm it");
page.$("[data-detail-pane] .dp-close").click();

// 4. Silent Dismiss preserves a draft when a question leaves the list.
const messagesBeforeDismiss = page.sent("POST", "/team/messages").length;
page.$("#highbay-needs-you-toggle").click();
const nextReply = await until(() => page.$$('#highbay-needs-you-tray button').find(btn => btn.textContent.trim() === "Respond"),
  "the unchanged fixture question was unavailable for a second draft");
nextReply.click();
const nextDraft = await until(() => page.$(respondPane + " textarea"), "the reply field did not reopen");
const unsentWords = "Keep the rollback window.\n\nNotify the responder before retrying.";
page.type(nextDraft, unsentWords);
page.$("#highbay-needs-you-toggle").click();
const trayForDismiss = await until(() => page.$("#highbay-needs-you-tray"), "Needs you tray did not open for dismiss");
const dismissBtn = trayForDismiss.querySelector('button[aria-label="Dismiss from Needs you"]');
expect(dismissBtn !== null, "Needs you tray question item had no Dismiss button");
dismissBtn.click();
await until(() => page.sent("POST", "/team/questions/q-skeptic-1/dismiss")[0],
  "clicking Dismiss did not call POST /team/questions/q-skeptic-1/dismiss");
expect(page.sent("POST", "/team/messages").length === messagesBeforeDismiss,
  "silent Dismiss must never post a message to Chorus");
await until(() => page.text(".response-confirmation")?.includes("This question is no longer open"),
  "Respond did not show that the question closed");
expect(nextDraft.readOnly && page.$(respondPane + ' button[type="submit"]').disabled,
  "Respond still accepted input for the closed question");
page.$("[data-detail-pane] .dp-close").click();
page.$("#highbay-agents-toggle").click();
const unsent = await until(() => page.$("[data-activity-unsent]"), "dismissing the question hid the unsent reply");
expect(unsent.querySelector(".activity-panel-unsent-words")?.textContent === unsentWords,
  "the closed question did not keep the exact unsent words");
const reload = await openPage(origin, { search: page.win.location.search, storage: page.win.localStorage });
await until(() => reload.$("#highbay-agents-toggle") || reload.$('#highbay-agents[data-state="open"]'),
  "the workspace did not reload");
if (reload.$("#highbay-agents")?.dataset.state !== "open") reload.$("#highbay-agents-toggle").click();
const restored = await until(() => reload.$("[data-activity-unsent]"), "Activity lost the draft after reloading without a selected role");
expect(!reload.$(".activity-panel-selected") &&
  restored.querySelector(".activity-panel-unsent-words")?.textContent === unsentWords,
  "reloading chose a new destination or changed the draft words");
Array.from(restored.querySelectorAll("button")).find(btn => btn.textContent.trim() === "Discard draft").click();
await until(() => !reload.$("[data-activity-unsent]"), "the discarded reply still appears in Activity");
expect(reload.sent("POST", "/team/messages").length === 0, "discarding an unsent reply posted to the team");
reload.close();

// Quick message restores the channel draft and lets the person cancel its reply.
const channelTab = await until(() => page.$$('#highbay-agents [role="tab"]').find(el =>
  el.textContent.trim() === "Project channel"), "Project channel tab was unavailable after answering");
channelTab.dispatchEvent(new page.win.MouseEvent("mousedown", { button: 0, bubbles: true }));
const replyAgain = await until(() => page.$('[id="channel-message-' + input.channel + ':1"] button[aria-label="Reply to Builder"]'),
  "the departed Builder reply action did not reappear");
replyAgain.click();
await until(() => page.text(".channel-reply-draft " + replyParentButton) === builderReplyQuote,
  "reopening the channel reply did not quote the same post");
const recipientPicker = page.$('.channel-recipient-select [role="combobox"]');
recipientPicker.focus();
recipientPicker.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
const selectSkeptic = await until(() => page.$$('[role="option"]').find(el => el.textContent.startsWith("Notify Skeptic")),
  "the explicit Skeptic recipient did not appear");
selectSkeptic.focus();
selectSkeptic.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
await until(() => recipientPicker.textContent === "Notify Skeptic", "the recipient picker did not select Skeptic");
page.type(page.$(".workspace-channel textarea"), "Keep these words.");
page.$("#highbay-dock-close").click();
await until(() => page.$(".workspace-channel") === null, "the channel dock did not close");
page.win.document.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "j", metaKey: true, bubbles: true }));
const quickReply = await until(() => page.$(".quick-message-popover .channel-reply-draft"), "Quick message lost the reply context");
expect(quickReply.querySelector(replyParentButton)?.textContent === builderReplyQuote,
  "Quick message did not quote the same post");
const quickComposer = page.$(".quick-message-popover textarea");
expect(quickComposer.value === "Keep these words.", "Quick message did not restore the shared draft");
const cancelReply = Array.from(quickReply.querySelectorAll("button")).find(button => button.textContent === "Cancel reply");
expect(cancelReply, "Quick message did not offer Cancel reply");
cancelReply.click();
await until(() => page.$(".quick-message-popover .channel-reply-draft") === null, "Quick message did not cancel the reply");
expect(quickComposer.value === "Keep these words." && page.text('.quick-message-popover [role="combobox"]') === "Notify Skeptic" &&
  page.sent("POST", "/team/messages").length === messagesBeforeDismiss,
  "canceling the reply changed the words or recipient, or sent the draft");
page.close();
`)
}

// TestViewsPageDecisionStepperArrowsRespectOpenPreviewDialog checks that
// moving within the phone preview leaves the question and answer untouched.
// On a wide page it also checks that another option opens in a new diagram, so
// a box dragged for one option does not shape the next.
func TestViewsPageDecisionStepperArrowsRespectOpenPreviewDialog(t *testing.T) {
	t.Parallel()

	cp := pageControlPlane(t, Options{})
	guide := WithPrincipal(t.Context(), Principal{ID: pageOwner, CallerID: "guide-1", Kind: CallerGuide})
	eval := baseStudioSystemEval()
	eval.ModelJSON = `{
		"name":"Incident Platform",
		"model":{"softwareSystems":[{"id":"sys-1","key":"incidents","name":"Incident Platform","containers":[
			{"id":"c-intake","key":"intake","name":"Intake"},
			{"id":"c-commander","key":"commander","name":"Commander"}
		]}]},
		"views":{"containerViews":[{"key":"services","softwareSystemId":"sys-1","elements":[{"id":"c-intake"},{"id":"c-commander"}],"relationships":[]}]}
	}`
	eval.Decisions[1].Options[1].Deltas = []*genhighbay.StudioProposedDelta{
		{Op: "adds_container", Target: "key_vault", ContainerKind: new("store")},
	}
	opID := seedStudioRefreshOp(t, cp, pageOwner, "41111111111111111111111111111111", "stepper-arrows-v1", eval)
	card, err := proposeWithBriefFixture(t, cp, guide, "Verify stepper arrow shortcut scoping", &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-stepper-arrows",
		StoryRefreshOpID: &opID,
		Analysis:         studioCP1Analysis(),
	})
	require.NoError(t, err)

	ps := startPageServer(t, cp)
	runPageScript(t, ps, map[string]any{"change": card.ChangeID, "revision": card.RequestRevision}, `
const page = await openPage(origin, {
  link: input.link, search: "?change=" + input.change + "&revision=" + input.revision + "&decision=rollback_gate", narrow: true,
});
await until(() => page.text(".ui-question-card h2") === "Where should confirmed rollback audit records be stored?",
  "the addressed question did not open");
const preview = await until(() => page.$(".ui-question-option button[aria-expanded]"),
  "option delta did not expose See what changes");
preview.click();

const dialog = await until(() => page.$("#workspace-decision-preview[open]"),
  "See what changes did not open the narrow-viewport dialog");
const close = await until(() => Array.from(dialog.querySelectorAll("button")).find((btn) =>
  btn.textContent.trim() === "Close"), "preview did not render Close");
close.focus();
close.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true, cancelable: true }));
expect(page.$("#workspace-decision-preview[open]") !== null, "ArrowLeft closed the preview");
expect(page.text(".ui-question-card h2") === "Where should confirmed rollback audit records be stored?",
  "ArrowLeft changed the question behind the preview");
close.click();
await until(() => page.$("#workspace-decision-preview[open]") === null, "Close did not close the preview");
await until(() => page.win.document.activeElement === preview, "the preview did not restore trigger focus");
expect(page.requests.every(({ method, path }) => method !== "POST" || !path.includes("/decisions/")),
  "preview and arrow movement must not send an answer");

const wide = await openPage(origin, { search: page.win.location.search, storage: page.win.localStorage });
page.close();
const previews = await until(() => {
  const found = wide.$$(".ui-question-option button[aria-expanded]");
  return found.length === 2 && found;
}, "the wide page did not offer a preview for each option");
previews[0].click();
const first = await until(() => wide.$(".decision-preview-body .mdl-viewer"), "the first preview did not open");
const fullArchHref = wide.$(".decision-preview-body a[href*='view=architecture']")?.getAttribute("href") || "";
expect(fullArchHref.includes("diagram=services") && !fullArchHref.includes("highbay-option-"),
  "Open Architecture must point to a real Architecture view, not a preview-only option key: " + fullArchHref);
await until(() => wide.win.document.activeElement?.textContent.trim() === "Back to flow", "opening the preview did not focus Back to flow");
wide.type(wide.$(".ui-question-card textarea"), "Ask the security team.");
await until(() => wide.$(".ui-question-card textarea").value === "Ask the security team.", "the draft was not kept");
expect(wide.$(".decision-preview-body .mdl-viewer") === first, "drafting an answer replaced the open diagram");
previews[1].focus();
previews[1].click();
await until(() => wide.text(".decision-rail-head .overview-status").includes("Two-person hardware key quorum"),
  "the second preview did not open");
expect(!first.isConnected && wide.$(".decision-preview-body .mdl-viewer") !== null,
  "the second option was drawn in the first option's diagram");
await new Promise((done) => wide.win.requestAnimationFrame(() => wide.win.requestAnimationFrame(done)));
expect(wide.win.document.activeElement === previews[1], "switching the preview moved keyboard focus");
expect(wide.$(".ui-question-card textarea").value === "Ask the security team.", "switching the preview lost the draft");
wide.close();
`)
}
