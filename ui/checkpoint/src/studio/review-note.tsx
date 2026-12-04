// review-note.tsx shows one review note that awaits the user's decision by
// itself, as the "Needs your decision" panel opens it: what the Skeptic
// found and why it matters, what it is about, and the two ways to settle it.
// The user dismisses it with a reason, which the page records
// (dismiss_skeptic_finding), or hands it to the Architect, who settles it
// with a decision of the design. The open decision that addresses a note
// offers the same dismissal (ReviewNoteDismissal) under what the Skeptic
// found.

import React, { useEffect, useId, useRef, useState } from "react";
import type { SkepticFindingItem, StudioDecisionItem, StudioSnapshotResult } from "../types";
import { Badge, Button } from "../components/shadcn";
import { answerState } from "./decisions";
import { noteTarget } from "./note-target";
import { useUnsentDraft } from "./unsent";

// MAX_REASON is the longest reason the server records for a dismissal.
const MAX_REASON = 600;

// ReviewNoteLine shows one review note that awaits the user's decision: what
// the Skeptic found and why it matters, what it is about, and the two ways
// to settle it: dismiss it here with a reason, or have the Architect answer
// it with a decision of the design. A note on what an answered decision is
// about says so, and its dismissal opens with that answer as the reason.
export function ReviewNoteLine({
  note,
  studio,
  onDismiss,
  onDismissed,
  onAsk,
}: {
  note: SkepticFindingItem;
  // studio is the snapshot on screen: what the note is about, and the
  // revision it is asked about, are read from it.
  studio: StudioSnapshotResult;
  // onDismiss hands the page the note and the user's reason; without it the
  // note does not offer to be dismissed.
  onDismiss?: (finding: SkepticFindingItem, reason: string) => Promise<void> | void;
  // onDismissed runs once onDismiss took the dismissal.
  onDismissed?: () => void;
  // onAsk hands the Architect words about the change on screen; without it
  // the note does not offer to ask.
  onAsk?: (text: string) => Promise<void> | void;
}) {
  const about = noteTarget(studio, note.target_key)?.words;
  const answered = answeredOn(studio, note.target_key);
  const revision = studio.request_revision;
  // asked is where handing the note to the Architect stands, on the
  // revision it was handed on: a new revision with the note still open
  // offers to ask again.
  const [handed, setAsked] = useState<
    (({ state: "sending" | "sent" } | { state: "failed"; why: string }) & { revision: string | undefined }) | undefined
  >(undefined);
  const asked = handed?.revision === revision ? handed : undefined;
  const ask = () => {
    if (onAsk === undefined || asked?.state === "sending" || asked?.state === "sent") {
      return;
    }
    setAsked({ state: "sending", revision });
    void (async () => {
      try {
        await onAsk("Please settle this review note with a decision of the design: " + note.title + ". " + note.skeptic_view);
        setAsked({ state: "sent", revision });
      } catch (problem) {
        setAsked({ state: "failed", why: problem instanceof Error ? problem.message : String(problem), revision });
      }
    })();
  };
  return (
    <div className="studio-decision" data-review-note={note.id} data-open="true">
      <Badge variant="warning">Review note</Badge>
      <span className="studio-decision-prompt">{note.title}</span>
      {about !== undefined && <span className="studio-decision-detail studio-review-note-about">About {about}.</span>}
      <span className="studio-decision-detail">{note.skeptic_view}</span>
      {answered === undefined ? (
        <span className="studio-decision-detail studio-review-note-settle">
          Dismiss it if it does not apply, or ask the Architect to settle it with a decision of the design.
        </span>
      ) : (
        <span className="studio-decision-detail studio-review-note-settle">
          You answered the Decision “{answered.prompt}” on it: {answered.answer}. If that answer settles the note,
          dismiss it with that reason; otherwise ask the Architect to settle it with a decision of the design.
        </span>
      )}
      <span className="studio-change-actions">
        <ReviewNoteDismissal
          finding={note}
          onDismiss={onDismiss}
          onDismissed={onDismissed}
          suggested={answered === undefined ? undefined : "Settled by the answer to “" + answered.prompt + "”: " + answered.answer}
        />
        {onAsk !== undefined && (
          <Button
            className="studio-review-note-ask"
            aria-disabled={asked?.state === "sending" || asked?.state === "sent"}
            onClick={ask}
          >
            {asked?.state === "sent" ? "Sent to the Architect" : "Ask the Architect"}
          </Button>
        )}
      </span>
      <span className="highbay-visually-hidden" role="status">
        {asked?.state === "sent" ? "Sent to the Architect." : ""}
      </span>
      {asked?.state === "failed" && (
        <span className="studio-change-error" role="alert">
          That did not go through: {asked.why}
        </span>
      )}
    </div>
  );
}

