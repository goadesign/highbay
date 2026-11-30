// new-change.tsx renders the form in the Workstreams drawer where the user
// asks the Architect for a new change in their own words, beside the
// changes already planned or built. The Architect drafts it as a Change
// Card of its own, which the drawer lists once it is saved.

import React, { useId, useState } from "react";
import { Button } from "../components/shadcn";

// NewChangeForm asks for the new change. draft is the request being
// written, kept by the frame so that it survives closing the drawer; onDraft
// keeps each edit. onSend sends it and may return a promise: while it runs
// the form says so, a rejection keeps the request and says why, and once it
// is taken the draft is cleared and onSent closes the form.
export function NewChangeForm({
  draft,
  onDraft,
  onSend,
  onSent,
  onCancel,
}: {
  draft: string;
  onDraft: (text: string) => void;
  onSend: (request: string) => Promise<void> | void;
  onSent: () => void;
  onCancel: () => void;
}) {
  const fieldId = useId();
  const [sending, setSending] = useState(false);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const request = draft.trim();
  const send = async () => {
    setSending(true);
    setFailure(undefined);
    try {
      await onSend(request);
      onDraft("");
      onSent();
    } catch (problem) {
      setFailure(problem instanceof Error ? problem.message : String(problem));
    } finally {
      setSending(false);
    }
  };
  return (
    <form
      className="studio-new-change-form"
      onSubmit={(event) => {
        event.preventDefault();
        if (request !== "" && !sending) {
          void send();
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
      {failure !== undefined && (
        <p className="studio-change-error" role="alert">
          That did not go through: {failure}
        </p>
      )}
      <div className="studio-change-actions">
        <Button type="submit" className="studio-new-change-send" aria-disabled={request === "" || sending}>
          Send to the Architect
        </Button>
        <Button variant="ghost" onClick={onCancel}>
          Cancel
        </Button>
      </div>
    </form>
  );
}
