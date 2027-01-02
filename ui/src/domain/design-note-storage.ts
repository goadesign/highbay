// Browser storage for DesignNote editable drafts and per-attempt pending requests.
//
// Editable drafts stay in their published plaintext keys (`draftKey`) so open
// tabs from an earlier build share the same storage slot without dual formats
// or JSON-looking-text ambiguity. Compare-against-last-observed guards edits,
// clears, and sends against sequential overwrites, while storage events warn
// immediately on external changes.
//
// Idempotent writes (`submit_design_change_request`, `submit_brief_correction`)
// store each unresolved attempt in its own independently addressable key under
// the full draft address (including revision, target, and optional `replaces`)
// plus its UUID (`highbay.<scope>.pending-request.v1:<JSON(suffix)>:<uuid>`).
// Because each attempt owns its own key, concurrent tabs adding or settling
// different attempts never overwrite each other, and later edits to the
// plaintext draft never erase an unresolved submission's retry identity.
// Pending entries are removed only on a definitive server outcome/refusal for
// that exact attempt or when the person explicitly dismisses that entry—never
// by a refresh or snapshot describing another revision.
// Questions (`ask` / `inspection`) have no retry identity and never write here.
// Retired bare-UUID keys from older builds stay distinct and warning-only.
import { draftKey, restoreStoredValue, saveStoredValue, type StoredValueRestore } from "../browser-storage";
import type { DesignNoteContext } from "../workspace-route";
import { shortCommit } from "./adoption";
import { isProposalRefreshAddressKey, parseProposalRefreshDraftKey } from "./corrections";

// DesignNoteSaveProblem explains why a tab kept words only in memory or left a
// newer saved draft intact in browser storage.
export type DesignNoteSaveProblem = "changed" | "storage" | "clear_changed" | "clear_storage";

// LegacyDesignNoteSlot remembers an exact retired bare retry key so it is
// removed only if unchanged after a confirmed send.
export interface LegacyDesignNoteSlot {
  readonly key: string;
  readonly stored: string;
}

// PendingDesignNoteAttempt is one unresolved idempotent request whose server
// outcome has not yet been definitively received.
export interface PendingDesignNoteAttempt {
  readonly id: string;
  readonly words: string;
  // durable is true when stored in localStorage; false when kept only in tab
  // memory after the person chose Send anyway while browser storage failed.
  readonly durable: boolean;
}

// DesignNoteStorageState is the persistence state owned by one open editor.
export interface DesignNoteStorageState {
  // stored is the exact raw plaintext localStorage value last read or written
  // at the note's draft key (null when empty, undefined when storage failed).
  readonly stored?: string | null;
  // legacyRetry carries a retired pre-v1 bare retry ID to warn before sending.
  readonly legacyRetry?: LegacyDesignNoteSlot;
  // saveProblem explains why the plaintext draft slot was not updated.
  readonly saveProblem?: DesignNoteSaveProblem;
}

type RawReadResult =
  | { readonly status: "ok"; readonly raw: string }
  | { readonly status: "missing" }
  | { readonly status: "blocked" };

const PENDING_PREFIX = "pending-request.v1:";
const PENDING_DELETE_ERROR = "Couldn’t delete the saved copy from browser storage.";
const PENDING_COPY_CHANGED = "Another tab changed the saved copy. The newer version was kept.";
const PENDING_SAVED_COPY_NOTICE =
  "Removed from this tab, but a saved copy is still in browser storage. Choose Delete saved copy to remove it for all tabs.";

// isPendingAttemptDismissNotice reports whether a transient inline error came
// from PendingDesignNoteStore.dismiss.
export function isPendingAttemptDismissNotice(message: string | null): boolean {
  return message === PENDING_DELETE_ERROR || message === PENDING_SAVED_COPY_NOTICE || message === PENDING_COPY_CHANGED;
}

// legacyPublishedRetryKey returns the retired bare-ID key from older builds for
// the two idempotent endpoints; chat questions have no legacy retry key.
export function legacyPublishedRetryKey(
  scope: string,
  context: DesignNoteContext,
  addressKey: string,
): string | undefined {
  if (context.kind === "correction") return draftKey(scope, "brief-correction-submission:") + addressKey;
  if (context.kind === "proposal_feedback" && context.mode === "request") {
    return draftKey(scope, "proposal-request-submission:") + addressKey;
  }
  return undefined;
}

