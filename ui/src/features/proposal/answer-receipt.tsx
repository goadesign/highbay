// The answer receipt stays beside the question and follows its saved update.
import React, { useState } from "react";
import { designChangePosition, formatChangedDocTitle } from "../../domain/design-path";
import type { AnswerReceiptAddress, WorkspaceAddress } from "../../domain/journey";
import type { Outcome } from "../../transport";
import type { AnswerDecisionsResponseBody, DecisionSubmission, DesignUpdate, StudioChange, StudioSnapshot } from "../../types";
import { Button, Icon, ModalDialog, Textarea, WorkspaceLink, renderMessageMarkdown, useNarrowViewport } from "../../ui";
import { saveStoredValue } from "../../browser-storage";
import { exampleReviewLabel, preservedReviewLabel } from "../../review-labels";
import { decisionRemovalLabel, proposalDecisionStorageKey, readProposalAnswer, savedUpdateAnswers } from "../../workspace-route";

export interface ReceiptChoice {
  key: string;
  updateID?: string;
  question?: string;
  seenRevision: string;
  answer: string;
  removal?: boolean;
}

// ReceiptDraftActions lets an applied receipt show the current evaluated question
// and submit a draft against the exact revision the person reviewed.
export interface ReceiptDraftActions {
  readCurrent: () => Promise<Outcome<StudioSnapshot>>;
  send: (revision: string, answer: DecisionSubmission, storage: string) => Promise<Outcome<AnswerDecisionsResponseBody> | undefined>;
}

// obligationsAnswered reports whether every row of the agreed-obligations
// step already has a saved choice. The step saves per row under one item
// key, so the step key alone never proves settlement.
export function obligationsAnswered(
  obligations: {
    readonly examples: readonly { readonly previous: { readonly example_id: string } }[];
    readonly preserved: readonly { readonly previous: { readonly text: string } }[];
  } | undefined,
  saved: (key: string) => boolean,
): boolean {
  return obligations !== undefined &&
    [...obligations.examples.map((review) => review.previous.example_id),
      ...obligations.preserved.map((review) => review.previous.text)]
      .every(saved);
}

