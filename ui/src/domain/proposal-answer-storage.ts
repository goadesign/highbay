// Proposal answer drafts belong to the exact proposal, question, and saved answer being edited.
import { draftKey, restoreStoredValue, storedValue, type StoredValueRestore } from "../browser-storage";
import type { QuestionDraft } from "../ui";
import { isAcceptedDecisionAnswer, isAnswerChangeConflict, isDecisionSubmission } from "../types";
import type { AcceptedDecisionAnswer, AnswerChangeConflict, DecisionSubmission } from "../types";
import type { WorkspaceAddress } from "./journey";

// proposalDecisionStorageKey ties unfinished answers to one exact change,
// revision, decision, and the addressed update when changing a saved answer.
export function proposalDecisionStorageKey(
  draftScope: string,
  changeID: string,
  revision: string | undefined,
  decisionKey: string,
  updateID?: string,
): string {
  const parts = [changeID, revision, decisionKey];
  if (updateID !== undefined) parts.push(updateID);
  return draftKey(draftScope, "proposal-answer:") + JSON.stringify(parts);
}

// readAddressedProposalAnswer reads the exact question's active editor or its browser draft.
export function readAddressedProposalAnswer(
  draftScope: string, address: WorkspaceAddress, inMemory: { key: string; value: StoredProposalAnswer } | null,
): { key: string | null; value: StoredProposalAnswer } {
  const key = address.kind === "change" && address.proposal?.decision !== undefined
    ? proposalDecisionStorageKey(draftScope, address.id, address.proposal.revision, address.proposal.decision) : null;
  return { key, value: inMemory?.key === key ? inMemory.value : readProposalAnswer(key) };
}

// readProposalRevisionDrafts scans stored unfinished answers for (changeID, revision)
// so inline DecisionStepper drafts survive background revisions and reload recovery.
export function readProposalRevisionDrafts(
  draftScope: string,
  changeID: string,
  revision: string | undefined,
  updateID?: string,
): ProposalAnswerDraft[] {
  return revision === undefined ? [] : readProposalDrafts(draftScope, changeID, revision)
    .filter((draft) => draft.updateID === undefined || draft.updateID === updateID);
}

// ProposalAnswerDraft keeps the question a person was answering with the draft's storage identity.
export interface ProposalAnswerDraft extends StoredProposalAnswer {
  key: string;
  revision: string;
  decisionKey: string;
  updateID?: string;
}

// StoredProposalAnswer retains the exact value the reader was shown or saved.
export interface StoredProposalAnswer extends QuestionDraft {
  question?: string;
  stored?: string;
  // The attempted submission and its comparison survive a refresh.
  attempt?: DecisionSubmission;
  previous?: AcceptedDecisionAnswer;
  conflict?: AnswerChangeConflict;
  unconfirmed?: "answer" | "message";
  // An earlier receipt can send to a different revision from the draft's key.
  attemptRevision?: string;
  // earlier stays with an in-memory edit until it can replace the earlier draft.
  earlier?: SubmittedAnswerDraft;
  // saveProblem belongs only to the editor that tried to write or clear the draft.
  saveProblem?: ProposalAnswerSaveProblem;
  // carryFailure records why the editor could not open the saved answer with this draft.
  carryFailure?: { reason: "changed" | "storage"; sourceSaved: boolean };
  // unsavedFrom is the value the editor saw before the write failed. A later
  // deliberate action can compare it. An asynchronous refusal cannot save it.
  unsavedFrom?: string;
}

export type ProposalAnswerEdit = QuestionDraft & Pick<StoredProposalAnswer, "attempt" | "previous" | "conflict" | "unconfirmed" | "attemptRevision">;
export type ProposalAnswerSaveProblem = "changed" | "storage" | "clear_storage" | "clear_changed";

// proposalAnswerDiscardFailure explains why the draft stayed visible after Discard draft.
export const proposalAnswerDiscardFailure = "This browser couldn’t discard your draft.";

// proposalAnswerDiscardChanged explains how to find a replacement left by a discard.
export const proposalAnswerDiscardChanged = "The newer draft is still saved.";

// SubmittedAnswerDraft identifies the value before the person acted on it.
export type SubmittedAnswerDraft = Pick<ProposalAnswerDraft, "key" | "stored">;

// proposalAnswerEditTarget preserves the editor's last observed value across a failed write.
export function proposalAnswerEditTarget(key: string, draft: StoredProposalAnswer): SubmittedAnswerDraft {
  return { key, stored: draft.stored ?? draft.unsavedFrom };
}

// proposalAnswerSource keeps the last observed value with its key when the
// person sends, moves, or discards a draft. The storage owner checks both.
export function proposalAnswerSource(key: string, draft: StoredProposalAnswer): SubmittedAnswerDraft {
  return draft.earlier ?? proposalAnswerEditTarget(key, draft);
}

