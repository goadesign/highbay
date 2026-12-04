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
//   - day2: the verified day-2 fixture (8_verified_day2_diff), whose change
//     the server compared with its base commit: the overview's summary line,
//     once opened what it says it compared with and how many changes it
//     lists, the mark on the flow's title, and, with a service of the
//     diagram reported changed too, how many marks the diagram draws; and
//     the ready-to-agree fixture, compared with nothing, for its summary;
//   - marks: the same day-2 change with changes to its flow, a step and the
//     Incident Intake service, some removed: the marks on the flow's title
//     and steps, the line of what it removed from the flow, whether Flows
//     says the flows were left as they were, and the marks of Services as a
//     list and of the service's sheet with its line of removed items, the
//     System view's own line of what it removed from the system (a
//     container and a relationship), and Services as a list not repeating
//     it; then a change only the landscape draws: the key and view Show
//     what changed on the diagram turned to, the view after the user
//     picked the containers, and the view once asked again from Flows;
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
  const facts = { ready: {}, asked: {}, agreed: {}, proposal: {}, day2: {}, marks: {}, errors: [] };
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
  // The overview hands the questions to the Architect in one press.
  facts.asked.ask_offered = (await count(".studio-overview-ask")) === 1;
  // Pressed twice: the second press hands nothing more, and the keyboard
  // stays on the button, which says the questions were sent.
  for (let press = 0; press < 2 && facts.asked.ask_offered; press++) {
    await evaluate(tab, "(() => { const ask = document.querySelector('.studio-overview-ask'); if (ask) { ask.focus(); ask.click(); } })()");
    await settle();
  }
  facts.asked.asked = await evaluate(tab, "window.studioProto.actions.filter((action) => action.startsWith('architect:'))");
  facts.asked.ask_keyboard = await evaluate(tab, "document.activeElement !== null && document.activeElement.classList.contains('studio-overview-ask')");
  facts.asked.ask_said = await text(".studio-change-overview [role=\"status\"]");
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
  // A day-2 change says what it changes, against what, on every view.
  const day2 = fixture("8_verified_day2_diff");
  day2.studio.changes.push({ kind: "container", key: day2.studio.service_contracts[0].container_key || day2.studio.service_contracts[0].service_key, change: "changed", title: "Incident Intake" });
  // A change that only puts lines in, one that only takes lines out, and a
  // removed item with what it said.
  day2.studio.changes.push(
    { kind: "pool", key: "triage_jobs", change: "changed", title: "triage_jobs", after: "Retries a failed triage once." },
    { kind: "stream", key: "incident_events", change: "changed", title: "incident_events", before: "Keeps events for a day." },
    { kind: "pool", key: "paging_jobs", change: "removed", title: "paging_jobs", before: "Pages the on-call responder." }
  );
  await fresh(day2);
  facts.day2.summary = await text(".studio-change-overview summary");
  facts.day2.open_at_first = await isOpen();
  if (!facts.day2.open_at_first) {
    await evaluate(tab, "document.querySelector('.studio-change-overview summary').click()");
    await settle();
  }
  facts.day2.compared_with = await evaluate(
    tab,
    "[...document.querySelectorAll('.studio-overview-note')].map((note) => note.textContent).find((said) => said.startsWith('Compared with')) || ''"
  );
  facts.day2.lines = await count(".studio-overview-changes li");
  // Each line says what the item said before and says after the change,
  // the words that differ marked.
  facts.day2.details = await evaluate(
    tab,
    `[...document.querySelectorAll(".studio-overview-changes li")].map((line) => {
      const side = (name) => (line.querySelector('.studio-change-diff dd[data-side="' + name + '"]') || { textContent: "" }).textContent;
      const label = (name) => (line.querySelector('.studio-change-diff dd[data-side="' + name + '"]') || { previousElementSibling: null }).previousElementSibling;
      const single = line.querySelector("p.studio-change-diff");
      return {
        line: line.firstElementChild.textContent,
        before: side("before"),
        after: side("after"),
        before_label: (label("before") || { textContent: "" }).textContent,
        after_label: (label("after") || { textContent: "" }).textContent,
        single: single === null ? "" : single.textContent,
        taken_out: [...line.querySelectorAll("del")].map((part) => part.textContent),
        put_in: [...line.querySelectorAll("ins")].map((part) => part.textContent),
      };
    })`
  );
  facts.day2.flow_mark = await text(".studio-flow-title [data-mark=\"change\"]");
  // A change that leaves the flows as they were says so on Flows and shows
  // its first changed element on the diagram, with its sheet.
  facts.day2.untouched = (await count(".studio-flows-untouched")) === 1;
  facts.day2.untouched_lines = await count(".studio-flows-untouched li");
  facts.day2.untouched_text = await text(".studio-flows-untouched p");
  if ((await count(".studio-flows-show-change")) === 1) {
    await evaluate(tab, "document.querySelector('.studio-flows-show-change').click()");
    const shown = Date.now() + 5000;
    while (Date.now() < shown && (await count(".studio-contract-sheet")) === 0) {
      await new Promise((resolve) => setTimeout(resolve, 50));
    }
    await settle();
  }
  facts.day2.shown_key = await evaluate(tab, "(document.querySelector('.studio-contract-sheet') || { dataset: {} }).dataset.selectedKey || ''");
  // The Design Doc's picker marks each document the change changes.
  await evaluate(tab, "document.getElementById('studio-tab-doc').click()");
  await settle();
  facts.day2.doc_open = await evaluate(tab, "(document.querySelector('.studio-doc-picker select') || { value: '' }).value");
  facts.day2.doc_options = await evaluate(
    tab,
    "[...document.querySelectorAll('.studio-doc-picker option')].filter((option) => / · (Added|Changed|Removed)$/.test(option.textContent)).map((option) => option.value)"
  );
  await evaluate(tab, "document.getElementById('studio-tab-system').click()");
  const deadline = Date.now() + 5000;
  while (Date.now() < deadline && (await count("svg g.node")) === 0) {
    await new Promise((resolve) => setTimeout(resolve, 50));
  }
  await settle();
  facts.day2.diagram_marks = await count("g.mdl-diff-mark");
  // What the fixture's changes say, counted as the overview counts them
  // (changed, added, removed) and the flow's own mark, if any.
  // A service and the container it runs, changed the same way, are listed
  // and counted once.
  const containerOf = new Map(day2.studio.service_contracts.map((contract) => [contract.service_key, contract.container_key || contract.service_key]));
  const services = new Set(
    day2.studio.changes.filter((item) => item.kind === "service").map((item) => item.change + "/" + (containerOf.get(item.key) || item.key))
  );
  const listedChanges = day2.studio.changes.filter((item) => item.kind !== "container" || !services.has(item.change + "/" + item.key));
  const tally = (change) => listedChanges.filter((item) => item.change === change).length;
  const counted = [
    [tally("changed"), "changed"],
    [tally("added"), "added"],
    [tally("removed"), "removed"],
  ]
    .filter(([n]) => n > 0)
    .map(([n, word]) => n + " " + word)
    .join(", ");
  const flowChange = day2.studio.changes.find((item) => item.kind === "flow" && item.key === day2.studio.flows[0].key);
  facts.day2.expected = {
    lines: listedChanges.length,
    changes: day2.studio.changes.length,
    base: day2.studio.base_commit.slice(0, 7),
    counts: counted,
    doc_options: day2.studio.changes.filter((item) => item.kind === "doc").map((item) => item.key),
    doc_open: (day2.studio.changes.find((item) => item.kind === "doc" && item.change !== "removed") || { key: "" }).key,
    untouched: !day2.studio.changes.some((item) => ["area", "flow", "step", "branch", "decision"].includes(item.kind)),
    shown_key: (
      day2.studio.changes.find(
        (item) => ["person", "software_system", "container", "component", "relationship"].includes(item.kind) && item.change !== "removed"
      ) || { key: "" }
    ).key,
    flow_mark: flowChange === undefined ? "" : flowChange.change.charAt(0).toUpperCase() + flowChange.change.slice(1),
    details: listedChanges.map((item) => ({ change: item.change, title: item.title, before: item.before || "", after: item.after || "" })),
  };
  // Compared, a change that changes nothing says so.
  const unchanged = fixture("8_verified_day2_diff");
  unchanged.studio.changes = [];
  await fresh(unchanged);
  facts.day2.nothing_summary = await text(".studio-change-overview summary");
  await fresh(ready);
  facts.day2.first_summary = await text(".studio-change-overview summary");
  await collect();

  // A design issue says that the Architect must fix it before agreeing.
  await fresh(fixture("2_first_frame_story"));
  facts.day2.issue_notice = await text(".studio-notices .studio-notice-details summary");
  await collect();

  // A change that touches the flow, its steps and a service's contract,
  // and removes some of them: each view marks or lists what it changes.
  const marked = fixture("8_verified_day2_diff");
  const markedFlow = marked.studio.flows[0];
  const intake = marked.studio.service_contracts.find((contract) => contract.service_key === "intake");
  marked.studio.changes = [
    { kind: "flow", key: markedFlow.key, change: "changed", title: markedFlow.title },
    { kind: "step", key: markedFlow.steps[0].key, parent_key: markedFlow.key, change: "added", title: "First step" },
    { kind: "step", key: "old_step", parent_key: markedFlow.key, change: "removed", title: "Old step" },
    { kind: "service", key: "intake", change: "changed", title: intake.title },
    { kind: "method", key: intake.methods[0].name, parent_key: "intake", change: "changed", title: intake.methods[0].name },
    { kind: "method", key: "old_method", parent_key: "intake", change: "removed", title: "old_method" },
    { kind: "container", key: "pager", parent_key: "incident_platform", change: "removed", title: "Pager" },
    { kind: "relationship", key: "old_call", change: "removed", title: "Calls the pager" },
  ];
  await fresh(marked);
  facts.marks.flow_mark = await text(".studio-flow-title [data-mark=\"change\"]");
  facts.marks.step_marks = await count("li.studio-step [data-mark=\"change\"]");
  facts.marks.flow_removed = await text(".studio-flow .studio-removed");
  facts.marks.untouched = await count(".studio-flows-untouched");
  await evaluate(tab, "document.getElementById('studio-tab-system').click()");
  const listed = Date.now() + 5000;
  while (Date.now() < listed && (await count(".studio-service[data-service-key=\"intake\"]")) === 0) {
    await new Promise((resolve) => setTimeout(resolve, 50));
  }
  facts.marks.system_removed = await text(".studio-system-main > .studio-removed");
  await evaluate(tab, "(() => { const list = document.querySelector('.studio-system-list'); if (list) { list.open = true; } })()");
  await settle();
  facts.marks.list_removed = await count(".studio-system-list .studio-removed");
  facts.marks.outline_mark = await text(".studio-service[data-service-key=\"intake\"] [data-mark=\"change\"]");
  await evaluate(tab, "document.querySelector('.studio-service[data-service-key=\"intake\"] .studio-service-open').click()");
  const opened = Date.now() + 5000;
  while (Date.now() < opened && (await count(".studio-contract-sheet")) === 0) {
    await new Promise((resolve) => setTimeout(resolve, 50));
  }
  await settle();
  facts.marks.method_mark = await text(".studio-contract-sheet li[data-method=\"" + intake.methods[0].name + "\"] [data-mark=\"change\"]");
  facts.marks.sheet_removed = await text(".studio-contract-sheet .studio-removed");
  await collect();

  // A change only the landscape draws: showing it turns the diagram to
  // that view; the user may then pick another.
  const landscape = fixture("8_verified_day2_diff");
  landscape.studio.changes = [{ kind: "software_system", key: "incident_platform", change: "changed", title: "Incident Platform" }];
  await fresh(landscape);
  await evaluate(tab, "(() => { const show = document.querySelector('.studio-flows-show-change'); if (show) { show.click(); } })()");
  const turned = Date.now() + 5000;
  while (Date.now() < turned && (await count(".studio-contract-sheet")) === 0) {
    await new Promise((resolve) => setTimeout(resolve, 50));
  }
  await settle();
  const picked = "(document.querySelector('.studio-system-picker select') || { value: '' }).value";
  facts.marks.shown_key = await evaluate(tab, "(document.querySelector('.studio-contract-sheet') || { dataset: {} }).dataset.selectedKey || ''");
  facts.marks.shown_view = await evaluate(tab, picked);
  await evaluate(
    tab,
    "(() => { const select = document.querySelector('.studio-system-picker select'); if (!select) { return; }" +
      " Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value').set.call(select, 'containers');" +
      " select.dispatchEvent(new Event('change', { bubbles: true })); })()"
  );
  await settle();
  facts.marks.picked_view = await evaluate(tab, picked);
  // Asked again from Flows, it turns the view back.
  await evaluate(tab, "document.getElementById('studio-tab-flows').click()");
  await settle();
  await evaluate(tab, "(() => { const show = document.querySelector('.studio-flows-show-change'); if (show) { show.click(); } })()");
  await settle();
  await settle();
  facts.marks.shown_again_view = await evaluate(tab, picked);
  await collect();
  return facts;
}

module.exports = { cardChecks };
