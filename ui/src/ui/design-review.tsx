// These components describe design progress and let the person ask the Architect
// to change a specific outcome, flow step, or assumption directly inline.
import React, { useEffect, useId, useRef } from "react";
import { RadioGroup } from "radix-ui";
import { Icon } from "./icon";
import { Badge, Button, Textarea } from "./primitives";
import { renderMessageMarkdown } from "./message-markdown";

const designStages = ["Outcomes", "Flows", "Backward check", "System boundary", "Architecture"] as const;

// Stage lists design stages in order and identifies the one the Architect is working on.
export function Stage({ current }: { current: typeof designStages[number] }) {
  const currentIndex = designStages.indexOf(current);
  return (
    <ol className="ui-design-stages" aria-label="Design stages">
      {designStages.map((stage, index) => (
        <li key={stage} data-done={index < currentIndex || undefined} aria-current={stage === current ? "step" : undefined}>
          {index < currentIndex ? <Icon name="check" /> : null}
          {stage}
        </li>
      ))}
    </ol>
  );
}

// Ledger groups separate items inside an elevated card surface that the person can read and correct individually.
export function Ledger({ label, children }: { label: string; children: React.ReactNode }) {
  return <ul className="ui-ledger" aria-label={label}>{children}</ul>;
}

interface LedgerRowProps {
  index?: number;
  icon?: "check" | "close" | "info" | "warn";
  tone?: "ok" | "warn" | "danger";
  children: React.ReactNode;
  correction?: { label: string; expanded?: boolean; disabled: boolean; onClick: () => void };
  request?: React.ReactNode;
}

// LedgerRow keeps an optional number or status mark, a correction pen, and an inline request box beneath the item.
export function LedgerRow({ index, icon, tone, children, correction, request }: LedgerRowProps) {
  return (
    <li
      className="ui-ledger-row"
      data-indexed={index !== undefined || icon !== undefined || undefined}
      data-has-request={request !== undefined || undefined}
      data-tone={tone}
    >
      {index !== undefined ? <span className="ui-ledger-index" aria-hidden="true">{index}</span>
        : icon !== undefined ? <span className="ui-ledger-icon" data-tone={tone} aria-hidden="true"><Icon name={icon} /></span>
          : null}
      <div className="ui-ledger-body">{children}</div>
      {correction === undefined ? null : (
        <Button
          variant="ghost"
          aria-label={correction.label}
          aria-expanded={correction.expanded}
          title={correction.label}
          disabled={correction.disabled}
          onClick={correction.onClick}
        >
          <Icon name="edit" />
        </Button>
      )}
      {request === undefined ? null : <div className="row-request-slot">{request}</div>}
    </li>
  );
}

export interface RowRequestProps {
  words: string;
  saving: boolean;
  disabled: boolean;
  error: string | null;
  onWords: (words: string) => void;
  onCancel: () => void;
  onSend: () => void;
}

// RowRequest renders DDD's inline request box directly beneath a clicked row.
export function RowRequest({
  words, saving, disabled, error, onWords, onCancel, onSend,
}: RowRequestProps) {
  const fieldID = useId();
  const helpID = useId();
  const formRef = useRef<HTMLFormElement | null>(null);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const canSend = !disabled && !saving && words.trim() !== "";

  useEffect(() => {
    textareaRef.current?.focus();
    (formRef.current ?? textareaRef.current)?.scrollIntoView({ block: "nearest" });
  }, []);

  return (
    <form
      ref={formRef}
      className="row-request"
      onSubmit={(event) => {
        event.preventDefault();
        if (canSend) onSend();
      }}
      onKeyDown={(event) => {
        if (event.nativeEvent.isComposing) return;
        if (event.key === "Escape") {
          event.preventDefault();
          event.stopPropagation();
          if (!saving) onCancel();
        }
      }}
    >
      <label className="row-request-label" htmlFor={fieldID}>Tell the Architect what should change</label>
      <p className="row-request-help" id={helpID}>
        Sends your note to the Architect; a revised proposal comes back for review.
      </p>
      <Textarea
        ref={textareaRef}
        id={fieldID}
        aria-describedby={helpID}
        value={words}
        rows={2}
        maxLength={3000}
        readOnly={saving}
        placeholder="Describe what should happen instead…"
        onChange={(event) => onWords(event.currentTarget.value)}
        onKeyDown={(event) => {
          if (event.nativeEvent.isComposing) return;
          if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
            event.preventDefault();
            if (canSend) onSend();
          }
        }}
      />
      {error === null ? null : <p role="alert" className="workspace-error">{error}</p>}
      <div className="row-request-actions">
        <Button variant="secondary" type="submit" disabled={!canSend}>
          {saving ? "Sending…" : "Send to Architect"}
        </Button>
        <Button variant="ghost" type="button" disabled={saving} onClick={onCancel}>
          Cancel
        </Button>
      </div>
    </form>
  );
}

