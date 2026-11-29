// Package cp1draft provides the single-owner React Context for the active
// Checkpoint 1 Change Card editor draft (answers and confirmation examples).
// Both the authored shadcn CP1 inspector and all OpenUI decision components
// read and mutate this single draft store by canonical item ID.

import React, { createContext, useContext } from "react";
import {
  AmbiguityQuestion,
  ChangeCardResult,
  ExampleItem,
  ProposedRevisionItem,
  isPlainObject,
} from "../types";

// PreservedEditItem records one unsaved user edit that collided with a concurrent
// Change Card revision so the user can restore or dismiss it in place.
export interface PreservedEditItem {
  // key uniquely identifies this saved edit within PreservedDraft.items.
  key: string;
  // label names the affected example or question in plain English.
  label: string;
  // summary shows the saved user text that differed from the incoming revision.
  summary: string;
  // examplePatch carries the user's edited ExampleItem when Use my edit can apply it directly.
  examplePatch?: ExampleItem;
  // questionChoice carries an unsaved preset answer on a surviving question when Use my answer can apply it.
  questionChoice?: { questionId: string; answer: string };
}

// PreservedDraft holds unsaved user edits carried forward when a newer revision arrives.
export interface PreservedDraft {
  // fromRevision identifies the Change Card revision the user was editing.
  fromRevision: string;
  // items lists each colliding edit available to restore or dismiss.
  items: PreservedEditItem[];
}

// hasUnresolvedQuestionChoice reports whether preservedDraft holds an unsent
// answer for a surviving question that the user has not applied or dismissed.
export function hasUnresolvedQuestionChoice(preservedDraft: PreservedDraft | null): boolean {
  return (
    preservedDraft !== null &&
    preservedDraft.items.some((item) => item.questionChoice !== undefined)
  );
}

export interface CP1DraftContextValue {
  card: ChangeCardResult;
  draftAnswers: Record<string, string>;
  draftExamples: ExampleItem[];
  rpcInFlight: boolean;
  localExamplesEdited: boolean;
  setAnswer: (ambiguityId: string, option: string) => void;
  updatingQuestionIds?: ReadonlySet<string>;
  questionSyncPending?: boolean;
  questionErrorsById?: ReadonlyMap<string, string>;
  customAnswerInputs?: Readonly<Record<string, string>>;
  expandedInfoIds?: Readonly<Record<string, boolean>>;
  onToggleQuestionInfo?: (ambiguityId: string, forceOpen?: boolean) => void;
  onCustomInputChange?: (ambiguityId: string, value: string | undefined) => void;
  onApplyCustomAnswer?: (ambiguityId: string) => void;
  onRetryQuestionAnswer?: (ambiguityId: string) => void;
}

export const CP1DraftContext = createContext<CP1DraftContextValue | null>(null);

// useCP1Draft returns the active CP1DraftContextValue or null if rendered
// outside an active CP1 editor (such as during a standalone partial preview).
export function useCP1Draft(): CP1DraftContextValue | null {
  return useContext(CP1DraftContext);
}

// normalizeCustomChoice maps custom input text onto an existing option when
// their trimmed strings are identical (matching controlplane.normalizedAnswer),
// and otherwise returns the trimmed custom text.
export function normalizeCustomChoice(question: AmbiguityQuestion, raw: string): string {
  const trimmed = raw.trim();
  if (trimmed === "") {
    return "";
  }
  const matchedOption = question.options.find((opt) => opt.trim() === trimmed);
  return matchedOption ?? trimmed;
}

// computeUnappliedCustomCount counts questions where the user typed non-empty
// custom text that has not yet been applied to the active answer map.
export function computeUnappliedCustomCount(
  questions: readonly AmbiguityQuestion[] | undefined,
  answers: Readonly<Record<string, string>>,
  customInputs: Readonly<Record<string, string>> | undefined,
): number {
  if (!questions || questions.length === 0 || !customInputs) {
    return 0;
  }
  let count = 0;
  for (const q of questions) {
    if (!Object.prototype.hasOwnProperty.call(customInputs, q.id)) {
      continue;
    }
    const resolved = normalizeCustomChoice(q, customInputs[q.id]);
    const selected = Object.prototype.hasOwnProperty.call(answers, q.id) ? answers[q.id] : "";
    if (resolved !== "" && resolved !== selected) {
      count++;
    }
  }
  return count;
}

