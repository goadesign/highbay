// The answer receipt stays beside the question and follows its saved update.
import React, { useContext, useId, useLayoutEffect, useRef, useState } from "react";
import { designChangePosition, formatChangedDocTitle } from "../../domain/design-path";
import type { AnswerReceiptAddress, WorkspaceAddress } from "../../domain/journey";
import {
  carryProposalAnswer, discardProposalAnswer, editProposalAnswer, hasProposalAnswerDraft, proposalAnswerEditTarget, proposalAnswerSource,
  proposalAnswerDiscardChanged, proposalAnswerSaveNotice, proposalDecisionStorageKey, readProposalAnswer, saveProposalAnswerOutcome,
  type StoredProposalAnswer, type SubmittedAnswerDraft,
} from "../../domain/proposal-answer-storage";
import { designReadFailure, designReloadNotice, type SubjectReadError } from "../../domain/subject-read";
import { replyUnconfirmed, type Outcome } from "../../transport";
import { isAnswerChangeConflict } from "../../types";
import type { AcceptedDecisionAnswer, AnswerChangeConflict, AnswerDecisionsResponseBody, DecisionSubmission, DesignUpdate, StudioChange, StudioSnapshot } from "../../types";
import {
  Alert, Button, DiscardButton, DiscardedNotice, Icon, ModalDialog, Popover, TechnicalDetails, Textarea, WorkspaceLink,
  WorkspaceReloadContext, WorkspaceWriteButton, renderMessageMarkdown, useDiscardUndo,
  type ActionAvailability, type DiscardedDraft, type DiscardUndo,
} from "../../ui";
import { decisionRemovalLabel, exampleReviewLabel, preservedReviewLabel, submittedAnswerLabel } from "../../review-labels";
import { reviewableUpdateAnswers, savedUpdateAnswers } from "../../workspace-route";
import { discardedAnswer } from "./proposal-answer-drafts";
import type { SavedAnswerReply } from "./saved-answer-reply";

export interface ReceiptChoice {
  key: string;
  updateID?: string;
  question?: string;
  seenRevision: string;
  answer: string;
  accepted?: AcceptedDecisionAnswer;
  removal?: boolean;
}

// acceptedAnswerLabel shows the words or action the receipt records for the person.
export function acceptedAnswerLabel({ choice }: AcceptedDecisionAnswer): string {
  return choice.type === "commitment_action" || choice.type === "question_action"
    ? decisionRemovalLabel[choice.value] : choice.value;
}

// sameAcceptedAnswer compares the exact choice on its accepted proposal.
export function sameAcceptedAnswer(left: AcceptedDecisionAnswer, right: AcceptedDecisionAnswer): boolean {
  return left.seen_revision === right.seen_revision && left.choice.type === right.choice.type && left.choice.value === right.choice.value;
}

// proposalAnswerReview pairs the open draft with the exact answer and any refusal for its question.
export function proposalAnswerReview(
  draft: StoredProposalAnswer, key: string | undefined, editingUpdate: string | undefined,
  previous: AcceptedDecisionAnswer | undefined, saved: AcceptedDecisionAnswer | undefined,
) {
  const words = draft.words.trim();
  const attempted = key === undefined ? undefined : draft.attempt?.decision_key === key ? draft.attempt
    : words === "" ? undefined : { decision_key: key, answer: { type: "custom_answer", value: words } } satisfies DecisionSubmission;
  const draftConflict = draft.conflict?.decision_key === key ? draft.conflict : undefined;
  const pendingAnswerConflict = draftConflict !== undefined && draftConflict.update_id !== editingUpdate ? draftConflict : undefined;
  const changedWhileEditing = previous !== undefined && saved !== undefined && !sameAcceptedAnswer(previous, saved);
  const currentAnswer = pendingAnswerConflict === undefined
    ? draftConflict?.current_answer ?? (changedWhileEditing || previous === undefined ? saved : undefined)
    : undefined;
  return { attempted, draftConflict, pendingAnswerConflict, changedWhileEditing, currentAnswer };
}

// receiptChoiceSelected marks a staged choice or the exact accepted choice
// while the person is still deciding whether to change it.
export function receiptChoiceSelected(
  answer: DecisionSubmission["answer"], attempted?: DecisionSubmission, accepted?: AcceptedDecisionAnswer,
): boolean {
  if (attempted !== undefined) {
    return attempted.answer.type === answer.type && submittedAnswerLabel(attempted.answer) === submittedAnswerLabel(answer);
  }
  const choice = accepted?.choice;
  if (choice === undefined) return false;
  switch (answer.type) {
    case "selected_option":
    case "custom_answer":
      return (choice.type === answer.type || choice.type === "question_answer") && choice.value === answer.value;
    case "resolve_removal":
      return (choice.type === "commitment_action" || choice.type === "question_action") && choice.value === answer.value.action;
    default:
      return false;
  }
}

