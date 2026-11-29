// This file drives the 3-surface Highbay Studio page (/views) through the
// requests it sends to the real generated HTTP API: Moment-0 welcome and
// initialization progress, the 5-column Kanban board and priority queue, the
// continuous Change Workspace (Questions, Journeys, Examples, pre-Agree C4
// Architecture, Agree, Verification results, Approve & Merge), the Architect
// conversation rail, and zero-noise idle waiting reads.
package controlplane

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// viewsPageScriptHelpers defines shared JavaScript helpers for driving the
// generated HTTP API as the Architect ("guide") and checking accessible buttons.
const viewsPageScriptHelpers = `
function analysis(summary, outcome, extra = {}) {
  return {
    summary,
    ambiguities: [
      {
        question: "Does the $50 limit include tax?",
        options: ["subtotal_only", "total_with_tax"],
        draft_option: "subtotal_only",
      },
    ],
    examples: [
      {
        scenario: "Refund under $50",
        input_summary: "$40 subtotal",
        expected_outcome: outcome,
        verification_kind: "deterministic",
      },
    ],
    preserved_behaviors: [],
    ...extra,
  };
}
async function propose(changeId, summary, outcome, extra = {}) {
  const out = await api(
    origin,
    "POST",
    "/changes/propose",
    { change_id: changeId, prompt: summary, analysis: analysis(summary, outcome, extra) },
    input.guide
  );
  expect(out.status === 200, "guide could not propose " + changeId + ": " + JSON.stringify(out));
  return out.body;
}
async function revise(card, summary, outcome, extra = {}) {
  const out = await api(
    origin,
    "POST",
    "/changes/revise",
    {
      change_id: card.change_id,
      request_revision: card.request_revision,
      prompt: summary,
      revision_note: "Updated threshold and refund routing.",
      analysis: {
        ...analysis(summary, outcome, extra),
        examples: card.examples.map((ex, idx) => ({
          prior_id: ex.id,
          scenario: idx === 0 ? "Refund under $50" : ex.scenario,
          input_summary: idx === 0 ? "$40 subtotal" : ex.input_summary,
          expected_outcome: idx === 0 ? outcome : ex.expected_outcome,
          verification_kind: ex.verification_kind,
        })),
        removed_example_ids: [],
      },
    },
    input.guide
  );
  expect(out.status === 200, "guide could not revise " + card.change_id + ": " + JSON.stringify(out));
  return out.body;
}
function checkControl(page, element, label) {
  expect(element, label + " is missing");
  expect(element.tagName === "BUTTON" && element.type === "button", label + " is not a native button");
  expect(!element.disabled && element.tabIndex >= 0, label + " is not reachable by keyboard");
  const name = (element.getAttribute("aria-label") || element.textContent || "").trim();
  expect(name.length > 0, label + " has no accessible name");
  element.focus();
  expect(page.doc.activeElement === element, label + " does not take keyboard focus");
}
async function readCard(changeId) {
  const out = await api(origin, "GET", "/changes/" + encodeURIComponent(changeId), undefined, input.guide);
  expect(out.status === 200, "guide could not read " + changeId);
  return out.body;
}
`

// TestViewsPagePolicyAllowsOnlyTheServedScript checks the served page against
// the Content-Security-Policy sent with it: the HTML document holds exactly one
// script, and script-src allows only the SHA-256 digest of that script's text.
func TestViewsPagePolicyAllowsOnlyTheServedScript(t *testing.T) {
	ps := startPageServer(t, pageControlPlane(t, Options{}))
	runPageScript(t, ps, nil, `
const crypto = require("crypto");
const page = await openPage(origin);
const scripts = page.$$("script");
expect(scripts.length === 1, "the page holds " + scripts.length + " scripts");
const digest = crypto.createHash("sha256").update(scripts[0].textContent, "utf8").digest("base64");
const directives = page.headers.get("content-security-policy").split(";").map((d) => d.trim());
const scriptPolicy = directives.filter((d) => d.startsWith("script-src"));
expect(
  JSON.stringify(scriptPolicy) === JSON.stringify(["script-src 'sha256-" + digest + "'"]),
  "the script policy is not the served script's digest alone: " + JSON.stringify(scriptPolicy)
);
page.close();
`)
}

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

