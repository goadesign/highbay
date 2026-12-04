// studio_card_checks.cjs checks, in a real browser, the details of the
// Change Card, which the change switcher of the Studio's bar opens at the
// top of the Changes drawer, and that questions of the earlier card format
// keep the change from being agreed or adopted, saying why in a notice above
// the design. studio_frame_harness.cjs runs cardChecks after the build
// checks; studio_frame_card_browser_test.go reads what it reports.
"use strict";

const { navigate, evaluate, setViewport } = require("./browser_harness.cjs");

// cardChecks mounts the ready-to-agree fixture (6_ready_to_agree) and
// variations of it at a 1440x900 window, and reports:
//   - ready: how many details of the change show before the user opens
//     them, the change switcher's accessible name and title, and, once it
//     opened the Changes drawer, whether the details come before the
//     drawer's groups, their heading, summary and request, how many
//     behaviors they keep and how many examples they list, with what the
//     fixture's card holds (expected); whether a card that keeps nothing
//     lists a Keeps working line; and whether a request that says no more
//     than the summary is left out;
//   - asked: the same card with one question of the earlier format: whether
//     the notice above the design says it without opening anything, inside
//     the window, how many questions it lists, what the bar says, whether
//     its button is disabled and why, and what asking the Architect from
//     the notice hands the page and says;
//   - proposal: a revision with such a question proposed for the building
//     fixture and reviewed: whether Adopt is disabled, what the banner says
//     first, and whether the notice says the question;
//   - agreed: the building fixture whose agreed card kept such a question:
//     whether no notice says it, and whether reviewing the proposal from
//     there says the proposal's question;
//   - day2: the verified day-2 fixture (8_verified_day2_diff), whose change
//     the server compared with its base commit: the switcher's accessible
//     name, its label and the count of changes after it, the details'
//     heading and summary, what they say they compared with and the changes
//     they list, the mark on the flow's title, the one line Flows says of a
//     change that leaves the flows as they were, and where its two buttons
//     lead (the Changes drawer with the change's details, giving the
//     keyboard back to the button on Escape; the diagram's first changed
//     element); and, with a service of the diagram reported changed too,
//     how many marks the diagram draws; whether, with a request long enough
//     to push it down, the details' row of what the change changes is in
//     the window once the drawer is opened from the switcher; whether, at
//     1280 and 375, with and without such a request, See the changes leaves
//     that row below the drawer's head, where it can be read; and what the
//     details say of a compared change that changes nothing;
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
  // switcher presses the bar's change switcher, which opens the Changes
  // drawer, or closes it when it is open.
  const switcher = async () => {
    await evaluate(tab, "document.querySelector('.studio-workstreams').click()");
    await settle();
  };
  const switcherSays = () =>
    evaluate(
      tab,
      "(() => { const button = document.querySelector('.studio-workstreams'); return { label: button.getAttribute('aria-label'), title: button.title }; })()"
    );
  const noticeShown = async () => (await count(".studio-questions-notice")) === 1;
  const fixture = (name) => JSON.parse(fixtureText(name));
  const facts = {
    ready: {},
    asked: {},
    agreed: {},
    proposal: {},
    day2: { see_opens_details: false, see_keyboard_back: false },
    marks: {},
    errors: [],
  };
  const collect = async () => facts.errors.push(...(await evaluate(tab, "window.studioProto.errors.slice()")));
  await setViewport(tab, 1440, 900, false);

  // A card with nothing in the way: nothing of it shows above the views;
  // the switcher opens its details at the top of the Changes drawer.
  const ready = fixture("6_ready_to_agree");
  await fresh(ready);
  facts.ready.details_before_open = await count(".studio-change-details");
  facts.ready.switcher = await switcherSays();
  await switcher();
  facts.ready.details_above_groups = await evaluate(
    tab,
    "(() => { const drawer = document.querySelector('.studio-workstreams-drawer'); const details = drawer && drawer.querySelector('.studio-change-details');" +
      " const groups = drawer && drawer.querySelector('.studio-change-group, .studio-empty');" +
      " return details !== null && groups !== null && (details.compareDocumentPosition(groups) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0; })()"
  );
  facts.ready.heading = await text(".studio-change-details .studio-change-group-title");
  facts.ready.summary = await text(".studio-change-details .studio-details-summary");
  facts.ready.prompt = await text(".studio-change-details .studio-overview-prompt");
  facts.ready.kept = await count(".studio-change-details .studio-overview-kept li");
  facts.ready.examples = await count(".studio-change-details .studio-overview-examples li");
  facts.ready.expected = {
    switcher: "Changes. Your request: " + ready.change.summary,
    summary: ready.change.summary,
    prompt: ready.change.prompt,
    kept: ready.change.preserved_behaviors.length,
    examples: ready.change.examples.length,
  };
  const factLine = (term) =>
    evaluate(tab, "[...document.querySelectorAll('.studio-change-details dt')].some((line) => line.textContent === " + JSON.stringify(term) + ")");
  const keepsNothing = fixture("6_ready_to_agree");
  keepsNothing.change.preserved_behaviors = [];
  await fresh(keepsNothing);
  await switcher();
  facts.ready.kept_line_when_none = await factLine("Keeps working");
  const saysSummary = fixture("6_ready_to_agree");
  saysSummary.change.prompt = " " + saysSummary.change.summary + " ";
  await fresh(saysSummary);
  await switcher();
  facts.ready.asked_line_when_summary = await factLine("What you asked for");
  await collect();

  // A question of the earlier card format: a notice above the design says
  // it without opening anything, and the bar's button waits, saying why.
  const asked = fixture("6_ready_to_agree");
  asked.change.ambiguities = [{ id: "q1", question: "Page the on-call lead?", options: ["Yes", "No"] }];
  await fresh(asked);
  facts.asked.notice_shown = await noticeShown();
  facts.asked.notice_in_view = await evaluate(
    tab,
    "(() => { const question = document.querySelector('.studio-questions-notice li'); if (question === null) { return false; }" +
      " const box = question.getBoundingClientRect(); const stage = document.querySelector('.studio-stage').getBoundingClientRect();" +
      " return box.height > 0 && box.top >= stage.top && box.bottom <= window.innerHeight; })()"
  );
  facts.asked.questions = await count(".studio-questions-notice li");
  facts.asked.status = await text(".studio-status");
  facts.asked.disabled = await evaluate(tab, "document.querySelector('.studio-primary').getAttribute('aria-disabled')");
  facts.asked.reason = await evaluate(tab, "document.querySelector('.studio-primary').title");
  await evaluate(tab, "document.querySelector('.studio-primary').click()");
  await settle();
  facts.asked.handed = await evaluate(tab, "window.studioProto.actions.slice()");
  // The notice hands the questions to the Architect in one press.
  facts.asked.ask_offered = (await count(".studio-questions-ask")) === 1;
  // Pressed twice: the second press hands nothing more, and the keyboard
  // stays on the button, which says the questions were sent.
  for (let press = 0; press < 2 && facts.asked.ask_offered; press++) {
    await evaluate(tab, "(() => { const ask = document.querySelector('.studio-questions-ask'); if (ask) { ask.focus(); ask.click(); } })()");
    await settle();
  }
  facts.asked.asked = await evaluate(tab, "window.studioProto.actions.filter((action) => action.startsWith('architect:'))");
  facts.asked.ask_keyboard = await evaluate(tab, "document.activeElement !== null && document.activeElement.classList.contains('studio-questions-ask')");
  facts.asked.ask_said = await text(".studio-questions-notice [role=\"status\"]");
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
  facts.proposal.notice_shown = await noticeShown();
  facts.proposal.questions = await count(".studio-questions-notice li");
  await collect();

  // An agreed card keeps the questions of its agreed revision for the
  // record: nothing is left to settle, and no notice says them.
  const agreed = fixture("7_building_slices");
  agreed.change.ambiguities = asked.change.ambiguities;
  await fresh(agreed);
  facts.agreed.notice_shown = await noticeShown();
  facts.agreed.questions = await count(".studio-questions-notice li");
  // Reviewing the proposal from there, without opening the page again, says
  // the proposal's question.
  await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(JSON.stringify(reviewing)) + ")");
  await settle();
  facts.agreed.notice_shown_on_review = await noticeShown();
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
  facts.day2.switcher = await switcherSays();
  facts.day2.switcher_count = await text(".studio-workstreams-count");
  facts.day2.switcher_label = await text(".studio-workstreams-label");
  await switcher();
  facts.day2.heading = await text(".studio-change-details .studio-change-group-title");
  facts.day2.summary = await text(".studio-change-details .studio-details-summary");
  facts.day2.compared_with = await evaluate(
    tab,
    "[...document.querySelectorAll('.studio-change-details .studio-overview-note')].map((note) => note.textContent).find((said) => /compared with/i.test(said)) || ''"
  );
  facts.day2.lines = await count(".studio-change-details .studio-overview-changes li");
  // Each line says what the item said before and says after the change,
  // the words that differ marked.
  facts.day2.details = await evaluate(
    tab,
    `[...document.querySelectorAll(".studio-change-details .studio-overview-changes li")].map((line) => {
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
  // The switcher closes the drawer again, over the views it lies on.
  await switcher();
  facts.day2.flow_mark = await text(".studio-flow-title [data-mark=\"change\"]");
  // A change that leaves the flows as they were says so on Flows in one
  // line, which opens what the change changes, and shows its first changed
  // element on the diagram, with its sheet.
  facts.day2.untouched = (await count(".studio-flows-untouched")) === 1;
  facts.day2.untouched_text = await evaluate(
    tab,
    "(() => { const line = document.querySelector('.studio-flows-untouched'); return line === null ? '' : line.firstChild.textContent; })()"
  );
  facts.day2.untouched_buttons = await evaluate(
    tab,
    "[...document.querySelectorAll('.studio-flows-untouched button')].map((button) => button.textContent)"
  );
  facts.day2.untouched_lists = await count(".studio-flows-untouched li, .studio-flows-untouched ul");
  if ((await count(".studio-flows-see-change")) === 1) {
    await evaluate(tab, "document.querySelector('.studio-flows-see-change').click()");
    await settle();
    facts.day2.see_opens_details = (await count(".studio-workstreams-drawer .studio-change-details")) === 1;
    await evaluate(
      tab,
      "document.querySelector('.studio-workstreams-drawer').dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))"
    );
    await settle();
    facts.day2.see_keyboard_back = await evaluate(tab, "document.activeElement === document.querySelector('.studio-flows-see-change')");
  }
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
  // What the fixture's changes say, listed as the details list them, and
  // the flow's own mark, if any. A service and the container it runs,
  // changed the same way, are listed once.
  const containerOf = new Map(day2.studio.service_contracts.map((contract) => [contract.service_key, contract.container_key || contract.service_key]));
  const services = new Set(
    day2.studio.changes.filter((item) => item.kind === "service").map((item) => item.change + "/" + (containerOf.get(item.key) || item.key))
  );
  const listedChanges = day2.studio.changes.filter((item) => item.kind !== "container" || !services.has(item.change + "/" + item.key));
  const flowChange = day2.studio.changes.find((item) => item.kind === "flow" && item.key === day2.studio.flows[0].key);
  facts.day2.expected = {
    switcher: "Changes. This change: " + day2.change.summary + " (" + listedChanges.length + " changes to the design)",
    summary: day2.change.summary,
    lines: listedChanges.length,
    changes: day2.studio.changes.length,
    base: day2.studio.base_commit.slice(0, 7),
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
  // A request long enough to push what the change changes below the first
  // window of the drawer: opened from the switcher, the drawer shows its
  // top; opened from See the changes, it shows that row.
  const longRequest = fixture("8_verified_day2_diff");
  longRequest.change.prompt = Array.from(
    { length: 25 },
    (_, index) => "Point " + (index + 1) + ": filter bounded error spans by the release tag the deploy controller reports for the suspect canary."
  ).join(" ");
  // changesRow reports whether the words "What it changes" show inside the
  // window and the drawer (the term's box stretches to the whole row, as
  // tall as the list beside it), or null without the row.
  const changesRow =
    "(() => { const row = [...document.querySelectorAll('.studio-change-details dt')].find((term) => term.textContent === 'What it changes');" +
    " if (row === undefined) { return null; } const range = document.createRange(); range.selectNodeContents(row); const box = range.getBoundingClientRect();" +
    " const drawer = document.querySelector('.studio-workstreams-drawer').getBoundingClientRect();" +
    " return box.height > 0 && box.top >= Math.max(0, drawer.top) && box.bottom <= Math.min(window.innerHeight, drawer.bottom); })()";
  await fresh(longRequest);
  await switcher();
  facts.day2.changes_row_from_switcher = await evaluate(tab, changesRow);
  // changesRowReadable reports whether the row "What it changes" can be
  // read once See the changes opened the drawer: whether its top lies at or
  // below the bottom of the drawer's head, which stays over what scrolls,
  // and whether what the window draws at the middle of its words is that
  // row and not the head; null without the row.
  const changesRowReadable =
    "(() => { const row = [...document.querySelectorAll('.studio-change-details dt')].find((term) => term.textContent === 'What it changes');" +
    " const head = document.querySelector('.studio-workstreams-drawer .studio-drawer-head'); if (row === undefined || head === null) { return null; }" +
    " const range = document.createRange(); range.selectNodeContents(row); const words = range.getBoundingClientRect();" +
    " const hit = document.elementFromPoint(words.left + words.width / 2, words.top + words.height / 2);" +
    " return { below_head: row.getBoundingClientRect().top >= head.getBoundingClientRect().bottom - 0.5, row_hit: hit !== null && row.contains(hit) }; })()";
  facts.day2.changes_row_from_see = [];
  for (const [width, height, phone] of [
    [1280, 820, false],
    [375, 812, true],
  ]) {
    await setViewport(tab, width, height, phone);
    for (const [name, subject] of [
      ["day-2", fixture("8_verified_day2_diff")],
      ["day-2 with a long request", longRequest],
    ]) {
      await fresh(subject);
      await evaluate(tab, "(() => { const see = document.querySelector('.studio-flows-see-change'); if (see) { see.click(); } })()");
      await settle();
      facts.day2.changes_row_from_see.push({ where: name + " at " + width, row: await evaluate(tab, changesRowReadable) });
    }
  }
  await setViewport(tab, 1440, 900, false);
  await collect();

  // Compared, a change that changes nothing says so.
  const unchanged = fixture("8_verified_day2_diff");
  unchanged.studio.changes = [];
  await fresh(unchanged);
  await switcher();
  facts.day2.nothing_notes = await evaluate(
    tab,
    "[...document.querySelectorAll('.studio-change-details .studio-overview-note')].map((note) => note.textContent)"
  );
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
