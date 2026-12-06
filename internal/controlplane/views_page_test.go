// This file drives the views page's own parts around the Studio through the
// requests the page sends to the real generated HTTP API: the served
// script's policy, reading the list of changes again after a failure,
// zero-noise idle waiting reads, the conversation with the team (drafts per
// subject, revision-bound context, attachments and history), the terminals,
// and Support info. The Studio's own requests are driven in
// views_studio_page_test.go and views_studio_landing_test.go.
package controlplane

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// viewsPageScriptHelpers defines shared JavaScript helpers for driving the
// generated HTTP API as the Architect ("guide"), checking accessible buttons,
// and finding and opening changes in the Studio.
const viewsPageScriptHelpers = `
// shows reports whether the Studio shows subject, read: a change's ID, or
// "repository_head" for the design in the repository.
function shows(page, subject) {
  return page.$('.studio[data-subject="' + subject + '"]') !== null;
}
// openChange opens changeId from the Studio's Workstreams drawer, once the
// Studio offers it, and waits until the Studio shows the change.
async function openChange(page, changeId) {
  await until(() => page.$(".studio-workstreams"), "the Studio offered no Workstreams to open " + changeId + " from");
  if (!page.$(".studio-workstreams-drawer")) {
    page.$(".studio-workstreams").click();
  }
  await until(
    () => page.$('.studio-workstreams-drawer .studio-change[data-change-id="' + changeId + '"] .studio-change-open'),
    changeId + " is not listed in Workstreams"
  );
  page.$('.studio-workstreams-drawer .studio-change[data-change-id="' + changeId + '"] .studio-change-open').click();
  await until(() => shows(page, changeId), "the Studio did not open " + changeId);
}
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

// TestViewsPageWaitsBeforeReadingAFailedListAgain makes the server announce a
// change and then refuse the list read that follows: the page shows the error,
// backs off rather than polling in a tight loop, and recovers cleanly, with
// the Studio opening the project's only change.
func TestViewsPageWaitsBeforeReadingAFailedListAgain(t *testing.T) {
	t.Parallel()
	cp := pageControlPlane(t, Options{})
	ps := startPageServer(t, cp)
	runPageScript(t, ps, nil, viewsPageScriptHelpers+`
const page = await openPage(origin, { link: input.link });
await until(
  () => shows(page, "repository_head") && page.$(".studio-welcome"),
  "the empty project did not show the Studio's welcome"
);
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
await until(() => shows(page, "chg-first"), "the list did not recover after retry wait", 8000);
expect(!page.$("#highbay-change-list-error"), "the list error stayed visible after recovery");
await until(
  () => page.status() === "This page is up to date with the Highbay server again.",
  "the status line did not announce recovery: " + page.status()
);
page.close();
`)
}

// TestViewsPageIdleAddsNothingToDiagnostics keeps a page open with nothing
// changing across several waiting reads and checks that the page reads
// neither the list nor the change the Studio shows again, and that
// list_traces history does not grow while exported OpenTelemetry spans
// remain intact.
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
await until(() => shows(page, "chg-idle"), "the Studio did not open the project's only change");
await until(() => page.sent("GET", "/change-updates").length >= 1, "the page did not open wait_for_changes");
// The Studio reads the change it shows with get_change and its Studio
// snapshot; an idle page asks for neither again.
const snapshots = page.sent("GET", "/studio/snapshot").length;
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
  page.sent("GET", "/changes").length === 1 &&
    page.sent("GET", "/changes/chg-idle").length === 1 &&
    page.sent("GET", "/studio/snapshot").length === snapshots,
  "an idle page re-read the list or the change the Studio shows"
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
await until(() => shows(page, "chg-refresh"), "the Studio did not open the project's only change");
await until(() => page.sent("GET", "/change-updates").length >= 1, "the page did not open wait_for_changes");
// The change's details, with the examples it is checked against, open from
// the bar's change switcher and stay open while the change is revised.
page.$(".studio-workstreams").click();
await until(
  () => page.$('.studio[data-subject="chg-refresh"] .studio-change-details .studio-overview-examples'),
  "the change switcher did not open the change's details"
);
const before = new Set((await history()).map((span) => span.span_id));
const lists = answered(page, "/changes");
const cards = answered(page, "/changes/chg-refresh");
for (const outcome of ["Manager approval", "Manager approval within a day", "Manager approval within an hour"]) {
  const reads = answered(page, "/changes/chg-refresh");
  card = await revise(card, "Route refunds over $50 to a manager.", outcome);
  await until(
    () =>
      answered(page, "/changes/chg-refresh") > reads &&
      page.text('.studio[data-subject="chg-refresh"] .studio-change-details .studio-overview-examples').includes(outcome),
    "the Studio did not show the revised change"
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

// TestViewsPageZeroPlumbingLeaksAndModals verifies that the conversation with
// the Architect, the Studio's bar and its Team rail never leak Chorus
// @handles, #channels, or terminal dimensions, and that Support info opens in
// a modal <dialog> from the Studio bar's menu.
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
// The Studio, not the frame it keeps while reading, must be on screen, so
// that its bar and Team rail (which names each agent) are checked too.
await until(
  () => shows(page, "repository_head") && page.$('.studio-role[data-role="builder"]'),
  "the Studio's Team rail did not list the Builder"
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

// TestViewsPageAgentPickerUsesModelEfforts checks the displayed choices for
// Claude Code's default and explicit models and keeps drafts on refresh.
func TestViewsPageAgentPickerUsesModelEfforts(t *testing.T) {
	ps := startPageServer(t, pageControlPlane(t, Options{}))
	runPageScript(t, ps, nil, `
