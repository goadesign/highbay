// update-banner.tsx renders Highbay's non-intrusive release update and UI-reload
// banner at the top of the workspace and warns before selected files are lost.

import React, { useRef, useState } from "react";
import type { WorkspaceAddress } from "../../domain/journey";
import type { UpdateStatusResult } from "../../types";
import { Alert, Badge, Button, WorkspaceWriteButton, canFocusCopyRecovery, CopyRecoveryText, ModalDialog, writeClipboardText } from "../../ui";

// UpdateProgress tracks an explicit user-initiated self-update across install,
// in-place server restart, readiness, conflict, and recoverable errors.
export type UpdateProgress =
  | { kind: "installing"; targetVersion: string }
  | { kind: "restarting"; targetVersion: string }
  | { kind: "ready"; version: string }
  | { kind: "restart_failed"; targetVersion: string; message: string }
  | { kind: "conflict"; message: string }
  | { kind: "error"; targetVersion: string; message: string };

// UpdateBannerProps supplies observed release metadata, UI build drift, and
// draft-safety state from app.tsx.
export interface UpdateBannerProps {
  available: UpdateStatusResult | null;
  progress: UpdateProgress | null;
  uiBuildChanged: boolean;
  // readBlocked is true while this page cannot read the workspace. After a
  // build change that usually means the server sends data this page predates.
  readBlocked: boolean;
  disabled: boolean;
  onInstall: () => void;
  onCheckRestart: (targetVersion: string) => void;
  onReload: () => void;
}

// safeHttpsUrl returns url only when it parses as an https: URL.
function safeHttpsUrl(url: string | undefined): string | null {
  if (url === undefined || url === "") {
    return null;
  }
  try {
    const parsed = new URL(url);
    return parsed.protocol === "https:" ? parsed.toString() : null;
  } catch {
    return null;
  }
}

// formatVersion ensures release version labels start with a single leading "v".
export function formatVersion(version: string): string {
  return version.startsWith("v") ? version : "v" + version;
}

// workspaceReload explains what the draft-safe reload restores in an open workspace.
export function workspaceReload(
  progress: UpdateProgress | null, readBlocked: boolean,
  unreadableDesign: WorkspaceAddress["kind"] | undefined, run: () => void,
): { message: string; run: () => void } {
  const updated = progress?.kind === "ready" ? `Highbay ${formatVersion(progress.version)} is running. ` : "";
  if (unreadableDesign !== undefined) {
    const design = unreadableDesign === "project-design" ? "Current design" : "this design";
    return { run, message: `${updated}Reload this page to open ${design}.` };
  }
  if (readBlocked) return { run, message: `${updated || "Highbay was updated. "}Reload this page to continue.` };
  return { run, message: `${updated}Reload this page before sending changes.` };
}

// UpdateBanner announces available Highbay releases, guides in-place server
// updates, and offers a draft-safe Reload control once the updated server or UI
// bundle is live.
export function UpdateBanner({
  available,
  progress,
  uiBuildChanged,
  readBlocked,
  disabled,
  onInstall,
  onCheckRestart,
  onReload,
}: UpdateBannerProps) {
  const offerAvailable = available !== null && available.update_available ? available : null;
  if (progress === null && !uiBuildChanged && offerAvailable === null) {
    return null;
  }

  const busy = progress?.kind === "installing" || progress?.kind === "restarting";
  const ready = progress?.kind === "ready";
  const showReload = !busy && (ready || progress?.kind === "conflict" || uiBuildChanged);
  const canAutoUpdate = offerAvailable?.can_auto_update ?? false;
  const releaseHref = safeHttpsUrl(offerAvailable?.release_url);

  const variant =
    progress?.kind === "error" || progress?.kind === "restart_failed" || progress?.kind === "conflict"
      ? "warning"
      : "default";

  let message: React.ReactNode;
  if (progress?.kind === "installing") {
    message = "Updating Highbay and its companions…";
  } else if (progress?.kind === "restarting") {
    message = "Waiting for Highbay " + formatVersion(progress.targetVersion) + " to restart…";
  } else if (progress?.kind === "ready") {
    message = "Highbay " + formatVersion(progress.version) + " is running. " +
      (uiBuildChanged ? "Reload this page before sending changes." : "Reload when you are ready.");
  } else if (uiBuildChanged) {
    message = readBlocked
      ? "Highbay was updated. Reload this page to continue."
      : "The workspace has updated. Reload this page before sending changes.";
  } else if (progress !== null) {
    message = progress.message;
  } else if (offerAvailable !== null) {
    const targetLabel = formatVersion(offerAvailable.latest_version);
    message = canAutoUpdate ? (
      <>
        Highbay <strong>{targetLabel}</strong> is available (running{" "}
        <code>{offerAvailable.current_version}</code>).
      </>
    ) : (
      <>
        Highbay <strong>{targetLabel}</strong> is available
        {offerAvailable.manual_command !== undefined ? (
          <>
            {" — update with "}
            <code>{offerAvailable.manual_command}</code>
          </>
        ) : null}
        .
      </>
    );
  } else {
    message = null;
  }

  return (
    <Alert
      id="highbay-update-banner"
      variant={variant}
      role="status"
      aria-live="polite"
      aria-busy={busy}
    >
      <div className="highbay-update-banner-row">
        <div className="highbay-update-banner-copy">
          <Badge variant={ready ? "success" : "outline"}>
            {ready ? "Updated" : busy ? "Updating" : "Update"}
          </Badge>
          <span id="highbay-update-message">{message}</span>
          {releaseHref !== null && !showReload ? (
            <a
              id="highbay-update-release"
              href={releaseHref}
              target="_blank"
              rel="noopener noreferrer"
            >
              Release notes
            </a>
          ) : null}
        </div>
        <div className="highbay-toolbar-actions">
          {showReload ? (
            <Button id="highbay-update-reload" variant="secondary" onClick={onReload}>
              Reload
            </Button>
          ) : progress?.kind === "restart_failed" ? (
            <Button
              id="highbay-update-install"
              variant="secondary"
              disabled={disabled || busy}
              onClick={() => onCheckRestart(progress.targetVersion)}
            >
              Check again
            </Button>
          ) : progress?.kind === "error" || canAutoUpdate ? (
            <WorkspaceWriteButton
              id="highbay-update-install"
              variant="secondary"
              disabled={disabled || busy}
              onClick={onInstall}
            >
              {progress?.kind === "error"
                ? "Try again"
                : busy
                ? "Updating…"
                : "Update and restart"}
            </WorkspaceWriteButton>
          ) : null}
        </div>
      </div>
    </Alert>
  );
}

