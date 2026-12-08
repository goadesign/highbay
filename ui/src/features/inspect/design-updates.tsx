// Design updates shows the saved edits and offers the actions their current state permits.
import React, { useEffect, useState } from "react";
import type { Operations, DesignUpdate, DesignUpdates as SavedDesignUpdates } from "../../types";
import { designChangePosition } from "../../domain/design-path";
import type { WorkspaceAddress } from "../../domain/journey";
import { Badge, Button, Ledger, LedgerRow, LinkButton, ModalDialog, WorkspaceLink, renderMessageMarkdown } from "../../ui";

type ConflictChoice = Operations["resolve_design_update"]["request"]["resolution"];

interface DesignUpdatesProps {
  changeID: string;
  revision: string;
  updates: SavedDesignUpdates;
  questions?: ReadonlyMap<string, string>;
  open: boolean;
  selected?: string;
  disabled: boolean;
  error: string | null;
  onClose: () => void;
  onNavigate: (next: WorkspaceAddress) => void;
  onCancel: (updateID: string) => void;
  onResolve: (updateID: string, resolution: ConflictChoice) => void;
  onUndo: (updateID: string) => void;
  onRestore: (revision: string) => void;
}

const STATUS: Record<DesignUpdate["status"]["state"], string> = {
  pending: "Pending", applying: "Applying", needs_attention: "Needs you",
  applied: "Applied", not_applied: "Not applied", cancelled: "Cancelled",
};

/** DesignUpdates keeps current work above the history and links to exact saved results. */
export function DesignUpdates(props: DesignUpdatesProps) {
  useEffect(() => {
    if (!props.open || props.selected === undefined) return;
    const row = document.getElementById("design-update-" + props.selected);
    row?.focus();
    row?.scrollIntoView({ block: "nearest" });
  }, [props.open, props.selected]);

  const current = props.updates.items.filter(({ status }) => status.state === "pending" ||
    status.state === "applying" || status.state === "needs_attention");
  const history = props.updates.items.filter(({ status }) => status.state === "applied" ||
    status.state === "not_applied" || status.state === "cancelled").reverse();
  return <ModalDialog id="highbay-workspace-design-updates" open={props.open} title="Design updates"
    onClose={props.onClose}>
    {props.error === null ? null : <p role="alert">{props.error}</p>}
    {props.selected !== undefined && !props.updates.items.some(({ update_id }) => update_id === props.selected) ?
      <p>This update is unavailable.</p> : current.length === 0 && history.length === 0 ? <p>No design updates yet.</p> : null}
    {current.length === 0 ? null : <p>Pending updates must finish before you can agree.</p>}
    {current.length === 0 ? null : <section className="document-update-history">
      <h3>Pending ({current.length})</h3>
      <Ledger label="Current updates">
        {current.map((item) => <UpdateRow key={item.update_id} item={item} controls={props} />)}
      </Ledger>
    </section>}
    {history.length === 0 ? null : <section className="document-update-history">
      <h3>Applied</h3>
      <Ledger label="Update history">{history.map((item) => <UpdateRow key={item.update_id} item={item} controls={props} />)}</Ledger>
    </section>}
  </ModalDialog>;
}

