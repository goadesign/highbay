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
import { draftKey, saveStoredValue } from "../browser-storage";
import type { DesignNoteContext } from "../workspace-route";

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

// isDesignNoteAtRisk reports whether closing, switching, or reloading now would
// lose unsaved draft text or an unconfirmed send whose retry ID is only in memory.
export function isDesignNoteAtRisk(
  addressKey: string,
  words: string,
  inMemoryPending: readonly PendingDesignNoteAttempt[],
  baseline: string,
): boolean {
  return !isDesignNoteDraftSaved(addressKey, words, baseline) || inMemoryPending.some((attempt) => !attempt.durable);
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

// readPendingDesignNoteAttempts lists every durable unresolved attempt for one
// exact note address, skipping IDs already retired in memory when removal failed.
export function readPendingDesignNoteAttempts(
  scope: string,
  addressKey: string,
  retiredIDs?: ReadonlySet<string>,
): PendingDesignNoteAttempt[] {
  const prefix = pendingAttemptPrefix(scope, addressKey);
  const attempts: PendingDesignNoteAttempt[] = [];
  try {
    const storage = window.localStorage;
    for (let i = 0; i < storage.length; i++) {
      const key = storage.key(i);
      if (key === null || !key.startsWith(prefix)) continue;
      const id = key.slice(prefix.length);
      if (id === "" || id.includes(":") || retiredIDs?.has(id)) continue;
      const words = storage.getItem(key);
      if (words !== null && words !== "") attempts.push({ id, words, durable: true });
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
  return current.status === "ok" && current.raw !== "";
}

// removePendingDesignNoteAttempt atomically deletes only this attempt's entry
// once the server returns a definitive outcome/refusal or the person dismisses it.
export function removePendingDesignNoteAttempt(scope: string, addressKey: string, id: string): boolean {
  const key = pendingAttemptKey(scope, addressKey, id);
  const current = readRawSlot(key);
  if (current.status === "missing") return true;
  if (current.status === "blocked") return false;
  return saveStoredValue(key, null);
}

// removePendingAttemptKeyIfUnchanged deletes one explicit pending-request key
// from EarlierCorrectionDrafts only when it still holds the displayed text.
export function removePendingAttemptKeyIfUnchanged(key: string, expectedWords: string): boolean {
  const current = readRawSlot(key);
  if (current.status === "missing") return true;
  if (current.status === "blocked") return false;
  if (current.raw !== expectedWords) return true;
  return saveStoredValue(key, null);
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
    const noun = note.context.kind === "correction" ? "correction" : "request";
    parts.push(`Your earlier ${noun} wasn’t confirmed and isn’t saved in this browser. Retry in this tab without reloading.`);
  }
  if (note.legacyRetry !== undefined) {
    parts.push(note.context.kind === "correction"
      ? "An earlier correction from a previous version may already have been saved. Check saved corrections before saving again."
      : "An earlier change request from a previous version may already have been saved. Check History before sending again.");
  }
  return parts.length === 0 ? undefined : parts.join(" ");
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
