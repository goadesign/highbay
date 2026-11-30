// unsent.ts warns the user before they leave or reload the page while words
// they wrote in the Studio are not sent yet: a first goal, a new change, an
// answer to a decision, a change asked for on a step, a question about the
// system's diagram. The browser asks whether to leave; nothing is saved.

import { useEffect } from "react";

// unsentDrafts counts the parts of the Studio that hold words not sent.
let unsentDrafts = 0;

// warnBeforeLeaving asks the browser to confirm leaving the page while any
// part of the Studio holds words not sent.
function warnBeforeLeaving(event: BeforeUnloadEvent): void {
  if (unsentDrafts > 0) {
    event.preventDefault();
  }
}

// useUnsentDraft counts the calling part of the Studio as holding words not
// sent while unsent is true. The browser warns before leaving the page as
// long as one part does.
export function useUnsentDraft(unsent: boolean): void {
  useEffect(() => {
    if (!unsent) {
      return;
    }
    unsentDrafts += 1;
    if (unsentDrafts === 1) {
      window.addEventListener("beforeunload", warnBeforeLeaving);
    }
    return () => {
      unsentDrafts -= 1;
      if (unsentDrafts === 0) {
        window.removeEventListener("beforeunload", warnBeforeLeaving);
      }
    };
  }, [unsent]);
}
