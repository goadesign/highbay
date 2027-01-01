// Work lists retained repository copies where their owner can reopen them.
import React from "react";
import type { DiscardedRepair } from "../../types";
import { Alert, WorkspaceWriteButton } from "../../ui";

interface DiscardedRepairsProps {
  copies: readonly DiscardedRepair[];
  disabled: boolean;
  pending: string | null;
  error: string | null;
  onReopen: (copy: DiscardedRepair) => void;
}

// DiscardedRepairs uses the same refusal that the server checks on Reopen.
export function DiscardedRepairs({ copies, disabled, pending, error, onReopen }: DiscardedRepairsProps) {
  return (
    <section className="project-band" aria-label="Discarded repairs">
      <h2>Discarded repairs</h2>
      {error === null ? null : <Alert role="alert" variant="warning">{error}</Alert>}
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
            </div>
            {copy.reopen_blocker === undefined ? (
              <WorkspaceWriteButton variant="secondary" disabled={disabled || pending !== null} onClick={() => onReopen(copy)}>
                {pending === copy.retention_id ? "Reopening…" : "Reopen repair"}
              </WorkspaceWriteButton>
            ) : null}
          </li>
        ))}
      </ul>
    </section>
  );
}