const claude = {
  client: "claude", program: "/bin/claude", title: "Claude Code",
  catalog_status: "reported", sign_in_status: "unknown",
  model_supported: true, thinking_supported: true, yolo_supported: false,
  default_efforts: ["low", "high"],
  models: [
    { id: "default", display_name: "Default", efforts: ["low", "high"] },
    { id: "opus", display_name: "Opus", efforts: ["high", "max"], default_effort: "high" },
  ],
};
async function queueAgentReply(agent) {
  await control(origin, "reply", {
    key: "GET /team/agent-options",
    status: 200,
    body: { build_roles: ["builder", "test_writer"], agents: [agent] },
  });
}
await queueAgentReply(claude);
const page = await openPage(origin, { link: input.link });
await until(() => page.$("#highbay-more-menu"), "the workspace menu did not open");
page.$("#highbay-more-menu").open = true;
page.$("#highbay-open-agent-settings").click();

const model = () => page.$("#highbay-modal-guide-model");
const effort = () => page.$("#highbay-modal-guide-thinking");
const values = () => Array.from(effort()?.options ?? [], (option) => option.value).join(",");
await until(() => values() === ",low,high", "the default model did not offer low and high");
expect(model()?.value === "", "selecting Claude Code should leave its default model implicit");
effort().value = "low";
effort().dispatchEvent(new page.win.Event("change", { bubbles: true }));
page.type(model(), "my-model");
await until(() => values() === "" && effort().value === "", "a custom model should only offer client default effort");
page.type(model(), "opus");
await until(() => values() === ",high,max", "Opus should offer high and max");
expect(effort().options[0].textContent === "Client default (high)", "the reported default effort is missing");
effort().value = "max";
effort().dispatchEvent(new page.win.Event("change", { bubbles: true }));