// readDesignNoteWords returns non-empty verbatim plaintext for EarlierCorrectionDrafts.
export function readDesignNoteWords(key: string): string | null {
  const result = readRawSlot(key);
  return result.status === "ok" && result.raw !== "" ? result.raw : null;
}

// openDesignNoteDraft reads the published plaintext slot and any retired bare
// retry key without writing on open.
export function openDesignNoteDraft(
  addressKey: string,
  initialWords: string,
  legacyRetryKey?: string,
): { words: string } & DesignNoteStorageState {
  const legacyRetry = legacyRetryKey === undefined ? undefined : readLegacySlot(legacyRetryKey);
  const current = readRawSlot(addressKey);
  if (current.status === "blocked") {
    return { words: initialWords, stored: undefined, legacyRetry };
  }
  if (current.status === "ok") return { words: current.raw, stored: current.raw, legacyRetry };
  return { words: initialWords, stored: null, legacyRetry };
}

// editDesignNoteDraft writes deliberate edits to the published plaintext slot
// only when the slot is empty or still matches what this tab last observed.
// It never touches pending-request entries.
export function editDesignNoteDraft(
  addressKey: string,
  nextWords: string,
  state: DesignNoteStorageState,
): DesignNoteStorageState {
  const current = readRawSlot(addressKey);
  if (current.status === "blocked") {
    return { ...state, saveProblem: nextWords === "" ? "clear_storage" : "storage" };
  }
  if (nextWords === "") {
    if (current.status === "missing") return { ...state, stored: null, saveProblem: undefined };
    if (!isSlotOwned(current, state.stored)) return { ...state, saveProblem: "clear_changed" };
    if (!saveStoredValue(addressKey, null)) return { ...state, saveProblem: "clear_storage" };
    return { ...state, stored: null, saveProblem: undefined };
  }
  if (!isSlotOwned(current, state.stored)) return { ...state, saveProblem: "changed" };
  if (!saveStoredValue(addressKey, nextWords)) return { ...state, saveProblem: "storage" };
  return { ...state, stored: nextWords, saveProblem: undefined };
}

// clearSavedDesignNoteDraft removes the published plaintext draft only when
// storage still holds the exact string this tab last observed.
export function clearSavedDesignNoteDraft(addressKey: string, stored: string | null | undefined): boolean {
  if (stored === null || stored === undefined) return true;
  const current = readRawSlot(addressKey);
  if (current.status === "missing") return true;
  if (current.status === "ok" && current.raw === stored) return saveStoredValue(addressKey, null);
  return current.status !== "blocked";
}

// isDesignNoteDraftSaved reports whether closing, switching, or reloading now
// leaves no user-edited draft words at risk of loss. Empty text and untouched
// server-supplied baseline text (such as Replace correction's saved wording)
// already exist outside browser storage; a loaded browser draft is never the baseline.
export function isDesignNoteDraftSaved(addressKey: string, words: string, baseline: string): boolean {
  if (words === "" || words === baseline) return true;
  const current = readRawSlot(addressKey);
  return current.status === "ok" && current.raw === words;
}

// pendingAttemptPrefix builds a collision-free namespace for all unresolved
// attempts of one exact draft address (including revision, target, and replaces).
export function pendingAttemptPrefix(scope: string, addressKey: string): string {
  const scopePrefix = draftKey(scope, "");
  const suffix = addressKey.startsWith(scopePrefix) ? addressKey.slice(scopePrefix.length) : addressKey;
  return draftKey(scope, PENDING_PREFIX) + JSON.stringify(suffix) + ":";
}

// pendingAttemptKey names one independently addressable unresolved attempt.
export function pendingAttemptKey(scope: string, addressKey: string, id: string): string {
  return pendingAttemptPrefix(scope, addressKey) + id;
}

// parsePendingAttemptKey decodes a pending-request key back into its exact
// published addressKey and attempt UUID without reading storage values.
export function parsePendingAttemptKey(scope: string, key: string): { addressKey: string; id: string } | null {
  const base = draftKey(scope, PENDING_PREFIX);
  if (!key.startsWith(base)) return null;
  const rest = key.slice(base.length);
  const sep = rest.lastIndexOf(":");
  if (sep <= 0) return null;
  const id = rest.slice(sep + 1);
  if (id === "" || id.includes(":")) return null;
  try {
    const suffix: unknown = JSON.parse(rest.slice(0, sep));
    if (typeof suffix !== "string" || suffix === "") return null;
    return { addressKey: draftKey(scope, "") + suffix, id };
  } catch {
    return null;
  }
}