// ReloadDraft names the work that the draft owners cannot recover
// from browser storage after this tab reloads.
export interface ReloadDraft {
  words: string;
  files: string[];
  checkRequest: boolean;
  // arrangement is true while the browser couldn't store how the person
  // arranged a diagram, so only this tab holds it.
  arrangement: boolean;
}

// ReloadDraftDialog keeps at-risk words available for copying, reminds the
// person which selected files to attach when the new page opens, and says when
// reloading loses a diagram arrangement. A page that needs reloading can't
// save the arrangement, so the dialog doesn't tell the person to.
export function ReloadDraftDialog({ draft, onClose, onReload }: {
  draft: ReloadDraft;
  onClose: () => void;
  onReload: () => void;
}) {
  const draftField = useRef<HTMLTextAreaElement>(null);
  const [copyStatus, setCopyStatus] = useState<{ words: string; message: string }>();
  const description = [
    draft.checkRequest ? "Check whether Highbay saved your last request before you reload." : "",
    draft.words === "" ? "" : "Copy the selected text before reloading.",
    draft.files.length === 0 ? "" : "Attach these files again before sending.",
  ].filter(Boolean).join(" ");
  const title = draft.files.length > 0 ? "Reload with selected files?"
    : draft.checkRequest ? "Reload before checking your request?"
    : draft.words !== "" ? "Reload with unsent text?" : "Reload and lose the diagram arrangement?";

  async function copyDraft(opener: HTMLButtonElement) {
    const previousFocus = opener.ownerDocument.activeElement;
    const copied = await writeClipboardText(draft.words);
    if (!opener.isConnected) return;
    setCopyStatus({ words: draft.words, message: copied ? "Copied." : "Copy the text with your keyboard or browser controls." });
    if (!copied && canFocusCopyRecovery(opener, previousFocus)) draftField.current?.focus();
  }

  return (
    <ModalDialog id="highbay-update-reload-confirmation" open title={title} description={description || undefined}
      initialFocus={draft.words === "" ? undefined : draftField}
      onClose={onClose}
      footer={<>
        <Button variant="primary" onClick={onClose}>Keep editing</Button>
        <Button variant="secondary" onClick={onReload}>Reload</Button>
      </>}>
      {draft.arrangement ? <p>Your latest diagram arrangement is only kept in this tab. Reloading loses it.</p> : null}
      {draft.words === "" ? null : <>
        <CopyRecoveryText label="Unsent text" text={draft.words} fieldRef={draftField} />
        <div className="workspace-actions">
          <Button variant="secondary" onClick={(event) => void copyDraft(event.currentTarget)}>Copy unsent text</Button>
          <span role="status">{copyStatus?.words === draft.words ? copyStatus.message : ""}</span>
        </div>
      </>}
      {draft.files.length === 0 ? null : <ul>{draft.files.map((name, index) => <li key={index}>{name}</li>)}</ul>}
    </ModalDialog>
  );
}
