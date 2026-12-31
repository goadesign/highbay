// Shared browser storage for DesignNote drafts and their exact submission IDs.
//
// Each structured entry uses one versioned address (`highbay.<scope>.v2:<suffix>`)
// storing `{ words, submission? }` with a single copy of the text. Every non-text
// server field (change, revision, target, and brief replaces) is already in the
// address key, so `submission` is bound to that exact address and `words` without
// duplicating the payload. Legacy plaintext keys stay verbatim on read so user
// text resembling JSON is never misparsed or silently rewritten.
//
// Concurrency boundary: each localStorage call is atomic per origin, while
// read-check-write across tabs is not. Compare-against-last-observed guards
// sequential stale edits/clears/sends, and storage-event checks warn a tab that
// lost a simultaneous write while protecting Copy, Cancel/close, and reload.
import { draftKey, saveStoredValue } from "../browser-storage";
import type { DesignNoteContext } from "../workspace-route";

// DesignNoteSaveProblem explains why a tab kept words only in memory or left a
// newer saved draft intact in browser storage.
export type DesignNoteSaveProblem = "changed" | "storage" | "clear_changed" | "clear_storage";

// StoredDesignNoteEntry is the decoded payload of one design-note slot.
export interface StoredDesignNoteEntry {
  readonly words: string;
  readonly submission?: string;
}

// LegacyDesignNoteSlot remembers an exact pre-v2 storage entry so it is removed
// only if unchanged after save or send.
export interface LegacyDesignNoteSlot {
  readonly key: string;
  readonly stored: string;
}

// DesignNoteStorageState is the persistence state owned by one open editor.
export interface DesignNoteStorageState {
  // submission is the exact idempotency_key for this key and words; cleared on any edit.
  readonly submission?: string;
  // retiredSubmission holds a settled ID whose storage write/removal failed so a
  // deliberate resubmit never reuses the stale ID still sitting in storage.
  readonly retiredSubmission?: string;
  // stored is the exact raw localStorage string last read or written at key
  // (null when empty, undefined when storage is blocked or malformed).
  readonly stored?: string | null;
  // legacy carries a pre-v2 plaintext draft read-only until edited or sent.
  readonly legacy?: LegacyDesignNoteSlot;
  // legacyRetry carries a retired pre-v2 bare retry ID to warn before resending.
  readonly legacyRetry?: LegacyDesignNoteSlot;
  // saveProblem explains why localStorage was not updated.
  readonly saveProblem?: DesignNoteSaveProblem;
}

// DesignNoteReadResult distinguishes valid, malformed, missing, and blocked slots.
export type DesignNoteReadResult =
  | { readonly status: "ok"; readonly raw: string; readonly entry: StoredDesignNoteEntry }
  | { readonly status: "invalid"; readonly raw: string }
  | { readonly status: "missing" }
  | { readonly status: "blocked" };

const VERSION_TAG = "v2:";

// designNoteStorageKey applies the single v2 discriminator to any scoped note key.
export function designNoteStorageKey(scope: string, addressKey: string): string {
  const prefix = draftKey(scope, "");
  const suffix = addressKey.startsWith(prefix) ? addressKey.slice(prefix.length) : addressKey;
  return suffix.startsWith(VERSION_TAG) ? prefix + suffix : draftKey(scope, VERSION_TAG) + suffix;
}

// stripDesignNoteVersion removes the v2 discriminator so one filter classifies
// both legacy plaintext and v2 structured entries.
export function stripDesignNoteVersion(scope: string, key: string): string {
  const versioned = draftKey(scope, VERSION_TAG);
  return key.startsWith(versioned) ? draftKey(scope, "") + key.slice(versioned.length) : key;
}

// legacyPublishedRetryKey returns the retired bare-ID key for the two published
// idempotent endpoints on main; chat questions have no legacy retry key.
export function legacyPublishedRetryKey(
  scope: string,
  context: DesignNoteContext,
  legacyDraftKey: string,
): string | undefined {
  if (context.kind === "correction") return draftKey(scope, "brief-correction-submission:") + legacyDraftKey;
  if (context.kind === "proposal_feedback" && context.mode === "request") {
    return draftKey(scope, "proposal-request-submission:") + legacyDraftKey;
  }
  return undefined;
}

// readDesignNoteEntry is the single reader for the editor and EarlierCorrectionDrafts.
// Versioned keys decode strictly as JSON (reporting malformed JSON as "invalid");
// legacy keys return raw text verbatim so JSON-looking text is never misparsed.
export function readDesignNoteEntry(scope: string, key: string): DesignNoteReadResult {
  let raw: string | null;
  try {
    raw = window.localStorage.getItem(key);
  } catch {
    return { status: "blocked" };
  }
  if (raw === null) return { status: "missing" };
  if (!key.startsWith(draftKey(scope, VERSION_TAG))) {
    return { status: "ok", raw, entry: { words: raw } };
  }
  const parsed = decodeVersionedEntry(raw);
  return parsed === null ? { status: "invalid", raw } : { status: "ok", raw, entry: parsed };
}