// EarlierDraftEntry describes one recoverable plaintext draft or unresolved
// pending-request entry surfaced by EarlierCorrectionDrafts. A stored
// empty-instructions proposal refresh is kept distinct from missing storage.
export interface EarlierDraftEntry {
  readonly key: string;
  readonly words: string;
  readonly emptyProposalRefresh: boolean;
  readonly refreshCommit?: string;
  readonly pending: { readonly addressKey: string; readonly id: string } | null;
  readonly isDiscover: boolean;
  readonly label: string;
  readonly detail: string;
}

// readEarlierDraftEntry reads one earlier draft or unresolved pending attempt
// without resending or coupling it to another source commit. Missing storage
// returns null; a stored empty-instructions proposal refresh stays discoverable.
export function readEarlierDraftEntry(scope: string, key: string, index: number): EarlierDraftEntry | null {
  const result = readRawSlot(key);
  if (result.status !== "ok") return null;
  const pending = parsePendingAttemptKey(scope, key);
  const addressKey = pending?.addressKey ?? key;
  const refresh = parseProposalRefreshDraftKey(scope, addressKey);
  const isRefreshPending = pending !== null && refresh !== null;
  if (!isRefreshPending && result.raw === "") return null;
  const isDiscover = pending !== null && pending.addressKey.includes(':["discover",');
  if (isRefreshPending && result.raw === "") {
    const commitTag = shortCommit(refresh.projectCommit);
    return {
      key,
      words: "",
      emptyProposalRefresh: true,
      refreshCommit: refresh.projectCommit,
      pending,
      isDiscover: false,
      label: `Unconfirmed proposal update · ${commitTag}`,
      detail: "Unconfirmed request · no added instructions",
    };
  }
  const line = result.raw.trim().split(/\r?\n/, 1)[0];
  const shortMatch = line.match(/^.{1,52}(?=\s|$)/u)?.[0];
  const excerpt = line === "" ? "" : shortMatch === undefined ? line.slice(0, 52).trimEnd() + "…"
    : shortMatch === line ? line : shortMatch.trimEnd() + "…";
  const fallback = pending === null ? `Draft ${index + 1}`
    : isDiscover ? `Correction ${index + 1}`
    : refresh !== null ? `Unconfirmed proposal update · ${shortCommit(refresh.projectCommit)}`
    : `Request ${index + 1}`;
  const detail = pending === null
    ? (refresh !== null ? `Earlier draft · ${shortCommit(refresh.projectCommit)}` : "Earlier draft")
    : isDiscover ? "Unconfirmed correction"
    : refresh !== null ? `Unconfirmed request · ${shortCommit(refresh.projectCommit)}`
    : "Unconfirmed request";
  return {
    key,
    words: result.raw,
    emptyProposalRefresh: false,
    refreshCommit: refresh?.projectCommit,
    pending,
    isDiscover,
    label: excerpt === "" ? fallback : excerpt,
    detail,
  };
}

// readPendingDesignNoteAttempts lists every durable unresolved attempt for one
// exact note address, skipping IDs already retired in memory when removal failed.
// Proposal refresh attempts keep empty instructions ("") distinct from missing storage.
export function readPendingDesignNoteAttempts(
  scope: string,
  addressKey: string,
  retiredIDs?: ReadonlySet<string>,
): PendingDesignNoteAttempt[] {
  const prefix = pendingAttemptPrefix(scope, addressKey);
  const isRefresh = isProposalRefreshAddressKey(scope, addressKey);
  const attempts: PendingDesignNoteAttempt[] = [];
  try {
    const storage = window.localStorage;
    for (let i = 0; i < storage.length; i++) {
      const key = storage.key(i);
      if (key === null || !key.startsWith(prefix)) continue;
      const id = key.slice(prefix.length);
      if (id === "" || id.includes(":") || retiredIDs?.has(id)) continue;
      const words = storage.getItem(key);
      if (words !== null && (isRefresh || words !== "")) attempts.push({ id, words, durable: true });
    }
  } catch {
    return [];
  }
  attempts.sort((a, b) => a.id.localeCompare(b.id));
  return attempts;
}

