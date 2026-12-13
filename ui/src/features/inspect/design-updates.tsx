// Design updates shows the saved edits and offers the actions their current state permits
// using DDD's clean request-card layout (doc--updates.html).
import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import type { Operations, DesignUpdate, DesignUpdates as SavedDesignUpdates } from "../../types";
import { designChangePosition } from "../../domain/design-path";
import type { WorkspaceAddress } from "../../domain/journey";
import { needsYouLabel } from "../../domain/roles";
import { exampleReviewLabel, preservedReviewLabel } from "../../review-labels";
import { decisionRemovalLabel } from "../../workspace-route";
import { Badge, Button, LinkButton, ModalDialog, WorkspaceLink, renderMessageMarkdown } from "../../ui";

type ConflictChoice = Operations["resolve_design_update"]["request"]["resolution"];

interface DesignUpdatesProps {
  changeID: string;
  revision: string;
  updates: SavedDesignUpdates;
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
  pending: "Pending", applying: "Applying", needs_attention: needsYouLabel,
  applied: "Applied", not_applied: "Not applied", cancelled: "Cancelled",
};

/** DesignUpdates keeps current work above the history and links to exact saved results. */
export function DesignUpdates(props: DesignUpdatesProps) {
  useEffect(() => {
    if (!props.open || props.selected === undefined) return;
    const row = document.getElementById("design-update-" + props.selected);
    row?.focus();
    row?.scrollIntoView({ block: "center" });
  }, [props.open, props.selected]);

  const current = props.updates.items.filter(isCurrentUpdate);
  const history = props.updates.items.filter((item) => !isCurrentUpdate(item)).reverse();
  // Both groups share one keyed list so a status change can move a row
  // without remounting its controls or closing its saved text.
  const rows = [
    ...(current.length === 0 ? [] : [
      <h3 key="pending-heading">Pending ({current.length})</h3>,
      ...current.map((item) => <UpdateRow key={item.update_id} item={item} controls={props} />),
    ]),
    ...(history.length === 0 ? [] : [
      <h3 key="earlier-heading">Earlier</h3>,
      ...history.map((item) => <UpdateRow key={item.update_id} item={item} controls={props} />),
    ]),
  ];
  return (
    <ModalDialog id="highbay-workspace-design-updates" variant="sheet" open={props.open} title="Design updates"
      onClose={props.onClose}>
      {props.error === null ? null : <p role="alert">{props.error}</p>}
      {props.selected !== undefined && !props.updates.items.some(({ update_id }) => update_id === props.selected) ?
        <p>This update is unavailable.</p> : current.length === 0 && history.length === 0 ? <p>No design updates yet.</p> : null}
      {current.length === 0 ? null : <p>Pending updates must finish before you can agree.</p>}
      {rows.length === 0 ? null : <div className="document-update-history">{rows}</div>}
    </ModalDialog>
  );
}

/** isCurrentUpdate identifies edits that can still change the design. */
function isCurrentUpdate({ status }: DesignUpdate): boolean {
  return status.state === "pending" || status.state === "applying" || status.state === "needs_attention";
}

function formatUpdatePath(filePath: string): string {
  const base = filePath.split("/").pop()?.replace(/\.md$/i, "") ?? filePath;
  if (base === "README" || base === "DESIGN") return "Design overview";
  const words = base.replace(/[-_]+/g, " ").trim();
  return words === "" ? filePath : words.charAt(0).toUpperCase() + words.slice(1);
}

