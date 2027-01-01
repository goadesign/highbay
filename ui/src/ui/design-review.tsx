// These components show design items and let the person ask the Architect to
// change a specific outcome, flow step, or assumption directly inline.
import React, { createContext, useCallback, useContext, useEffect, useId, useMemo, useRef, useState } from "react";
import { writeClipboardText } from "./clipboard-recovery";
import { ProjectChannelAudience } from "./project-channel-audience";
import { shortCommit } from "../domain/adoption";
import { earlierCorrectionFilter, earlierCorrectionKeys, type CorrectionVersion } from "../domain/corrections";
import { canSubmitDesignNote, designNoteAtRiskTexts, designNoteDeciding, designNoteGuardWords } from "../domain/design-note";
import {
  readEarlierDraftEntry, removePendingAttemptKeyIfUnchanged, type EarlierDraftEntry, type PendingDesignNoteAttempt,
} from "../domain/design-note-storage";
import { workspaceURL, type WorkspaceAddress } from "../domain/journey";
import type { DecisionSubmission } from "../types";
import type { DesignNoteCloseGuardState, DesignNoteContext, UnbackedDesignNoteSend } from "../workspace-route";
import { isBehindDialog, ModalDialog } from "./dialog";
import { Icon } from "./icon";
import { Badge, Button, LinkButton, Textarea, type ActionAvailability } from "./primitives";
import { MessageReplyUnconfirmed } from "./message-reply-unconfirmed";
import { renderMessageMarkdown } from "./message-markdown";
import { Select, type SelectOption } from "./select";
import { WorkspaceReloadContext, workspaceWriteAvailability } from "./workspace-recovery";

// Ledger groups separate items inside an elevated card surface that the person can read and correct individually.
export function Ledger({ label, children }: { label: string; children: React.ReactNode }) {
  return <ul className="ui-ledger" aria-label={label}>{children}</ul>;
}

interface LedgerRowProps {
  index?: number;
  icon?: "check" | "close" | "info" | "warn";
  tone?: "ok" | "warn" | "danger";
  children: React.ReactNode;
  correction?: { label: string; text?: string; expanded?: boolean; disabled: boolean; onClick: () => void };
  request?: React.ReactNode;
}

// RowRequestLegend names the request icon in words, once, above the first list
// that offers it. Each icon button carries its own full name, so assistive
// technology skips this visual key.
export function RowRequestLegend() {
  return <p className="row-request-legend" aria-hidden="true">Use <Icon name="request" /> to request a change.</p>;
}

// LedgerRow keeps an optional number or status mark, the request icon (or a
// short label for a different choice), and an inline request box beneath the item.
export function LedgerRow({ index, icon, tone, children, correction, request }: LedgerRowProps) {
  return (
    <li
      className="ui-ledger-row"
      data-indexed={index !== undefined || icon !== undefined || undefined}
      data-has-request={request !== undefined || undefined}
      data-tone={tone}
    >
      {index !== undefined ? <span className="ui-ledger-index" aria-hidden="true">{index}</span>
        : icon !== undefined ? <span className="ui-ledger-icon" data-tone={tone} aria-hidden="true"><Icon name={icon} /></span>
          : null}
      <div className="ui-ledger-body">{children}</div>
      {correction === undefined ? null : (
        <Button
          variant="ghost"
          aria-label={correction.label}
          aria-expanded={correction.expanded}
          title={correction.label}
          disabled={correction.disabled}
          onClick={correction.onClick}
        >
          {correction.text ?? <Icon name="request" />}
        </Button>
      )}
      {request === undefined ? null : <div className="row-request-slot">{request}</div>}
    </li>
  );
}

// MountedDesignNoteEditor holds the live DOM refs owned by the single active
// inline RowRequest so focus and scroll handoff never query global selectors.
export interface MountedDesignNoteEditor {
  readonly key: string;
  readonly field: HTMLTextAreaElement;
  readonly form: () => HTMLFormElement | null;
  readonly guardSafeAction: () => HTMLButtonElement | null;
  readonly guardActions: () => HTMLDivElement | null;
}

// DesignNoteTarget identifies the single design-note editor target currently
// being resolved for direct opening, Keep editing, or a pending switch.
export interface DesignNoteTarget {
  readonly mode: "open" | "keep" | "switch";
  readonly key: string;
  readonly changeID: string;
  readonly context: DesignNoteContext;
  readonly destination?: WorkspaceAddress;
  readonly fromKey?: string;
  readonly resolvingSwitch?: number;
}

interface DesignNoteRevealState {
  readonly target: DesignNoteTarget;
  readonly originURL: string;
  readonly expectedURL: string;
  readonly unavailableReason?: string;
}

interface MountedSwitchSlot {
  readonly key: string;
  readonly node: HTMLElement;
}

interface DesignNoteFocusHandoff {
  readonly key: string;
  readonly wasFocused: boolean;
  readonly selectionStart: number;
  readonly selectionEnd: number;
  readonly selectionDirection: "forward" | "backward" | "none" | undefined;
}