await queueAgentReply({ ...claude, catalog_status: "unavailable", models: [] });
page.$("#highbay-agent-settings-refresh").click();
await until(() => values() === ",max", "a refreshed unavailable catalog should only keep the draft effort");
expect(model().value === "opus" && effort().value === "max", "a catalog refresh changed the draft");
page.close();
`)
}

// TestViewsPagePreservesScopedComposerAndNewRequestDrafts verifies that:
//  1. Completing an in-flight Architect send from change A never clears unsent
//     composer text typed on change B while A's request was in flight.
//  2. An unsent request typed in the Workstreams drawer's "+ New change" form
//     is kept, and the Studio stays on the change it shows, when another
//     session proposes an unrelated Change Card.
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
// With two changes and none chosen, the Studio shows the design in the
// repository.
await until(() => shows(page, "repository_head"), "the Studio did not show the design in the repository");
await openChange(page, "draft-b");
const unsentB = "Please keep the original tracking number on the carrier receipt.";
page.type(page.$("#highbay-composer-input"), unsentB);
expect(page.beforeUnload(), "typing on B did not arm the draft warning");

await openChange(page, "draft-a");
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

await openChange(page, "draft-b");
expect(page.$("#highbay-composer-input")?.value === unsentB, "B lost its draft before A completed");

const reads = page.sent("GET", "/changes").length;
await control(origin, "release", { key: "POST /team/messages" });
await until(() => page.sent("GET", "/changes").length > reads, "A did not finish its successful send");
expect(page.$("#highbay-composer-input").value === unsentB, "A's completed send erased B's separate unsent draft");

await openChange(page, "draft-a");
await until(() => !page.$("#highbay-composer-input").disabled, "A composer stayed disabled after send settled");
expect(page.$("#highbay-composer-input").value === "", "A's submitted text remained in its composer");

// Now open + New change in Workstreams, type an unsent request, and verify an
// unrelated card created elsewhere neither wipes it nor moves the Studio.
page.$(".studio-workstreams").click();
await until(() => page.$(".studio-workstreams-drawer .studio-new-change"), "Workstreams did not offer + New change");
page.$(".studio-workstreams-drawer .studio-new-change").click();
await until(() => page.$(".studio-new-change-text"), "+ New change did not show the request form");
const newDraft = "Add a monthly refund report grouped by store and payment network.";
page.type(page.$(".studio-new-change-text"), newDraft);
await until(
  () => page.$(".studio-new-change-send")?.getAttribute("aria-disabled") === "false",
  "the + New change form did not take the typed request"
);
const listReads = page.sent("GET", "/changes").length;
await propose("saved-by-other-session", "Fix spelling in the receipt footer.", "Footer updated");
await until(() => page.sent("GET", "/changes").length > listReads, "page did not read newly saved card");
await sleep(120);
expect(
  page.$(".studio-new-change-text")?.value === newDraft &&
    shows(page, "draft-a") &&
    page.$("#highbay-checkpoint-view").dataset.subject === "draft-a",
  "an unrelated card navigated away from the unsent + New change request: " +
    JSON.stringify({ request: page.$(".studio-new-change-text")?.value, subject: page.$(".studio[data-subject]")?.dataset.subject })
);
page.close();
`)
}

// TestViewsPageHoldsStaleRevisionBoundComposerContext verifies that when a
// revision-bound context (refine_change, attached from the composer's
// + Attach menu) becomes outdated because the Architect saved a newer
// revision, Send is held disabled until the user chooses Use latest plan.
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
await until(() => shows(page, "context-check"), "the Studio did not open the project's only change");
page.$("#highbay-composer-attach-btn").click();
const changeContext = '#highbay-composer-attach-menu [data-context-key="change:context-check"]';
await until(() => page.$(changeContext), "+ Attach did not offer the shown change's revision-bound context");
page.$(changeContext).click();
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

