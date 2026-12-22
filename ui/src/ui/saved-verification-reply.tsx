// Build and Evidence use the same read-only recovery controls for a failed check.
import React, { useId, useLayoutEffect, useRef, useState } from "react";
import type { VerificationReplyContent } from "../domain/verification-reply-drafts";
import { Button, LinkButton, Textarea } from "./primitives";

// SavedVerificationReply recovers the original words and files. It removes
// the displayed draft only on confirmation and keeps it visible on a conflict.
// It consumes the caller's focus request once, after the previous view leaves.
export function SavedVerificationReply({
  draft, assignmentUnavailable, focusOnOpen, saveError, onClose, onDiscard, onDiscarded, onOpenProjectChannel,
}: {
  draft: VerificationReplyContent;
  assignmentUnavailable: boolean;
  focusOnOpen: React.RefObject<boolean>;
  saveError?: string;
  onClose: () => void;
  onDiscard: () => Promise<boolean>;
  onDiscarded: (returnFocus: boolean) => void;
  onOpenProjectChannel?: (opener: HTMLButtonElement) => void;
}) {
  const [busy, setBusy] = useState(false);
  const [confirmDiscard, setConfirmDiscard] = useState(false);
  const [error, setError] = useState<string>();
  const reader = useRef<HTMLDivElement>(null);
  const close = useRef<HTMLButtonElement>(null);
  const discard = useRef<HTMLButtonElement>(null);
  const assignmentNotice = useId();

  useLayoutEffect(() => {
    if (focusOnOpen.current && document.activeElement === document.body) close.current?.focus({ preventScroll: true });
    focusOnOpen.current = false;
  }, [focusOnOpen]);

  async function discardDraft() {
    if (!confirmDiscard) {
      setConfirmDiscard(true);
      setError(undefined);
      return;
    }
    const focused = reader.current?.contains(document.activeElement) === true;
    setBusy(true);
    try {
      if (await onDiscard()) {
        onDiscarded(reader.current?.contains(document.activeElement) === true ||
          focused && document.activeElement === document.body);
      } else {
        setError("Another tab changed this reply. Copy any words or download files you want to keep, then reload this page to open the newer draft.");
      }
    } catch {
      setError("This browser couldn’t discard the saved reply.");
    } finally {
      setConfirmDiscard(false);
      setBusy(false);
      if (focused && document.activeElement === document.body) {
        window.requestAnimationFrame(() => {
          if (document.activeElement === document.body) discard.current?.focus({ preventScroll: true });
        });
      }
    }
  }

  return (
    <div className="verification-reply" ref={reader}>
      <div className="workspace-actions">
        <Button ref={close} type="button" variant="ghost" disabled={busy} aria-expanded onClick={onClose}
          aria-describedby={assignmentUnavailable ? assignmentNotice : undefined}>
          Close saved reply
        </Button>
      </div>
      <p>Saved reply to {draft.recipientLabel}</p>
      {assignmentUnavailable ? <p id={assignmentNotice} role="status">The original Builder assignment is no longer available.</p> : null}
      {draft.delivery === "unknown" ? (
        <div>
          <p role="status">Highbay couldn’t confirm whether this reply was sent.</p>
          {onOpenProjectChannel === undefined ? null : (
            <LinkButton variant="text" onClick={(event) => onOpenProjectChannel(event.currentTarget)}>
              Open Project channel
            </LinkButton>
          )}
        </div>
      ) : null}
      {draft.words === "" ? null : <Textarea readOnly rows={3} aria-label="Saved reply words" value={draft.words} />}
      {draft.files.length === 0 ? null : (
        <ul className="brief-files" aria-label="Saved reply files">
          {draft.files.map((file, index) => (
            <li key={`${index}:${file.name}`}>
              <LinkButton variant="text" onClick={() => downloadReplyFile(file)}>Download {file.name}</LinkButton>
            </li>
          ))}
        </ul>
      )}
      {confirmDiscard ? <p role="status">Discard this reply’s saved words and files?</p> : null}
      <div className="workspace-actions">
        <Button ref={discard} type="button" variant="ghost" disabled={busy} onClick={() => void discardDraft()}>
          {confirmDiscard ? "Discard saved reply" : "Discard draft"}
        </Button>
        {confirmDiscard ? (
          <Button type="button" variant="ghost" disabled={busy} onClick={() => {
            setConfirmDiscard(false);
            discard.current?.focus({ preventScroll: true });
          }}>Keep draft</Button>
        ) : null}
      </div>
      {error === undefined && saveError === undefined ? null : (
        <p role="alert" className="workspace-error">{error ?? saveError}</p>
      )}
    </div>
  );
}

// downloadReplyFile gives the person the same local file they attached.
function downloadReplyFile(file: File) {
  const url = URL.createObjectURL(file);
  const link = document.createElement("a");
  link.href = url;
  link.download = file.name;
  link.click();
  window.setTimeout(() => URL.revokeObjectURL(url), 0);
}
