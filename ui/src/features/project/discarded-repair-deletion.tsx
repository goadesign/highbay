// Let the project owner review the exact files and branch before deleting them.
import React, { useEffect, useRef, useState } from "react";
import type { Outcome, Transport } from "../../transport";
import type { DiscardedRepair, DiscardedRepairDeletion } from "../../types";
import { Alert, Button, ModalDialog, WorkspaceWriteButton, type ActionAvailability } from "../../ui";

interface DiscardedRepairDeletionDialogProps {
  copy: DiscardedRepair;
  opener: HTMLButtonElement;
  heading: React.RefObject<HTMLHeadingElement | null>;
  availability: ActionAvailability;
  request: Transport;
  onRefresh: () => Promise<boolean>;
  onClose: () => void;
}

// DiscardedRepairDeletionDialog discards its prior preview after every failed
// write. Confirm stays unavailable until a fresh read is shown.
export function DiscardedRepairDeletionDialog({
  copy, opener, heading, availability, request, onRefresh, onClose,
}: DiscardedRepairDeletionDialogProps) {
  const [read, setRead] = useState<Outcome<DiscardedRepairDeletion>>();
  const [generation, setGeneration] = useState(0);
  const [error, setError] = useState<string>();
  const [deleting, setDeleting] = useState(false);
  const cancel = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    const controller = new AbortController();
    void request("preview_discarded_repair_deletion", {
      id: copy.id, retention_id: copy.retention_id,
    }, controller.signal).then((result) => {
      if (!controller.signal.aborted) setRead(result);
    });
    return () => controller.abort();
  }, [copy.id, copy.retention_id, generation, request]);

  const preview = read?.ok === true ? read.result : undefined;
  function reviewAgain() {
    setRead(undefined);
    setGeneration((current) => current + 1);
  }
  async function confirm() {
    if (preview === undefined || deleting) return;
    setDeleting(true);
    setError(undefined);
    const result = await request("delete_discarded_repair", {
      id: copy.id, retention_id: copy.retention_id, version: preview.version,
    });
    await onRefresh();
    if (result.ok) {
      onClose();
      return;
    }
    setDeleting(false);
    setError(result.message);
    reviewAgain();
  }

  return <ModalDialog id="discarded-repair-deletion" open
    title={preview?.interrupted === true ? "Delete what remains?" : "Delete this copy permanently?"}
    description={preview?.folder_present === false ? "This cannot be undone."
      : "Close editors and other programs using this folder before you delete it. This cannot be undone."}
    initialFocus={cancel} opener={opener} returnFocusTo={() => heading.current ?? document.getElementById("highbay-workspace-view")}
    availability={availability} dismissible={!deleting} onClose={onClose}
    footer={<>
      <Button ref={cancel} variant="primary" disabled={deleting} onClick={onClose}>Cancel</Button>
      {read?.ok === false ? <WorkspaceWriteButton variant="secondary" availability={availability} onClick={reviewAgain}>Review again</WorkspaceWriteButton>
        : <WorkspaceWriteButton variant="secondary" availability={availability} busy={deleting}
          disabled={preview === undefined} onClick={() => void confirm()}>
          {deleting ? "Deleting…" : "Delete permanently"}
        </WorkspaceWriteButton>}
    </>}>
    {error === undefined ? null : <Alert role="alert" variant="warning">{error}</Alert>}
    {read === undefined ? <p role="status">Reading the files and branch…</p>
      : read.ok ? <DeletionContents preview={read.result} />
      : <Alert role="alert" variant="warning">{read.message}</Alert>}
  </ModalDialog>;
}

// DeletionContents shows only the affected paths and kinds of work present.
function DeletionContents({ preview }: { preview: DiscardedRepairDeletion }) {
  const evidence = [
    { label: "Staged changes", paths: preview.staged },
    { label: "Unstaged changes", paths: preview.unstaged },
    { label: "Untracked files", paths: preview.untracked },
    { label: "Ignored files", paths: preview.ignored },
    { label: "Nested Git repositories", paths: preview.nested },
  ];
  return <div className="discarded-deletion-contents">
    {preview.interrupted ? <p>Review what remains before confirming again.</p> : null}
    <dl>
      <dt>{preview.folder_present ? "Folder" : "Folder already absent"}</dt><dd><code>{preview.folder}</code></dd>
      <dt>{preview.branch_present ? "Branch" : "Branch already absent"}</dt><dd><code>{preview.branch}</code></dd>
    </dl>
    {evidence.filter(({ paths }) => paths.length > 0).map(({ label, paths }) => <section key={label}>
      <h3>{label}</h3>
      <ul>{paths.map((path) => <li key={path}><code>{path}</code></li>)}</ul>
    </section>)}
  </div>;
}