// TestViewsPagePreviewsArchitectureBeforeAgree verifies the sticky top Plan Bar
// section navigation, promoted How it will be built placement above Examples,
// clickable Agree-bar blocker jump, 1-click Architecture pill opening and
// loading preview_architecture before Agree, and component quoting to Architect.
func TestViewsPagePreviewsArchitectureBeforeAgree(t *testing.T) {
	ws := t.TempDir()
	writeWorkspaceFiles(t, ws, validWorkspaceStub(architectureTestDesign))
	cp := pageControlPlane(t, Options{WorkspaceDir: ws})
	guide := WithPrincipal(context.Background(), Principal{ID: pageOwner, CallerID: "guide", Kind: CallerGuide})
	refreshed := seedArchitectureRefreshForTest(t, cp, guide, "orders")
	openUIProgram := strings.Join([]string{
		`root = DecisionWorkspace("Refund decisions", [matrix])`,
		`matrix = PolicySimulatorTable("Tax threshold comparison", 1, [refund])`,
		`refund = PolicySimulatorRow("Refund at the limit", "Order total $50.00", ["Approved", "Manager review"], 1)`,
	}, "\n")
	explanation := "Counting tax lowers the effective merchandise limit in high-tax states."
	analysis := refundAnalysis(
		"Preview C4 architecture before Agree.",
		&genhighbay.CP1AnalysisAmbiguity{
			Question:    "Does the $50 limit include tax?",
			Explanation: &explanation,
			Options:     []string{"subtotal_only", "total_with_tax"},
		},
	)
	analysis.UIComposition = &openUIProgram
	proposed, err := cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
		ChangeID:         "chg-arch-pre-agree",
		Prompt:           "Preview C4 architecture before Agree.",
		StoryRefreshOpID: refreshed.OpID,
		Analysis:         analysis,
	})
	require.NoError(t, err)
	ps := startPageServer(t, cp)
	runPageScript(t, ps, map[string]any{"revision": proposed.RequestRevision, "qId": proposed.Ambiguities[0].ID}, viewsPageScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(
  () => page.$(".highbay-change-workspace")?.dataset.changeId === "chg-arch-pre-agree",
  "unconfirmed change did not open"
);
const planBar = page.$("#highbay-plan-bar");
const sectionNav = page.$("#highbay-section-nav");
expect(planBar && sectionNav && planBar.contains(page.$("#highbay-agree-bar")), "Agree bar was not integrated into the top Plan Bar");
const archSection = page.$("#highbay-architecture-section");
const examplesSection = page.$("#highbay-examples-section");
expect(
  archSection &&
    examplesSection &&
    Boolean(archSection.compareDocumentPosition(examplesSection) & page.win.Node.DOCUMENT_POSITION_FOLLOWING),
  "How it will be built did not appear above Examples"
);
const blockerJump = page.$('#highbay-plan-status-badge[data-blocker-jump="true"]');
expect(blockerJump && blockerJump.textContent.includes("1 question left"), "Agree bar omitted clickable blocker jump pill");
blockerJump.click();
await until(
  () => page.doc.activeElement?.getAttribute("data-ambiguity-id") === input.qId,
  "clicking Agree blocker jump focused More info instead of the first answer option"
);
page.$("#highbay-toggle-openui").click();
await until(() => page.$("#highbay-openui-workspace"), "Compare in table did not open");
page.$('#highbay-plan-status-badge[data-blocker-jump="true"]').click();
await until(
  () => page.doc.activeElement?.getAttribute("data-openui-ambiguity-id") === input.qId,
  "clicking Agree blocker jump in OpenUI table mode did not focus the unanswered OpenUI option"
);
expect(page.sent("POST", "/changes/preview").length === 0, "closed architecture card eagerly sent preview_architecture");
const archNavLink = page.$('#highbay-section-nav a[href="#highbay-architecture-section"]');
expect(archNavLink, "Plan section nav omitted Architecture link");
archNavLink.click();
await until(
  () =>
    page.$("#highbay-architecture-disclosure")?.open &&
    archNavLink.getAttribute("aria-current") === "true" &&
    page.doc.activeElement?.id === "highbay-architecture-heading" &&
    page.sent("POST", "/changes/preview").length === 1 &&
    page.sent("POST", "/changes/preview")[0].status === 200,
  "clicking Architecture in Plan Bar did not expand How it will be built, focus its heading, and call preview_architecture exactly once"
);
await until(() => page.$("#highbay-architecture-disclosure svg"), "C4 SVG diagram did not render before Agree");
const nodeBtn = page.$("#highbay-architecture-disclosure [data-container-id]");
expect(nodeBtn, "C4 diagram rendered no clickable container node");
nodeBtn.dispatchEvent(new page.win.MouseEvent("click", { bubbles: true }));
await until(
  () => page.text("#highbay-conversation-panel").includes("Component:"),
  "clicking C4 container did not attach component context to Architect composer"
);
page.close();
`)
}

// TestViewsPageWaitsBeforeReadingAFailedListAgain makes the server announce a
// change and then refuse the list read that follows: the page shows the error,
// backs off rather than polling in a tight loop, and recovers cleanly.
func TestViewsPageWaitsBeforeReadingAFailedListAgain(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{})
	ps := startPageServer(t, cp)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(() => page.$("#highbay-draft-workspace"), "empty project did not show welcome");
await control(origin, "reply", {
  key: "GET /changes",
  status: 500,
  body: { name: "fault", id: "x", message: "Saved change cards could not be read", temporary: false, timeout: false, fault: true },
});
await propose("chg-first", "Route refunds to a manager.", "Auto-approved");
await until(() => page.$("#highbay-change-list-error"), "refused list read did not render #highbay-change-list-error");
expect(
  page.text("#highbay-change-list-error").includes("Saved change cards could not be read"),
  "the list error did not carry the server's message"
);
await until(
  () => page.status().includes("Could not read this project's changes; trying again."),
  "the status line did not say the page is retrying: " + page.status()
);
const reads = page.sent("GET", "/changes").length;
await sleep(2500);
expect(
  page.sent("GET", "/changes").length === reads,
  "the page asked for the list again immediately: " + (page.sent("GET", "/changes").length - reads) + " extra reads"
);
await until(
  () => page.$(".highbay-change-workspace")?.dataset.changeId === "chg-first",
  "the list did not recover after retry wait",
  8000
);
expect(!page.$("#highbay-change-list-error"), "the list error stayed visible after recovery");
await until(
  () => page.status() === "This page is up to date with the Highbay server again.",
  "the status line did not announce recovery: " + page.status()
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

// TestViewsPagePreservesUnsavedDraftAcrossConcurrentRevision verifies that
// unsaved edits arm beforeunload, survive a concurrent Architect revision in
// #highbay-preserved-draft alongside #highbay-revision-banner, and that saving
// an unrelated change neither re-reads the open card nor disturbs focus.
func TestViewsPagePreservesUnsavedDraftAcrossConcurrentRevision(t *testing.T) {
	cp := pageControlPlane(t, Options{})
	ps := startPageServer(t, cp)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+`
const card = await propose("chg-live", "Route refunds to a manager.", "Auto-approved");
const page = await openPage(origin, { link: input.link });
await until(
  () => page.$(".highbay-change-workspace")?.dataset.changeId === "chg-live",
  "the change did not open"
);
expect(!page.beforeUnload(), "clean page armed beforeunload");

const exId = card.examples[0].id;
page.$("#highbay-edit-example-" + exId).click();
await until(
  () => page.$('input[data-example-id="' + exId + '"][data-field="expected_outcome"]'),
  "inline example input did not open"
);
const field = page.$('input[data-example-id="' + exId + '"][data-field="expected_outcome"]');
field.focus();
page.type(field, "Typed but not saved");
expect(page.beforeUnload(), "unsaved example edit did not arm beforeunload");

const announced = [];
new page.win.MutationObserver(() => announced.push(page.status())).observe(
  page.$("#highbay-checkpoint-status"),
  { childList: true, characterData: true, subtree: true }
);

await revise(card, "Route refunds over $50 to a manager.", "Manager approval");
await until(
  () => page.$("#highbay-preserved-draft") && page.$("#highbay-revision-banner"),
  "concurrent revision did not show revision banner and preserved draft"
);
expect(
  page.text("#highbay-preserved-draft").includes("Typed but not saved"),
  "preserved draft banner omitted the user's unsaved text"
);

const composer = page.$("#highbay-composer-input");
composer.focus();
page.type(composer, "Keep focus while unrelated card arrives");
composer.setSelectionRange(5, 10);
const listReads = page.sent("GET", "/changes").length;
const openCardReads = page.sent("GET", "/changes/chg-live").length;
await propose("chg-unrelated", "Show carriers on receipts.", "Carrier shown");
await until(() => page.sent("GET", "/changes").length > listReads, "unrelated change did not update list");
await sleep(100);
expect(
  announced.filter((text) => text.includes("newer revision")).length === 1,
  "newer revision was not announced exactly once: " + JSON.stringify(announced)
);
expect(
  page.doc.activeElement === composer && composer.selectionStart === 5 && composer.selectionEnd === 10,
  "unrelated list update disturbed active input focus or selection"
);
expect(
  page.sent("GET", "/changes/chg-live").length === openCardReads &&
    page.sent("GET", "/changes/chg-unrelated").length === 0,
  "unrelated change triggered redundant Change Card reads"
);
page.close();
`)
}

// TestViewsPageIdleAddsNothingToDiagnostics keeps a page open with nothing
// changing across several waiting reads and checks that list_traces history
// does not grow while exported OpenTelemetry spans remain intact.
func TestViewsPageIdleAddsNothingToDiagnostics(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	cp := pageControlPlane(t, Options{TracerProvider: provider})
	guide := WithPrincipal(context.Background(), Principal{ID: pageOwner, CallerID: "guide", Kind: CallerGuide})
	mustPropose(t, cp, guide, "chg-idle", "Route refunds to a manager.", refundAnalysis("Route refunds to a manager."))
	ps := startPageServer(t, cp)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(
  () => page.$(".highbay-change-workspace")?.dataset.changeId === "chg-idle",
  "the change did not open"
);
await until(() => page.sent("GET", "/change-updates").length >= 1, "the page did not open wait_for_changes");
const history = async () => {
  const out = await api(origin, "GET", "/traces?status=all&limit=100", undefined, input.guide);
  expect(out.status === 200, "diagnostics could not be read: " + JSON.stringify(out));
  return out.body.spans;
};
const before = await history();
const waits = page.sent("GET", "/change-updates").length;
await until(() => page.sent("GET", "/change-updates").length >= waits + 3, "the idle page stopped waiting", 15000);
const after = await history();
const added = after.slice(0, after.length - before.length).map((span) => span.name).sort();
expect(
  JSON.stringify(added) === JSON.stringify(["highbay.controlplane.list_traces", "highbay.request.list_traces"]),
  "an idle page added diagnostics beyond the first history read: " + JSON.stringify(added)
);
expect(!after.some((span) => span.name.includes("wait_for_changes")), "a waiting read entered diagnostics history");
expect(
  page.sent("GET", "/changes").length === 1 && page.sent("GET", "/changes/chg-idle").length === 1,
  "an idle page re-read the list or open card"
);
page.setHidden(true);
const hiddenWaits = page.sent("GET", "/change-updates").length;
await sleep(1200);
expect(page.sent("GET", "/change-updates").length === hiddenWaits, "a hidden tab kept polling wait_for_changes");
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

// TestViewsPageRefreshesAddNothingToDiagnostics verifies that user-session
// refreshes after Architect revisions and new proposals add zero user spans to
// list_traces history while keeping exported OpenTelemetry spans.
func TestViewsPageRefreshesAddNothingToDiagnostics(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	cp := pageControlPlane(t, Options{TracerProvider: provider})
	ps := startPageServer(t, cp)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+`
const history = async () => {
  const out = await api(origin, "GET", "/traces?status=all&limit=100", undefined, input.guide);
  expect(out.status === 200, "diagnostics could not be read: " + JSON.stringify(out));
  return out.body.spans;
};
const answered = (page, path) => page.sent("GET", path).filter((r) => r.status === 200).length;
let card = await propose("chg-refresh", "Route refunds to a manager.", "Auto-approved");
const page = await openPage(origin, { link: input.link });
await until(
  () => page.$(".highbay-change-workspace")?.dataset.changeId === "chg-refresh",
  "the change did not open"
);
await until(() => page.sent("GET", "/change-updates").length >= 1, "the page did not open wait_for_changes");
const before = new Set((await history()).map((span) => span.span_id));
const lists = answered(page, "/changes");
const cards = answered(page, "/changes/chg-refresh");
for (const outcome of ["Manager approval", "Manager approval within a day", "Manager approval within an hour"]) {
  const reads = answered(page, "/changes/chg-refresh");
  card = await revise(card, "Route refunds over $50 to a manager.", outcome);
  await until(
    () => answered(page, "/changes/chg-refresh") > reads && page.text("#highbay-examples-section").includes(outcome),
    "the page did not refresh the revised change"
  );
}
for (const id of ["chg-other-1", "chg-other-2"]) {
  const listCount = answered(page, "/changes");
  await propose(id, "Show carriers on receipts.", "Carrier shown");
  await until(() => answered(page, "/changes") > listCount, "the page did not re-read the list after " + id);
}
expect(answered(page, "/changes") >= lists + 5, "the page did not read the list after each change");
expect(answered(page, "/changes/chg-refresh") >= cards + 3, "the page did not re-read the revised open change");
const added = (await history()).filter((span) => !before.has(span.span_id));
const byUser = added.filter((span) => span.attributes["highbay.caller_kind"] === "user").map((span) => span.name);
expect(byUser.length === 0, "user reads were saved in diagnostics history: " + JSON.stringify(byUser));
const byGuide = added.filter((span) => span.attributes["highbay.caller_kind"] === "guide").map((span) => span.name);
expect(
  byGuide.filter((name) => name === "highbay.request.revise_change").length === 3 &&
    byGuide.filter((name) => name === "highbay.request.propose_change").length === 2,
  "guide mutations are missing from history: " + JSON.stringify(byGuide)
);
page.close();
`)
	exported := map[string]int{}
	for _, span := range exporter.GetSpans() {
		exported[span.Name]++
	}
	assert.GreaterOrEqual(t, exported["highbay.request.list_changes"], 6)
	assert.GreaterOrEqual(t, exported["highbay.controlplane.list_changes"], 6)
	assert.GreaterOrEqual(t, exported["highbay.request.get_change"], 4)
}

// TestViewsPageApprovesAndMergesPassedResult verifies the inline Verification
// results and single "Approve & Merge into <branch>" flow, plus merge-retry
// recovery when approval succeeds before a Git merge refusal.
func TestViewsPageApprovesAndMergesPassedResult(t *testing.T) {
	spec := reportSpec{
		SuiteID:     "orders_acceptance",
		SuiteCommit: strings.Repeat("2", 40),
		Environment: "sim",
		Artifacts:   map[string]string{"orders": strings.Repeat("a", 64)},
	}
	user := WithPrincipal(context.Background(), Principal{ID: pageOwner, CallerID: pageUserID, Kind: CallerUser})

	t.Run("approves and merges in one action", func(t *testing.T) {
		target := &pageTarget{artifacts: spec.Artifacts}
		cp := pageControlPlane(t, buildFixtureOptions(t, Options{ResolvePromotionTarget: target.resolve}))
		_, err := cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: true})
		require.NoError(t, err)
		proposed := saveProposedCardFixture(t, cp, pageOwner, "chg-approve-merge", "Route refunds to a manager.", refundAnalysis("Route refunds to a manager."))
		proposed = attachBuildSnapshot(t, cp, proposed.ChangeID)
		confirmed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
			ChangeID:        proposed.ChangeID,
			RequestRevision: proposed.RequestRevision,
			Answers:         map[string]string{},
			Examples:        proposed.Examples,
		})
		require.NoError(t, err)
		saveStoredBuildFixture(t, cp, confirmed)
		cp.mu.RLock()
		savedBuild, found, err := cp.cards.loadOpenBuild()
		cp.mu.RUnlock()
		require.NoError(t, err)
		require.True(t, found)
		commit := commitBuilderCandidateFixture(t, cp, confirmed)
		writeListedRunAt(t, cp.runsDir, pageOwner, confirmed, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", savedBuild.StartedAt.Add(time.Second), true, commit)
		runOut, err := cp.GetVerification(user, &genhighbay.GetVerificationPayload{RunID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
		require.NoError(t, err)
		completed, ok := runOut.State.AsCompleted()
		require.True(t, ok)
		reportRaw, err := os.ReadFile(filepath.Join(cp.runsDir, "reports", completed.Report.ReportDigest+".json"))
		require.NoError(t, err)
		var loadedReport verify.Report
		require.NoError(t, json.Unmarshal(reportRaw, &loadedReport))
		target.update(func(p *pageTarget) { p.report = loadedReport })
		ps := startPageServer(t, cp)
		runPageScript(t, ps, map[string]any{
			"digest":    loadedReport.Digest,
			"revision":  confirmed.RequestRevision,
			"candidate": commit,
		}, viewsPageScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(
  () => page.$("#highbay-approve-and-merge") && !page.$("#highbay-approve-and-merge").disabled,
  "passed build did not enable Approve & Merge"
);
expect(
  page.text("#highbay-verification-card").includes("2 passed") &&
    page.text("#highbay-verification-card").includes("holdout-1"),
  "inline verification card did not render scenario results"
);
const btnText = page.text("#highbay-approve-and-merge");
expect(btnText.startsWith("Approve & Merge into "), "button omitted target branch: " + btnText);
const targetBranch = btnText.replace("Approve & Merge into ", "").trim();
checkControl(page, page.$("#highbay-approve-and-merge"), "Approve & Merge button");

await control(origin, "hold", { key: "POST /changes/chg-approve-merge/approve-and-merge" });
page.$("#highbay-approve-and-merge").click();
await until(
  () =>
    page.$("#highbay-approve-and-merge")?.disabled &&
    page.text("#highbay-approve-and-merge").includes("Approving & merging"),
  "Approve & Merge showed no busy state"
);
const sent = page.sent("POST", "/changes/chg-approve-merge/approve-and-merge");
expect(
  sent.length === 1 &&
    JSON.stringify(sent[0].body) ===
      JSON.stringify({
        request_revision: input.revision,
        candidate_commit: input.candidate,
        report_digest: input.digest,
        target_branch: targetBranch,
      }),
  "approve_and_merge payload mismatch: " + JSON.stringify(sent)
);
await control(origin, "release", { key: "POST /changes/chg-approve-merge/approve-and-merge" });
await until(
  () => page.text("#highbay-results-merge-section").includes("Merged"),
  "Change Workspace did not transition to Merged"
);
const stored = await readCard("chg-approve-merge");
expect(
  stored.approval &&
    stored.approval.approved_by === input.owner &&
    stored.approval.report_digest === input.digest,
  "saved Change Card did not record approval"
);
page.close();
`)
	})

	t.Run("recovers with Merge into branch when Git refuses after approval", func(t *testing.T) {
		target := &pageTarget{artifacts: spec.Artifacts}
		cp := pageControlPlane(t, buildFixtureOptions(t, Options{ResolvePromotionTarget: target.resolve}))
		_, err := cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: true})
		require.NoError(t, err)
		proposed := saveProposedCardFixture(t, cp, pageOwner, "chg-merge-retry", "Route refunds to a manager.", refundAnalysis("Route refunds to a manager."))
		proposed = attachBuildSnapshot(t, cp, proposed.ChangeID)
		confirmed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
			ChangeID:        proposed.ChangeID,
			RequestRevision: proposed.RequestRevision,
			Answers:         map[string]string{},
			Examples:        proposed.Examples,
		})
		require.NoError(t, err)
		saveStoredBuildFixture(t, cp, confirmed)
		cp.mu.RLock()
		savedBuild, found, err := cp.cards.loadOpenBuild()
		cp.mu.RUnlock()
		require.NoError(t, err)
		require.True(t, found)
		commit := commitBuilderCandidateFixture(t, cp, confirmed)
		writeListedRunAt(t, cp.runsDir, pageOwner, confirmed, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", savedBuild.StartedAt.Add(time.Second), true, commit)
		runOut, err := cp.GetVerification(user, &genhighbay.GetVerificationPayload{RunID: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"})
		require.NoError(t, err)
		completed, ok := runOut.State.AsCompleted()
		require.True(t, ok)
		reportRaw, err := os.ReadFile(filepath.Join(cp.runsDir, "reports", completed.Report.ReportDigest+".json"))
		require.NoError(t, err)
		var loadedReport verify.Report
		require.NoError(t, json.Unmarshal(reportRaw, &loadedReport))
		target.update(func(p *pageTarget) { p.report = loadedReport })
		wsDir, _, _ := cp.currentWorkspaceTarget()
		origMod, err := os.ReadFile(filepath.Join(wsDir, "go.mod"))
		require.NoError(t, err)
		ps := startPageServer(t, cp)
		ps.act("dirty-repo", func() {
			require.NoError(t, os.WriteFile(filepath.Join(wsDir, "go.mod"), append([]byte(nil), append(origMod, []byte("\n// dirty\n")...)...), 0o600))
		})
		ps.act("clean-repo", func() {
			require.NoError(t, os.WriteFile(filepath.Join(wsDir, "go.mod"), origMod, 0o600))
		})
		runPageScript(t, ps, nil, viewsPageScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(
  () => page.$("#highbay-approve-and-merge") && !page.$("#highbay-approve-and-merge").disabled,
  "Approve & Merge did not enable"
);
const initialVersion = JSON.parse(page.sent("GET", "/changes")[0].answer).version;
await control(origin, "act", { key: "dirty-repo" });
page.$("#highbay-approve-and-merge").click();
await until(
  () => page.sent("POST", "/changes/chg-merge-retry/approve-and-merge").some((r) => r.status !== undefined),
  "approve_and_merge request did not finish"
);
await until(
  () => page.$("#highbay-merge-error") && page.$("#highbay-merge-change"),
  "refused merge after approval did not switch button to Merge into <branch>: " + JSON.stringify(page.sent("POST", "/changes/chg-merge-retry/approve-and-merge"))
);
expect(
  page.text("#highbay-merge-bar").includes("Approved · Ready to merge"),
  "merge bar did not preserve approval after Git refusal: " + page.text("#highbay-merge-bar")
);

// F17b (recorded approval): holding or failing a re-read of review_verification
// must not leave Merge into <branch> enabled on cached recorded approval.
// Let the post-approval wait_for_changes + list/build/review refreshes settle
// completely before arming the hold + 503 reply so the reopen owns the single
// review_verification read.
const recordedReviewPath = "/verifications/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb/review";
await until(() => {
  const changesReqs = page.sent("GET", "/changes");
  const latestChanges = changesReqs[changesReqs.length - 1];
  const latestVersion =
    latestChanges && latestChanges.answer ? JSON.parse(latestChanges.answer).version : "";
  const parkedOnLatest = page
    .sent("GET", "/change-updates")
    .some(
      (r) =>
        r.status === undefined &&
        new URLSearchParams(r.search).get("since") === latestVersion
    );
  return (
    page.$("#highbay-nav-changes") &&
    page.$("#highbay-merge-change") &&
    !page.$("#highbay-merge-change").disabled &&
    latestVersion !== "" &&
    latestVersion !== initialVersion &&
    parkedOnLatest &&
    changesReqs.every((r) => r.status !== undefined) &&
    page.sent("GET", "/changes/chg-merge-retry").every((r) => r.status !== undefined) &&
    page.sent("GET", "/changes/chg-merge-retry/build").every((r) => r.status !== undefined) &&
    page.sent("GET", "/changes/chg-merge-retry/verifications").every((r) => r.status !== undefined) &&
    page.sent("GET", recordedReviewPath).every((r) => r.status !== undefined)
  );
}, "post-approval background review refresh did not settle");
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-open-change-chg-merge-retry"), "Board did not show card");
const reviewCountBeforeOpen = page.sent("GET", recordedReviewPath).length;
await control(origin, "hold", { key: "GET " + recordedReviewPath });
await control(origin, "reply", {
  key: "GET " + recordedReviewPath,
  status: 503,
  body: { name: "unavailable", id: "rev-503", message: "Promotion target temporarily unreachable.", temporary: true, timeout: false, fault: false },
});
page.$("#highbay-open-change-chg-merge-retry").click();
await until(
  () =>
    page.sent("GET", recordedReviewPath).length > reviewCountBeforeOpen &&
    page.sent("GET", recordedReviewPath).some((r) => r.status === undefined) &&
    !page.$("#highbay-merge-change") &&
    (!page.$("#highbay-approve-and-merge") || page.$("#highbay-approve-and-merge").disabled),
  "in-flight review_verification refresh left Merge enabled on cached recorded review"
);
await control(origin, "release", { key: "GET " + recordedReviewPath });
await until(
  () => page.$("#highbay-review-read-error") && !page.$("#highbay-merge-change") && (!page.$("#highbay-approve-and-merge") || page.$("#highbay-approve-and-merge").disabled),
  "failed review_verification refresh left Merge enabled on cached recorded review"
);
Array.from(page.$$("#highbay-review-read-error button")).find((b) => b.textContent.trim() === "Retry").click();
await until(
  () => page.$("#highbay-merge-change") && !page.$("#highbay-merge-change").disabled,
  "Retry after failed review_verification refresh did not restore Merge into <branch>"
);

await control(origin, "act", { key: "clean-repo" });
await until(
  () => page.$("#highbay-merge-change") && !page.$("#highbay-merge-change").disabled,
  "Merge into <branch> did not settle after cleaning repo"
);
page.$("#highbay-merge-change").click();
await until(
  () => page.sent("POST", "/changes/chg-merge-retry/merge").some((r) => r.status === 200),
  "Merge retry did not call merge_change cleanly"
);
page.close();
`)
	})
}

// TestViewsPageZeroPlumbingLeaksAndModals verifies that the Architect rail and
// Studio bar never leak Chorus @handles, #channels, or terminal dimensions, and
// that Choose agent / model and Support info open in modal <dialog>s.
func TestViewsPageZeroPlumbingLeaksAndModals(t *testing.T) {
	cp := pageControlPlane(t, Options{})
	ps := startPageServer(t, cp)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+`
await control(origin, "reply", {
  key: "GET /team",
  status: 200,
  body: {
    team: "orders-0a1b2c3d4e5f",
    channel: "#orders-0a1b2c3d4e5f",
    chorus_status: "connected",
    roles: [
      { role: "guide", handle: "guide-0a1b2c3d4e5f", has_terminal: true, terminal_managed: true, state: "waiting", attention: "none", assignment: "no_work" },
      { role: "builder", handle: "builder-0a1b2c3d4e5f", has_terminal: true, terminal_managed: true, state: "working", attention: "none", assignment: "unread", activity: "Implementing handlers" },
    ],
    saved_choices: {},
    dismissed_notices: [],
  },
});
await control(origin, "reply", {
  key: "GET /team/conversation",
  status: 200,
  body: {
    team: "orders-0a1b2c3d4e5f",
    channel: "#orders-0a1b2c3d4e5f",
    chorus_status: "connected",
    messages: [
      {
        id: "m0",
        target: "#orders-0a1b2c3d4e5f",
        seq: 1,
        sender: "you-0a1b2c3d4e5f",
        sender_role: "you",
        text: "@guide-0a1b2c3d4e5f Build Orders refunds.\n\n**Revise this Change Card** (change \x60chg-orders\x60, latest request revision \x6084a88eafeb2d84a88eafeb2d84a88eafeb2d84a88eafeb2d84a88eafeb2d84a8\x60): Update the draft for this request and submit a revised Change Card with revise_change.",
        sent_at_ms: 1700000000000,
      },
      {
        id: "m1",
        target: "#orders-0a1b2c3d4e5f",
        seq: 2,
        sender: "guide-0a1b2c3d4e5f",
        sender_role: "guide",
        text: "@you-0a1b2c3d4e5f Ready to plan Orders in #orders-0a1b2c3d4e5f with @builder-0a1b2c3d4e5f and @test-writer-0a1b2c3d4e5f.",
        sent_at_ms: 1700000001000,
      },
      {
        id: "m2",
        target: "#orders-0a1b2c3d4e5f",
        seq: 3,
        sender: "highbay-0a1b2c3d4e5f",
        sender_role: "service",
        text: "@test-writer-0a1b2c3d4e5f Highbay: you have an unread assignment. Use list_test_writer_assignments and get_test_writer_assignment to read it. Highbay reads no replies.",
        sent_at_ms: 1700000002000,
      },
      {
        id: "m3",
        target: "#orders-0a1b2c3d4e5f",
        seq: 4,
        sender: "you-0a1b2c3d4e5f",
        sender_role: "you",
        text: "@guide-0a1b2c3d4e5f Update the plan for my selected answer: Does the $50 limit include tax?: total_with_tax\n\n**Revise the draft to implement my answers** (change \x60chg-orders\x60, request revision \x6084a88eafeb2d84a88eafeb2d84a88eafeb2d84a88eafeb2d84a88eafeb2d84a8\x60):\n- Does the $50 limit include tax? → total_with_tax\nRepeat each of these questions' text exactly, include my exact answer in its options, set its draft_option to it, change the design, Story, examples and preserved behaviors to match, and submit the revision with revise_change, which is refused until it implements every answer above.\n\nThe draft already implements these answers; keep accepting them:\n- How should refunds settle? → Original payment",
        sent_at_ms: 1700000003000,
      },
      {
        id: "m4",
        target: "#orders-0a1b2c3d4e5f",
        seq: 5,
        sender: "you-0a1b2c3d4e5f",
        sender_role: "you",
        text: "@guide-0a1b2c3d4e5f Selected answer matching the current plan: Does the $50 limit include tax?: subtotal_only\n\n**My answers are now what the draft already implements** (change \x60chg-orders\x60, request revision \x6084a88eafeb2d84a88eafeb2d84a88eafeb2d84a88eafeb2d84a88eafeb2d84a8\x60): no revision is needed for them, an earlier request to change them no longer applies, and a revision that stops accepting them is refused.\n- Does the $50 limit include tax? → subtotal_only",
        sent_at_ms: 1700000004000,
      },
    ],
  },
});
const page = await openPage(origin, { link: input.link });
await until(
  () => page.text("#highbay-conversation-panel").includes("Ready to plan Orders in this project with Builder and Tester."),
  "Architect rail did not render humanized conversation: " + page.text("#highbay-conversation-panel")
);
const fullText = Array.from(page.doc.body.children)
  .filter((el) => el.tagName !== "SCRIPT")
  .map((el) => el.textContent || "")
  .join("\n");
for (const leaked of ["0a1b2c3d4e5f", "84a88eafeb2d", "revise_change", "draft_option", "Repeat each of these questions", "no revision is needed", "#orders", "@guide", "@you", "@builder", "@test-writer", "200×120", "Send to", "list_test_writer_assignments", "Highbay reads no replies"]) {
  expect(!fullText.includes(leaked), "Studio UI leaked internal plumbing token " + JSON.stringify(leaked));
}
expect(
  page.$("#highbay-terminal-drawer") && page.$("#highbay-terminal-drawer").dataset.role === "builder",
  "docked terminal did not auto-open for active Builder"
);

// Open Support info modal via ⋯ menu.
page.$("#highbay-more-menu").open = true;
page.$("#highbay-open-support-info").click();
await until(
  () => page.$("#highbay-support-dialog")?.hasAttribute("open"),
  "Support info modal dialog did not open"
);
expect(page.text("#highbay-support-dialog").includes("Copy support info"), "Support modal omitted copy button");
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

// TestViewsPageHonorsApprovalOwnerAndRunBinaries verifies that:
//  1. When the verification-review owner reports approval.state="blocked" (e.g.
//     changed published promotion binaries), Approve & Merge stays disabled and
//     surfaces the owner's reason alongside Binaries built by this run.
//  2. When a newer failed run exists alongside the passed build's run_id,
//     selecting the newer run updates Binaries built by this run to the selected
//     run while Approve & Merge stays bound to passedBuild.run_id.
//  3. Build again… opens a blocking confirmation modal before restarting a build.
func TestViewsPageHonorsApprovalOwnerAndRunBinaries(t *testing.T) {
	t.Parallel()
	spec := reportSpec{
		SuiteID:     "orders_acceptance",
		SuiteCommit: strings.Repeat("2", 40),
		Environment: "sim",
		Artifacts:   map[string]string{"orders": strings.Repeat("a", 64)},
	}
	user := WithPrincipal(context.Background(), Principal{ID: pageOwner, CallerID: pageUserID, Kind: CallerUser})

	target := &pageTarget{artifacts: spec.Artifacts}
	cp := pageControlPlane(t, buildFixtureOptions(t, Options{ResolvePromotionTarget: target.resolve}))
	_, err := cp.SetBuildPaused(user, &genhighbay.SetBuildPausedPayload{Paused: true})
	require.NoError(t, err)
	proposed := saveProposedCardFixture(t, cp, pageOwner, "chg-owner-approval", "Route refunds to a manager.", refundAnalysis("Route refunds to a manager."))
	proposed = attachBuildSnapshot(t, cp, proposed.ChangeID)
	confirmed, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID:        proposed.ChangeID,
		RequestRevision: proposed.RequestRevision,
		Answers:         map[string]string{},
		Examples:        proposed.Examples,
	})
	require.NoError(t, err)
	saveStoredBuildFixture(t, cp, confirmed)
	cp.mu.RLock()
	savedBuild, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)

	commit := commitBuilderCandidateFixture(t, cp, confirmed)
	earlierWrittenRunID := strings.Repeat("9", 32)
	passedRunID := strings.Repeat("a", 32)
	failedRunID := strings.Repeat("b", 32)
	writeListedRunAt(t, cp.runsDir, pageOwner, confirmed, earlierWrittenRunID, savedBuild.StartedAt.Add(500*time.Millisecond), true, commit)
	setListedRunSource(t, cp.runsDir, earlierWrittenRunID, verify.TestsWritten)
	editVerificationRequest(t, cp.runsDir, earlierWrittenRunID, func(req *verifyrun.Request) {
		req.StoryContext = verifyrun.StoryContext{
			State:          verifyrun.StoryRecorded,
			BuildNumber:    1,
			BuildStartedAt: savedBuild.StartedAt,
			Stories: []designeval.StorySummary{{
				Name: "Voucher orders",
				Flows: []designeval.StoryFlow{{
					Key:      "voucher",
					Title:    "Apply voucher",
					Complete: true,
					Steps: []designeval.StoryStep{
						{Key: "start", Summary: "Enter voucher", Kind: "start"},
						{Key: "end", Summary: "Discount applied", Kind: "outcome"},
					},
				}},
			}},
			TestCoverage: &verifyrun.TestCoverageSnapshot{
				Report:  1,
				Answers: []*genhighbay.ConfirmedAnswer{},
				Examples: []*genhighbay.ExampleItem{{
					ID:               "ex_voucher_01",
					Scenario:         "Original voucher example",
					InputSummary:     "$40 cart with SAVE10",
					ExpectedOutcome:  "$30 total charged",
					VerificationKind: "deterministic",
				}},
				CoverageStatements: []*genhighbay.TestCoverageStatement{{
					Scenario:    "ApplyVoucher",
					QuestionIds: []genhighbay.TestCoverageReference{},
					ExampleIds:  []genhighbay.TestCoverageReference{"ex_voucher_01"},
					Explanation: "Verifies the original voucher discount.",
				}},
			},
		}
	})
	writeListedRunAt(t, cp.runsDir, pageOwner, confirmed, passedRunID, savedBuild.StartedAt.Add(time.Second), true, commit)
	writeListedRunAt(t, cp.runsDir, pageOwner, confirmed, failedRunID, savedBuild.StartedAt.Add(2*time.Second), false, commit)

	runOut, err := cp.GetVerification(user, &genhighbay.GetVerificationPayload{RunID: passedRunID})
	require.NoError(t, err)
	completed, ok := runOut.State.AsCompleted()
	require.True(t, ok)
	require.NotNil(t, runOut.CandidateBinariesDir)
	passedBinariesDir := *runOut.CandidateBinariesDir

	failedOut, err := cp.GetVerification(user, &genhighbay.GetVerificationPayload{RunID: failedRunID})
	require.NoError(t, err)
	require.NotNil(t, failedOut.CandidateBinariesDir)
	failedBinariesDir := *failedOut.CandidateBinariesDir

	reportRaw, err := os.ReadFile(filepath.Join(cp.runsDir, "reports", completed.Report.ReportDigest+".json"))
	require.NoError(t, err)
	var loadedReport verify.Report
	require.NoError(t, json.Unmarshal(reportRaw, &loadedReport))

	// Initially mismatch the published artifact digest so review_verification blocks approval.
	target.update(func(p *pageTarget) {
		p.report = loadedReport
		p.artifacts = map[string]string{"orders": strings.Repeat("b", 64)}
	})

	ps := startPageServer(t, cp)
	ps.act("publish-matching-binaries", func() {
		target.update(func(p *pageTarget) {
			p.artifacts = map[string]string{"orders": strings.Repeat("a", 64)}
		})
	})
	ps.act("mismatch-binaries", func() {
		target.update(func(p *pageTarget) {
			p.artifacts = map[string]string{"orders": strings.Repeat("f", 64)}
		})
	})

	runPageScript(t, ps, map[string]any{
		"earlierWrittenRunID": earlierWrittenRunID,
		"passedRunID":         passedRunID,
		"failedRunID":         failedRunID,
		"passedBinariesDir":   passedBinariesDir,
		"failedBinariesDir":   failedBinariesDir,
		"passedDigest":        loadedReport.Digest,
		"candidate":           commit,
		"startedAt":           savedBuild.StartedAt.UTC().Format(time.RFC3339Nano),
	}, viewsPageScriptHelpers+`
const page = await openPage(origin, { link: input.link });
const passedReviewPath = "/verifications/" + input.passedRunID + "/review";
await until(
  () =>
    page.sent("GET", passedReviewPath).some((r) => r.status === 200) &&
    page.$("#highbay-verification-card") &&
    page.$("#highbay-approve-blocked") &&
    page.$("#highbay-merge-bar"),
  "page did not load passedBuild's owner review alongside the newer failed run"
);
const ownerReview = JSON.parse(page.sent("GET", passedReviewPath).find((r) => r.status === 200).answer);
expect(
  ownerReview.review.approval.state === "blocked" && ownerReview.review.approval.reason,
  "promotion discrepancy did not block approval: " + JSON.stringify(ownerReview.review.approval)
);
const approveBtn = page.$("#highbay-approve-and-merge");
expect(
  !approveBtn || approveBtn.disabled,
  "Approve & Merge stayed enabled after owner blocked it: " + ownerReview.review.approval.reason
);
expect(
  page.text("#highbay-merge-bar").includes(ownerReview.review.approval.reason) &&
    page.text("#highbay-merge-bar").includes(input.passedBinariesDir),
  "blocked merge bar omitted owner reason or passed run's binary folder"
);

// Latest run (failedRunID) is selected in Verification results by default; switching
// runs updates #highbay-run-binaries-dir to match the selected run.
expect(
  page.text("#highbay-run-binaries-dir").includes(input.failedBinariesDir),
  "Verification results did not show the selected latest run's binary folder"
);
const runSelect = page.$('select[aria-label="Verification run"]');
expect(runSelect, "run selector was not rendered for multiple runs");
runSelect.value = input.passedRunID;
runSelect.dispatchEvent(new page.win.Event("change", { bubbles: true }));
await until(
  () => page.text("#highbay-run-binaries-dir").includes(input.passedBinariesDir),
  "switching selected run did not update Binaries built by this run"
);
expect(
  !page.text("#highbay-verification-card").includes("not isolated from the builder") &&
    page.text("#highbay-run-details").includes("Evaluator commit"),
  "evaluator run showed written_tests notice or wrong commit label"
);

// F20: Selecting an earlier written_tests run discloses its written_tests notice,
// Accepted tests commit, and frozen Tester coverage statements independent of today's plan.
runSelect.value = input.earlierWrittenRunID;
runSelect.dispatchEvent(new page.win.Event("change", { bubbles: true }));
await until(
  () =>
    page.text("#highbay-verification-card").includes("not isolated from the builder") &&
    page.text("#highbay-verification-card").includes("Accepted tests commit") &&
    page.text("#highbay-verification-card").includes("Original voucher example") &&
    page.text("#highbay-verification-card").includes("Verifies the original voucher discount."),
  "earlier written_tests run did not disclose its notice, Accepted tests commit, and frozen coverage statement: " +
    page.text("#highbay-verification-card")
);

// Switch back to the failed run and verify Approve & Merge still targets passedRunID once unblocked.
runSelect.value = input.failedRunID;
runSelect.dispatchEvent(new page.win.Event("change", { bubbles: true }));
await until(
  () => Array.from(page.$$("#highbay-merge-bar button")).some((b) => b.textContent.includes("Recheck approval")),
  "blocked merge bar did not offer Recheck approval"
);
await control(origin, "act", { key: "publish-matching-binaries" });
Array.from(page.$$("#highbay-merge-bar button"))
  .find((b) => b.textContent.includes("Recheck approval"))
  ?.click();
await until(
  () => page.$("#highbay-approve-and-merge") && !page.$("#highbay-approve-and-merge").disabled,
  "Approve & Merge did not enable after promotion binaries matched and Recheck approval ran"
);

// F17b (available approval): holding or failing a re-read of review_verification
// while available is cached must disable Approve & Merge while keeping evidence visible.
await control(origin, "hold", { key: "GET " + passedReviewPath });
await control(origin, "reply", {
  key: "GET " + passedReviewPath,
  status: 503,
  body: { name: "unavailable", id: "rev-503", message: "Promotion target temporarily unreachable.", temporary: true, timeout: false, fault: false },
});
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-open-change-chg-owner-approval"), "Board did not show card");
page.$("#highbay-open-change-chg-owner-approval").click();
await until(
  () => page.$("#highbay-approve-and-merge") && page.$("#highbay-approve-and-merge").disabled,
  "in-flight review_verification refresh left Approve & Merge enabled on cached available review"
);
expect(
  page.$("#highbay-verification-card") && page.text("#highbay-run-binaries-dir").includes(input.failedBinariesDir),
  "in-flight review refresh hid existing verification report or run binaries"
);
await control(origin, "release", { key: "GET " + passedReviewPath });
await until(
  () => page.$("#highbay-review-read-error") && page.$("#highbay-approve-and-merge").disabled,
  "failed review_verification refresh left Approve & Merge enabled on cached available review"
);
Array.from(page.$$("#highbay-review-read-error button")).find((b) => b.textContent.trim() === "Retry").click();
await until(
  () => page.$("#highbay-approve-and-merge") && !page.$("#highbay-approve-and-merge").disabled,
  "Retry did not re-enable Approve & Merge after refresh recovered"
);

// Healthy pending reads pause Approve & Merge with "Checking approval requirements…"
// (HOW_IT_WORKS.md:592-596, #150/#151) — never a false "Reconnecting" outage message —
// and failed reads point to their Retry button before re-enabling merge.
await control(origin, "hold", { key: "GET /changes/chg-owner-approval" });
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-open-change-chg-owner-approval"), "Board did not show card before routine card read check");
page.$("#highbay-open-change-chg-owner-approval").click();
await until(
  () => page.requests.some((r) => r.method === "GET" && r.path === "/changes/chg-owner-approval" && r.status === undefined),
  "routine GET /changes/chg-owner-approval did not start"
);
expect(
  page.$("#highbay-approve-and-merge") &&
    page.$("#highbay-approve-and-merge").disabled &&
    page.text("#highbay-merge-bar").includes("Checking approval requirements…") &&
    !page.text("#highbay-merge-bar").includes("Reconnecting"),
  "pending healthy get_change did not pause merge behind 'Checking approval requirements…': " +
    page.text("#highbay-merge-bar")
);
await control(origin, "release", { key: "GET /changes/chg-owner-approval" });
await until(
  () =>
    !page.requests.some((r) => r.method === "GET" && r.path === "/changes/chg-owner-approval" && r.status === undefined) &&
    page.$("#highbay-approve-and-merge") &&
    !page.$("#highbay-approve-and-merge").disabled,
  "released GET /changes/chg-owner-approval did not re-enable Approve & Merge"
);

await control(origin, "reply", {
  key: "GET /changes/chg-owner-approval",
  status: 503,
  body: { name: "unavailable", id: "card-503", message: "Saved change card temporarily unreadable.", temporary: true, timeout: false, fault: false },
});
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-open-change-chg-owner-approval"), "Board did not show card before failed card read check");
page.$("#highbay-open-change-chg-owner-approval").click();
await until(
  () =>
    page.$("#highbay-change-open-error") &&
    page.$("#highbay-approve-and-merge") &&
    page.$("#highbay-approve-and-merge").disabled &&
    page.text("#highbay-merge-bar").includes("Use Retry on the error above before merging.") &&
    !page.text("#highbay-merge-bar").includes("Reconnecting"),
  "failed healthy get_change did not pause merge pointing to Retry without false Reconnecting"
);
page.$("#highbay-retry-card-read").click();
await until(
  () => !page.$("#highbay-change-open-error") && page.$("#highbay-approve-and-merge") && !page.$("#highbay-approve-and-merge").disabled,
  "Retry on #highbay-change-open-error did not restore Approve & Merge"
);

// F17c: A wait_for_changes outage (503 on GET /change-updates) must immediately
// disable Approve & Merge while keeping evidence visible; when same-version wait
// recovers after published binaries changed, review_verification re-runs and blocks.
await control(origin, "act", { key: "mismatch-binaries" });
const listsBeforeOutage = page.sent("GET", "/changes").length;
await control(origin, "reply", {
  key: "GET /change-updates",
  status: 503,
  body: { name: "unavailable", id: "wait-503", message: "The update channel is temporarily unavailable.", temporary: true, timeout: false, fault: false },
});
await until(
  () =>
    page.sent("GET", "/change-updates").some((r) => r.status === 503) &&
    page.status().includes("Reconnecting") &&
    page.$("#highbay-approve-and-merge") &&
    page.$("#highbay-approve-and-merge").disabled,
  "wait_for_changes 503 outage left Approve & Merge enabled on cached eligibility"
);
expect(
  !!page.$("#highbay-verification-card"),
  "wait_for_changes outage hid saved verification report"
);
await until(
  () =>
    page.status() === "This page is up to date with the Highbay server again." &&
    page.$("#highbay-approve-blocked") &&
    page.$("#highbay-approve-and-merge").disabled,
  "same-version wait recovery did not re-verify promotion binaries and surface blocked approval",
  15000
);
expect(
  page.sent("GET", "/changes").length === listsBeforeOutage,
  "same-version wait recovery issued an unnecessary GET /changes"
);
await control(origin, "act", { key: "publish-matching-binaries" });
Array.from(page.$$("#highbay-merge-bar button"))
  .find((b) => b.textContent.includes("Recheck approval"))
  .click();
await until(
  () => page.$("#highbay-approve-and-merge") && !page.$("#highbay-approve-and-merge").disabled,
  "Recheck approval did not restore Approve & Merge after wait outage"
);

// #153: An in-flight ReviewVerification captured with "available" before a
// wait_for_changes outage must not satisfy same-version outage recovery or
// re-enable Approve & Merge after binaries changed on disk.
await control(origin, "answer-later", { key: "GET " + passedReviewPath });
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-open-change-chg-owner-approval"), "Board did not show card before pre-outage review race");
page.$("#highbay-open-change-chg-owner-approval").click();
await until(
  () => page.requests.some((r) => r.method === "GET" && r.path === passedReviewPath && r.status === undefined),
  "pre-outage review_verification did not start"
);
await sleep(40);
await control(origin, "act", { key: "mismatch-binaries" });
const outageCountBefore = page.sent("GET", "/change-updates").filter((r) => r.status === 503).length;
await control(origin, "reply", {
  key: "GET /change-updates",
  status: 503,
  body: { name: "unavailable", id: "wait-503-race", message: "The update channel is temporarily unavailable.", temporary: true, timeout: false, fault: false },
});
await until(
  () => page.sent("GET", "/change-updates").filter((r) => r.status === 503).length > outageCountBefore,
  "second wait_for_changes 503 did not fire"
);
await until(
  () => page.status() === "This page is up to date with the Highbay server again.",
  "wait_for_changes did not recover while pre-outage review remained held",
  15000
);
expect(
  page.$("#highbay-approve-and-merge") && page.$("#highbay-approve-and-merge").disabled,
  "Approve & Merge enabled while pre-outage review remained held across outage recovery"
);
await control(origin, "release", { key: "GET " + passedReviewPath });
await until(
  () =>
    !page.requests.some((r) => r.method === "GET" && r.path === passedReviewPath && r.status === undefined) &&
    page.$("#highbay-approve-blocked") &&
    page.$("#highbay-approve-and-merge") &&
    page.$("#highbay-approve-and-merge").disabled,
  "releasing pre-outage available review re-enabled Approve & Merge instead of fetching post-outage blocked verdict"
);
await control(origin, "act", { key: "publish-matching-binaries" });
Array.from(page.$$("#highbay-merge-bar button"))
  .find((b) => b.textContent.includes("Recheck approval"))
  .click();
await until(
  () => page.$("#highbay-approve-and-merge") && !page.$("#highbay-approve-and-merge").disabled,
  "Recheck approval did not restore Approve & Merge after pre-outage review race"
);

// #158/#160: If the post-outage ReviewVerification refresh itself fails (503),
// stale pre-outage evidence must keep Approve & Merge disabled while leaving
// Retry enabled and showing "Use Retry on the error above before merging."
// rather than claiming a check is still running.
const outageCountBefore503Review = page.sent("GET", "/change-updates").filter((r) => r.status === 503).length;
await control(origin, "reply", {
  key: "GET " + passedReviewPath,
  status: 503,
  body: { name: "unavailable", id: "rev-post-outage-503", message: "Promotion target temporarily unreachable after reconnect.", temporary: true, timeout: false, fault: false },
});
await control(origin, "reply", {
  key: "GET /change-updates",
  status: 503,
  body: { name: "unavailable", id: "wait-503-then-rev-503", message: "The update channel is temporarily unavailable.", temporary: true, timeout: false, fault: false },
});
await until(
  () =>
    page.sent("GET", "/change-updates").filter((r) => r.status === 503).length > outageCountBefore503Review &&
    page.$("#highbay-review-read-error"),
  "post-outage failed review_verification did not render #highbay-review-read-error",
  15000
);
const postOutageRetryBtn = Array.from(page.$$("#highbay-review-read-error button")).find((b) => b.textContent.trim() === "Retry");
expect(
  postOutageRetryBtn &&
    !postOutageRetryBtn.disabled &&
    page.$("#highbay-approve-and-merge") &&
    page.$("#highbay-approve-and-merge").disabled &&
    page.text("#highbay-merge-bar").includes("Use Retry on the error above before merging.") &&
    !page.text("#highbay-merge-bar").includes("Checking approval requirements…"),
  "post-outage failed review disabled Retry or claimed check was still running: " +
    page.text("#highbay-merge-bar")
);
postOutageRetryBtn.click();
await until(
  () => !page.$("#highbay-review-read-error") && page.$("#highbay-approve-and-merge") && !page.$("#highbay-approve-and-merge").disabled,
  "Retry on post-outage failed review did not restore Approve & Merge"
);

// Verify Build again… opens its confirmation modal, sends replaces on a passed build (F10b),
// and preserves the action refusal across reloads and wait_for_changes wakes until dismissed.
expect(page.$("#highbay-rebuild-change"), "started build did not offer Build again…");
page.$("#highbay-rebuild-change").click();
await until(
  () => page.$("#highbay-rebuild-dialog")?.hasAttribute("open") && page.$("#highbay-confirm-rebuild"),
  "Build again… did not open confirmation dialog"
);
const staleRebuildMsg = "This build changed since you chose to build again. Review the current build and try again.";
await control(origin, "reply", {
  key: "POST /changes/chg-owner-approval/build",
  status: 409,
  body: { name: "conflict", id: "stale-rebuild", message: staleRebuildMsg, temporary: false, timeout: false, fault: false },
});
const buildsBeforeRebuild = page.sent("GET", "/changes/chg-owner-approval/build").length;
page.$("#highbay-confirm-rebuild").click();
await until(
  () => page.sent("POST", "/changes/chg-owner-approval/build").length === 1,
  "confirming Build again… on passed build did not call start_build"
);
const rebuildReq = page.sent("POST", "/changes/chg-owner-approval/build")[0];
expect(
  rebuildReq.body.replaces &&
    rebuildReq.body.replaces.change_id === "chg-owner-approval" &&
    rebuildReq.body.replaces.started_at === input.startedAt,
  "Build again… on passed build omitted replaces: " + JSON.stringify(rebuildReq.body)
);
await until(
  () => page.sent("GET", "/changes/chg-owner-approval/build").length > buildsBeforeRebuild,
  "stale rebuild conflict did not reload get_build"
);
await sleep(1500);
expect(
  page.text("#highbay-build-error").includes(staleRebuildMsg),
  "refused Build again… error was wiped by subsequent build/list reloads: " + page.text("#highbay-build-error")
);
page.$("#highbay-dismiss-build-error").click();
await until(
  () => !page.$("#highbay-build-error"),
  "Dismiss did not clear build action error"
);

// Approve & Merge sends passedRunID's report_digest even while failedRunID is selected in the viewer.
await control(origin, "reply", {
  key: "POST /changes/chg-owner-approval/approve-and-merge",
  status: 200,
  body: {
    change_id: "chg-owner-approval",
    request_revision: ownerReview.request_revision,
    candidate_commit: input.candidate,
    report_digest: input.passedDigest,
    target_branch: "main",
    merged_commit: input.candidate,
  },
});
page.$("#highbay-approve-and-merge").click();
await until(
  () => page.sent("POST", "/changes/chg-owner-approval/approve-and-merge").length === 1,
  "clicking Approve & Merge did not submit approve_and_merge"
);
const mergedReq = page.sent("POST", "/changes/chg-owner-approval/approve-and-merge")[0];
expect(
  mergedReq.body.report_digest === input.passedDigest,
  "Approve & Merge sent wrong report_digest while viewing another run: " + JSON.stringify(mergedReq.body)
);
page.close();
`)
}

// TestViewsPagePreservesScopedComposerAndNewRequestDrafts verifies that:
//  1. Completing an in-flight Architect send from change A never clears unsent
//     composer text typed on change B while A's request was in flight.
//  2. Typing an unsent request on "+ New" is preserved without navigation when
//     another session proposes an unrelated Change Card.
func TestViewsPagePreservesScopedComposerAndNewRequestDrafts(t *testing.T) {
	ps := startPageServer(t, pageControlPlane(t, Options{}))
	runPageScript(t, ps, nil, viewsPageScriptHelpers+`
await propose("draft-a", "Refund orders from the account page.", "Refund shown");
await propose("draft-b", "Show the carrier on the receipt.", "Carrier shown");
for (let i = 0; i < 6; i++) {
  await control(origin, "reply", {
    key: "GET /team",
    status: 200,
    body: {
      team: "review-team",
      channel: "#review-team",
      chorus_status: "connected",
      roles: [{ role: "guide", handle: "guide-review", has_terminal: false, terminal_managed: false, state: "waiting", attention: "none", assignment: "no_work" }],
      saved_choices: {},
      dismissed_notices: [],
    },
  });
}
const page = await openPage(origin, { link: input.link });
await until(() => page.$("#highbay-open-change-draft-b"), "board did not show draft B");
page.$("#highbay-open-change-draft-b").click();
await until(() => page.$(".highbay-change-workspace")?.dataset.changeId === "draft-b", "draft B did not open");
const unsentB = "Please keep the original tracking number on the carrier receipt.";
page.type(page.$("#highbay-composer-input"), unsentB);
expect(page.beforeUnload(), "typing on B did not arm the draft warning");

page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-open-change-draft-a"), "board did not show draft A");
page.$("#highbay-open-change-draft-a").click();
await until(() => page.$(".highbay-change-workspace")?.dataset.changeId === "draft-a", "draft A did not open");
const sentA = "Clarify whether a manager can refund part of an order.";
page.type(page.$("#highbay-composer-input"), sentA);
await until(() => !page.$("#highbay-composer-send").disabled, "Architect send was disabled on A");

await control(origin, "hold", { key: "POST /team/messages" });
await control(origin, "reply", {
  key: "POST /team/messages",
  status: 201,
  body: { id: "first", target: "#review-team", seq: 1, sender: "you", sender_role: "you", text: sentA, sent_at_ms: 1700000000000 },
});
page.$("#highbay-composer-send").click();
await until(() => page.sent("POST", "/team/messages").length === 1, "A did not send its message");

page.$("#highbay-tab-change-draft-b").click();
await until(() => page.$(".highbay-change-workspace")?.dataset.changeId === "draft-b", "B did not open while A was sending");
expect(page.$("#highbay-composer-input")?.value === unsentB, "B lost its draft before A completed");

const reads = page.sent("GET", "/changes").length;
await control(origin, "release", { key: "POST /team/messages" });
await until(() => page.sent("GET", "/changes").length > reads, "A did not finish its successful send");
expect(page.$("#highbay-composer-input").value === unsentB, "A's completed send erased B's separate unsent draft");

page.$("#highbay-tab-change-draft-a").click();
await until(() => page.$(".highbay-change-workspace")?.dataset.changeId === "draft-a", "A did not reopen");
await until(() => !page.$("#highbay-composer-input").disabled, "A composer stayed disabled after send settled");
expect(page.$("#highbay-composer-input").value === "", "A's submitted text remained in its composer");

// Now open + New, type an unsent request, and verify an unrelated card created elsewhere does not wipe it.
page.$("#highbay-new-change").click();
await until(() => page.$("#highbay-welcome-input"), "+ New did not show the request composer");
const newDraft = "Add a monthly refund report grouped by store and payment network.";
page.type(page.$("#highbay-welcome-input"), newDraft);
const listReads = page.sent("GET", "/changes").length;
await propose("saved-by-other-session", "Fix spelling in the receipt footer.", "Footer updated");
await until(() => page.sent("GET", "/changes").length > listReads, "page did not read newly saved card");
await sleep(120);
expect(page.$("#highbay-welcome-input")?.value === newDraft, "unrelated card navigated away from unsent + New draft");
page.close();
`)
}

// TestViewsPageHoldsStaleRevisionBoundComposerContext verifies that when a
// revision-bound context (refine_change) becomes outdated because the Architect
// saved a newer revision, Send is held disabled until the user chooses Use
// latest plan.
func TestViewsPageHoldsStaleRevisionBoundComposerContext(t *testing.T) {
	ps := startPageServer(t, pageControlPlane(t, Options{}))
	runPageScript(t, ps, nil, viewsPageScriptHelpers+`
const card = await propose("context-check", "Require approval for large refunds.", "Only a manager can approve");
for (let i = 0; i < 5; i++) {
  await control(origin, "reply", {
    key: "GET /team",
    status: 200,
    body: {
      team: "review-team",
      channel: "#review-team",
      chorus_status: "connected",
      roles: [{ role: "guide", handle: "guide-review", has_terminal: false, terminal_managed: false, state: "waiting", attention: "none", assignment: "no_work" }],
      saved_choices: {},
      dismissed_notices: [],
    },
  });
}
const page = await openPage(origin, { link: input.link });
await until(() => page.$(".highbay-change-workspace")?.dataset.changeId === "context-check", "card did not open");
expect(!page.text("#highbay-questions-section").includes("None of these"), "obsolete None of these link remained");
const quote = Array.from(page.$$("#highbay-examples-section button")).find((el) =>
  el.textContent.includes("Change…")
);
expect(quote, "example did not offer scoped Change… button");
quote.click();
await until(() => page.$("#highbay-composer-context-chip"), "composer did not attach revision context");
const typed = "Use a different threshold for in-person refunds in the existing plan.";
page.type(page.$("#highbay-composer-input"), typed);
await until(() => !page.$("#highbay-composer-send").disabled, "fresh revision draft could not be sent");

const updated = await revise(card, "Require review for more payment networks.", "Wait for manager review");
expect(updated.request_revision !== card.request_revision, "Architect did not save a new revision");
await until(
  () => page.$("#highbay-composer-stale-context") && page.$("#highbay-composer-send").disabled,
  "incoming revision did not hold stale composer context"
);
expect(page.$("#highbay-composer-input").value === typed, "user text was lost during revision change");

page.$("#highbay-composer-update-context").click();
await until(
  () => !page.$("#highbay-composer-stale-context") && !page.$("#highbay-composer-send").disabled,
  "Use latest plan did not re-enable Send"
);
await control(origin, "reply", {
  key: "POST /team/messages",
  status: 201,
  body: { id: "m1", target: "#review-team", seq: 1, sender: "you", sender_role: "you", text: typed, sent_at_ms: 1700000000000 },
});
page.$("#highbay-composer-send").click();
await until(() => page.sent("POST", "/team/messages").length === 1, "message did not send after context update");
const body = page.sent("POST", "/team/messages")[0].body;
expect(
  body.context.value.request_revision === updated.request_revision,
  "composer did not send updated request_revision: " + JSON.stringify(body.context)
);
page.close();
`)
}

// TestViewsPagePreservesUnadoptedProposalEdits verifies that unadopted edits on
// a waiting proposal are never pre-seeded from agreed card.answers or
// draft_option (even when positional question IDs and option tokens overlap),
// preserve matching in-progress answers across re-reads of the same proposal,
// arm beforeunload, lock the agreed plan read-only when toggled, and survive
// into #highbay-preserved-draft when a newer proposed_revision arrives.
func TestViewsPagePreservesUnadoptedProposalEdits(t *testing.T) {
	cp := pageControlPlane(t, Options{})
	guide := asCaller(pageOwner, CallerGuide)
	user := asCaller(pageOwner, CallerUser)
	card := mustPropose(t, cp, guide, "pending-edits", "Record manager approvals", &genhighbay.CP1Analysis{
		Summary: "Record manager approvals",
		Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{{
			Question:    "Should the $25 limit include shipping?",
			Options:     []string{"subtotal_only", "total_with_tax"},
			DraftOption: new("subtotal_only"),
		}},
		Examples: []*genhighbay.CP1AnalysisExample{{
			Scenario:         "Manager refund",
			InputSummary:     "$40 subtotal",
			ExpectedOutcome:  "Recorded",
			VerificationKind: "deterministic",
		}},
		PreservedBehaviors: []string{},
	})
	_, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
		Answers:         map[string]string{card.Ambiguities[0].ID: "subtotal_only"},
		Examples:        card.Examples,
	})
	require.NoError(t, err)
	ps := startPageServer(t, cp)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+`
const id = "pending-edits";
const agreed = await readCard(id);
const proposed = await revise(agreed, "Proposed plan for managers approving refunds.", "Manager approves $40 refund");
expect(!!proposed.proposed_revision, "Architect did not create a waiting proposal");
const page = await openPage(origin, { link: input.link });
await until(
  () => page.text(".highbay-change-workspace").includes(proposed.proposed_revision.summary),
  "waiting proposal did not load"
);
// F11: Proposal question must remain unanswered rather than inheriting agreed card.answers at the same positional ID.
expect(
  page.$("#highbay-adopt-proposal").disabled &&
    page.text("#highbay-agree-bar").includes("1 question left"),
  "proposal question inherited agreed card.answers or draft_option across positional ID reuse"
);

// Selecting draft_option on the waiting proposal enables adoption and survives a re-read of the same proposal.
const subtotalOption = Array.from(page.$$("#highbay-questions-section .shadcn-choice-option")).find((b) =>
  b.textContent.includes("subtotal_only")
);
expect(subtotalOption, "waiting proposal did not render subtotal_only option");
subtotalOption.click();
await until(
  () => page.$("#highbay-adopt-proposal") && !page.$("#highbay-adopt-proposal").disabled,
  "answering waiting proposal question did not enable Use the new plan"
);
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-open-change-pending-edits"), "Board did not show pending-edits");
page.$("#highbay-open-change-pending-edits").click();
await until(
  () => page.$("#highbay-adopt-proposal") && !page.$("#highbay-adopt-proposal").disabled,
  "re-reading the same waiting proposal lost matching in-progress proposal answer"
);

// Toggling to View agreed plan renders the agreed plan read-only without an Agree bar.
Array.from(page.$$("#highbay-revision-banner button"))
  .find((b) => b.textContent.includes("View agreed plan"))
  .click();
await until(
  () => !page.$("#highbay-agree-bar") && page.text("#highbay-revision-banner").includes("read-only"),
  "viewing agreed plan while proposal waits did not lock agreed plan read-only"
);
Array.from(page.$$("#highbay-revision-banner button"))
  .find((b) => b.textContent.includes("View proposed plan"))
  .click();
await until(() => !!page.$("#highbay-agree-bar"), "View proposed plan did not return to proposal");

const exampleId = proposed.proposed_revision.examples[0].id;
page.$("#highbay-edit-example-" + exampleId).click();
await until(
  () => page.$('input[data-example-id="' + exampleId + '"][data-field="expected_outcome"]'),
  "proposed example could not be edited"
);
const draft = "Record the approving manager and refund reason before completing the refund.";
page.type(page.$('input[data-example-id="' + exampleId + '"][data-field="expected_outcome"]'), draft);
expect(page.beforeUnload(), "unadopted proposal edits did not arm beforeunload");

const newer = await revise(
  { ...agreed, ...proposed.proposed_revision, change_id: id },
  "Newer plan includes reversed refunds.",
  "Manager approves or reverses $40 refund",
  {
    ambiguities: [
      {
        question: "Should manager sign-off apply to store credit?",
        options: ["subtotal_only", "total_with_tax"],
        draft_option: "subtotal_only",
      },
    ],
  }
);
expect(
  newer.proposed_revision.request_revision !== proposed.proposed_revision.request_revision,
  "waiting proposal did not advance"
);
await until(
  () => page.text(".highbay-change-workspace").includes(newer.proposed_revision.summary),
  "page did not show newer proposal"
);
expect(
  page.$("#highbay-adopt-proposal").disabled,
  "changed question text at positional ID kept stale proposal answer selected"
);
expect(
  page.text("#highbay-preserved-draft").includes(draft) &&
    page.text("#highbay-preserved-draft").includes("subtotal_only"),
  "newer waiting proposal erased unadopted example or superseded answer draft"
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

// TestViewsPageRoundTwoRaceAndAccessibilityInvariants verifies:
//  1. F19: A delayed pre-adoption GET /changes/{id} response finishing after
//     Use the new plan (confirm_intent) never resurrects the adopted proposal.
//  2. F2: A confirmed card with a historical recorded approval and not_started
//     build (outside build_queue) renders in Planning, never Ready to merge.
//  3. F14: Pressing ArrowRight inside ChoiceGroup moves keyboard focus without
//     selecting an option or collapsing the question.
//  4. T3: Opening the Architect terminal while !has_terminal never steals focus
//     out of the composer when has_terminal later flips to true.
//  5. T7 & T4: User-attached terminals (terminal_managed=false) attach with
//     observe=true and render View only without toolbar process controls;
//     restarting Builder from Choose agent / model in Split view does not
//     re-ticket Tester, and ending worker terminals normalizes back to Architect.
func TestViewsPageRoundTwoRaceAndAccessibilityInvariants(t *testing.T) {
	t.Run("card-write-observation-guard-and-choice-keyboard", func(t *testing.T) {
		cp := pageControlPlane(t, Options{})
		guide := asCaller(pageOwner, CallerGuide)
		user := asCaller(pageOwner, CallerUser)
		card := mustPropose(t, cp, guide, "adopt-race", "Refund orders under $50", &genhighbay.CP1Analysis{
			Summary:     "Refund orders under $50",
			Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{},
			Examples: []*genhighbay.CP1AnalysisExample{{
				Scenario:         "Small refund",
				InputSummary:     "$40 subtotal",
				ExpectedOutcome:  "Refunded",
				VerificationKind: "deterministic",
			}},
			PreservedBehaviors: []string{},
		})
		_, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
			ChangeID:        card.ChangeID,
			RequestRevision: card.RequestRevision,
			Answers:         map[string]string{},
			Examples:        card.Examples,
		})
		require.NoError(t, err)
		ps := startPageServer(t, cp)
		ps.act("unqueue-with-passed-run", func() {
			latest, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: "adopt-race"})
			require.NoError(t, err)
			writeListedRun(t, cp.runsDir, pageOwner, latest, strings.Repeat("c", 32), time.Now().UTC(), true)
			_, err = cp.SetBuildQueue(user, &genhighbay.SetBuildQueuePayload{ChangeIds: []string{}})
			require.NoError(t, err)
		})
		ps.act("other-session-adopts-second-proposal", func() {
			latest, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: "adopt-race"})
			require.NoError(t, err)
			require.NotNil(t, latest.ProposedRevision)
			_, err = cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
				ChangeID:        "adopt-race",
				RequestRevision: latest.ProposedRevision.RequestRevision,
				Answers:         map[string]string{latest.ProposedRevision.Ambiguities[0].ID: "subtotal_only"},
				Examples:        latest.ProposedRevision.Examples,
			})
			require.NoError(t, err)
		})
		runPageScript(t, ps, nil, viewsPageScriptHelpers+`
