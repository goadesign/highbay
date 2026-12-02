// checks-drawer.tsx renders the Checks drawer at the bottom of the Team rail:
// one line counting what the last evaluation of the design reported and the
// Skeptic's review notes, which opens on what each one says. A review note
// that needs the user's decision and that no decision settles offers, on a
// proposal, to be dismissed with a reason, which the page records
// (dismiss_skeptic_finding). The Flows view offers the same dismissal on the
// note it shows above the flows.

import React, { useEffect, useId, useRef, useState } from "react";
import { useUnsentDraft } from "./unsent";
import type { SkepticFindingItem, StudioDesignDiagnosticItem } from "../types";
import { Button } from "../components/shadcn";
import { addresses, decisionSettled } from "./decisions";
import { type StudioSubject, reviewNoteBlocks } from "./studio-model";
import { plural } from "./words";

// MAX_REASON is the longest reason the server records for a dismissal.
const MAX_REASON = 600;

// DIAGNOSTIC_WORDS names what each kind of evaluation report is about.
const DIAGNOSTIC_WORDS: Readonly<Record<StudioDesignDiagnosticItem["code"], string>> = {
  compile_error: "The design does not compile",
  unresolved_key: "A name the design uses is not declared",
  missing_c4_edge: "A call has no relationship on the diagram",
  option_mismatch: "An option's changes are not in the design",
  missing_doc_anchor: "A document names something the design does not have",
  missing_service_doc: "A service has no specification yet",
};

// ChecksDrawerProps gives the drawer the subject and what to do when the
// user dismisses a review note. onDismissFinding may return a promise: the
// drawer says the note is being dismissed until it settles, and says the
// reason when it is rejected.
export interface ChecksDrawerProps {
  subject: StudioSubject;
  onDismissFinding?: (finding: SkepticFindingItem, reason: string) => Promise<void> | void;
}

// ChecksDrawer renders the drawer, or nothing when there is nothing to
// report.
export function ChecksDrawer({ subject, onDismissFinding }: ChecksDrawerProps) {
  const { studio } = subject;
  const failed = studio.refresh_state === "failed";
  const counts: string[] = [];
  if (studio.diagnostics.length > 0) {
    counts.push(plural(studio.diagnostics.length, failed ? "error" : "issue", failed ? "errors" : "issues"));
  }
  if (studio.skeptic_findings.length > 0) {
    // The notes left to settle are those the drawer says await the user,
    // by themselves or through the Decision that settles them; the others
    // are settled, dismissed, or need nothing from the user.
    const open = studio.skeptic_findings.filter((finding) => noteAwaits(subject, finding)).length;
    counts.push(
      plural(studio.skeptic_findings.length, "review note", "review notes") +
        ", " +
        (open === 0 ? "none to settle" : open + " to settle")
    );
  }
  if (counts.length === 0) {
    return null;
  }
  return (
    <details className="studio-checks">
      <summary className="studio-checks-summary">Checks: {counts.join(" · ")}</summary>
      {studio.diagnostics.length > 0 && (
        <ul className="studio-check-list">
          {studio.diagnostics.map((diagnostic, index) => (
            <li key={index} className="studio-check" data-check="diagnostic">
              <strong>{DIAGNOSTIC_WORDS[diagnostic.code]}</strong>
              <span className="studio-change-detail">
                {(diagnostic.file === undefined ? "" : diagnostic.file + (diagnostic.line === undefined ? "" : ":" + diagnostic.line) + " — ") +
                  diagnostic.message}
              </span>
            </li>
          ))}
        </ul>
      )}
      {studio.skeptic_findings.length > 0 && (
        <ul className="studio-check-list">
          {studio.skeptic_findings.map((finding) => (
            <ReviewNote key={finding.id} subject={subject} finding={finding} onDismiss={onDismissFinding} />
          ))}
        </ul>
      )}
    </details>
  );
}

// ReviewNote shows one review note: what the Skeptic found, where it stands,
// and, while it awaits the user, a way to dismiss it with a reason.
function ReviewNote({
  subject,
  finding,
  onDismiss,
}: {
  subject: StudioSubject;
  finding: SkepticFindingItem;
  onDismiss?: (finding: SkepticFindingItem, reason: string) => Promise<void> | void;
}) {
  // The decision that addresses the note, and whether the user settled it.
  const linked = subject.studio.decisions.find((decision) => addresses(decision, finding));
  const settled = linked !== undefined && decisionSettled(subject.studio, linked.key);
  const awaiting = noteAwaits(subject, finding);
  // A note is dismissed on a proposal: what is agreed is not reopened.
  const dismissable = awaiting && subject.studio.subject_kind === "proposal";
  const where =
    finding.dismissed_reason !== undefined
      ? "Dismissed: " + finding.dismissed_reason
      : finding.status === "model_reviewed"
        ? "Noted by the Skeptic"
        : linked !== undefined
          ? (settled ? "Settled by the decision: " : "Awaiting the decision: ") + linked.prompt
          : awaiting
            ? "Needs your decision"
            : "Not needed for agreement";

  return (
    <li className="studio-check" data-check="review-note" data-finding-id={finding.id}>
      <strong>{finding.title}</strong>
      <span className="studio-change-detail">{finding.skeptic_view}</span>
      <span className="studio-check-state" data-awaiting={awaiting ? "true" : "false"}>
        {where}
        {finding.stale_target ? " · the design changed since the review" : ""}
      </span>
      {dismissable && <ReviewNoteDismissal finding={finding} onDismiss={onDismiss} />}
    </li>
  );
}

// noteAwaits reports whether a review note awaits the user. On a proposal
// it is the server's verdict, whether a Decision addresses the note or not:
// a note whose target changed since the review no longer does. An agreed
// change has no verdict; a note that landed after agreement awaits the
// next revision while nothing settled it.
function noteAwaits(subject: StudioSubject, finding: SkepticFindingItem): boolean {
  if (subject.studio.agreement !== undefined) {
    return reviewNoteBlocks(subject.studio, finding.id);
  }
  const linked = subject.studio.decisions.find((decision) => addresses(decision, finding));
  return (
    subject.studio.subject_kind !== "proposal" &&
    finding.status === "needs_decision" &&
    finding.dismissed_reason === undefined &&
    !finding.stale_target &&
    !(linked !== undefined && decisionSettled(subject.studio, linked.key))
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
  suggested,
}: {
  finding: SkepticFindingItem;
  onDismiss?: (finding: SkepticFindingItem, reason: string) => Promise<void> | void;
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
          className="studio-check-dismiss"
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
          className="studio-check-form"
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
            className="highbay-input studio-check-reason"
            rows={2}
            maxLength={MAX_REASON}
            value={reason}
            onChange={(event) => setReason(event.target.value)}
          />
          <span className="studio-change-actions">
            <Button
              className="studio-check-dismiss-send"
              type="submit"
              disabled={reason.trim() === "" || sending || onDismiss === undefined}
            >
              {sending ? "Dismissing…" : "Dismiss the note"}
            </Button>
            <Button variant="ghost" className="studio-check-keep" onClick={keep}>
              Keep it
            </Button>
          </span>
        </form>
      )}
    </>
  );
}
