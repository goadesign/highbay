// studio_draft_checks.cjs checks, in a real browser, words the user writes
// in the Studio: a question for the Architect about a service of the
// system's diagram, and the warning before leaving the page while such
// words are not sent. studio_frame_harness.cjs runs draftChecks after the
// evidence checks; studio_frame_draft_browser_test.go reads what it
// reports.
"use strict";

const { navigate, evaluate, setViewport } = require("./browser_harness.cjs");
const { FIRST_OPEN_DECISION, openInPanel } = require("./studio_view_checks.cjs");

// draftChecks mounts the fixtures at a 1440x900 window and reports:
//   - question: on the ready-to-agree fixture (6_ready_to_agree), the
//     service whose sheet opened from the list of services, what the sheet
//     said while the question was sent, why it was refused and whether the
//     question was kept, what it said once it was taken, and what the page
//     was handed, with the request the service calls for (expected);
//   - unsent: whether leaving the page asks first, with nothing written, a
//     question written in the sheet and once it was sent, a first goal
//     written and cleared (1_empty_welcome), a new change written, kept with
//     the drawer closed and cancelled (7_building_slices), and an answer to a
//     decision written in the user's own words (4_open_decisions_skeptic), and
//     a change asked on a step and not sent (6_ready_to_agree);
//   - relationship: on the ready-to-agree fixture, the first relationship
//     picked on the diagram: what its sheet asks about, its key, and what
//     the page was handed for a question about it;
//   - errors: what failed on the page meanwhile.
async function draftChecks(tab, page, fixtureText) {
  const settle = () => evaluate(tab, "new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)))");
  const fresh = async (subject) => {
    await navigate(tab, page);
    await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(JSON.stringify(subject)) + ")");
    await settle();
  };
  const click = async (selector) => {
    await evaluate(tab, "(document.querySelector(" + JSON.stringify(selector) + ") || { click() {} }).click()");
    await settle();
  };
  const text = (selector) =>
    evaluate(tab, "(document.querySelector(" + JSON.stringify(selector) + ") || { textContent: '' }).textContent.trim()");
  const value = (selector) =>
    evaluate(tab, "(document.querySelector(" + JSON.stringify(selector) + ") || { value: null }).value");
  const type = async (selector, words) => {
    await evaluate(
      tab,
      "(() => { const field = document.querySelector(" +
        JSON.stringify(selector) +
        "); if (!field) { return; } const proto = field instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;" +
        " Object.getOwnPropertyDescriptor(proto, 'value').set.call(field, " +
        JSON.stringify(words) +
        "); field.dispatchEvent(new Event('input', { bubbles: true })); })()"
    );
    await settle();
  };
  const reply = async (refusal) => {
    await evaluate(
      tab,
      "(() => { try { window.studioProto.settle(" +
        (refusal === undefined ? "" : JSON.stringify(refusal)) +
        "); } catch { /* nothing was sent */ } })()"
    );
    await settle();
  };
  const waitFor = async (expression, ms = 10000) => {
    const deadline = Date.now() + ms;
    while (!(await evaluate(tab, expression)) && Date.now() < deadline) {
      await new Promise((resolve) => setTimeout(resolve, 50));
    }
  };
  // warns reports whether leaving the page now asks the user first.
  const warns = () =>
    evaluate(tab, "(() => { const event = new Event('beforeunload', { cancelable: true }); window.dispatchEvent(event); return event.defaultPrevented; })()");
  const fixture = (name) => JSON.parse(fixtureText(name));
  const facts = { question: {}, relationship: {}, unsent: {}, errors: [] };
  const collect = async () => facts.errors.push(...(await evaluate(tab, "window.studioProto.errors.slice()")));
  await setViewport(tab, 1440, 900, false);

  // A question about the first service of the list.
  const question = "Why does this service own the incident timeline?";
  await fresh(fixture("6_ready_to_agree"));
  facts.unsent.nothing_written = await warns();
  await click("#studio-tab-system");
  await evaluate(
    tab,
    "(() => { document.querySelector('.studio-system-list').open = true; const open = document.querySelector('.studio-service-open'); if (open) { open.click(); } })()"
  );
  await waitFor("document.querySelector('.studio-contract-question') !== null", 3000);
  const key = await evaluate(tab, "(document.querySelector('.studio-contract-sheet') || { dataset: {} }).dataset.selectedKey || ''");
  const title = await text(".studio-contract-title");
  await type(".studio-contract-question", question);
  facts.unsent.question_written = await warns();
  await evaluate(tab, "window.studioProto.hold = true");
  await click(".studio-contract-ask-send");
  facts.question.while_sent = await text(".studio-contract-sending");
  await reply("the Architect is busy");
  facts.question.refused = await text(".studio-contract-ask [role=alert]");
  facts.question.kept = await value(".studio-contract-question");
  await click(".studio-contract-ask-send");
  await reply();
  facts.question.sent = await text(".studio-contract-sent");
  facts.question.after_taken = await value(".studio-contract-question");
  facts.unsent.question_sent = await warns();
  facts.question.handed = await evaluate(tab, "window.studioProto.actions.filter((action) => action.startsWith('gesture:'))");
  const words = "gesture:ask_architect:container:" + key + ":About the service “" + title + "” (" + key + "): " + question;
  facts.question.expected = key === "" ? [] : [words, words];
  await collect();

  // A first goal, written then cleared.
  await fresh(fixture("1_empty_welcome"));
  await type(".studio-welcome-goal", "Open an incident for each paging alert");
  facts.unsent.goal_written = await warns();
  await type(".studio-welcome-goal", "");
  facts.unsent.goal_cleared = await warns();
  await collect();

  // A new change, written, kept while the drawer is closed, then cancelled.
  await fresh(fixture("7_building_slices"));
  await click(".studio-workstreams");
  await click(".studio-new-change");
  await type(".studio-new-change-text", "Page the secondary on-call");
  facts.unsent.new_change_written = await warns();
  await evaluate(
    tab,
    "document.querySelector('.studio-workstreams-drawer').dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))"
  );
  await settle();
  facts.unsent.new_change_drawer_closed = await warns();
  await click(".studio-workstreams");
  await click(".studio-new-change-form .highbay-btn-ghost");
  facts.unsent.new_change_cancelled = await warns();
  await collect();

  // An answer to a decision in the user's own words, in the panel under the
  // flow.
  await fresh(fixture("4_open_decisions_skeptic"));
  await openInPanel(tab, FIRST_OPEN_DECISION);
  await type(".studio-decision-own", "Ask the release manager");
  facts.unsent.answer_written = await warns();
  await collect();

  // A change asked on a step of a flow, written and not sent.
  await fresh(fixture("6_ready_to_agree"));
  await click(".studio-step-change");
  await click('.studio-step-actions [data-change="add"]');
  await type(".studio-step-actions-words", "Notify the on-call lead");
  facts.unsent.step_written = await warns();
  await collect();

  // A prompt draft for the Builder in Try it live, written and not sent.
  await fresh(fixture("8_verified_day2_diff"));
  await click(".studio-try-live");
  await type(".studio-live-draft-words", "Page the secondary when nobody acknowledges");
  facts.unsent.live_draft_written = await warns();
  // The live target stops: the draft stays on screen, unsent.
  const stopped = fixture("8_verified_day2_diff");
  stopped.workspace.live = { live_target: { state: "none" } };
  await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(JSON.stringify(stopped)) + ")");
  await settle();
  facts.unsent.live_draft_kept = await evaluate(
    tab,
    "(document.querySelector('.studio-live-draft-words') || { value: '' }).value === 'Page the secondary when nobody acknowledges'"
  );
  facts.unsent.live_draft_still_warns = await warns();
  await collect();

  // A question about a relationship of the diagram, picked on the diagram.
  await fresh(fixture("6_ready_to_agree"));
  await click("#studio-tab-system");
  await waitFor("document.querySelectorAll('.studio-system-viewer g.edges g.edge').length > 0", 5000);
  await evaluate(
    tab,
    "(() => { const edge = document.querySelector('.studio-system-viewer g.edges g.edge'); if (edge) { edge.dispatchEvent(new MouseEvent('click', { bubbles: true })); } })()"
  );
  await waitFor("document.querySelector('.studio-contract-question') !== null", 3000);
  const edgeKey = await evaluate(tab, "(document.querySelector('.studio-contract-sheet') || { dataset: {} }).dataset.selectedKey || ''");
  facts.relationship.asked_about = await text(".studio-contract-ask label");
  await type(".studio-contract-question", "Why is this call synchronous?");
  await click(".studio-contract-ask-send");
  facts.relationship.handed = await evaluate(
    tab,
    "window.studioProto.actions.filter((action) => action.startsWith('gesture:ask_architect:relationship:'))"
  );
  facts.relationship.key = edgeKey;
  await collect();
  return facts;
}

module.exports = { draftChecks };