// readDesignNoteWords returns non-empty draft text for EarlierCorrectionDrafts.
export function readDesignNoteWords(scope: string, key: string): string | null {
  const result = readDesignNoteEntry(scope, key);
  return result.status === "ok" && result.entry.words !== "" ? result.entry.words : null;
}

// openDesignNoteEntry reads v2 or falls back read-only to a published legacy
// plaintext draft without writing on open. A malformed v2 slot stays untouched.
export function openDesignNoteEntry(
  scope: string,
  key: string,
  initialWords: string,
  legacyDraftKey?: string,
  legacyRetryKey?: string,
): { words: string } & DesignNoteStorageState {
  const legacyRetry = legacyRetryKey === undefined ? undefined : readLegacySlot(legacyRetryKey);
  const current = readDesignNoteEntry(scope, key);
  if (current.status === "blocked") return { words: initialWords, stored: undefined, legacyRetry };
  if (current.status === "invalid") return { words: initialWords, stored: undefined, saveProblem: "changed", legacyRetry };
  if (current.status === "ok") {
    return { words: current.entry.words, submission: current.entry.submission, stored: current.raw, legacyRetry };
  }
  const legacy = legacyDraftKey === undefined ? undefined : readLegacySlot(legacyDraftKey);
  return legacy !== undefined
    ? { words: legacy.stored, stored: null, legacy, legacyRetry }
    : { words: initialWords, stored: null, legacyRetry };
}

// editDesignNoteEntry writes deliberate edits only when the slot is empty or
// still matches what this tab last observed; changing text clears submission ID.
export function editDesignNoteEntry(
  scope: string,
  key: string,
  previousWords: string,
  nextWords: string,
  state: DesignNoteStorageState,
): DesignNoteStorageState {
  const submission = nextWords === previousWords ? state.submission : undefined;
  const current = readDesignNoteEntry(scope, key);
  if (current.status === "blocked") {
    return storageState(state, { submission, saveProblem: nextWords === "" ? "clear_storage" : "storage" });
  }
  if (nextWords === "") {
    if (current.status === "missing") {
      const legacy = clearLegacy(state.legacy);
      return storageState(state, {
        submission, retiredSubmission: undefined, stored: null, legacy,
        saveProblem: legacy !== undefined ? "clear_storage" : undefined,
      });
    }
    if (!isSlotOwned(current, state.stored)) return storageState(state, { submission, saveProblem: "clear_changed" });
    if (!saveStoredValue(key, null)) return storageState(state, { submission, saveProblem: "clear_storage" });
    const legacy = clearLegacy(state.legacy);
    return storageState(state, {
      submission, retiredSubmission: undefined, stored: null, legacy,
      saveProblem: legacy !== undefined ? "clear_storage" : undefined,
    });
  }
  if (!isSlotOwned(current, state.stored)) return storageState(state, { submission, saveProblem: "changed" });
  const encoded = encodeEntry(nextWords, submission);
  if (!saveStoredValue(key, encoded)) return storageState(state, { submission, saveProblem: "storage" });
  return storageState(state, { submission, retiredSubmission: undefined, stored: encoded, legacy: clearLegacy(state.legacy), saveProblem: undefined });
}

// beginDesignNoteSubmission reuses the exact ID for (key, words) or allocates a
// fresh UUID, never reusing an ID bound to different words or a retired settled ID.
export function beginDesignNoteSubmission(
  scope: string,
  key: string,
  words: string,
  state: DesignNoteStorageState,
): { idempotencyKey: string; submittedStored?: string; next: DesignNoteStorageState } {
  const current = readDesignNoteEntry(scope, key);
  const storedID = current.status === "ok" && current.entry.words === words
    && current.entry.submission !== state.retiredSubmission ? current.entry.submission : undefined;
  const idempotencyKey = state.submission ?? storedID ?? crypto.randomUUID();
  if (current.status === "ok" && current.entry.words === words && current.entry.submission === idempotencyKey) {
    return {
      idempotencyKey,
      submittedStored: current.raw,
      next: storageState(state, { submission: idempotencyKey, stored: current.raw, legacy: clearLegacy(state.legacy), saveProblem: undefined }),
    };
  }
  if (!isSlotOwned(current, state.stored)) {
    return { idempotencyKey, submittedStored: undefined, next: storageState(state, { submission: idempotencyKey }) };
  }
  const encoded = encodeEntry(words, idempotencyKey);
  if (!saveStoredValue(key, encoded)) {
    return { idempotencyKey, submittedStored: undefined, next: storageState(state, { submission: idempotencyKey }) };
  }
  return {
    idempotencyKey,
    submittedStored: encoded,
    next: storageState(state, {
      submission: idempotencyKey, retiredSubmission: undefined, stored: encoded, legacy: clearLegacy(state.legacy), saveProblem: undefined,
    }),
  };
}

