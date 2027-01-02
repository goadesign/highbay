// A discarded draft can come back until the person edits or discards again in
// the same place, or leaves it. The part of the page that stays when the
// draft's own card, dialog or button goes away keeps it and shows the notice.
import React, { useId, useLayoutEffect, useRef, useState } from "react";
import type { StoredValueRestore } from "../browser-storage";
import { CopyRecoveryText, writeClipboardText } from "./clipboard-recovery";
import { Button, LinkButton } from "./primitives";

// DiscardedDraft is one draft the person just discarded and how to bring it
// back. It lives in the page only, so a reload keeps the discard.
export interface DiscardedDraft {
  // slot names where the draft was, so a list shows the notice in that row.
  readonly slot: string;
  // name is what the screen called it, as in "Saved copy discarded."
  readonly name: "Draft" | "Saved copy" | "Arrangement" | "Saved reply";
  // words are what the person can copy when the draft can't come back.
  readonly words: string;
  // files stay readable when a newer draft prevents Undo from restoring them.
  readonly files?: readonly File[];
  // restore saves the draft again and never replaces a newer one.
  readonly restore: () => StoredValueRestore | Promise<StoredValueRestore>;
  // control finds what shows the restored draft. It takes the focus from Undo.
  readonly control: () => HTMLElement | null;
}

// DiscardUndo holds the last draft discarded in one place. The next discard
// there replaces it.
export interface DiscardUndo {
  readonly discarded: DiscardedDraft | undefined;
  // outcome is what the last press of Undo did.
  readonly outcome: StoredValueRestore | undefined;
  readonly restoring: boolean;
  readonly offer: (discarded: DiscardedDraft) => void;
  // withdraw ends the offer, for example when the person types again.
  readonly withdraw: () => void;
  readonly restore: () => void;
}

// useDiscardUndo keeps the discarded draft while the person stays in place.
// Opening another view under the same component ends the offer. Undo renders
// the caller again, so it shows the draft that is saved now.
export function useDiscardUndo(place: string): DiscardUndo {
  const [offered, setOffered] = useState<{ place: string; discarded: DiscardedDraft; outcome?: StoredValueRestore }>();
  if (offered !== undefined && offered.place !== place) setOffered(undefined);
  const [restoring, setRestoring] = useState<DiscardedDraft>();
  const { discarded, outcome } = offered ?? {};
  const restored = outcome === "restored" ? discarded : undefined;
  useLayoutEffect(() => { restored?.control()?.focus(); }, [restored]);
  return {
    discarded, outcome,
    restoring: discarded !== undefined && restoring === discarded,
    offer: (next) => setOffered({ place, discarded: next }),
    withdraw: () => setOffered(undefined),
    restore: () => {
      if (offered === undefined || discarded === undefined || restoring === discarded) return;
      const finish = (outcome: StoredValueRestore) => {
        setOffered((current) => current === offered ? { place, discarded, outcome } : current);
      };
      const result = discarded.restore();
      if (result instanceof Promise) {
        setRestoring(discarded);
        void result.then(finish, () => finish("blocked")).finally(() => {
          setRestoring((current) => current === discarded ? undefined : current);
        });
      } else finish(result);
    },
  };
}

// DiscardButton discards a draft in one press and hands it to the place that
// offers Undo. discard returns nothing when the draft is still saved, and its
// owner then says why. arch_check.mjs refuses any other button for a discard.
export function DiscardButton({ undo, discard, disabled, "aria-describedby": describedBy, children = "Discard draft" }: {
  undo: DiscardUndo;
  discard: () => DiscardedDraft | undefined | Promise<DiscardedDraft | undefined>;
  disabled?: boolean;
  "aria-describedby"?: string;
  children?: React.ReactNode;
}) {
  const [busy, setBusy] = useState(false);
  const offer = (discarded: DiscardedDraft | undefined) => {
    if (discarded !== undefined) undo.offer(discarded);
  };
  return <Button type="button" variant="ghost" disabled={disabled} busy={busy} aria-describedby={describedBy} onClick={() => {
    const result = discard();
    if (result instanceof Promise) {
      setBusy(true);
      void result.then(offer).finally(() => setBusy(false));
    } else offer(result);
  }}>{children}</Button>;
}

// DiscardedNotice says that a draft was discarded and offers Undo, which takes
// the focus from the control the person pressed. undoRef lets a dialog that
// closes with the discard hand its focus to Undo.
export function DiscardedNotice({ undo: { discarded, outcome, restore, restoring }, undoRef }: {
  undo: DiscardUndo;
  undoRef?: React.RefObject<HTMLButtonElement | null>;
}) {
  const message = useId();
  const ownUndo = useRef<HTMLButtonElement>(null);
  const undo = undoRef ?? ownUndo;
  const copy = useRef<HTMLButtonElement>(null);
  const field = useRef<HTMLTextAreaElement>(null);
  const [copying, setCopying] = useState<{ discarded: DiscardedDraft; accepted: boolean }>();
  const accepted = copying?.discarded === discarded ? copying?.accepted : undefined;
  useLayoutEffect(() => { undo.current?.focus(); }, [discarded, undo]);
  // Undo leaves the page when a newer draft is in the way. Copy is then next.
  useLayoutEffect(() => {
    if (outcome === "newer" && document.activeElement === document.body) copy.current?.focus();
  }, [outcome]);
  useLayoutEffect(() => { if (accepted === false) field.current?.focus(); }, [accepted]);

  if (discarded === undefined) return null;
  const { name, words, files } = discarded;
  if (outcome === "restored") return <p className="highbay-visually-hidden" role="status">{name} restored.</p>;
  return <div className="discarded-notice">
    <p id={message} role="status">
      {outcome === undefined ? `${name} discarded.`
        : accepted === true ? "Draft copied."
        : accepted === false ? "Clipboard access is unavailable. Copy the selected text."
        : outcome === "newer" ? "Another tab saved a newer draft, so your discarded copy wasn’t restored."
        : "This browser couldn’t restore your draft."}
    </p>
    {outcome === "newer" ? null : <Button ref={undo} variant="secondary" busy={restoring} aria-describedby={message} onClick={restore}>Undo</Button>}
    {outcome === undefined || words === "" ? null : <Button ref={copy} variant="secondary" onClick={() => {
      void writeClipboardText(words).then((written) => setCopying({ discarded, accepted: written }));
    }}>Copy discarded draft</Button>}
    {accepted === false ? <CopyRecoveryText label="Discarded draft" describedBy={message} text={words} fieldRef={field} /> : null}
    {outcome === undefined || files === undefined ? null : <DraftFileDownloads files={files} label="Discarded reply files" />}
  </div>;
}

// DraftFileDownloads lets a person keep the files they attached to a saved reply.
export function DraftFileDownloads({ files, label }: { files: readonly File[]; label: string }) {
  if (files.length === 0) return null;
  return <ul className="brief-files" aria-label={label}>
    {files.map((file, index) => <li key={`${index}:${file.name}`}>
      <LinkButton variant="text" onClick={() => {
        const url = URL.createObjectURL(file);
        const link = document.createElement("a");
        link.href = url;
        link.download = file.name;
        link.click();
        window.setTimeout(() => URL.revokeObjectURL(url), 0);
      }}>Download {file.name}</LinkButton>
    </li>)}
  </ul>;
}
