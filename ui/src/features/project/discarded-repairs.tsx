// Work lists retained repository copies where their owner can reopen them.
import React, { useRef, useState } from "react";
import type { Transport } from "../../transport";
import type { DiscardedRepair } from "../../types";
import { Alert, WorkspaceWriteButton, type ActionAvailability } from "../../ui";
import { DiscardedRepairDeletionDialog } from "./discarded-repair-deletion";

interface DiscardedRepairsProps {
  copies: readonly DiscardedRepair[];
  disabled: boolean;
  pending: string | null;
  error: string | null;
  onReopen: (copy: DiscardedRepair) => void;
  availability: ActionAvailability;
  request: Transport;
  onRefresh: () => Promise<boolean>;
}

// DiscardedRepairs uses the same refusal that the server checks on Reopen.
export function DiscardedRepairs({
  copies, disabled, pending, error, onReopen, availability, request, onRefresh,
}: DiscardedRepairsProps) {
  const heading = useRef<HTMLHeadingElement>(null);
  const [deletion, setDeletion] = useState<{ copy: DiscardedRepair; opener: HTMLButtonElement }>();
  return (
    <section className="project-band" aria-label="Discarded repairs">
      <h2 ref={heading} tabIndex={-1}>Discarded repairs</h2>
      {error === null ? null : <Alert role="alert" variant="warning">{error}</Alert>}
      <ul className="workspace-rows">
        {copies.map((copy) => (
          <li className="discarded-repair" key={copy.retention_id}>
            <div>
              <strong>{copy.kind === "legacy_cleanup" ? "Legacy cleanup" : "Test repair"}</strong>
              <dl>
                <div><dt>{copy.copy_available ? "Folder" : copy.deletion_interrupted ? "Last known folder" : "Original folder"}</dt>
                  <dd><code>{copy.folder}</code></dd></div>
                <div><dt>Branch</dt><dd><code>{copy.branch}</code></dd></div>
              </dl>
              {copy.reopen_blocker === undefined ? null : <p>{copy.reopen_blocker}</p>}
            </div>
            <div className="workspace-actions">
              {copy.reopen_blocker === undefined ? (
                <WorkspaceWriteButton variant="secondary" disabled={disabled || pending !== null} onClick={() => onReopen(copy)}>
                  {pending === copy.retention_id ? "Reopening…" : "Reopen repair"}
                </WorkspaceWriteButton>
              ) : null}
              <WorkspaceWriteButton variant="secondary" availability={availability} disabled={disabled || pending !== null}
                onClick={(event) => setDeletion({ copy, opener: event.currentTarget })}>
                {copy.deletion_interrupted ? "Review remaining copy" : "Delete copy permanently"}
              </WorkspaceWriteButton>
            </div>
          </li>
        ))}
      </ul>
      {deletion === undefined ? null : <DiscardedRepairDeletionDialog
        copy={deletion.copy} opener={deletion.opener} heading={heading} availability={availability}
        request={request} onRefresh={onRefresh} onClose={() => setDeletion(undefined)} />}
    </section>
  );
}
