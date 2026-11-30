// decision-panel.tsx shows one decision of the design and lets the user
// answer it. It shows the question, why the Architect asks and what the
// Skeptic found when a review note raised it, then the options with what
// each one changes in the system, and room for an answer of the user's own.
// Once answered it shows the answer, with a way to change it.

import React, { useId, useState } from "react";
import type { StudioDecisionItem, StudioSnapshotResult } from "../types";
import { Badge, Button } from "../components/shadcn";
import { answerState, deltaText } from "./decisions";

// DecisionPanelProps gives the panel the decision, the snapshot it belongs
// to, and what to do with an answer.
export interface DecisionPanelProps {
  decision: StudioDecisionItem;
  studio: StudioSnapshotResult;
  // onAnswer receives the option's label, or the user's own words.
  onAnswer?: (decision: StudioDecisionItem, answer: string) => void;
}

// DecisionPanel renders one decision.
export function DecisionPanel({ decision, studio, onAnswer }: DecisionPanelProps) {
  const name = useId();
  const state = answerState(studio, decision.key);
  const settled = state?.status === "confirmed";
  const [changing, setChanging] = useState(false);
  // The user picks one option, or their own words in place of any.
  const [choice, setChoice] = useState<string | undefined>(undefined);
  const [ownChosen, setOwnChosen] = useState(false);
  const [own, setOwn] = useState("");
  // sent is the answer handed to the page, until the server shows it.
  const [sent, setSent] = useState<string | undefined>(undefined);
  const waiting = sent !== undefined && state?.answer !== sent;
  const note = studio.skeptic_findings.find((finding) => finding.id === decision.addresses_finding_id);
  const answer = ownChosen ? own.trim() : choice ?? "";
  const asking = !settled || changing;

  return (
    <div className="studio-decision" data-decision-key={decision.key} data-open={settled ? "false" : "true"}>
      <Badge variant={settled ? "success" : "warning"}>{settled ? "Decided" : "Decision needed"}</Badge>
      <span className="studio-decision-prompt">{decision.prompt}</span>
      {decision.architect_view !== undefined && (
        <p className="studio-decision-view">
          <strong>Architect:</strong> {decision.architect_view}
        </p>
      )}
      {note !== undefined && (
        <p className="studio-decision-view">
          <strong>Skeptic:</strong> {note.skeptic_view}
        </p>
      )}
      {state !== undefined && !settled && <p className="studio-decision-status">{statusText(state.status)}</p>}
      {waiting ? (
        <p className="studio-decision-status" role="status">
          Sending your answer: {sent}
        </p>
      ) : asking ? (
        <form
          className="studio-decision-form"
          onSubmit={(event) => {
            event.preventDefault();
            if (answer !== "") {
              setSent(answer);
              setChanging(false);
              onAnswer?.(decision, answer);
            }
          }}
        >
          <fieldset className="studio-decision-options" disabled={state?.status === "pending_architect"}>
            <legend className="highbay-visually-hidden">{decision.prompt}</legend>
            {decision.options.map((option) => (
              <label key={option.label} className="studio-decision-option">
                <input
                  type="radio"
                  name={name}
                  value={option.label}
                  checked={!ownChosen && choice === option.label}
                  onChange={() => {
                    setChoice(option.label);
                    setOwnChosen(false);
                  }}
                />
                <span className="studio-decision-option-text">
                  <span className="studio-decision-option-label">
                    {option.label}
                    {option.draft && (
                      <Badge variant="outline" title="The Architect has not drawn this option into the design yet.">
                        Not drawn yet
                      </Badge>
                    )}
                  </span>
                  {option.summary !== undefined && <span className="studio-decision-option-summary">{option.summary}</span>}
                  <span className="studio-decision-option-changes">
                    {option.deltas.length === 0
                      ? option.no_structural_change
                        ? "Changes nothing in the structure of the system."
                        : null
                      : option.deltas.map((delta) => deltaText(delta)).join(" · ")}
                  </span>
                </span>
              </label>
            ))}
            <label className="studio-decision-option">
              <input type="radio" name={name} checked={ownChosen} onChange={() => setOwnChosen(true)} />
              <span className="studio-decision-option-text">
                <span className="studio-decision-option-label">Something else</span>
                <input
                  className="highbay-input studio-decision-own"
                  type="text"
                  value={own}
                  aria-label="Your own answer"
                  placeholder="Say what you want instead"
                  onFocus={() => setOwnChosen(true)}
                  onChange={(event) => setOwn(event.target.value)}
                />
              </span>
            </label>
          </fieldset>
          <div className="studio-decision-actions">
            <Button className="studio-decision-answer-button" type="submit" disabled={answer === ""}>
              {settled ? "Change the answer" : "Answer"}
            </Button>
            {settled && (
              <Button variant="ghost" onClick={() => setChanging(false)}>
                Keep the current answer
              </Button>
            )}
          </div>
        </form>
      ) : (
        <p className="studio-decision-answer">
          <span>{state?.answer}</span>
          <Button className="studio-decision-change" variant="ghost" onClick={() => setChanging(true)}>
            Change
          </Button>
        </p>
      )}
    </div>
  );
}

// statusText says where an answer that is not settled stands.
function statusText(status: "draft" | "pending_architect" | "options_updated" | "superseded" | "confirmed"): string {
  switch (status) {
    case "draft":
      return "Your answer is saved and not confirmed yet.";
    case "pending_architect":
      return "The Architect is updating the design for your answer.";
    case "options_updated":
      return "The options changed since you answered. Choose again.";
    case "superseded":
      return "Another decision replaced this one.";
    case "confirmed":
      return "";
  }
}