// AnswerConflictNotice puts the saved and attempted answers together for review.
export function AnswerConflictNotice({ title, current, attempt, children }: {
  title: string;
  current: AcceptedDecisionAnswer;
  attempt?: DecisionSubmission;
  children?: React.ReactNode;
}) {
  return <div className="answer-conflict">
    <div role="alert">
      <strong tabIndex={-1}>{title}</strong>
      <dl>
        <dt>Saved now</dt><dd>{acceptedAnswerLabel(current)}</dd>
        {attempt === undefined ? null : <><dt>Your answer</dt><dd>{submittedAnswerLabel(attempt.answer)}</dd></>}
      </dl>
    </div>
    {children}
  </div>;
}

// reviewSavedAnswerNotice lets the person open the exact receipt after an answer is refused.
export function reviewSavedAnswerNotice({ conflict, attempt, disabled, draftNotice, onReview, discard }: {
  conflict: AnswerChangeConflict;
  attempt?: DecisionSubmission;
  disabled: boolean;
  draftNotice?: string;
  onReview: () => void;
  discard?: React.ReactNode;
}) {
  return <AnswerConflictNotice title="This question was already answered" current={conflict.current_answer} attempt={attempt}>
    <div className="workspace-actions">
      <Button variant="secondary" disabled={disabled} onClick={onReview}>Review saved answer</Button>
      {discard}
    </div>
    {draftNotice === undefined ? null : <p className="workspace-error" role="alert">{draftNotice}</p>}
  </AnswerConflictNotice>;
}

export function ReceiptEditorNotice({ current, attempt, changed, taken, error }: {
  current?: AcceptedDecisionAnswer; attempt?: DecisionSubmission; changed: boolean; taken: boolean; error?: string;
}) {
  return <>
    {current === undefined ? null : <AnswerConflictNotice title={changed ? "This answer has changed" : "Review the saved answer"}
      current={current} attempt={attempt} />}
    {taken ? <p>The Architect has started on these answers. Sending starts a new update.</p> : null}
    {error === undefined ? null : <p className="workspace-error" role="alert">{error}</p>}
  </>;
}

export function ReceiptEditorActions({ save, cancel, discard, saveDisabled, taken, replacing, pending }: {
  save: () => void; cancel: () => void; discard: React.ReactNode; saveDisabled: boolean;
  taken: boolean; replacing: boolean; pending: boolean;
}) {
  return <div className="workspace-actions">
    {pending ? null : <Button data-save-answer variant="primary" disabled={saveDisabled} onClick={save}>
      {taken ? "Send as a new answer" : replacing ? "Replace with your answer" : "Save answer"}
    </Button>}
    <Button variant="secondary" onClick={cancel}>
      {replacing || taken ? "Keep saved answer" : "Cancel"}
    </Button>
    {discard}
  </div>;
}

// useAnswerEditorFocus moves focus after the receipt commits the closed
// editor or the response to the person's save. Live reads leave it in place.
export function useAnswerEditorFocus(editing: string | undefined, updateID: string | undefined) {
  type Destination = "row" | "comparison";
  const pending = useRef<{ key: string; updateID?: string; focus: Element | null; to: Destination } | undefined>(undefined);
  useLayoutEffect(() => {
    const target = pending.current;
    if (target === undefined || (target.to === "row" && editing === target.key)) return;
    pending.current = undefined;
    if (updateID !== target.updateID) return;
    const { key, focus, to } = target;
    if (document.activeElement !== focus && document.activeElement !== document.body) return;
    const { receipt, row } = receiptRow(updateID, key);
    if (to === "comparison") {
      if (editing !== key) return;
      const editor = row?.querySelector<HTMLElement>(".answer-receipt-editor");
      const comparison = editor?.querySelector<HTMLElement>(".answer-conflict strong");
      if (editor != null && comparison != null) {
        revealAnswerEditor(editor, comparison);
      }
      return;
    }
    if (editing !== undefined) return;
    const rowAction = row?.querySelector<HTMLButtonElement>("button[data-answer-key]:not(:disabled)");
    (rowAction ?? receipt?.querySelector("h2"))?.focus({ preventScroll: true });
  });
  return (to: Destination, submittedFrom: Element | null) => {
    if (editing === undefined) return;
    const focus = document.activeElement;
    const fromSubmission = submittedFrom !== null && (focus === submittedFrom || focus === document.body);
    if (fromSubmission || (to === "row" && focus?.closest(".answer-receipt-editor") != null)) {
      pending.current = { key: editing, updateID, focus, to };
    }
  };
}

// receiptRow finds one answer's row in the receipt of the addressed update.
function receiptRow(updateID: string | undefined, key: string): { receipt?: HTMLElement; row?: HTMLLIElement } {
  const receipt = Array.from(document.querySelectorAll<HTMLElement>(".answer-receipt"))
    .find((node) => node.dataset.answerUpdate === updateID);
  const row = Array.from(receipt?.querySelectorAll<HTMLLIElement>("li[data-answer-key]") ?? [])
    .find((item) => item.dataset.answerKey === key);
  return { receipt, row };
}