const DesignNoteEditorContext = createContext<{
  readonly currentURL: string | undefined;
  readonly mounted: MountedDesignNoteEditor | null;
  readonly report: (
    key: string, editor: MountedDesignNoteEditor | null, removed?: HTMLTextAreaElement,
  ) => DesignNoteFocusHandoff | undefined;
  readonly switchSlot: MountedSwitchSlot | null;
  readonly reportSwitchSlot: (key: string, node: HTMLElement | null) => void;
  readonly reveal: DesignNoteRevealState | null;
  readonly requestReveal: (target: DesignNoteTarget, originURL: string, expectedURL: string) => void;
  readonly advanceDestination: (key: string, nextURL: string) => void;
  readonly clearReveal: (key: string) => void;
  readonly reportRevealUnavailable: (key: string, reason: string) => void;
}>({
  currentURL: undefined,
  mounted: null,
  report: () => undefined,
  switchSlot: null,
  reportSwitchSlot: () => {},
  reveal: null,
  requestReveal: () => {},
  advanceDestination: () => {},
  clearReveal: () => {},
  reportRevealUnavailable: () => {},
});

// focusDesignNoteControl is the single shared visibility and focus owner for
// inline design-note editors and guards. It brings the enclosing card (or its
// action row when the card exceeds 60% of the viewport) above any bottom Agents
// bar or panel before focusing without jumping the viewport back.
export function focusDesignNoteControl(
  focusTarget: HTMLElement | null | undefined,
  scrollTarget: HTMLElement | null | undefined = focusTarget,
  fallbackScrollTarget: HTMLElement | null | undefined = focusTarget,
) {
  if (focusTarget === null || focusTarget === undefined) return;
  const preferred = scrollTarget ?? fallbackScrollTarget ?? focusTarget;
  const rect = preferred.getBoundingClientRect?.();
  const limit = focusTarget.ownerDocument?.defaultView?.innerHeight ?? 0;
  const scrollInto = rect !== undefined && limit > 0 && rect.height > limit * 0.6
    ? (fallbackScrollTarget ?? focusTarget) : preferred;
  scrollInto.scrollIntoView?.({ block: "nearest" });
  focusTarget.focus({ preventScroll: true });
}

// DesignNoteEditorScope owns the single active inline RowRequest editor refs,
// the committed switch-slot ref for an unresolved switch, and the active target
// resolution state shared across owning views and WorkspaceDesignNoteModal.
export function DesignNoteEditorScope({ address, children }: { address?: WorkspaceAddress; children: React.ReactNode }) {
  const currentURL = address === undefined ? undefined : workspaceURL(address);
  const [mounted, setMounted] = useState<MountedDesignNoteEditor | null>(null);
  const [switchSlot, setSwitchSlot] = useState<MountedSwitchSlot | null>(null);
  const [reveal, setReveal] = useState<DesignNoteRevealState | null>(null);
  const handoffRef = useRef<DesignNoteFocusHandoff | null>(null);
  useEffect(() => {
    handoffRef.current = null;
  });
  const report = useCallback((
    key: string, editor: MountedDesignNoteEditor | null, removed?: HTMLTextAreaElement,
  ): DesignNoteFocusHandoff | undefined => {
    let handoff: DesignNoteFocusHandoff | undefined;
    if (editor !== null) {
      if (handoffRef.current?.key === key) {
        handoff = handoffRef.current;
        handoffRef.current = null;
      }
    } else if (removed !== undefined) {
      const direction = removed.selectionDirection;
      handoffRef.current = {
        key,
        wasFocused: removed.ownerDocument.activeElement === removed,
        selectionStart: removed.selectionStart,
        selectionEnd: removed.selectionEnd,
        selectionDirection: direction === "forward" || direction === "backward" || direction === "none" ? direction : undefined,
      };
    }
    setMounted((current) => editor !== null
      ? (current?.key === key && current.field === editor.field ? current : editor)
      : current?.key === key && (removed === undefined || current.field === removed) ? null : current);
    return handoff;
  }, []);
  const reportSwitchSlot = useCallback((key: string, node: HTMLElement | null) => {
    setSwitchSlot((current) => node !== null
      ? (current?.key === key && current.node === node ? current : { key, node })
      : current?.key === key ? null : current);
  }, []);
  const requestReveal = useCallback((target: DesignNoteTarget, originURL: string, expectedURL: string) => {
    setReveal({ target, originURL, expectedURL });
  }, []);
  const advanceDestination = useCallback((key: string, nextURL: string) => {
    setReveal((current) => current?.target.key === key
      ? { ...current, originURL: current.expectedURL, expectedURL: nextURL } : current);
  }, []);
  const clearReveal = useCallback((key: string) => {
    setReveal((current) => current?.target.key === key ? null : current);
  }, []);
  const reportRevealUnavailable = useCallback((key: string, reason: string) => {
    setReveal((current) => current?.target.key === key && current.unavailableReason === reason
      ? current : current?.target.key === key ? { ...current, unavailableReason: reason } : current);
  }, []);
  const value = useMemo(() => ({
    currentURL, mounted, report, switchSlot, reportSwitchSlot, reveal, requestReveal,
    advanceDestination, clearReveal, reportRevealUnavailable,
  }), [currentURL, mounted, report, switchSlot, reportSwitchSlot, reveal, requestReveal,
    advanceDestination, clearReveal, reportRevealUnavailable]);
  return <DesignNoteEditorContext.Provider value={value}>{children}</DesignNoteEditorContext.Provider>;
}

