// Activity keeps a reply readable after its question leaves the workspace list.
import React, { useEffect, useId, useRef, useState } from "react";
import type { TeamMessage } from "../../types";
import { Button, LinkButton, renderMessageMarkdown } from "../../ui";

interface UnsentActivityReplyProps {
  words: string;
  original?: TeamMessage;
  active: boolean;
  focusOnArrival: boolean;
  onRead: (messageID: string) => void;
  onDiscard: () => void;
}

// UnsentActivityReply lets the person recover their exact words without sending them.
export function UnsentActivityReply({
  words, original, active, focusOnArrival, onRead, onDiscard,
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
        <div className="activity-panel-unsent-words">{words}</div>
        <div className="activity-panel-question-actions">
          <Button variant="secondary" onClick={() => void copy()}>Copy draft</Button>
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