const agreed = await readCard("adopt-race");
const withProposal = await revise(agreed, "Proposed manager threshold for refunds.", "Manager approves $40 refund");
expect(!!withProposal.proposed_revision, "proposal was not created");

// Also propose a second card so we can check ChoiceGroup keyboard navigation (F14) and Kanban F2.
await propose("choice-kbd", "Choose refund settlement window.", "Settled");

const page = await openPage(origin, { link: input.link });
await until(() => page.$("#highbay-open-change-choice-kbd"), "board did not load");

// F2: Mock a confirmed card whose latest_verification is passed & approved (status="confirmed")
// while its build is not_started and it is not in build_queue: must classify into Planning!
page.$("#highbay-open-change-choice-kbd").click();
await until(
  () => page.$(".highbay-change-workspace")?.dataset.changeId === "choice-kbd",
  "choice-kbd did not open"
);
const options = page.$$("#highbay-questions-section .shadcn-choice-option");
expect(options.length === 2, "expected 2 ChoiceGroup options, got " + options.length);
options[0].focus();
expect(page.doc.activeElement === options[0], "first choice option did not receive focus");
options[0].dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true }));
expect(
  page.doc.activeElement === options[1],
  "ArrowRight in ChoiceGroup did not move focus to second option"
);
expect(
  options[0].getAttribute("aria-pressed") === "false" &&
    options[1].getAttribute("aria-pressed") === "false" &&
    page.$("#highbay-confirm-intent").disabled,
  "ArrowRight in ChoiceGroup prematurely selected an option instead of moving focus only"
);

