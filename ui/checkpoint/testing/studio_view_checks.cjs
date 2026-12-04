// studio_view_checks.cjs holds the checks the Studio frame harness runs on
// the System (C4) and Design Doc views and on the preview of a decision's
// option, each with the function that reads what a fixture expects of it.
// Each check drives an open tab through the DevTools protocol and returns
// what it observed; studio_frame_harness.cjs decides when to run them, and
// the browser test in internal/project asserts on what they return.
"use strict";

const { evaluate, navigate, setViewport } = require("./browser_harness.cjs");

// expectedSystem returns, from a fixture, the view the System (C4) view
// shows first (the first container view, else the first view the model
// declares), how many elements it draws and their keys, and the first
// service of the list under the diagram: the key that names it on the
// diagram and its title, and whether the change marks an element or a
// relationship the view draws (marked). A fixture without a model has no
// view; one without a service has an empty first service.
function expectedSystem(studio) {
  const contract = studio.service_contracts[0];
  const first_service = contract ? { key: contract.container_key || contract.service_key, title: contract.title } : { key: "", title: "" };
  const none = { view: "", nodes: 0, element_keys: [], first_service, marked: false };
  if (studio.model_json === "") {
    return none;
  }
  const model = JSON.parse(studio.model_json);
  const views = model.views || {};
  const lists = ["systemLandscapeViews", "systemContextViews", "containerViews", "componentViews", "dynamicViews", "deploymentViews"];
  const first = (views.containerViews || [])[0] || lists.flatMap((list) => views[list] || [])[0];
  if (!first) {
    return none;
  }
  // keys maps the ID of every element of the model to the name the viewer
  // uses for it: its key, or its ID when it has none.
  const keys = new Map();
  const walk = (element) => {
    keys.set(element.id, element.key || element.id);
    for (const child of [...(element.containers || []), ...(element.components || [])]) {
      walk(child);
    }
  };
  [...(model.model.people || []), ...(model.model.softwareSystems || [])].forEach(walk);
  const elements = first.elements || [];
  const element_keys = elements.map((element) => keys.get(element.id) || element.id);
  const diagramKinds = ["person", "software_system", "container", "component"];
  const marked = studio.changes.some(
    (item) => diagramKinds.includes(item.kind) && item.change !== "removed" && element_keys.includes(item.key)
  );
  return { view: first.key, nodes: elements.length, element_keys, first_service, marked };
}