// DesignNoteSwitchSlot attaches a committed ref inside an eligible inline row
// while a pending switch targets that exact row, proving the destination editor
// can mount before any at-risk draft is discarded.
export function DesignNoteSwitchSlot({ targetKey }: { targetKey: string }) {
  const { reportSwitchSlot } = useContext(DesignNoteEditorContext);
  const ref = useCallback((node: HTMLSpanElement | null) => {
    reportSwitchSlot(targetKey, node);
  }, [reportSwitchSlot, targetKey]);
  return <span ref={ref} hidden />;
}

// useMountedDesignNoteEditor returns the live inline RowRequest refs currently
// mounted for key, or null when that editor is on another view or hidden.
export function useMountedDesignNoteEditor(key: string | undefined): MountedDesignNoteEditor | null {
  const { mounted } = useContext(DesignNoteEditorContext);
  return key !== undefined && mounted?.key === key ? mounted : null;
}

// useDesignNoteReveal exposes the single in-flight target resolution (gated on
// arrival at expectedURL for stage views), any committed switch-slot proof, and
// owner-reported unavailability shared with WorkspaceDesignNoteModal.
export function useDesignNoteReveal() {
  const {
    currentURL, switchSlot, reveal, requestReveal, advanceDestination, clearReveal, reportRevealUnavailable,
  } = useContext(DesignNoteEditorContext);
  const active = reveal !== null && reveal.unavailableReason === undefined ? reveal : null;
  const arrived = active !== null && (currentURL === undefined || currentURL === active.expectedURL);
  const userNavigatedAway = active !== null && currentURL !== undefined &&
    currentURL !== active.originURL && currentURL !== active.expectedURL;
  const resolvingTarget = arrived ? active.target : null;
  return {
    activeResolution: active === null ? null : { target: active.target, arrived, userNavigatedAway },
    resolvingTarget,
    switchTarget: resolvingTarget?.mode === "switch" ? resolvingTarget : null,
    mountedSwitchSlotKey: switchSlot?.key ?? null,
    revealUnavailable: reveal !== null && reveal.unavailableReason !== undefined
      ? {
        key: reveal.target.key, mode: reveal.target.mode, fromKey: reveal.target.fromKey,
        resolvingSwitch: reveal.target.resolvingSwitch, reason: reveal.unavailableReason,
      } : null,
    requestReveal,
    advanceDestination,
    clearReveal,
    reportRevealUnavailable,
  };
}

export interface RowRequestProps {
  onRecoverMessage?: (opener: HTMLButtonElement) => void;
  editorKey?: string;
  words: string;
  help?: string;
  intent?: "ask" | "request" | "correction" | "replacement" | "proposal_refresh";
  // saving is the person's own send while its reply is outstanding.
  saving: boolean;
  // availability says whether the words can be sent now; a reconnect keeps
  // the send button focusable without acting.
  availability: ActionAvailability;
  error: string | null;
  // errorHint adds the next-step send instruction only when Send is visible and available.
  errorHint?: string;
  // saveNotice warns when storage diverged, failed, or holds a retired legacy retry ID.
  saveNotice?: string;
  // closeGuard protects visible words or unconfirmed tab copies on close/switch.
  closeGuard?: DesignNoteCloseGuardState;
  // closePromptTick refocuses Keep editing when another close, switch, or unbacked-send prompt fires.
  closePromptTick?: number;
  // pendingAttempts holds unresolved durable and in-tab-only idempotent requests for this address.
  pendingAttempts?: readonly PendingDesignNoteAttempt[];
  // unbackedConfirm asks the person to Cancel (safe default) or Send anyway when browser storage failed.
  unbackedConfirm?: UnbackedDesignNoteSend;
  onWords: (words: string) => void;
  onCancel: (action?: "confirm" | "keep") => boolean | void;
  onSend: () => void;
  onRetryAttempt?: (attempt: PendingDesignNoteAttempt) => void;
  onDismissAttempt?: (attempt: PendingDesignNoteAttempt) => void;
  onSendUnbacked?: () => void;
  onCancelUnbacked?: () => void;
  onOpenHistory?: (opener?: HTMLElement) => void;
}

