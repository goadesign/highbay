// proto.tsx is the script of the Studio test page. The page is not part of
// Highbay's views page: tests open it in a real browser to check the Studio
// frame against the lifecycle fixtures, and people open it to look at the
// frame. It shows nothing until it is handed the text of a fixture, as the
// server would send it.

import React from "react";
import { flushSync } from "react-dom";
import { createRoot } from "react-dom/client";
import { parseStudioFixture } from "../fixtures/parse";
import { StudioFrame } from "./studio-frame";

// StudioProto is what the test page offers on window.studioProto.
interface StudioProto {
  // mount checks the fixture text against the server's contract, draws the
  // Studio for it, and returns how long each took in milliseconds.
  mount(fixtureText: string): { parse_ms: number; mount_ms: number };
  // errors lists what failed on the page since it loaded.
  errors: string[];
  // actions lists the actions the user asked for, in order.
  actions: string[];
}

const errors: string[] = [];
const actions: string[] = [];
window.addEventListener("error", (event) => errors.push(event.message));
window.addEventListener("unhandledrejection", (event) => errors.push(String(event.reason)));

const container = document.getElementById("studio-root");
if (container === null) {
  throw new Error("the Studio test page has no #studio-root element");
}
const root = createRoot(container, {
  onUncaughtError: (error) => errors.push(String(error)),
  onCaughtError: (error) => errors.push(String(error)),
});

const studioProto: StudioProto = {
  errors,
  actions,
  mount(fixtureText) {
    const started = performance.now();
    const raw: unknown = JSON.parse(fixtureText);
    const subject = parseStudioFixture("fixture", raw);
    const parsed = performance.now();
    flushSync(() => {
      root.render(
        <StudioFrame
          subject={subject}
          projectName="incidents"
          onPrimaryAction={(action) => actions.push("primary:" + action.kind)}
          onOpenWorkstreams={() => actions.push("workstreams")}
          onStartChange={(goal) => actions.push("start:" + goal)}
          onAnswerDecision={(decision, answer) => actions.push("answer:" + decision.key + ":" + answer)}
          onGesture={(gesture) =>
            actions.push(["gesture", gesture.gesture, gesture.targetKind, gesture.targetKey, gesture.text].join(":"))
          }
          onSaveLayout={(viewKey, viewLayoutJson) => actions.push("layout:" + viewKey + ":" + viewLayoutJson)}
          onExportSvg={(viewKey, svg) => actions.push("export:" + viewKey + ":" + svg.length)}
        />
      );
    });
    const mounted = performance.now();
    return { parse_ms: parsed - started, mount_ms: mounted - parsed };
  },
};

// The harness reaches the page through window.studioProto.
Object.assign(window, { studioProto });