// Navigate to adopt-race and answer its proposal question.
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-open-change-adopt-race"), "Board did not show adopt-race");
page.$("#highbay-open-change-adopt-race").click();
await until(
  () => page.$(".highbay-change-workspace")?.dataset.changeId === "adopt-race" && page.$("#highbay-adopt-proposal"),
  "adopt-race waiting proposal did not render"
);
page.$$("#highbay-questions-section .shadcn-choice-option")[0].click();
await until(() => !page.$("#highbay-adopt-proposal").disabled, "proposal adoption did not enable");

// F19: Trigger an in-flight GET /changes/adopt-race held at answer-later (carrying the
// pre-adoption proposed_revision snapshot!), adopt the proposal while that GET is held,
// then release the stale GET and verify proposed_revision does NOT come back.
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-open-change-adopt-race"), "Board did not show adopt-race before answer-later");
await control(origin, "answer-later", { key: "GET /changes/adopt-race" });
page.$("#highbay-open-change-adopt-race").click();
await until(
  () =>
    page.$("#highbay-adopt-proposal") &&
    !page.$("#highbay-adopt-proposal").disabled &&
    page.requests.some((r) => r.method === "GET" && r.path === "/changes/adopt-race" && r.status === undefined),
  "in-flight pre-adoption GET /changes/adopt-race did not start"
);
await control(origin, "hold", { key: "GET /change-updates" });
page.$("#highbay-adopt-proposal").click();
await until(
  () =>
    page.sent("POST", "/changes/confirm").some((r) => r.status === 200) &&
    page.sent("GET", "/changes").some(
      (r) =>
        r.status === 200 &&
        JSON.parse(r.answer).changes.find((c) => c.change_id === "adopt-race")?.proposed_revision === undefined
    ),
  "Use the new plan and its post-confirm list refresh did not settle"
);
await control(origin, "release", { key: "GET /changes/adopt-race" });
await until(
  () => !page.requests.some((r) => r.method === "GET" && r.path === "/changes/adopt-race" && r.status === undefined),
  "released GET /changes/adopt-race did not settle"
);
await sleep(40);
expect(
  !page.$("#highbay-adopt-proposal") && !page.text("#highbay-revision-banner").includes("Updated plan ready"),
  "late pre-adoption GET /changes/adopt-race resurrected already-adopted proposed_revision"
);
await control(origin, "release", { key: "GET /change-updates" });

