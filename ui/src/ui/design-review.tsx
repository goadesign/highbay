// These components describe design progress and let the person mark a specific item for correction.
import React, { useId } from "react";
import { RadioGroup } from "radix-ui";
import { Icon } from "./icon";
import { Badge, Button, Textarea } from "./primitives";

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
  icon?: "check" | "info" | "warn";
  tone?: "ok" | "warn";
  children: React.ReactNode;
  correction?: { label: string; disabled: boolean; onClick: () => void };
}

// LedgerRow keeps an optional number or status mark and a correction action beside the exact item it concerns.
export function LedgerRow({ index, icon, tone, children, correction }: LedgerRowProps) {
  return (
    <li className="ui-ledger-row" data-indexed={index !== undefined || icon !== undefined || undefined} data-tone={tone}>
      {index !== undefined ? <span className="ui-ledger-index" aria-hidden="true">{index}</span>
        : icon !== undefined ? <span className="ui-ledger-icon" data-tone={tone} aria-hidden="true"><Icon name={icon} /></span>
          : null}
      <div className="ui-ledger-body">{children}</div>
      {correction === undefined ? null : (
        <Button variant="ghost" aria-label={correction.label} title={correction.label}
          disabled={correction.disabled} onClick={correction.onClick}><Icon name="edit" /></Button>
      )}
    </li>
  );
}

interface QuestionCardProps {
  question: string;
  explanation?: string;
  exampleCase?: string;
  progress?: { position: number; count: number };
  options: readonly { label: string; detail?: string; inDraft: boolean }[];
  answer?: string;
  draft: QuestionDraft;
  disabled: boolean;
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
  question, explanation, exampleCase, progress, options, answer, draft, disabled, onDraft, onAnswer, onSkip, onBack,
}: QuestionCardProps) {
  const id = useId();
  const option = options.find((item) => "option:" + item.label === draft.choice);
  const custom = draft.choice === "custom";
  const value = custom ? draft.words.trim() : option?.label;
  return (
    <form className="ui-question-card" onSubmit={(event) => {
      event.preventDefault();
      if (!disabled && value !== undefined && value !== "") {
        onAnswer({ type: custom ? "custom_answer" : "selected_option", value });
      }
    }}>
      {progress !== undefined
        ? <p className="ui-question-turn">Question {progress.position} of {progress.count}</p>
        : answer === undefined ? <p className="ui-question-turn">Decision needed</p> : null}
      <h2 id={id}>{question}</h2>
      {explanation ? <p className="ui-question-sub">{explanation}</p> : null}
      {answer === undefined ? null : <p className="ui-question-current">Current answer · <strong>{answer}</strong></p>}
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
                {item.detail ? <span>{item.detail}</span> : null}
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
            <Textarea aria-label="Your answer" value={draft.words}
              onChange={(event) => onDraft({ ...draft, words: event.currentTarget.value })}
              rows={3} readOnly={disabled} />
          </div>
        ) : null}
        <div className="ui-question-foot">
          <Button type="submit" variant="primary" disabled={disabled || value === undefined || value === ""}>
            {answer === undefined ? "Answer" : "Update answer"}
          </Button>
          {onSkip === undefined && onBack === undefined ? null : (
            <div className="ui-question-skip">
              {onBack === undefined ? null : <Button variant="ghost" onClick={onBack}>Back to proposal</Button>}
              {onSkip === undefined ? null : <Button variant="ghost" onClick={onSkip}>Skip for now</Button>}
            </div>
          )}
        </div>
      </div>
    </form>
  );
}
