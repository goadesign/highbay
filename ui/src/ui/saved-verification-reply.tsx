// Build and Evidence use the same read-only recovery controls for a failed check.
import React, { useId, useLayoutEffect, useRef, useState } from "react";
import { writeVerificationReplyDraft, type VerificationReplyContent, type VerificationReplyDraft } from "../domain/verification-reply-drafts";
import { DiscardButton, DraftFileDownloads, type DiscardedDraft, type DiscardUndo } from "./discarded-draft";
import { Button, LinkButton, Textarea } from "./primitives";

// SavedVerificationReply recovers the original words and files. It removes
// the displayed draft after retaining its file bytes and keeps it visible on a conflict.
// It consumes the caller's focus request once, after the previous view leaves.
export function SavedVerificationReply({
  draft, storageKey, undo, restoreControl, assignmentUnavailable, focusOnOpen, saveError,
  onClose, discarding, onDiscardingChange, onDiscard, onDiscarded, onStored, onOpenProjectChannel,
}: {
  draft: VerificationReplyContent;
  storageKey: string;
  undo: DiscardUndo;
  restoreControl: () => HTMLElement | null;
  assignmentUnavailable: boolean;
  focusOnOpen: React.RefObject<boolean>;
  saveError?: string;
  onClose: () => void;
  discarding: boolean;
  onDiscardingChange: (discarding: boolean) => void;
  onDiscard: () => Promise<boolean>;
  onDiscarded: () => void;
  onStored: (saved: VerificationReplyDraft) => void;
  onOpenProjectChannel?: (opener: HTMLButtonElement) => void;
}) {
  const [error, setError] = useState<string>();
  const close = useRef<HTMLButtonElement>(null);
  const assignmentNotice = useId();

  useLayoutEffect(() => {
    if (focusOnOpen.current && document.activeElement === document.body) close.current?.focus({ preventScroll: true });
    focusOnOpen.current = false;
  }, [focusOnOpen]);

  async function discardDraft(): Promise<DiscardedDraft | undefined> {
    onDiscardingChange(true);
    setError(undefined);
    try {
      // Read the bytes while IndexedDB still owns the original file backing.
      const files = await Promise.all(draft.files.map(async (file) => new File([await file.arrayBuffer()], file.name, {
        type: file.type, lastModified: file.lastModified,
      })));
      const discarded = { ...draft, files };
      if (!await onDiscard()) {
        setError("Another tab changed this reply. Copy any words or download files you want to keep, then reload this page to open the newer draft.");
        return undefined;
      }
      onDiscarded();
      return {
        slot: storageKey, name: "Saved reply", words: discarded.words, files,
        control: restoreControl,
        restore: async () => {
          const result = await writeVerificationReplyDraft(storageKey, undefined, discarded);
          if (result.current !== undefined) onStored(result.current);
          if (!result.written) return "newer";
          return "restored";
        },
      };
    } catch {
      setError("This browser couldn’t discard the saved reply.");
    } finally {
      onDiscardingChange(false);
    }
  }

  return (
    <div className="verification-reply">
      <div className="workspace-actions">
        <Button ref={close} type="button" variant="ghost" disabled={discarding} aria-expanded onClick={onClose}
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
      <DraftFileDownloads files={draft.files} label="Saved reply files" />
      <div className="workspace-actions">
        <DiscardButton undo={undo} discard={discardDraft} />
      </div>
      {error === undefined && saveError === undefined ? null : (
        <p role="alert" className="workspace-error">{error ?? saveError}</p>
      )}
    </div>
  );
}
