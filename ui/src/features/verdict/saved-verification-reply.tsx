// Earlier verification evidence can reopen a reply to one saved failed check.
import React, { useRef, useState } from "react";
import { readVerificationReplyDraft, writeVerificationReplyDraft, type VerificationReplyDraft } from "../../domain/verification-reply-drafts";
import { Button, LinkButton, Textarea } from "../../ui";

// SavedVerificationReply opens the original words and files beside an earlier
// check. Evidence can recover or discard the draft and never sends it.
export function SavedVerificationReply({ storageKey, onRemove, checkLine }: {
  storageKey: string;
  onRemove: () => void;
  checkLine: () => HTMLParagraphElement | null;
}) {
  const [draft, setDraft] = useState<VerificationReplyDraft>();
  const [busy, setBusy] = useState(false);
  const [confirmDiscard, setConfirmDiscard] = useState(false);
  const [error, setError] = useState<string>();
  const reader = useRef<HTMLDivElement>(null);
  const discard = useRef<HTMLButtonElement>(null);

  function removeFromEvidence(line: HTMLParagraphElement | null, focusedWhenRequested: boolean) {
    if (line?.isConnected &&
        (reader.current?.contains(document.activeElement) || focusedWhenRequested && document.activeElement === document.body)) {
      line.focus({ preventScroll: true });
    }
    onRemove();
  }

  async function toggle() {
    if (busy) return;
    setError(undefined);
    setConfirmDiscard(false);
    if (draft !== undefined) {
      setDraft(undefined);
      return;
    }
    const line = checkLine();
    const focused = reader.current?.contains(document.activeElement) === true;
    setBusy(true);
    try {
      const saved = await readVerificationReplyDraft(storageKey);
      if (saved === undefined) removeFromEvidence(line, focused);
      else setDraft(saved);
    } catch {
      setError("This browser couldn’t open the saved reply.");
    } finally {
      setBusy(false);
    }
  }

  async function discardDraft() {
    if (draft === undefined || busy) return;
    if (!confirmDiscard) {
      setConfirmDiscard(true);
      return;
    }
    const line = checkLine();
    const focused = reader.current?.contains(document.activeElement) === true;
    setBusy(true);
    setError(undefined);
    try {
      const result = await writeVerificationReplyDraft(storageKey, draft.revision, undefined);
      if (result.written || result.current === undefined) removeFromEvidence(line, focused);
      else setError("This draft changed in another tab. Close and reopen the reply before discarding it.");
    } catch {
      setError("This browser couldn’t discard the saved reply.");
    } finally {
      setConfirmDiscard(false);
      setBusy(false);
    }
  }

  return (
    <div className="verification-reply" ref={reader}>
      <div className="workspace-actions">
        <Button type="button" variant="ghost" disabled={busy} aria-expanded={draft !== undefined} onClick={() => void toggle()}>
          {draft === undefined ? "Open saved reply" : "Close saved reply"}
        </Button>
      </div>
      {draft === undefined ? null : (
        <>
          <p>Saved reply to {draft.recipientLabel}</p>
          {draft.delivery === "unknown" ? <p role="status">Highbay couldn’t confirm whether this reply was sent.</p> : null}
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
        </>
      )}
      {error === undefined ? null : <p role="alert" className="workspace-error">{error}</p>}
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
