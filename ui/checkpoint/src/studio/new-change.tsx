// new-change.tsx renders the form in the Workstreams drawer where the user
// asks the Architect for a new change in their own words, beside the
// changes already planned or built. The Architect drafts it as a Change
// Card of its own, which the drawer lists once it is saved.

import React, { useId } from "react";
import { Button } from "../components/shadcn";

// NewChangeForm asks for the new change. draft is the request being
// written, kept by the frame so that it survives closing the drawer; onDraft
// keeps each edit. onSend sends it; while it runs (sending) the request
// cannot be edited, cancelled or sent again, and failure says why the last
// one was refused, with the request kept. The frame clears the draft once
// the request is taken.
export function NewChangeForm({
  draft,
  onDraft,
  sending,
  failure,
  onSend,
  onCancel,
}: {
  draft: string;
  onDraft: (text: string) => void;
  sending: boolean;
  failure?: string;
  onSend: (request: string) => Promise<void> | void;
  onCancel: () => void;
}) {
  const fieldId = useId();
  const request = draft.trim();
  return (
    <form
      className="studio-new-change-form"
      onSubmit={(event) => {
        event.preventDefault();
        if (request !== "" && !sending) {
          void onSend(request);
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
        onChange={(event) => onDraft(event.target.value)}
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
        <Button type="submit" className="studio-new-change-send" aria-disabled={request === "" || sending}>
          Send to the Architect
        </Button>
        <Button variant="ghost" className="studio-new-change-cancel" disabled={sending} onClick={onCancel}>
          Cancel
        </Button>
      </div>
    </form>
  );
}
