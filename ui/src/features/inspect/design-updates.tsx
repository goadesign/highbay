// Design history shows the saved edits beside the design they changed:
// current work first, then earlier edits, each with the actions its state
// permits. It opens in the rail detail pane, so the design stays readable
// behind it; viewing an earlier version keeps the pane open beside that
// version until the person goes back or opens the current one.
import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import type { DesignChangeSubject, Operations, DesignUpdate, DesignUpdates as SavedDesignUpdates, RevisionDecision } from "../../types";
import { designChangePosition } from "../../domain/design-path";
import type { DesignPosition, WalkPosition, WorkspaceAddress } from "../../domain/journey";
import { needsYouLabel } from "../../domain/roles";
import { decisionRemovalLabel, exampleReviewLabel, preservedReviewLabel } from "../../review-labels";
import { reviewableUpdateAnswers } from "../../workspace-route";
import { DetailPane, LinkButton, WorkspaceLink, WorkspaceWriteButton, renderMessageMarkdown, useNarrowViewport, type ActionAvailability } from "../../ui";

type ConflictChoice = Operations["resolve_design_update"]["request"]["resolution"];

interface DesignUpdatesProps {
  changeID: string;
  revision: string;
  updates: SavedDesignUpdates;
  decisions?: readonly RevisionDecision[];
  shownReceipt?: string;
  open: boolean;
  selected?: string;
  // availability keeps history server actions focusable during transient
  // reconnect; pending reflects an in-flight update mutation.
  availability?: ActionAvailability;
  pending?: boolean;
  disabled?: boolean;
  error: string | null;
  onClose: () => void;
  onNavigate: (next: WorkspaceAddress) => void;
  // onViewVersion opens an earlier version while keeping this pane open
  // beside it; when omitted, viewing navigates like any other link.
  onViewVersion?: (next: WorkspaceAddress) => void;
  // A linked design or answer receipt restores this update's row on Back.
  onOpenUpdateLink?: (next: WorkspaceAddress, updateID: string) => void;
  // address is the stage address behind the pane. Viewing a version is
  // the one navigation that keeps the pane open; any other address
  // change calls onForceClose so the pane never lingers over the next
  // stage. Both are optional for embedders without stage navigation.
  address?: WorkspaceAddress;
  onForceClose?: () => void;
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
  const narrow = useNarrowViewport();
  useEffect(() => {
    if (!props.open || props.selected === undefined) return;
    const row = document.getElementById("design-update-" + props.selected);
    row?.focus();
    row?.scrollIntoView({ block: "center" });
  }, [props.open, props.selected]);

  const previousAddressRef = useRef(props.address);
  const previewKeptRef = useRef(false);
  useEffect(() => {
    const previous = previousAddressRef.current;
    previousAddressRef.current = props.address;
    if (previous === undefined || props.address === undefined) return;
    // Only leaving the stage closes the pane: a revision advancing under
    // it (a saved edit applying, or a previewed version) is the same
    // stage, and the pane follows the edit it is showing.
    if (addressStageKey(previous) === addressStageKey(props.address)) return;
    if (previewKeptRef.current) {
      previewKeptRef.current = false;
      return;
    }
    props.onForceClose?.();
  }, [props.address]);
  const viewVersion = (next: WorkspaceAddress) => {
    previewKeptRef.current = true;
    (props.onViewVersion ?? props.onNavigate)(next);
  };

  if (!props.open) return null;
  const current = props.updates.items.filter(isCurrentUpdate);
  const history = props.updates.items.filter((item) => !isCurrentUpdate(item)).reverse();
  const controls = { ...props, shownReceipt: narrow ? undefined : props.shownReceipt, onViewVersion: viewVersion };
  // Both groups share one keyed list so a status change can move a row
  // without remounting its controls or closing its saved text.
  const rows = [
    ...(current.length === 0 ? [] : [
      <p className="hp-group" key="now-heading">Now</p>,
      ...current.map((item) => <UpdateRow key={item.update_id} item={item} controls={controls} />),
    ]),
    ...(history.length === 0 ? [] : [
      <p className="hp-group" key="earlier-heading">Earlier</p>,
      ...history.map((item) => <UpdateRow key={item.update_id} item={item} controls={controls} />),
    ]),
  ];
  return (
    <DetailPane place="rail" title="History" returnTo="your request" onClose={props.onClose}>
      {props.error === null ? null : <p className="dp-lead" role="alert">{props.error}</p>}
      {props.selected !== undefined && !props.updates.items.some(({ update_id }) => update_id === props.selected) ?
        <p className="dp-lead">This update is unavailable.</p> : current.length === 0 && history.length === 0 ? <p className="dp-lead">No design updates yet.</p> : null}
      {current.every((item) => item.input.kind === "change_request") ? null : <p className="dp-lead">
        Pending updates must be resolved before you can agree.
      </p>}
      {rows}
    </DetailPane>
  );
}

