// new-change.tsx renders the form in the Workstreams drawer where the user
// asks the Architect for a new change in their own words, beside the
// changes already planned or built. The Architect drafts it as a Change
// Card of its own, which the drawer lists once it is saved.

import React, { useId, useState } from "react";
import { Button } from "../components/shadcn";
import { useUnsentDraft } from "./unsent";

// NewChange is the request for a new change as the Studio frame keeps it,
// so that closing and opening the Workstreams drawer neither forgets it nor
// sends it twice, with what the drawer can do with it. composing is true
// while its form is open; draft is the words written; sending is true while
// the Architect is being sent them, when they cannot be edited, cancelled
// or sent again; failure says why the last send was refused, with the words
// kept.
export interface NewChange {
  // sendable is false while the page takes no request (while what the
  // Studio shows may be stale): the form keeps the words and sends none.
  readonly sendable: boolean;
  readonly composing: boolean;
  readonly draft: string;
  readonly sending: boolean;
  readonly failure?: string;
  // compose opens the form.
  compose(): void;
  // edit keeps the words as the user writes them.
  edit(text: string): void;
  // send sends the words; once they are taken the form closes empty.
  send(request: string): void;
  // cancel closes the form and forgets the words and the last refusal.
  cancel(): void;
}

// NewChangeState is a NewChange without what can be done with it.
type NewChangeState = Pick<NewChange, "composing" | "draft" | "sending" | "failure">;

// closedNewChange is the request before the user starts one, and after it
// is taken or cancelled.
const closedNewChange: NewChangeState = { composing: false, draft: "", sending: false };

// useNewChange keeps the request for a new change for the Studio frame,
// sending it with onNewChange. The words written count as unsent until they
// are taken or cancelled.
export function useNewChange(onNewChange: ((request: string) => Promise<void> | void) | undefined): NewChange {
  const [state, setState] = useState<NewChangeState>(closedNewChange);
  useUnsentDraft("New change request", state.draft);
  return {
    ...state,
    sendable: onNewChange !== undefined,
    compose: () => setState((last) => ({ ...last, composing: true })),
    edit: (text) => setState((last) => ({ ...last, draft: text })),
    send: (request) => {
      if (onNewChange === undefined || state.sending) {
        return;
      }
      setState((last) => ({ composing: last.composing, draft: last.draft, sending: true }));
      void (async () => {
        try {
          await onNewChange(request);
          setState(closedNewChange);
        } catch (problem) {
          const failure = problem instanceof Error ? problem.message : String(problem);
          setState((last) => ({ ...last, sending: false, failure }));
        }
      })();
    },
    cancel: () => setState(closedNewChange),
  };
}

// NewChangeForm asks for the new change the frame keeps in request.
export function NewChangeForm({ request: change }: { request: NewChange }) {
  const { draft, sending, failure, sendable } = change;
  const fieldId = useId();
  const request = draft.trim();
  return (
    <form
      className="studio-new-change-form"
      onSubmit={(event) => {
        event.preventDefault();
        if (request !== "" && !sending) {
          change.send(request);
        }
      }}
    >
      <label className="studio-change-detail" htmlFor={fieldId}>
        Describe the new change in your own words. The Architect drafts it as a separate change you review and agree
        to on its own.
      </label>
      <textarea
        id={fieldId}
        className="highbay-input studio-new-change-text"
        rows={4}
        value={draft}
        readOnly={sending}
        onChange={(event) => change.edit(event.target.value)}
        onKeyDown={(event) => {
          // Cmd+Enter or Ctrl+Enter sends, as in the composer.
          if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
            event.preventDefault();
            event.currentTarget.form?.requestSubmit();
          }
        }}
      />
      {sending && (
        <p className="studio-change-detail studio-new-change-sending" role="status">
          Sending to the Architect…
        </p>
      )}
      {failure !== undefined && !sending && (
        <p className="studio-change-error" role="alert">
          That did not go through: {failure}
        </p>
      )}
      <div className="studio-change-actions">
        <Button type="submit" className="studio-new-change-send" aria-disabled={request === "" || sending || !sendable}>
          Send to the Architect
        </Button>
        <Button variant="ghost" className="studio-new-change-cancel" disabled={sending} onClick={change.cancel}>
          Cancel
        </Button>
      </div>
    </form>
  );
}
