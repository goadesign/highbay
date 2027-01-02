// Mount the terminal pane with a keyboard and OSC driver in place of the PTY.
const assert = require("node:assert/strict");
const { MessageChannel } = require("node:worker_threads");
const path = require("node:path");
const { buildSync } = require("esbuild");
const { JSDOM } = require("jsdom");

const view = `
  import React, { act } from "react";
  import { createRoot } from "react-dom/client";
  import { TerminalPane } from "./src/ui/terminal";

  const root = createRoot(document.getElementById("terminal"));
  const role = {
    role: "guide", has_terminal: true, terminal_managed: false,
    agent_state: { type: "idle", value: { session: "waiting" } },
    launch_action: { type: "blocked", value: { reason: "attached_session" } },
  };
  export { act };
  export function mount() {
    root.render(<TerminalPane role="guide" roleState={role} working={false} changes={[]}
      autoFocus={false} restartSeq={0} disabled={false} restarting={false} showPaneLabel
      labelledByTab={false} onConsumeAutoFocus={() => {}}
      onCreateTicket={() => new Promise(() => {})}
      onFocusEscape={() => document.getElementById("outside").focus()} />);
  }
  export function unmount() { root.unmount(); }
`;

module.exports = async function testTerminalCopy() {
  const bundle = buildSync({
    stdin: { contents: view, loader: "tsx", resolveDir: path.join(__dirname, "..") },
    bundle: true, format: "iife", globalName: "fixture", write: false,
    external: ["@xterm/xterm", "@xterm/addon-fit"],
  });
  const channels = [];
  const dom = new JSDOM('<button id="outside">Page focus</button><div id="terminal"></div>', {
    pretendToBeVisual: true, runScripts: "outside-only",
    beforeParse(window) {
      window.MessageChannel = class extends MessageChannel {
        constructor() { super(); channels.push(this); }
      };
    },
  });
  const win = dom.window;
  win.TextEncoder = TextEncoder;
  win.TextDecoder = TextDecoder;
  const doc = win.document;
  const outside = doc.getElementById("outside");
  const writes = [];
  const selected = "Selected line α\n  second line  ";
  let selection = selected;
  let refuseLater;
  let osc;
  let keyboard;
  let input;
  class TestTerminal {
    parser = { registerOscHandler: (id, handler) => { assert.equal(id, 52); osc = handler; } };
    loadAddon() {}
    open(host) { input = host.appendChild(doc.createElement("textarea")); }
    onScroll() {}
    onResize() {}
    focus() { input.focus(); }
    attachCustomKeyEventHandler(handler) { keyboard = handler; }
    getSelection() { return selection; }
    hasSelection() { return selection !== ""; }
    dispose() { input.remove(); }
  }
  win.require = (id) => id === "@xterm/xterm" ? { Terminal: TestTerminal } : { FitAddon: class { fit() {} } };
  win.IS_REACT_ACT_ENVIRONMENT = true;
  Object.defineProperty(win.navigator, "clipboard", { configurable: true, value: { writeText: (text) => {
    writes.push(text);
    if (text === "Pending selection") return new Promise((_, reject) => { refuseLater = reject; });
    return Promise.reject(new Error("Clipboard refused"));
  } } });
  const fixture = win.eval(`${bundle.outputFiles[0].text}\nfixture;`);
  const key = (event) => new win.KeyboardEvent("keydown", {
    bubbles: true, cancelable: true, ...event,
  });
  const recovery = () => doc.querySelector('[aria-label="Selected terminal text"]');
  try {
    await fixture.act(() => fixture.mount());
    input.focus();
    await fixture.act(() => osc("c;YXV0b21hdGVkIG91dHB1dA=="));
    assert.deepEqual(writes, ["automated output"]);
    assert.equal(recovery(), null, "automatic output must never enter a copy recovery field");

    for (const shortcut of [{ key: "c", metaKey: true }, { key: "C", ctrlKey: true, shiftKey: true }]) {
      await fixture.act(() => assert.equal(keyboard(key(shortcut)), false, "the copy shortcut must read the terminal selection"));
      const field = recovery();
      assert.equal(writes.at(-1), selected);
      assert.equal(field?.value, selected, "manual copy must keep the requested selection exactly");
      assert.equal(field.readOnly, true);
      assert.equal(field.selectionStart, 0);
      assert.equal(field.selectionEnd, selected.length);
      assert.equal(doc.activeElement, field);
      assert.equal(field.closest("dialog"), null);
      await fixture.act(() => field.dispatchEvent(key({ key: "Escape" })));
      assert.equal(recovery(), null);
      assert.equal(doc.activeElement, input);
    }

    selection = "Pending selection";
    await fixture.act(() => keyboard(key({ key: "C", ctrlKey: true, shiftKey: true })));
    outside.focus();
    await fixture.act(() => refuseLater(new Error("Late refusal")));
    assert.equal(recovery(), null);
    assert.equal(doc.activeElement, outside);

    selection = "";
    input.focus();
    assert.equal(keyboard(key({ key: "c", ctrlKey: true })), true, "Ctrl+C still reaches the PTY");
    assert.equal(keyboard(key({ key: "C", ctrlKey: true, shiftKey: true })), true);
    assert.equal(keyboard(key({ key: "Escape", ctrlKey: true, shiftKey: true })), false);
    assert.equal(doc.activeElement, outside);
  } finally {
    await fixture.act(() => fixture.unmount());
    dom.window.close();
    for (const { port1, port2 } of channels) {
      port1.close();
      port2.close();
    }
  }
};