// savePendingDesignNoteAttempt atomically saves one attempt before sending.
export function savePendingDesignNoteAttempt(scope: string, addressKey: string, id: string, words: string): boolean {
  return saveStoredValue(pendingAttemptKey(scope, addressKey, id), words);
}

// isPendingDesignNoteAttemptStored reports whether reloading this tab can
// currently restore attempt id from browser storage.
export function isPendingDesignNoteAttemptStored(scope: string, addressKey: string, id: string): boolean {
  const current = readRawSlot(pendingAttemptKey(scope, addressKey, id));
  return current.status === "ok" && (isProposalRefreshAddressKey(scope, addressKey) || current.raw !== "");
}

// removePendingDesignNoteAttempt deletes the attempt after a definitive server outcome.
export function removePendingDesignNoteAttempt(scope: string, addressKey: string, id: string): boolean {
  const key = pendingAttemptKey(scope, addressKey, id);
  const current = readRawSlot(key);
  if (current.status === "missing") return true;
  if (current.status === "blocked") return false;
  return saveStoredValue(key, null);
}

// PendingAttemptRemoval is what deleting one saved copy did. "changed" means
// that another tab had already removed or replaced the copy the person saw.
export type PendingAttemptRemoval = "removed" | "changed" | "blocked";

// removePendingAttemptKey deletes an explicitly discarded pending request only
// when its key still holds the text the person saw.
export function removePendingAttemptKey(key: string, expectedWords: string): PendingAttemptRemoval {
  const current = readRawSlot(key);
  if (current.status === "blocked") return "blocked";
  if (current.status === "missing" || current.raw !== expectedWords) return "changed";
  return saveStoredValue(key, null) ? "removed" : "blocked";
}

// clearLegacyRetrySlot removes a retired bare retry ID only if unchanged.
export function clearLegacyRetrySlot(slot?: LegacyDesignNoteSlot): LegacyDesignNoteSlot | undefined {
  if (slot === undefined) return undefined;
  try {
    if (window.localStorage.getItem(slot.key) === slot.stored) {
      return saveStoredValue(slot.key, null) ? undefined : slot;
    }
    return undefined;
  } catch {
    return slot;
  }
}

// designNoteSaveNotice formats non-blocking status text when browser storage
// diverged, failed, holds an unbacked in-tab send, or holds a retired retry ID.
export function designNoteSaveNotice(
  note: Pick<DesignNoteStorageState, "saveProblem" | "legacyRetry"> & {
    readonly context: DesignNoteContext;
    readonly words: string;
    readonly pendingAttempts?: readonly PendingDesignNoteAttempt[];
  },
): string | undefined {
  const parts: string[] = [];
  if (note.saveProblem === "changed" && note.words !== "") {
    parts.push("This draft changed elsewhere, so these words aren’t saved here. Copy them before leaving.");
  } else if (note.saveProblem === "storage" && note.words !== "") {
    parts.push("This browser couldn’t save these words. Copy them before leaving.");
  } else if (note.saveProblem === "clear_changed" && note.words === "") {
    parts.push("The newer draft is still saved.");
  } else if (note.saveProblem === "clear_storage") {
    parts.push(note.words === ""
      ? "This browser couldn’t clear the saved draft, so it may return when you reopen."
      : "This browser couldn’t save these words. Copy them before leaving.");
  }
  if (note.pendingAttempts?.some((attempt) => !attempt.durable && attempt.words === note.words)) {
    const noun = note.context.kind === "correction" ? "correction"
      : note.context.kind === "proposal_refresh" ? "updated proposal request" : "request";
    parts.push(`Your earlier ${noun} wasn’t confirmed and isn’t saved in this browser. Retry in this tab without reloading.`);
  }
  if (note.legacyRetry !== undefined) {
    parts.push(note.context.kind === "correction"
      ? "An earlier correction from a previous version may already have been saved. Check saved corrections before saving again."
      : "An earlier change request from a previous version may already have been saved. Check History before sending again.");
  }
  return parts.length === 0 ? undefined : parts.join(" ");
}

// DiscardPendingDesignNoteAttempt removes a displayed local copy and returns
// the way back only if this action successfully removed it.
export type DiscardPendingDesignNoteAttempt = (attempt: PendingDesignNoteAttempt) => (() => StoredValueRestore) | undefined;

