// question-controls.tsx provides the shared per-question UI primitives used by
// both the standard Questions checklist (plan-sections.tsx) and OpenUI decision
// instruments (openui/library.tsx): on-demand Find-in-Page-searchable
// explanations, inline Updating plan / Retry indicators, and IME-safe custom
// answer inputs.

import React, { useEffect, useLayoutEffect, useRef } from "react";
import { normalizeCustomChoice } from "../context/cp1-draft";
import type { AmbiguityQuestion } from "../types";
import { Button } from "./shadcn";

// QuestionExplanationProps configures an expandable explanation block.
export interface QuestionExplanationProps {
  id: string;
  text: string;
  open: boolean;
  onReveal: () => void;
}

// QuestionExplanation renders on-demand question clarification while keeping
// closed text searchable via browser Find-in-Page where `until-found` is supported.
// Styling lives on the nested <p> so the outer [hidden="until-found"] wrapper
// occupies zero pixels when collapsed.
export function QuestionExplanation({ id, text, open, onReveal }: QuestionExplanationProps) {
  const ref = useRef<HTMLDivElement | null>(null);
  const onRevealRef = useRef(onReveal);
  onRevealRef.current = onReveal;

  useLayoutEffect(() => {
    const el = ref.current;
    if (el === null) {
      return;
    }
    const supportsUntilFound =
      typeof HTMLElement !== "undefined" && "onbeforematch" in HTMLElement.prototype;
    if (open) {
      el.removeAttribute("hidden");
    } else if (supportsUntilFound) {
      el.setAttribute("hidden", "until-found");
    } else {
      el.hidden = true;
    }
  }, [open]);

  useEffect(() => {
    const el = ref.current;
    if (el === null) {
      return;
    }
    const handleBeforeMatch = () => onRevealRef.current();
    el.addEventListener("beforematch", handleBeforeMatch);
    return () => el.removeEventListener("beforematch", handleBeforeMatch);
  }, []);

  return (
    <div ref={ref} id={id} hidden={!open ? true : undefined}>
      <p className="highbay-question-explanation">{text}</p>
    </div>
  );
}

// QuestionMoreInfoButtonProps configures the inline More info / Less info toggle.
export interface QuestionMoreInfoButtonProps {
  questionId: string;
  questionText: string;
  controlsId: string;
  open: boolean;
  onToggle: () => void;
  idPrefix?: string;
}

// QuestionMoreInfoButton toggles a QuestionExplanation with a disambiguated
// accessible name that starts with the visible button label.
export function QuestionMoreInfoButton({
  questionId,
  questionText,
  controlsId,
  open,
  onToggle,
  idPrefix = "highbay-question-info-btn-",
}: QuestionMoreInfoButtonProps) {
  const visibleLabel = open ? "Less info" : "More info";
  return (
    <button
      type="button"
      id={idPrefix + questionId}
      className="highbay-more-info-btn"
      aria-expanded={open}
      aria-controls={controlsId}
      aria-label={`${visibleLabel} — ${questionText}`}
      onClick={onToggle}
    >
      <span className="highbay-more-info-chevron" aria-hidden="true">
        ▸
      </span>
      {visibleLabel}
    </button>
  );
}

// QuestionStatusIndicatorProps configures inline Updating plan / Retry feedback.
export interface QuestionStatusIndicatorProps {
  questionId: string;
  questionText: string;
  error: string | undefined;
  isUpdating: boolean;
  canResend?: boolean;
  disabled: boolean;
  onRetry: () => void;
}