/** addressStageKey names the stage an address opens, ignoring revision and in-stage selection. */
function addressStageKey(address: WorkspaceAddress): string {
  const designKey = (design: DesignPosition | undefined) =>
    [design?.kind ?? "", design?.kind === "document" || design?.kind === "source" ? design.file ?? "" : ""].join(":");
  switch (address.kind) {
    case "change":
      return ["change", address.id, designKey(address.proposal?.design)].join(":");
    case "project-design":
      return ["project-design", designKey(address.design)].join(":");
    case "verdict":
      return ["verdict", address.id, address.runID].join(":");
    default:
      return address.kind;
  }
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

/** statusPill maps an update's state to the board pill tone and words. */
function statusPill({ input, status }: DesignUpdate): { tone: string; label: string; sub?: string } {
  switch (status.state) {
    case "applied": {
      if (input.kind === "change_request") return { tone: "ok", label: "Applied" };
      const sub = [status.changes.length === 0 ? "Wording only" : "Updated design",
        status.reworded ? "Reworded by the Architect" : null].filter((part) => part !== null).join(" · ");
      return { tone: "ok", label: "Applied", sub };
    }
    case "applying":
      return { tone: "run", label: "Applying" };
    case "needs_attention":
      return { tone: "you", label: needsYouLabel };
    case "cancelled":
      return { tone: "", label: input.kind === "change_request" ? "Withdrawn" : STATUS.cancelled };
    default:
      return { tone: "", label: STATUS[status.state] };
  }
}

/** requestWalk opens the exact subject on its original saved flow. */
function requestWalk(target: DesignChangeSubject["target"]): WalkPosition | undefined {
  switch (target.kind) {
    case "scope": return undefined;
    case "example": return { kind: "flow", flowKey: target.flow_key, path: { kind: "example", key: target.example_key } };
    case "flow": return { kind: "flow", flowKey: target.flow_key };
    case "step": return { kind: "flow", flowKey: target.flow_key, stepKey: target.step_key };
  }
}

/** UpdateRow keeps the original input with the disposition the server recorded. */
function UpdateRow({ item, controls }: { item: DesignUpdate; controls: DesignUpdatesProps }) {
  const [readText, setReadText] = useState(false);
  const heading = useRef<HTMLDivElement>(null);
  const focusedControl = useRef<HTMLElement | null>(null);
  const withdrawing = useRef<HTMLButtonElement | null>(null);
  const { input, source, status, update_id: id } = item;
  const current = isCurrentUpdate(item);
  const pill = statusPill(item);
  const actionBusy = Boolean(controls.pending || controls.disabled);
  const canReviewAnswers = controls.shownReceipt !== id && controls.decisions !== undefined &&
    reviewableUpdateAnswers(item, controls.decisions).size > 0;

  // Moving a focused row or removing a completed action can drop DOM focus.
  // Restore it within this update while leaving focus elsewhere untouched.
  useLayoutEffect(() => {
    const withdrawal = withdrawing.current;
    if (withdrawal !== null && !actionBusy) {
      withdrawing.current = null;
      if (document.activeElement === document.body) {
        (withdrawal.isConnected ? withdrawal : heading.current)?.focus();
      }
    }
    const focused = focusedControl.current;
    if (focused === null || document.activeElement !== document.body) return;
    (focused.isConnected ? focused : heading.current)?.focus({ preventScroll: true });
  }, [actionBusy, current, canReviewAnswers]);

  const request = input.kind === "change_request" ? input : undefined;
  const canCancel = status.state === "pending" || (request !== undefined && status.state === "applying") ||
    (status.state === "needs_attention" && status.attention.kind !== "conflict");
  const path = input.kind === "document_edit" ? input.path : undefined;
  const title = path !== undefined ? formatUpdatePath(path)
    : input.kind === "resolve_removal" || input.kind === "resolve_question_answer" ? "Earlier choice"
    : input.kind === "resolve_example_review" ? "Earlier example"
    : input.kind === "resolve_preserved_review" ? "Earlier preserved behavior"
    : input.kind === "answer" ? "Changed answer" : input.kind === "restore" ? "Restore a design"
    : request !== undefined ? request.subject_title : "Undo an update";
  const original = request === undefined || item.base.from.kind !== "revision" ? undefined : item.base.from.request_revision;
  const subjectWalk = request === undefined ? undefined : requestWalk(request.subject.target);
  const originalAddress: WorkspaceAddress | undefined = original === undefined ? undefined : {
    kind: "change", id: controls.changeID,
    proposal: subjectWalk === undefined
      ? { revision: original, saved: true, design: { kind: "overview" } }
      : { revision: original, saved: true, walk: subjectWalk },
  };
  const address = (revision: string): WorkspaceAddress => ({
    kind: "change", id: controls.changeID,
    proposal: request === undefined
      ? { revision, saved: true, design: { kind: "document", file: path } }
      : { revision, saved: true, design: { kind: "overview" } },
  });
  const viewVersion = controls.onViewVersion ?? controls.onNavigate;
  const openUpdateLink = (next: WorkspaceAddress) => {
    if (controls.onOpenUpdateLink === undefined) controls.onNavigate(next);
    else controls.onOpenUpdateLink(next, id);
  };
  const subjectLabel = request?.flow_title === undefined ? title : `${title} in ${request.flow_title}`;
  const outside = source === "outside_file";
  const showTextToggle = input.kind === "document_edit";
  const showAppliedActions = status.state === "applied" && input.kind !== "resolve_question_answer";
  const showActions = showTextToggle || canCancel || showAppliedActions;
  return (
    <article className="he" data-selected={id === controls.selected || undefined}
      data-needs-you={status.state === "needs_attention" || undefined}
      onFocusCapture={(event) => { focusedControl.current = event.target; }}
      onBlurCapture={() => { focusedControl.current = null; }}>
      <div className="he-top" id={"design-update-" + id} ref={heading} tabIndex={-1}
        data-request={request !== undefined || undefined}
        data-jump-highlight={id === controls.selected || undefined}>
        {request === undefined ? <b>{title}</b> : (
          <div className="he-subject">
            <b>{originalAddress === undefined ? title : (
              <WorkspaceLink variant="accent" address={originalAddress}
                label={`View original ${subjectLabel}`} onNavigate={openUpdateLink}>{title}</WorkspaceLink>
            )}</b>
            {request.flow_title === undefined ? null : <p className="he-meta">{request.flow_title}</p>}
          </div>
        )}
        <time dateTime={item.accepted_at}>{new Date(item.accepted_at).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" })}</time>
      </div>
      {outside ? <p className="he-meta">Changed on disk</p> : null}
      <span className="st" data-tone={pill.tone === "" ? undefined : pill.tone}>
        {pill.label}
        {pill.sub === undefined ? null : <small> · {pill.sub}</small>}
      </span>
      {input.kind === "answer" ? (
        <div className="words">
          {input.choices.map((choice) => (
            <div key={choice.decision_key}>{renderMessageMarkdown(choice.answer, { softBreak: "space" })}</div>
          ))}
        </div>
      ) : null}
      {request === undefined ? null : <div className="words">{renderMessageMarkdown(request.text, { softBreak: "space" })}</div>}
      {input.kind !== "resolve_removal" ? null : (
        <div className="words">
          <strong>{decisionRemovalLabel[input.action]}</strong> · {input.previous.option}
        </div>
      )}
      {input.kind !== "resolve_question_answer" ? null : (
        <div className="words">
          {input.response.kind === "choose" ? renderMessageMarkdown(input.response.answer, { softBreak: "space" }) : (
            <><strong>{decisionRemovalLabel[input.response.kind]}</strong> · {input.previous.answer}</>
          )}
        </div>
      )}
      {input.kind !== "resolve_example_review" ? null : (
        <div className="words">
          <strong>{input.response.kind === "keep" ? exampleReviewLabel.keep
            : input.current === undefined ? exampleReviewLabel.acceptRemoval : exampleReviewLabel.accept}</strong>
          {" · "}{input.previous.scenario}: {input.previous.expected_outcome}
        </div>
      )}
      {input.kind !== "resolve_preserved_review" ? null : (
        <div className="words">
          <strong>{preservedReviewLabel[input.response.kind]}</strong> · {input.previous.text}
        </div>
      )}
      {item.reply === undefined ? null : (
        <div className="words">{renderMessageMarkdown(item.reply.answer, { softBreak: "space" })}</div>
      )}
      {input.kind !== "document_edit" || !readText ? null : (
        <div className="words"><pre tabIndex={0}><code>{input.markdown}</code></pre></div>
      )}
      {status.state === "needs_attention" ? <UpdateAttention attention={status.attention} id={id} controls={controls} /> : null}
      {showAppliedActions && status.changes.length > 0 ? (
        <div className="what">
          <div className="chips">
            <em>Also updated</em>
            {status.changes.map((change) => (
              <span className="chip" key={JSON.stringify([change.kind, change.parent_key, change.key])}>
                <WorkspaceLink
                  address={{
                    kind: "change", id: controls.changeID, proposal: {
                      revision: status.request_revision, design: designChangePosition(change),
                    },
                  }} onNavigate={controls.onNavigate}>{change.title}</WorkspaceLink>
              </span>
            ))}
          </div>
        </div>
      ) : null}
      {!showActions ? null : (
        <div className="he-acts">
          {showTextToggle ? (
            <LinkButton variant="text" aria-expanded={readText} onClick={() => setReadText(!readText)}>
              {readText ? "Hide saved text" : "Read saved text"}
            </LinkButton>
          ) : null}
          {canReviewAnswers ? (
            <WorkspaceLink variant="accent" address={{ kind: "change", id: controls.changeID, proposal: {
              revision: controls.revision, receipt: { kind: "update", updateID: id },
            } }} onNavigate={openUpdateLink}>Review answers</WorkspaceLink>
          ) : null}
          {canCancel ? (
            <WorkspaceWriteButton variant="secondary" availability={controls.availability} disabled={actionBusy}
              aria-label={request === undefined ? undefined : `Withdraw request for ${subjectLabel}`}
              onClick={(event) => {
              if (request !== undefined && document.activeElement === event.currentTarget) {
                withdrawing.current = event.currentTarget;
              }
              controls.onCancel(id);
            }}>
              {request === undefined ? "Cancel update" : "Withdraw request"}
            </WorkspaceWriteButton>
          ) : null}
          {!showAppliedActions ? null : (
            <>
              <WorkspaceLink variant="accent" address={address(status.request_revision)}
                onNavigate={request === undefined ? viewVersion : openUpdateLink}>
                {request === undefined ? "View this version" : "View resulting version"}
              </WorkspaceLink>
              <WorkspaceWriteButton variant="ghost" availability={controls.availability} disabled={actionBusy} onClick={() => controls.onUndo(id)}>Undo</WorkspaceWriteButton>
              {status.request_revision === controls.revision ? null : (
                <WorkspaceWriteButton variant="ghost" availability={controls.availability} disabled={actionBusy}
                  onClick={() => controls.onRestore(status.request_revision)}>Restore this version</WorkspaceWriteButton>
              )}
            </>
          )}
        </div>
      )}
    </article>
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
    case "conflict": {
      const actionBusy = Boolean(controls.pending || controls.disabled);
      return (
        <section className="request-comparison">
          <p>Conflicting edits on the same lines.</p>
          <div><strong>Original</strong>{renderMessageMarkdown(attention.base_text, { softBreak: "space" })}</div>
          <div><strong>Your edit</strong>{renderMessageMarkdown(attention.user_text, { softBreak: "space" })}</div>
          <div><strong>Architect</strong>{renderMessageMarkdown(attention.architect_text, { softBreak: "space" })}</div>
          <div className="request-actions">
            <WorkspaceWriteButton variant="secondary" availability={controls.availability} disabled={actionBusy} onClick={() => controls.onResolve(id, "use_user_edit")}>Use your edit</WorkspaceWriteButton>
            <WorkspaceWriteButton variant="ghost" availability={controls.availability} disabled={actionBusy}
              onClick={() => controls.onResolve(id, "keep_architect_version")}>Keep Architect’s version</WorkspaceWriteButton>
          </div>
        </section>
      );
    }
  }
}
