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
  // hold makes the page keep each answer and each change it is handed
  // without saying whether it was taken, as a server that has not replied.
  hold: boolean;
  // settle replies for the oldest answer or change the page keeps: it was
  // taken, or it was refused for the given reason.
  settle(refusal?: string): void;
}

const errors: string[] = [];
const actions: string[] = [];
// kept holds the replies the page owes while it holds.
const kept: Array<{ taken: () => void; refused: (reason: Error) => void }> = [];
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

// handed records an action the page was handed. While the page holds, it
// returns a promise that settle settles.
function handed(action: string): Promise<void> | void {
  actions.push(action);
  if (studioProto.hold) {
    return new Promise<void>((taken, refused) => kept.push({ taken, refused }));
  }
}

const studioProto: StudioProto = {
  errors,
  actions,
  hold: false,
  settle(refusal) {
    const reply = kept.shift();
    if (reply === undefined) {
      throw new Error("the Studio test page keeps no answer or change to settle");
    }
    if (refusal === undefined) {
      reply.taken();
    } else {
      reply.refused(new Error(refusal));
    }
  },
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
          onPrimaryAction={(action) => handed("primary:" + action.kind)}
          onOpenChange={(changeId) => actions.push("open:" + changeId)}
          onNewChange={(request) => handed("new-change:" + request)}
          onSetBuildQueue={(changeIds) => handed("queue:" + changeIds.join(","))}
          onSetBuildPaused={(paused) => handed("paused:" + paused)}
          onDropBuild={(changeId, startedAt) => handed("drop:" + changeId + ":" + startedAt)}
          onStopLiveTarget={() => handed("stop-live")}
          onConfigureModel={(payload) => handed("model:" + JSON.stringify(payload))}
          onAskBuilder={(text, serviceKey) => handed("builder:" + (serviceKey ?? "") + ":" + text)}
          onStartBuild={(request) => handed("start-build:" + JSON.stringify(request))}
          onStartWorkers={() => handed("start-workers")}
          onAskArchitect={(text, context) => handed("architect:" + JSON.stringify(context) + ":" + text)}
          onDismissFinding={(finding, reason) => handed("dismiss:" + finding.id + ":" + reason)}
          onApproveAndMerge={(payload) => handed("approve-merge:" + JSON.stringify(payload))}
          onMerge={(payload) => handed("merge:" + JSON.stringify(payload))}
          onRefreshEvidence={() => handed("refresh-evidence")}
          onReviewRevision={(revision) => actions.push("review:" + revision)}
          onAdoptRevision={(revision) => handed("adopt:" + revision)}
          onDeclineRevision={(revision) => handed("decline:" + revision)}
          onStartChange={(goal) => handed("start:" + goal)}
          onAnswerDecision={(decision, answer) => handed("answer:" + decision.key + ":" + answer)}
          onGesture={(gesture) =>
            handed(["gesture", gesture.gesture, gesture.targetKind, gesture.targetKey, gesture.text].join(":"))
          }
          onSaveLayout={(viewKey, viewLayoutJson) => actions.push("layout:" + viewKey + ":" + viewLayoutJson)}
          onExportSvg={(viewKey, svg) => actions.push("export:" + viewKey + ":" + svg.length)}
          onWriteBaselineLayout={() => handed("write-layout")}
        />
      );
    });
    const mounted = performance.now();
    return { parse_ms: parsed - started, mount_ms: mounted - parsed };
  },
};

// The harness reaches the page through window.studioProto.
Object.assign(window, { studioProto });