// settleDesignNoteSubmission finishes a confirmed idempotent reply, removing or
// stripping submission only if storage still holds submittedStored (never writing
// back into a newly empty, changed, or invalid slot).
export function settleDesignNoteSubmission(
  scope: string,
  key: string,
  words: string,
  submittedStored: string | undefined,
  clearDraft: boolean,
  legacy?: LegacyDesignNoteSlot,
  legacyRetry?: LegacyDesignNoteSlot,
): { stored?: string | null; legacy?: LegacyDesignNoteSlot; legacyRetry?: LegacyDesignNoteSlot; writeFailed: boolean } {
  let stored: string | null | undefined;
  let writeFailed = false;
  if (submittedStored !== undefined) {
    const current = readDesignNoteEntry(scope, key);
    if (current.status === "blocked") {
      writeFailed = true;
    } else if (current.status === "ok" && current.raw === submittedStored) {
      const nextRaw = clearDraft || words === "" ? null : encodeEntry(words);
      if (saveStoredValue(key, nextRaw)) stored = nextRaw;
      else writeFailed = true;
    }
  }
  return {
    stored,
    legacy: clearDraft ? clearLegacy(legacy) : legacy,
    legacyRetry: clearLegacy(legacyRetry),
    writeFailed,
  };
}

// clearSavedDesignNote removes a sent non-idempotent note (Ask / Inspection)
// only when its slot still holds the exact string this tab last observed.
export function clearSavedDesignNote(
  scope: string,
  key: string,
  stored: string | null | undefined,
  legacy?: LegacyDesignNoteSlot,
): void {
  if (stored !== null && stored !== undefined) {
    const current = readDesignNoteEntry(scope, key);
    if (current.status === "ok" && current.raw === stored) saveStoredValue(key, null);
  }
  clearLegacy(legacy);
}

// isDesignNoteSavedInStorage reports whether reloading now restores visible words.
export function isDesignNoteSavedInStorage(
  scope: string,
  key: string,
  words: string,
  legacy?: LegacyDesignNoteSlot,
): boolean {
  if (words === "") return true;
  const current = readDesignNoteEntry(scope, key);
  if (current.status === "ok" && current.entry.words === words) return true;
  if (legacy === undefined) return false;
  const old = readDesignNoteEntry(scope, legacy.key);
  return old.status === "ok" && old.entry.words === words;
}

// designNoteSaveNotice formats non-blocking status text when browser storage
// diverged, failed, or holds a retired bare retry ID from a previous version.
export function designNoteSaveNotice(
  note: Pick<DesignNoteStorageState, "saveProblem" | "legacyRetry"> & { readonly context: DesignNoteContext; readonly words: string },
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
  if (note.legacyRetry !== undefined) {
    parts.push(note.context.kind === "correction"
      ? "An earlier correction from a previous version may already have been saved. Check saved corrections before saving again."
      : "An earlier change request from a previous version may already have been saved. Check History before sending again.");
  }
  return parts.length === 0 ? undefined : parts.join(" ");
}

function isSlotOwned(current: DesignNoteReadResult, stored: string | null | undefined): boolean {
  return current.status === "missing" || (current.status === "ok" && current.raw === stored);
}

function encodeEntry(words: string, submission?: string): string {
  return JSON.stringify(submission === undefined ? { words } : { words, submission });
}

function storageState(state: DesignNoteStorageState, patch: Partial<DesignNoteStorageState>): DesignNoteStorageState {
  return {
    submission: "submission" in patch ? patch.submission : state.submission,
    retiredSubmission: "retiredSubmission" in patch ? patch.retiredSubmission : state.retiredSubmission,
    stored: "stored" in patch ? patch.stored : state.stored,
    legacy: "legacy" in patch ? patch.legacy : state.legacy,
    legacyRetry: "legacyRetry" in patch ? patch.legacyRetry : state.legacyRetry,
    saveProblem: "saveProblem" in patch ? patch.saveProblem : state.saveProblem,
  };
}

function decodeVersionedEntry(raw: string): StoredDesignNoteEntry | null {
  try {
    const parsed: unknown = JSON.parse(raw);
    if (parsed === null || typeof parsed !== "object" || !("words" in parsed) || typeof parsed.words !== "string") return null;
    const submission = "submission" in parsed ? parsed.submission : undefined;
    if (submission !== undefined && (typeof submission !== "string" || submission === "")) return null;
    return submission === undefined ? { words: parsed.words } : { words: parsed.words, submission };
  } catch {
    return null;
  }
}

function readLegacySlot(key: string): LegacyDesignNoteSlot | undefined {
  try {
    const raw = window.localStorage.getItem(key);
    return raw === null ? undefined : { key, stored: raw };
  } catch {
    return undefined;
  }
}

function clearLegacy(slot?: LegacyDesignNoteSlot): LegacyDesignNoteSlot | undefined {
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
