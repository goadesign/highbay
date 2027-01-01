// Drive the real workspace overlays through a detail pane taking the wide dock's place.
const assert = require("node:assert/strict");
const { MessageChannel } = require("node:worker_threads");
const path = require("node:path");
const { buildSync } = require("esbuild");
const { JSDOM } = require("jsdom");

const view = `
  import React, { act } from "react";
  import { createRoot } from "react-dom/client";
  import { WorkspaceOverlays } from "./src/workspace-overlays";
  import { createAgentsController } from "./src/workspace-agents-controller";
  import { createAdoptionController } from "./src/workspace-adoption-controller";
  import { createCompanionController } from "./src/workspace-companion-controller";
  import { createReviewOpenState } from "./src/workspace-review";
  import { createWorkspaceNavigation } from "./src/workspace-navigation";
  import { workspaceURL } from "./src/domain/journey";
  import { DetailPane } from "./src/ui/detail-pane";
  import { draftKey } from "./src/browser-storage";

  const root = createRoot(document.getElementById("highbay-workspace-view"));
  const channel = "#project";
  const roles = [];
  const message = (seq, text) => ({ id: channel + ":" + seq, text, seq, sent_at_ms: seq, target: channel,
    mentions: [], recipient: { type: "none", value: {} }, sender: "architect", sender_role: "guide" });
  const team = { team: "fixture", channel, roles, recent_messages: [], chorus_status: "connected",
    saved_choices: {}, dismissed_notices: [], max_parallel_builders: 1 };
  const conversation = { ...team, messages: [message(1, "First message")] };
  const workspace = { team, activity: [], agreement_summaries: [], checkable_merges: [], designing: [],
    has_current_design: false, merged: [], preparing_agreements: [], ready_agreements: [], ready_proposals: [],
    set_aside_agreements: [], unreadable: [], version: "fixture", waiting_agreements: [],
    waiting_agreement_details: { approval_blockers: [] }, working_copy_updates: [], discarded_repairs: [] };
  let detailsOpen = false;
  let detailOpener;
  let waiting = [];
  let address = { kind: "project" };
  let selected = null;
  const idle = () => {};
  localStorage.setItem(draftKey("waiting-channel", "channel-reply"), "1");
  const agents = createAgentsController({ draftScope: "waiting-channel", render,
    request: async () => { throw new Error("Unexpected server request"); },
    refresh: async () => true, canAct: () => true, isSessionActive: () => true });
  const adoption = createAdoptionController({ render });
  const companion = createCompanionController({ render });
  const review = createReviewOpenState(render);
  const proposal = { brief: { change_id: "notifications" }, design: {
    revision: { request_revision: "r1" }, snapshot: { request_revision: "r1" },
  } };
  const navigation = createWorkspaceNavigation({
    getAddress: () => address, setAddress: (next) => { address = next; },
    setSelected: (content) => { selected = content; }, clearAnswerHandoff: idle,
    setProposalArrival: idle, clearMergeNotice: idle, clearNavigationErrors: idle, clearRequestErrors: idle,
    resetCompanionSession: companion.resetSession, focusStage: () => document.querySelector("main").focus(), render,
    refresh: () => { selected = proposal; render(); },
  });
  agents.reconcileRoles(roles, waiting);
  agents.state.conversation = conversation;

  export { act, agents };
  export function unmount() { root.unmount(); }
  export function openDetails(opener) {
    detailOpener = opener;
    detailsOpen = true;
    render();
  }
  export function arrive(text) {
    const messages = agents.state.conversation.messages;
    const question = message(messages.length + 1, text);
    waiting = [...waiting, { request: { type: "person_question", value: {
      question_id: question.id, role: "guide", handle: "architect", question: question.text,
      asked_at: "2026-01-01T00:00:00Z", subject: { subject: { type: "project", value: {} } },
      message: { channel, seq: question.seq, sent_at_ms: question.sent_at_ms },
    } } }];
    agents.state.conversation = { ...conversation, messages: [...messages, question] };
    agents.reconcileRoles(roles, waiting);
    render();
  }
  export function prepareReviewHistory() {
    address = { kind: "change", id: "notifications", proposal: { revision: "r1", design: { kind: "architecture" } } };
    selected = proposal;
    window.history.replaceState(null, "", workspaceURL(address));
    review.forSelection(address, selected, false).onToggleReview();
    navigation.navigate({ ...address, proposal: { ...address.proposal, design: { kind: "contracts" } } }, selected);
    adoption.closeEvidence();
    companion.state.referenceOpen = true;
    render();
  }
  export function traverseHistory(direction) {
    return new Promise((resolve) => {
      window.addEventListener("popstate", () => { navigation.onPopState(); resolve(); }, { once: true });
      window.history.go(direction);
    });
  }
  export function rollPastReplyTargets() {
    agents.state.conversation = { ...conversation, messages: [] };
    render();
  }
  export function render() {
    const { reviewOpen, onToggleReview } = review.forSelection(address, selected, false);
    root.render(<>
      <main tabIndex={-1}>
        <button onClick={(event) => openDetails(event.currentTarget)}>Open details</button>
        <textarea aria-label="Request" />
      </main>
      {reviewOpen && selected !== null && address.proposal?.design?.kind === "architecture"
        ? <DetailPane place="overlay" title="Independent review" returnTo="the design" onClose={onToggleReview} /> : null}
      {detailsOpen ? <DetailPane place="side" title="Details" returnTo="project" returnFocusTo={detailOpener}
        onClose={() => { detailsOpen = false; render(); }}><p>Project details</p></DetailPane> : null}
      <WorkspaceOverlays address={address} displayedChangeID={null} backgroundWork={[]}
        stageAgents={[]} showAgents agentsAttention={false} agentsWorking={false} actionAvailability="available" buildBusy={false}
        onClosePauseBuild={idle} setAsideOffers={[]} onCloseSetAside={idle} setAsideNotices={[]} onDismissSetAsideNotice={idle}
        selected={null} mergedDesign={null} session={{ draft_scope: "waiting-channel" }}
        workspace={{ ...workspace, waiting }} working={new Set()} changes={[]}
        serviceTitles={new Map()} settledWorkerHandles={new Set()} adoption={adoption} agents={agents}
        companion={companion} onNavigate={idle} onRender={render} />
    </>);
  }
`;

