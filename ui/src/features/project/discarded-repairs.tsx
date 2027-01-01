// Work lists retained repository copies where their owner can reopen or delete them.
import React, { useLayoutEffect, useRef, useState } from "react";
import type { Transport } from "../../transport";
import type { DiscardedRepair, DiscardedRepairDeletion } from "../../types";
import { Alert, WorkspaceWriteButton, type ActionAvailability } from "../../ui";
import { DiscardedRepairDeletionDialog } from "./discarded-repair-deletion";

interface DiscardedRepairsProps {
  copies: readonly DiscardedRepair[];
  disabled: boolean;
  reopenState: () => {
    pending: string | null;
    error: { retentionID: string; message: string; unconfirmed: boolean } | null;
  };
  onReopen: (copy: DiscardedRepair) => void;
  onCheckAgain: (copy: DiscardedRepair) => void;
  onHeading: (heading: HTMLHeadingElement | null) => void;
  availability: ActionAvailability;
  request: Transport;
  onRefresh: () => Promise<boolean>;
}

// DiscardedRepairs keeps the dialog and deletion result mounted independently
// of the list that can lose its last row.
export function DiscardedRepairs({
  copies, disabled, reopenState, onReopen, onCheckAgain, onHeading, availability, request, onRefresh,
}: DiscardedRepairsProps) {
  const heading = useRef<HTMLHeadingElement>(null);
  const status = useRef<HTMLParagraphElement>(null);
  const alert = useRef<HTMLDivElement>(null);
  const [deletion, setDeletion] = useState<{ copy: DiscardedRepair; opener: HTMLButtonElement }>();
  const [deleted, setDeleted] = useState<{ retentionID: string; message: string }>();
  const listed = copies.filter((copy) => copy.retention_id !== deleted?.retentionID);
  const { pending, error } = reopenState();
  const listError = error !== null && !listed.some((copy) => copy.retention_id === error.retentionID) ? error : null;
  useLayoutEffect(() => { alert.current?.focus(); }, [listError]);
  useLayoutEffect(() => {
    if (deleted !== undefined) (listed.length === 0 ? status.current : heading.current)?.focus();
  }, [deleted]);

  function acceptedDeletion(copy: DiscardedRepair, preview: DiscardedRepairDeletion) {
    const message = preview.folder_present && preview.branch_present ? `Deleted ${preview.branch} and its folder.`
      : preview.branch_present ? `Deleted ${preview.branch}.`
      : preview.folder_present ? "Deleted the working copy." : "Cleared the discarded repair entry.";
    setDeleted({ retentionID: copy.retention_id, message });
    setDeletion(undefined);
    void onRefresh();
  }

  return <>
    {deleted === undefined ? null : <p className="repair-copy repair-discard-notice" role="status" ref={status} tabIndex={-1}>
      {deleted.message}
    </p>}
    {listed.length === 0 && listError === null ? null : <section className="project-band" aria-label="Discarded repairs">
      <h2 ref={(node) => { heading.current = node; onHeading(node); }} tabIndex={-1}>Discarded repairs</h2>
      {listError === null ? null : (
        <Alert ref={alert} tabIndex={-1} role="alert" variant="warning">{listError.message}</Alert>
      )}
      {listed.length === 0 ? null : <ul className="workspace-rows">
        {listed.map((copy) => (
          <li className="discarded-repair" key={copy.retention_id}>
            <div>
              <strong>{copy.kind === "legacy_cleanup" ? "Legacy cleanup" : "Test repair"}</strong>
              <dl>
                <div><dt>{copy.copy_available ? "Folder" : copy.deletion_interrupted ? "Last known folder" : "Original folder"}</dt>
                  <dd><code>{copy.folder}</code></dd></div>
                <div><dt>Branch</dt><dd><code>{copy.branch}</code></dd></div>
              </dl>
              {copy.deletion_interrupted ? <p>{
                copy.copy_available ? "The working copy remains. Review it and its Git branch before finishing."
                  : "Deletion stopped. Review the remaining Git registration and branch."
              }</p> : copy.reopen_blocker === undefined ? null : <p>{copy.reopen_blocker}</p>}
              {error?.retentionID !== copy.retention_id ? null : <Alert role="alert" variant="warning">
                {error.message}
              </Alert>}
            </div>
            <div className="workspace-actions">
              {copy.deletion_interrupted ? null : error?.retentionID === copy.retention_id && error.unconfirmed ? (
                <WorkspaceWriteButton variant="secondary" busy={pending === copy.retention_id}
                  disabled={disabled || pending !== null} onClick={() => onCheckAgain(copy)}>
                  {pending === copy.retention_id ? "Checking…" : "Check again"}
                </WorkspaceWriteButton>
              ) : copy.reopen_blocker === undefined ? (
                <WorkspaceWriteButton variant="secondary" busy={pending === copy.retention_id}
                  disabled={disabled || (pending !== null && pending !== copy.retention_id)} onClick={() => onReopen(copy)}>
                  {pending === copy.retention_id ? "Reopening…" : copy.kind === "legacy_cleanup" ? "Reopen cleanup" : "Reopen repair"}
                </WorkspaceWriteButton>
              ) : null}
              <WorkspaceWriteButton variant="secondary" availability={availability} disabled={disabled || pending !== null}
                onClick={(event) => setDeletion({ copy, opener: event.currentTarget })}>
                {copy.deletion_interrupted ? "Finish deleting copy" : "Delete copy permanently"}
              </WorkspaceWriteButton>
            </div>
          </li>
        ))}
      </ul>}
    </section>}
    {deletion === undefined ? null : <DiscardedRepairDeletionDialog
      copy={deletion.copy} opener={deletion.opener}
      returnFocusTo={() => heading.current ?? status.current ?? document.getElementById("highbay-workspace-view")}
      availability={availability} request={request} onDeleted={acceptedDeletion} onClose={() => setDeletion(undefined)} />}
  </>;
}
