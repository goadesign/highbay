// The workspace explains how to open a fresh session and keeps unsent inputs accessible.
import React, { useRef, useState } from "react";
import { Button, Icon, WorkspaceStage } from "../../ui";

// SignedOutReason says why the project could not open a browser session.
export type SignedOutReason = "no-link" | "link-used" | "link-failed";

// SignedOutView gives the person the same routes to reopen the project from any browser.
export function SignedOutView({ reason, message, showBar = true }: {
  reason: SignedOutReason;
  message: string;
  showBar?: boolean;
}) {
  const heading = reason === "link-used" ? "This sign-in link was already used or expired."
    : reason === "link-failed" ? "Highbay could not open this link." : "Open this project in Highbay";
  return (
    <>
      {showBar ? (
        <header className="workspace-bar">
          <div className="workspace-where"><span className="workspace-mark" aria-hidden="true">H</span><strong>Highbay</strong></div>
        </header>
      ) : null}
      <WorkspaceStage layout="recovery" view="signed-out">
        <section id="highbay-signed-out" className="recovery-card recovery-stack" aria-labelledby="highbay-signed-out-title">
          <h1 id="highbay-signed-out-title">{heading}</h1>
          {reason === "link-used" ? (
            <p id="highbay-link-used" className="recovery-notice" role="alert">
              Each Highbay link opens a browser session once, or expires after two minutes.
              If this project is already open in this browser, open <code>/views</code> without <code>#link=</code>.
            </p>
          ) : null}
          {reason === "link-failed" ? (
            <p id="highbay-link-failed" className="recovery-notice recovery-error" role="alert">{message}</p>
          ) : null}
          <p>In your project folder, run <code>highbay</code> to open this workspace in your browser, or run <code>/highbay</code> (<code>$highbay</code> in Codex) inside your coding agent.</p>
          <p>Need a link to paste instead? Run <code>highbay --print-link</code> in your project folder and open it within two minutes.</p>
          <p className="highbay-muted">Reloading this page or opening another tab in this browser keeps your session active while the Highbay server is running.</p>
        </section>
      </WorkspaceStage>
    </>
  );
}

// SessionEndedNotice keeps words and file names available when the project rejects its session.
export function SessionEndedNotice({ unsavedLines, fileNames, copyButtonRef }: {
  unsavedLines: string[];
  fileNames: string[];
  copyButtonRef: React.Ref<HTMLButtonElement>;
}) {
  const selection = useRef<HTMLPreElement>(null);
  const [copyStatus, setCopyStatus] = useState("");
  const words = unsavedLines.join("\n\n");

  async function copyWords() {
    try {
      await navigator.clipboard.writeText(words);
      setCopyStatus("Copied.");
    } catch {
      const element = selection.current;
      const selected = window.getSelection();
      if (element === null || selected === null) {
        setCopyStatus("Select and copy the unsent text.");
        return;
      }
      element.focus();
      const range = document.createRange();
      range.selectNodeContents(element);
      selected.removeAllRanges();
      selected.addRange(range);
      setCopyStatus("Text selected. Copy it with your keyboard.");
    }
  }

  return (
    <div id="highbay-session-ended">
      <div className="recovery-banner recovery-stack" role="alert">
        <strong>This Highbay session has ended.</strong>
        <p>Open a fresh link in a new tab in this browser, then return here to keep editing. Run <code>highbay --print-link</code> in the project folder or use <code>/highbay</code> (<code>$highbay</code> in Codex) in your coding agent.</p>
      </div>
      {words !== "" || fileNames.length > 0 ? (
        <section className="recovery-card recovery-stack recovery-draft" aria-labelledby="recovery-draft-title">
          <h2 id="recovery-draft-title">{words === "" ? "Unsent files" : "Unsent text"}</h2>
          <p className="highbay-muted">Keep this tab open to preserve your draft{fileNames.length > 0 ? " and selected files" : ""}.</p>
          {words === "" ? null : <pre id="highbay-session-ended-edits" tabIndex={0} ref={selection}>{words}</pre>}
          {fileNames.length === 0 ? null : (
            <ul className="brief-files">
              {fileNames.map((name, index) => <li key={`${index}-${name}`}>Unsent attachment: {name}</li>)}
            </ul>
          )}
          {words === "" ? null : (
            <div className="workspace-actions">
              <Button ref={copyButtonRef} variant="secondary" onClick={() => void copyWords()}><Icon name="copy" /> Copy unsent text</Button>
              <span role="status">{copyStatus}</span>
            </div>
          )}
        </section>
      ) : null}
    </div>
  );
}