// savedReceiptChoices reads accepted words and labels without substituting a
// later choice for one recorded by the addressed update.
export function savedReceiptChoices(
  receipt: AnswerReceiptAddress | undefined, update: DesignUpdate | undefined, snapshot: StudioSnapshot | undefined,
): ReadonlyMap<string, ReceiptChoice> {
  const choices = new Map<string, ReceiptChoice>();
  if (receipt === undefined) return choices;
  const answers = snapshot?.decision_answers ?? [];
  function add(key: string, answer: string, seenRevision: string, updateID?: string) {
    choices.set(key, { key, answer, seenRevision, updateID, question: snapshot?.decisions.find((item) => item.key === key)?.prompt });
  }
  if (receipt.kind === "recorded") {
    const answer = answers.find((item) => item.decision_key === receipt.decisionKey);
    if (answer !== undefined) add(answer.decision_key, answer.answer, answer.seen_revision);
  } else if (update !== undefined) {
    const { input, base } = update;
    if (input.kind === "resolve_removal" && base.from.kind === "revision") {
      choices.set(input.decision_key, {
        key: input.decision_key, seenRevision: base.from.request_revision, updateID: update.update_id, removal: true,
        question: snapshot?.decisions.find((item) => item.key === input.decision_key)?.prompt
          ?? snapshot?.decision_removals.find((item) => item.decision_key === input.decision_key)?.prompt,
        answer: decisionRemovalLabel[input.action],
      });
    }
    if (input.kind === "resolve_question_answer" && base.from.kind === "revision") {
      const { previous, response } = input;
      choices.set(previous.question_id, {
        key: previous.question_id, seenRevision: base.from.request_revision, updateID: update.update_id,
        removal: true, question: previous.question,
        answer: response.kind === "choose" ? response.answer : decisionRemovalLabel[response.kind],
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
    for (const choice of savedUpdateAnswers(update)) add(choice.decision_key, choice.answer, choice.seen_revision, update.update_id);
  }
  const openedRevision = update?.base.from.kind === "revision"
    ? update.base.from.request_revision : update?.reply?.seen_revision ?? snapshot?.request_revision;
  for (const answer of answers) {
    if (answer.status === "confirmed" && answer.seen_revision === openedRevision && !choices.has(answer.decision_key)) {
      add(answer.decision_key, answer.answer, answer.seen_revision);
    }
  }
  return choices;
}

interface AnswerReceiptProps {
  changeID: string;
  update?: DesignUpdate;
  choices: readonly ReceiptChoice[];
  compact: boolean;
  disabled: boolean;
  editing?: string;
  draftActions?: ReceiptDraftActions;
  onChange: (key: string) => void;
  onOpenChannel?: () => void;
  onOpenUpdate: (id: string) => void;
  onNavigate: (address: WorkspaceAddress) => void;
}

// AnswerReceipt shows accepted words and results after the question is sent.
export function AnswerReceipt({
  changeID, update, choices, compact, disabled, editing, draftActions, onChange, onOpenChannel, onOpenUpdate, onNavigate,
}: AnswerReceiptProps) {
  const narrow = useNarrowViewport();
  const [draft, setDraft] = useState<{
    storage: string; choice: ReceiptChoice; words: string; loading: boolean; sending: boolean; revision?: string; error?: string;
  }>();
  const status = update?.status;
  const applied = status?.state === "applied" ? status : undefined;
  const waiting = status?.state === "pending" || status?.state === "applying";
  const links = applied?.changes ?? [];
  const linkSlots = narrow ? 2 : 3;
  const visibleLinks = links.length > linkSlots ? links.slice(0, linkSlots - 1) : links;
  const remaining = links.length - visibleLinks.length;
  const failure = status?.state === "needs_attention" && status.attention.kind === "cannot_apply"
    ? status.attention.reason : undefined;
  const canChange = status === undefined || status.state === "pending" || status.state === "applying";
  const failedChoices = failure === undefined ? [] : choices.filter((choice) => choice.updateID === update?.update_id);
  const singleFailure = failedChoices.length === 1 ? failedChoices[0] : undefined;

  async function openDraft(choice: ReceiptChoice, storage: string, words: string) {
    const opened = { choice, storage, words, loading: draftActions !== undefined, sending: false };
    setDraft(opened);
    const current = await draftActions?.readCurrent();
    if (current === undefined) return;
    if (!current.ok) {
      setDraft((value) => value === opened ? { ...value, loading: false, error: current.message } : value);
      return;
    }
    const question = current.result.decisions.find((decision) => decision.key === choice.key);
    const revision = question !== undefined && question.prompt === choice.question ? current.result.request_revision : undefined;
    setDraft((value) => value === opened ? { ...value, loading: false, revision } : value);
  }

  async function sendDraft() {
    if (draft?.revision === undefined || draftActions === undefined || draft.words.trim() === "" || draft.sending) return;
    const sending = { ...draft, sending: true, error: undefined };
    setDraft(sending);
    const result = await draftActions.send(draft.revision, {
      decision_key: draft.choice.key,
      answer: { type: "custom_answer", value: draft.words },
    }, draft.storage);
    if (result?.ok) {
      setDraft((value) => value === sending ? undefined : value);
    } else {
      setDraft((value) => value === sending ? { ...value, sending: false, error: result?.message } : value);
    }
  }

  return (
    <section className="answer-receipt" aria-label="Your answers" data-compact={compact || undefined}
      data-answer-update={update?.update_id}>
      {!compact ? (
        <header className="answer-receipt-heading">
          <h2 tabIndex={-1}>Your answers</h2>
          {update === undefined ? null : (
            <time dateTime={update.accepted_at}>Saved at {new Date(update.accepted_at).toLocaleTimeString([], {
              hour: "numeric", minute: "2-digit",
            })}</time>
          )}
        </header>
      ) : null}
      <ul>
        {choices.map((choice) => {
          const storage = proposalDecisionStorageKey(changeID, choice.seenRevision, choice.key, choice.updateID);
          const words = choice.updateID === undefined || choice.removal ? "" : readProposalAnswer(storage).words;
          const reserveAction = !compact && choice.updateID !== undefined &&
            (waiting || applied !== undefined) && words === "";
          return (
            <li key={choice.key} data-reserve-action={reserveAction || undefined}>
              {compact ? <span className="answer-receipt-mark"><Icon name="check" /></span> : null}
              <div className="answer-receipt-choice">
                {choice.question === undefined ? null : <span>{choice.question}</span>}
                <strong>{choice.answer}</strong>
              </div>
              {words !== "" && (waiting || applied !== undefined) ? (
                <Button variant="ghost" disabled={applied === undefined && disabled}
                  aria-haspopup={applied === undefined ? undefined : "dialog"}
                  aria-expanded={applied === undefined ? editing === choice.key : undefined}
                  aria-label={choice.question === undefined ? undefined : "Unsent change · Open for " + choice.question}
                  onClick={() => applied === undefined ? onChange(choice.key) : void openDraft(choice, storage, words)}>
                  Unsent change · Open
                </Button>
              ) : canChange || choice.updateID === undefined || (failedChoices.length > 1 && failedChoices.includes(choice)) ? (
                <Button variant="ghost" disabled={disabled} aria-expanded={editing === choice.key}
                  aria-label={choice.question === undefined ? "Change answer" : "Change answer to " + choice.question}
                  onClick={() => onChange(choice.key)}>Change</Button>
              ) : null}
            </li>
          );
        })}
      </ul>
      {applied !== undefined || (waiting && !compact) ? (
        <div className="answer-receipt-result" data-outcome={applied === undefined ? "waiting" : "applied"}>
          <strong role="status">{applied !== undefined ? appliedSummary(links) : status?.state === "applying"
            ? "The Architect has taken your answers" : "Saved · waiting for the Architect to pick it up"}</strong>
          {status?.state === "pending" && onOpenChannel !== undefined ? (
            <Button variant="ghost" onClick={onOpenChannel}>Ask in Project channel</Button>
          ) : null}
          {applied !== undefined && links.length > 0 ? (
            <div className="answer-receipt-links">
              {visibleLinks.map((change) => {
                const title = change.kind === "doc" ? formatChangedDocTitle(change.title) : change.title;
                return <WorkspaceLink key={JSON.stringify([change.kind, change.parent_key, change.key])} title={title}
                  address={{ kind: "change", id: changeID, proposal: {
                    revision: applied.request_revision, saved: true, design: designChangePosition(change),
                  } }}
                  onNavigate={onNavigate}>
                  <span>{title}</span><Icon name="arrow" />
                </WorkspaceLink>;
              })}
              {remaining === 0 || update === undefined ? null : (
                <Button variant="ghost" aria-haspopup="dialog" onClick={() => onOpenUpdate(update.update_id)}>
                  {remaining} more in Design updates
                </Button>
              )}
            </div>
          ) : null}
        </div>
      ) : null}
      {failure === undefined ? null : (
        <div className="answer-receipt-result">
          <strong>Couldn’t apply these answers</strong>
          {renderMessageMarkdown(failure, { softBreak: "space" })}
          {singleFailure === undefined ? null : (
            <Button variant="secondary" disabled={disabled} onClick={() => onChange(singleFailure.key)}>Choose again</Button>
          )}
        </div>
      )}
      {status?.state === "cancelled" || status?.state === "not_applied" ? (
        <div className="answer-receipt-result"><strong>These answers weren’t applied</strong></div>
      ) : null}
      <ModalDialog id="workspace-receipt-unsent-change" open={draft !== undefined}
        title="Unsent change" onClose={() => setDraft(undefined)}
        footer={draft?.revision === undefined ? undefined : (
          <Button variant="primary" disabled={draft.sending || draft.words.trim() === ""} onClick={() => void sendDraft()}>
            {draft.sending ? "Sending…" : "Send as a new answer"}
          </Button>
        )}>
        {draft === undefined ? null : <>
          {draft.choice.question === undefined ? null : <p>{draft.choice.question}</p>}
          <Textarea aria-label="Unsent answer" value={draft.words} rows={3} readOnly={draft.revision === undefined || draft.sending}
            onChange={(event) => {
              const words = event.currentTarget.value;
              saveStoredValue(draft.storage, words === "" ? null : JSON.stringify({ choice: "", words }));
              setDraft({ ...draft, words });
            }} />
          {draft.error !== undefined ? <p role="alert">{draft.error}</p> : draft.loading ? <p role="status">Checking the current proposal…</p>
            : draft.revision === undefined ? <p>The current proposal has changed this question. Your words are still saved here.</p>
              : <p>Sending starts a new design update on the current proposal.</p>}
        </>}
      </ModalDialog>
    </section>
  );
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
  if (counts.size === 0) return "Applied";
  const labels = [...counts].map(([kind, keys]) => `${keys.size} ${kind}${keys.size === 1 ? "" : "s"}`);
  return "Applied · changed " + new Intl.ListFormat(undefined, { type: "conjunction" }).format(labels);
}