// restoredAnswerControl finds the words in an editor that Undo opened again.
// A choice has none, so the opened editor keeps its first control focused.
// Otherwise the row's button opens the restored draft.
export function restoredAnswerControl(updateID: string | undefined, key: string, words: string): HTMLElement | null {
  const { receipt, row } = receiptRow(updateID, key);
  const editor = row?.querySelector<HTMLElement>(".answer-receipt-editor");
  if (editor != null) return words === "" ? null : editor.querySelector<HTMLElement>("textarea:not([readonly])");
  return row?.querySelector<HTMLElement>("button[data-answer-key]:not(:disabled)") ?? receipt?.querySelector("h2") ?? null;
}

// ReceiptDraftActions lets an applied receipt show the current evaluated question
// and submit a draft against the exact revision the person reviewed.
export interface ReceiptDraftActions {
  // availability governs reading and sending a retained draft against the
  // current proposal, independent of whether the historical proposal on
  // screen is read-only.
  availability: ActionAvailability;
  readCurrent: () => Promise<Outcome<StudioSnapshot>>;
  send: (revision: string, answer: DecisionSubmission, draft: SubmittedAnswerDraft) => Promise<Outcome<AnswerDecisionsResponseBody> | undefined>;
  checkSaved: (revision: string, answer: DecisionSubmission, draft: SubmittedAnswerDraft) => Promise<SavedAnswerReply>;
}

// DraftProposalCheck records whether the current proposal still asks the saved question.
// "unchecked" means the dialog opened while Highbay was reconnecting so no
// read has been attempted yet; "failed" records a genuine read failure.
type DraftProposalCheck =
  | { state: "unavailable" | "unchecked" | "checking" | "changed" }
  | { state: "failed"; error: SubjectReadError }
  | { state: "current"; revision: string };

// OpenReceiptDraft keeps the displayed draft and its current proposal check together.
interface OpenReceiptDraft {
  storage: string;
  choice: ReceiptChoice;
  value: StoredProposalAnswer;
  check: DraftProposalCheck;
  sending: boolean;
  error?: string;
  status?: string;
  review?: AnswerReceiptAddress;
}

// savedReceiptChoices reads accepted words and labels without substituting a
// later choice for one recorded by the addressed update.
export function savedReceiptChoices(
  receipt: AnswerReceiptAddress | undefined, update: DesignUpdate | undefined, snapshot: StudioSnapshot | undefined,
): ReadonlyMap<string, ReceiptChoice> {
  const choices = new Map<string, ReceiptChoice>();
  if (receipt === undefined) return choices;
  const answers = snapshot?.decision_answers ?? [];
  function add(choice: ReceiptChoice) {
    const question = snapshot?.decisions.find((item) => item.key === choice.key)?.prompt;
    choices.set(choice.key, { question, ...choice });
  }
  if (receipt.kind === "recorded") {
    const answer = answers.find((item) => item.decision_key === receipt.decisionKey);
    if (answer !== undefined) add({ key: answer.decision_key, answer: answer.answer, seenRevision: answer.seen_revision });
  } else if (update !== undefined) {
    const { input, base } = update;
    if (input.kind === "resolve_removal" && base.from.kind === "revision") {
      choices.set(input.decision_key, {
        key: input.decision_key, seenRevision: base.from.request_revision, updateID: update.update_id, removal: true,
        question: snapshot?.decisions.find((item) => item.key === input.decision_key)?.prompt
          ?? snapshot?.decision_removals.find((item) => item.decision_key === input.decision_key)?.prompt,
        answer: decisionRemovalLabel[input.action],
        accepted: { seen_revision: base.from.request_revision, choice: { type: "commitment_action", value: input.action } },
      });
    }
    if (input.kind === "resolve_question_answer" && base.from.kind === "revision") {
      const { previous, response } = input;
      choices.set(previous.question_id, {
        key: previous.question_id, seenRevision: base.from.request_revision, updateID: update.update_id,
        removal: true, question: previous.question,
        answer: response.kind === "choose" ? response.answer : decisionRemovalLabel[response.kind],
        accepted: { seen_revision: base.from.request_revision, choice: response.kind === "choose"
          ? { type: "question_answer", value: response.answer }
          : { type: "question_action", value: response.kind } },
      });
    }
    if (input.kind === "resolve_example_review" && base.from.kind === "revision") {
      const { previous, current, response } = input;
      choices.set(previous.example_id, {
        key: previous.example_id, seenRevision: base.from.request_revision, updateID: update.update_id,
        removal: true, question: previous.scenario,
        answer: response.kind === "keep" ? exampleReviewLabel.keep
          : current === undefined ? exampleReviewLabel.acceptRemoval : exampleReviewLabel.accept,
      });
    }
    if (input.kind === "resolve_preserved_review" && base.from.kind === "revision") {
      const { previous, response } = input;
      choices.set(previous.text, {
        key: previous.text, seenRevision: base.from.request_revision, updateID: update.update_id,
        removal: true, question: previous.text,
        answer: preservedReviewLabel[response.kind],
      });
    }
    for (const choice of savedUpdateAnswers(update)) add({
      key: choice.decision_key, answer: choice.answer, seenRevision: choice.seen_revision, updateID: update.update_id,
      accepted: { seen_revision: choice.seen_revision, choice: { type: choice.selection, value: choice.answer } },
    });
  }
  const openedRevision = update?.base.from.kind === "revision"
    ? update.base.from.request_revision : update?.reply?.seen_revision ?? snapshot?.request_revision;
  for (const answer of answers) {
    if (answer.status === "confirmed" && answer.seen_revision === openedRevision && !choices.has(answer.decision_key)) {
      add({ key: answer.decision_key, answer: answer.answer, seenRevision: answer.seen_revision });
    }
  }
  return choices;
}

