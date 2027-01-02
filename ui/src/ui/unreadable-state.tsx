// This notice says what saved state Highbay could not read and the one step that helps.
import React, { useId, useState } from "react";
import type { UnreadableWorkspaceChange } from "../types";
import { unreadableStateHeading } from "../domain/unreadable-state";
import { CopyRecoveryDialog, canFocusCopyRecovery, writeClipboardText } from "./clipboard-recovery";
import { Button } from "./primitives";

// resetCommand is what the person runs in the project folder. Only the
// terminal can reset a project, because the server stops for it.
const resetCommand = "highbay reset";

// UnreadableState shows the whole notice, on the request's own page or in the
// project list for state that has no page. page makes its heading the page's
// and announces it. Each step is offered only where it can help: Retry after a
// file that did not open, a new request when only the submitted text is lost.
export function UnreadableState({ state, page = false, onRetry, onNewRequest }: {
  state: UnreadableWorkspaceChange;
  page?: boolean;
  // onRetry is absent while the page can't reach the server.
  onRetry?: () => Promise<unknown>;
  onNewRequest: () => void;
}) {
  const heading = unreadableStateHeading(state);
  return (
    <div className="unreadable-state">
      {page ? <div role="alert"><h1>{heading}</h1></div> : <h2>{heading}</h2>}
      {state.recovery === "retry" ? <>
        <p>Its saved file couldn’t be opened just now. Nothing was removed.</p>
        <p>If retrying keeps failing, check disk access and file permissions for Highbay’s saved project files.</p>
        {onRetry === undefined ? null : (
          <div className="workspace-actions"><RetryReadButton variant="primary" label="Retry" onRetry={onRetry} /></div>
        )}
      </> : state.recovery === "new_request" ? <>
        <p>The text you submitted for it is damaged or missing. To go on with this work, start a new request.</p>
        <div className="workspace-actions"><Button variant="primary" onClick={onNewRequest}>Start a new request</Button></div>
      </> : <>
        <p>An older version of Highbay may have saved it, or its file is damaged. Until you reset this project, new designs or builds here may fail.</p>
        <p>To reset, run <code>{resetCommand}</code> in the project folder. It removes everything Highbay saved for this project, including requests that still open. Your project files, branches and commits stay.</p>
        <ResetCommand />
      </>}
    </div>
  );
}

// RetryReadButton reads the saved files again. It says so until that read
// ends, whether the file opened or not.
export function RetryReadButton({ label, variant, disabled, onRetry }: {
  label: "Retry" | "Retry now";
  variant: "primary" | "secondary" | "ghost";
  disabled?: boolean;
  onRetry: () => Promise<unknown>;
}) {
  const [retrying, setRetrying] = useState(false);

  async function retry() {
    setRetrying(true);
    try {
      await onRetry();
    } finally {
      setRetrying(false);
    }
  }

  return <Button variant={variant} disabled={disabled} busy={retrying} busyLabel="Retrying…" onClick={() => void retry()}>{label}</Button>;
}

// ResetCommand copies the command, and opens it for a manual copy when the
// browser refuses the clipboard.
function ResetCommand() {
  const id = useId();
  const [copied, setCopied] = useState(false);
  const [refused, setRefused] = useState<HTMLElement>();

  async function copy(opener: HTMLButtonElement) {
    const previousFocus = opener.ownerDocument.activeElement;
    setCopied(false);
    const accepted = await writeClipboardText(resetCommand);
    if (!opener.isConnected) return;
    if (accepted) setCopied(true);
    else if (canFocusCopyRecovery(opener, previousFocus)) setRefused(opener);
  }

  return (
    <div className="unreadable-state-command">
      <pre tabIndex={0}><code>{resetCommand}</code></pre>
      <Button variant="secondary" aria-label="Copy the reset command" onClick={(event) => void copy(event.currentTarget)}>Copy</Button>
      <span role="status">{copied ? "Copied" : ""}</span>
      <CopyRecoveryDialog id={`${id}-copy`} title="Copy command" label="Reset command"
        text={refused === undefined ? undefined : resetCommand} opener={refused} onClose={() => setRefused(undefined)} />
    </div>
  );
}