// DesignNoteCloseGuard shows every at-risk text not already visible above it
// and lets the person copy that exact text or confirm closing/switching
// without touching browser-saved copies.
export function DesignNoteCloseGuard({
  words, pendingAttempts, closeGuard, isCorrection, showAllAtRisk, staleSource, unavailableReason,
  safeButtonRef, actionsRef, formRef, focusKey, onKeep, onDiscardClose,
}: {
  words: string;
  pendingAttempts?: readonly PendingDesignNoteAttempt[];
  closeGuard: DesignNoteCloseGuardState;
  isCorrection?: boolean;
  // showAllAtRisk renders every at-risk text when no editor textarea is shown above the guard.
  showAllAtRisk?: boolean;
  // staleSource switches Keep editing to Cancel when the original editor is gone/superseded.
  staleSource?: boolean;
  // unavailableReason names the truthful owner reason when reveal could not mount the editor.
  unavailableReason?: string;
  safeButtonRef?: React.RefObject<HTMLButtonElement | null>;
  actionsRef?: React.RefObject<HTMLDivElement | null>;
  formRef?: React.RefObject<HTMLFormElement | null>;
  focusKey?: number;
  onKeep: () => void;
  onDiscardClose: () => void;
}) {
  const [copyStatus, setCopyStatus] = useState<{ words: string; message: string }>();
  const fallbackSafeButton = useRef<HTMLButtonElement | null>(null);
  const fallbackActions = useRef<HTMLDivElement | null>(null);
  const safeButton = safeButtonRef ?? fallbackSafeButton;
  const actions = actionsRef ?? fallbackActions;
  useEffect(() => {
    if (isBehindDialog(safeButton.current)) return;
    focusDesignNoteControl(safeButton.current, formRef?.current ?? actions.current, actions.current);
  }, [focusKey, safeButton, actions, formRef]);
  const switching = closeGuard.pendingOpen !== undefined;
  const shownUnbacked = new Set(closeGuard.loss.unbackedIDs);
  const unconfirmed = (pendingAttempts ?? []).filter((attempt) => shownUnbacked.has(attempt.id));
  const unconfirmedCount = unconfirmed.length;
  const atRiskTexts = designNoteAtRiskTexts(words, unconfirmed, closeGuard.loss.draftAtRisk);
  const copyWords = designNoteGuardWords(words, unconfirmed, closeGuard.loss.draftAtRisk);
  const quotedTexts = showAllAtRisk ? atRiskTexts : atRiskTexts.filter((text) => text !== words);
  const extraUnsavedDraft = closeGuard.loss.draftAtRisk && words !== "" && !unconfirmed.some((attempt) => attempt.words === words);
  async function copyAtRisk() {
    const copied = await writeClipboardText(copyWords);
    setCopyStatus({ words: copyWords, message: copied ? "Copied." : "Couldn’t copy. Select and copy the text above." });
  }
  const verb = switching ? "Switching" : "Closing";
  const noun = isCorrection ? "correction" : "request";
  const plural = isCorrection ? "corrections" : "requests";
  const where = isCorrection ? "saved corrections" : "History";
  const many = unconfirmedCount > 1;
  const guardReason = closeGuard.stopReason ?? unavailableReason;
  return (
    <>
      {quotedTexts.map((text, index) => (
        <blockquote key={`${index}:${text.slice(0, 24)}`} className="row-request-pending-quote">{text}</blockquote>
      ))}
      {guardReason === undefined ? null : <p className="row-request-help" role="status">{guardReason}</p>}
      <p className="row-request-help" role="status">
        {unconfirmedCount > 0 ? (
          <>
            <strong>
              Highbay couldn’t confirm {many ? `${unconfirmedCount} ${plural}` : `your ${noun}`}
              {staleSource ? ", and that earlier item is no longer editable."
                : extraUnsavedDraft ? ", and your current draft isn’t saved in this browser." : "."}
            </strong>{" "}
            {verb} discards {extraUnsavedDraft ? "your unsaved draft and " : ""}{many ? "their copies" : "the copy"} in this tab.{" "}
            It won’t cancel {many ? plural : `a ${noun}`} already received. Check {where} before sending again.
          </>
        ) : (
          <>
            <strong>
              These words aren’t saved in this browser{staleSource ? ", and that earlier item is no longer editable." : "."}
            </strong>{" "}
            Copy them before {switching ? "switching" : "closing"}.
          </>
        )}
      </p>
      <div ref={actions} className="row-request-actions">
        <Button ref={safeButton} variant="secondary" type="button" onClick={onKeep}>
          {staleSource ? "Cancel" : "Keep editing"}
        </Button>
        {copyWords === "" ? null : <Button variant="secondary" type="button" onClick={() => void copyAtRisk()}>Copy text</Button>}
        <Button variant="ghost" type="button" onClick={onDiscardClose}>
          {unconfirmedCount > 0
            ? (switching ? "Switch and discard" : "Close and discard")
            : (switching ? "Switch without saving" : "Close without saving")}
        </Button>
        {copyStatus?.words === copyWords ? <span role="status">{copyStatus.message}</span> : null}
      </div>
    </>
  );
}

// UnbackedSendGuard lets the person cancel (safe default) or Send anyway when
// browser storage refused to save the submission locally before sending.
export function UnbackedSendGuard({
  availability, busy, isCorrection, formRef, focusKey, onCancel, onSendAnyway,
}: {
  availability: ActionAvailability;
  busy: boolean;
  isCorrection?: boolean;
  formRef?: React.RefObject<HTMLFormElement | null>;
  focusKey?: number;
  onCancel: () => void;
  onSendAnyway: () => void;
}) {
  const cancelButton = useRef<HTMLButtonElement | null>(null);
  const actionsRef = useRef<HTMLDivElement | null>(null);
  useEffect(() => {
    if (isBehindDialog(cancelButton.current)) return;
    focusDesignNoteControl(cancelButton.current, formRef?.current ?? actionsRef.current, actionsRef.current);
  }, [focusKey, formRef]);
  return (
    <>
      <p className="row-request-help" role="status">
        <strong>This browser couldn’t save your {isCorrection ? "correction" : "request"} locally.</strong> If you lose the connection and close or reload this tab, sending again could create a duplicate.
      </p>
      <div ref={actionsRef} className="row-request-actions">
        <Button ref={cancelButton} variant="secondary" type="button" onClick={onCancel}>Cancel</Button>
        <Button variant="ghost" type="button" availability={availability} busy={busy} onClick={onSendAnyway}>Send anyway</Button>
      </div>
    </>
  );
}