interface AnswerReceiptProps {
  draftScope: string;
  draftRevision?: string;
  changeID: string;
  update?: DesignUpdate;
  choices: readonly ReceiptChoice[];
  decisions?: StudioSnapshot["decisions"];
  compact: boolean;
  disabled: boolean;
  // editor renders in its answer's row. The row offers Undo for what it discards.
  editor?: { key: string; comparison?: boolean; render: (labelledBy: string, undo: DiscardUndo) => React.ReactNode };
  draftActions?: ReceiptDraftActions;
  onChange: (key: string) => void;
  onOpenChannel?: () => void;
  onNavigate: (address: WorkspaceAddress) => void;
}

// AnswerReceipt shows accepted words and results after the question is sent.
export function AnswerReceipt({
  draftScope, draftRevision, changeID, update, choices, decisions = [], compact, disabled, editor, draftActions, onChange, onOpenChannel, onNavigate,
}: AnswerReceiptProps) {
  const draftAvailability: ActionAvailability = draftActions?.availability ?? "unavailable";
  const questionID = useId();
  const editorRef = useRef<HTMLDivElement>(null);
  const receiptRef = useRef<HTMLElement>(null);
  const receiptHeading = useRef<HTMLHeadingElement>(null);
  const editing = editor?.key;
  const draftDialogID = "workspace-receipt-unsent-change";
  const [changesOpen, setChangesOpen] = useState(false);
  const [draft, setDraft] = useState<OpenReceiptDraft>();
  const checkedDraftFocus = useRef<{ dialog: HTMLDialogElement; opener: HTMLButtonElement } | null>(null);
  const [keptNewerDraft, setKeptNewerDraft] = useState<string>();
  const undoButton = useRef<HTMLButtonElement>(null);
  const attemptedAnswer = draft?.value.attempt?.answer;
  const shownChoice = attemptedAnswer?.type === "custom_answer" ? undefined : attemptedAnswer;
  const hasVisibleWords = draft !== undefined && shownChoice === undefined && draft.value.words.trim() !== "";
  const saveNotice = draft === undefined ? undefined : proposalAnswerSaveNotice(draft.value, "dialog", hasVisibleWords);
  const readError = draft?.check.state === "failed" ? draft.check.error : undefined;
  const reload = useContext(WorkspaceReloadContext);
  const designReload = designReloadNotice(readError, reload !== undefined);
  const hasNotice = saveNotice !== undefined || readError !== undefined || draft?.error !== undefined;
  const status = update?.status;
  const applied = status?.state === "applied" ? status : undefined;
  const appliedDeclined = applied?.proposal_outcome === "declined";
  const waiting = status?.state === "pending" || status?.state === "applying";
  const links = applied?.changes ?? [];
  const failure = status?.state === "needs_attention" && status.attention.kind === "cannot_apply"
    ? status.attention.reason : undefined;
  const canChange = status === undefined || status.state === "pending" || status.state === "applying";
  const reviewable = failure === undefined || update === undefined ? undefined : reviewableUpdateAnswers(update, decisions);
  const failedChoices = reviewable === undefined ? [] : choices.filter((choice) =>
    choice.updateID === update?.update_id && reviewable.has(choice.key));
  const singleFailure = failedChoices.length === 1 ? failedChoices[0] : undefined;

  // Find the first control once, when the editor opens. The save handler owns
  // focus after a submitted answer is refused or accepted.
  useLayoutEffect(() => {
    const opened = editorRef.current;
    if (opened === null) return;
    const target = opened.querySelector<HTMLElement>(
      ".ui-question-pick:not(:disabled), [data-answer-choice]:not(:disabled), textarea:not([readonly]), .workspace-actions button:not(:disabled)",
    );
    revealAnswerEditor(opened, target);
  }, [editing]);
  const undo = useDiscardUndo(changeID);

  useLayoutEffect(() => {
    if (draft?.sending || draft?.check.state === "checking") return;
    const focus = checkedDraftFocus.current;
    checkedDraftFocus.current = null;
    if (draft !== undefined && focus?.dialog.open &&
        (document.activeElement === focus.opener || document.activeElement === document.body)) {
      focus.dialog.querySelector<HTMLElement>("[data-receipt-draft-action]:not(:disabled)")?.focus({ preventScroll: true });
    }
  }, [draft]);

  async function openDraft(choice: ReceiptChoice, storage: string, saved: StoredProposalAnswer, status?: string) {
    setKeptNewerDraft(undefined);
    undo.withdraw();
    if (saved.unconfirmed === "answer" && saved.attemptRevision !== undefined) {
      setDraft({ choice, storage, value: saved, check: { state: "current", revision: saved.attemptRevision }, sending: false });
      return;
    }
    if (draftActions === undefined || draftAvailability === "unavailable") {
      setDraft({ choice, storage, value: saved, check: { state: "unavailable" }, sending: false });
      return;
    }
    if (draftAvailability === "reconnecting") {
      setDraft({ choice, storage, value: saved, check: { state: "unchecked" }, sending: false });
      return;
    }
    const opened: OpenReceiptDraft = { choice, storage, value: saved,
      check: { state: "checking" }, sending: false, status };
    setDraft(opened);
    await readDraftProposal(opened, draftActions);
  }

  async function readDraftProposal(opened: OpenReceiptDraft, actions: ReceiptDraftActions) {
    const current = await actions.readCurrent();
    if (!current.ok) {
      const error = designReadFailure(current);
      setDraft((value) => value === opened ? { ...value, check: { state: "failed", error } } : value);
      return;
    }
    const { request_revision: revision, decisions } = current.result;
    const question = decisions.find((decision) => decision.key === opened.choice.key);
    const check: DraftProposalCheck = revision === undefined
      ? { state: "failed", error: { message: "Highbay couldn’t identify the current proposal." } }
      : question !== undefined && question.prompt === opened.choice.question ? { state: "current", revision } : { state: "changed" };
    setDraft((value) => value === opened ? { ...value, check } : value);
  }

  async function sendDraft() {
    if (draftAvailability !== "available" || draft?.check.state !== "current" || draftActions === undefined || draft.sending ||
        draft.value.unconfirmed !== undefined || draft.review !== undefined) return;
    const answer: DecisionSubmission["answer"] | undefined = draft.value.attempt?.answer ?? (draft.value.words.trim() === "" ? undefined
      : { type: "custom_answer", value: draft.value.words });
    if (answer === undefined) return;
    const attempt = { decision_key: draft.choice.key, answer };
    const revision = draft.check.revision;
    const saved = editProposalAnswer(proposalAnswerEditTarget(draft.storage, draft.value),
      { ...draft.value, attempt, unconfirmed: "answer", attemptRevision: revision }, draft.choice.question);
    const sending = { ...draft, sending: true, error: undefined, status: undefined, value: saved };
    setDraft(sending);
    const result = await draftActions.send(revision, attempt, proposalAnswerSource(draft.storage, saved));
    if (result?.ok) {
      setDraft((value) => value === sending ? undefined : value);
    } else if (result !== undefined && isAnswerChangeConflict(result.body)) {
      const refusal = saveProposalAnswerOutcome(draft.storage, saved, { conflict: result.body });
      setDraft((value) => value === sending ? { ...value, sending: false, value: refusal } : value);
    } else if (result !== undefined && replyUnconfirmed(result)) {
      setDraft((value) => value === sending ? { ...value, sending: false } : value);
    } else {
      const editable = saveProposalAnswerOutcome(draft.storage, saved, {});
      setDraft((value) => value === sending ? { ...value, value: editable, sending: false, error: result?.message } : value);
    }
  }

  async function checkSavedDraft(opener: HTMLButtonElement) {
    if (draftAvailability !== "available" || draftActions === undefined || draft?.check.state !== "current" ||
        draft.value.attempt === undefined || draft.sending) return;
    const checking = { ...draft, sending: true, status: undefined };
    setDraft(checking);
    const revision = draft.check.revision;
    const result = await draftActions.checkSaved(revision, draft.value.attempt, proposalAnswerSource(draft.storage, draft.value));
    if (result.kind === "saved") {
      setDraft((current) => current === checking ? undefined : current);
      return;
    }
    if (result.kind === "unreadable") {
      setDraft((current) => current === checking ? { ...current, sending: false,
        status: "Still couldn’t check whether this answer was saved." } : current);
      return;
    }
    const value = saveProposalAnswerOutcome(draft.storage, draft.value, result.kind === "changed" ? { conflict: result.conflict } : {});
    const settled: OpenReceiptDraft = {
      ...checking, value, sending: false,
      review: result.kind === "recorded_differently" ? result.receipt : undefined,
      check: result.kind === "missing" ? { state: "checking" } : checking.check,
      status: result.kind === "missing" ? "No saved answer found. Your draft is still here."
        : result.kind === "recorded_differently" ? "A different answer was saved." : undefined,
    };
    const dialog = opener.closest("dialog");
    if (dialog !== null) checkedDraftFocus.current = { dialog, opener };
    setDraft((current) => current === checking ? settled : current);
    if (result.kind === "missing") await readDraftProposal(settled, draftActions);
  }

  function reviewDraftConflict() {
    if (draft?.value.conflict === undefined || draft.check.state !== "current") return;
    const conflict = draft.value.conflict;
    const { update_id: updateID, decision_key: key } = conflict;
    const revision = draft.check.revision;
    const storage = proposalDecisionStorageKey(draftScope, changeID, revision, key, updateID);
    const next = carryProposalAnswer(draft.value, proposalAnswerSource(draft.storage, draft.value), storage, conflict, draft.choice.question);
    if (!next.carried) {
      setDraft({ ...draft, error: undefined, value: next.draft });
      return;
    }
    setDraft(undefined);
    onNavigate({ kind: "change", id: changeID, proposal: { revision, receipt: { kind: "update", updateID } } });
  }

  function discardDraft(): DiscardedDraft | undefined {
    if (draft === undefined) return undefined;
    const { storage, value, choice } = draft;
    const source = proposalAnswerSource(storage, value);
    const saveProblem = discardProposalAnswer(source);
    if (saveProblem === "clear_storage") {
      setDraft({ ...draft, error: undefined, value: { ...value, carryFailure: undefined, saveProblem } });
      return undefined;
    }
    setDraft(undefined);
    if (saveProblem === "clear_changed") {
      setKeptNewerDraft(storage);
      return undefined;
    }
    return discardedAnswer(storage, source.key, value, () => restoredAnswerControl(update?.update_id, choice.key, value.words));
  }

  // editAnswer opens the row's editor. New input there ends Undo for that row.
  function editAnswer(key: string, storage: string) {
    if (undo.discarded?.slot === storage) undo.withdraw();
    onChange(key);
  }

  return (
    <section ref={receiptRef} tabIndex={-1} className="answer-receipt" aria-label="Your answers"
      data-compact={compact || undefined}
      data-declined={appliedDeclined || undefined}
      data-answer-update={update?.update_id}>
      {!compact ? (
        <header className="answer-receipt-heading">
          <h2 ref={receiptHeading} tabIndex={-1}>Your answers</h2>
          {update === undefined ? null : (
            <time dateTime={update.accepted_at}>Saved at {new Date(update.accepted_at).toLocaleTimeString([], {
              hour: "numeric", minute: "2-digit",
            })}</time>
          )}
        </header>
      ) : null}
      <ul>
        {choices.map((choice, index) => {
          const savedRevision = applied === undefined ? draftRevision ?? choice.seenRevision : choice.seenRevision;
          const storage = proposalDecisionStorageKey(draftScope, changeID, savedRevision, choice.key, choice.updateID);
          const saved = readProposalAnswer(choice.updateID === undefined ? null : storage);
          const hasDraft = hasProposalAnswerDraft(saved);
          const label = `${questionID}-${index}`;
          const choosingAgain = singleFailure?.key === choice.key;
          const comparing = editor?.key === choice.key && editor.comparison && choice.question !== undefined;
          const reserveAction = editing !== choice.key && !compact && choice.updateID !== undefined &&
            (waiting || applied !== undefined) && !hasDraft;
          return (
            <li key={choice.key} data-answer-key={choice.key} data-reserve-action={reserveAction || undefined}>
              {compact ? <span className="answer-receipt-mark"><Icon name="check" /></span> : null}
              <div className="answer-receipt-choice">
                {choice.question === undefined ? null : <span id={label}>{choice.question}</span>}
                {comparing ? null : <strong id={choice.question === undefined ? label : undefined}>{choice.answer}</strong>}
                {keptNewerDraft === storage ? <p className="overview-status" role="status">{proposalAnswerDiscardChanged}</p> : null}
              </div>
              {editing === choice.key ? null : hasDraft && (waiting || applied !== undefined || failedChoices.includes(choice)) ? (
                <Button variant="ghost" disabled={applied === undefined && disabled}
                  data-answer-key={choice.key}
                  aria-haspopup={applied === undefined ? undefined : "dialog"}
                  aria-expanded={applied === undefined ? editing === choice.key : undefined}
                  aria-label={choice.question === undefined ? undefined : "Unsent change · Open for " + choice.question}
                  onClick={() => applied === undefined ? editAnswer(choice.key, storage) : void openDraft(choice, storage, saved)}>
                  Unsent change · Open
                </Button>
              ) : canChange || choice.updateID === undefined || failedChoices.includes(choice) ? (
                <Button variant={choosingAgain ? "secondary" : "ghost"} disabled={disabled} aria-expanded={editing === choice.key}
                  data-answer-key={choice.key}
                  aria-label={choosingAgain ? (choice.question === undefined ? "Choose again" : "Choose again for " + choice.question)
                    : choice.question === undefined ? "Change answer" : "Change answer to " + choice.question}
                  onClick={() => editAnswer(choice.key, storage)}>{choosingAgain ? "Choose again" : "Change"}</Button>
              ) : null}
              {undo.discarded?.slot === storage
                ? <div className="answer-receipt-undo"><DiscardedNotice undo={undo} undoRef={undoButton} /></div> : null}
              {editor?.key === choice.key ? <div className="answer-receipt-editor" ref={editorRef} tabIndex={-1} aria-labelledby={label}>
                {editor.render(label, undo)}
              </div> : null}
            </li>
          );
        })}
      </ul>
      {applied !== undefined || (waiting && !compact) ? (
        <div className="answer-receipt-result"
          data-outcome={applied === undefined ? "waiting" : appliedDeclined ? "declined" : "applied"}>
          <strong role="status">{appliedDeclined ? "Proposal declined"
            : applied !== undefined ? "Applied"
            : status?.state === "applying" ? "The Architect has taken your answers"
            : "Saved · waiting for the Architect to pick it up"}</strong>
          {status?.state === "pending" && onOpenChannel !== undefined ? (
            <Button variant="ghost" onClick={onOpenChannel}>Ask in Project channel</Button>
          ) : null}
          {applied !== undefined && links.length > 0 ? (
            <Popover label={links.length === 1 ? "View 1 change" : `View ${links.length} changes`}
              triggerVariant="secondary" align="end" open={changesOpen} onOpenChange={setChangesOpen}>
              <p className="answer-receipt-changes-summary">{appliedSummary(links)}</p>
              <nav className="answer-receipt-links" aria-label="Applied design changes">
                {links.map((change) => (
                  <WorkspaceLink variant="accent" key={JSON.stringify([change.kind, change.parent_key, change.key])}
                    address={{ kind: "change", id: changeID, proposal: {
                      revision: applied.request_revision, saved: true, design: designChangePosition(change),
                    } }}
                    onNavigate={(address) => {
                      setChangesOpen(false);
                      onNavigate(address);
                    }}>
                    <span>{change.kind === "doc" ? formatChangedDocTitle(change.title) : change.title}</span>
                    <Icon name="arrow" />
                  </WorkspaceLink>
                ))}
              </nav>
            </Popover>
          ) : null}
        </div>
      ) : null}
      {failure === undefined ? null : (
        <div className="answer-receipt-result">
          <strong>Couldn’t apply these answers</strong>
          {renderMessageMarkdown(failure, { softBreak: "space" })}
        </div>
      )}
      {status?.state === "cancelled" || status?.state === "not_applied" ? (
        <div className="answer-receipt-result"><strong>These answers weren’t applied</strong></div>
      ) : null}
      <ModalDialog id={draftDialogID} open={draft !== undefined}
        title="Unsent change"
        availability={draft !== undefined && (draft.check.state === "unchecked" || draft.check.state === "failed" ||
          (draft.check.state === "current" && draft.value.conflict === undefined))
          ? draftAvailability : undefined}
        onClose={() => setDraft(undefined)}
        returnFocusTo={() => undoButton.current ?? receiptHeading.current ?? receiptRef.current}
        footer={draft === undefined ? undefined : <>
          {(draft.check.state === "unchecked" || draft.check.state === "failed") && designReload === undefined ? (
            <Button variant="primary" availability={draftAvailability} data-receipt-draft-action onClick={(event) => {
              event.currentTarget.closest("dialog")?.querySelector<HTMLElement>(`#${draftDialogID}-close`)?.focus({ preventScroll: true });
              void openDraft(draft.choice, draft.storage, draft.value, draft.status);
            }}>Check proposal</Button>
          ) : draft.check.state !== "current" ? null : draft.value.conflict !== undefined ? (
            <Button variant="primary" data-receipt-draft-action onClick={reviewDraftConflict}>Review saved answer</Button>
          ) : draft.review !== undefined ? (
            <Button variant="secondary" data-receipt-draft-action onClick={() => {
              if (draft.check.state !== "current") return;
              setDraft(undefined);
              onNavigate({ kind: "change", id: changeID, proposal: { revision: draft.check.revision, receipt: draft.review } });
            }}>Review saved answer</Button>
          ) : draft.value.unconfirmed === "answer" ? (
            <Button variant="primary" availability={draftAvailability} busy={draft.sending} busyLabel="Checking…" data-receipt-draft-action
              onClick={(event) => void checkSavedDraft(event.currentTarget)}>Check saved answer</Button>
          ) : (
            <WorkspaceWriteButton variant="primary" availability={draftAvailability} busy={draft.sending} data-receipt-draft-action
              disabled={draft.value.words.trim() === "" && draft.value.attempt === undefined}
              onClick={() => void sendDraft()}>
              {draft.sending ? "Sending…" : "Send as a new answer"}
            </WorkspaceWriteButton>
          )}
          {hasProposalAnswerDraft(draft.value) || draft.value.saveProblem === "clear_storage" ? (
            <DiscardButton undo={undo} disabled={draft.check.state === "checking" || draft.sending} discard={discardDraft} />
          ) : null}
        </>}>
        {draft === undefined ? null : <div className="answer-receipt-draft-body">
          {draft.choice.question === undefined ? null : <p>{draft.choice.question}</p>}
          {shownChoice !== undefined
            ? <p>{submittedAnswerLabel(shownChoice)}</p>
            : <Textarea aria-label="Unsent answer" value={draft.value.words} rows={3}
            readOnly={draft.sending || draft.value.unconfirmed !== undefined || draft.review !== undefined ||
              (draft.check.state !== "current" && draft.check.state !== "unchecked" && draft.check.state !== "failed")}
            aria-describedby={hasNotice ? `${questionID}-draft-save` : undefined}
            onChange={(event) => {
              const words = event.currentTarget.value;
              const value = editProposalAnswer(proposalAnswerEditTarget(draft.storage, draft.value),
                { choice: "", words, conflict: words === "" ? undefined : draft.value.conflict }, draft.choice.question);
              setDraft({ ...draft, value });
            }} />}
          {draft.value.conflict === undefined ? null : <AnswerConflictNotice title="This question was already answered" current={draft.value.conflict.current_answer} />}
          {draft.value.unconfirmed === "answer" ? <Alert variant="warning">
            <p role="status">{draft.status ?? "Highbay didn’t get a reply. Your answer may already be saved."}</p>
          </Alert> : draft.status === undefined ? null : <p role="status">{draft.status}</p>}
          {!hasNotice ? null : (
            <div id={`${questionID}-draft-save`} className="workspace-error" role="alert">
              {readError === undefined ? null : <p>{designReload?.message ?? readError.message}</p>}
              {draft.error === undefined ? null : <p>{draft.error}</p>}
              {saveNotice === undefined ? null : <p>{saveNotice}</p>}
            </div>
          )}
          {designReload === undefined ? null : <TechnicalDetails output={designReload.details} />}
          {draft.check.state === "checking" ? <p role="status">Checking the current proposal…</p>
            : draft.check.state === "unchecked" ? <p>Check the current proposal before sending.</p>
              : draft.check.state === "changed" ? <p>The current proposal has changed this question.</p>
                : draft.check.state === "current" && draft.value.conflict === undefined && draft.value.unconfirmed === undefined &&
                  draft.review === undefined && (hasVisibleWords || attemptedAnswer !== undefined)
                  ? <p>Sending starts a new design update on the current proposal.</p> : null}
        </div>}
      </ModalDialog>
    </section>
  );
}