// F19b: Cross-session adoption while Tab A's pre-adoption GET /changes/adopt-race is held:
// Tab A receives GET /changes with the new agreed revision and no proposal while its card GET
// is pending; releasing the stale GET must reconcile against changeList and refetch once.
const afterFirstAdopt = await readCard("adopt-race");
const secondProposal = await revise(afterFirstAdopt, "Second proposal adopted by another session.", "Second adopted outcome");
expect(!!secondProposal.proposed_revision, "second proposal was not created");
await until(
  () => page.$("#highbay-adopt-proposal") && page.text(".highbay-change-workspace").includes(secondProposal.proposed_revision.summary),
  "Tab A did not display second proposal"
);
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-open-change-adopt-race"), "Board did not show adopt-race for F19b");
await control(origin, "answer-later", { key: "GET /changes/adopt-race" });
page.$("#highbay-open-change-adopt-race").click();
await until(
  () => page.requests.some((r) => r.method === "GET" && r.path === "/changes/adopt-race" && r.status === undefined),
  "Tab A pre-adoption GET /changes/adopt-race did not start"
);
await control(origin, "act", { key: "other-session-adopts-second-proposal" });
await until(
  () =>
    page.sent("GET", "/changes").some(
      (r) =>
        r.status === 200 &&
        JSON.parse(r.answer).changes.find((c) => c.change_id === "adopt-race")?.request_revision !==
          afterFirstAdopt.request_revision &&
        JSON.parse(r.answer).changes.find((c) => c.change_id === "adopt-race")?.proposed_revision === undefined
    ),
  "Tab A did not receive updated ChangeList after other session adopted"
);
await control(origin, "hold", { key: "GET /change-updates" });
const cardReadsBeforeRelease = page.sent("GET", "/changes/adopt-race").length;
await control(origin, "release", { key: "GET /changes/adopt-race" });
await until(
  () =>
    page.sent("GET", "/changes/adopt-race").length > cardReadsBeforeRelease &&
    !page.requests.some((r) => r.method === "GET" && r.path === "/changes/adopt-race" && r.status === undefined),
  "Tab A did not reconcile and refetch after releasing stale cross-session GET /changes/adopt-race"
);
await sleep(40);
expect(
  !page.$("#highbay-adopt-proposal") && !page.text("#highbay-revision-banner").includes("Updated plan ready"),
  "cross-session pre-adoption GET /changes/adopt-race resurrected already-adopted proposal"
);
await control(origin, "release", { key: "GET /change-updates" });