// A covered transcript keeps its reading position and surfaces the ordinary question cue.
module.exports = async function testWaitingChannel() {
  const { outputFiles } = buildSync({
    stdin: { contents: view, loader: "tsx", resolveDir: path.join(__dirname, "..") },
    bundle: true, format: "iife", globalName: "waitingChannel", write: false,
    define: { "process.env.NODE_ENV": '"development"' },
  });
  const channels = [];
  let width = 1440;
  const { window: win } = new JSDOM('<div id="highbay-workspace-view"></div>', {
    url: "http://fixture.test/views", pretendToBeVisual: true, runScripts: "outside-only",
    beforeParse(window) {
      window.IS_REACT_ACT_ENVIRONMENT = true;
      window.MessageChannel = class extends MessageChannel {
        constructor() { super(); channels.push(this); }
      };
      window.matchMedia = (media) => ({
        media,
        get matches() {
          if (media === "(min-width: 1360px)") return width >= 1360;
          if (media === "(max-width: 600px)") return width <= 600;
          if (media === "(max-width: 680px)") return width <= 680;
          return false;
        },
        addEventListener() {}, removeEventListener() {},
      });
      const viewport = new window.EventTarget();
      viewport.height = window.innerHeight;
      viewport.scale = 1;
      Object.defineProperty(window, "visualViewport", { value: viewport });
      window.ResizeObserver = class { observe() {} disconnect() {} };
      window.HTMLCanvasElement.prototype.getContext = () => null;
      window.HTMLElement.prototype.scrollIntoView = () => {};
      window.TextEncoder = TextEncoder;
      window.TextDecoder = TextDecoder;
    },
  });
  win.eval(outputFiles[0].text + "\nwindow.waitingChannel = waitingChannel;");
  const {
    act, agents, arrive, openDetails, prepareReviewHistory, rollPastReplyTargets, traverseHistory, unmount,
  } = win.waitingChannel;
  const find = (selector) => {
    const node = win.document.querySelector(selector);
    assert.ok(node, selector);
    return node;
  };
  try {
    await act(agents.openChannel);
    await act(() => agents.setChannelWords("Keep this draft"));
    const dock = find("#highbay-agents");
    const transcript = find(".workspace-transcript");
    const composer = find('textarea[aria-label="Message the agents"]');
    const details = find("main button");
    let height = 400;
    Object.defineProperty(transcript, "scrollHeight", { get: () => height });
    Object.defineProperty(transcript, "clientHeight", { value: 100 });
    transcript.scrollTop = height;
    await act(() => { details.focus(); details.click(); });
    const detailHeading = find("[data-detail-pane] h2");
    assert.ok(win.document.activeElement === detailHeading, "opening Details moves focus to its heading");

    height = 600;
    await act(() => arrive("When should the owner be notified?"));
    assert.equal(transcript.scrollTop, 400, "a hidden transcript must not follow new messages");
    assert.equal(dock.hidden, true, "the waiting dock is hidden from its controls and focus restoration");
    assert.equal(dock.hasAttribute("inert"), true);
    assert.equal(find("#highbay-arrival-toast").getAttribute("aria-label"), "New question from Architect");
    assert.ok(win.document.activeElement === detailHeading, "a question does not move focus out of Details");

    // A scroll event queued before Details opened must not change follow mode.
    await act(() => transcript.dispatchEvent(new win.Event("scroll")));
    await act(() => find('[aria-label="Close Details"]').click());
    assert.equal(dock.hidden, false);
    assert.ok(composer === find('textarea[aria-label="Message the agents"]'), "the same composer stays mounted");
    assert.equal(composer.value, "Keep this draft");
    assert.equal(transcript.scrollTop, 600, "a reader following the channel sees the latest message on return");
    assert.ok(win.document.activeElement === details, "closing Details returns focus to its opener");

    await act(() => { composer.focus(); openDetails(composer); });
    let focusedWhileHidden = false;
    composer.addEventListener("focus", () => { focusedWhileHidden ||= dock.hidden; });
    await act(() => find('[aria-label="Close Details"]').click());
    await act(() => new Promise((resolve) => win.requestAnimationFrame(resolve)));
    assert.ok(win.document.activeElement === composer, "Details restores its opener after revealing the dock");
    assert.equal(focusedWhileHidden, false, "focus returns only after the dock becomes visible");

    await act(() => openDetails(composer));
    const frames = [];
    const requestFrame = win.requestAnimationFrame;
    win.requestAnimationFrame = (callback) => frames.push(callback);
    try {
      await act(() => find('[aria-label="Close Details"]').click());
    } finally {
      win.requestAnimationFrame = requestFrame;
    }
    assert.ok(frames.length > 0, "closing Details queues focus while its opener is hidden");
    await act(() => {
      details.focus();
      for (const callback of frames) callback(win.performance.now());
    });
    assert.ok(win.document.activeElement === details, "an intervening focus change wins over the queued return");

    width = 390;
    const request = find('textarea[aria-label="Request"]');
    const viewport = win.visualViewport;
    await act(() => {
      request.focus();
      viewport.height = win.innerHeight - 300;
      viewport.dispatchEvent(new win.Event("resize"));
    });
    assert.equal(dock.hidden, true, "the phone keyboard hides the dock while the request editor has focus");
    assert.equal(agents.state.tab, "channel", "the phone keeps the selected channel");
    height = 800;
    await act(() => arrive("Should the owner get a daily summary?"));
    assert.equal(transcript.scrollTop, 600, "the keyboard-hidden channel must not follow new messages");
    assert.ok(win.document.querySelector("#highbay-arrival-toast") === null, "a new question stays quiet while typing");
    assert.ok(win.document.activeElement === request, "the editor keeps focus while a question arrives");
    await act(() => {
      viewport.height = win.innerHeight;
      viewport.dispatchEvent(new win.Event("resize"));
    });
    assert.equal(dock.hidden, false, "the same dock returns when the keyboard closes");
    assert.equal(transcript.scrollTop, 800, "reading resumes when the keyboard closes");
    assert.equal(composer.value, "Keep this draft");

    width = 1440;
    const reply = () => find('.workspace-messages li:last-child button[aria-label="Reply to Architect"]');
    const moveDraft = () => find(".channel-draft-feedback .workspace-actions button");
    await act(() => { reply().focus(); reply().click(); });
    assert.ok(win.document.activeElement === moveDraft(), "an explicit reply focuses the new draft choice");
    assert.match(find(".channel-reply-draft").textContent, /Replying to “First message”/);
    assert.match(find(".channel-draft-feedback").textContent, /Switch reply to “Should the owner get a daily summary\?”/);
    assert.match(find('.workspace-channel-compose button[type="submit"]').textContent, /Send current draft/);
    await act(() => { details.focus(); details.click(); });
    await act(() => find('[aria-label="Close Details"]').click());
    assert.ok(win.document.activeElement === details, "revealing a pending draft choice does not focus it again");
    assert.equal(composer.value, "Keep this draft");

    await act(agents.collapse);
    await act(() => new Promise((resolve) => win.requestAnimationFrame(resolve)));
    assert.ok(!dock.isConnected, "the closed dock releases its mounted controls");
    await act(agents.openChannel);
    assert.ok(win.document.activeElement === details, "remounting the channel does not repeat the draft choice's focus");
    assert.equal(moveDraft().textContent, "Switch reply");

    await act(() => { reply().focus(); reply().click(); });
    assert.ok(win.document.activeElement === moveDraft(), "a new explicit reply can focus its choice again");
    await act(rollPastReplyTargets);
    assert.ok(win.document.querySelector(".channel-reply-message button") === null, "unavailable messages have no inspection link");
    assert.match(find(".channel-reply-draft").textContent, /Replying to an earlier message/);
    assert.match(find(".channel-draft-feedback").textContent, /The selected message is no longer available/);
    assert.equal(moveDraft().textContent, "Keep draft", "an unavailable target cannot be accepted");
    const keep = find(".channel-draft-feedback .workspace-actions button:last-child");
    await act(() => keep.click());
    assert.equal(find('textarea[aria-label="Message the agents"]').value, "Keep this draft");
    assert.ok(win.document.querySelector(".channel-draft-feedback") === null, "cancelling clears only the choice");

    // Back reopens the same proposal's review, while Reference stays open
    // behind the dock and the composer still has focus.
    const reopenedDock = find("#highbay-agents");
    const reopenedComposer = find('textarea[aria-label="Message the agents"]');
    await act(prepareReviewHistory);
    const reference = find('[data-detail-pane][data-place="side"] h2');
    assert.equal(reference.textContent, "How Highbay designs your system");
    const agentsToggle = find("#highbay-agents-toggle");
    await act(() => { agentsToggle.focus(); agentsToggle.click(); });
    await act(() => new Promise((resolve) => win.requestAnimationFrame(resolve)));
    const waitingTab = find('#highbay-agents [role="tab"][aria-selected="true"]');
    assert.equal(waitingTab.textContent, "Project channel", "the Agents box brings back the waiting panel on its own tab");
    assert.ok(win.document.activeElement === waitingTab, "keyboard focus follows the Agents box into the panel");
    await act(() => reopenedComposer.focus());
    await act(() => traverseHistory(-1));
    const reviewHeading = find('[data-detail-pane][data-place="overlay"] h2');
    assert.ok(win.document.activeElement === reviewHeading, "Back opens the same proposal’s review from the dock");
    assert.equal(reopenedDock.hidden, true);
    assert.equal(reference.isConnected, true, "Reference remains mounted beside the review");
    await act(() => traverseHistory(1));
    assert.equal(reopenedDock.hidden, true, "Reference still holds the slot when the review leaves");
    assert.ok(win.document.activeElement === reference, "leaving the review returns focus to visible Reference");

    await act(() => find("#highbay-agents-toggle").click());
    await act(() => reopenedComposer.focus());
    await act(() => traverseHistory(-1));
    await act(() => details.focus());
    await act(() => traverseHistory(1));
    assert.ok(win.document.activeElement === details, "leaving the review keeps focus the reader moved elsewhere");
  } finally {
    await act(unmount);
    win.close();
    for (const { port1, port2 } of channels) {
      port1.close();
      port2.close();
    }
  }
};