// QuestionStatusIndicator shows an inline Retry alert on send failure or an
// inline Updating plan spinner while the Architect incorporates an answer.
export function QuestionStatusIndicator({
  questionId,
  questionText,
  error,
  isUpdating,
  canResend = false,
  disabled,
  onRetry,
}: QuestionStatusIndicatorProps) {
  if (error !== undefined) {
    return (
      <span className="highbay-question-status highbay-question-status-error" role="alert">
        <span>{error}</span>
        <Button
          id={"highbay-retry-question-" + questionId}
          variant="secondary"
          aria-label={"Retry — " + questionText}
          disabled={disabled}
          onClick={onRetry}
        >
          Retry
        </Button>
      </span>
    );
  }
  if (isUpdating) {
    return (
      <span className="highbay-question-status">
        <span className="highbay-inline-spinner" aria-hidden="true" />
        <span>Updating plan…</span>
        {canResend ? (
          <button
            type="button"
            id={"highbay-resend-question-" + questionId}
            className="highbay-link-btn"
            aria-label={"Resend — " + questionText}
            disabled={disabled}
            onClick={onRetry}
          >
            Resend
          </button>
        ) : null}
      </span>
    );
  }
  return null;
}

// QuestionCustomAnswerRowProps configures the always-present custom answer input.
export interface QuestionCustomAnswerRowProps {
  question: AmbiguityQuestion;
  selected: string;
  customInputValue: string;
  isUpdating: boolean;
  hasError: boolean;
  disabled: boolean;
  onInputChange: (value: string) => void;
  onApply: () => void;
  idPrefix?: string;
}

// QuestionCustomAnswerRow renders an inline custom-answer text field with an
// IME-safe Enter shortcut and disambiguated Apply button.
export function QuestionCustomAnswerRow({
  question,
  selected,
  customInputValue,
  isUpdating,
  hasError,
  disabled,
  onInputChange,
  onApply,
  idPrefix = "highbay",
}: QuestionCustomAnswerRowProps) {
  const lastCompositionEndAt = useRef<number | null>(null);
  const isCustomSelected = selected.trim() !== "" && !question.options.includes(selected);
  const resolvedCustom = normalizeCustomChoice(question, customInputValue);
  const canApplyCustom =
    !disabled && resolvedCustom !== "" && (resolvedCustom !== selected || hasError);
  const inputId = `${idPrefix}-custom-answer-${question.id}`;
  const buttonId = `${idPrefix}-apply-custom-${question.id}`;
  const buttonLabel = !canApplyCustom && isCustomSelected && isUpdating ? "Updating…" : "Apply";

  return (
    <div
      className="highbay-custom-answer-row"
      data-selected={isCustomSelected ? "true" : undefined}
    >
      <span className="shadcn-choice-indicator" aria-hidden="true" />
      <label htmlFor={inputId} className="visually-hidden">
        {"Custom answer for " + question.question}
      </label>
      <input
        id={inputId}
        type="text"
        className="highbay-custom-answer-input"
        data-custom-ambiguity-id={question.id}
        placeholder="Or type your own answer…"
        enterKeyHint="done"
        value={customInputValue}
        disabled={disabled}
        onCompositionEnd={(event) => {
          lastCompositionEndAt.current = event.nativeEvent.timeStamp;
        }}
        onInput={(event) => {
          onInputChange(event.currentTarget.value);
        }}
        onChange={(event) => {
          onInputChange(event.currentTarget.value);
        }}
        onKeyDown={(event) => {
          if (event.key === "Enter" && !event.shiftKey) {
            if (event.nativeEvent.isComposing) {
              return;
            }
            if (
              lastCompositionEndAt.current !== null &&
              Math.abs(event.nativeEvent.timeStamp - lastCompositionEndAt.current) < 50
            ) {
              return;
            }
            if (canApplyCustom) {
              event.preventDefault();
              onApply();
            }
          }
        }}
      />
      {resolvedCustom !== "" || isCustomSelected ? (
        <Button
          id={buttonId}
          variant="secondary"
          aria-label={`${buttonLabel} — ${question.question}`}
          disabled={!canApplyCustom}
          onClick={onApply}
        >
          {buttonLabel}
        </Button>
      ) : null}
    </div>
  );
}
