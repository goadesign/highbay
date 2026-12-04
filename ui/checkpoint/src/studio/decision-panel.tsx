// decision-panel.tsx shows one decision of the design and lets the user
// answer it. It shows the question, why the Architect asks and what the
// Skeptic found when a review note raised it, then the options with what
// each one changes in the system, and room for an answer of the user's own.
// It shows the answer the server holds and where that answer stands. A
// settled decision offers to change its answer; an answer that something
// replaced without settling the decision is offered again, ready to confirm.
//
// The review note the decision addresses is shown here and nowhere else:
// under what the Skeptic found, the decision says where the note stands
// (dismissed and why, or the design changed since the review), and, on a
// proposal while the note keeps it from being agreed to, offers to dismiss
// the note with a reason. Dismissing it leaves the decision on screen: the
// decision is still open.
//
// The form mirrors the answer the server holds until the user picks or types
// something; from then on it keeps what the user entered, whatever the
// server sends, until that answer is taken.
//
// Pointing at an option, or moving the keyboard to it, asks the page to
// preview its changes on the system's diagram until the pointer and the
// keyboard have both left it; "Show on the diagram" asks it to keep the
// preview and show the diagram. Once the decision no longer takes an answer
// (it is settled, or the answer is being sent) the page is told to drop
// any preview of it.

import React, { useEffect, useId, useRef, useState } from "react";
import type {
  DecisionAnswerStateItem,
  SkepticFindingItem,
  StudioDecisionItem,
  StudioDecisionOptionItem,
  StudioSnapshotResult,
} from "../types";
import { Badge, Button } from "../components/shadcn";
import { MARK_TONES, MARK_WORDS, markOf } from "./change-marks";
import { type Picked, addresses, answerState, decisionSettled, deltaText, pickedFrom, replacedBy } from "./decisions";
import { linkedNoteDismissable, linkedNoteState } from "./needs-you-model";
import { optionPreview } from "./option-preview";
import { ReviewNoteDismissal } from "./review-note";
import { useUnsentDraft } from "./unsent";

// DecisionPanelProps gives the panel the decision, the snapshot it belongs
// to, and what to do with an answer.
export interface DecisionPanelProps {
  decision: StudioDecisionItem;
  studio: StudioSnapshotResult;
  // onAnswer receives the option's label, or the user's own words. When it
  // returns a promise the panel shows the answer as being sent until the
  // promise settles: a page resolves it once the server took the answer and
  // the page holds the snapshot that shows it, and rejects it with the
  // reason when the server refused or could not be reached. The panel then
  // says the reason and keeps what the user entered.
  onAnswer?: (decision: StudioDecisionItem, answer: string) => Promise<void> | void;
  // onAnswered runs once onAnswer took the answer: the panel that shows the
  // decision moves on to what is left.
  onAnswered?: () => void;
  // onPreview receives the option whose changes to preview, null when the
  // user leaves it, and hold true when the user asks to keep the preview.
  onPreview?: (decision: StudioDecisionItem, option: StudioDecisionOptionItem | null, hold: boolean) => void;
  // onRelease receives the decision when it stops taking an answer here:
  // the page drops any preview of its options, held or not.
  onRelease?: (decision: StudioDecisionItem) => void;
  // onDismissFinding receives the review note the decision addresses and the
  // user's reason to dismiss it; see ReviewNoteDismissal for what the
  // promise it may return means. Without it the note offers no dismissal.
  onDismissFinding?: (finding: SkepticFindingItem, reason: string) => Promise<void> | void;
  // step names the step of the flow on screen the decision is about, and
  // shows it when the user asks; undefined when the decision names no step
  // the flow draws.
  step?: { name: string; onShow: () => void };
}

