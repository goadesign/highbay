// Let the project owner review the exact files and branch before deleting them.
import React, { useEffect, useRef, useState } from "react";
import { replyUnconfirmed, type Outcome, type Transport } from "../../transport";
import type { DiscardedRepair, DiscardedRepairDeletion } from "../../types";
import { Alert, Button, ModalDialog, WorkspaceWriteButton, type ActionAvailability } from "../../ui";

interface DiscardedRepairDeletionDialogProps {
  copy: DiscardedRepair;
  opener: HTMLButtonElement;
  returnFocusTo: () => HTMLElement | null;
  availability: ActionAvailability;
  request: Transport;
  onDeleted: (copy: DiscardedRepair, preview: DiscardedRepairDeletion) => void;
  onClose: () => void;
}

// DiscardedRepairDeletionDialog keeps the question and its latest evidence
// together. Check again reads the server without retrying a deletion.
export function DiscardedRepairDeletionDialog({
  copy, opener, returnFocusTo, availability, request, onDeleted, onClose,
}: DiscardedRepairDeletionDialogProps) {
  const [read, setRead] = useState<Outcome<DiscardedRepairDeletion>>();
  const [notice, setNotice] = useState<string>();
  const [unconfirmed, setUnconfirmed] = useState<DiscardedRepairDeletion>();
  const [deleting, setDeleting] = useState(false);
  const cancel = useRef<HTMLButtonElement>(null);
  const previewRead = useRef<AbortController | null>(null);
  useEffect(() => {
    const controller = new AbortController();
    previewRead.current = controller;
    void request("preview_discarded_repair_deletion", {
      id: copy.id, retention_id: copy.retention_id,
    }, controller.signal).then((result) => {
      if (!controller.signal.aborted) setRead(result);
    });
    return () => previewRead.current?.abort();
  }, [copy.id, copy.retention_id, request]);

  const preview = read?.ok === true ? read.result : undefined;
  async function checkAgain(settle?: DiscardedRepairDeletion) {
    previewRead.current?.abort();
    const controller = new AbortController();
    previewRead.current = controller;
    setRead(undefined);
    const result = await request("preview_discarded_repair_deletion", {
      id: copy.id, retention_id: copy.retention_id,
    }, controller.signal);
    if (controller.signal.aborted) return;
    if (settle !== undefined && !result.ok && result.kind === "server" && result.body?.name === "not_found") {
      onDeleted(copy, settle);
      return;
    }
    if (result.ok) setUnconfirmed(undefined);
    setRead(result);
  }

  async function confirm() {
    if (preview === undefined || deleting || unconfirmed !== undefined) return;
    setDeleting(true);
    setNotice(undefined);
    const result = await request("delete_discarded_repair", {
      id: copy.id, retention_id: copy.retention_id, version: preview.version,
    });
    if (result.ok) {
      onDeleted(copy, preview);
      return;
    }
    setDeleting(false);
    if (replyUnconfirmed(result)) {
      setUnconfirmed(preview);
      setNotice("Highbay couldn’t confirm whether this copy was deleted. Check again before trying again.");
    } else if (result.kind === "server" && result.body?.name === "preview_changed") {
      setNotice("Files or Git state in this copy changed while you were reviewing it, so nothing was deleted. Review the updated list below before deleting.");
      void checkAgain();
    } else {
      setNotice(result.message);
      void checkAgain();
    }
  }

  const interrupted = preview?.interrupted ?? copy.deletion_interrupted;
  const needsCheck = unconfirmed !== undefined || read?.ok === false;
  const ready = preview !== undefined && !needsCheck;
  return <ModalDialog id="discarded-repair-deletion" open
    title={interrupted ? "Finish deleting this copy?" : "Delete this copy permanently?"}
    initialFocus={cancel} opener={opener} returnFocusTo={returnFocusTo}
    availability={availability} dismissible={!deleting} onClose={onClose}
    footer={<>
      <Button ref={cancel} variant="secondary" disabled={deleting} onClick={onClose}>Cancel</Button>
      {needsCheck ? <Button variant="secondary" availability={availability} disabled={read === undefined}
        onClick={() => { if (unconfirmed === undefined) setNotice(undefined); void checkAgain(unconfirmed); }}>Check again</Button> : null}
      <WorkspaceWriteButton variant="primary" availability={availability} busy={deleting}
        disabled={!ready} onClick={() => void confirm()}>
        {deleting ? "Deleting…" : "Delete copy permanently"}
      </WorkspaceWriteButton>
    </>}>
    {notice === undefined ? null : <Alert role="alert" variant="warning">{notice}</Alert>}
    {read === undefined ? <p role="status">Checking what’s in this copy…</p>
      : read.ok ? <DeletionContents preview={read.result} />
      : <Alert role="alert" variant="warning">{read.message}</Alert>}
  </ModalDialog>;
}

// DeletionContents shows the paths and Git evidence reviewed for deletion.
function DeletionContents({ preview }: { preview: DiscardedRepairDeletion }) {
  const evidence = [
    { label: "Staged changes", paths: preview.staged },
    { label: "Uncommitted changes", paths: preview.unstaged },
    { label: "Untracked files", paths: preview.untracked },
    { label: "Ignored files", paths: preview.ignored },
    { label: "Nested Git work", paths: preview.nested },
  ];
  return <div className="discarded-deletion-contents">
    {preview.folder_present ? <p>Close editors or terminals using this folder before deleting.</p> : null}
    {preview.interrupted && preview.folder !== preview.original_folder ? <p>
      The original folder was moved. Deleting affects only the private artifacts listed here.
      Any folder now at <code>{preview.original_folder}</code> stays in place.
    </p> : null}
    <dl>
      <dt>{preview.folder_present ? "Folder" : "Folder absent"}</dt><dd><code>{preview.folder}</code></dd>
      <dt>{preview.branch_present ? "Branch" : "Branch absent"}</dt><dd><code>{preview.branch}</code></dd>
      {preview.branch_tip === undefined ? null : <><dt>Branch tip</dt><dd><code>{preview.branch_tip}</code></dd></>}
      {preview.registration === undefined ? null : <><dt>Git registration</dt><dd><code>{preview.registration}</code></dd></>}
    </dl>
    <p>{preview.folder_present
      ? <>Deleting removes this folder, its Git registration, and branch <code>{preview.branch}</code> permanently.</>
      : "Deleting permanently removes the remaining Git information shown above."}</p>
    {evidence.filter(({ paths }) => paths.length > 0).map(({ label, paths }) => <section key={label}>
      <h3>{label}</h3>
      <ul>{paths.map((path) => <li key={path}><code>{path}</code></li>)}</ul>
    </section>)}
    {preview.links.length === 0 ? null : <section>
      <h3>Symbolic links</h3>
      <ul>{preview.links.map((link) => <li key={link.path}><code>{link.path}</code> → <code>{link.target}</code></li>)}</ul>
    </section>}
  </div>;
}
