// The browser keeps unsent text and the exact retry until the server accepts it.
import type { Outcome } from "../../transport";
import { isDesignTextOrigin, isPlainObject, type DesignTextOrigin, type DesignUpdate, type Operations } from "../../types";

type SubmitDocument = Operations["submit_design_update"]["request"];

interface Draft {
  changeID: string;
  path: string;
  base: DesignTextOrigin;
  markdown: string;
  attempt?: { key: string; markdown: string };
  accepted?: string;
  advance?: (base: DesignTextOrigin) => void;
}

const storageKey = "highbay.document-drafts";
const quietEditMS = 600;

/** keepDocumentDrafts preserves edits during a read refresh, retry, or navigation. */
export function keepDocumentDrafts({
  submit, available, changed, refresh,
}: {
  submit: (input: SubmitDocument) => Promise<Outcome<DesignUpdate>>;
  available: () => boolean;
  changed: () => void;
  refresh: () => void;
}) {
  const drafts = readDrafts();
  const timers = new Map<string, number>();
  const sending = new Set<Draft>();
  const errors = new Map<string, string>();

  const schedule = (key: string) => {
    window.clearTimeout(timers.get(key));
    timers.set(key, window.setTimeout(() => {
      timers.delete(key);
      void flush(key);
    }, quietEditMS));
  };

  async function flush(key: string) {
    const draft = drafts.get(key);
    if (draft === undefined || sending.has(draft) || draft.accepted !== undefined || !available()) return;
    const attempt = draft.attempt ?? { key: crypto.randomUUID(), markdown: draft.markdown };
    draft.attempt = attempt;
    sending.add(draft);
    errors.delete(key);
    persist();
    changed();
    const result = await submit({
      change_id: draft.changeID, path: draft.path, base: draft.base, markdown: attempt.markdown, idempotency_key: attempt.key,
    });
    sending.delete(draft);
    if (drafts.get(key) !== draft) return;
    if (!result.ok) {
      errors.set(key, result.message);
      if (result.status === 409 || result.status === 422) draft.attempt = undefined;
    } else {
      draft.attempt = undefined;
      draft.base = { from: { kind: "update", update_id: result.result.update_id } };
      draft.advance?.(draft.base);
      if (draft.markdown === attempt.markdown) draft.accepted = result.result.update_id;
      else schedule(key);
      refresh();
    }
    persist();
    changed();
  }

  function read(changeID: string, path: string, base: DesignTextOrigin, markdown: string) {
    const key = draftKey(changeID, path);
    const draft = drafts.get(key);
    let nextBase = draft?.base ?? base;
    const advance = (accepted: DesignTextOrigin) => { nextBase = accepted; };
    return {
      markdown: draft?.markdown ?? markdown,
      finish: () => {
        window.clearTimeout(timers.get(key));
        timers.delete(key);
        void flush(key);
      },
      write: (next: string) => {
        const current = drafts.get(key);
        if ((current?.markdown ?? markdown) === next) return;
        if (current === undefined) drafts.set(key, { changeID, path, base: nextBase, markdown: next, advance });
        else {
          current.markdown = next;
          current.accepted = undefined;
          current.advance = advance;
        }
        persist();
        schedule(key);
        changed();
      },
    };
  }

  /** observe drops the local copy after the saved update is present in the change read. */
  function observe(changeID: string, updates: readonly DesignUpdate[]) {
    for (const [key, draft] of drafts) {
      if (draft.changeID === changeID && updates.some((item) => item.update_id === draft.accepted)) {
        drafts.delete(key);
        errors.delete(key);
        persist();
      }
    }
  }

  function resume() {
    for (const [key, draft] of drafts) {
      if (draft.accepted === undefined && !sending.has(draft) && !timers.has(key) && !errors.has(key)) schedule(key);
    }
  }

  function status(changeID: string, path: string) {
    const key = draftKey(changeID, path);
    const draft = drafts.get(key);
    return {
      sending: draft !== undefined && sending.has(draft),
      accepted: draft?.accepted !== undefined,
      error: errors.get(key) ?? null,
      retry: () => void flush(key),
    };
  }

  /** discard removes the tab's working drafts after the user chooses to open a different sign-in link. */
  function discard() {
    for (const timer of timers.values()) window.clearTimeout(timer);
    timers.clear();
    drafts.clear();
    errors.clear();
    persist();
  }

  function persist() {
    try {
      if (drafts.size === 0) window.sessionStorage.removeItem(storageKey);
      else window.sessionStorage.setItem(storageKey, JSON.stringify([...drafts.values()]));
    } catch {
      // Editing remains available in the current tab if tab storage is unavailable.
    }
  }

  function hasUnsent(changeID: string, file?: string) {
    return [...drafts.values()].some((draft) =>
      draft.changeID === changeID && (file === undefined || draft.path === file) && draft.accepted === undefined);
  }

  return { read, observe, status, resume, discard, hasUnsent, unsent: () => [...drafts.values()].filter(({ accepted }) => accepted === undefined).map(({ markdown }) => markdown) };
}

/** draftKey distinguishes the same document in two changes. */
function draftKey(changeID: string, path: string) {
  return JSON.stringify([changeID, path]);
}

/** readDrafts restores only known document bodies and exact accepted bases. */
function readDrafts(): Map<string, Draft> {
  const drafts = new Map<string, Draft>();
  try {
    const stored: unknown = JSON.parse(window.sessionStorage.getItem(storageKey) ?? "[]");
    if (!Array.isArray(stored)) return drafts;
    for (const raw of stored) {
      if (!isPlainObject(raw) || typeof raw.changeID !== "string" || typeof raw.path !== "string" ||
        typeof raw.markdown !== "string" || !isDesignTextOrigin(raw.base)) continue;
      const attempt = isPlainObject(raw.attempt) && typeof raw.attempt.key === "string" && typeof raw.attempt.markdown === "string" ?
        { key: raw.attempt.key, markdown: raw.attempt.markdown } : undefined;
      drafts.set(draftKey(raw.changeID, raw.path), {
        changeID: raw.changeID, path: raw.path, base: raw.base, markdown: raw.markdown,
        attempt, accepted: typeof raw.accepted === "string" ? raw.accepted : undefined,
      });
    }
  } catch {
    // A malformed draft cannot become a save request.
  }
  return drafts;
}
