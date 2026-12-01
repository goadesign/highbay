// unsent.ts keeps track of the words the user wrote in the Studio and did
// not send yet: a first goal, a new change, an answer to a decision, a
// change asked for on a step, a question about the system's diagram. While
// any part holds such words, the browser asks before the page is left or
// reloaded, and the page can list them (when the session ends, so that the
// user can copy them) or hold a new link until they are dealt with.

import { useEffect } from "react";

// UnsentDraft is words written and not sent, with what they are.
export interface UnsentDraft {
  readonly label: string;
  readonly words: string;
}

// drafts holds each part's unsent words by the part's own key.
const drafts = new Map<symbol, UnsentDraft>();

// listeners are told when the Studio starts or stops holding unsent words;
// held is whether it did when they were last told.
const listeners = new Set<() => void>();
let held = false;

// onUnsentChange calls listener each time the Studio starts or stops
// holding words not sent, so that the page can offer what waits for them
// (a new link, an update) again; it returns the call that stops it.
export function onUnsentChange(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

// tell tells the listeners, once the changes under way are done, when
// whether the Studio holds words not sent changed.
function tell(): void {
  queueMicrotask(() => {
    const now = drafts.size > 0;
    if (now !== held) {
      held = now;
      for (const listener of listeners) {
        listener();
      }
    }
  });
}

// unsentDrafts lists the words the user wrote in the Studio and did not
// send, in the order the parts started holding them.
export function unsentDrafts(): readonly UnsentDraft[] {
  return [...drafts.values()];
}

// forgetUnsentDrafts stops holding the words the Studio's parts hold, when
// the user chose to discard them (to open a new link): the page no longer
// lists them or warns about them. A part that changes its words again holds
// them again.
export function forgetUnsentDrafts(): void {
  drafts.clear();
  window.removeEventListener("beforeunload", warnBeforeLeaving);
  tell();
}

// warnBeforeLeaving asks the browser to confirm leaving the page while any
// part of the Studio holds words not sent.
function warnBeforeLeaving(event: BeforeUnloadEvent): void {
  if (drafts.size > 0) {
    event.preventDefault();
  }
}

// useUnsentDraft records the calling part's words, named by label, while
// they are not blank; the browser warns before leaving the page as long as
// one part holds words.
export function useUnsentDraft(label: string, words: string): void {
  const unsent = words.trim() !== "";
  useEffect(() => {
    if (!unsent) {
      return;
    }
    const key = Symbol(label);
    drafts.set(key, { label, words: words.trim() });
    if (drafts.size === 1) {
      window.addEventListener("beforeunload", warnBeforeLeaving);
    }
    tell();
    return () => {
      drafts.delete(key);
      if (drafts.size === 0) {
        window.removeEventListener("beforeunload", warnBeforeLeaving);
      }
      tell();
    };
  }, [unsent, label, words]);
}
