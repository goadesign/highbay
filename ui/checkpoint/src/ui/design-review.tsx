// These components describe design progress and let the person mark a specific item for correction.
import React, { useId } from "react";
import { RadioGroup } from "radix-ui";
import { Icon } from "./icon";
import { Badge, Button, Textarea } from "./primitives";

const designStages = ["Outcomes", "Flows", "Backward check", "System boundary", "Architecture"] as const;

// Stage lists design stages in order and identifies the one the Architect is working on.
export function Stage({ current }: { current: typeof designStages[number] }) {
  return (
    <ol className="ui-design-stages" aria-label="Design stages">
      {designStages.map((stage) => (
        <li key={stage} aria-current={stage === current ? "step" : undefined}>{stage}</li>
      ))}
    </ol>
  );
}

// Ledger groups separate items that the person can read and correct individually.
export function Ledger({ label, children }: { label: string; children: React.ReactNode }) {
  return <ul className="ui-ledger" aria-label={label}>{children}</ul>;
}

interface LedgerRowProps {
  children: React.ReactNode;
  correction?: { label: string; disabled: boolean; onClick: () => void };
}

// LedgerRow keeps a correction action beside the exact item it concerns.
export function LedgerRow({ children, correction }: LedgerRowProps) {
  return (
    <li className="ui-ledger-row">
      <div>{children}</div>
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
  progress?: { position: number; count: number };
  options: readonly { label: string; detail?: string; inDraft: boolean }[];
  answer?: string;
  draft: QuestionDraft;
  disabled: boolean;
  onDraft: (draft: QuestionDraft) => void;
  onAnswer: (answer: { type: "selected_option" | "custom_answer"; value: string }) => void;
  onSkip?: () => void;
}

// QuestionDraft holds a choice and the person's unfinished answer to one question.
export interface QuestionDraft {
  choice: string;
  words: string;
}

// QuestionCard keeps the choices unselected until the person reviews their consequences.
export function QuestionCard({
  question, explanation, progress, options, answer, draft, disabled, onDraft, onAnswer, onSkip,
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
      {progress === undefined ? null : <p>Question {progress.position} of {progress.count}</p>}
      <h2 id={id}>{question}</h2>
      {explanation ? <p>{explanation}</p> : null}
      {answer === undefined ? null : <p>Current answer · {answer}</p>}
      <RadioGroup.Root value={draft.choice} onValueChange={(choice) => onDraft({ ...draft, choice })}
        disabled={disabled} aria-labelledby={id}>
        {options.map((option) => (
          <label key={option.label} className="ui-question-option">
            <RadioGroup.Item className="ui-question-radio" value={"option:" + option.label}>
              <RadioGroup.Indicator className="ui-question-indicator" />
            </RadioGroup.Item>
            <span>
              <strong>{option.label}{option.inDraft ? <> <Badge>In this draft</Badge></> : null}</strong>
              {option.detail ? <span>{option.detail}</span> : null}
            </span>
          </label>
        ))}
        <label className="ui-question-option">
          <RadioGroup.Item className="ui-question-radio" value="custom">
            <RadioGroup.Indicator className="ui-question-indicator" />
          </RadioGroup.Item>
          Answer in your own words
        </label>
      </RadioGroup.Root>
      {custom ? (
        <Textarea aria-label="Your answer" value={draft.words}
          onChange={(event) => onDraft({ ...draft, words: event.currentTarget.value })}
          rows={3} readOnly={disabled} />
      ) : null}
      <div className="workspace-actions">
        <Button type="submit" variant="primary" disabled={disabled || value === undefined || value === ""}>
          {answer === undefined ? "Answer" : "Update answer"}
        </Button>
        {onSkip === undefined ? null : <Button variant="ghost" onClick={onSkip}>Skip for now</Button>}
      </div>
    </form>
  );
}