// TestViewsPageTerminalFocusViewOnlyAndSplitRestart verifies:
//  1. T3: The Team rail's Terminal button opens and closes the Architect's
//     terminal drawer and reports whether the drawer shows that terminal
//     (aria-expanded, aria-controls), and a Builder that starts needing the
//     user later never steals focus out of the composer when the drawer
//     switches to it, its own button then reporting the drawer.
//  2. T7 & T4: User-attached terminals (terminal_managed=false) attach with
//     observe=true and render View only without toolbar process controls;
//     restarting Builder from Choose agent / model in Split view does not
//     re-ticket Tester, and ending worker terminals normalizes back to Architect.
func TestViewsPageTerminalFocusViewOnlyAndSplitRestart(t *testing.T) {
	ps := startPageServer(t, pageControlPlane(t, Options{}))
	runPageScript(t, ps, nil, viewsPageScriptHelpers+`
// T3: The Architect runs in the user's own editor session, a terminal the
// page only watches. Open it from the Team rail, focus the composer, then
// have the Builder start needing the user and verify the composer keeps focus.
await control(origin, "reply", {
  key: "GET /team",
  status: 200,
  body: {
    team: "term-team",
    channel: "#term-team",
    chorus_status: "connected",
    roles: [
      { role: "guide", handle: "guide-t", has_terminal: true, terminal_managed: false, state: "waiting", attention: "none", assignment: "no_work" },
    ],
    saved_choices: {},
    dismissed_notices: [],
  },
});
for (const role of ["guide", "builder", "test_writer"]) {
  for (let i = 0; i < 4; i++) {
    await control(origin, "reply", {
      key: "POST /team/roles/" + role + "/terminal-ticket",
      status: 201,
      body: { ticket: "ticket-" + role + "-000000" + i, expires_at: "2026-11-28T12:00:00Z" },
    });
  }
}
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

const guideTerminal = () => page.$('.studio-role[data-role="guide"] .studio-role-terminal');
await until(guideTerminal, "the Team rail did not offer the Architect's terminal");
expect(
  !page.$$("#highbay-conversation-panel button").some((b) =>
    /terminal/i.test(b.textContent + " " + (b.getAttribute("aria-label") || ""))
  ),
  "the conversation rail rendered a Terminal button beside the Team rail's"
);
// A role's Terminal button says whether the drawer shows that role's
// terminal, and names the drawer only while it does.
const reportsOpen = (button) =>
  button?.getAttribute("aria-expanded") === "true" && button.getAttribute("aria-controls") === "highbay-terminal-drawer";
const reportsClosed = (button) =>
  button?.getAttribute("aria-expanded") === "false" && !button.hasAttribute("aria-controls");
expect(reportsClosed(guideTerminal()), "the Architect's Terminal button reported a drawer that is not open");
guideTerminal().click();
await until(
  () => page.$("#highbay-terminal-drawer") && reportsOpen(guideTerminal()),
  "the Architect's Team rail Terminal button did not open the terminal drawer and report it open"
);
expect(
  !page.$("#highbay-terminal-tab-builder") && !page.$("#highbay-terminal-tab-test_writer"),
  "unassigned Builder/Tester tabs rendered in terminal toolbar before any build"
);
// Pressing the open terminal's Team rail button toggles the drawer closed, then back open.
guideTerminal().click();
await until(
  () => !page.$("#highbay-terminal-drawer") && reportsClosed(guideTerminal()),
  "pressing the open Architect terminal's button did not close the drawer and report it closed"
);
guideTerminal().click();
await until(
  () => page.$("#highbay-terminal-drawer") && reportsOpen(guideTerminal()),
  "pressing the Architect's Terminal button again did not reopen the drawer and report it open"
);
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

// Now Builder (managed) needs the user and Tester (managed) works; verify composer keeps focus (T3).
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
      { client: "codex", program: "/bin/codex", title: "Codex", models: [], default_efforts: [], catalog_status: "unavailable", sign_in_status: "unknown", model_supported: false, thinking_supported: false, yolo_supported: true },
    ],
  },
});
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
await until(
  () => reportsClosed(guideTerminal()) && reportsOpen(page.$('.studio-role[data-role="builder"] .studio-role-terminal')),
  "the Team rail's Terminal buttons did not follow the drawer from the Architect to the Builder"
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
const guideTicketsBeforeSwitch = page.sent("POST", "/team/roles/guide/terminal-ticket").length;
const socketsBeforeSwitch = wsUrls.length;
page.$("#highbay-terminal-tab-guide").click();
await until(
  () =>
    page.sent("POST", "/team/roles/guide/terminal-ticket").length > guideTicketsBeforeSwitch &&
    wsUrls.slice(socketsBeforeSwitch).some((u) => u.includes("/team/roles/guide/terminal") && u.includes("observe=true")),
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
// Close settings modal, then drop worker terminals with no open build: terminalRole normalizes back to guide,
// so the drawer shows the Architect, dead Builder/Tester tabs disappear together, and the Architect's Team
// rail Terminal button treats the open drawer as the Architect's (pressing it closes the drawer).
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
    !page.$("#highbay-terminal-tab-builder"),
  "ending idle worker terminals without open_build did not normalize terminalRole back to guide"
);
await until(
  () => reportsOpen(guideTerminal()),
  "the Architect's Terminal button did not report the normalized drawer as the Architect's"
);
guideTerminal().click();
await until(
  () => !page.$("#highbay-terminal-drawer") && reportsClosed(guideTerminal()),
  "the Architect's Terminal button did not treat the normalized drawer as the Architect's"
);
page.close();
`)
}