// DecisionPanel renders one decision.
export function DecisionPanel({
  decision,
  studio,
  onAnswer,
  onAnswered,
  onPreview,
  onRelease,
  onDismissFinding,
  step,
}: DecisionPanelProps) {
  const name = useId();
  const state = answerState(studio, decision.key);
  const settled = decisionSettled(studio, decision.key);
  // changeMark is what the change on screen does to the decision, if anything.
  const changeMark = markOf(studio, "decision", decision.key, decision.flow_key);
  const [changing, setChanging] = useState(false);
  // edited is what the user picked or typed since the form last showed the
  // server's answer; it is undefined while the form shows that answer.
  const [edited, setEdited] = useState<Picked | undefined>(undefined);
  // sending is the answer handed to the page, until the page says whether
  // the server took it.
  const [sending, setSending] = useState<string | undefined>(undefined);
  // failure is why the last answer was not taken.
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const picked = edited ?? pickedFrom(decision, state?.answer);
  const answer = picked.own ? picked.words.trim() : picked.choice ?? "";
  const note = studio.skeptic_findings.find((finding) => addresses(decision, finding));
  // noteWords says where that note stands, "" while it stands as the
  // Skeptic wrote it.
  const noteWords = note === undefined ? "" : linkedNoteState(note);
  const asking = !settled || changing;
  // An answer picked or written here and not taken by the server yet.
  useUnsentDraft("Answer to “" + decision.prompt + "”", asking && edited !== undefined ? answer : "");
  // A decision that takes no answer here previews nothing.
  const answering = asking && sending === undefined;
  useEffect(() => {
    if (!answering) {
      onRelease?.(decision);
    }
  }, [answering, decision, onRelease]);
  // An answer given before the options changed, or replaced since without
  // settling the decision, has to be given again, even when it is the same.
  const reanswering =
    state === undefined || state.status === "options_updated" || (state.status === "superseded" && !settled);
  // What replaced the answer, when something did.
  const replaced = state?.status === "superseded" ? replacedBy(studio, state) : undefined;

  // send hands the answer to the page and waits for what the page says.
  // Without a handler (while what the Studio shows may be stale) it sends
  // nothing and keeps the user's words.
  const send = async () => {
    if (onAnswer === undefined) {
      return;
    }
    setSending(answer);
    setFailure(undefined);
    try {
      await onAnswer(decision, answer);
      setEdited(undefined);
      setChanging(false);
      onAnswered?.();
    } catch (problem) {
      setFailure(problem instanceof Error ? problem.message : String(problem));
    } finally {
      setSending(undefined);
    }
  };

  // panel is the decision's own element. Dismissing the note it addresses
  // takes the dismissal's controls away, and the keyboard with them: once
  // the page has drawn that, the keyboard goes to the decision, unless the
  // user has moved it elsewhere in the meantime.
  const panel = useRef<HTMLDivElement>(null);
  const keepKeyboard = () => {
    requestAnimationFrame(() => {
      if (document.activeElement === null || document.activeElement === document.body) {
        panel.current?.focus();
      }
    });
  };

  return (
    <div
      ref={panel}
      className="studio-decision"
      data-decision-key={decision.key}
      data-open={settled ? "false" : "true"}
      tabIndex={-1}
    >
      {/* The question and what it rests on, which a wide panel lays out
          beside the answer; otherwise the panel reads as one column. */}
      <div className="studio-decision-context">
        <Badge variant={settled ? "success" : "warning"}>{settled ? "Decided" : "Decision needed"}</Badge>
        {changeMark !== undefined && (
          <Badge variant={MARK_TONES[changeMark]} data-mark="change" title="What this change does to the decision.">
            {MARK_WORDS[changeMark]}
          </Badge>
        )}
        <span className="studio-decision-prompt">{decision.prompt}</span>
        {step !== undefined && (
          <p className="studio-decision-step">
            About the step “{step.name}”.{" "}
            <Button className="studio-decision-show-step" onClick={step.onShow}>
              Show the step
            </Button>
          </p>
        )}
        {decision.architect_view !== undefined && (
          <p className="studio-decision-view">
            <strong>Architect:</strong> {decision.architect_view}
          </p>
        )}
        {note !== undefined && (
          <>
            <p className="studio-decision-view">
              <strong>Skeptic:</strong> {note.skeptic_view}
            </p>
            {noteWords !== "" && <p className="studio-decision-note-state">{noteWords}</p>}
            {onDismissFinding !== undefined && linkedNoteDismissable(studio, note) && (
              <div className="studio-decision-note-dismiss">
                <ReviewNoteDismissal finding={note} onDismiss={onDismissFinding} onDismissed={keepKeyboard} />
              </div>
            )}
          </>
        )}
        {state !== undefined && !settled && (
          <p className="studio-decision-status">
            Your answer: <span className="studio-decision-held">{state.answer}</span>. {statusText(state.status)}
          </p>
        )}
        {replaced !== undefined && (
          <p className="studio-decision-status studio-decision-replaced">Replaced by: {replaced}</p>
        )}
        {failure !== undefined && (
          <p className="studio-decision-failure" role="alert">
            Your answer was not taken: {failure}
          </p>
        )}
      </div>
      {sending !== undefined ? (
        <p className="studio-decision-status studio-decision-sending" role="status">
          Sending your answer: {sending}
        </p>
      ) : asking ? (
        <form
          className="studio-decision-form"
          onSubmit={(event) => {
            event.preventDefault();
            if (answer !== "") {
              void send();
            }
          }}
        >
          <fieldset className="studio-decision-options" disabled={state?.status === "pending_architect"}>
            <legend className="highbay-visually-hidden">{decision.prompt}</legend>
            {decision.options.map((option) => (
              <div
                key={option.label}
                className="studio-decision-choice"
                data-option={option.label}
                onMouseEnter={() => onPreview?.(decision, option, false)}
                // The preview lasts while the keyboard is still on the option.
                onMouseLeave={(event) => {
                  if (!event.currentTarget.contains(document.activeElement)) {
                    onPreview?.(decision, null, false);
                  }
                }}
              >
                <label className="studio-decision-option">
                  <input
                    type="radio"
                    name={name}
                    value={option.label}
                    checked={!picked.own && picked.choice === option.label}
                    onChange={() => setEdited({ ...picked, choice: option.label, own: false })}
                    onFocus={() => onPreview?.(decision, option, false)}
                    // ...and while the pointer is still on it.
                    onBlur={(event) => {
                      if (!event.currentTarget.closest(".studio-decision-choice")?.matches(":hover")) {
                        onPreview?.(decision, null, false);
                      }
                    }}
                  />
                  <span className="studio-decision-option-text">
                    <span className="studio-decision-option-label">
                      {option.label}
                      {option.draft && (
                        <Badge variant="outline" title="The Architect has not added this option's changes to the design yet.">
                          Not in the design yet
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
                {onPreview !== undefined && drawsOnDiagram(studio, option) && (
                  <Button
                    className="studio-decision-show"
                    variant="secondary"
                    aria-label={"Show on the diagram: " + option.label}
                    onClick={() => onPreview(decision, option, true)}
                  >
                    Show on the diagram
                  </Button>
                )}
              </div>
            ))}
            <label className="studio-decision-option">
              <input type="radio" name={name} checked={picked.own} onChange={() => setEdited({ ...picked, own: true })} />
              <span className="studio-decision-option-text">
                <span className="studio-decision-option-label">Something else</span>
                <input
                  className="highbay-input studio-decision-own"
                  type="text"
                  value={picked.words}
                  aria-label="Your own answer"
                  placeholder="Say what you want instead"
                  onFocus={() => setEdited({ ...picked, own: true })}
                  onChange={(event) => setEdited({ ...picked, own: true, words: event.target.value })}
                />
              </span>
            </label>
          </fieldset>
          <div className="studio-decision-actions">
            <Button
              className="studio-decision-answer-button"
              type="submit"
              // Nothing to send while the form is empty, while the Architect
              // works on the answer, while the form still shows the answer
              // the server holds, or while the page takes no answer.
              disabled={
                onAnswer === undefined ||
                answer === "" ||
                state?.status === "pending_architect" ||
                (edited === undefined && !reanswering)
              }
            >
              {state === undefined || reanswering ? "Answer" : "Change the answer"}
            </Button>
            {settled && (
              <Button
                variant="ghost"
                onClick={() => {
                  setEdited(undefined);
                  setChanging(false);
                }}
              >
                Keep the current answer
              </Button>
            )}
          </div>
        </form>
      ) : (
        <p className="studio-decision-answer">
          <span>{state?.answer}</span>
          <Button
            className="studio-decision-change"
            variant="ghost"
            disabled={onAnswer === undefined}
            onClick={() => setChanging(true)}
          >
            Change
          </Button>
        </p>
      )}
    </div>
  );
}

// drawsOnDiagram reports whether the system's diagram has something to show
// for the option: a service or call it adds, or one it changes or removes.
function drawsOnDiagram(studio: StudioSnapshotResult, option: StudioDecisionOptionItem): boolean {
  if (option.deltas.length === 0) {
    return false;
  }
  const preview = optionPreview(studio, option.deltas);
  return (
    preview.proposed.elements.length + preview.proposed.relationships.length + Object.keys(preview.diffMarks).length > 0
  );
}

// statusText says where the answer of a decision that is not settled stands.
function statusText(status: DecisionAnswerStateItem["status"]): string {
  switch (status) {
    case "draft":
      return "It is saved and not confirmed yet.";
    case "pending_architect":
      return "The Architect is updating the design for it.";
    case "options_updated":
      return "The options changed since you answered. Choose again.";
    case "superseded":
      return "The design changed since you answered. Confirm it or choose again.";
    case "confirmed":
      return "";
  }
}
