// Work lists retained repository copies where their owner can reopen them.
import React, { useLayoutEffect, useRef } from "react";
import type { DiscardedRepair } from "../../types";
import { Alert, Button, ModalDialog, WorkspaceWriteButton } from "../../ui";

interface DiscardedRepairsProps {
  copies: readonly DiscardedRepair[];
  disabled: boolean;
  pending: string | null;
  error: { retentionID: string; message: string; unconfirmed: boolean } | null;
  dialog: { copy: DiscardedRepair; error: string | null } | null;
  removalNotice: { message: string; check: DiscardedRepair | null } | null;
  onReopen: (copy: DiscardedRepair) => void;
  onCheckAgain: (copy: DiscardedRepair) => void;
  onOpenRemoval: (copy: DiscardedRepair) => void;
  onCloseRemoval: () => void;
  onConfirmRemoval: () => void;
  onCheckRemoval: () => void;
  onHeading: (heading: HTMLHeadingElement | null) => void;
}

// DiscardedRepairs uses the same refusal that the server checks on Reopen.
export function DiscardedRepairs({
  copies, disabled, pending, error, dialog, removalNotice, onReopen, onCheckAgain, onOpenRemoval,
  onCloseRemoval, onConfirmRemoval, onCheckRemoval, onHeading,
}: DiscardedRepairsProps) {
  const listError = error !== null && !copies.some((copy) => copy.retention_id === error.retentionID) ? error : null;
  const alert = useRef<HTMLDivElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  const checkRemoval = removalNotice?.check ?? null;
  useLayoutEffect(() => { alert.current?.focus(); }, [listError]);
  return (
    <section className="project-band" aria-label="Discarded repairs">
      <h2 ref={(node) => { heading.current = node; onHeading(node); }} tabIndex={-1}>Discarded repairs</h2>
      {listError === null ? null : (
        <Alert ref={alert} tabIndex={-1} role="alert" variant="warning">{listError.message}</Alert>
      )}
      {removalNotice === null ? null : (
        <Alert role="status" variant={checkRemoval === null ? "default" : "warning"}>
          <p>{removalNotice.message}</p>
          {checkRemoval === null ? null : <div className="adoption-actions">
            <WorkspaceWriteButton variant="secondary" busy={pending === checkRemoval.retention_id} busyLabel="Checking…"
              disabled={disabled || pending !== null && pending !== checkRemoval.retention_id} onClick={onCheckRemoval}>
              Check discarded repairs
            </WorkspaceWriteButton>
          </div>}
        </Alert>
      )}
      {copies.length === 0 ? null : <ul className="workspace-rows">
        {copies.map((copy) => (
          <li className="discarded-repair" key={copy.retention_id}>
            <div>
              <strong>{copy.kind === "legacy_cleanup" ? "Legacy cleanup" : "Test repair"}</strong>
              <dl className="discarded-repair-details">
                <div><dt>{copy.copy_available ? "Folder" : "Original folder"}</dt><dd><code>{copy.folder}</code></dd></div>
                <div><dt>Branch</dt><dd><code>{copy.branch}</code></dd></div>
              </dl>
              {copy.reopen_blocker === undefined ? null : <p>{copy.reopen_blocker}</p>}
              {copy.removal_blocker === undefined ? null : <p>{copy.removal_blocker}</p>}
              {error?.retentionID !== copy.retention_id ? null : <Alert role="alert" variant="warning">
                {error.message}
              </Alert>}
            </div>
            <div className="adoption-actions">
              {error?.retentionID === copy.retention_id && error.unconfirmed ? (
                <WorkspaceWriteButton variant="secondary" busy={pending === copy.retention_id} busyLabel="Checking…"
                  disabled={disabled || pending !== null && pending !== copy.retention_id} onClick={() => onCheckAgain(copy)}>
                  Check discarded repairs
                </WorkspaceWriteButton>
              ) : copy.reopen_blocker === undefined ? (
                <WorkspaceWriteButton variant="secondary"
                  busy={pending === copy.retention_id && dialog === null && checkRemoval === null} busyLabel="Reopening…"
                  disabled={disabled || pending !== null && pending !== copy.retention_id || checkRemoval?.retention_id === copy.retention_id}
                  onClick={() => onReopen(copy)}>
                  {copy.kind === "legacy_cleanup" ? "Reopen cleanup" : "Reopen repair"}
                </WorkspaceWriteButton>
              ) : null}
              {copy.removal === "unavailable" || checkRemoval?.retention_id === copy.retention_id ? null : (
                <WorkspaceWriteButton variant="secondary" disabled={disabled || pending !== null} onClick={() => onOpenRemoval(copy)}>
                  {copy.removal === "trash" ? "Move to Trash" : "Remove from list"}
                </WorkspaceWriteButton>
              )}
            </div>
          </li>
        ))}
      </ul>}
      {dialog === null ? null : <DiscardedRepairRemovalDialog copy={dialog.copy} error={dialog.error}
        pending={pending === dialog.copy.retention_id} disabled={disabled || !copies.some((copy) =>
          copy.retention_id === dialog.copy.retention_id && copy.removal === dialog.copy.removal)}
        returnFocusTo={() => heading.current} onClose={onCloseRemoval} onConfirm={onConfirmRemoval} />}
    </section>
  );
}

// DiscardedRepairRemovalDialog describes exactly what the confirmed action changes.
function DiscardedRepairRemovalDialog({ copy, error, pending, disabled, returnFocusTo, onClose, onConfirm }: {
  copy: DiscardedRepair;
  error: string | null;
  pending: boolean;
  disabled: boolean;
  returnFocusTo: () => HTMLElement | null;
  onClose: () => void;
  onConfirm: () => void;
}) {
  const cancel = useRef<HTMLButtonElement>(null);
  const body = useRef<HTMLDivElement>(null);
  const trash = copy.removal === "trash";
  useLayoutEffect(() => {
    if (error !== null && body.current !== null) body.current.scrollTop = 0;
  }, [error]);
  return <ModalDialog id="discarded-repair-removal" open title={trash ? "Move copy to Trash?" : "Remove from Discarded repairs?"}
    bodyRef={body} initialFocus={cancel} returnFocusTo={returnFocusTo} dismissible={!pending} onClose={onClose}
    footer={<>
      <Button ref={cancel} disabled={pending} onClick={onClose}>Cancel</Button>
      <WorkspaceWriteButton variant="primary" busy={pending} busyLabel={trash ? "Moving…" : "Removing…"}
        disabled={disabled} onClick={onConfirm}>{trash ? "Move to Trash" : "Remove from list"}</WorkspaceWriteButton>
    </>}>
    <div className="discarded-repair-removal-details">
      {error === null ? null : <Alert variant="warning" role="alert">{error}</Alert>}
      {trash ? <>
        <dl className="discarded-repair-details">
          <div><dt>Folder</dt><dd><code>{copy.folder}</code></dd></div>
          <div><dt>Branch kept</dt><dd><code>{copy.branch}</code></dd></div>
        </dl>
        <p>Highbay moves this folder to your system Trash so you can restore it later. The branch stays in your repository until you delete it. Close editors or terminals using this folder first.</p>
      </> : copy.removal === "remove_missing" ? (
        <p>This removes the entry from Work. Branch <code>{copy.branch}</code> stays in your repository.</p>
      ) : (
        <p>This removes the entry from Work only. Highbay won’t touch <code>{copy.folder}</code> or branch <code>{copy.branch}</code>.</p>
      )}
    </div>
  </ModalDialog>;
}