// editProposalAnswer saves deliberate input to the draft the person saw. A
// person can also start a new draft after the slot becomes empty. A different
// saved draft stays in place, and a move clears its earlier source after saving.
export function editProposalAnswer(
  { key, stored: shown }: SubmittedAnswerDraft,
  answer: ProposalAnswerEdit,
  question?: string, earlier?: SubmittedAnswerDraft,
): StoredProposalAnswer {
  const { choice, words, attempt, previous, conflict, unconfirmed, attemptRevision } = answer;
  const draft = { choice, words, question, attempt, previous, conflict, unconfirmed, attemptRevision };
  if (!hasProposalAnswerDraft(draft)) {
    const saveProblem = discardProposalAnswer(earlier ?? { key, stored: shown });
    return saveProblem === undefined ? draft : { ...draft, earlier, saveProblem, unsavedFrom: shown };
  }
  try {
    const storage = window.localStorage;
    const current = storage.getItem(key);
    if (current !== null && (current !== shown || earlier !== undefined)) {
      return { ...draft, earlier, saveProblem: "changed", unsavedFrom: shown };
    }
    const saved = writeProposalAnswer(storage, key, draft);
    if (earlier !== undefined) clearProposalAnswer(earlier);
    return saved;
  } catch {
    return { ...draft, earlier, saveProblem: "storage", unsavedFrom: shown };
  }
}

// saveProposalAnswerOutcome records a refusal or an unanswered attempt on its
// exact draft. A late reply cannot recreate a draft someone else cleared.
export function saveProposalAnswerOutcome(
  key: string, submitted: StoredProposalAnswer, { conflict, unconfirmed }: Pick<StoredProposalAnswer, "conflict" | "unconfirmed">,
): StoredProposalAnswer {
  const next = { ...submitted, conflict, unconfirmed, attemptRevision: unconfirmed === undefined ? undefined : submitted.attemptRevision,
    stored: undefined, saveProblem: undefined };
  try {
    const storage = window.localStorage;
    const current = storage.getItem(key);
    if (current === null || current !== submitted.stored) {
      const storageDenied = submitted.saveProblem === "storage" && current === (submitted.unsavedFrom ?? null);
      return { ...next, saveProblem: storageDenied ? "storage" : "changed", unsavedFrom: submitted.stored ?? submitted.unsavedFrom };
    }
    return writeProposalAnswer(storage, key, next);
  } catch {
    return { ...next, saveProblem: "storage", unsavedFrom: submitted.stored ?? submitted.unsavedFrom };
  }
}

// carryProposalAnswer opens a comparison on the saved answer's draft slot only if the slot can hold this draft.
export function carryProposalAnswer(
  draft: StoredProposalAnswer, source: SubmittedAnswerDraft, destination: string,
  conflict: AnswerChangeConflict, question?: string,
): { carried: boolean; draft: StoredProposalAnswer } {
  const sameSlot = destination === source.key;
  const next = editProposalAnswer({ key: destination, stored: sameSlot ? source.stored : undefined },
    { ...draft, previous: conflict.current_answer, conflict }, question, sameSlot ? undefined : source);
  if (next.stored !== undefined) return { carried: true, draft: next };
  return { carried: false, draft: { ...draft, carryFailure: {
    reason: next.saveProblem === "changed" ? "changed" : "storage",
    sourceSaved: source.stored !== undefined && readProposalAnswer(source.key).stored === source.stored,
  } } };
}

// proposalAnswerSaveNotice explains what the person can recover when leaving the current editor.
export function proposalAnswerSaveNotice(
  draft: StoredProposalAnswer, editor: "page" | "dialog", hasVisibleWords: boolean,
): string | undefined {
  if (draft.saveProblem === "clear_storage") {
    if (hasProposalAnswerDraft(draft)) return proposalAnswerDiscardFailure;
    return `This browser couldn’t clear this draft. Your earlier draft may return when you reopen this ${editor}.`;
  }
  const carry = draft.carryFailure;
  if (carry === undefined && (draft.saveProblem === undefined || !hasProposalAnswerDraft(draft))) return undefined;
  const cause = carry !== undefined
    ? carry.reason === "changed" ? "The saved answer already has a draft." : "This browser couldn’t carry this draft over."
    : draft.saveProblem === "changed" ? "This draft changed elsewhere and isn’t saved here." : "This browser couldn’t save this draft.";
  if (carry?.sourceSaved) return cause + (hasVisibleWords ? " Your draft stays saved here." : " Your choice stays saved here.");
  if (hasVisibleWords) return cause + (editor === "page" ? " Copy your text before leaving this page." : " Copy your text before closing.");
  if (draft.attempt === undefined) return cause;
  return cause + (editor === "page" ? " Your choice resets if you leave this page." : " Your choice resets if you close this dialog.");
}

// hasProposalAnswerDraft includes an attempted option as well as typed words.
export function hasProposalAnswerDraft(draft: StoredProposalAnswer): boolean {
  return draft.words !== "" || draft.attempt !== undefined;
}

// discardProposalAnswer gives the editor a reason when its observed draft
// could not be cleared. An independently saved replacement stays available.
export function discardProposalAnswer(source: SubmittedAnswerDraft): "clear_storage" | "clear_changed" | undefined {
  const result = clearProposalAnswer(source);
  if (result === "changed") return "clear_changed";
  if (result === "blocked") return "clear_storage";
  return undefined;
}

