// A lost answer reply can be checked against the same decision on the saved
// revision or its exact Design update. Read failure is handled by the caller.
import type { AnswerReceiptAddress } from "../../domain/journey";
import type {
  AcceptedDecisionAnswer, AnswerChangeConflict, ChangeCard, DecisionSubmission, DesignUpdate, StudioSnapshot,
} from "../../types";

export type SavedAnswerReply =
  | { kind: "saved"; receipt: AnswerReceiptAddress }
  | { kind: "changed"; conflict: AnswerChangeConflict }
  | { kind: "recorded_differently"; receipt: AnswerReceiptAddress; answer?: AcceptedDecisionAnswer }
  | { kind: "unreadable" }
  | { kind: "missing" };

type AnswerChoice = DecisionSubmission["answer"];

// savedAnswerReply reads the latest update that holds this exact choice slot.
// An editor changing a saved answer checks only the update it opened.
export function savedAnswerReply(
  card: ChangeCard, snapshot: StudioSnapshot, revision: string, submitted: DecisionSubmission,
  updateID?: string, previous?: AcceptedDecisionAnswer,
): SavedAnswerReply {
  const key = submitted.decision_key;
  const updates = card.design_updates?.items ?? [];
  for (let index = updates.length - 1; index >= 0; index--) {
    const update = updates[index];
    if (updateID !== undefined && update.update_id !== updateID) continue;
    const saved = submittedInUpdate(update, revision, key);
    if (saved === undefined) continue;
    const sameEarlierAnswer = saved.accepted?.choice.type === "question_answer" &&
      (submitted.answer.type === "selected_option" || submitted.answer.type === "custom_answer") &&
      submitted.answer.value === saved.accepted.choice.value;
    if (sameAnswerChoice(submitted.answer, saved.answer) || sameEarlierAnswer) {
      return { kind: "saved", receipt: { kind: "update", updateID: update.update_id } };
    }
    if (saved.accepted !== undefined) {
      if (previous !== undefined && previous.seen_revision === saved.accepted.seen_revision &&
          previous.choice.type === saved.accepted.choice.type && previous.choice.value === saved.accepted.choice.value) {
        return { kind: "missing" };
      }
      return { kind: "changed", conflict: {
        name: "answer_changed", message: "Review the saved answer before replacing it.",
        update_id: update.update_id, decision_key: key, current_answer: saved.accepted,
      } };
    }
    return { kind: "recorded_differently", receipt: { kind: "update", updateID: update.update_id } };
  }
  if (updateID !== undefined) return { kind: "missing" };
  const recorded = snapshot.decision_answers.find((item) => item.decision_key === key && item.seen_revision === revision);
  if (recorded === undefined) return { kind: "missing" };
  if (submitted.answer.type === "selected_option" && submitted.answer.value === recorded.answer) {
    return { kind: "saved", receipt: { kind: "recorded", decisionKey: key } };
  }
  return { kind: "recorded_differently", receipt: { kind: "recorded", decisionKey: key }, answer: {
    seen_revision: recorded.seen_revision, choice: { type: "selected_option", value: recorded.answer },
  } };
}

// submittedInUpdate compares structured choices before display labels hide
// the differences between an option, typed answer, and an earlier decision.
function submittedInUpdate(update: DesignUpdate, revision: string, key: string): {
  answer: AnswerChoice; accepted?: AcceptedDecisionAnswer;
} | undefined {
  const { input, reply } = update;
  const saved = reply?.decision_key === key ? reply
    : input.kind === "answer" ? input.choices.find((choice) => choice.decision_key === key) : undefined;
  if (saved !== undefined) {
    if (saved.seen_revision !== revision) return;
    return {
      answer: { type: saved.selection, value: saved.answer },
      accepted: { seen_revision: revision, choice: { type: saved.selection, value: saved.answer } },
    };
  }
  if (update.base.from.kind !== "revision" || update.base.from.request_revision !== revision) return;
  switch (input.kind) {
    case "resolve_removal":
      if (input.decision_key !== key) return;
      return {
        answer: { type: "resolve_removal", value: { action: input.action } },
        accepted: { seen_revision: revision, choice: { type: "commitment_action", value: input.action } },
      };
    case "resolve_question_answer":
      if (input.previous.question_id !== key) return;
      return input.response.kind === "choose" ? {
        answer: { type: "selected_option", value: input.response.answer },
        accepted: { seen_revision: revision, choice: { type: "question_answer", value: input.response.answer } },
      } : {
        answer: { type: "resolve_removal", value: { action: input.response.kind } },
        accepted: { seen_revision: revision, choice: { type: "question_action", value: input.response.kind } },
      };
    case "resolve_example_review":
      if (input.previous.example_id === key) return { answer: { type: "resolve_example", value: { action: input.response.kind } } };
      return;
    case "resolve_preserved_review":
      if (input.previous.text === key) return { answer: { type: "resolve_preserved", value: { action: input.response.kind } } };
  }
}

function sameAnswerChoice(left: AnswerChoice, right: AnswerChoice): boolean {
  if (left.type !== right.type) return false;
  if (typeof left.value === "string" || typeof right.value === "string") return left.value === right.value;
  return left.value.action === right.value.action;
}