// F2 check on Kanban board: confirmed card with passed latest_verification, no open_build,
// not_started build, and empty build_queue stays in Planning (never Ready to merge).
await control(origin, "act", { key: "unqueue-with-passed-run" });
page.$("#highbay-nav-changes").click();
await until(
  () => page.$("#highbay-board-card-adopt-race")?.dataset.column === "planning",
  "confirmed card with passed run and not_started build did not classify into planning: " +
    page.$("#highbay-board-card-adopt-race")?.dataset.column
);
page.close();
`)
	})

	t.Run("terminal-focus-view-only-and-split-restart", func(t *testing.T) {
		ps := startPageServer(t, pageControlPlane(t, Options{}))
		runPageScript(t, ps, nil, viewsPageScriptHelpers+`
// T3: Start with Architect !has_terminal, open Architect terminal chip, focus composer,
// then transition Architect to has_terminal=true and verify composer keeps focus.
await control(origin, "reply", {
  key: "GET /team",
  status: 200,
  body: {
    team: "term-team",
    channel: "#term-team",
    chorus_status: "connected",
    roles: [
      { role: "guide", handle: "guide-t", has_terminal: false, terminal_managed: false, state: "waiting", attention: "none", assignment: "no_work" },
    ],
    saved_choices: {},
    dismissed_notices: [],
  },
});
const page = await openPage(origin, { link: input.link });
const wsUrls = [];
page.win.WebSocket = class MockWebSocket {
  static OPEN = 1;
  constructor(url) {
    this.url = String(url);
    this.readyState = 1;
    wsUrls.push(this.url);
  }
  addEventListener() {}
  send() {}
  close() {}
};

await until(() => page.$("#highbay-header-role-guide"), "Architect header chip did not render");
expect(!page.$("#highbay-rail-terminal-guide"), "Architect rail header rendered duplicate Terminal button");
page.$("#highbay-header-role-guide").click();
await until(() => page.$("#highbay-terminal-drawer"), "clicking Architect chip did not open terminal drawer");
expect(
  !page.$("#highbay-terminal-tab-builder") && !page.$("#highbay-terminal-tab-test_writer"),
  "unassigned Builder/Tester tabs rendered in terminal toolbar before any build"
);
// Clicking the already-selected Studio Bar agent pill toggles the terminal closed, then back open.
page.$("#highbay-header-role-guide").click();
await until(() => !page.$("#highbay-terminal-drawer"), "clicking active Architect chip did not toggle terminal drawer closed");
page.$("#highbay-header-role-guide").click();
await until(() => page.$("#highbay-terminal-drawer"), "clicking Architect chip again did not reopen terminal drawer");
const sash = page.$("#highbay-terminal-resize");
expect(
  sash?.getAttribute("role") === "separator" &&
    sash?.getAttribute("aria-controls") === "highbay-terminal-drawer",
  "terminal resize sash with role=separator and aria-controls did not render"
);
expect(
  page.$("#highbay-terminal-tab-guide")?.getAttribute("aria-controls") === "highbay-terminal-panel-guide" &&
    Boolean(page.$("#highbay-terminal-panel-guide")),
  "active terminal tab did not link aria-controls to rendered tabpanel"
);
// Exercise Expand -> ArrowUp -> Compact and Home -> Compact without inverted shrinkage.
const expandBtn = page.$("#highbay-terminal-expand");
expect(expandBtn.textContent.trim() === "Expand" && expandBtn.getAttribute("aria-pressed") === "false", "initial terminal expand state wrong");
expandBtn.click();
await until(
  () => page.$("#highbay-terminal-expand").textContent.trim() === "Compact" && page.$("#highbay-terminal-expand").getAttribute("aria-pressed") === "true",
  "clicking Expand did not switch to Compact"
);
const expandedNow = Number(page.$("#highbay-terminal-resize").getAttribute("aria-valuenow"));
page.$("#highbay-terminal-resize").dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true }));
await until(
  () => Number(page.$("#highbay-terminal-resize").getAttribute("aria-valuenow")) > expandedNow,
  "ArrowUp on terminal resize sash did not increase height"
);
expect(
  page.$("#highbay-terminal-expand").textContent.trim() === "Compact" &&
    page.$("#highbay-terminal-expand").getAttribute("aria-pressed") === "true",
  "ArrowUp above expanded height flipped Compact back to Expand"
);
page.$("#highbay-terminal-expand").click();
await until(
  () =>
    page.$("#highbay-terminal-expand").textContent.trim() === "Expand" &&
    Number(page.$("#highbay-terminal-resize").getAttribute("aria-valuenow")) < expandedNow,
  "clicking Compact after custom taller height did not return to default height"
);
page.$("#highbay-terminal-resize").dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Home", bubbles: true }));
await until(
  () => page.$("#highbay-terminal-expand").textContent.trim() === "Compact" && page.$("#highbay-terminal-expand").getAttribute("aria-pressed") === "true",
  "Home resize to max height did not mark terminal as Compact"
);
page.$("#highbay-terminal-expand").click();
await until(
  () => page.$("#highbay-terminal-expand").textContent.trim() === "Expand",
  "clicking Compact after Home max height did not restore default height"
);

const composer = page.$("#highbay-composer-input");
composer.focus();
page.type(composer, "Drafting while Architect terminal starts");
expect(page.doc.activeElement === composer, "composer did not hold focus");

// Now Architect gets an attached terminal + Builder managed (needs_you) + Tester managed; verify composer keeps focus (T3).
for (let i = 0; i < 2; i++) {
  await control(origin, "reply", {
    key: "GET /team",
    status: 200,
    body: {
      team: "term-team",
      channel: "#term-team",
      chorus_status: "connected",
      roles: [
        { role: "guide", handle: "guide-t", has_terminal: true, terminal_managed: false, state: "waiting", attention: "none", assignment: "no_work" },
        { role: "builder", handle: "builder-t", has_terminal: true, terminal_managed: true, state: "needs_you", attention: "permission", assignment: "nothing_owed" },
        { role: "test_writer", handle: "tester-t", has_terminal: true, terminal_managed: true, state: "working", attention: "none", assignment: "nothing_owed" },
      ],
      saved_choices: {
        builder: { client: "codex", program: "/bin/codex", yolo: false },
      },
      dismissed_notices: [],
    },
  });
}
await control(origin, "reply", {
  key: "GET /team/agent-options",
  status: 200,
  body: {
    build_roles: ["builder", "test_writer"],
    agents: [
      { client: "codex", program: "/bin/codex", title: "Codex", models: [], efforts: [], model_supported: false, thinking_supported: false, yolo_supported: true },
    ],
  },
});
for (const role of ["guide", "builder", "test_writer"]) {
  for (let i = 0; i < 3; i++) {
    await control(origin, "reply", {
      key: "POST /team/roles/" + role + "/terminal-ticket",
      status: 201,
      body: { ticket: "ticket-" + role + "-000000" + i, expires_at: "2026-11-28T12:00:00Z" },
    });
  }
}
await propose("trigger-team-reload", "Trigger team reload.", "Reloaded");
await until(
  () =>
    page.$("#highbay-terminal-drawer")?.dataset.role === "builder" &&
    page.sent("POST", "/team/roles/builder/terminal-ticket").length >= 1,
  "needs_you Builder transition did not switch terminal drawer to Builder"
);
expect(
  page.doc.activeElement === composer,
  "needs_you terminal transition stole focus from composer into terminal"
);
expect(
  page.$("#highbay-terminal-needs-input-builder") &&
    page.text("#highbay-terminal-needs-input-builder").includes("Waiting for your input"),
  "needs_you managed terminal did not render Waiting for your input guidance"
);
expect(
  !page.$("#highbay-terminal-interrupt") &&
    !page.$("#highbay-terminal-restart") &&
    !page.$("#highbay-terminal-stop"),
  "managed terminal toolbar still rendered Interrupt, Restart, or Stop controls"
);

// T7: Switch to user-attached Architect (terminal_managed=false): attaches with observe=true, shows View only,
// and keeps process controls absent from the toolbar.
page.$("#highbay-terminal-tab-guide").click();
await until(
  () =>
    page.sent("POST", "/team/roles/guide/terminal-ticket").length >= 1 &&
    wsUrls.some((u) => u.includes("/team/roles/guide/terminal") && u.includes("observe=true")),
  "user-attached terminal did not connect with observe=true: " + JSON.stringify(wsUrls)
);
expect(
  page.$("#highbay-terminal-readonly-guide") &&
    page.text("#highbay-terminal-readonly-guide").includes("View only"),
  "user-attached terminal did not render View only status note"
);
expect(
  !page.$("#highbay-terminal-interrupt") &&
    !page.$("#highbay-terminal-restart") &&
    !page.$("#highbay-terminal-stop"),
  "user-attached terminal toolbar rendered process controls"
);

// T4: Switch back to Builder (managed), enable Split view (which pairs active Builder + active Tester),
// restart Builder from Choose agent / model, and verify secondary Tester pane is NOT re-ticketed.
page.$("#highbay-terminal-tab-builder").click();
const testerTicketsBeforeSplit = page.sent("POST", "/team/roles/test_writer/terminal-ticket").length;
page.$("#highbay-terminal-split").click();
await until(
  () => page.sent("POST", "/team/roles/test_writer/terminal-ticket").length === testerTicketsBeforeSplit + 1,
  "Split view did not mount active Tester secondary pane"
);
const builderTicketsBeforeRestart = page.sent("POST", "/team/roles/builder/terminal-ticket").length;
const secondaryTicketsBeforeRestart = page.sent("POST", "/team/roles/test_writer/terminal-ticket").length;
await control(origin, "reply", {
  key: "POST /team/roles/builder/restart",
  status: 204,
});
page.$("#highbay-more-menu").open = true;
page.$("#highbay-open-agent-settings").click();
await until(() => page.$("#highbay-settings-restart-builder"), "Builder restart button did not render in settings modal");
page.$("#highbay-settings-restart-builder").click();
await until(
  () =>
    page.sent("POST", "/team/roles/builder/restart").length === 1 &&
    page.sent("POST", "/team/roles/builder/terminal-ticket").length === builderTicketsBeforeRestart + 1,
  "restarting Builder from settings did not reconnect Builder pane"
);
await sleep(80);
expect(
  page.sent("POST", "/team/roles/test_writer/terminal-ticket").length === secondaryTicketsBeforeRestart,
  "restarting Builder in Split view unexpectedly re-mounted secondary Tester terminal pane"
);
// Close settings modal, then drop worker terminals with no open build: terminalRole normalizes back to guide
// so Architect Studio Bar pill reflects open drawer and dead Builder/Tester tabs disappear together.
Array.from(page.$$("#highbay-agent-settings-dialog button")).find((b) => b.textContent.trim() === "Done").click();
for (let i = 0; i < 4; i++) {
  await control(origin, "reply", {
    key: "GET /team",
    status: 200,
    body: {
      team: "term-team",
      channel: "#term-team",
      chorus_status: "connected",
      roles: [
        { role: "guide", handle: "guide-t", has_terminal: true, terminal_managed: false, state: "waiting", attention: "none", assignment: "no_work" },
        { role: "builder", handle: "builder-t", has_terminal: false, terminal_managed: true, state: "ended", attention: "none", assignment: "no_work" },
        { role: "test_writer", handle: "tester-t", has_terminal: false, terminal_managed: true, state: "ended", attention: "none", assignment: "no_work" },
      ],
      saved_choices: {},
      dismissed_notices: [],
    },
  });
}
await propose("trigger-post-build-cleanup", "Trigger team cleanup.", "Cleaned");
await until(
  () =>
    page.$("#highbay-terminal-drawer")?.dataset.role === "guide" &&
    page.$("#highbay-header-role-guide")?.getAttribute("aria-pressed") === "true" &&
    !page.$("#highbay-terminal-tab-builder"),
  "ending idle worker terminals without open_build did not normalize terminalRole back to guide"
);
page.close();
`)
	})
}

// TestViewsPageQuestionsChecklistCustomAnswerExplanationAndReadiness verifies
// the reworked Questions UX end to end:
//  1. On-demand explanation disclosure (More info / Less info).
//  2. Automatic debounced revise_answers with inline Retry on failure,
//     persistent Updating plan… state from pending_answers, and clean 1-line
//     settlement when revise_change implements the choice without false-positive
//     preserved-draft banners.
//  3. Inline custom-answer entry remaining visibly displayed both while
//     processing and after revise_change lands, reaching ✓ Plan ready.
//  4. Compact Saved from your earlier draft bar with one-click Use my edit
//     recovery on genuine concurrent example collisions.
func TestViewsPageQuestionsChecklistCustomAnswerExplanationAndReadiness(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{snapshot: pageTeamSnapshot("ready")}
	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: team}})
	ps := startPageServer(t, cp)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+`
const card = await propose("chg-questions", "Automate customer refund routing.", "Auto-approved", {
  ambiguities: [
    {
      question: "Does the $50 limit include tax?",
      explanation: "Counting tax lowers the effective merchandise cap in high-tax states.",
      options: ["subtotal_only", "total_with_tax"],
      draft_option: "subtotal_only",
    },
    {
      question: "How should refunds settle?",
      options: ["Original payment", "Manual check"],
      draft_option: "Original payment",
    },
  ],
});
const q1 = card.ambiguities[0].id;
const q2 = card.ambiguities[1].id;

const page = await openPage(origin, { link: input.link });
await until(
  () => page.$(".highbay-change-workspace")?.dataset.changeId === "chg-questions",
  "chg-questions did not open"
);
expect(
  page.text("#highbay-plan-status-badge").includes("2 questions left"),
  "initial status badge did not report 2 questions left"
);

// 1. On-demand More info / Less info toggle for explanation.
const infoBtn = page.$("#highbay-question-info-btn-" + q1);
const infoBox = page.$("#highbay-question-info-" + q1);
checkControl(page, infoBtn, "More info button");
expect(
  infoBtn.getAttribute("aria-expanded") === "false" && infoBox.hasAttribute("hidden"),
  "explanation was expanded by default"
);
infoBtn.click();
await until(
  () =>
    infoBtn.getAttribute("aria-expanded") === "true" &&
    !infoBox.hasAttribute("hidden") &&
    page.text("#highbay-question-info-" + q1).includes("Counting tax lowers"),
  "More info did not reveal explanation"
);
infoBtn.click();
await until(
  () => infoBtn.getAttribute("aria-expanded") === "false" && infoBox.hasAttribute("hidden"),
  "Less info did not hide explanation"
);

