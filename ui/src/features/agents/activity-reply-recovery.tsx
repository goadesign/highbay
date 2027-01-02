// Activity keeps a reply readable after its question leaves the workspace list.
import React, { useEffect, useId, useRef, useState } from "react";
import type { TeamMessage } from "../../types";
import { Button, LinkButton, renderMessageMarkdown } from "../../ui";

interface UnsentActivityReplyProps {
  words: string;
  files?: readonly File[];
  original?: TeamMessage;
  active: boolean;
  focusOnArrival: boolean;
  onRead: (messageID: string) => void;
  onDiscard: () => void;
}

// UnsentActivityReply keeps the words and selected file names visible without sending a reply.
export function UnsentActivityReply({
  words, files, original, active, focusOnArrival, onRead, onDiscard,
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

  function discard() {
    const viewport = section.current?.closest<HTMLElement>(".activity-panel-details");
    onDiscard();
    window.requestAnimationFrame(() => {
      if (document.activeElement !== document.body || !viewport?.isConnected || viewport.closest("[hidden]")) return;
      (viewport.querySelector<HTMLElement>("[data-activity-unsent], [data-activity-role]") ?? viewport).focus();
    });
  }

  return (
    <section className="activity-panel-question activity-panel-unsent" data-activity-unsent=""
      ref={section} aria-labelledby={heading} tabIndex={-1}>
      <div>
        <h3 id={heading}>Unsent reply</h3>
        {words === "" ? null : <div className="activity-panel-unsent-words">{words}</div>}
        {files === undefined || files.length === 0 ? null : <ul className="brief-files" aria-label="Attached files">
          {files.map((file, index) => <li key={`${index}-${file.name}`}><span>{file.name}</span></li>)}
        </ul>}
        <div className="activity-panel-question-actions">
          {words === "" ? null : <Button variant="secondary" onClick={() => void copy()}>Copy draft</Button>}
          <Button variant="ghost" onClick={discard}>Discard draft</Button>
        </div>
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