// EarlierCorrectionDrafts keeps words from an earlier or off-view target—
// including unconfirmed sends—available to copy, and lets the person delete
// obsolete saved copies explicitly without automatic pruning or replay.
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
  const [reading, setReading] = useState<{
    options: SelectOption[];
    key: string;
    entry: EarlierDraftEntry | null;
    copyStatus?: string;
  }>();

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
    if (first === undefined) setAvailable(false);
    else setReading({ options: toOptions(entries), key: first.key, entry: first });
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

  function dismissPending() {
    if (reading === undefined || reading.entry === null) return;
    if (!removePendingAttemptKeyIfUnchanged(reading.entry.key, reading.entry.words)) {
      setReading((selected) => selected === reading ? { ...reading, copyStatus: "Couldn’t remove this entry in browser storage." } : selected);
      return;
    }
    const remaining = collectEntries();
    const next = remaining[0];
    if (next === undefined) {
      setAvailable(false);
      setReading(undefined);
    } else {
      setReading({ options: toOptions(remaining), key: next.key, entry: next });
    }
  }

  const currentEntry = reading?.entry ?? null;
  const pendingEntry = currentEntry?.pending ?? null;
  const isDiscoverPending = currentEntry?.isDiscover === true;

  if (!available && reading === undefined) return null;
  return (
    <>
      <div className="workspace-actions">
        <Button variant="secondary" aria-haspopup="dialog" onClick={openDrafts}>Earlier correction drafts</Button>
      </div>
      <ModalDialog id={id} open={reading !== undefined} title="Earlier correction drafts" onClose={() => setReading(undefined)}
        footer={reading === undefined || currentEntry === null ? undefined : (
          <>
            <span className="highbay-muted" role="status">{reading.copyStatus ?? ""}</span>
            {pendingEntry === null ? null : (
              <Button variant="ghost" onClick={dismissPending}>Delete saved copy</Button>
            )}
            {currentEntry.emptyProposalRefresh ? null : (
              <Button variant="primary" aria-label="Copy draft" onClick={() => void copyDraft()}>Copy</Button>
            )}
          </>
        )}>
        {reading === undefined ? null : (
          <div className="earlier-drafts-body">
            {reading.options.length < 2 ? null : <Select aria-label="Earlier correction draft" value={reading.key}
              options={reading.options} onValueChange={(key) => setReading({
                options: reading.options, key, entry: readEarlierDraftEntry(scope, key, 0),
              })} />}
            {pendingEntry === null ? null : (
              <>
                <div className="row-request-pending-head">
                  <p className="row-request-label">Unconfirmed {isDiscoverPending ? "correction" : "request"}</p>
                  {isDiscoverPending || onOpenHistory === undefined ? null : (
                    <LinkButton variant="text" onClick={() => { setReading(undefined); onOpenHistory(); }}>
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

// RowRequest renders DDD's inline request box directly beneath a clicked row.
export function RowRequest({
  editorKey, words, help,
  intent, saving, availability, error, errorHint, saveNotice, closeGuard, closePromptTick,
  pendingAttempts, unbackedConfirm, onWords, onCancel, onSend, onRetryAttempt, onDismissAttempt, onSendUnbacked, onCancelUnbacked,
  onOpenHistory, onRecoverMessage,
}: RowRequestProps) {
  const fieldID = useId();
  const helpID = useId();
  const noticeID = useId();
  const audienceID = useId();
  const formRef = useRef<HTMLFormElement | null>(null);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const prevFieldRef = useRef<HTMLTextAreaElement | null>(null);
  const guardSafeButtonRef = useRef<HTMLButtonElement | null>(null);
  const guardActionsRef = useRef<HTMLDivElement | null>(null);
  const mountHandoffRef = useRef<DesignNoteFocusHandoff | undefined>(undefined);
  const firstPromptEffectRef = useRef(true);
  const { report: reportEditor } = useContext(DesignNoteEditorContext);
  const setTextarea = useCallback((node: HTMLTextAreaElement | null) => {
    textareaRef.current = node;
    if (editorKey === undefined) return;
    if (node !== null) {
      prevFieldRef.current = node;
      mountHandoffRef.current = reportEditor(editorKey, {
        key: editorKey,
        field: node,
        form: () => formRef.current,
        guardSafeAction: () => guardSafeButtonRef.current,
        guardActions: () => guardActionsRef.current,
      });
    } else if (prevFieldRef.current !== null) {
      const removed = prevFieldRef.current;
      prevFieldRef.current = null;
      reportEditor(editorKey, null, removed);
    }
  }, [editorKey, reportEditor]);
  const [showMorePending, setShowMorePending] = useState(false);
  // A page from an earlier build keeps the words and sends nothing until Reload.
  const writes = workspaceWriteAvailability(availability, useContext(WorkspaceReloadContext) !== undefined);
  const deciding = designNoteDeciding({ closeGuard, unbackedConfirm });
  const canSend = canSubmitDesignNote({
    operation: intent, words, saving, available: writes === "available", closeGuard, unbackedConfirm,
  });
  const canSubmitWords = canSubmitDesignNote({ operation: intent, words, saving: false, available: true });
  const isCorrection = intent === "correction" || intent === "replacement";
  const otherPendingAttempts = (pendingAttempts ?? []).filter(
    (attempt) => attempt.words !== words || (intent === "proposal_refresh" && attempt.words === ""),
  );
  const guidance = intent === "request"
    ? `${help === undefined ? "" : help + " "}If you send this request, you can agree and build once the Architect updates the design or you withdraw it in History.`
    : help ?? (intent === undefined ? "Sends your note to the Architect. A revised proposal comes back for review." : undefined);

  useEffect(() => {
    const handoff = mountHandoffRef.current;
    mountHandoffRef.current = undefined;
    const initialMount = firstPromptEffectRef.current;
    firstPromptEffectRef.current = false;
    if (deciding || isBehindDialog(textareaRef.current)) return;
    if (initialMount && handoff !== undefined) {
      if (!handoff.wasFocused) return;
      focusDesignNoteControl(textareaRef.current, formRef.current, textareaRef.current);
      textareaRef.current?.setSelectionRange(handoff.selectionStart, handoff.selectionEnd, handoff.selectionDirection);
      return;
    }
    focusDesignNoteControl(textareaRef.current, formRef.current, textareaRef.current);
  }, [closePromptTick]);

  return (
    <form
      ref={formRef}
      className="row-request"
      onSubmit={(event) => {
        event.preventDefault();
        if (canSend) onSend();
      }}
      onKeyDown={(event) => {
        if (event.nativeEvent.isComposing) return;
        if (event.key === "Escape") {
          event.preventDefault();
          event.stopPropagation();
          if (closeGuard !== undefined) {
            onCancel("keep");
            textareaRef.current?.focus({ preventScroll: true });
          } else if (unbackedConfirm !== undefined) {
            onCancelUnbacked?.();
            textareaRef.current?.focus({ preventScroll: true });
          } else if (!saving) onCancel();
        }
      }}
    >
      <label className="row-request-label" htmlFor={fieldID}>
        {intent === "ask" ? "What do you want to ask?"
          : intent === "proposal_refresh" ? "Additional instructions (optional)"
            : "Tell the Architect what should change"}
      </label>
      {guidance === undefined ? null : <p className="row-request-help" id={helpID}>{guidance}</p>}
      <Textarea
        ref={setTextarea}
        id={fieldID}
        aria-describedby={[
          guidance === undefined ? undefined : helpID,
          !deciding && saveNotice !== undefined ? noticeID : undefined,
          intent === "ask" ? audienceID : undefined,
        ].filter((value) => value !== undefined).join(" ") || undefined}
        value={words}
        rows={2}
        maxLength={3000}
        readOnly={saving}
        placeholder={intent === "ask" || intent === "proposal_refresh" ? undefined : "Describe what should happen instead…"}
        onChange={(event) => onWords(event.currentTarget.value)}
        onKeyDown={(event) => {
          if (event.nativeEvent.isComposing) return;
          if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
            event.preventDefault();
            if (canSend && onRecoverMessage === undefined) onSend();
          }
        }}
      />
      {intent === "ask" ? <ProjectChannelAudience id={audienceID} notify="Architect and anyone you @mention" /> : null}
      {onRecoverMessage === undefined || saving || deciding ? null : (
        <MessageReplyUnconfirmed action="open-channel" onAction={onRecoverMessage} />
      )}
      {error === null ? null : deciding ? (
        <p className="row-request-help">{error}</p>
      ) : (
        <p role="alert" className="workspace-error">
          {canSend && errorHint !== undefined ? `${error} ${errorHint}` : error}
        </p>
      )}
      {closeGuard !== undefined ? (
        <DesignNoteCloseGuard
          words={words}
          pendingAttempts={pendingAttempts}
          closeGuard={closeGuard}
          isCorrection={isCorrection}
          safeButtonRef={guardSafeButtonRef}
          actionsRef={guardActionsRef}
          formRef={formRef}
          focusKey={closePromptTick}
          onKeep={() => {
            onCancel("keep");
            focusDesignNoteControl(textareaRef.current, formRef.current, textareaRef.current);
          }}
          onDiscardClose={() => onCancel("confirm")}
        />
      ) : unbackedConfirm !== undefined ? (
        <UnbackedSendGuard
          availability={writes}
          busy={saving}
          isCorrection={isCorrection}
          formRef={formRef}
          focusKey={closePromptTick}
          onCancel={() => {
            onCancelUnbacked?.();
            focusDesignNoteControl(textareaRef.current, formRef.current, textareaRef.current);
          }}
          onSendAnyway={() => {
            if (writes === "available" && !saving) onSendUnbacked?.();
          }}
        />
      ) : (
        <>
          {saveNotice === undefined ? null : <p id={noticeID} role="status" className="row-request-help">{saveNotice}</p>}
          <div className="row-request-actions">
            <Button variant="secondary" type="submit" availability={writes} busy={saving}
              disabled={!saving && !canSubmitWords}>
              {isCorrection
                ? (saving ? "Saving…" : intent === "replacement" ? "Save replacement" : "Save correction") : saving ? "Sending…"
                : onRecoverMessage !== undefined ? "Send again" : intent === "ask" ? "Send question" : intent === "request" ? "Send change request"
                  : intent === "proposal_refresh" ? "Request updated proposal" : "Send to Architect"}
            </Button>
            <Button variant="ghost" type="button" disabled={saving} onClick={() => onCancel()}>
              Cancel
            </Button>
          </div>
          {otherPendingAttempts.length === 0 ? null : (() => {
            const listHelpID = `${fieldID}-pending-help`;
            const hasDurable = otherPendingAttempts.some((attempt) => attempt.durable);
            const hasTabOnly = otherPendingAttempts.some((attempt) => !attempt.durable);
            const many = otherPendingAttempts.length > 1;
            const itemNoun = isCorrection ? "correction" : "request";
            const pluralNoun = isCorrection ? "corrections" : "requests";
            const removeNote = hasDurable && hasTabOnly
              ? `Deleting or discarding removes only local copies and won’t cancel ${pluralNoun} already received.`
              : hasTabOnly
                ? `Discarding removes only this tab’s copy and won’t cancel a ${itemNoun} already received.`
                : `Deleting removes only this browser copy and won’t cancel a ${itemNoun} already received.`;
            const visibleAttempts = otherPendingAttempts.slice(0, 2);
            const overflowAttempts = otherPendingAttempts.slice(2);
            const renderAttempt = (attempt: PendingDesignNoteAttempt, index: number) => {
              const wordsID = `${fieldID}-pending-${index}-words`;
              return (
                <div key={attempt.id} className="row-request-pending-item">
                  {attempt.words === "" ? (
                    <p id={wordsID} className="row-request-pending-empty">Request to update proposal — no added instructions.</p>
                  ) : (
                    <blockquote id={wordsID} className="row-request-pending-quote">{attempt.words}</blockquote>
                  )}
                  <div className="row-request-actions">
                    <Button variant="secondary" type="button" availability={writes} busy={saving}
                      aria-describedby={`${wordsID} ${listHelpID}`} onClick={() => onRetryAttempt?.(attempt)}>
                      {isCorrection ? "Retry saving" : "Retry sending"}
                    </Button>
                    {onDismissAttempt === undefined ? null : (
                      <Button variant="ghost" type="button" disabled={saving}
                        aria-describedby={`${wordsID} ${listHelpID}`} onClick={() => onDismissAttempt(attempt)}>
                        {attempt.durable ? "Delete saved copy" : "Discard local copy"}
                      </Button>
                    )}
                  </div>
                </div>
              );
            };
            return (
              <div className="row-request-pending">
                <div className="row-request-pending-head">
                  <p className="row-request-label">Unconfirmed {many ? pluralNoun : itemNoun}</p>
                  {isCorrection || onOpenHistory === undefined ? null : (
                    <LinkButton variant="text" onClick={(event) => onOpenHistory(event.currentTarget)}>Open History</LinkButton>
                  )}
                </div>
                <p id={listHelpID} role="status" className="row-request-help">
                  Check {isCorrection ? "saved corrections" : "History"} first. If {many ? "one" : "it"} isn’t there, retry{" "}
                  {isCorrection ? "saving" : "sending"} it below.
                </p>
                {visibleAttempts.map((attempt, index) => renderAttempt(attempt, index))}
                {overflowAttempts.length === 0 ? null : (
                  <>
                    <div className="row-request-actions">
                      <LinkButton variant="text" aria-expanded={showMorePending}
                        onClick={() => setShowMorePending((open) => !open)}>
                        {showMorePending ? "Show fewer" : `Show ${overflowAttempts.length} more`}
                      </LinkButton>
                    </div>
                    {showMorePending ? overflowAttempts.map((attempt, index) => renderAttempt(attempt, index + 2)) : null}
                  </>
                )}
                <p className="row-request-help">{words === "" ? "" : "Retrying keeps your current draft. "}{removeNote}</p>
              </div>
            );
          })()}
        </>
      )}
    </form>
  );
}

// QuestionChoice is one visible choice and the action it submits.
interface QuestionChoice {
  label: string;
  detail?: string;
  inDraft: boolean;
  answer: DecisionSubmission["answer"];
  preview?: (trigger: HTMLButtonElement) => void;
  previewOpen?: boolean;
}

interface QuestionCardProps {
  question: string;
  explanation?: string;
  progress?: { position: number; count: number };
  headerAction?: React.ReactNode;
  options: readonly QuestionChoice[];
  answer?: string;
  answerNotice?: React.ReactNode;
  submissionNotice?: React.ReactNode;
  // channelNotify names, as a sentence names them, the agents every answer
  // the card posts to Project channel notifies: "the Architect". Choosing an
  // option posts at once, so the card's own notice says who reads the answer
  // before the options and describes each of them, the answer field and
  // Send. Cards whose answers are saved on the proposal without posting
  // leave it out.
  channelNotify?: string;
  // answerField lets the caller identify the active answer editor.
  answerField: React.Ref<HTMLTextAreaElement>;
  // edit uses the receipt row as the question label and submits explicitly.
  edit?: {
    labelledBy: string;
    selected: (answer: DecisionSubmission["answer"]) => boolean;
    notice?: React.ReactNode;
    actions: React.ReactNode;
    submit: () => void;
  };
  draft: QuestionDraft;
  draftSaveNotice?: string;
  disabled: boolean;
  onDraft: (draft: QuestionDraft) => void;
  onAnswer: (answer: DecisionSubmission["answer"]) => void;
  onSkip?: () => void;
  onBack?: () => void;
}

// QuestionDraft holds the person's unfinished words and any previously staged choice.
export interface QuestionDraft {
  choice: string;
  words: string;
}

// QuestionCard sends an option on activation and keeps impact preview beside it.
// A card that posts its answers says so before its options.
export function QuestionCard({
  question, explanation, progress, headerAction, options, answer, answerNotice, submissionNotice, channelNotify, answerField, edit,
  draft, draftSaveNotice, disabled,
  onDraft, onAnswer, onSkip, onBack,
}: QuestionCardProps) {
  const id = useId();
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const audienceID = channelNotify === undefined ? undefined : `${id}-audience`;
  const words = draft.words.trim();
  function submit() {
    if (disabled || requiresReload) return;
    if (edit !== undefined) edit.submit();
    else if (words !== "") onAnswer({ type: "custom_answer", value: words });
  }
  return (
    <form className="ui-question-card" onSubmit={(event) => {
      event.preventDefault();
      submit();
    }}>
      {edit !== undefined || progress === undefined && headerAction === undefined ? null : (
        <div className="ui-question-header">
          <p className="ui-question-turn">{progress === undefined ? "1 question" : `Question ${progress.position} of ${progress.count}`}</p>
          {headerAction}
        </div>
      )}
      {edit === undefined ? <h2 id={id} tabIndex={-1}>{question}</h2> : null}
      {edit?.notice}
      {submissionNotice}
      {explanation ? <div className="ui-question-sub">{renderMessageMarkdown(explanation, { softBreak: "space" })}</div> : null}
      {answerNotice !== undefined ? (
        <p className="ui-question-current" role="status">{answerNotice}</p>
      ) : answer === undefined || edit !== undefined ? null : (
        <p className="ui-question-current">Current answer · <strong>{answer}</strong></p>
      )}
      {channelNotify === undefined ? null : (
        <p id={audienceID} className="ui-channel-audience">
          {"Everyone in Project channel can read your answer. Choosing an option posts it immediately. " +
            `It notifies ${channelNotify} and anyone you @mention in your own words.`}
        </p>
      )}
      <div className="ui-question-box">
        <div role="group" aria-labelledby={edit?.labelledBy ?? id} onKeyDown={(event) => {
          if (disabled || event.metaKey || event.ctrlKey || event.altKey) return;
          const buttons = Array.from(event.currentTarget.querySelectorAll<HTMLButtonElement>(".ui-question-pick"));
          const index = buttons.findIndex((button) => button === event.target);
          if (index < 0) return;
          const step = event.key === "ArrowDown" || event.key === "ArrowRight" ? 1
            : event.key === "ArrowUp" || event.key === "ArrowLeft" ? -1 : 0;
          if (step === 0) return;
          event.preventDefault();
          buttons[(index + step + buttons.length) % buttons.length]?.focus();
        }}>
          {options.map((item, index) => {
            const labelID = `${id}-option-${index}`;
            const selected = edit?.selected(item.answer);
            return (
              <div className="ui-question-option" key={item.answer.type + ":" + item.label} data-preview={item.previewOpen || undefined}>
                <button className="ui-question-pick" type="button" disabled={disabled || (requiresReload && edit === undefined)} aria-labelledby={labelID}
                  aria-pressed={selected}
                  aria-describedby={[item.detail === undefined ? undefined : labelID + "-detail", audienceID]
                    .filter((value) => value !== undefined).join(" ") || undefined}
                  onClick={() => onAnswer(item.answer)}>
                  <span>
                    <strong id={labelID}>{item.label}</strong>
                    {item.inDraft ? <Badge variant="accent">In this draft</Badge> : null}
                    {item.detail === undefined ? null : <span id={labelID + "-detail"}>{item.detail}</span>}
                  </span>
                  {edit === undefined ? <Icon name="chevron" /> : selected ? <Icon name="check" /> : null}
                </button>
                {item.preview === undefined ? null : (
                  <Button variant="ghost" disabled={disabled} aria-expanded={item.previewOpen ?? false}
                    aria-label={"See what changes with " + item.label}
                    onClick={(event) => item.preview?.(event.currentTarget)}>
                    See what changes
                  </Button>
                )}
              </div>
            );
          })}
        </div>
        <div className="ui-question-foot">
          <Textarea ref={answerField} aria-label="Your answer" placeholder="Answer in your own words" rows={1}
            aria-describedby={[audienceID, draftSaveNotice === undefined ? undefined : `${id}-save-warning`]
              .filter((value) => value !== undefined).join(" ") || undefined}
            value={draft.words} readOnly={disabled}
            onChange={(event) => {
              const words = event.currentTarget.value;
              onDraft({ choice: words === "" ? "" : "custom", words });
            }}
            onKeyDown={(event) => {
              if (!event.nativeEvent.isComposing && (event.metaKey || event.ctrlKey) && event.key === "Enter") {
                event.preventDefault();
                submit();
              }
            }} />
          {edit === undefined ? <Button type="submit" variant="primary" disabled={disabled || requiresReload || words === ""}
            aria-describedby={audienceID}>Send</Button> : null}
        </div>
        {edit?.actions}
        {draftSaveNotice === undefined ? null : <p id={`${id}-save-warning`} className="workspace-error" role="alert">{draftSaveNotice}</p>}
      </div>
      {onSkip === undefined && onBack === undefined ? null : (
        <div className="ui-question-skip">
          {onBack === undefined ? null : <Button variant="ghost" onClick={onBack}>Back to design</Button>}
          {onSkip === undefined ? null : <Button variant="ghost" onClick={onSkip}>Skip for now</Button>}
        </div>
      )}
    </form>
  );
}
