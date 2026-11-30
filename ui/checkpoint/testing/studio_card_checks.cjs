// studio_card_checks.cjs checks, in a real browser, the overview of the
// Change Card above the Studio's views, and that questions of the earlier
// card format keep the change from being agreed or adopted, saying why.
// studio_frame_harness.cjs runs cardChecks after the build checks;
// studio_frame_card_browser_test.go reads what it reports.
"use strict";

const { navigate, evaluate, setViewport } = require("./browser_harness.cjs");

// cardChecks mounts the ready-to-agree fixture (6_ready_to_agree) and
// variations of it at a 1440x900 window, and reports:
//   - ready: whether the overview starts closed, its summary line, and
//     once opened the request, how many behaviors it keeps and how many
//     examples it lists, with what the fixture's card holds (expected);
//     and whether a card that keeps nothing lists a Keeps working line;
//   - asked: the same card with one question of the earlier format: whether
//     the overview starts open, how many questions it lists, what the bar
//     says, whether its button is disabled and why;
//   - proposal: a revision with such a question proposed for the building
//     fixture and reviewed: whether Adopt is disabled, what the banner says
//     first, and whether the overview opens on the question;
//   - agreed: the building fixture whose agreed card kept such a question:
//     whether the overview stays closed and lists no question;
//   - errors: what failed on the page meanwhile.
async function cardChecks(tab, page, fixtureText) {
  const settle = () => evaluate(tab, "new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)))");
  const fresh = async (subject) => {
    await navigate(tab, page);
    await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(JSON.stringify(subject)) + ")");
    await settle();
  };
  const text = (selector) =>
    evaluate(tab, "(document.querySelector(" + JSON.stringify(selector) + ") || { textContent: '' }).textContent.trim()");
  const count = (selector) => evaluate(tab, "document.querySelectorAll(" + JSON.stringify(selector) + ").length");
  const isOpen = () => evaluate(tab, "document.querySelector('.studio-change-overview').open");
  const fixture = (name) => JSON.parse(fixtureText(name));
  const facts = { ready: {}, asked: {}, agreed: {}, proposal: {}, errors: [] };
  const collect = async () => facts.errors.push(...(await evaluate(tab, "window.studioProto.errors.slice()")));
  await setViewport(tab, 1440, 900, false);

  // A card with nothing in the way: the overview is one closed line.
  const ready = fixture("6_ready_to_agree");
  await fresh(ready);
  facts.ready.open_at_first = await isOpen();
  facts.ready.summary = await text(".studio-change-overview summary");
  await evaluate(tab, "document.querySelector('.studio-change-overview summary').click()");
  await settle();
  facts.ready.prompt = await text(".studio-overview-prompt");
  facts.ready.kept = await count(".studio-overview-kept li");
  facts.ready.examples = await count(".studio-overview-examples li");
  facts.ready.expected = {
    summary: "This change: " + ready.change.summary,
    prompt: ready.change.prompt,
    kept: ready.change.preserved_behaviors.length,
    examples: ready.change.examples.length,
  };
  const keepsNothing = fixture("6_ready_to_agree");
  keepsNothing.change.preserved_behaviors = [];
  await fresh(keepsNothing);
  facts.ready.kept_line_when_none = await evaluate(
    tab,
    "[...document.querySelectorAll('.studio-overview-facts dt')].some((term) => term.textContent === 'Keeps working')"
  );
  await collect();

  // A question of the earlier card format: the overview opens on it, and
  // the bar's button waits, saying why.
  const asked = fixture("6_ready_to_agree");
  asked.change.ambiguities = [{ id: "q1", question: "Page the on-call lead?", options: ["Yes", "No"] }];
  await fresh(asked);
  facts.asked.open_at_first = await isOpen();
  facts.asked.questions = await count(".studio-overview-questions li");
  facts.asked.status = await text(".studio-status");
  facts.asked.disabled = await evaluate(tab, "document.querySelector('.studio-primary').getAttribute('aria-disabled')");
  facts.asked.reason = await evaluate(tab, "document.querySelector('.studio-primary').title");
  await evaluate(tab, "document.querySelector('.studio-primary').click()");
  await settle();
  facts.asked.handed = await evaluate(tab, "window.studioProto.actions.slice()");
  await collect();

  // A revision with such a question, proposed while the change is built and
  // reviewed: it cannot be adopted here.
  const reviewing = fixture("7_building_slices");
  const revision = "9".repeat(64);
  reviewing.change.proposed_revision = {
    request_revision: revision,
    prompt: "Also page the on-call lead",
    summary: "Page the on-call lead after a confirmed rollback",
    changed_design_files: ["design/stories/incidents.go"],
    examples: [],
    preserved_behaviors: [],
    ambiguities: asked.change.ambiguities,
  };
  reviewing.studio.request_revision = revision;
  reviewing.studio.subject_kind = "proposal";
  reviewing.studio.agreement = { state: "ready", blockers: [] };
  await fresh(reviewing);
  facts.proposal.adopt_disabled = await evaluate(
    tab,
    "(document.querySelector('.studio-revision-adopt') || { getAttribute: () => 'absent' }).getAttribute('aria-disabled')"
  );
  facts.proposal.wait = await text(".studio-revision-wait");
  facts.proposal.overview_open = await isOpen();
  facts.proposal.questions = await count(".studio-overview-questions li");
  await collect();

  // An agreed card keeps the questions of its agreed revision for the
  // record: nothing is left to settle, and the overview stays one line.
  const agreed = fixture("7_building_slices");
  agreed.change.ambiguities = asked.change.ambiguities;
  await fresh(agreed);
  facts.agreed.overview_open = await isOpen();
  facts.agreed.questions = await count(".studio-overview-questions li");
  // Reviewing the proposal from there, without opening the page again, opens
  // the overview on the proposal's question.
  await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(JSON.stringify(reviewing)) + ")");
  await settle();
  facts.agreed.overview_open_on_review = await isOpen();
  await collect();
  return facts;
}

module.exports = { cardChecks };