// PendingDesignNoteStore tracks in-tab unconfirmed attempts and retired IDs
// alongside browser storage so inline editors and project-only refresh buttons
// share one attempt ledger, reservation/dismissal owner, and beforeunload risk.
export interface PendingDesignNoteStore {
  readonly remember: (key: string, attempt: { readonly id: string; readonly words: string }, storedOnce: boolean) => void;
  readonly forget: (key: string, id: string) => void;
  readonly reserve: (
    key: string,
    targetWords: string,
    options?: { attempt?: PendingDesignNoteAttempt; allowUnbacked?: boolean },
    unbackedConfirm?: { readonly id: string; readonly words: string },
  ) =>
    | { readonly attempt: PendingDesignNoteAttempt }
    | { readonly blocked: { readonly id: string; readonly words: string }; readonly liveAttempts: PendingDesignNoteAttempt[] };
  readonly dismiss: (
    key: string,
    attempt: PendingDesignNoteAttempt,
  ) => { readonly error: string | null; readonly pendingAttempts: PendingDesignNoteAttempt[]; readonly restore?: () => StoredValueRestore };
  readonly settle: (key: string, attempt: PendingDesignNoteAttempt) => boolean;
  readonly liveUnstored: (key: string) => PendingDesignNoteAttempt[];
  readonly pendingFor: (key: string) => PendingDesignNoteAttempt[];
  readonly allUnstored: () => PendingDesignNoteAttempt[];
  readonly reset: () => void;
}

