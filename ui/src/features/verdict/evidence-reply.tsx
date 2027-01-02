// Evidence opens a saved failed-check reply from browser storage on request.
import React, { useCallback, useRef, useState } from "react";
import {
  discardVerificationReplyDraft, readVerificationReplyDraft, type VerificationReplyDraft,
} from "../../domain/verification-reply-drafts";
import { Button, DiscardedNotice, SavedVerificationReply, useDiscardUndo } from "../../ui";

// EvidenceReply reads and recovers a draft beside its original diagnostic.
export function EvidenceReply({ storageKey, available, onAvailabilityChange, checkLine }: {
  storageKey: string;
  available: boolean;
  onAvailabilityChange: (available: boolean) => void;
  checkLine: () => HTMLParagraphElement | null;
}) {
  const [draft, setDraft] = useState<VerificationReplyDraft>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const trigger = useRef<HTMLButtonElement>(null);
  const restoreControl = useCallback(() => trigger.current, []);
  const focusOnOpen = useRef(false);
  const undo = useDiscardUndo(storageKey);

  async function openDraft() {
    const focused = document.activeElement === trigger.current;
    setBusy(true);
    setError(undefined);
    undo.withdraw();
    try {
      const saved = await readVerificationReplyDraft(storageKey);
      if (saved === undefined) {
        if (document.activeElement === trigger.current || focused && document.activeElement === document.body) {
          checkLine()?.focus({ preventScroll: true });
        }
        onAvailabilityChange(false);
      } else {
        focusOnOpen.current = focused;
        setDraft(saved);
      }
    } catch {
      setError("This browser couldn’t open the saved reply.");
    } finally {
      setBusy(false);
    }
  }

  if (draft !== undefined) {
    return <SavedVerificationReply draft={draft} assignmentUnavailable={false} focusOnOpen={focusOnOpen}
      storageKey={storageKey} undo={undo} restoreControl={restoreControl}
      discarding={busy} onDiscardingChange={setBusy}
      onClose={() => {
        setDraft(undefined);
        window.requestAnimationFrame(() => trigger.current?.focus({ preventScroll: true }));
      }}
      onDiscard={() => discardVerificationReplyDraft(storageKey, draft.revision)}
      onDiscarded={() => { setDraft(undefined); onAvailabilityChange(false); }}
      onStored={() => onAvailabilityChange(true)} />;
  }

  if (!available && undo.slot === undefined) return null;
  return (
    <div className="verification-reply">
      {available ? <div className="workspace-actions">
        <Button ref={trigger} type="button" variant="ghost" disabled={busy} busy={undo.restoring}
          aria-expanded={false} onClick={() => void openDraft()}>
          Open saved reply
        </Button>
      </div> : null}
      <DiscardedNotice undo={undo} />
      {error === undefined ? null : <p role="alert" className="workspace-error">{error}</p>}
    </div>
  );
}