// 2. Non-draft option triggers debounced revise_answers, shows Retry on 503 failure, and settles cleanly after revise_change.
await control(origin, "reply", {
  key: "POST /team/messages",
  status: 503,
  body: { id: "err1", name: "team_unavailable", message: "Chorus temporarily unreachable.", temporary: true, timeout: false, fault: true },
});
page.$('[data-ambiguity-id="' + q1 + '"][data-option="total_with_tax"]').click();
await until(
  () => page.$("#highbay-retry-question-" + q1) && page.text("#highbay-question-" + q1).includes("Chorus temporarily unreachable"),
  "failed revise_answers send did not render inline Retry"
);
expect(
  page.text('#highbay-section-nav a[href="#highbay-questions-section"]').includes("!") &&
    !page.text('#highbay-section-nav a[href="#highbay-questions-section"]').includes("✓"),
  "Questions nav pill showed settled checkmark while a question send error was active: " +
    page.text('#highbay-section-nav a[href="#highbay-questions-section"]')
);
const getsBeforeRetry = page.sent("GET", "/changes/chg-questions").length;
page.$("#highbay-retry-question-" + q1).click();
await until(
  () =>
    page.sent("POST", "/team/messages").filter((r) => r.status === 201).length === 1 &&
    page.sent("GET", "/changes/chg-questions").length > getsBeforeRetry &&
    page.$("#highbay-question-" + q1)?.dataset.updating === "true" &&
    Boolean(page.$("#highbay-resend-question-" + q1)) &&
    page.$("#highbay-confirm-intent")?.disabled === true,
  "Retry did not re-send revise_answers, render Resend, and keep Agree disabled after settle"
);
const afterQ1Send = await readCard("chg-questions");
expect(
  afterQ1Send.pending_answers?.[q1] === "total_with_tax",
  "server did not record pending_answers for q1: " + JSON.stringify(afterQ1Send)
);

// 3. Inline custom answer on q2 displays immediately while processing and stays displayed after revise_change lands.
const customText = "Store credit under $100";
const customInput = page.$("#highbay-custom-answer-" + q2);
expect(customInput, "inline custom answer input missing on q2");
page.type(customInput, customText);
await until(
  () => page.$("#highbay-apply-custom-" + q2) && !page.$("#highbay-apply-custom-" + q2).disabled,
  "Apply button did not enable after typing custom answer"
);
page.$("#highbay-apply-custom-" + q2).click();
await until(
  () =>
    page.sent("POST", "/team/messages").filter((r) => r.status === 201).length === 2 &&
    page.$("#highbay-question-" + q2)?.dataset.updating === "true" &&
    page.$("#highbay-custom-answer-" + q2)?.value === customText &&
    page.$("#highbay-confirm-intent")?.disabled,
  "custom answer did not display immediately with Updating plan state"
);
// Clearing an active custom answer input stays empty instead of snapping back to customText.
page.type(page.$("#highbay-custom-answer-" + q2), "");
expect(
  page.$("#highbay-custom-answer-" + q2)?.value === "",
  "clearing active custom answer input snapped back to previous custom text"
);
page.type(page.$("#highbay-custom-answer-" + q2), customText);
const reloadedWhilePending = await openPage(origin, { link: input.link + "-pending" });
await until(
  () =>
    reloadedWhilePending.$(".highbay-change-workspace")?.dataset.changeId === "chg-questions" &&
    reloadedWhilePending.$("#highbay-question-" + q2)?.dataset.updating === "true" &&
    reloadedWhilePending.$("#highbay-custom-answer-" + q2)?.value === customText,
  "reloaded page did not preserve custom pending_answers in input and Updating plan state"
);
reloadedWhilePending.close();

// Architect revises the Change Card implementing both total_with_tax and the custom answer.
const latestBeforeRevise = await readCard("chg-questions");
const revised = await revise(latestBeforeRevise, "Automate refund routing with tax and store credit.", "Store credit issued", {
  ambiguities: [
    {
      question: "Does the $50 limit include tax?",
      explanation: "Counting tax lowers the effective merchandise cap in high-tax states.",
      options: ["subtotal_only", "total_with_tax"],
      draft_option: "total_with_tax",
    },
    {
      question: "How should refunds settle?",
      options: ["Original payment", "Manual check", customText],
      draft_option: customText,
    },
  ],
});
expect(revised.draft_answers?.[q1] === "total_with_tax" && revised.draft_answers?.[q2] === customText, "revised card did not carry draft_answers");
await until(
  () =>
    page.$("#highbay-question-" + q1)?.classList.contains("highbay-question-folded") &&
    page.$("#highbay-question-" + q2)?.classList.contains("highbay-question-folded") &&
    page.text("#highbay-question-" + q2).includes(customText) &&
    page.text("#highbay-plan-status-badge").includes("Plan ready") &&
    page.text("#highbay-agree-bar").includes("Plan ready") &&
    !page.$("#highbay-confirm-intent").disabled,
  "revised plan did not fold both settled answers with custom answer displayed and Plan ready enabled"
);
expect(
  !page.$("#highbay-preserved-draft"),
  "answering questions triggered a false-positive preserved-draft banner"
);

// 3a. Settled card: choosing a non-draft_option on q1 while q2 stays settled keeps Agree disabled
//     with "Updating plan…" even after POST /changes/chg-questions/answers finishes (#238a).
const changeQ1Btn = page.$('#highbay-question-' + q1 + ' button[aria-label^="Change"]');
expect(changeQ1Btn, "Change button missing on folded q1");
changeQ1Btn.click();
await until(() => page.$('#highbay-question-' + q1 + ' [data-option="subtotal_only"]'), "q1 did not expand");
const ansSentBefore238a = page.sent("POST", "/team/messages").length;
page.$('#highbay-question-' + q1 + ' [data-option="subtotal_only"]').click();
await until(
  () =>
    page.sent("POST", "/team/messages").length === ansSentBefore238a + 1 &&
    page.sent("POST", "/team/messages")[ansSentBefore238a].status === 201 &&
    Boolean(page.$("#highbay-resend-question-" + q1)) &&
    page.$("#highbay-question-" + q1)?.dataset.updating === "true" &&
    page.$("#highbay-confirm-intent")?.disabled &&
    page.text("#highbay-confirm-intent").includes("Updating plan"),
  "settled card re-enabled Agree while q1 awaited Architect revision after answers sync completed"
);
const ansSentRestore = page.sent("POST", "/team/messages").length;
page.$('#highbay-question-' + q1 + ' [data-option="total_with_tax"]').click();
await until(
  () =>
    page.sent("POST", "/team/messages").length === ansSentRestore + 1 &&
    !page.$("#highbay-confirm-intent").disabled &&
    page.text("#highbay-agree-bar").includes("Plan ready"),
  "reverting q1 back to settled draft_option did not restore Plan ready"
);

// 3b. Typing unapplied custom text on a settled question disables Agree, drops green ✓ from Questions nav pill,
//     survives Board navigation, and blank/user-added examples stay accurate across revisions.
const changeQ2Btn = page.$('#highbay-question-' + q2 + ' button[aria-label^="Change"]');
expect(changeQ2Btn, "Change button missing on folded q2");
changeQ2Btn.click();
await until(() => page.$("#highbay-custom-answer-" + q2), "q2 did not expand on Change click");
page.type(page.$("#highbay-custom-answer-" + q2), "Wire transfer");
await until(
  () =>
    page.$("#highbay-confirm-intent")?.disabled &&
    page.text("#highbay-plan-status-badge").includes("Apply custom answer") &&
    page.text("#highbay-agree-bar").includes("Apply custom answer") &&
    !page.text('#highbay-section-nav a[href="#highbay-questions-section"]').includes("✓") &&
    page.$("#highbay-apply-custom-" + q2)?.textContent.trim() === "Apply",
  "unapplied custom answer left Agree enabled, kept green ✓ on Questions pill, or showed Plan ready"
);
expect(page.beforeUnload(), "unapplied custom answer did not arm beforeunload");
page.$("#highbay-nav-changes").click();
await until(() => page.$("#highbay-kanban-board"), "Board did not open");
page.$("#highbay-open-change-chg-questions").click();
await until(
  () =>
    page.$("#highbay-custom-answer-" + q2)?.value === "Wire transfer" &&
    page.$("#highbay-confirm-intent")?.disabled,
  "Board round-trip lost unapplied custom answer text"
);
page.type(page.$("#highbay-custom-answer-" + q2), customText);
await until(
  () =>
    !page.$("#highbay-confirm-intent").disabled &&
    page.text("#highbay-agree-bar").includes("Plan ready"),
  "restoring custom input to settled answer did not re-enable Agree"
);

page.$("#highbay-add-example").click();
await until(
  () =>
    page.$("#highbay-confirm-intent")?.disabled &&
    page.text("#highbay-agree-bar").includes("Complete every example") &&
    !page.text("#highbay-agree-bar").includes("Plan ready"),
  "blank added example still showed Plan ready in Agree bar"
);
const addedInputs = page.$$('#highbay-examples-section input[data-field="scenario"]');
const newExId = addedInputs[addedInputs.length - 1].getAttribute("data-example-id");
page.type(page.$('input[data-example-id="' + newExId + '"][data-field="scenario"]'), "VIP refund");
page.type(page.$('input[data-example-id="' + newExId + '"][data-field="input_summary"]'), "$120 VIP order");
page.type(page.$('input[data-example-id="' + newExId + '"][data-field="expected_outcome"]'), "Manager notified");
await until(() => !page.$("#highbay-confirm-intent").disabled, "completed user-added example did not re-enable Agree");

// 4. Genuine concurrent example edit collision shows compact Saved from your earlier draft bar with Use my edit,
//    while non-colliding user-added examples stay in Examples.
const exId = revised.examples[0].id;
page.$("#highbay-edit-example-" + exId).click();
await until(
  () => page.$('input[data-example-id="' + exId + '"][data-field="expected_outcome"]'),
  "example editor did not open"
);
page.type(
  page.$('input[data-example-id="' + exId + '"][data-field="expected_outcome"]'),
  "Instant store credit with email receipt"
);
const postCollisionRev = await revise(revised, "Automate refund routing with manager audit.", "Manager audit logged", {
  ambiguities: revised.ambiguities.map(({ question, explanation, options, draft_option }) => ({
    question,
    ...(explanation ? { explanation } : {}),
    options,
    draft_option,
  })),
});
await until(
  () =>
    page.$("#highbay-preserved-draft") &&
    page.text("#highbay-preserved-draft").includes("Saved from your earlier draft") &&
    !page.text("#highbay-preserved-draft").includes("Your unsaved notes were kept") &&
    !page.text("#highbay-preserved-draft").includes("VIP refund") &&
    page.text("#highbay-examples-section").includes("VIP refund"),
  "concurrent example collision did not show compact bar or evicted non-colliding user-added example"
);
const useMyEdit = Array.from(page.$$("#highbay-preserved-draft button")).find((b) =>
  b.textContent.includes("Use my edit")
);
expect(useMyEdit, "Saved from your earlier draft bar omitted Use my edit button");
useMyEdit.click();
await until(
  () =>
    !page.$("#highbay-preserved-draft") &&
    page.$('input[data-example-id="' + exId + '"][data-field="expected_outcome"]')?.value ===
      "Instant store credit with email receipt",
  "Use my edit did not restore the example edit in place and clear the bar"
);

// 5. On a confirmed Change Card, pending_answers keeps #highbay-agree-bar (Updating plan…) visible,
//    and a 409 Conflict when a proposed_revision arrives terminates after 1 request without looping.
page.$("#highbay-confirm-intent").click();
await until(
  () => page.sent("POST", "/changes/confirm").filter((r) => r.status === 200).length === 1,
  "Agree did not confirm chg-questions"
);
await until(
  () =>
    !page.$("#highbay-agree-bar") &&
    page.$("#highbay-mode-building")?.getAttribute("aria-selected") === "true" &&
    !page.$("#highbay-questions-section"),
  "confirmed card with no unconfirmed edits did not switch to Building view and hide Agree bar"
);
page.$("#highbay-mode-plan").click();
await until(
  () =>
    page.$("#highbay-mode-plan")?.getAttribute("aria-selected") === "true" &&
    Boolean(page.$("#highbay-questions-section")),
  "clicking Agreed plan tab did not reveal planning sections"
);
const confirmedCard = await readCard("chg-questions");
const confirmedQ1 = confirmedCard.ambiguities[0].id;
const priorSentCount = page.sent("POST", "/team/messages").length;
const priorCardGets = page.sent("GET", "/changes/chg-questions").length;
page.$('#highbay-question-' + confirmedQ1 + ' button[aria-label^="Change"]').click();
await until(
  () => page.$('[data-ambiguity-id="' + confirmedQ1 + '"][data-option="subtotal_only"]'),
  "confirmed q1 did not expand on Change click"
);
page.$('[data-ambiguity-id="' + confirmedQ1 + '"][data-option="subtotal_only"]').click();
await until(
  () =>
    page.sent("POST", "/team/messages").length === priorSentCount + 1 &&
    page.sent("POST", "/team/messages")[priorSentCount].status === 201 &&
    page.sent("GET", "/changes/chg-questions").length > priorCardGets &&
    page.sent("GET", "/changes/chg-questions").every((r) => r.status === 200) &&
    page.$("#highbay-agree-bar") &&
    page.text("#highbay-agree-bar").includes("Updating plan") &&
    page.text("#highbay-plan-status-badge").includes("Updating plan"),
  "confirmed card hid #highbay-agree-bar or Updating plan status after pending_answers was recorded"
);
await sleep(20);

// Simulate Architect saving a proposed_revision right before revise_answers lands (real 409 Conflict).
await control(origin, "hold", { key: "GET /changes/chg-questions" });
page.type(page.$("#highbay-custom-answer-" + confirmedQ1), "Tax excluded over $25");
await until(() => !page.$("#highbay-apply-custom-" + confirmedQ1)?.disabled, "Apply did not enable on confirmed q1");
await revise(confirmedCard, "Proposed update on confirmed card.", "Updated outcome", {
  ambiguities: [
    {
      question: "Does the $50 limit include tax?",
      explanation: "Counting tax lowers the effective merchandise cap in high-tax states.",
      options: ["subtotal_only", "total_with_tax"],
      draft_option: "subtotal_only",
    },
    {
      question: "How should refunds settle?",
      options: ["Original payment", "Manual check", customText],
      draft_option: customText,
    },
  ],
});
const beforeConflictCount = page.sent("POST", "/team/messages").length;
page.$("#highbay-apply-custom-" + confirmedQ1).click();
await until(
  () =>
    page.sent("POST", "/team/messages").length > beforeConflictCount &&
    page.sent("POST", "/team/messages").slice(beforeConflictCount).every((r) => r.status === 409),
  "revise_answers against superseded revision did not receive 409 Conflict"
);
await control(origin, "release", { key: "GET /changes/chg-questions" });
await until(
  () =>
    page.sent("POST", "/team/messages").filter((r) => r.status === 409).length === 1 &&
    page.$("#highbay-revision-banner") &&
    page.text("#highbay-revision-banner").includes("Updated plan ready") &&
    page.$("#highbay-custom-answer-" + confirmedQ1)?.value === "Tax excluded over $25" &&
    page.$("#highbay-adopt-proposal")?.disabled,
  "409 Conflict on confirmed card did not preserve custom answer or left Use the new plan enabled"
);
await new Promise((r) => setTimeout(r, 600));
expect(
  page.sent("POST", "/team/messages").length === beforeConflictCount + 1,
  "409 Conflict triggered duplicate or looping POST /team/messages calls: " +
    String(page.sent("POST", "/team/messages").length - beforeConflictCount)
);
page.type(page.$("#highbay-custom-answer-" + confirmedQ1), "");
await until(
  () => !page.$("#highbay-adopt-proposal")?.disabled,
  "clearing preserved 409 custom answer did not enable Use the new plan"
);

