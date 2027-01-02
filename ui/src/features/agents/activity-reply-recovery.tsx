// Activity keeps a reply readable after its question leaves the workspace list.
import React, { useEffect, useId, useRef, useState } from "react";
import type { TeamMessage } from "../../types";
import { Button, DiscardButton, LinkButton, renderMessageMarkdown, type DiscardedDraft, type DiscardUndo } from "../../ui";

interface UnsentActivityReplyProps {
  words: string;
  files?: readonly File[];
  error?: string;
  original?: TeamMessage;
  active: boolean;
  focusOnArrival: boolean;
  restoredReply?: (node: HTMLElement | null) => void;
  undo: DiscardUndo;
  onRead: (messageID: string) => void;
  onDiscard: () => DiscardedDraft | undefined;
}

// UnsentActivityReply keeps the words and selected file names visible without sending a reply.
export function UnsentActivityReply({
  words, files, error, original, active, focusOnArrival, restoredReply, undo, onRead, onDiscard,
}: UnsentActivityReplyProps) {
  const section = useRef<HTMLElement>(null);
  const heading = useId();
  const [copyStatus, setCopyStatus] = useState("");
  useEffect(() => {
    if (active && focusOnArrival && document.activeElement === document.body) section.current?.focus();
  }, [active, focusOnArrival]);

  async function copy() {
    try {
      await navigator.clipboard.writeText(words);
      setCopyStatus("Draft copied.");
    } catch {
      setCopyStatus("Clipboard unavailable. Select and copy your reply.");
    }
  }

  return (
    <section className="activity-panel-question activity-panel-unsent" data-activity-unsent=""
      ref={(node) => {
        section.current = node;
        restoredReply?.(node);
      }} aria-labelledby={heading} tabIndex={-1}>
      <div>
        <h3 id={heading}>Unsent reply</h3>
        {words === "" ? null : <div className="activity-panel-unsent-words">{words}</div>}
        {files === undefined || files.length === 0 ? null : <ul className="brief-files" aria-label="Attached files">
          {files.map((file, index) => <li key={`${index}-${file.name}`}><span>{file.name}</span></li>)}
        </ul>}
        <div className="activity-panel-question-actions">
          {words === "" ? null : <Button variant="secondary" onClick={() => void copy()}>Copy draft</Button>}
          <DiscardButton undo={undo} discard={onDiscard} />
        </div>
        {error === undefined ? null : <p className="workspace-error" role="alert">{error}</p>}
        {copyStatus === "" ? null : <p role="status">{copyStatus}</p>}
      </div>
      <div>
        {original === undefined ? <p>Original post is unavailable.</p> : <>
          <h3>Original question</h3>
          <div className="channel-body">{renderMessageMarkdown(original.text)}</div>
          <LinkButton variant="text" onClick={() => onRead(original.id)}>Open original in Project channel</LinkButton>
        </>}
      </div>
    </section>
  );
}
