// decisions.ts words what a decision of the design offers. A decision is a
// question the Architect cannot settle alone; each of its options may change
// the structure of the system, and says how. Nothing here draws.

import type { DecisionAnswerStateItem, StudioProposedDeltaItem, StudioSnapshotResult } from "../types";

// answerState returns what the server holds as the answer to the decision
// with the given key, whatever its status, or undefined when the user has
// not answered.
export function answerState(studio: StudioSnapshotResult, decisionKey: string): DecisionAnswerStateItem | undefined {
  return studio.decision_answers.find((answer) => answer.decision_key === decisionKey);
}

// deltaText says in words one change an option makes to the structure of the
// system. The Architect's own summary is used when there is one.
export function deltaText(delta: StudioProposedDeltaItem): string {
  if (delta.summary !== undefined && delta.summary !== "") {
    return delta.summary;
  }
  const call = () => {
    const how = [delta.transport, delta.operation].filter((part) => part !== undefined).join(" ");
    return delta.target + (delta.detail === undefined ? "" : " to " + delta.detail) + (how === "" ? "" : " (" + how + ")");
  };
  switch (delta.op) {
    case "adds_container":
      return "Adds " + (delta.container_kind === undefined ? "" : delta.container_kind + " ") + delta.target;
    case "changes_container":
      return "Changes " + delta.target;
    case "removes_container":
      return "Removes " + delta.target;
    case "adds_call":
      return "Adds a call from " + call();
    case "changes_call":
      return "Changes the call from " + call();
    case "removes_call":
      return "Removes the call from " + call();
    case "adds_stream":
      return "Adds the event stream " + delta.target;
    case "adds_confirmation":
      return "Adds a person's approval on " + delta.target;
    case "moves_area":
      return "Moves the area " + delta.target + (delta.detail === undefined ? "" : " to " + delta.detail);
  }
}
