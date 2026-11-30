// decisions.ts reads and words a decision of the design. A decision is a
// question the Architect cannot settle alone; each of its options may change
// the structure of the system, and says how. These functions find the answer
// the server holds for a decision and the review note it settles, say what
// replaced an answer, and say in words what an option changes. Nothing here
// draws.

import type {
  DecisionAnswerStateItem,
  SkepticFindingItem,
  StudioDecisionItem,
  StudioProposedDeltaItem,
  StudioSnapshotResult,
} from "../types";

// Picked is what the answer form of a decision holds: one of the options by
// its label, or the user's own words in place of any (own).
export interface Picked {
  readonly choice?: string;
  readonly own: boolean;
  readonly words: string;
}

// answerState returns what the server holds as the answer to the decision
// with the given key, whatever its status, or undefined when the user has
// not answered.
export function answerState(studio: StudioSnapshotResult, decisionKey: string): DecisionAnswerStateItem | undefined {
  return studio.decision_answers.find((answer) => answer.decision_key === decisionKey);
}

// addresses reports whether the decision settles the review note. The
// server links the two from either side: the decision names the note by its
// id, or the note names the decision by its key.
export function addresses(decision: StudioDecisionItem, note: SkepticFindingItem): boolean {
  return decision.addresses_finding_id === note.id || note.addressed_by_decision_key === decision.key;
}

// pickedFrom returns what the answer form shows for an answer the server
// holds: the option with that label when the decision still offers it,
// otherwise the answer as the user's own words. Without an answer the form
// is empty.
export function pickedFrom(decision: StudioDecisionItem, answer: string | undefined): Picked {
  if (answer === undefined || answer === "") {
    return { own: false, words: "" };
  }
  return decision.options.some((option) => option.label === answer)
    ? { choice: answer, own: false, words: "" }
    : { own: true, words: answer };
}

// replacedBy says what replaced a superseded answer: the question of the
// later decision when the server names one by its key, otherwise the
// server's own words for the change that did it. It is undefined when the
// server names nothing.
export function replacedBy(studio: StudioSnapshotResult, state: DecisionAnswerStateItem): string | undefined {
  if (state.superseded_by === undefined || state.superseded_by === "") {
    return undefined;
  }
  return studio.decisions.find((decision) => decision.key === state.superseded_by)?.prompt ?? state.superseded_by;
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