interface QuestionCardProps {
  question: string;
  explanation?: string;
  exampleCase?: string;
  progress?: { position: number; count: number };
  options: readonly { label: string; detail?: string; inDraft: boolean }[];
  answer?: string;
  answerNotice?: React.ReactNode;
  draft: QuestionDraft;
  disabled: boolean;
  submitLabel?: string;
  submitEnabled?: boolean;
  extraActions?: React.ReactNode;
  impactSummary?: React.ReactNode;
  onDraft: (draft: QuestionDraft) => void;
  onAnswer: (answer: { type: "selected_option" | "custom_answer"; value: string }) => void;
  onSkip?: () => void;
  onBack?: () => void;
}

// QuestionDraft holds a choice and the person's unfinished answer to one question.
export interface QuestionDraft {
  choice: string;
  words: string;
}

// QuestionCard keeps the choices unselected until the person reviews their consequences.
export function QuestionCard({
  question, explanation, exampleCase, progress, options, answer, answerNotice, draft, disabled,
  submitLabel, submitEnabled, extraActions, impactSummary, onDraft, onAnswer, onSkip, onBack,
}: QuestionCardProps) {
  const id = useId();
  const option = options.find((item) => "option:" + item.label === draft.choice);
  const custom = draft.choice === "custom";
  const value = custom ? draft.words.trim() : option?.label;
  const canSubmit = submitEnabled ?? (value !== undefined && value !== "");
  const submitAnswer = () => {
    if (!disabled && value !== undefined && value !== "") {
      onAnswer({ type: custom ? "custom_answer" : "selected_option", value });
    } else if (!disabled && submitEnabled && value === undefined) {
      onAnswer({ type: "selected_option", value: "" });
    }
  };
  return (
    <form
      className="ui-question-card"
      onSubmit={(event) => {
        event.preventDefault();
        submitAnswer();
      }}
      onKeyDown={(event) => {
        if (disabled || event.defaultPrevented || event.metaKey || event.ctrlKey || event.altKey) return;
        const target = event.target;
        if (target instanceof HTMLElement && (target.tagName === "TEXTAREA" || target.tagName === "INPUT" || target.isContentEditable)) return;
        if (/^[1-9]$/.test(event.key)) {
          const picked = options[Number(event.key) - 1];
          if (picked !== undefined) {
            event.preventDefault();
            onDraft({ ...draft, choice: "option:" + picked.label });
          }
        }
      }}
    >
      {progress !== undefined
        ? <p className="ui-question-turn">Question {progress.position} of {progress.count}</p>
        : null}
      <h2 id={id}>{question}</h2>
      {explanation ? <div className="ui-question-sub">{renderMessageMarkdown(explanation, { softBreak: "space" })}</div> : null}
      {answerNotice !== undefined ? (
        <p className="ui-question-current" role="status">{answerNotice}</p>
      ) : answer === undefined ? null : (
        <p className="ui-question-current">Current answer · <strong>{answer}</strong></p>
      )}
      <div className="ui-question-box">
        {exampleCase === undefined ? null : (
          <div className="ui-question-case">
            <span>Example case: <strong>{exampleCase}</strong></span>
          </div>
        )}
        <RadioGroup.Root value={draft.choice} onValueChange={(choice) => onDraft({ ...draft, choice })}
          disabled={disabled} aria-labelledby={id}>
          {options.map((item) => (
            <label key={item.label} className="ui-question-option">
              <RadioGroup.Item className="ui-question-radio" value={"option:" + item.label}>
                <RadioGroup.Indicator className="ui-question-indicator" />
              </RadioGroup.Item>
              <span>
                <strong>{item.label}{item.inDraft ? <> <Badge variant="accent">In this draft</Badge></> : null}</strong>
                {item.detail ? <div>{renderMessageMarkdown(item.detail, { softBreak: "space" })}</div> : null}
              </span>
            </label>
          ))}
          <label className="ui-question-option" data-custom="true">
            <RadioGroup.Item className="ui-question-radio" value="custom">
              <RadioGroup.Indicator className="ui-question-indicator" />
            </RadioGroup.Item>
            <span>Answer in your own words</span>
          </label>
        </RadioGroup.Root>
        {custom ? (
          <div className="ui-question-custom">
            <Textarea
              aria-label="Your answer"
              value={draft.words}
              onChange={(event) => onDraft({ ...draft, words: event.currentTarget.value })}
              onKeyDown={(event) => {
                if (event.nativeEvent.isComposing) return;
                if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
                  event.preventDefault();
                  submitAnswer();
                }
              }}
              rows={3}
              readOnly={disabled}
            />
          </div>
        ) : null}
        {impactSummary}
        <div className="ui-question-foot">
          <Button type="submit" variant="primary" disabled={disabled || !canSubmit}>
            {submitLabel ?? (answer === undefined ? "Answer" : "Update answer")}
          </Button>
          {extraActions}
          {onSkip === undefined && onBack === undefined ? null : (
            <div className="ui-question-skip">
              {onBack === undefined ? null : <Button variant="ghost" onClick={onBack}>Back to design</Button>}
              {onSkip === undefined ? null : <Button variant="ghost" onClick={onSkip}>Skip for now</Button>}
            </div>
          )}
        </div>
      </div>
    </form>
  );
}