/** UpdateRow keeps the original input with the disposition the server recorded. */
function UpdateRow({ item, controls }: { item: DesignUpdate; controls: DesignUpdatesProps }) {
  const [readText, setReadText] = useState(false);
  const heading = useRef<HTMLDivElement>(null);
  const focusedControl = useRef<HTMLElement | null>(null);
  const { input, source, status, update_id: id } = item;
  const current = isCurrentUpdate(item);

  // Moving a focused row or removing a completed action can drop DOM focus.
  // Restore it within this update while leaving focus elsewhere untouched.
  useLayoutEffect(() => {
    const focused = focusedControl.current;
    if (focused === null || document.activeElement !== document.body) return;
    (focused.isConnected ? focused : heading.current)?.focus({ preventScroll: true });
  }, [current]);

  const canCancel = status.state === "pending" || (status.state === "needs_attention" && status.attention.kind !== "conflict");
  const path = input.kind === "document_edit" ? input.path : undefined;
  const title = path !== undefined ? formatUpdatePath(path)
    : input.kind === "resolve_removal" || input.kind === "resolve_question_answer" ? "Earlier choice"
    : input.kind === "resolve_example_review" ? "Earlier example"
    : input.kind === "resolve_preserved_review" ? "Earlier preserved behavior"
    : input.kind === "answer" ? "Changed answer" : input.kind === "restore" ? "Restore a design" : "Undo an update";
  const address = (revision: string): WorkspaceAddress => ({
    kind: "change", id: controls.changeID, proposal: { revision, saved: true, design: { kind: "document", file: path } },
  });
  return (
    <div className="request-card"
      onFocusCapture={(event) => { focusedControl.current = event.target; }}
      onBlurCapture={() => { focusedControl.current = null; }}>
      {status.state === "needs_attention" ? <span className="conflict-label">{needsYouLabel}</span> : null}
      <div className="request-card-head" id={"design-update-" + id} ref={heading} tabIndex={-1}
        data-jump-highlight={id === controls.selected || undefined}>
        <strong title={path}>{title}</strong>
        {status.state === "needs_attention" ? null : <Badge variant="outline">{STATUS[status.state]}</Badge>}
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
      {input.kind === "answer" ? input.choices.map((choice) => (
        <blockquote className="request-answer-quote" key={choice.decision_key}>
          {renderMessageMarkdown(choice.answer, { softBreak: "space" })}
        </blockquote>
      )) : null}
      {input.kind !== "resolve_removal" ? null : (
        <blockquote className="request-answer-quote">
          <strong>{decisionRemovalLabel[input.action]}</strong> · {input.previous.option}
        </blockquote>
      )}
      {input.kind !== "resolve_question_answer" ? null : (
        <blockquote className="request-answer-quote">
          {input.response.kind === "choose" ? renderMessageMarkdown(input.response.answer, { softBreak: "space" }) : (
            <><strong>{decisionRemovalLabel[input.response.kind]}</strong> · {input.previous.answer}</>
          )}
        </blockquote>
      )}
      {input.kind !== "resolve_example_review" ? null : (
        <blockquote className="request-answer-quote">
          <strong>{input.response.kind === "keep" ? exampleReviewLabel.keep
            : input.current === undefined ? exampleReviewLabel.acceptRemoval : exampleReviewLabel.accept}</strong>
          {" · "}{input.previous.scenario}: {input.previous.expected_outcome}
        </blockquote>
      )}
      {input.kind !== "resolve_preserved_review" ? null : (
        <blockquote className="request-answer-quote">
          <strong>{preservedReviewLabel[input.response.kind]}</strong> · {input.previous.text}
        </blockquote>
      )}
      {item.reply === undefined ? null : (
        <blockquote className="request-answer-quote">
          {renderMessageMarkdown(item.reply.answer, { softBreak: "space" })}
        </blockquote>
      )}
      {input.kind !== "document_edit" || !readText ? null : <pre tabIndex={0}><code>{input.markdown}</code></pre>}
      {status.state === "needs_attention" ? <UpdateAttention attention={status.attention} id={id} controls={controls} /> : null}
      {canCancel ? (
        <div className="request-actions">
          <Button variant="ghost" disabled={controls.disabled} onClick={() => controls.onCancel(id)}>Cancel update</Button>
        </div>
      ) : null}
      {status.state === "applied" && input.kind !== "resolve_question_answer" ? (
        <>
          <div className="document-update-meta">
            <span>Applied · {status.changes.length === 0 ? "Wording only" : "Updated design"}</span>
            {status.reworded ? <span>Reworded by Architect</span> : null}
          </div>
          {status.changes.length === 0 ? null : (
            <div className="document-update-result">
              <strong>Also updated:</strong>
              {status.changes.map((change) => (
                <WorkspaceLink key={JSON.stringify([change.kind, change.parent_key, change.key])}
                  address={{
                    kind: "change", id: controls.changeID, proposal: {
                      revision: status.request_revision, design: designChangePosition(change),
                    },
                  }} onNavigate={controls.onNavigate}>{change.title}</WorkspaceLink>
              ))}
            </div>
          )}
          <div className="request-actions">
            <Button variant="ghost" disabled={controls.disabled} onClick={() => controls.onUndo(id)}>Undo</Button>
            <WorkspaceLink address={address(status.request_revision)} onNavigate={controls.onNavigate}>Open this version</WorkspaceLink>
            {status.request_revision === controls.revision ? null : (
              <span className="request-action-end">
                <Button variant="ghost" disabled={controls.disabled}
                  onClick={() => controls.onRestore(status.request_revision)}>Restore this version</Button>
              </span>
            )}
          </div>
        </>
      ) : null}
    </div>
  );
}

/** UpdateAttention shows the saved question or the two edits and their shared base. */
function UpdateAttention({ attention, id, controls }: {
  attention: Extract<DesignUpdate["status"], { state: "needs_attention" }>["attention"];
  id: string;
  controls: DesignUpdatesProps;
}) {
  switch (attention.kind) {
    case "opened_question":
      return (
        <p>
          <strong>Question opened:</strong> {attention.prompt}{" "}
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
        </p>
      );
    case "cannot_apply":
      return renderMessageMarkdown(attention.reason, { softBreak: "space" });
    case "conflict":
      return (
        <section className="request-comparison">
          <p>Conflicting edits on the same lines.</p>
          <div><strong>Original</strong>{renderMessageMarkdown(attention.base_text, { softBreak: "space" })}</div>
          <div><strong>Your edit</strong>{renderMessageMarkdown(attention.user_text, { softBreak: "space" })}</div>
          <div><strong>Architect</strong>{renderMessageMarkdown(attention.architect_text, { softBreak: "space" })}</div>
          <div className="request-actions">
            <Button variant="secondary" disabled={controls.disabled} onClick={() => controls.onResolve(id, "use_user_edit")}>Use your edit</Button>
            <Button variant="ghost" disabled={controls.disabled}
              onClick={() => controls.onResolve(id, "keep_architect_version")}>Keep Architect’s version</Button>
          </div>
        </section>
      );
  }
}
