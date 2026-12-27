// The browser keeps unsent text and the exact retry until the server accepts it.
import { draftKey as projectDraftKey } from "../../browser-storage";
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
  paused?: boolean;
  advance?: (base: DesignTextOrigin) => void;
}

const quietEditMS = 600;

/** keepDocumentDrafts preserves edits during a read refresh, retry, or navigation. */
export function keepDocumentDrafts({
  draftScope, submit, available, changed, refresh,
}: {
  draftScope: string;
  submit: (input: SubmitDocument) => Promise<Outcome<DesignUpdate>>;
  available: () => boolean;
  changed: () => void;
  refresh: () => void;
}) {
  const storageKey = projectDraftKey(draftScope, "document-drafts");
  const drafts = readDrafts(storageKey);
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
    if (draft === undefined || draft.paused || sending.has(draft) || draft.accepted !== undefined || !available()) return;
    const retry = draft.attempt !== undefined;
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
      // Session and build refusals happen before the edit reaches its handler.
      // An earlier attempt with this key can still have been delivered.
      const refusedBeforeEdit = result.kind === "session" || result.kind === "reload";
      if (refusedBeforeEdit ? !retry : result.status === 409 || result.status === 422) {
        draft.attempt = undefined;
      }
    } else {
      draft.attempt = undefined;
      draft.base = { from: { kind: "update", update_id: result.result.update_id } };
      draft.advance?.(draft.base);
      if (draft.markdown === attempt.markdown) draft.accepted = result.result.update_id;
      else if (!draft.paused) schedule(key);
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
          current.paused = undefined;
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
      if (!draft.paused && draft.accepted === undefined && !sending.has(draft) && !timers.has(key) && !errors.has(key)) schedule(key);
    }
  }

  function status(changeID: string, path: string) {
    const key = draftKey(changeID, path);
    const draft = drafts.get(key);
    return {
      sending: draft !== undefined && sending.has(draft),
      accepted: draft?.accepted !== undefined,
      error: errors.get(key) ?? null,
      paused: draft?.paused === true && draft.accepted === undefined && !sending.has(draft),
      retry: () => {
        if (draft !== undefined) draft.paused = undefined;
        void flush(key);
      },
    };
  }

  // A link can move focus and trigger a workspace refresh. Neither event is
  // consent to send the text that was waiting for its autosave timer.
  function pause() {
    for (const timer of timers.values()) window.clearTimeout(timer);
    timers.clear();
    for (const draft of drafts.values()) {
      if (draft.accepted === undefined) draft.paused = true;
    }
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

  // Keep the edited words from this document when the exact local edit
  // could not be restored from the current tab's storage.
  function documentTextAtRisk(): string[] {
    const restored = readDrafts(storageKey);
    return [...drafts].flatMap(([key, draft]) => {
      if (draft.accepted !== undefined) return [];
      const saved = restored.get(key);
      const base = draft.base.from;
      const savedBase = saved?.base.from;
      const sameBase = base.kind === "revision"
        ? savedBase?.kind === "revision" && savedBase.request_revision === base.request_revision
        : savedBase?.kind === "update" && savedBase.update_id === base.update_id;
      const restoresEdit = sameBase && saved?.markdown === draft.markdown && saved.attempt?.key === draft.attempt?.key;
      return restoresEdit ? [] : [draft.markdown];
    });
  }

  return { read, observe, status, resume, pause, hasUnsent, documentTextAtRisk,
    unsent: () => [...drafts.values()].filter(({ accepted }) => accepted === undefined).map(({ markdown }) => markdown) };
}

/** draftKey distinguishes the same document in two changes. */
function draftKey(changeID: string, path: string) {
  return JSON.stringify([changeID, path]);
}

/** readDrafts restores only known document bodies and exact accepted bases. */
function readDrafts(storageKey: string): Map<string, Draft> {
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
        attempt, paused: raw.paused === true, accepted: typeof raw.accepted === "string" ? raw.accepted : undefined,
      });
    }
  } catch {
    // A malformed draft cannot become a save request.
  }
  return drafts;
}