// createPendingDesignNoteStore creates the per-tab attempt ledger shared by
// all idempotent design-note and proposal-refresh submissions.
export function createPendingDesignNoteStore(scope: string): PendingDesignNoteStore {
  const inMemoryByKey = new Map<string, { readonly id: string; readonly words: string; readonly storedOnce: boolean }[]>();
  const retiredByKey = new Map<string, Set<string>>();

  function inMemoryFor(key: string) {
    return inMemoryByKey.get(key) ?? [];
  }

  function remember(key: string, attempt: { readonly id: string; readonly words: string }, storedOnce: boolean) {
    const list = inMemoryByKey.get(key) ?? [];
    const index = list.findIndex((item) => item.id === attempt.id);
    if (index === -1) {
      inMemoryByKey.set(key, [...list, { id: attempt.id, words: attempt.words, storedOnce }]);
    } else if (storedOnce && !list[index].storedOnce) {
      inMemoryByKey.set(key, list.map((item, i) => i === index ? { ...item, storedOnce: true } : item));
    }
  }

  function forget(key: string, id: string) {
    const list = inMemoryByKey.get(key);
    if (list === undefined) return;
    const next = list.filter((item) => item.id !== id);
    if (next.length === 0) inMemoryByKey.delete(key);
    else inMemoryByKey.set(key, next);
  }

  function reserve(
    key: string,
    targetWords: string,
    options?: { attempt?: PendingDesignNoteAttempt; allowUnbacked?: boolean },
    unbackedConfirm?: { readonly id: string; readonly words: string },
  ):
    | { readonly attempt: PendingDesignNoteAttempt }
    | { readonly blocked: { readonly id: string; readonly words: string }; readonly liveAttempts: PendingDesignNoteAttempt[] } {
    if (options?.attempt !== undefined) {
      remember(key, options.attempt, options.attempt.durable);
      return { attempt: options.attempt };
    }
    const words = options?.allowUnbacked && unbackedConfirm !== undefined ? unbackedConfirm.words : targetWords;
    const liveAttempts = pendingFor(key);
    const matching = liveAttempts.find((item) => item.words === words);
    if (matching !== undefined) {
      remember(key, matching, matching.durable);
      return { attempt: matching };
    }
    if (options?.allowUnbacked && unbackedConfirm !== undefined) {
      const id = unbackedConfirm.id;
      const durable = savePendingDesignNoteAttempt(scope, key, id, words);
      const attempt: PendingDesignNoteAttempt = { id, words, durable };
      remember(key, attempt, durable);
      return { attempt };
    }
    const id = crypto.randomUUID();
    if (!savePendingDesignNoteAttempt(scope, key, id, words)) {
      return { blocked: { id, words }, liveAttempts };
    }
    const attempt: PendingDesignNoteAttempt = { id, words, durable: true };
    remember(key, attempt, true);
    return { attempt };
  }

  function dismiss(
    key: string,
    attempt: PendingDesignNoteAttempt,
  ): ReturnType<PendingDesignNoteStore["dismiss"]> {
    const storageKey = pendingAttemptKey(scope, key, attempt.id);
    const remembered = inMemoryFor(key).find((item) => item.id === attempt.id);
    const removal = attempt.durable ? removePendingAttemptKey(storageKey, attempt.words) : undefined;
    if (removal === "blocked") return { error: PENDING_DELETE_ERROR, pendingAttempts: pendingFor(key) };
    if (!attempt.durable && remembered?.words !== attempt.words) {
      return { error: PENDING_COPY_CHANGED, pendingAttempts: pendingFor(key) };
    }
    forget(key, attempt.id);
    const pendingAttempts = pendingFor(key);
    const stillStored = !attempt.durable && pendingAttempts.some((item) => item.id === attempt.id && item.durable);
    if (removal === "changed") return { error: PENDING_COPY_CHANGED, pendingAttempts };
    if (stillStored) return { error: PENDING_SAVED_COPY_NOTICE, pendingAttempts };
    return { error: null, pendingAttempts, restore: () => {
      if (attempt.durable) return restoreStoredValue(storageKey, attempt.words);
      const current = readRawSlot(storageKey);
      if ((current.status === "ok" && current.raw !== attempt.words) ||
          inMemoryFor(key).some((item) => item.id === attempt.id && item.words !== attempt.words)) return "newer";
      remember(key, attempt, remembered?.storedOnce === true);
      return "restored";
    } };
  }

  // settle runs only on a definitive server outcome or refusal; never-saved
  // tab retries finish in memory without touching storage or retiredByKey.
  function settle(key: string, attempt: PendingDesignNoteAttempt): boolean {
    const entry = inMemoryFor(key).find((item) => item.id === attempt.id);
    const everStored = entry === undefined || entry.storedOnce;
    forget(key, attempt.id);
    if (!everStored) return true;
    const removed = removePendingDesignNoteAttempt(scope, key, attempt.id);
    if (!removed) {
      let set = retiredByKey.get(key);
      if (set === undefined) {
        set = new Set();
        retiredByKey.set(key, set);
      }
      set.add(attempt.id);
    }
    return removed;
  }

  function liveUnstored(key: string): PendingDesignNoteAttempt[] {
    const retired = retiredByKey.get(key);
    const unstored: PendingDesignNoteAttempt[] = [];
    for (const item of inMemoryFor(key)) {
      if (!retired?.has(item.id) && !isPendingDesignNoteAttemptStored(scope, key, item.id)) {
        unstored.push({ id: item.id, words: item.words, durable: false });
      }
    }
    return unstored;
  }

  function pendingFor(key: string): PendingDesignNoteAttempt[] {
    const retired = retiredByKey.get(key);
    const durable = readPendingDesignNoteAttempts(scope, key, retired);
    const seen = new Set(durable.map((item) => item.id));
    const merged = [...durable];
    for (const item of inMemoryFor(key)) {
      if (!seen.has(item.id) && !retired?.has(item.id)) {
        merged.push({ id: item.id, words: item.words, durable: false });
      }
    }
    return merged;
  }

  function allUnstored(): PendingDesignNoteAttempt[] {
    const out: PendingDesignNoteAttempt[] = [];
    for (const key of inMemoryByKey.keys()) out.push(...liveUnstored(key));
    return out;
  }

  function reset() {
    inMemoryByKey.clear();
    retiredByKey.clear();
  }

  return { remember, forget, reserve, dismiss, settle, liveUnstored, pendingFor, allUnstored, reset };
}

function readRawSlot(key: string): RawReadResult {
  try {
    const raw = window.localStorage.getItem(key);
    return raw === null ? { status: "missing" } : { status: "ok", raw };
  } catch {
    return { status: "blocked" };
  }
}

function isSlotOwned(current: RawReadResult, stored: string | null | undefined): boolean {
  return current.status === "missing" || (current.status === "ok" && current.raw === stored);
}

function readLegacySlot(key: string): LegacyDesignNoteSlot | undefined {
  const current = readRawSlot(key);
  return current.status === "ok" ? { key, stored: current.raw } : undefined;
}