/** UpdateRow keeps the original input with the disposition the server recorded. */
function UpdateRow({ item, controls }: { item: DesignUpdate; controls: DesignUpdatesProps }) {
  const [readText, setReadText] = useState(false);
  const { input, source, status, update_id: id } = item;
  const canCancel = status.state === "pending" || (status.state === "needs_attention" && status.attention.kind !== "conflict");
  const path = input.kind === "document_edit" ? input.path : undefined;
  const title = path ?? (input.kind === "answer" ? "Changed answer" : input.kind === "restore" ? "Restore a design" : "Undo an update");
  const address = (revision: string): WorkspaceAddress => ({
    kind: "change", id: controls.changeID, proposal: { revision, design: { kind: "document", file: path } },
  });
  return <LedgerRow>
    <div className="workspace-actions" id={"design-update-" + id} tabIndex={id === controls.selected ? -1 : undefined}>
      <strong>{title}</strong>
      <Badge variant={status.state === "needs_attention" ? "warning" : "outline"}>{STATUS[status.state]}</Badge>
    </div>
    <div className="document-update-meta">
      <time dateTime={item.accepted_at}>{new Date(item.accepted_at).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" })}</time>
      {source === "outside_file" ? <span>Changed on disk</span> : null}
      {input.kind !== "document_edit" ? null : (
        <LinkButton variant="text" aria-expanded={readText} onClick={() => setReadText(!readText)}>
          {readText ? "Hide saved text" : "Read saved text"}
        </LinkButton>
      )}
    </div>
    {input.kind === "answer" ? <blockquote>{input.answer}</blockquote> : null}
    {input.kind !== "document_edit" || !readText ? null : <pre tabIndex={0}><code>{input.markdown}</code></pre>}
    {status.state === "needs_attention" ? <UpdateAttention attention={status.attention} id={id} controls={controls} /> : null}
    {canCancel ? (
      <Button variant="ghost" disabled={controls.disabled} onClick={() => controls.onCancel(id)}>Cancel update</Button>
    ) : null}
    {status.state === "applied" ? <>
      <p><strong>Applied · {status.changes.length === 0 ? "Wording only" : "Updated design"}</strong></p>
      {status.reworded ? <p>Reworded by Architect</p> : null}
      {status.changes.length === 0 ? null : <div className="document-update-result">
        <strong>Also updated:</strong>
        {status.changes.map((change) => <WorkspaceLink key={JSON.stringify([change.kind, change.parent_key, change.key])}
          address={{ kind: "change", id: controls.changeID, proposal: {
            revision: status.request_revision, design: designChangePosition(change),
          } }} onNavigate={controls.onNavigate}>{change.title}</WorkspaceLink>)}
      </div>}
      <div className="workspace-actions">
        <WorkspaceLink address={address(status.request_revision)} onNavigate={controls.onNavigate}>Open this version</WorkspaceLink>
        <Button variant="ghost" disabled={controls.disabled} onClick={() => controls.onUndo(id)}>Undo</Button>
        {status.request_revision === controls.revision ? null : (
          <Button variant="ghost" disabled={controls.disabled}
            onClick={() => controls.onRestore(status.request_revision)}>Restore this version</Button>
        )}
      </div>
    </> : null}
  </LedgerRow>;
}

/** UpdateAttention shows the saved question or the two edits and their shared base. */
function UpdateAttention({ attention, id, controls }: {
  attention: Extract<DesignUpdate["status"], { state: "needs_attention" }>["attention"];
  id: string;
  controls: DesignUpdatesProps;
}) {
  switch (attention.kind) {
    case "opened_question": {
      const prompt = controls.questions?.get(attention.question_id);
      const link = (
        <WorkspaceLink
          address={{
            kind: "change",
            id: controls.changeID,
            proposal: { revision: controls.revision, decision: attention.question_id },
          }}
          onNavigate={controls.onNavigate}
        >
          Answer →
        </WorkspaceLink>
      );
      return (
        <p>
          <strong>{prompt === undefined ? "Question opened" : "Question opened:"}</strong>{" "}
          {prompt === undefined ? null : <>{prompt} </>}
          {link}
        </p>
      );
    }
    case "cannot_apply":
      return renderMessageMarkdown(attention.reason);
    case "conflict":
      return <section className="document-update-conflict">
        <p>Conflicting edits on the same lines.</p>
        <h4>Original text</h4><pre><code>{attention.base_text}</code></pre>
        <div className="inspect-comparison">
          <div><h4>Your edit</h4><pre><code>{attention.user_text}</code></pre></div>
          <div><h4>Architect’s version</h4><pre><code>{attention.architect_text}</code></pre></div>
        </div>
        <div className="workspace-actions">
          <Button variant="secondary" disabled={controls.disabled} onClick={() => controls.onResolve(id, "use_user_edit")}>Use your edit</Button>
          <Button variant="ghost" disabled={controls.disabled}
            onClick={() => controls.onResolve(id, "keep_architect_version")}>Keep Architect’s version</Button>
        </div>
      </section>;
  }
}
