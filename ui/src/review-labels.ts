// Review labels describe proposal answers in the decision step, receipt,
// saved update history, and draft recovery.
import type { DecisionSubmission } from "./types";

export const decisionRemovalLabel = { keep: "Keep my choice", remove: "Let this change drop it" };

export const exampleReviewLabel = {
  keep: "Keep this example",
  accept: "Accept this version",
  acceptRemoval: "Accept dropping it",
};

export const preservedReviewLabel = { keep: "Keep this behavior", accept: "Accept dropping it" };

// submittedAnswerLabel displays the choice the person is about to send.
export function submittedAnswerLabel(answer: DecisionSubmission["answer"]): string {
  switch (answer.type) {
    case "selected_option":
    case "custom_answer":
      return answer.value;
    case "resolve_removal":
      return decisionRemovalLabel[answer.value.action];
    case "resolve_example":
      return exampleReviewLabel[answer.value.action];
    case "resolve_preserved":
      return preservedReviewLabel[answer.value.action];
  }
}