// ReviewNoteDismissal offers to dismiss a review note that awaits the user
// on a proposal: a button that opens a reason, then hands the page the note
// and the reason. Where onDismiss is missing, nothing is offered. An open
// dismissal keeps its reason, counted as unsent words, even while the page
// takes none (while what the Studio shows may be stale). A rejected
// dismissal says why and keeps the reason. Opening the reason moves the
// keyboard to it; Escape or "Keep it" closes it and gives the keyboard back
// to "Dismiss with reason".
export function ReviewNoteDismissal({
  finding,
  onDismiss,
  onDismissed,
  suggested,
}: {
  finding: SkepticFindingItem;
  onDismiss?: (finding: SkepticFindingItem, reason: string) => Promise<void> | void;
  // onDismissed runs once onDismiss took the dismissal.
  onDismissed?: () => void;
  // suggested is the reason the field opens with, for the user to send or
  // edit; it opens empty without one.
  suggested?: string;
}) {
  const reasonId = useId();
  const [dismissing, setDismissing] = useState(false);
  const [reason, setReason] = useState("");
  const [sending, setSending] = useState(false);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  useUnsentDraft("Reason to dismiss a review note", dismissing ? reason : "");
  const field = useRef<HTMLTextAreaElement>(null);
  const opener = useRef<HTMLButtonElement>(null);
  // returning is true once the user closed the reason, until the keyboard
  // is back on the button that opened it.
  const returning = useRef(false);
  useEffect(() => {
    if (dismissing) {
      field.current?.focus();
    } else if (returning.current) {
      returning.current = false;
      opener.current?.focus();
    }
  }, [dismissing]);
  // keep closes the reason without dismissing the note.
  const keep = () => {
    returning.current = true;
    setDismissing(false);
  };

  // dismiss hands the page the note and the reason.
  const dismiss = async () => {
    if (onDismiss === undefined) {
      return;
    }
    setSending(true);
    setFailure(undefined);
    try {
      await onDismiss(finding, reason.trim());
      setDismissing(false);
      onDismissed?.();
    } catch (problem) {
      setFailure(problem instanceof Error ? problem.message : String(problem));
    } finally {
      setSending(false);
    }
  };

  return (
    <>
      {failure !== undefined && (
        <span className="studio-change-error" role="alert">
          The note was not dismissed: {failure}
        </span>
      )}
      {!dismissing && onDismiss !== undefined && (
        <Button
          ref={opener}
          className="studio-note-dismiss"
          onClick={() => {
            if (reason === "" && suggested !== undefined) {
              setReason(suggested.slice(0, MAX_REASON));
            }
            setDismissing(true);
          }}
        >
          Dismiss with reason
        </Button>
      )}
      {dismissing && (
        <form
          className="studio-note-dismiss-form"
          onKeyDown={(event) => {
            if (event.key === "Escape") {
              event.stopPropagation();
              keep();
            }
          }}
          onSubmit={(event) => {
            event.preventDefault();
            if (reason.trim() !== "") {
              void dismiss();
            }
          }}
        >
          <label htmlFor={reasonId}>Why does this note not need a decision?</label>
          <textarea
            ref={field}
            id={reasonId}
            className="highbay-input studio-note-reason"
            rows={2}
            maxLength={MAX_REASON}
            value={reason}
            onChange={(event) => setReason(event.target.value)}
          />
          <span className="studio-change-actions">
            <Button
              className="studio-note-dismiss-send"
              type="submit"
              disabled={reason.trim() === "" || sending || onDismiss === undefined}
            >
              {sending ? "Dismissing…" : "Dismiss the note"}
            </Button>
            <Button variant="ghost" className="studio-note-keep" onClick={keep}>
              Keep it
            </Button>
          </span>
        </form>
      )}
    </>
  );
}

// answeredOn returns the answered decision on what a review note is about:
// the decision its target key names, or one on the step it names in that
// step's flow, whose own answer the server holds as confirmed. That answer
// may already settle the note.
function answeredOn(studio: StudioSnapshotResult, key: string): { prompt: string; answer: string } | undefined {
  const target = noteTarget(studio, key);
  const on = (decision: StudioDecisionItem) =>
    (target?.decision !== undefined && decision.key === target.decision.key && decision.flow_key === target.decision.flowKey) ||
    (target?.step !== undefined && decision.step_key === target.step.key && decision.flow_key === target.step.flowKey);
  for (const decision of studio.decisions.filter(on)) {
    const state = answerState(studio, decision.key);
    if (state?.status === "confirmed") {
      return { prompt: decision.prompt, answer: state.answer };
    }
  }
  return undefined;
}
