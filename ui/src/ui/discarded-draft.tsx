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
  // slot locates the notice and the control that takes focus after Undo.
  readonly slot: string | undefined;
  readonly restoredName: DiscardedDraft["name"] | undefined;
  // outcome explains why the discarded draft is still needed for recovery.
  readonly outcome: Exclude<StoredValueRestore, "restored"> | undefined;
  readonly restoring: boolean;
  readonly offer: (discarded: DiscardedDraft) => void;
  // withdraw ends the offer, for example when the person types again.
  readonly withdraw: () => void;
  readonly restore: () => void;
}

// A successful Undo keeps just the announcement and the destination for focus.
type UndoOffer = { place: string } & (
  | { discarded: DiscardedDraft; restoring?: true; outcome?: DiscardUndo["outcome"] }
  | { restored: Pick<DiscardedDraft, "slot" | "name" | "control"> }
);

// useDiscardUndo keeps the discarded draft while the person stays in place.
// Opening another view under the same component ends the offer. Undo renders
// the caller again, so it shows the draft that is saved now.
export function useDiscardUndo(place: string): DiscardUndo {
  const [offered, setOffered] = useState<UndoOffer>();
  if (offered !== undefined && offered.place !== place) setOffered(undefined);
  const pending = offered !== undefined && "discarded" in offered ? offered : undefined;
  const restored = offered !== undefined && "restored" in offered ? offered.restored : undefined;
  const discarded = pending?.discarded;
  useLayoutEffect(() => { restored?.control()?.focus(); }, [restored]);
  return {
    discarded, slot: discarded?.slot ?? restored?.slot, restoredName: restored?.name,
    outcome: pending?.outcome, restoring: pending?.restoring === true,
    offer: (next) => setOffered({ place, discarded: next }),
    withdraw: () => setOffered(undefined),
    restore: () => {
      if (pending === undefined || discarded === undefined || pending.restoring) return;
      const finish = (started: UndoOffer, outcome: StoredValueRestore) => {
        const { slot, name, control } = discarded;
        const next: UndoOffer = outcome === "restored" ? { place, restored: { slot, name, control } }
          : { place, discarded, outcome };
        setOffered((current) => current === started ? next : current);
      };
      const result = discarded.restore();
      if (result instanceof Promise) {
        const started: UndoOffer = { ...pending, restoring: true };
        setOffered(started);
        void result.then((outcome) => finish(started, outcome), () => finish(started, "blocked"));
      } else finish(pending, result);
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
export function DiscardedNotice({ undo: { discarded, outcome, restore, restoredName, restoring }, undoRef }: {
  undo: DiscardUndo;
  undoRef?: React.RefObject<HTMLButtonElement | null>;
}) {
  const message = useId();
  const ownUndo = useRef<HTMLButtonElement>(null);
  const undo = undoRef ?? ownUndo;
  const notice = useRef<HTMLDivElement>(null);
  const copy = useRef<HTMLButtonElement>(null);
  const field = useRef<HTMLTextAreaElement>(null);
  const status = useRef<HTMLParagraphElement>(null);
  const copyGeneration = useRef(0);
  const [accepted, setAccepted] = useState<boolean>();
  useLayoutEffect(() => {
    undo.current?.focus();
    setAccepted(undefined);
    return () => { copyGeneration.current += 1; };
  }, [discarded, undo]);
  // When Undo leaves, send its focus to the first way to recover this copy.
  useLayoutEffect(() => {
    if (outcome === "newer" && document.activeElement === document.body) {
      (copy.current ?? notice.current?.querySelector<HTMLButtonElement>(".brief-files button") ?? status.current)?.focus();
    }
  }, [outcome]);
  useLayoutEffect(() => { if (accepted === false) field.current?.focus(); }, [accepted]);

  if (restoredName !== undefined) return <p className="highbay-visually-hidden" role="status">{restoredName} restored.</p>;
  if (discarded === undefined) return null;
  const { name, words, files = [] } = discarded;
  const newer = words === "" && files.length === 0
    ? "Another tab saved a newer copy, so your discarded copy wasn’t restored."
    : "Another tab saved a newer draft, so your discarded copy wasn’t restored." + (files.length === 0 ? ""
      : words === "" ? " You can still download its files below." : " You can still copy its words or download its files below.");
  return <div ref={notice} className="discarded-notice">
    <p ref={status} id={message} role="status" tabIndex={-1}>
      {outcome === undefined ? `${name} discarded.`
        : accepted === true ? "Draft copied."
        : accepted === false ? "Clipboard access is unavailable. Copy the selected text."
        : outcome === "newer" ? newer
        : name === "Arrangement" ? "This browser couldn’t restore your arrangement."
        : "This browser couldn’t restore your draft."}
    </p>
    {outcome === "newer" ? null : <Button ref={undo} variant="secondary" busy={restoring} aria-describedby={message} onClick={restore}>Undo</Button>}
    {outcome === undefined || words === "" ? null : <Button ref={copy} variant="secondary" onClick={() => {
      const generation = copyGeneration.current;
      void writeClipboardText(words).then((written) => { if (generation === copyGeneration.current) setAccepted(written); });
    }}>Copy discarded draft</Button>}
    {accepted === false ? <CopyRecoveryText label="Discarded draft" describedBy={message} text={words} fieldRef={field} /> : null}
    {outcome === undefined ? null : <DraftFileDownloads files={files} label="Discarded reply files" />}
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
