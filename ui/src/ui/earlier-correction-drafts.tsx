// Earlier correction drafts keep a person's words from an earlier version, or
// from a place that is no longer on screen, until they copy or delete them.
import React, { useEffect, useId, useMemo, useRef, useState } from "react";
import { restoreStoredValue, type StoredValueRestore } from "../browser-storage";
import { shortCommit } from "../domain/adoption";
import { earlierCorrectionFilter, earlierCorrectionKeys, type CorrectionVersion } from "../domain/corrections";
import { readEarlierDraftEntry, removePendingAttemptKey, type EarlierDraftEntry } from "../domain/design-note-storage";
import { ModalDialog } from "./dialog";
import { DiscardButton, DiscardedNotice, useDiscardUndo, type DiscardedDraft } from "./discarded-draft";
import { Button, LinkButton } from "./primitives";
import { Select, type SelectOption } from "./select";

// EarlierDraftReading is the open dialog: the saved drafts it offers and the
// one it shows. entry is null when another tab removed the chosen draft.
interface EarlierDraftReading {
  options: SelectOption[];
  key: string;
  entry: EarlierDraftEntry | null;
  copyStatus?: string;
}

// EarlierCorrectionDrafts keeps words from an earlier or off-view target—
// including unconfirmed sends—available to copy, and lets the person delete
// obsolete saved copies explicitly without automatic pruning or replay. Undo
// for the last deletion shows in the dialog while another draft is left, and
// otherwise in place of the button that opened it.
export function EarlierCorrectionDrafts({
  scope, changeID, current, retiredReplaces, refreshDraft, onOpenHistory,
}: {
  scope: string;
  changeID: string;
  current?: CorrectionVersion;
  retiredReplaces?: readonly string[];
  refreshDraft?: string;
  onOpenHistory?: (opener?: HTMLElement) => void;
}) {
  const id = useId();
  const retiredKey = retiredReplaces === undefined || retiredReplaces.length === 0 ? "" : retiredReplaces.join("\0");
  const matches = useMemo(
    () => earlierCorrectionFilter(
      scope, changeID, current, retiredKey === "" ? undefined : new Set(retiredKey.split("\0")), refreshDraft,
    ),
    [scope, changeID, current?.kind, current?.revision, retiredKey, refreshDraft],
  );
  const [available, setAvailable] = useState(false);
  const [reading, setReading] = useState<EarlierDraftReading>();
  const undo = useDiscardUndo(changeID);
  const opener = useRef<HTMLButtonElement>(null);
  const picker = useRef<HTMLButtonElement>(null);
  const undoButton = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    const refresh = () => setAvailable(!earlierCorrectionKeys(matches).next().done);
    const onStorage = (event: StorageEvent) => {
      if (event.key === null || matches(event.key)) refresh();
    };
    refresh();
    window.addEventListener("storage", onStorage);
    return () => window.removeEventListener("storage", onStorage);
  }, [matches]);

  function collectEntries(): EarlierDraftEntry[] {
    const entries: EarlierDraftEntry[] = [];
    for (const key of earlierCorrectionKeys(matches)) {
      const entry = readEarlierDraftEntry(scope, key, entries.length);
      if (entry !== null) entries.push(entry);
    }
    return entries;
  }

  function toOptions(entries: readonly EarlierDraftEntry[]): SelectOption[] {
    return entries.map((entry) => ({ value: entry.key, label: entry.label, detail: entry.detail }));
  }

  function openDrafts() {
    const entries = collectEntries();
    const first = entries[0];
    undo.withdraw();
    if (first === undefined) setAvailable(false);
    else setReading({ options: toOptions(entries), key: first.key, entry: first });
  }

  function closeDrafts() {
    setReading(undefined);
    undo.withdraw();
  }

  // Keep the clipboard result with the selection that started the copy, even
  // when permission is decided after the person chooses another draft.
  async function copyDraft() {
    if (reading === undefined || reading.entry === null || reading.entry.emptyProposalRefresh) return;
    let copyStatus = "Draft copied.";
    try {
      await navigator.clipboard.writeText(reading.entry.words);
    } catch {
      copyStatus = "Clipboard unavailable. Select and copy the draft text.";
    }
    setReading((selected) => selected === reading ? { ...reading, copyStatus } : selected);
  }

  function deleteSavedCopy(): DiscardedDraft | undefined {
    if (reading === undefined || reading.entry === null) return undefined;
    const { key, words } = reading.entry;
    const removal = removePendingAttemptKey(key, words);
    if (removal === "blocked") {
      setReading({ ...reading, copyStatus: "Couldn’t remove this entry in browser storage." });
      return undefined;
    }
    const remaining = collectEntries();
    const next = remaining.find((entry) => entry.key === key) ?? remaining[0];
    setReading(next === undefined ? undefined : {
      options: toOptions(remaining), key: next.key, entry: next,
      copyStatus: next.key === key ? "The newer draft is still saved." : undefined,
    });
    if (next === undefined) setAvailable(false);
    return removal !== "removed" ? undefined : {
      slot: key, name: "Saved copy", words, restore: () => restoreSavedCopy(key, words),
      control: () => picker.current ?? opener.current,
    };
  }

  // restoreSavedCopy selects the copy again in the open dialog. When deleting
  // the last copy closed it, the button that opens the dialog returns instead.
  function restoreSavedCopy(key: string, words: string): StoredValueRestore {
    const outcome = restoreStoredValue(key, words);
    if (outcome === "restored") {
      setAvailable(true);
      setReading((open) => open === undefined ? undefined
        : { options: toOptions(collectEntries()), key, entry: readEarlierDraftEntry(scope, key, 0) });
    }
    return outcome;
  }

  const currentEntry = reading?.entry ?? null;
  const pendingEntry = currentEntry?.pending ?? null;
  const isDiscoverPending = currentEntry?.isDiscover === true;

  if (!available && reading === undefined && undo.discarded === undefined) return null;
  return (
    <>
      <div className="workspace-actions">
        {!available && reading === undefined ? null : (
          <Button ref={opener} variant="secondary" aria-haspopup="dialog" onClick={openDrafts}>Earlier correction drafts</Button>
        )}
        {reading === undefined ? <DiscardedNotice undo={undo} undoRef={undoButton} /> : null}
      </div>
      <ModalDialog id={id} open={reading !== undefined} title="Earlier correction drafts" onClose={closeDrafts}
        returnFocusTo={() => undoButton.current}
        footer={reading === undefined || currentEntry === null ? undefined : (
          <>
            <span className="highbay-muted" role="status">{reading.copyStatus ?? ""}</span>
            {pendingEntry === null ? null : (
              <DiscardButton undo={undo} discard={deleteSavedCopy}>Delete saved copy</DiscardButton>
            )}
            {currentEntry.emptyProposalRefresh ? null : (
              <Button variant="primary" aria-label="Copy draft" onClick={() => void copyDraft()}>Copy</Button>
            )}
          </>
        )}>
        {reading === undefined ? null : (
          <div className="earlier-drafts-body">
            <DiscardedNotice undo={undo} />
            {reading.options.length < 2 ? null : <Select triggerRef={picker} aria-label="Earlier correction draft" value={reading.key}
              options={reading.options} onValueChange={(key) => {
                undo.withdraw();
                setReading({ options: reading.options, key, entry: readEarlierDraftEntry(scope, key, 0) });
              }} />}
            {pendingEntry === null ? null : (
              <>
                <div className="row-request-pending-head">
                  <p className="row-request-label">Unconfirmed {isDiscoverPending ? "correction" : "request"}</p>
                  {isDiscoverPending || onOpenHistory === undefined ? null : (
                    <LinkButton variant="text" onClick={() => { closeDrafts(); onOpenHistory(); }}>
                      Open History
                    </LinkButton>
                  )}
                </div>
                <p className="overview-status">
                  Check {isDiscoverPending ? "saved corrections" : "History"} first. Deleting removes only this browser copy and won’t cancel a{" "}
                  {isDiscoverPending ? "correction" : "request"} already received.
                </p>
              </>
            )}
            {currentEntry === null ? <p className="overview-status">This draft is no longer available.</p>
              : currentEntry.emptyProposalRefresh ? (
                <p className="row-request-pending-empty">
                  Request to update proposal for commit{" "}
                  {currentEntry.refreshCommit === undefined ? "the earlier source"
                    : <code title={currentEntry.refreshCommit}>{shortCommit(currentEntry.refreshCommit)}</code>}{" "}
                  — no added instructions.
                </p>
              ) : (
                <blockquote className="unsent-answer-quote unsent-answer-words">{currentEntry.words}</blockquote>
              )}
          </div>
        )}
      </ModalDialog>
    </>
  );
}