// clearProposalAnswer clears the observed value, leaves a replacement in place,
// and reports when the browser blocks storage access.
export function clearProposalAnswer({ key, stored }: SubmittedAnswerDraft): "cleared" | "changed" | "blocked" {
  if (stored === undefined) return "cleared";
  try {
    const storage = window.localStorage;
    const current = storage.getItem(key);
    if (current === null) return "cleared";
    if (current !== stored) return "changed";
    storage.removeItem(key);
    return "cleared";
  } catch {
    return "blocked";
  }
}

// restoreProposalAnswer saves a discarded draft again under the key it was
// removed from. A draft this browser never saved is written for the first time.
export function restoreProposalAnswer(key: string, draft: StoredProposalAnswer): StoredValueRestore {
  return restoreStoredValue(key, draft.stored ?? JSON.stringify(proposalAnswerContent(draft)));
}

// readProposalDrafts verifies cached question addresses before exposing their words.
export function readProposalDrafts(draftScope: string, changeID: string, revision?: string): ProposalAnswerDraft[] {
  const scope = revision === undefined ? [changeID] : [changeID, revision];
  const answers = draftKey(draftScope, "proposal-answer:");
  const prefix = answers + JSON.stringify(scope).slice(0, -1) + ",";
  const found: ProposalAnswerDraft[] = [];
  try {
    const storage = window.localStorage;
    for (let i = 0; i < storage.length; i++) {
      const key = storage.key(i);
      if (key === null || !key.startsWith(prefix)) continue;
      const parts: unknown = JSON.parse(key.slice(answers.length));
      if (!Array.isArray(parts) || (parts.length !== 3 && parts.length !== 4) ||
        typeof parts[1] !== "string" || typeof parts[2] !== "string" ||
        (parts.length === 4 && typeof parts[3] !== "string")) continue;
      const draft = readProposalAnswer(key);
      if (hasProposalAnswerDraft(draft)) {
        found.push({
          ...draft, key, revision: parts[1], decisionKey: parts[2],
          updateID: typeof parts[3] === "string" ? parts[3] : undefined,
        });
      }
    }
  } catch {
    // Storage access is optional.
  }
  return found;
}

// hasUnsentProposalDraft reports whether the focused question or any inline
// stepper question on the viewed proposal revision holds an unsaved draft.
export function hasUnsentProposalDraft(
  draftScope: string,
  address: WorkspaceAddress,
  inMemoryDraft: { key: string; value: StoredProposalAnswer } | null,
): boolean {
  if (hasProposalAnswerDraft(readAddressedProposalAnswer(draftScope, address, inMemoryDraft).value)) return true;
  return address.kind === "change" && address.proposal !== undefined &&
    readProposalRevisionDrafts(draftScope, address.id, address.proposal.revision,
      address.proposal.receipt?.kind === "update" ? address.proposal.receipt.updateID : undefined).length > 0;
}

// readProposalAnswer validates the browser's saved draft before using it in the question.
export function readProposalAnswer(key: string | null): StoredProposalAnswer {
  const stored = key === null ? null : storedValue(key);
  if (stored !== null) {
    try {
      const draft: unknown = JSON.parse(stored);
      if (
        draft !== null &&
        typeof draft === "object" &&
        "choice" in draft &&
        "words" in draft &&
        typeof draft.choice === "string" &&
        typeof draft.words === "string"
      ) {
        return {
          choice: draft.choice, words: draft.words,
          question: "question" in draft && typeof draft.question === "string" ? draft.question : undefined,
          attempt: "attempt" in draft && isDecisionSubmission(draft.attempt) ? draft.attempt : undefined,
          previous: "previous" in draft && isAcceptedDecisionAnswer(draft.previous) ? draft.previous : undefined,
          conflict: "conflict" in draft && isAnswerChangeConflict(draft.conflict) && draft.conflict.name === "answer_changed"
            ? draft.conflict : undefined,
          unconfirmed: "unconfirmed" in draft && (draft.unconfirmed === "answer" || draft.unconfirmed === "message")
            ? draft.unconfirmed : undefined,
          attemptRevision: "attemptRevision" in draft && typeof draft.attemptRevision === "string" ? draft.attemptRevision : undefined,
          stored,
        };
      }
    } catch {
      // An incomplete browser draft cannot supply an answer.
    }
  }
  return { choice: "", words: "", stored: stored ?? undefined };
}

// proposalAnswerContent selects what the browser saves from an open draft.
function proposalAnswerContent(draft: StoredProposalAnswer): StoredProposalAnswer {
  const { choice, words, question, attempt, previous, conflict, unconfirmed, attemptRevision } = draft;
  return { choice, words, question, attempt, previous, conflict, unconfirmed, attemptRevision };
}

// writeProposalAnswer saves only draft content after its caller checks ownership.
function writeProposalAnswer(storage: Storage, key: string, draft: StoredProposalAnswer): StoredProposalAnswer {
  const content = proposalAnswerContent(draft);
  const stored = JSON.stringify(content);
  storage.setItem(key, stored);
  return { ...content, stored };
}