// answerNeedsProcessing reports whether choosing answer for question requires
// the Architect to update the Change Card revision before it can be confirmed.
export function answerNeedsProcessing(question: AmbiguityQuestion, answer: string): boolean {
  const trimmed = answer.trim();
  if (trimmed === "") {
    return false;
  }
  if (!question.options.includes(answer)) {
    return true;
  }
  return question.draft_option !== undefined && answer !== question.draft_option;
}

// areExamplesModified reports whether the current draft examples differ from
// the saved card's examples in any field.
export function areExamplesModified(saved: ExampleItem[], draft: ExampleItem[]): boolean {
  if (saved.length !== draft.length) {
    return true;
  }
  for (let i = 0; i < saved.length; i++) {
    const s = saved[i];
    const d = draft[i];
    if (
      s.id !== d.id ||
      s.scenario !== d.scenario ||
      s.input_summary !== d.input_summary ||
      s.expected_outcome !== d.expected_outcome ||
      s.verification_kind !== d.verification_kind
    ) {
      return true;
    }
  }
  return false;
}

// confirmedAnswersForCard returns the confirmed answers recorded on a Change Card.
export function confirmedAnswersForCard(card: ChangeCardResult): Record<string, string> {
  const out: Record<string, string> = {};
  if (isPlainObject(card.answers)) {
    Object.assign(out, card.answers);
  }
  return out;
}

// serverAnswersForCard combines confirmed, carried draft, and pending answers
// returned by the server for a Change Card.
export function serverAnswersForCard(card: ChangeCardResult): Record<string, string> {
  const out = confirmedAnswersForCard(card);
  if (isPlainObject(card.draft_answers)) {
    Object.assign(out, card.draft_answers);
  }
  if (isPlainObject(card.pending_answers)) {
    Object.assign(out, card.pending_answers);
  }
  return out;
}

// serverAnswersForProposal combines carried draft and pending answers returned
// by the server for a waiting ProposedRevisionItem.
export function serverAnswersForProposal(
  proposal: ProposedRevisionItem | undefined,
): Record<string, string> {
  if (proposal === undefined) {
    return {};
  }
  const out: Record<string, string> = {};
  if (isPlainObject(proposal.draft_answers)) {
    Object.assign(out, proposal.draft_answers);
  }
  if (isPlainObject(proposal.pending_answers)) {
    Object.assign(out, proposal.pending_answers);
  }
  return out;
}

// isDraftDirty reports whether the operator has unconfirmed answer changes,
// unapplied custom answer text, or edited examples relative to the saved
// agreement on a confirmed Change Card (or server draft state on an unconfirmed card).
export function isDraftDirty(
  card: ChangeCardResult,
  draftAnswers: Record<string, string>,
  draftExamples: ExampleItem[],
  customAnswerInputs?: Readonly<Record<string, string>>,
): boolean {
  if (computeUnappliedCustomCount(card.ambiguities, draftAnswers, customAnswerInputs) > 0) {
    return true;
  }
  if (
    card.status === "confirmed" &&
    isPlainObject(card.pending_answers) &&
    Object.keys(card.pending_answers).length > 0
  ) {
    return true;
  }
  const baselineAnswers =
    card.status === "confirmed" ? confirmedAnswersForCard(card) : serverAnswersForCard(card);
  const ambiguities = card.ambiguities || [];
  for (let i = 0; i < ambiguities.length; i++) {
    const id = ambiguities[i].id;
    const draftVal = Object.prototype.hasOwnProperty.call(draftAnswers, id)
      ? draftAnswers[id]
      : "";
    const savedVal = Object.prototype.hasOwnProperty.call(baselineAnswers, id)
      ? baselineAnswers[id]
      : "";
    if (draftVal !== savedVal) {
      return true;
    }
  }
  return areExamplesModified(card.examples, draftExamples);
}