// revealAnswerEditor exposes the whole editor when it fits above the shelf.
// In a short viewport the row starts in view and later controls can scroll.
function revealAnswerEditor(editor: HTMLElement, target: HTMLElement | null) {
  const scrollRoot = document.scrollingElement ?? document.documentElement;
  const padding = Number.parseFloat(getComputedStyle(scrollRoot).scrollPaddingBlockEnd) || 0;
  const shelf = Number.parseFloat(getComputedStyle(editor).getPropertyValue("--workspace-activity-h")) || 0;
  editor.style.setProperty("--answer-editor-clearance", `${Math.max(0, shelf - padding)}px`);
  const style = getComputedStyle(editor);
  const margins = (Number.parseFloat(style.scrollMarginBlockStart) || 0) + (Number.parseFloat(style.scrollMarginBlockEnd) || 0);
  const height = window.visualViewport?.height ?? window.innerHeight;
  if (editor.getBoundingClientRect().height <= height - padding - margins) {
    editor.scrollIntoView?.({ block: "nearest", inline: "nearest" });
  } else {
    editor.parentElement?.scrollIntoView?.({ block: "start", inline: "nearest" });
  }
  const focus = target !== null && target.getBoundingClientRect().top < height - shelf ? target : editor;
  focus.focus({ preventScroll: true });
}

// appliedSummary counts the saved result’s changed flow, contract, and document targets.
function appliedSummary(changes: readonly StudioChange[]): string {
  const counts = new Map<string, Set<string>>();
  for (const item of changes) {
    const kind = item.kind === "flow" || item.kind === "step" || item.kind === "branch" || item.kind === "example" || item.kind === "decision"
      ? "flow"
      : item.kind === "service" || item.kind === "method" || item.kind === "agent" || item.kind === "tool" || item.kind === "client"
        ? "contract"
        : item.kind === "doc" ? "document" : "architecture item";
    const target = kind === "flow" ? item.parent_key ?? item.key : item.key;
    const keys = counts.get(kind) ?? new Set<string>();
    keys.add(target);
    counts.set(kind, keys);
  }
  const labels = [...counts].map(([kind, keys]) => `${keys.size} ${kind}${keys.size === 1 ? "" : "s"}`);
  return "Changed " + new Intl.ListFormat(undefined, { type: "conjunction" }).format(labels);
}
