// The browser saves the person's words and selected files for one failed check.
// A later repair assignment does not change who the person was addressing.
import { draftKey } from "../browser-storage";
import { isPlainObject, type VerificationCheckLocation, type VerificationRepairBuilder } from "../types";

// VerificationReplyDraft keeps the exact recipient and the status of the last
// send. Save "unknown" before dispatch so reopening during an outstanding
// request cannot silently retry it.
export interface VerificationReplyDraft {
  revision: string;
  builder: VerificationRepairBuilder;
  // Keep the label the person saw when opening the draft, even if the service title changes later.
  recipientLabel: string;
  words: string;
  files: readonly File[];
  delivery: "draft" | "unknown";
}

// VerificationReplyContent is the retained edit before the store assigns a revision.
export type VerificationReplyContent = Omit<VerificationReplyDraft, "revision">;

// hasVerificationReplyContent keeps words, files or uncertain delivery available
// for recovery. Opening an empty composer does not reserve the old recipient.
export function hasVerificationReplyContent(edit: VerificationReplyContent): boolean {
  return edit.words !== "" || edit.files.length > 0 || edit.delivery === "unknown";
}

// verificationReplyDraftKey distinguishes one saved check from other checks,
// retries and projects that use the same local browser origin.
export function verificationReplyDraftKey(scope: string, runID: string, check: VerificationCheckLocation): string {
  return verificationReplyRunPrefix(scope, runID) + JSON.stringify([check.scenario_id, check.check_index]).slice(1);
}

// readVerificationReplyDraftKeys finds drafts for the runs shown in Evidence.
// Reading keys keeps saved words and files out of the run picker.
export async function readVerificationReplyDraftKeys(
  scope: string, runIDs: Iterable<string>,
): Promise<ReadonlyMap<string, ReadonlySet<string>>> {
  const db = await openReplyDrafts();
  try {
    return await new Promise<ReadonlyMap<string, ReadonlySet<string>>>((resolve, reject) => {
      const transaction = db.transaction("drafts", "readonly");
      const drafts = transaction.objectStore("drafts");
      const reads = Array.from(runIDs, (runID) => {
        const prefix = verificationReplyRunPrefix(scope, runID);
        return { runID, request: drafts.getAllKeys(IDBKeyRange.bound(prefix, prefix + "\uffff")) };
      });
      transaction.oncomplete = () => {
        const keysByRun = new Map<string, ReadonlySet<string>>();
        for (const { runID, request } of reads) {
          const keys = request.result.filter((key): key is string => typeof key === "string");
          if (keys.length > 0) keysByRun.set(runID, new Set(keys));
        }
        resolve(keysByRun);
      };
      transaction.onabort = () => reject(transaction.error ?? new Error("The browser could not read the saved replies."));
    });
  } finally {
    db.close();
  }
}

// readVerificationReplyDraft opens the last durable edit for this check.
export function readVerificationReplyDraft(key: string): Promise<VerificationReplyDraft | undefined> {
  return withReplyDraft(key, "readonly", (current) => current);
}

// writeVerificationReplyDraft saves or clears an exact edit. Comparing the
// revision in the same transaction protects edits from another tab and keeps
// a confirmed send from clearing a newer edit. The caller keeps any unsaved
// input when the stored revision changed or the browser refuses persistence.
export function writeVerificationReplyDraft(
  key: string,
  expected: string | undefined,
  next: VerificationReplyContent | undefined,
): Promise<{ written: boolean; current: VerificationReplyDraft | undefined }> {
  return withReplyDraft(key, "readwrite", (current, drafts) => {
    if (current?.revision !== expected) return { written: false, current };
    if (next === undefined || !hasVerificationReplyContent(next)) {
      drafts.delete(key);
      return { written: true, current: undefined };
    }
    const saved: VerificationReplyDraft = { ...next, revision: crypto.randomUUID() };
    drafts.put(saved, key);
    return { written: true, current: saved };
  });
}

// discardVerificationReplyDraft lets the reader close when the displayed draft
// is gone. A different saved revision stays available to the tab that owns it.
export async function discardVerificationReplyDraft(key: string, revision: string | undefined): Promise<boolean> {
  const result = await writeVerificationReplyDraft(key, revision, undefined);
  return result.written || result.current === undefined;
}

// withReplyDraft resolves only after the browser commits the transaction. It
// stores File objects directly so the largest accepted attachment fits without
// base64 strings or separate text and file writes.
async function withReplyDraft<T>(
  key: string,
  mode: "readonly" | "readwrite",
  use: (current: VerificationReplyDraft | undefined, drafts: IDBObjectStore) => T,
): Promise<T> {
  const db = await openReplyDrafts();
  try {
    return await new Promise<T>((resolve, reject) => {
      const transaction = db.transaction("drafts", mode);
      const drafts = transaction.objectStore("drafts");
      const read = drafts.get(key);
      let result: T;
      transaction.oncomplete = () => resolve(result);
      transaction.onabort = () => reject(transaction.error ?? new Error("The browser could not save the reply draft."));
      read.onsuccess = () => {
        try {
          result = use(decodeReplyDraft(read.result), drafts);
        } catch (error) {
          reject(error);
          transaction.abort();
        }
      };
    });
  } finally {
    db.close();
  }
}

// verificationReplyRunPrefix is the shared key prefix for a run's saved checks.
function verificationReplyRunPrefix(scope: string, runID: string): string {
  return draftKey(scope, `verification-reply.[${JSON.stringify(runID)},`);
}

// openReplyDrafts opens the browser's store without reading any draft contents.
function openReplyDrafts(): Promise<IDBDatabase> {
  return new Promise((resolve, reject) => {
    const request = indexedDB.open("highbay-verification-replies", 1);
    request.onupgradeneeded = () => { request.result.createObjectStore("drafts"); };
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
  });
}

// decodeReplyDraft restores complete drafts and leaves unreadable records in storage.
function decodeReplyDraft(value: unknown): VerificationReplyDraft | undefined {
  if (value === undefined) return;
  if (!isPlainObject(value) || typeof value.revision !== "string" ||
      typeof value.recipientLabel !== "string" || value.recipientLabel === "" || typeof value.words !== "string" ||
      (value.delivery !== "draft" && value.delivery !== "unknown") || !Array.isArray(value.files) ||
      !value.files.every((file): file is File => file instanceof File) || !isPlainObject(value.builder) ||
      typeof value.builder.handle !== "string" || typeof value.builder.service_key !== "string" ||
      typeof value.builder.generation !== "string") {
    throw new Error("The browser could not read the saved reply draft.");
  }
  const { handle, service_key, generation } = value.builder;
  return {
    revision: value.revision,
    recipientLabel: value.recipientLabel,
    words: value.words,
    files: value.files,
    delivery: value.delivery,
    builder: { handle, service_key, generation },
  };
}
