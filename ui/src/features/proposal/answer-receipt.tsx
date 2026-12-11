// The answer receipt stays beside the question and follows its saved update.
import React from "react";
import { designChangePosition, formatChangedDocTitle } from "../../domain/design-path";
import type { AnswerReceiptAddress, WorkspaceAddress } from "../../domain/journey";
import type { DesignUpdate, StudioChange, StudioSnapshot } from "../../types";
import { Button, Icon, WorkspaceLink, renderMessageMarkdown } from "../../ui";

export interface ReceiptChoice {
  key: string;
  updateID?: string;
  question?: string;
  answer: string;
}

// savedReceiptChoices reads accepted words and labels without substituting a
// later choice for one recorded by the addressed update.
export function savedReceiptChoices(
  receipt: AnswerReceiptAddress | undefined, update: DesignUpdate | undefined, snapshot: StudioSnapshot | undefined,
): ReadonlyMap<string, ReceiptChoice> {
  const choices = new Map<string, ReceiptChoice>();
  if (receipt === undefined) return choices;
  const answers = snapshot?.decision_answers ?? [];
  function add(key: string, answer: string, updateID?: string) {
    choices.set(key, { key, answer, updateID, question: snapshot?.decisions.find((item) => item.key === key)?.prompt });
  }
  if (receipt.kind === "recorded") {
    const answer = answers.find((item) => item.decision_key === receipt.decisionKey);
    if (answer !== undefined) add(answer.decision_key, answer.answer);
  } else if (update !== undefined) {
    if (update.input.kind === "answer") {
      for (const choice of update.input.choices) add(choice.decision_key, choice.answer, update.update_id);
    }
    if (update.reply !== undefined) add(update.reply.decision_key, update.reply.answer, update.update_id);
  }
  const openedRevision = update?.base.from.kind === "revision"
    ? update.base.from.request_revision : update?.reply?.seen_revision ?? snapshot?.request_revision;
  for (const answer of answers) {
    if (answer.status === "confirmed" && answer.seen_revision === openedRevision && !choices.has(answer.decision_key)) {
      add(answer.decision_key, answer.answer);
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
  onChange: (key: string) => void;
  onNavigate: (address: WorkspaceAddress) => void;
}

// AnswerReceipt shows accepted words and results after the question is sent.
export function AnswerReceipt({
  changeID, update, choices, compact, disabled, editing, onChange, onNavigate,
}: AnswerReceiptProps) {
  const status = update?.status;
  const failure = status?.state === "needs_attention" && status.attention.kind === "cannot_apply"
    ? status.attention.reason : undefined;
  const canChange = status === undefined || status.state === "pending" || status.state === "applying";
  const failedChoices = failure === undefined ? [] : choices.filter((choice) => choice.updateID === update?.update_id);
  const singleFailure = failedChoices.length === 1 ? failedChoices[0] : undefined;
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
        {choices.map((choice) => (
          <li key={choice.key}>
            {compact ? <span className="answer-receipt-mark"><Icon name="check" /></span> : null}
            <div className="answer-receipt-choice">
              {choice.question === undefined ? null : <span>{choice.question}</span>}
              <strong>{choice.answer}</strong>
            </div>
            {canChange || choice.updateID === undefined || (failedChoices.length > 1 && failedChoices.includes(choice)) ? (
              <Button variant="ghost" disabled={disabled} aria-expanded={editing === choice.key}
              aria-label={choice.question === undefined ? "Change answer" : "Change answer to " + choice.question}
              onClick={() => onChange(choice.key)}>Change</Button>
            ) : null}
          </li>
        ))}
      </ul>
      {status?.state === "applied" ? (
        <div className="answer-receipt-result">
          <strong role="status">{appliedSummary(status.changes)}</strong>
          {status.changes.length > 0 ? (
            <div className="answer-receipt-links">
              {status.changes.map((change) => (
                <WorkspaceLink key={JSON.stringify([change.kind, change.parent_key, change.key])}
                  address={{ kind: "change", id: changeID, proposal: {
                    revision: status.request_revision, saved: true, design: designChangePosition(change),
                  } }}
                  onNavigate={onNavigate}>
                  {change.kind === "doc" ? formatChangedDocTitle(change.title) : change.title} <Icon name="arrow" />
                </WorkspaceLink>
              ))}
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