// Preset non-draft answer rejected with 409 surfaces Use my answer in #highbay-preserved-draft and blocks adoption.
const propCard1 = await readCard("chg-questions");
await until(
  () => page.sent("GET", "/changes/chg-questions").every((r) => r.status === 200),
  "card reads did not settle before preset 409 test"
);
await sleep(20);
await control(origin, "hold", { key: "GET /changes/chg-questions" });
await revise(
  { ...propCard1, ...propCard1.proposed_revision, change_id: "chg-questions" },
  "Second proposed update on confirmed card.",
  "Updated outcome v2",
  {
    ambiguities: [
      {
        question: "Does the $50 limit include tax?",
        explanation: "Counting tax lowers the effective merchandise cap in high-tax states.",
        options: ["subtotal_only", "total_with_tax"],
        draft_option: "subtotal_only",
      },
      {
        question: "How should refunds settle?",
        options: ["Original payment", "Manual check", customText],
        draft_option: customText,
      },
    ],
  }
);
const beforePreset409 = page.sent("POST", "/team/messages").length;
if (page.$('#highbay-question-' + confirmedQ1 + ' button[aria-label^="Change"]')) {
  page.$('#highbay-question-' + confirmedQ1 + ' button[aria-label^="Change"]').click();
  await until(
    () => page.$('[data-ambiguity-id="' + confirmedQ1 + '"][data-option="total_with_tax"]'),
    "proposal q1 did not expand"
  );
}
page.$('[data-ambiguity-id="' + confirmedQ1 + '"][data-option="total_with_tax"]').click();
await until(
  () =>
    page.sent("POST", "/team/messages").length > beforePreset409 &&
    page.sent("POST", "/team/messages").slice(beforePreset409).every((r) => r.status === 409),
  "preset answer against superseded proposal did not receive 409 Conflict"
);
await control(origin, "release", { key: "GET /changes/chg-questions" });
await until(
  () =>
    page.$("#highbay-preserved-draft") &&
    page.text("#highbay-preserved-draft").includes("total_with_tax") &&
    page.$("#highbay-adopt-proposal")?.disabled,
  "409 on preset option did not preserve choice in #highbay-preserved-draft or left Use the new plan enabled"
);
const useMyAnswer = Array.from(page.$$("#highbay-preserved-draft button")).find((b) =>
  b.textContent.includes("Use my answer")
);
expect(useMyAnswer, "preserved 409 preset answer omitted Use my answer button");
const beforeUseAnswerSend = page.sent("POST", "/team/messages").length;
useMyAnswer.click();
await until(
  () =>
    !page.$("#highbay-preserved-draft") &&
    page.sent("POST", "/team/messages").length === beforeUseAnswerSend + 1 &&
    page.sent("POST", "/team/messages")[beforeUseAnswerSend].status === 201,
  "Use my answer did not apply and send the preserved preset choice on the new revision"
);
page.close();
`)
}

// TestViewsPageConversationUX verifies the rethought Studio conversation experience:
// Moment-0 composer visibility, Maximize/Split view toggle + Escape + keyboard resize
// without extra localStorage keys, ArrowUp/ArrowDown shell-style history preserving
// the unsent live edit, + Attach menu (context + file upload with empty text),
// path-scrubbed attachment pills, live wave-dots activity row, and GFM rendering.
func TestViewsPageConversationUX(t *testing.T) {
	t.Parallel()
	team := &teamServiceFixture{
		snapshot: genhighbay.TeamSnapshot{
			Team: "chat-team", Channel: "#chat-team", ChorusStatus: "connected",
			Roles: []*genhighbay.TeamRoleState{
				{Role: "guide", Handle: "guide-chat", State: "waiting", Attention: "none", Assignment: "no_work"},
			},
		},
		conversation: genhighbay.TeamConversation{
			Team: "chat-team", Channel: "#chat-team", ChorusStatus: "connected",
			Messages: []*genhighbay.TeamMessage{},
		},
	}
	nextSeq := 0
	team.send = func(_ context.Context, p *genhighbay.SendTeamMessagePayload) (*genhighbay.TeamMessage, error) {
		team.mu.Lock()
		defer team.mu.Unlock()
		nextSeq++
		ctxSuffix := ""
		if refine, ok := p.Context.AsRefineChange(); ok {
			ctxSuffix = fmt.Sprintf(
				"\n\n**Revise this Change Card** (change `%s`, latest request revision `%s`): Update the draft for this request and submit a revised Change Card with revise_change.",
				refine.ChangeID, refine.RequestRevision,
			)
		}
		var text strings.Builder
		text.WriteString("@guide-chat ")
		if p.Text == "" && ctxSuffix != "" {
			text.WriteString(strings.TrimPrefix(ctxSuffix, "\n\n"))
		} else {
			text.WriteString(p.Text)
			text.WriteString(ctxSuffix)
		}
		if len(p.Attachments) > 0 {
			att := p.Attachments[0]
			if p.Text != "" || ctxSuffix != "" {
				text.WriteString("\n\n")
			}
			fmt.Fprintf(
				&text,
				"**Attached files** (read from disk if needed):\n- `%s` (%s, %d B) — saved at `/private/cache/attachments-secret/%s`",
				att.Name, att.MediaType, len(att.Data), att.Name,
			)
		}
		msg := &genhighbay.TeamMessage{
			ID:         fmt.Sprintf("#chat-team:%d", nextSeq),
			Target:     "#chat-team",
			Seq:        nextSeq,
			Sender:     "you-chat",
			SenderRole: "you",
			Text:       text.String(),
			ReplyTo:    p.ReplyTo,
			SentAtMs:   int64(1700000000000 + nextSeq*1000),
		}
		team.conversation.Messages = append(append([]*genhighbay.TeamMessage(nil), team.conversation.Messages...), msg)
		return msg, nil
	}

	cp := pageControlPlane(t, Options{Team: &TeamBinding{Owner: pageOwner, Service: team}})
	ps := startPageServer(t, cp)
	ps.act("guide-working", func() {
		team.mu.Lock()
		activity := "Reviewing spec.md"
		team.snapshot.Roles = []*genhighbay.TeamRoleState{
			{Role: "guide", Handle: "guide-chat", State: "working", Activity: &activity, Attention: "none", Assignment: "no_work"},
		}
		team.mu.Unlock()
	})
	ps.act("guide-replied", func() {
		team.mu.Lock()
		nextSeq++
		replyTo := nextSeq - 1
		team.snapshot.Roles = []*genhighbay.TeamRoleState{
			{Role: "guide", Handle: "guide-chat", State: "waiting", Attention: "none", Assignment: "no_work"},
		}
		team.conversation.Messages = append(append([]*genhighbay.TeamMessage(nil), team.conversation.Messages...), &genhighbay.TeamMessage{
			ID:         fmt.Sprintf("#chat-team:%d", nextSeq),
			Target:     "#chat-team",
			Seq:        nextSeq,
			Sender:     "guide-chat",
			SenderRole: "guide",
			ReplyTo:    &replyTo,
			Text:       "Updated the refund rule:\n\n| Tier | Cap |\n| --- | --- |\n| Auto | $50 |\n\n```go\nconst MaxAutoRefund = 50\n```",
			SentAtMs:   int64(1700000000000 + nextSeq*1000),
		})
		team.mu.Unlock()
	})

	runPageScript(t, ps, nil, viewsPageScriptHelpers+`
const page = await openPage(origin, { link: input.link });

// 1. Moment-0 welcome view keeps #highbay-composer-form visible and unsquished while keeping <= 1 primary button.
await until(
  () => page.state() === "welcome" && page.$("#highbay-composer-form") && page.$("#highbay-composer-input"),
  "Moment-0 welcome view hid or omitted #highbay-composer-form"
);
expect(
  page.$$("button.shadcn-btn-primary").length === 1 &&
    page.$("#highbay-welcome-submit")?.classList.contains("shadcn-btn-primary"),
  "Moment-0 did not keep Plan with Architect as sole primary button"
);

// 2. Resizer keyboard adjustment + Maximize / Split view + Escape without extra localStorage keys.
const resizer = page.$("#highbay-conversation-resizer");
expect(resizer && resizer.getAttribute("role") === "separator", "conversation resizer separator missing");
resizer.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true, cancelable: true }));
await until(
  () => page.$("#highbay-workspace-columns").style.getPropertyValue("--highbay-rail-user-w") !== "",
  "ArrowLeft on conversation resizer did not widen --highbay-rail-user-w"
);
resizer.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
await until(
  () => page.$("#highbay-workspace-columns").style.getPropertyValue("--highbay-rail-user-w") === "",
  "Enter on conversation resizer did not reset --highbay-rail-user-w"
);

const maxBtn = page.$("#highbay-conversation-maximize");
expect(maxBtn && maxBtn.getAttribute("aria-pressed") === "false", "Maximize button missing or pressed initially");
maxBtn.click();
await until(
  () =>
    page.$("#highbay-workspace-columns").dataset.rail === "maximized" &&
    page.$("#highbay-conversation-maximize").getAttribute("aria-pressed") === "true",
  "clicking Maximize did not switch workspace grid to data-rail=maximized"
);
expect(
  page.$$("button.shadcn-btn-primary").length <= 1,
  "Maximized chat exceeded single primary button invariant"
);
page.doc.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
await until(
  () =>
    page.$("#highbay-workspace-columns").dataset.rail === "open" &&
    page.$("#highbay-conversation-maximize").getAttribute("aria-pressed") === "false",
  "Escape did not restore Split view from maximized chat"
);
expect(
  page.win.localStorage.length === 1 && page.win.localStorage.getItem("highbay.session") !== null,
  "chat layout controls wrote extra keys to localStorage"
);

// 3. Propose a Change Card (auto-opens on 0 -> 1 transition), seed two user prompts, and verify ArrowUp/ArrowDown draft-preserving history.
await propose("chg-chat", "Build refund approvals with audit notes.", "Refund approved");
await until(
  () => page.$(".highbay-change-workspace")?.dataset.changeId === "chg-chat",
  "chg-chat workspace did not auto-open"
);

const sendPrompt = async (promptText) => {
  const before = page.sent("POST", "/team/messages").length;
  page.type(page.$("#highbay-composer-input"), promptText);
  await until(() => !page.$("#highbay-composer-send").disabled, "send button stayed disabled");
  page.$("#highbay-composer-send").click();
  await until(
    () =>
      page.sent("POST", "/team/messages").length === before + 1 &&
      page.sent("POST", "/team/messages")[before].status === 201 &&
      page.$("#highbay-composer-input").value === "",
    "prompt send did not complete and clear input"
  );
};

await sendPrompt("First question about refund limits");
await sendPrompt("Second question about retry backoff");

// Right after user message #2 with no Architect reply yet, activity row shows Preparing reply.
await until(
  () => page.text("#highbay-conversation-activity").includes("Preparing reply"),
  "post-send activity indicator did not show Preparing reply: " + page.text("#highbay-conversation-activity")
);

const inputEl = page.$("#highbay-composer-input");
inputEl.focus();
const unsentLive = "Unsent half-typed note";
page.type(inputEl, unsentLive);
inputEl.setSelectionRange(0, 0);

inputEl.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true, cancelable: true }));
await until(
  () =>
    inputEl.value === "Second question about retry backoff" &&
    page.text("#highbay-composer-history-hint").includes("History 2/2"),
  "first ArrowUp did not recall latest prompt with deduplicated History 2/2 count: " +
    page.text("#highbay-composer-history-hint")
);

inputEl.setSelectionRange(0, 0);
inputEl.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true, cancelable: true }));
await until(
  () =>
    inputEl.value === "First question about refund limits" &&
    page.text("#highbay-composer-history-hint").includes("History 1/2"),
  "second ArrowUp did not recall earlier prompt"
);

inputEl.setSelectionRange(inputEl.value.length, inputEl.value.length);
inputEl.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }));
await until(
  () => inputEl.value === "Second question about retry backoff",
  "first ArrowDown did not step forward in history"
);

inputEl.setSelectionRange(inputEl.value.length, inputEl.value.length);
inputEl.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }));
await until(
  () => inputEl.value === unsentLive && !page.$("#highbay-composer-history-hint"),
  "ArrowDown past newest history item did not restore saved unsent edit"
);

// Sending a recalled prompt restores the saved unsent draft (liveText) in the composer (#255.1).
inputEl.setSelectionRange(0, 0);
inputEl.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true, cancelable: true }));
await until(
  () => inputEl.value === "Second question about retry backoff",
  "ArrowUp before recalled send did not load recalled prompt"
);
const beforeRecalledSend = page.sent("POST", "/team/messages").length;
page.$("#highbay-composer-send").click();
await until(
  () =>
    page.sent("POST", "/team/messages").length === beforeRecalledSend + 1 &&
    page.sent("POST", "/team/messages")[beforeRecalledSend].status === 201 &&
    inputEl.value === unsentLive &&
    !page.$("#highbay-composer-history-hint"),
  "sending a recalled prompt erased the unsent live draft instead of restoring it: got " +
    JSON.stringify(inputEl.value)
);
page.type(inputEl, "");

// When the Architect answers by revising the Change Card directly without a chat message,
// the Preparing reply activity indicator clears immediately (#254).
const chatCardBeforeRevise = await readCard("chg-chat");
await revise(chatCardBeforeRevise, "Build refund approvals with audit notes and retry backoff.", "Refund approved");
await until(
  () => !page.$("#highbay-conversation-activity"),
  "Preparing reply stayed stuck after Architect revised the Change Card directly"
);

// 4. + Attach menu attaches plan context + file upload with empty text, scrubs paths, and updates live activity.
page.$("#highbay-composer-attach-btn").click();
await until(() => page.$("#highbay-composer-attach-menu"), "clicking + Attach did not open menu");
const changeCtxBtn = page.$('#highbay-composer-attach-menu [data-context-key="change:chg-chat"]');
expect(changeCtxBtn, "+ Attach menu omitted current Change context option");
changeCtxBtn.click();
await until(
  () => !page.$("#highbay-composer-attach-menu") && page.$("#highbay-composer-context-chip"),
  "selecting Change context did not close menu and render context chip"
);

const fileInput = page.$("#highbay-composer-file-input");
const specFile = new page.win.File([" Refund ceiling is $50 "], "spec.md", { type: "text/markdown" });
Object.defineProperty(fileInput, "files", {
  configurable: true,
  value: [specFile],
});
fileInput.dispatchEvent(new page.win.Event("change", { bubbles: true }));
await until(
  () =>
    page.$('.highbay-composer-attachment-chip[data-attachment-name="spec.md"]') &&
    !page.$("#highbay-composer-send").disabled,
  "selecting file attachment with empty text did not render chip or enable Send"
);

await control(origin, "act", { key: "guide-working" });
const beforeAttSend = page.sent("POST", "/team/messages").length;
page.$("#highbay-composer-send").click();
await until(
  () =>
    page.sent("POST", "/team/messages").length === beforeAttSend + 1 &&
    page.sent("POST", "/team/messages")[beforeAttSend].status === 201,
  "attachment-only message did not post with 201"
);
const postedBody = page.sent("POST", "/team/messages")[beforeAttSend].body;
expect(
  postedBody.text === "" &&
    Array.isArray(postedBody.attachments) &&
    postedBody.attachments.length === 1 &&
    postedBody.attachments[0].name === "spec.md" &&
    postedBody.attachments[0].media_type === "text/markdown" &&
    typeof postedBody.attachments[0].data === "string" &&
    postedBody.attachments[0].data.length > 0,
  "POST /team/messages payload did not carry base64 attachment: " + JSON.stringify(postedBody)
);

await until(
  () =>
    page.text("#highbay-conversation-messages").includes("spec.md") &&
    page.text("#highbay-conversation-activity").includes("Architect · Reviewing spec.md…"),
  "attachment pill or live Architect working step did not render"
);
expect(
  !page.text("#highbay-conversation-panel").includes("/private/cache/attachments-secret"),
  "Studio leaked internal attachment filesystem path into conversation DOM"
);

// 5. Architect replies with GFM code + table and returns to waiting -> activity clears cleanly.
await control(origin, "act", { key: "guide-replied" });
await propose("chg-chat-ping", "Trigger wait refresh.", "Done");
await until(
  () =>
    !page.$("#highbay-conversation-activity") &&
    Boolean(page.$(".highbay-md-table")) &&
    Boolean(page.$(".highbay-md-code-block")),
  "Architect reply did not clear live activity row or render GFM table and code block"
);
page.close();
`)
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
