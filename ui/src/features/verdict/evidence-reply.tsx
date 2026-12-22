// Evidence opens a saved failed-check reply from browser storage on request.
import React, { useRef, useState } from "react";
import {
  discardVerificationReplyDraft, readVerificationReplyDraft, type VerificationReplyDraft,
} from "../../domain/verification-reply-drafts";
import { Button, SavedVerificationReply } from "../../ui";

// EvidenceReply reads and recovers a draft beside its original diagnostic.
export function EvidenceReply({ storageKey, onRemove, checkLine }: {
  storageKey: string;
  onRemove: () => void;
  checkLine: () => HTMLParagraphElement | null;
}) {
  const [draft, setDraft] = useState<VerificationReplyDraft>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const trigger = useRef<HTMLButtonElement>(null);
  const focusOnOpen = useRef(false);

  function removeFromEvidence(returnFocus: boolean) {
    if (returnFocus) checkLine()?.focus({ preventScroll: true });
    onRemove();
  }

  async function openDraft() {
    const focused = document.activeElement === trigger.current;
    setBusy(true);
    setError(undefined);
    try {
      const saved = await readVerificationReplyDraft(storageKey);
      if (saved === undefined) {
        removeFromEvidence(document.activeElement === trigger.current || focused && document.activeElement === document.body);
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
      onClose={() => {
        setDraft(undefined);
        window.requestAnimationFrame(() => trigger.current?.focus({ preventScroll: true }));
      }}
      onDiscard={() => discardVerificationReplyDraft(storageKey, draft.revision)}
      onDiscarded={removeFromEvidence} />;
  }

  return (
    <div className="verification-reply">
      <div className="workspace-actions">
        <Button ref={trigger} type="button" variant="ghost" disabled={busy} aria-expanded={false} onClick={() => void openDraft()}>
          Open saved reply
        </Button>
      </div>
      {error === undefined ? null : <p role="alert" className="workspace-error">{error}</p>}
    </div>
  );
}