// systemView opens the System (C4) view and uses it: it waits for the
// diagram, lays it out again, exports it, and drags its first element with
// the pointer. A fixture's own arrangement may break the rules of a saved
// diagram (a label over an element), which the viewer refuses to export, so
// the export is checked on the automatic layout. It reports how many
// elements were drawn, how many arrangements the page was handed after the
// reset and after the drag, whether it was handed the exported diagram
// (problem is what the view said when it was not), and whether the list of
// services is offered under the diagram. It then opens the sheet of what
// the design says of a selection both ways: by clicking an element of the
// diagram (clicked_key and clicked_title are what the sheet shows, and
// closed_by_escape whether Escape on the diagram closed it), and from the
// first service of the list (list_key and list_title, whether the keyboard
// moved to the sheet, and whether Escape gave it back to the list).
// whileSheetOpen runs while the sheet opened from the list is on screen,
// and whenFirstDrawn once the view is first drawn, as the user first sees
// it, before anything is reset or zoomed.
async function systemView(tab, expected, whileSheetOpen, whenFirstDrawn = async () => {}) {
  const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  const saved =
    "window.studioProto.actions.filter((action) => action.startsWith(" + JSON.stringify("layout:" + expected.view + ":{") + ")).length";
  // waitFor polls an expression of the page until it is true or the given
  // time passed: 10s for what the diagram computes, less for what a click
  // or a key shows at once.
  const waitFor = async (expression, ms = 10000) => {
    const deadline = Date.now() + ms;
    while (!(await evaluate(tab, expression)) && Date.now() < deadline) {
      await pause(50);
    }
  };
  await evaluate(tab, 'document.getElementById("studio-tab-system").click()');
  // Where the stage scrolls as one, the diagram may start below what the
  // notices above it take: the user scrolls down to it.
  await evaluate(tab, 'document.querySelector(".studio-system-viewer") && document.querySelector(".studio-system-viewer").scrollIntoView({ block: "nearest" })');
  const count = 'document.querySelectorAll(".studio-system-viewer g.node").length';
  if (expected.nodes > 0) {
    await waitFor(count + " >= " + expected.nodes);
  }
  // A view the change marks, or one on a narrow viewer, is first shown
  // whole: every element inside the viewer.
  const narrow = "document.querySelector('.studio-system-viewer').clientWidth < 600";
  const whole =
    "(() => { const box = document.querySelector('.studio-system-viewer').getBoundingClientRect();" +
    " return [...document.querySelectorAll('.studio-system-viewer g.node')].every((node) => { const at = node.getBoundingClientRect();" +
    " return at.left >= box.left - 1 && at.right <= box.right + 1 && at.top >= box.top - 1 && at.bottom <= box.bottom + 1; }); })()";
  const firstNarrow = expected.nodes > 0 && (await evaluate(tab, narrow));
  if (expected.nodes > 0 && (expected.marked || firstNarrow)) {
    await waitFor(whole, 3000);
  }
  const wholeAtFirst = expected.nodes > 0 && (await evaluate(tab, whole));
  await whenFirstDrawn();
  const facts = {
    nodes: await evaluate(tab, count),
    narrow: firstNarrow,
    whole_at_first: wholeAtFirst,
    saved_after_reset: 0,
    saved_after_drag: 0,
    exported: false,
    problem: "",
    list_offered: false,
    clicked_key: "",
    clicked_title: "",
    closed_by_escape: false,
    list_key: "",
    list_title: "",
    list_keyboard_on_sheet: false,
    list_keyboard_returned: false,
    overflow_y: await evaluate(tab, "document.documentElement.scrollHeight - window.innerHeight"),
    scroll_y: await evaluate(tab, "window.scrollY"),
  };
  if (facts.nodes === 0) {
    return facts;
  }
  await evaluate(tab, 'document.querySelector(".studio-system-reset").click()');
  await waitFor(saved + " >= 1");
  facts.saved_after_reset = await evaluate(tab, saved);
  await evaluate(tab, 'document.querySelector(".studio-system-export").click()');
  // The view may have changed size with what it said: let it settle before
  // reading where an element is.
  await pause(250);
  // A reset view opens at a readable size and may hold elements below the
  // pane: show it whole, as a user does with the viewer's own button, so
  // the element to drag is on screen.
  await evaluate(tab, "document.querySelector('.studio-system-viewer .mdl-zoom button[aria-label=\"Show the whole diagram\"]').click()");
  await pause(250);
  const from = await evaluate(
    tab,
    "(() => { const box = document.querySelector('.studio-system-viewer g.node').getBoundingClientRect();" +
      " return { x: box.x + box.width / 2, y: box.y + box.height / 2 }; })()"
  );
  const mouse = (type, x, y) =>
    tab.dt.send("Input.dispatchMouseEvent", { type, x, y, button: "left", buttons: type === "mouseReleased" ? 0 : 1, clickCount: 1 }, tab.sessionId);
  await mouse("mousePressed", from.x, from.y);
  for (let step = 1; step <= 6; step++) {
    await mouse("mouseMoved", from.x + step * 4, from.y + step * 4);
  }
  await mouse("mouseReleased", from.x + 24, from.y + 24);
  await waitFor(saved + " > " + facts.saved_after_reset);

  // The sheet, opened by a click on the element where the drag left it and
  // closed by Escape on the diagram.
  const sheet =
    "(() => { const sheet = document.querySelector('.studio-contract-sheet'); const title = sheet && sheet.querySelector('.studio-contract-title');" +
    " return { key: sheet ? sheet.dataset.selectedKey : '', title: title ? title.textContent : '', focused: sheet !== null && document.activeElement === sheet }; })()";
  const escape = async () => {
    for (const type of ["keyDown", "keyUp"]) {
      await tab.dt.send("Input.dispatchKeyEvent", { type, key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
    }
  };
  await mouse("mousePressed", from.x + 24, from.y + 24);
  await mouse("mouseReleased", from.x + 24, from.y + 24);
  await waitFor("document.querySelector('.studio-contract-sheet') !== null", 2000);
  const clicked = await evaluate(tab, sheet);
  await escape();
  await waitFor("document.querySelector('.studio-contract-sheet') === null", 2000);
  const closed_by_escape = await evaluate(tab, "document.querySelector('.studio-contract-sheet') === null");

  // The sheet, opened from the first service of the list and closed by
  // Escape on the sheet.
  const fromList = { list_key: "", list_title: "", list_keyboard_on_sheet: false, list_keyboard_returned: false };
  if (expected.first_service.key !== "") {
    await evaluate(
      tab,
      "(() => { document.querySelector('.studio-system-list').open = true;" +
        " const open = document.querySelector('.studio-service-open'); if (open) { open.focus(); open.click(); } })()"
    );
    await waitFor("document.querySelector('.studio-contract-sheet') !== null", 2000);
    const listed = await evaluate(tab, sheet);
    await whileSheetOpen();
    await escape();
    await waitFor("document.querySelector('.studio-contract-sheet') === null", 2000);
    fromList.list_key = listed.key;
    fromList.list_title = listed.title;
    fromList.list_keyboard_on_sheet = listed.focused;
    fromList.list_keyboard_returned = await evaluate(
      tab,
      "document.querySelector('.studio-contract-sheet') === null && document.activeElement === document.querySelector('.studio-service-open')"
    );
  }
  return {
    ...facts,
    clicked_key: clicked.key,
    clicked_title: clicked.title,
    closed_by_escape,
    ...fromList,
    ...(await evaluate(
      tab,
      "(() => { const actions = window.studioProto.actions; const problem = document.querySelector('.studio-system-problem');" +
        " return { saved_after_drag: " +
        saved +
        ", exported: actions.some((action) => action.startsWith(" +
        JSON.stringify("export:" + expected.view + ":") +
        ")), problem: problem ? problem.textContent : '', list_offered: document.querySelector('.studio-system-list summary') !== null }; })()"
    )),
  };
}

// expectedDoc returns, from a fixture, what the Design Doc view shows first
// and where its references lead: the path of the first document the change
// on screen adds or changes, else of the first file it can open ("" when it
// has none), and whether that file is a document; for that document,
// how many references the server lists, the key that names on the diagram
// the first service a reference names, and the first flow a reference names;
// the first source file; and, for the first method of the first service that
// a document mentions, the key of that service and that document.
function expectedDoc(studio) {
  const docs = studio.design_docs;
  const written = new Set(docs.files);
  const servicePaths = studio.service_contracts.map(
    (contract) => docs.service_docs[contract.service_key] || "docs/design/" + contract.service_key + ".md"
  );
  const sources = Object.keys(docs.source_files).sort();
  const index = "docs/design/index.md";
  const decisions = Object.entries(docs.decision_docs)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([, file]) => file);
  const order = [index, ...servicePaths, ...decisions, ...docs.files, ...sources];
  const changed = new Set(
    studio.compared_with === "none"
      ? []
      : studio.changes.filter((item) => item.kind === "doc" && item.change !== "removed").map((item) => item.key)
  );
  const first =
    order.find((file) => written.has(file) && changed.has(file)) ||
    order.find((file) => written.has(file) || sources.includes(file)) ||
    "";
  const refs = docs.refs.filter((ref) => ref.file === first);
  const key = (serviceKey) => {
    const contract = studio.service_contracts.find((item) => item.service_key === serviceKey);
    return contract ? contract.container_key || contract.service_key : "";
  };
  const service = refs.find((ref) => ref.kind === "service" && key(ref.target) !== "");
  const flow = refs.find((ref) => ref.kind === "flow" && studio.flows.some((item) => item.key === ref.target));
  let method = { service_key: "", doc: "" };
  for (const contract of studio.service_contracts) {
    // The service's own specification when it mentions the method,
    // otherwise the first document that does.
    const own = docs.service_docs[contract.service_key];
    for (const item of contract.methods) {
      const mentions = docs.refs.filter((ref) => "@" + ref.kind + ":" + ref.target === item.doc_symbol);
      const mention = mentions.find((ref) => ref.file === own) || mentions[0];
      if (mention && method.doc === "") {
        method = { service_key: contract.service_key, doc: mention.file };
      }
    }
  }
  return {
    first,
    is_document: written.has(first),
    refs: refs.length,
    service_key: service ? key(service.target) : "",
    service_target: service ? service.target : "",
    flow_title: flow ? studio.flows.find((item) => item.key === flow.target).title : "",
    source: sources[0] || "",
    method,
  };
}

// designDoc opens the Design Doc view and uses it. It reports the file the
// view shows and whether it draws it as a document with real headings, how
// many references are buttons, the flow shown after following a reference
// to a flow, what the sheet of the diagram shows and whether it holds the
// keyboard after following a reference to a service, the document shown
// after pressing "Read in the design doc" on a method of the sheet, and
// whether a source file opens with its text. It also reports whether the
// view first shown fits its pane, with nothing to scroll sideways.
// whileFirstShown runs while the file the view opens on is on screen.
async function designDoc(tab, expected, whileFirstShown) {
  const settle = () => evaluate(tab, "new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)))");
  const click = async (selector) => {
    const found = await evaluate(
      tab,
      "(() => { const found = document.querySelector(" + JSON.stringify(selector) + "); if (found) { found.click(); } return found !== null; })()"
    );
    await settle();
    return found;
  };
  const waitFor = async (expression, ms = 10000) => {
    const deadline = Date.now() + ms;
    while (!(await evaluate(tab, expression)) && Date.now() < deadline) {
      await new Promise((resolve) => setTimeout(resolve, 50));
    }
  };
  const shown =
    "(() => { const page = document.querySelector('.studio-doc-page, .studio-doc-source');" +
    " return { path: page ? page.dataset.docPath : '', document: page !== null && page.matches('.studio-doc-page')," +
    " headings: document.querySelectorAll('.studio-doc-page h3, .studio-doc-page h4').length," +
    " refs: document.querySelectorAll('.studio-doc-page button.studio-doc-ref').length," +
    " says_none: document.querySelector('[data-view=\"doc\"] .studio-empty') !== null," +
    " fits: (() => { const pane = document.querySelector('.studio-pane[data-view=\"doc\"]');" +
    " return pane !== null && pane.scrollWidth <= pane.clientWidth + 1; })() }; })()";
  await click("#studio-tab-doc");
  await whileFirstShown();
  const facts = { ...(await evaluate(tab, shown)), flow: "", sheet_key: "", sheet_has_keyboard: false, method_doc: "", source_path: "", source_length: 0 };
  if (expected.flow_title !== "") {
    await click('.studio-doc-page button.studio-doc-ref[data-ref-kind="flow"]');
    facts.flow = await evaluate(
      tab,
      "document.getElementById('studio-tab-flows').getAttribute('aria-selected') === 'true' ? document.querySelector('.studio-flow-title').textContent : ''"
    );
    await click("#studio-tab-doc");
  }
  if (expected.service_key !== "") {
    await click('.studio-doc-page button.studio-doc-ref[data-ref-kind="service"][data-ref-target=' + JSON.stringify(expected.service_target) + "]");
    await waitFor("document.querySelector('.studio-contract-sheet') !== null", 3000);
    await settle();
    const sheet = await evaluate(
      tab,
      "(() => { const sheet = document.querySelector('.studio-contract-sheet');" +
        " return { key: sheet ? sheet.dataset.selectedKey : '', focused: sheet !== null && document.activeElement === sheet }; })()"
    );
    facts.sheet_key = sheet.key;
    facts.sheet_has_keyboard = sheet.focused;
  }
  if (expected.method.doc !== "") {
    // From the sheet of the service whose method a document mentions.
    await click("#studio-tab-system");
    await evaluate(
      tab,
      "(() => { document.querySelector('.studio-system-list').open = true; const open = [...document.querySelectorAll('.studio-service')].find(" +
        "(item) => item.dataset.serviceKey === " +
        JSON.stringify(expected.method.service_key) +
        "); if (open) { open.querySelector('.studio-service-open').click(); } })()"
    );
    await waitFor("document.querySelector('.studio-contract-doc') !== null", 3000);
    await click(".studio-contract-doc");
    facts.method_doc = (await evaluate(tab, shown)).path;
  }
  if (expected.source !== "") {
    await click("#studio-tab-doc");
    await evaluate(
      tab,
      "(() => { const picker = document.querySelector('.studio-doc-picker select');" +
        " Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value').set.call(picker, " +
        JSON.stringify(expected.source) +
        "); picker.dispatchEvent(new Event('change', { bubbles: true })); })()"
    );
    await settle();
    const source = await evaluate(
      tab,
      "(() => { const source = document.querySelector('.studio-doc-source'); return { path: source ? source.dataset.docPath : '', length: source ? source.textContent.length : 0 }; })()"
    );
    facts.source_path = source.path;
    facts.source_length = source.length;
  }
  return facts;
}

// expectedPreview returns, from a fixture, the option the preview check uses:
// the first option with changes of the first decision of the first flow that
// awaits the user, how many proposals its changes add to the diagram (a call
// or a service each), and whether the design has a diagram to show them on.
// The option is "" when there is none.
function expectedPreview(studio) {
  const diagram = expectedSystem(studio).view !== "";
  const flow = studio.flows[0];
  const confirmed = new Set(
    studio.decision_answers.filter((answer) => answer.status === "confirmed").map((answer) => answer.decision_key)
  );
  const decision = flow ? flow.decisions.find((item) => !confirmed.has(item.key)) : undefined;
  const option = decision ? decision.options.find((item) => item.deltas.length > 0) : undefined;
  if (!option) {
    return { option: "", proposals: 0, diagram };
  }
  return {
    diagram,
    option: option.label,
    proposals: option.deltas.filter((delta) => delta.op === "adds_call" || delta.op === "adds_container").length,
  };
}

// previewOption checks how the diagram previews the changes of an option.
// It presses "Show on the diagram" on the option and reports whether the
// System view came forward, how many proposals the diagram drew and what
// the view said; then presses "Stop showing" and reports how many are left.
// With split true it then turns Split on, so that the option stays on screen
// beside the diagram. It presses "Show on the diagram" again, moves the
// keyboard onto the option and away, and reports how many proposals are
// still drawn: a held preview stays. After "Stop showing" it moves the
// keyboard to the option, reports how many proposals the diagram drew,
// moves the keyboard away, and reports how many are left.
async function previewOption(tab, expected, split) {
  const settle = () => evaluate(tab, "new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)))");
  const waitFor = async (expression, ms = 10000) => {
    const deadline = Date.now() + ms;
    while (!(await evaluate(tab, expression)) && Date.now() < deadline) {
      await new Promise((resolve) => setTimeout(resolve, 50));
    }
  };
  const choice = ".studio-decision-choice[data-option=" + JSON.stringify(expected.option) + "]";
  const proposals = "document.querySelectorAll('.studio-system-viewer .mdl-proposed').length";
  const says = "(document.querySelector('.studio-system-preview') || { textContent: '' }).textContent";
  const facts = {
    offered: false,
    system_shown: false,
    held: 0,
    says: "",
    after_stop: -1,
    held_after_leaving: -1,
    focused: -1,
    after_blur: -1,
  };
  facts.offered = await evaluate(tab, "document.querySelector(" + JSON.stringify(choice + " .studio-decision-show") + ") !== null");
  if (!facts.offered) {
    return facts;
  }
  await evaluate(tab, "document.querySelector(" + JSON.stringify(choice + " .studio-decision-show") + ").click()");
  await settle();
  facts.system_shown = await evaluate(tab, "document.getElementById('studio-tab-system').getAttribute('aria-selected') === 'true'");
  await waitFor(proposals + " >= " + Math.max(1, expected.proposals));
  facts.held = await evaluate(tab, proposals);
  facts.says = await evaluate(tab, says);
  await evaluate(tab, "(() => { const stop = document.querySelector('.studio-system-preview-stop'); if (stop) { stop.click(); } })()");
  await waitFor(proposals + " === 0", 3000);
  facts.after_stop = await evaluate(tab, proposals);
  if (!split) {
    return facts;
  }
  await evaluate(tab, "document.getElementById('studio-tab-flows').click()");
  await settle();
  await evaluate(tab, "document.querySelector('.studio-split').click()");
  await settle();
  await waitFor("document.querySelectorAll('.studio-system-viewer g.node').length > 0");
  const radio = "document.querySelector(" + JSON.stringify(choice + " input[type=radio]") + ")";
  await evaluate(tab, "document.querySelector(" + JSON.stringify(choice + " .studio-decision-show") + ").click()");
  await waitFor(proposals + " >= " + Math.max(1, expected.proposals));
  await evaluate(tab, radio + ".focus()");
  await settle();
  await evaluate(tab, "document.activeElement.blur()");
  await settle();
  facts.held_after_leaving = await evaluate(tab, proposals);
  await evaluate(tab, "(() => { const stop = document.querySelector('.studio-system-preview-stop'); if (stop) { stop.click(); } })()");
  await waitFor(proposals + " === 0", 3000);
  await evaluate(tab, radio + ".focus()");
  await waitFor(proposals + " >= " + Math.max(1, expected.proposals), 5000);
  facts.focused = await evaluate(tab, proposals);
  await evaluate(tab, "document.activeElement.blur()");
  await waitFor(proposals + " === 0", 3000);
  facts.after_blur = await evaluate(tab, proposals);
  return facts;
}

// stageChecks checks what the stage keeps and passes between views, at a
// 1440x900 window. It mounts each subject on a fresh page and reports:
//   - kept: the user's own answer to a decision and the moment of a walk,
//     read back after showing the System view and coming back to Flows;
//     then, once another change is mounted over it, the answer and the
//     walk the new change's views start with;
//   - highlighted: how many elements and relationships the diagram beside
//     the Flows view highlights at the first moment of a walk, and after
//     the walk stops;
//   - layout: whether the System view offers to write the arrangement of the
//     repository's diagram when it is not written, and when it is, and what
//     the page was handed when the user pressed it;
//   - released: how many proposals the diagram draws for a held preview
//     once the decision is answered;
//   - unshowable: whether an option whose only change is a person's approval
//     on a step offers to show it on the diagram;
//   - drawer: the Changes drawer on the building fixture: whether it took
//     the keyboard, how many changes each group lists, and what the page
//     was handed when the user moved the first queued change down, paused
//     the queue and stopped the build; and whether Escape closed it and
//     gave the keyboard back to the bar's change switcher;
//   - live: the Try Live drawer on the building fixture (no live target:
//     what the page was handed when the user asked the Builder to start
//     one) and on the verified fixture (a running target: how many services
//     it lists, and what the page was handed when the user stopped it,
//     asked for a prompt draft on one service and chose another model), and
//     whether Escape gave the keyboard back to "Try it live";
//   - evidence: the Verification Evidence sheet the bar opens, on the
//     verified fixture with its approval on record (the verdict, how many
//     scenarios and service binaries it lists, the request it offers and
//     hands the page, and whether Escape gives the keyboard back to the
//     bar) and with no approval yet (the request it offers and hands);
//   - review: the fixes of the 2C-3 review: whether a stop-build
//     confirmation survives another build becoming the open one, whether
//     a refused prompt-draft request keeps the user's draft, which of an
//     unanswered decision's review notes wait and can be dismissed on a
//     proposal and on an agreed change, and whether the Changes drawer
//     opened from the Team surface of a small window is shown;
//   - checks: the Checks drawer when a decision settles the review note
//     (how many notes wait for the user, how many can be dismissed, and
//     what the note says of its decision), and when no decision settles it:
//     whether it starts closed, how many checks it lists once open, how
//     many wait for the user, and what the page was handed when the user
//     dismissed the note with a reason;
//   - revision: a revision the Architect proposed while the change is built:
//     what the banner offers on the revision in force and on the proposal,
//     and what the page was handed when the user reviewed, adopted and
//     declined it;
//   - build: for a change being built, how many services its build divides
//     into and how many are checked (from the fixture), what the banner
//     above the views says, how many bands of the Flows canvas carry a mark,
//     and how many badges the system's diagram draws; and, once the check of
//     the Tester's tests found something, which findings the banner lists
//     when they are that check's and when they are an older check's;
//   - errors: what failed on the page meanwhile.
async function stageChecks(tab, page, fixtureText) {
  const settle = () => evaluate(tab, "new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)))");
  const fresh = async (subject) => {
    await navigate(tab, page);
    await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(JSON.stringify(subject)) + ")");
    await settle();
  };
  const click = async (selector) => {
    await evaluate(tab, "document.querySelector(" + JSON.stringify(selector) + ").click()");
    await settle();
  };
  const waitFor = async (expression, ms = 10000) => {
    const deadline = Date.now() + ms;
    while (!(await evaluate(tab, expression)) && Date.now() < deadline) {
      await new Promise((resolve) => setTimeout(resolve, 50));
    }
  };
  const type = (selector, value) =>
    evaluate(
      tab,
      "(() => { const field = document.querySelector(" +
        JSON.stringify(selector) +
        "); Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(field, " +
        JSON.stringify(value) +
        "); field.dispatchEvent(new Event('input', { bubbles: true })); })()"
    );
  const fixture = (name) => JSON.parse(fixtureText(name));
  const nodes = "document.querySelectorAll('.studio-system-viewer g.node').length";
  const proposals = "document.querySelectorAll('.studio-system-viewer .mdl-proposed').length";
  const facts = {
    kept: {},
    highlighted: {},
    layout: {},
    released: -1,
    unshowable: true,
    build: {},
    drawer: {},
    live: {},
    checks: {},
    pending: {},
    revision: {},
    evidence: {},
    review: {},
    canvas: {},
    show_step: {},
    errors: [],
  };
  const collect = async () => facts.errors.push(...(await evaluate(tab, "window.studioProto.errors.slice()")));
  await setViewport(tab, 1440, 900, false);

  // What the user started in Flows is there after a visit to the diagram.
  await fresh(fixture("4_open_decisions_skeptic"));
  await type(".studio-decision-own", "Ask the release manager");
  for (const control of [".studio-walk-start", ".studio-walk-next", ".studio-walk-next"]) {
    await click(control);
  }
  await click("#studio-tab-system");
  await click("#studio-tab-flows");
  const kept =
    "(() => { const own = document.querySelector('.studio-decision-own'); const position = document.querySelector('.studio-walk-position');" +
    " return { own: own ? own.value : '', position: position ? position.textContent : '' }; })()";
  facts.kept = await evaluate(tab, kept);
  // Another change, mounted over the first as the page does when the user
  // opens it.
  const other = fixture("4_open_decisions_skeptic");
  other.change.change_id = other.change.change_id + "_other";
  await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(JSON.stringify(other)) + ")");
  await settle();
  facts.kept.after_another_change = await evaluate(tab, kept);
  await collect();

  // The diagram beside a walk highlights the services and calls of the
  // steps happening.
  await fresh(fixture("6_ready_to_agree"));
  await click(".studio-split");
  await waitFor(nodes + " > 0");
  await click(".studio-walk-start");
  await waitFor("document.querySelectorAll('.studio-system-viewer .mdl-highlighted').length > 0", 3000);
  facts.highlighted.during = await evaluate(tab, "document.querySelectorAll('.studio-system-viewer .mdl-highlighted').length");
  await click(".studio-walk-stop");
  await waitFor("document.querySelectorAll('.studio-system-viewer .mdl-highlighted').length === 0", 3000);
  facts.highlighted.after = await evaluate(tab, "document.querySelectorAll('.studio-system-viewer .mdl-highlighted').length");
  await collect();

  // The design in the repository, with an arrangement not written yet, and
  // once written.
  const repository = (dirty) => {
    const subject = fixture("6_ready_to_agree");
    subject.change = null;
    subject.build = null;
    subject.studio.subject_kind = "repository_head";
    subject.studio.baseline_layout_dirty = dirty;
    delete subject.studio.change_id;
    delete subject.studio.request_revision;
    delete subject.studio.agreement;
    return subject;
  };
  const writeOffered = "document.querySelector('.studio-system-write') !== null";
  await fresh(repository(false));
  await click("#studio-tab-system");
  await waitFor(nodes + " > 0");
  facts.layout.offered_when_written = await evaluate(tab, writeOffered);
  await fresh(repository(true));
  await click("#studio-tab-system");
  await waitFor(nodes + " > 0");
  facts.layout.offered_when_unwritten = await evaluate(tab, writeOffered);
  if (facts.layout.offered_when_unwritten) {
    await click(".studio-system-write");
  }
  facts.layout.handed = await evaluate(tab, "window.studioProto.actions.filter((action) => action === 'write-layout').length");
  await collect();

  // A held preview ends once the decision it belongs to is answered.
  const open = fixture("4_open_decisions_skeptic");
  const preview = expectedPreview(open.studio);
  if (preview.option !== "") {
    await fresh(open);
    const choice = ".studio-decision-choice[data-option=" + JSON.stringify(preview.option) + "]";
    await click(choice + " .studio-decision-show");
    await waitFor(proposals + " > 0");
    await click("#studio-tab-flows");
    await click(choice + " input[type=radio]");
    await click(".studio-decision-answer-button");
    await click("#studio-tab-system");
    await waitFor(proposals + " === 0", 3000);
    facts.released = await evaluate(tab, proposals);
  }
  await collect();

  // A change being built: the banner, the marks on the bands, the badges on
  // the diagram.
  const building = fixture("7_building_slices");
  const slices = building.build.build.slices;
  facts.build.services = slices.length;
  facts.build.checked = slices.filter((slice) => slice.state === "checked").length;
  await fresh(building);
  facts.build.banner = await evaluate(tab, "(document.querySelector('.studio-build-summary') || { textContent: '' }).textContent");
  facts.build.band_marks = await evaluate(tab, "document.querySelectorAll('.studio-band-mark').length");
  await click("#studio-tab-system");
  await waitFor(nodes + " > 0");
  await waitFor("document.querySelectorAll('.studio-system-viewer .mdl-badge').length > 0", 3000);
  facts.build.diagram_badges = await evaluate(tab, "document.querySelectorAll('.studio-system-viewer .mdl-badge').length");
  const checkedTests = (checkedAt) => {
    const subject = fixture("7_building_slices");
    const build = subject.build.build;
    build.test_writer.tests = { state: "needs_changes", checked_at: "2026-11-29T22:05:00Z", finding_count: 1 };
    subject.workspace.findings = {
      change_id: subject.build.change_id,
      request_revision: build.request_revision,
      started_at: build.started_at,
      report: build.test_writer.report,
      checked_at: checkedAt,
      findings: ["rollback_confirmed asserts nothing"],
    };
    return subject;
  };
  const listed = "[...document.querySelectorAll('.studio-tester-findings li')].map((item) => item.textContent)";
  await fresh(checkedTests("2026-11-29T22:05:00Z"));
  facts.build.findings = await evaluate(tab, listed);
  await fresh(checkedTests("2026-11-29T22:04:00Z"));
  facts.build.older_findings = await evaluate(tab, listed);
  await collect();

  // The Workstreams drawer.
  await fresh(building);
  await click(".studio-workstreams");
  const groupSizes =
    "Object.fromEntries([...document.querySelectorAll('.studio-change-group')].map((group) =>" +
    " [group.querySelector('.studio-change-group-title').textContent, group.querySelectorAll('.studio-change').length]))";
  facts.drawer.took_keyboard = await evaluate(tab, "document.activeElement === document.querySelector('.studio-workstreams-drawer')");
  facts.drawer.groups = await evaluate(tab, groupSizes);
  await click(".studio-change-group .studio-change [aria-label^='Move down']");
  await click(".studio-queue-pause");
  await click(".studio-stop-ask");
  await click(".studio-stop-build");
  facts.drawer.handed = await evaluate(tab, "window.studioProto.actions.filter((action) => /^(queue|paused|drop):/.test(action))");
  await evaluate(
    tab,
    "document.querySelector('.studio-workstreams-drawer').dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))"
  );
  await settle();
  facts.drawer.closed = await evaluate(tab, "document.querySelector('.studio-workstreams-drawer') === null");
  facts.drawer.keyboard_back = await evaluate(tab, "document.activeElement === document.querySelector('.studio-workstreams')");
  // A confirmation to stop one build does not stop the next one: another
  // build becomes the open one while the user is asked.
  await fresh(building);
  await click(".studio-workstreams");
  await click(".studio-stop-ask");
  const restarted = fixture("7_building_slices");
  restarted.workspace.changes.open_build.started_at = "2026-11-29T23:00:00Z";
  await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(JSON.stringify(restarted)) + ")");
  await settle();
  facts.review.stop_confirm_kept = await evaluate(tab, "document.querySelector('.studio-stop-build') !== null");
  await collect();

  // The Try Live drawer, with no live target and with one running.
  await fresh(building);
  await click(".studio-try-live");
  await click(".studio-live-ask-start");
  // The page is loaded again for the next fixture: read what it was handed.
  const asked = await evaluate(tab, "window.studioProto.actions.filter((action) => action.startsWith('builder:'))");
  await fresh(fixture("8_verified_day2_diff"));
  facts.live.banner = await evaluate(tab, "(document.querySelector('.studio-build-summary') || { textContent: '' }).textContent");
  await click(".studio-try-live");
  facts.live.services = await evaluate(tab, "document.querySelectorAll('.studio-live-drawer .studio-change').length");
  await click(".studio-live-stop");
  await evaluate(
    tab,
    "(() => { const select = document.querySelector('.studio-live-draft select'); Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value').set.call(select, 'commander');" +
      " select.dispatchEvent(new Event('change', { bubbles: true })); })()"
  );
  await settle();
  await evaluate(
    tab,
    "(() => { const field = document.querySelector('.studio-live-draft-words'); Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set.call(field, 'Answer in two sentences');" +
      " field.dispatchEvent(new Event('input', { bubbles: true })); })()"
  );
  await settle();
  await click(".studio-live-draft-send");
  await click(".studio-live-model-form [aria-pressed='false']");
  await type(".studio-live-model-name", "claude-sonnet-5-5");
  await settle();
  await click(".studio-live-model-save");
  facts.live.handed = [
    ...asked,
    ...(await evaluate(tab, "window.studioProto.actions.filter((action) => /^(builder|model):/.test(action) || action === 'stop-live')")),
  ];
  await evaluate(
    tab,
    "document.querySelector('.studio-live-drawer').dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))"
  );
  await settle();
  facts.live.keyboard_back = await evaluate(tab, "document.activeElement === document.querySelector('.studio-try-live')");
  // A request the page refuses keeps the draft the user wrote.
  await click(".studio-try-live");
  await evaluate(tab, "window.studioProto.hold = true");
  await evaluate(
    tab,
    "(() => { const field = document.querySelector('.studio-live-draft-words'); Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set.call(field, 'Answer in one sentence');" +
      " field.dispatchEvent(new Event('input', { bubbles: true })); })()"
  );
  await settle();
  await click(".studio-live-draft-send");
  await evaluate(tab, "window.studioProto.settle('The Builder is not running')");
  await settle();
  await evaluate(tab, "window.studioProto.hold = false");
  facts.review.refused_draft = await evaluate(tab, "document.querySelector('.studio-live-draft-words').value");
  await collect();

  // The Checks drawer, with a review note a decision settles.
  await fresh(fixture("6_ready_to_agree"));
  await click(".studio-checks-summary");
  facts.checks.settled = {
    awaiting: await evaluate(tab, "document.querySelectorAll('.studio-check-state[data-awaiting=\"true\"]').length"),
    dismissable: await evaluate(tab, "document.querySelectorAll('.studio-check-dismiss').length"),
    state: await evaluate(tab, "document.querySelector('[data-finding-id=\"finding_01\"] .studio-check-state').textContent"),
  };

  // A review note whose decision is not answered yet waits for it; it can
  // be dismissed on a proposal, not once the change is agreed.
  const unanswered = fixture("6_ready_to_agree");
  unanswered.studio.decision_answers = [];
  // The server's verdict on that proposal: the decision and the note wait.
  unanswered.studio.agreement = {
    state: "blocked",
    blockers: [
      { kind: "decision", target_key: "rollback_gate", message: "Answer the rollback decision" },
      { kind: "review_note", target_key: "finding_01", message: "Resolve the review note" },
    ],
  };
  const noteOf = async (subject) => {
    await fresh(subject);
    await click(".studio-checks-summary");
    return {
      awaiting: await evaluate(tab, "document.querySelectorAll('.studio-check-state[data-awaiting=\"true\"]').length"),
      dismissable: await evaluate(tab, "document.querySelectorAll('.studio-check-dismiss').length"),
      state: await evaluate(tab, "document.querySelector('[data-finding-id=\"finding_01\"] .studio-check-state').textContent"),
    };
  };
  facts.review.awaiting_proposal = await noteOf(unanswered);
  const agreedNotes = structuredClone(unanswered);
  agreedNotes.studio.subject_kind = "confirmed";
  agreedNotes.change.status = "confirmed";
  // The server gives an agreed revision no agreement verdict.
  delete agreedNotes.studio.agreement;
  facts.review.awaiting_agreed = await noteOf(agreedNotes);
  await collect();

  // The Checks drawer, with a review note no decision settles.
  const unsettled = fixture("6_ready_to_agree");
  for (const finding of unsettled.studio.skeptic_findings) {
    delete finding.addressed_by_decision_key;
  }
  for (const decision of [...unsettled.studio.decisions, ...unsettled.studio.flows.flatMap((flow) => flow.decisions)]) {
    delete decision.addresses_finding_id;
  }
  // The server's verdict: every note that needs a decision waits for one.
  const waiting = unsettled.studio.skeptic_findings.filter(
    (finding) => finding.status === "needs_decision" && finding.dismissed_reason === undefined
  );
  unsettled.studio.agreement = {
    state: "blocked",
    blockers: waiting.map((finding) => ({ kind: "review_note", target_key: finding.id, message: "Resolve " + finding.id })),
  };
  // dismissIn dismisses the first review note offered inside scope, with a
  // reason, and returns the dismissals handed to the page: none when
  // nothing inside scope offers one.
  const dismissIn = async (scope) => {
    if (!(await evaluate(tab, "document.querySelector('" + scope + " .studio-check-dismiss') !== null"))) {
      return [];
    }
    await click(scope + " .studio-check-dismiss");
    await evaluate(
      tab,
      "(() => { const field = document.querySelector('" + scope + " .studio-check-reason'); Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set.call(field, 'The deploy controller has its own gate');" +
        " field.dispatchEvent(new Event('input', { bubbles: true })); })()"
    );
    await settle();
    await click(scope + " .studio-check-dismiss-send");
    return evaluate(tab, "window.studioProto.actions.filter((action) => action.startsWith('dismiss:'))");
  };
  facts.checks.expected_handed = unsettled.studio.skeptic_findings
    .filter((finding) => finding.status === "needs_decision")
    .slice(0, 1)
    .map((finding) => "dismiss:" + finding.id + ":The deploy controller has its own gate");
  // The notes shown above the flows, where "decisions left" leads, offer
  // the same dismissal without opening the drawer.
  await fresh(unsettled);
  facts.checks.in_flow = await evaluate(tab, "document.querySelectorAll('.studio-review-notes .studio-check-dismiss').length");
  facts.checks.status = await evaluate(tab, "(document.querySelector('.studio-status') || { textContent: '' }).textContent");
  facts.checks.handed_in_flow = await dismissIn(".studio-review-notes");
  await fresh(unsettled);
  facts.checks.summary = await evaluate(tab, "document.querySelector('.studio-checks-summary').textContent");
  // The note says what it is about, and the step it is about is marked.
  facts.checks.about = await evaluate(tab, "(document.querySelector('.studio-review-notes .studio-review-note-about') || { textContent: '' }).textContent");
  facts.checks.note_badge = await evaluate(tab, "(document.querySelector('.studio-review-notes [data-review-note] .highbay-badge') || { textContent: '' }).textContent");
  facts.checks.noted_steps = await evaluate(
    tab,
    "[...document.querySelectorAll('li.studio-step')].filter((step) => step.querySelector('[data-mark=\"review-note\"]') !== null).map((step) => step.dataset.stepKey)"
  );
  const firstNote = waiting[0];
  const notedStep = unsettled.studio.flows.flatMap((flow) => flow.steps).find((step) => step.key === firstNote.target_key);
  facts.checks.expected_about = notedStep === undefined ? "" : notedStep.summary;
  facts.checks.expected_noted = waiting.map((finding) => finding.target_key);
  // A note on a step whose Decision the user answered says so, and its
  // dismissal opens with that answer as the reason.
  facts.checks.settle_line = await evaluate(tab, "(document.querySelector('.studio-review-notes .studio-review-note-settle') || { textContent: '' }).textContent");
  await click(".studio-review-notes .studio-check-dismiss");
  facts.checks.suggested = await evaluate(tab, "(document.querySelector('.studio-review-notes .studio-check-reason') || { value: '' }).value");
  const answeredDecision = unsettled.studio.decisions.find((decision) => decision.step_key === firstNote.target_key || decision.key === firstNote.target_key);
  const answered =
    answeredDecision === undefined
      ? undefined
      : unsettled.studio.decision_answers.find((item) => item.decision_key === answeredDecision.key && item.status === "confirmed");
  facts.checks.expected_suggested =
    answered === undefined ? "" : "Settled by the answer to “" + answeredDecision.prompt + "”: " + answered.answer;
  // An answer since replaced settles nothing: the note says nothing of it.
  const replaced = structuredClone(unsettled);
  for (const item of replaced.studio.decision_answers) {
    if (answeredDecision !== undefined && item.decision_key === answeredDecision.key) {
      item.status = "superseded";
    }
  }
  await fresh(replaced);
  facts.checks.settle_line_replaced = await evaluate(
    tab,
    "(document.querySelector('.studio-review-notes .studio-review-note-settle') || { textContent: '' }).textContent"
  );
  await fresh(unsettled);
  facts.checks.starts_closed = await evaluate(tab, "document.querySelector('.studio-checks').open === false");
  await click(".studio-checks-summary");
  facts.checks.listed = await evaluate(tab, "document.querySelectorAll('.studio-check').length");
  facts.checks.awaiting = await evaluate(tab, "document.querySelectorAll('.studio-check-state[data-awaiting=\"true\"]').length");
  facts.checks.expected_listed = unsettled.studio.diagnostics.length + unsettled.studio.skeptic_findings.length;
  facts.checks.expected_awaiting = waiting.length;
  facts.checks.handed = await dismissIn(".studio-checks");
  // Opening the reason moves the keyboard to it; Escape gives it back.
  await fresh(unsettled);
  await click(".studio-review-notes .studio-check-dismiss");
  facts.checks.reason_has_keyboard = await evaluate(tab, "document.activeElement === document.querySelector('.studio-review-notes .studio-check-reason')");
  await evaluate(tab, "document.activeElement.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))");
  await settle();
  facts.checks.escape_keyboard_back = await evaluate(tab, "document.activeElement === document.querySelector('.studio-review-notes .studio-check-dismiss')");
  // A note the user thinks applies is handed to the Architect in one
  // press; the keyboard stays on the button, which says it was sent.
  await fresh(unsettled);
  await evaluate(tab, "(() => { const ask = document.querySelector('.studio-review-notes .studio-review-note-ask'); if (ask) { ask.focus(); ask.click(); } })()");
  await settle();
  facts.checks.asked = await evaluate(tab, "window.studioProto.actions.filter((action) => action.startsWith('architect:'))");
  facts.checks.asked_label = await evaluate(tab, "(document.querySelector('.studio-review-notes .studio-review-note-ask') || { textContent: '' }).textContent");
  facts.checks.asked_keyboard = await evaluate(tab, "document.activeElement !== null && document.activeElement.classList.contains('studio-review-note-ask')");
  facts.checks.expected_asked_note = waiting[0].title;
  // Ready, the notes are all settled.
  await fresh(fixture("6_ready_to_agree"));
  facts.checks.ready_summary = await evaluate(tab, "(document.querySelector('.studio-checks-summary') || { textContent: '' }).textContent");
  // A note an open Decision settles is left to settle, as the drawer says,
  // until the Decision is answered.
  await fresh(fixture("4_open_decisions_skeptic"));
  facts.checks.decision_summary = await evaluate(tab, "(document.querySelector('.studio-checks-summary') || { textContent: '' }).textContent");
  await click(".studio-checks-summary");
  facts.checks.decision_awaiting = await evaluate(tab, "document.querySelectorAll('.studio-check-state[data-awaiting=\"true\"]').length");
  // A Decision names the step it is about; Show the step brings that step
  // into the view, clear of everything over it, with the keyboard on it.
  const deciding = fixture("2_first_frame_story");
  await fresh(deciding);
  facts.show_step.about = await evaluate(tab, "(document.querySelector('.studio-decision-step') || { textContent: '' }).textContent");
  await click(".studio-decision-show-step");
  await settle();
  facts.show_step.focused = await evaluate(tab, "(document.activeElement && document.activeElement.dataset.stepKey) || ''");
  facts.show_step.clear = await evaluate(
    tab,
    "(() => { const step = document.activeElement; const pane = step.closest('.studio-pane').getBoundingClientRect(); const box = step.getBoundingClientRect();" +
      " const shown = document.elementFromPoint(box.left + box.width / 2, box.top + 12);" +
      " return box.left >= pane.left && box.right <= pane.right && box.top >= pane.top && box.bottom <= pane.bottom && shown !== null && step.contains(shown); })()"
  );
  const decided = deciding.studio.flows[0].decisions[0];
  const decidedStep = deciding.studio.flows[0].steps.find((step) => step.key === decided.step_key);
  facts.show_step.expected_key = decided.step_key;
  facts.show_step.expected_name = decidedStep.summary;
  // A new revision with the note still open offers to ask again.
  const nextRevision = structuredClone(unsettled);
  nextRevision.studio.request_revision = "4".repeat(64);
  nextRevision.change.request_revision = "4".repeat(64);
  await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(JSON.stringify(nextRevision)) + ")");
  await settle();
  facts.checks.asked_again_label = await evaluate(tab, "(document.querySelector('.studio-review-notes .studio-review-note-ask') || { textContent: '' }).textContent");
  await collect();

  // The Verification Evidence sheet, with the approval on record and
  // before it.
  const landing = "window.studioProto.actions.filter((action) => /^(approve-merge|merge):/.test(action))";
  await fresh(fixture("8_verified_day2_diff"));
  facts.evidence.bar = await evaluate(tab, "document.querySelector('.studio-primary').textContent");
  await click(".studio-primary");
  facts.evidence.verdict = await evaluate(tab, "document.querySelector('.studio-evidence-verdict').textContent");
  facts.evidence.scenarios = await evaluate(tab, "document.querySelectorAll('.studio-evidence .studio-change').length");
  facts.evidence.binaries = await evaluate(tab, "document.querySelectorAll('.studio-evidence-binaries dt').length");
  facts.evidence.offered = await evaluate(tab, "document.querySelector('.studio-evidence-land').textContent");
  facts.evidence.bar_handed = await evaluate(tab, "window.studioProto.actions.filter((action) => action.startsWith('primary:')).length");
  await click(".studio-evidence-land");
  const merged = await evaluate(tab, landing);
  await evaluate(tab, "document.querySelector('.studio-evidence').dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))");
  await settle();
  facts.evidence.keyboard_back = await evaluate(tab, "document.activeElement === document.querySelector('.studio-primary')");
  // The sheet belongs to its change: another change on screen closes it.
  await click(".studio-primary");
  await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(JSON.stringify(fixture("7_building_slices"))) + ")");
  await settle();
  facts.evidence.closed_on_another_change = await evaluate(tab, "document.querySelector('.studio-evidence') === null");
  const unapproved = fixture("8_verified_day2_diff");
  delete unapproved.change.approval;
  unapproved.workspace.verification.review.approval = { state: "available" };
  await fresh(unapproved);
  facts.evidence.unapproved_bar = await evaluate(tab, "document.querySelector('.studio-primary').textContent");
  await click(".studio-primary");
  facts.evidence.unapproved_offered = await evaluate(tab, "document.querySelector('.studio-evidence-land').textContent");
  facts.evidence.unapproved_parts = await evaluate(tab, "[...document.querySelectorAll('.studio-evidence h3')].map((title) => title.textContent)");
  facts.evidence.unapproved_notice = await evaluate(tab, "(document.querySelector('.studio-evidence-notice') || { textContent: '' }).textContent");
  await click(".studio-evidence-land");
  facts.evidence.handed = [...merged, ...(await evaluate(tab, landing))];
  await collect();

  // A revision proposed while the change is built.
  const proposed = "9".repeat(64);
  const withProposal = () => {
    const subject = fixture("7_building_slices");
    subject.change.proposed_revision = {
      request_revision: proposed,
      prompt: "Also page the secondary on-call",
      summary: "Page the secondary on-call after a confirmed rollback",
      revision_note: "Adds a paging step after the rollback is confirmed.",
      changed_design_files: ["design/stories/incidents.go"],
      examples: [],
      preserved_behaviors: [],
    };
    return subject;
  };
  const offered =
    "[...document.querySelectorAll('.studio-revision-banner button')].map((button) => button.textContent + (button.getAttribute('aria-disabled') === 'true' ? ' (disabled)' : ''))";
  await fresh(withProposal());
  facts.revision.in_force = await evaluate(tab, offered);
  await click(".studio-revision-review");
  await click(".studio-revision-decline");
  const reviewing = withProposal();
  reviewing.studio.request_revision = proposed;
  reviewing.studio.subject_kind = "proposal";
  reviewing.studio.agreement = { state: "ready", blockers: [] };
  const inForce = await evaluate(tab, "window.studioProto.actions.filter((action) => /^(review|adopt|decline):/.test(action))");
  // While the proposal cannot be agreed, Adopt waits and hands nothing.
  const blocked = structuredClone(reviewing);
  blocked.studio.agreement = { state: "blocked", blockers: [{ kind: "decision", message: "Answer the rollback decision" }] };
  await fresh(blocked);
  facts.revision.blocked = await evaluate(tab, offered);
  facts.revision.waiting = await evaluate(tab, "(document.querySelector('.studio-revision-wait') || { textContent: '' }).textContent");
  facts.revision.adopt_described = await evaluate(
    tab,
    "(() => { const id = document.querySelector('.studio-revision-adopt').getAttribute('aria-describedby'); const said = id === null ? null : document.getElementById(id); return said === null ? '' : said.textContent; })()"
  );
  facts.revision.bar_button = await evaluate(tab, "document.querySelector('.studio-primary') !== null");
  facts.revision.badge = await evaluate(tab, "document.querySelector('.studio-subject').textContent");
  facts.revision.build_banner = await evaluate(tab, "document.querySelector('.studio-build-banner') !== null");
  await click(".studio-revision-adopt");
  facts.revision.blocked_handed = await evaluate(tab, "window.studioProto.actions.filter((action) => action.startsWith('adopt:')).length");
  await fresh(reviewing);
  facts.revision.reviewing = await evaluate(tab, offered);
  await click(".studio-revision-adopt");
  await click(".studio-revision-back");
  // A proposal whose draft does not evaluate can still be left or declined.
  const failing = structuredClone(reviewing);
  failing.studio.refresh_state = "failed";
  failing.studio.diagnostics = [{ code: "compile_error", message: "design/stories/incidents.go:12: undefined: Page" }];
  const beforeFailing = await evaluate(tab, "window.studioProto.actions.filter((action) => /^(review|adopt|decline):/.test(action))");
  await fresh(failing);
  facts.revision.on_errors = await evaluate(tab, offered);
  facts.revision.handed = [...inForce, ...beforeFailing];
  await collect();

  // Changes asked on steps the design does not show yet. A question asked
  // about a step makes it await nothing. A reworded step keeps agreeing
  // behind a confirmation whichever flow is shown, until the design shows
  // the change; the confirmation goes away by itself then, and Adopt asks
  // the same on a proposed revision.
  const stepChange = async (kind, words) => {
    await click("li.studio-step .studio-step-change");
    await click('.studio-step-actions [data-change="' + kind + '"]');
    await evaluate(
      tab,
      "(() => { const field = document.querySelector('.studio-step-actions-words'); Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(field, " +
        JSON.stringify(words) +
        "); field.dispatchEvent(new Event('input', { bubbles: true })); })()"
    );
    await settle();
    await click(".studio-step-actions-send");
  };
  const pickFlow = async (key) => {
    await evaluate(
      tab,
      "(() => { const picker = document.querySelector('.studio-flow-picker select'); Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value').set.call(picker, " +
        JSON.stringify(key) +
        "); picker.dispatchEvent(new Event('change', { bubbles: true })); })()"
    );
    await settle();
  };
  const mountAgain = async (subject) => {
    await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(JSON.stringify(subject)) + ")");
    await settle();
  };
  // clickIf presses what selector names when it is on screen, so that a
  // confirmation that never showed fails its check rather than the run.
  const clickIf = async (selector) => {
    if (await evaluate(tab, "document.querySelector(" + JSON.stringify(selector) + ") !== null")) {
      await click(selector);
    }
  };
  const pendingFacts = "(() => ({ badges: document.querySelectorAll('.studio-step-pending').length," +
    " status: (document.querySelector('.studio-status') || { textContent: '' }).textContent," +
    " confirm: (document.querySelector('.studio-pending-confirm') || { textContent: '' }).textContent," +
    " agreed: window.studioProto.actions.filter((action) => action.startsWith('primary:')).length," +
    " quiet: (document.querySelector('.studio-primary') || { dataset: {} }).dataset.quiet === 'true'," +
    " label: (document.querySelector('.studio-primary') || { textContent: '' }).textContent }))()";
  const twoFlows = fixture("6_ready_to_agree");
  const firstFlow = twoFlows.studio.flows[0].key;
  const second = structuredClone(twoFlows.studio.flows[0]);
  second.key = "second_flow";
  second.title = "Second flow";
  second.decisions = [];
  twoFlows.studio.flows.push(second);
  facts.pending = {};
  await fresh(twoFlows);
  await stepChange("ask", "Why does this step page the on-call?");
  await click(".studio-primary");
  facts.pending.after_question = await evaluate(tab, pendingFacts);
  await fresh(twoFlows);
  await stepChange("reword", "Page the incident commander");
  facts.pending.on_proposal = await evaluate(tab, "(document.querySelector('.studio-pending-notice') || { textContent: '' }).textContent");
  await pickFlow("second_flow");
  await click(".studio-primary");
  facts.pending.other_flow = await evaluate(tab, pendingFacts);
  await clickIf(".studio-pending-wait");
  facts.pending.wait_keyboard_back = await evaluate(tab, "document.activeElement === document.querySelector('.studio-primary')");
  await pickFlow(firstFlow);
  facts.pending.back_on_flow = await evaluate(tab, pendingFacts);
  await click(".studio-primary");
  await mountAgain(twoFlows);
  facts.pending.same_design = await evaluate(tab, pendingFacts);
  const revised = structuredClone(twoFlows);
  revised.studio.flows[0].steps[0].summary = "Page the incident commander";
  await mountAgain(revised);
  facts.pending.revised = await evaluate(tab, pendingFacts);
  await click(".studio-primary");
  facts.pending.agreed_after_revision = await evaluate(tab, pendingFacts);
  // A step change asked while the agreed change builds says what it does
  // to the build.
  await fresh(building);
  await stepChange("reword", "Page the incident commander");
  facts.pending.on_agreed = await evaluate(tab, "(document.querySelector('.studio-pending-notice') || { textContent: '' }).textContent");
  // Adopt on a proposed revision whose step change is pending.
  const proposing = withProposal();
  proposing.studio.request_revision = proposed;
  proposing.studio.subject_kind = "proposal";
  proposing.studio.agreement = { state: "ready", blockers: [] };
  await fresh(proposing);
  await stepChange("reword", "Page the incident commander");
  await click(".studio-revision-adopt");
  facts.pending.adopt = await evaluate(
    tab,
    "(() => ({ confirm: (document.querySelector('.studio-revision-banner .studio-pending-confirm') || { textContent: '' }).textContent," +
      " adopted: window.studioProto.actions.filter((action) => action.startsWith('adopt:')).length }))()"
  );
  await clickIf(".studio-revision-banner .studio-pending-go");
  facts.pending.adopted_after = await evaluate(tab, "window.studioProto.actions.filter((action) => action.startsWith('adopt:')).length");
  // Asked again, the confirmation goes away by itself once the proposal
  // shows the change.
  await fresh(proposing);
  await stepChange("reword", "Page the incident commander");
  await click(".studio-revision-adopt");
  const proposingRevised = structuredClone(proposing);
  proposingRevised.studio.flows[0].steps[0].summary = "Page the incident commander";
  await mountAgain(proposingRevised);
  facts.pending.adopt_after_revision = await evaluate(
    tab,
    "(document.querySelector('.studio-revision-banner .studio-pending-confirm') || { textContent: '' }).textContent"
  );
  await collect();

  // On a phone, a diagram whose marks change while another surface hides
  // it opens whole once the user is back on it.
  await setViewport(tab, 375, 812, true);
  const unmarked = fixture("8_verified_day2_diff");
  unmarked.studio.changes = [];
  await fresh(unmarked);
  await evaluate(tab, 'document.getElementById("studio-tab-system").click()');
  await waitFor("document.querySelectorAll('.studio-system-viewer g.node').length > 0");
  await evaluate(tab, "[...document.querySelectorAll('.studio-surface-tab')].find((tab) => tab.textContent.startsWith('Team')).click()");
  await settle();
  await mountAgain(fixture("8_verified_day2_diff"));
  await evaluate(tab, "[...document.querySelectorAll('.studio-surface-tab')].find((tab) => tab.textContent.startsWith('Design')).click()");
  await settle();
  await evaluate(tab, 'document.querySelector(".studio-system-viewer") && document.querySelector(".studio-system-viewer").scrollIntoView({ block: "nearest" })');
  const wholeOnReturn =
    "(() => { const viewer = document.querySelector('.studio-system-viewer'); if (viewer === null) { return false; } const box = viewer.getBoundingClientRect();" +
    " const nodes = [...viewer.querySelectorAll('g.node')]; return nodes.length > 0 && nodes.every((node) => { const at = node.getBoundingClientRect();" +
    " return at.left >= box.left - 1 && at.right <= box.right + 1 && at.top >= box.top - 1 && at.bottom <= box.bottom + 1; }); })()";
  await waitFor(wholeOnReturn, 3000);
  facts.review.whole_after_hidden = await evaluate(tab, wholeOnReturn);
  await setViewport(tab, 1440, 900, false);
  await collect();

  // On a phone, a drawer opened while the view is scrolled down opens over
  // the stage where the user is, and closing it leaves the view where it
  // was.
  await setViewport(tab, 375, 812, true);
  await fresh(fixture("8_verified_day2_diff"));
  const content = "document.querySelector('.studio-stage-content')";
  await evaluate(tab, content + ".scrollTop = 400");
  await settle();
  const scrolledTo = await evaluate(tab, content + ".scrollTop");
  await evaluate(tab, "document.querySelector('.studio-primary').click()");
  await settle();
  facts.review.drawer_at_stage_top = await evaluate(
    tab,
    "(() => { const drawer = document.querySelector('.studio-drawer-slot'); const stage = document.querySelector('.studio-stage');" +
      " if (drawer === null) { return false; } const at = drawer.getBoundingClientRect(); return Math.abs(at.top - stage.getBoundingClientRect().top) <= 1; })()"
  );
  facts.review.scroll_kept_open = (await evaluate(tab, content + ".scrollTop")) === scrolledTo && scrolledTo > 0;
  await evaluate(tab, "(document.querySelector('.studio-drawer-close') || { click() {} }).click()");
  await settle();
  facts.review.scroll_kept_closed = (await evaluate(tab, content + ".scrollTop")) === scrolledTo;
  await setViewport(tab, 1440, 900, false);
  await collect();

  // On a small window, Workstreams opened from the Team surface is shown.
  await setViewport(tab, 900, 900, false);
  await fresh(building);
  await evaluate(tab, "[...document.querySelectorAll('.studio-surface-tab')].find((tab) => tab.textContent.startsWith('Team')).click()");
  await settle();
  await click(".studio-workstreams");
  facts.review.narrow_drawer_shown = await evaluate(
    tab,
    "(() => { const drawer = document.querySelector('.studio-workstreams-drawer'); return drawer !== null && drawer.getClientRects().length > 0; })()"
  );
  await setViewport(tab, 1440, 900, false);
  await collect();

  // An option whose only change has no place on the diagram.
  const approval = fixture("4_open_decisions_skeptic");
  for (const decision of [...approval.studio.decisions, ...approval.studio.flows.flatMap((flow) => flow.decisions)]) {
    for (const option of decision.options) {
      option.deltas = [{ op: "adds_confirmation", target: "execute_rollback" }];
    }
  }
  await fresh(approval);
  facts.unshowable = await evaluate(tab, "document.querySelector('.studio-decision-show') !== null");
  await collect();

  // A flow wider than its pane offers its hidden steps at its edges, and
  // its cards show each step's whole title.
  await fresh(fixture("6_ready_to_agree"));
  const side = (name) =>
    "(document.querySelector('.studio-flow-more[data-side=\"" + name + "\"]') || { getAttribute: () => 'absent' }).getAttribute('aria-disabled')";
  // covering counts the canvas controls drawn over a card.
  const covering =
    "(() => { const cards = [...document.querySelectorAll('.studio-flow-canvas .studio-step')].map((card) => card.getBoundingClientRect());" +
    " return [...document.querySelectorAll('.studio-flow-more')].filter((control) => { const box = control.getBoundingClientRect();" +
    " return box.width > 0 && cards.some((card) => box.left < card.right && card.left < box.right && box.top < card.bottom && card.top < box.bottom); }).length; })()";
  facts.canvas.covering = await evaluate(tab, covering);
  facts.canvas.later_at_first = await evaluate(tab, side("later"));
  facts.canvas.earlier_at_first = await evaluate(tab, side("earlier"));
  await evaluate(
    tab,
    "(() => { const later = document.querySelector('.studio-flow-more[data-side=\"later\"]'); if (later) { later.focus(); later.click(); } })()"
  );
  await waitFor(side("earlier") + " === 'false'", 5000);
  facts.canvas.scrolled = await evaluate(tab, "(document.querySelector('.studio-flow-scroll') || { scrollLeft: 0 }).scrollLeft > 0");
  facts.canvas.earlier_after = await evaluate(tab, side("earlier"));
  // Pressed until nothing is left on the right, it keeps the keyboard.
  const offset = "document.querySelector('.studio-flow-scroll').scrollLeft";
  for (let press = 0; press < 10 && (await evaluate(tab, side("later"))) === "false"; press++) {
    const from = await evaluate(tab, offset);
    await evaluate(tab, "(() => { const later = document.querySelector('.studio-flow-more[data-side=\"later\"]'); if (later) { later.click(); } })()");
    await waitFor(offset + " !== " + from + " && " + side("later") + " !== null", 5000);
    await new Promise((resolve) => setTimeout(resolve, 600));
  }
  facts.canvas.later_at_end = await evaluate(tab, side("later"));
  facts.canvas.keyboard = await evaluate(tab, "document.activeElement !== null && document.activeElement.dataset.side === 'later'");
  facts.canvas.clipped_titles = await evaluate(
    tab,
    "[...document.querySelectorAll('.studio-flow-canvas[data-drawn=\"true\"] .studio-step-summary')]" +
      ".filter((title) => title.scrollHeight > title.clientHeight + 1).map((title) => title.textContent)"
  );
  // Whole flow zooms the canvas out to its pane: every step shows at once,
  // and Actual size brings back the canvas and its edges.
  await evaluate(tab, "document.querySelector('.studio-flow-whole').click()");
  await settle();
  await settle();
  facts.canvas.whole_label = await evaluate(tab, "document.querySelector('.studio-flow-whole').textContent");
  facts.canvas.whole_fits = await evaluate(
    tab,
    "(() => { const scroller = document.querySelector('.studio-flow-scroll'); const box = scroller.getBoundingClientRect();" +
      " return scroller.scrollWidth <= scroller.clientWidth + 1 && [...scroller.querySelectorAll('li.studio-step')].every((step) => {" +
      " const at = step.getBoundingClientRect(); return at.left >= box.left - 1 && at.right <= box.right + 1; }); })()"
  );
  facts.canvas.whole_covering = await evaluate(tab, covering);
  await evaluate(tab, "document.querySelector('.studio-flow-whole').click()");
  await settle();
  await settle();
  facts.canvas.actual_label = await evaluate(tab, "document.querySelector('.studio-flow-whole').textContent");
  facts.canvas.actual_pager = (await evaluate(tab, side("later"))) !== "absent";
  // The day-2 flow at the primary desktop size, whose first lane holds a
  // card at the canvas's top right.
  await setViewport(tab, 1280, 820, false);
  await fresh(fixture("8_verified_day2_diff"));
  facts.canvas.covering += await evaluate(tab, covering);
  facts.canvas.day2_offered = await evaluate(tab, side("later"));
  await setViewport(tab, 1440, 900, false);
  await collect();
  return facts;
}

module.exports = { expectedSystem, systemView, expectedDoc, designDoc, expectedPreview, previewOption, stageChecks };