// TestViewsPageConversationUX verifies the conversation with the Architect in
// the Studio's rail: composer visibility beside the Studio's welcome,
// Maximize/Split view toggle + Escape + keyboard resize without extra
// localStorage keys, ArrowUp/ArrowDown shell-style history preserving the
// unsent live edit, + Attach menu (context + file upload with empty text),
// path-scrubbed attachment pills, live wave-dots activity row, GFM
// rendering, and which revisions end the wait for the Architect's reply.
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
	// The user's own Agree, Decline and adoption of chg-chat's proposal,
	// made outside the page under test (as from another tab): that page
	// learns of them only from its list of changes.
	user := WithPrincipal(context.Background(), Principal{ID: pageOwner, CallerID: pageUserID, Kind: CallerUser})
	agree := func(revision string, questions []*genhighbay.AmbiguityQuestion, examples []*genhighbay.ExampleItem) {
		answers := make(map[string]string, len(questions))
		for _, q := range questions {
			if assert.NotNil(t, q.DraftOption, "chg-chat's question has no draft option to agree to") {
				answers[q.ID] = *q.DraftOption
			}
		}
		_, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
			ChangeID: "chg-chat", RequestRevision: revision, Answers: answers, Examples: examples,
		})
		assert.NoError(t, err, "the user could not agree to chg-chat")
	}
	ps.act("agree", func() {
		card, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: "chg-chat"})
		if assert.NoError(t, err) {
			agree(card.RequestRevision, card.Ambiguities, card.Examples)
		}
	})
	ps.act("adopt", func() {
		card, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: "chg-chat"})
		if assert.NoError(t, err) && assert.NotNil(t, card.ProposedRevision, "chg-chat has no proposal to adopt") {
			proposal := card.ProposedRevision
			agree(proposal.RequestRevision, proposal.Ambiguities, proposal.Examples)
		}
	})
	ps.act("decline", func() {
		card, err := cp.GetChange(user, &genhighbay.GetChangePayload{ChangeID: "chg-chat"})
		if assert.NoError(t, err) && assert.NotNil(t, card.ProposedRevision, "chg-chat has no proposal to decline") {
			_, err = cp.DeclineRevision(user, &genhighbay.DeclineRevisionPayload{
				ChangeID: "chg-chat", RequestRevision: card.ProposedRevision.RequestRevision,
			})
			assert.NoError(t, err, "the user could not decline chg-chat's proposal")
		}
	})

	runPageScript(t, ps, nil, viewsPageScriptHelpers+`
const page = await openPage(origin, { link: input.link });
// jsdom reports a 1024px window, under the width from which the Studio shows
// its stage and rail side by side; the rail's width and Maximize act on that
// wide layout, so the window reports a desktop width before the Studio
// first renders.
page.win.innerWidth = 1440;
page.win.dispatchEvent(new page.win.Event("resize"));

// 1. The Studio's welcome keeps #highbay-composer-form visible beside it while keeping <= 1 primary button.
await until(
  () =>
    page.state() === "studio" &&
    shows(page, "repository_head") &&
    page.$(".studio-welcome") &&
    page.$("#highbay-composer-form") &&
    page.$("#highbay-composer-input"),
  "the Studio's welcome hid or omitted #highbay-composer-form"
);
const studio = () => page.$(".studio[data-subject]");
expect(studio().dataset.surfaces === "all", "the Studio did not show its stage and rail side by side");
expect(
  page.$$("button.shadcn-btn-primary").length === 1 && page.$(".studio-welcome button.shadcn-btn-primary"),
  "the welcome did not keep Start designing as the sole primary button"
);

// 2. Resizer keyboard adjustment + Maximize / Split view + Escape without extra localStorage keys.
const resizer = page.$("#highbay-conversation-resizer");
expect(resizer && resizer.getAttribute("role") === "separator", "conversation resizer separator missing");
resizer.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true, cancelable: true }));
await until(
  () => studio().style.getPropertyValue("--studio-rail-custom-width") !== "",
  "ArrowLeft on conversation resizer did not widen --studio-rail-custom-width"
);
resizer.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
await until(
  () => studio().style.getPropertyValue("--studio-rail-custom-width") === "",
  "Enter on conversation resizer did not reset --studio-rail-custom-width"
);

const maxBtn = page.$("#highbay-conversation-maximize");
expect(maxBtn && maxBtn.getAttribute("aria-pressed") === "false", "Maximize button missing or pressed initially");
expect(page.$(".studio-rail-toggle")?.getAttribute("aria-expanded") === "true", "the rail's edge button did not say the rail is open");
maxBtn.click();
await until(
  () =>
    studio().dataset.rail === "maximized" &&
    page.$("#highbay-conversation-maximize").getAttribute("aria-pressed") === "true",
  "clicking Maximize did not switch the Studio to data-rail=maximized"
);
// A maximized rail cannot be collapsed: the conversation's own control
// gives the stage back, and the rail's edge button is gone.
expect(!page.$(".studio-rail-toggle"), "the rail's edge button stayed on a maximized rail");
expect(
  page.$$("button.shadcn-btn-primary").length <= 1,
  "Maximized chat exceeded single primary button invariant"
);
page.doc.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
await until(
  () =>
    studio().dataset.rail === "open" &&
    page.$("#highbay-conversation-maximize").getAttribute("aria-pressed") === "false",
  "Escape did not restore Split view from maximized chat"
);
expect(page.$(".studio-rail-toggle")?.getAttribute("aria-expanded") === "true", "the rail's edge button did not come back with the rail open");
expect(
  page.win.localStorage.length === 1 && page.win.localStorage.getItem("highbay.session") !== null,
  "chat layout controls wrote extra keys to localStorage"
);

// 3. Propose a Change Card (auto-opens on 0 -> 1 transition), seed two user prompts, and verify ArrowUp/ArrowDown draft-preserving history.
await propose("chg-chat", "Build refund approvals with audit notes.", "Refund approved");
await until(() => shows(page, "chg-chat"), "the Studio did not open chg-chat on its own");

// With a change shown, a maximized rail offers no Split, which needs the
// stage the rail hides; Split comes back with the rail.
expect(page.$(".studio-split"), "the Studio offered no Split beside its rail");
page.$("#highbay-conversation-maximize").click();
await until(() => studio().dataset.rail === "maximized", "Maximize did not maximize the rail beside chg-chat");
expect(!page.$(".studio-split"), "Split stayed beside a maximized rail, which hides the stage");
page.doc.dispatchEvent(new page.win.KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
await until(() => studio().dataset.rail === "open" && page.$(".studio-split"), "Split did not come back with the rail");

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
await revise(chatCardBeforeRevise, "Retry refund approvals with backoff.", "Refund approved");
await until(
  () => !page.$("#highbay-conversation-activity"),
  "Preparing reply stayed stuck after Architect revised the Change Card directly"
);

// 4. + Attach menu attaches plan context + file upload with empty text, scrubs paths, and updates live activity.
// The Studio reads the revised change after the list announces it. A user
// attaches the revision on screen, so the change is attached once + Attach
// offers the revision the Studio shows; an earlier one would rightly be held
// as outdated.
page.$("#highbay-composer-attach-btn").click();
await until(() => page.$("#highbay-composer-attach-menu"), "clicking + Attach did not open menu");
const changeCtx = '#highbay-composer-attach-menu [data-context-key="change:chg-chat"]';
await until(
  () => page.text(changeCtx).includes("Retry refund approvals with backoff"),
  "+ Attach menu omitted the current revision of the shown change: " + page.text("#highbay-composer-attach-menu")
);
page.$(changeCtx).click();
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

// 6. Only the Architect's answer ends the wait for it. The user's own
// Agree, Decline and adoption of a proposal change chg-chat's revisions
// too, and leave "Preparing reply" in place; a proposal the Architect
// saves beside the agreed change ends it.
// lastListed returns where the page's last answered list read is among its
// requests, and the changes that read lists.
const lastListed = () => {
  for (let i = page.requests.length - 1; i >= 0; i--) {
    const r = page.requests[i];
    if (r.method === "GET" && r.path === "/changes" && r.status === 200) {
      return { index: i, changes: JSON.parse(r.answer).changes };
    }
  }
  return null;
};
// handled reports whether the page has handled its last list read and
// listed accepts chg-chat (and the whole list) in it: after each list read
// the page makes the Studio read its subject again, so a Studio read sent
// after the list read shows the page went past where it ends the wait.
const handled = (listed) => {
  const last = lastListed();
  return (
    last !== null &&
    listed(last.changes.find((c) => c.change_id === "chg-chat"), last.changes) &&
    page.requests.slice(last.index + 1).some((r) => r.path === "/studio/snapshot")
  );
};
// chg-chat-ping, proposed above, is a new change; the page reads it before
// the next message, so that it does not end the wait for that reply.
await until(
  () => handled((chat, changes) => changes.some((c) => c.change_id === "chg-chat-ping")),
  "the page did not read the list after chg-chat-ping"
);
const preparing = () => page.text("#highbay-conversation-activity").includes("Preparing reply");
const awaitReply = async (text) => {
  await sendPrompt(text);
  await until(preparing, "the page did not wait for the Architect's reply to " + JSON.stringify(text));
};
const stillPreparing = async (listed, what) => {
  await until(() => handled(listed), "the page did not read the list after " + what);
  expect(preparing(), what + " ended the wait for the Architect's reply");
};
const proposalEndsWait = async (outcome) => {
  await revise(await readCard("chg-chat"), "Retry refund approvals with backoff.", outcome);
  await until(
    () => handled((c) => c.proposed_revision !== undefined) && !page.$("#highbay-conversation-activity"),
    "a proposal the Architect saved did not end the wait for its reply"
  );
};

await awaitReply("Agree to it once the plan reads right.");
await control(origin, "act", { key: "agree" });
await stillPreparing((c) => c.status === "confirmed", "the user's Agree");
await proposalEndsWait("Manager approval");
await awaitReply("Is the manager step needed?");
await control(origin, "act", { key: "decline" });
await stillPreparing((c) => c.status === "confirmed" && c.proposed_revision === undefined, "declining the proposal");
await proposalEndsWait("Manager approval within a day");
await awaitReply("Keep the latest plan.");
const agreed = lastListed().changes.find((c) => c.change_id === "chg-chat").request_revision;
await control(origin, "act", { key: "adopt" });
await stillPreparing(
  (c) => c.status === "confirmed" && c.proposed_revision === undefined && c.request_revision !== agreed,
  "adopting the proposal"
);
page.close();
`)
}
