// studio_view_checks.cjs holds the checks the Studio frame harness runs on
// the System (C4) and Design Doc views and on the preview of a decision's
// option, each with the function that reads what a fixture expects of it.
// Each check drives an open tab through the DevTools protocol and returns
// what it observed; studio_frame_harness.cjs decides when to run them, and
// the browser test in internal/project asserts on what they return.
"use strict";

const { evaluate } = require("./browser_harness.cjs");

// expectedSystem returns, from a fixture, the view the System (C4) view
// shows first (the first container view, else the first view the model
// declares), how many elements it draws and their keys, and the first
// service of the list under the diagram: the key that names it on the
// diagram and its title. A fixture without a model has no view; one without
// a service has an empty first service.
function expectedSystem(studio) {
  const contract = studio.service_contracts[0];
  const first_service = contract ? { key: contract.container_key || contract.service_key, title: contract.title } : { key: "", title: "" };
  const none = { view: "", nodes: 0, element_keys: [], first_service };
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
  return { view: first.key, nodes: elements.length, element_keys: elements.map((element) => keys.get(element.id) || element.id), first_service };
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
// whileSheetOpen runs while the sheet opened from the list is on screen.
async function systemView(tab, expected, whileSheetOpen) {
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
  const count = 'document.querySelectorAll(".studio-system-viewer g.node").length';
  if (expected.nodes > 0) {
    await waitFor(count + " >= " + expected.nodes);
  }
  const facts = {
    nodes: await evaluate(tab, count),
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
// and where its references lead: the path of the first file it can open (""
// when it has none) and whether that file is a document; for that document,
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
  const first = order.find((file) => written.has(file) || sources.includes(file)) || "";
  const refs = docs.refs.filter((ref) => ref.file === first);
  const key = (serviceKey) => {
    const contract = studio.service_contracts.find((item) => item.service_key === serviceKey);
    return contract ? contract.container_key || contract.service_key : "";
  };
  const service = refs.find((ref) => ref.kind === "service" && key(ref.target) !== "");
  const flow = refs.find((ref) => ref.kind === "flow" && studio.flows.some((item) => item.key === ref.target));
  let method = { service_key: "", doc: "" };
  for (const contract of studio.service_contracts) {
    for (const item of contract.methods) {
      const mention = docs.refs.find((ref) => "@" + ref.kind + ":" + ref.target === item.doc_symbol);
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
// whether a source file opens with its text. whileFirstShown runs while the
// file the view opens on is on screen.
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
    " says_none: document.querySelector('[data-view=\"doc\"] .studio-empty') !== null }; })()";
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
      "(() => { const picker = document.querySelector('.studio-doc-picker');" +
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

module.exports = { expectedSystem, systemView, expectedDoc, designDoc, expectedPreview, previewOption };
