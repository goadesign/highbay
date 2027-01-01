// Proposal document editing binds live drafts, outside-file changes, Copy path,
// Undo, and applied-update feedback for one current proposal revision.
import React from "react";
import { saveStoredValue, storedValue } from "./browser-storage";
import { canUndoDesignUpdate } from "./domain/design-note";
import { designChangePosition } from "./domain/design-path";
import { matchingGeneratedMarkers } from "./domain/document-text";
import type { WorkspaceAddress } from "./domain/journey";
import type { DocumentEditing } from "./features/inspect/design-document";
import type { keepDocumentDrafts } from "./features/inspect/document-drafts";
import type { DesignUpdate } from "./types";
import { Button, WorkspaceLink, WorkspaceWriteButton } from "./ui";
import type { CompanionController } from "./workspace-companion-controller";
import { lastDocumentEdit, pendingDocumentEdit } from "./workspace-route";

// ProposalDocumentEditingInputs identifies the editable proposal revision and
// the workspace controllers that save drafts, copy paths, and navigate updates.
export interface ProposalDocumentEditingInputs {
  changeID: string;
  requestRevision: string;
  disabled: boolean;
  updates: readonly DesignUpdate[];
  documentDrafts: ReturnType<typeof keepDocumentDrafts>;
  companion: CompanionController;
  onNavigate: (address: WorkspaceAddress) => void;
  onRender: () => void;
}

// proposalDocumentEditing builds the DocumentEditing adapter for one editable
// proposal revision, connecting local draft saves and applied Architect updates.
export function proposalDocumentEditing({
  changeID, requestRevision, disabled, updates, documentDrafts, companion, onNavigate, onRender,
}: ProposalDocumentEditingInputs): DocumentEditing {
  const companionState = companion.state;
  return {
    disabled,
    read: (file, evaluated) => {
      const update = pendingDocumentEdit(updates, file);
      if (update?.source === "outside_file" && !matchingGeneratedMarkers(evaluated, update.input.markdown)) return undefined;
      return update === undefined
        ? documentDrafts.read(changeID, file, { from: { kind: "revision", request_revision: requestRevision } }, evaluated)
        : documentDrafts.read(changeID, file, { from: { kind: "update", update_id: update.update_id } }, update.input.markdown);
    },
    actions: (file) => {
      const path = companionState.editablePath?.changeID === changeID && companionState.editablePath.file === file
        ? companionState.editablePath : undefined;
      const opening = path !== undefined && path.path === undefined && path.error === undefined;
      return <WorkspaceWriteButton variant="ghost" disabled={disabled || opening}
        onClick={(event) => void companion.copyEditablePath(changeID, requestRevision, file, event.currentTarget)}>
        {opening ? "Opening…" : "Copy path"}
      </WorkspaceWriteButton>;
    },
    pending: (file) => documentDrafts.status(changeID, file).accepted || pendingDocumentEdit(updates, file) !== undefined,
    feedback: (file, jump) => {
      const path = companionState.editablePath?.changeID === changeID && companionState.editablePath.file === file
        ? companionState.editablePath : undefined;
      const draft = documentDrafts.status(changeID, file);
      const pending = pendingDocumentEdit(updates, file);
      const applied = lastDocumentEdit(updates, file, (status) =>
        status.state === "applied" && status.proposal_outcome !== "declined" && status.request_revision === requestRevision);
      const dismissKey = applied === undefined ? undefined : "highbay.design-result:" + JSON.stringify([changeID, applied.update_id]);
      return (
        <div className="document-update-feedback">
          {path?.error === undefined ? null : <p role="alert">{path.error}</p>}
          {draft.paused && draft.error === null ? (
            <div className="workspace-actions document-save-prompt">
              <p role="status">Autosave paused. Keep editing to resume it.</p>
              <WorkspaceWriteButton variant="secondary" disabled={disabled} onClick={draft.retry}>Save edits</WorkspaceWriteButton>
            </div>
          ) : null}
          {draft.error === null ? null : (
            <div role="alert">
              <p>{draft.error}</p>
              <WorkspaceWriteButton variant="ghost" disabled={disabled} onClick={draft.retry}>Retry save</WorkspaceWriteButton>
            </div>
          )}
          {pending?.source === "outside_file" ? (
            <div className="workspace-actions">
              <p role="status">{file.slice(file.lastIndexOf("/") + 1)} changed on disk.</p>
              {jump === undefined ? null : <Button variant="ghost" onClick={jump}>Jump to change</Button>}
            </div>
          ) : draft.sending ? <p role="status">Saving…</p> : null}
          {applied?.status.state !== "applied" || (applied.status.changes.length === 0 && !applied.status.reworded) ||
            (dismissKey !== undefined && storedValue(dismissKey) !== null) ? null : (
            <div className="workspace-actions">
              <strong>{applied.status.changes.length === 0 ? "Reworded by Architect" : "Updated design"}</strong>
              {applied.status.changes.map((change) => (
                <WorkspaceLink
                  key={JSON.stringify([change.kind, change.parent_key, change.key])}
                  address={{ kind: "change", id: changeID, proposal: { revision: requestRevision, design: designChangePosition(change) } }}
                  onNavigate={onNavigate}
                >
                  {change.title}
                </WorkspaceLink>
              ))}
              {!canUndoDesignUpdate(applied) ? null : (
                <WorkspaceWriteButton
                  variant="ghost"
                  disabled={disabled || companionState.designUpdatePending}
                  onClick={() => companion.requestDesignAction(changeID, requestRevision, "undo", applied.update_id)}
                >
                  Undo
                </WorkspaceWriteButton>
              )}
              {dismissKey === undefined ? null : (
                <Button variant="ghost" onClick={() => { saveStoredValue(dismissKey, "true"); onRender(); }}>
                  Dismiss
                </Button>
              )}
            </div>
          )}
        </div>
      );
    },
  };
}
