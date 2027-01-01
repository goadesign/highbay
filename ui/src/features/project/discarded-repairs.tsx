// Work lists retained repository copies where their owner can reopen them.
import React from "react";
import type { DiscardedRepair } from "../../types";
import { Alert, WorkspaceWriteButton } from "../../ui";

interface DiscardedRepairsProps {
  copies: readonly DiscardedRepair[];
  disabled: boolean;
  pending: string | null;
  error: { retentionID: string; message: string; unconfirmed: boolean } | null;
  onReopen: (copy: DiscardedRepair) => void;
  onCheckAgain: (copy: DiscardedRepair) => void;
  onHeading: (heading: HTMLHeadingElement | null) => void;
}

// DiscardedRepairs uses the same refusal that the server checks on Reopen.
export function DiscardedRepairs({ copies, disabled, pending, error, onReopen, onCheckAgain, onHeading }: DiscardedRepairsProps) {
  return (
    <section className="project-band" aria-label="Discarded repairs">
      <h2 ref={onHeading} tabIndex={-1}>Discarded repairs</h2>
      <ul className="workspace-rows">
        {copies.map((copy) => (
          <li className="discarded-repair" key={copy.retention_id}>
            <div>
              <strong>{copy.kind === "legacy_cleanup" ? "Legacy cleanup" : "Test repair"}</strong>
              <dl>
                <div><dt>{copy.copy_available ? "Folder" : "Original folder"}</dt><dd><code>{copy.folder}</code></dd></div>
                <div><dt>Branch</dt><dd><code>{copy.branch}</code></dd></div>
              </dl>
              {copy.reopen_blocker === undefined ? null : <p>{copy.reopen_blocker}</p>}
              {error?.retentionID !== copy.retention_id ? null : <Alert role="alert" variant="warning">
                {error.message}
              </Alert>}
            </div>
            {error?.retentionID === copy.retention_id && error.unconfirmed ? (
              <WorkspaceWriteButton variant="secondary" disabled={disabled || pending !== null} onClick={() => onCheckAgain(copy)}>
                Check again
              </WorkspaceWriteButton>
            ) : copy.reopen_blocker === undefined ? (
              <WorkspaceWriteButton variant="secondary" busy={pending === copy.retention_id}
                disabled={disabled || (pending !== null && pending !== copy.retention_id)} onClick={() => onReopen(copy)}>
                {pending === copy.retention_id ? "Reopening…" : copy.kind === "legacy_cleanup" ? "Reopen cleanup" : "Reopen repair"}
              </WorkspaceWriteButton>
            ) : null}
          </li>
        ))}
      </ul>
    </section>
  );
}
