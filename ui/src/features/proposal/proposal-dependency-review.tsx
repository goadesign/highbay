// Before Agreement, show any root go.mod or go.sum changes a proposal would
// apply, reading each file diff on demand in the proposal's shared side pane.
import React, { useContext, useEffect, useLayoutEffect, useRef, useState } from "react";
import { shortCommit } from "../../domain/adoption";
import { designUpdateConflictAttention } from "../../domain/design-note";
import type { DiscardPendingDesignNoteAttempt, PendingDesignNoteAttempt } from "../../domain/design-note-storage";
import type { EarlierRequestLink } from "../../domain/earlier-requests";
import type { WorkspaceAddress } from "../../domain/journey";
import {
  Alert, Button, DesignNoteSwitchSlot, DetailPane, DiscardButton, DiscardedNotice, FileReviewVersions, LinkButton, PillSwitch, RowRequest,
  UnbackedSendGuard, useDesignNoteReveal, useDiscardUndo, WorkspaceLink, WorkspaceReloadContext, WorkspaceWriteButton,
  workspaceWriteAvailability,
} from "../../ui";
import type { DesignUpdate, FileChangeDetail, GetProposalDependencyFileRequest, StudioSnapshot } from "../../types";
import type {
  DesignNoteCloseGuardState, UnbackedDesignNoteSend, WorkspaceActionAvailability, WorkspaceRequest,
} from "../../workspace-route";

// ProposalDependencyChanges is the generated comparison summary on StudioSnapshot.
export type ProposalDependencyChanges = StudioSnapshot["dependency_changes"];

// UnavailableProposalDependencies explains how to reopen a proposal's comparison
// from either Agreement or a design tab.
export function UnavailableProposalDependencies({ comparison, onRetry }: {
  comparison: Extract<ProposalDependencyChanges, { kind: "unavailable" }>;
  onRetry?: () => void;
}) {
  return (
    <div className="proposal-agreement-note proposal-agreement-reason">
      <span role="status">{comparison.reason}</span>
      {!comparison.can_retry || onRetry === undefined ? null : (
        <LinkButton variant="text" onClick={onRetry}>Try again</LinkButton>
      )}
    </div>
  );
}

// ProposalRecovery is the server-derived action when a comparison is missing
// or a new Build needs a proposal from different project source.
export type ProposalRecovery = StudioSnapshot["proposal_recovery"];

// ProposalRecoveryEditorProps carries the DesignNote inline editor state for an
// editable earlier-revisions proposal refresh.
export interface ProposalRecoveryEditorProps {
  readonly key: string;
  readonly words: string;
  readonly error: string | null;
  readonly errorHint?: string;
  readonly saveNotice?: string;
  readonly closeGuard?: DesignNoteCloseGuardState;
  readonly closePromptTick?: number;
  readonly pendingAttempts?: readonly PendingDesignNoteAttempt[];
  readonly unbackedConfirm?: UnbackedDesignNoteSend;
  readonly onWords: (words: string) => void;
  readonly onCancel: (action?: "confirm" | "keep") => boolean | void;
  readonly onSend: () => void;
  readonly onRetryAttempt: (attempt: PendingDesignNoteAttempt) => void;
  readonly onDismissAttempt: DiscardPendingDesignNoteAttempt;
  readonly onSendUnbacked: () => void;
  readonly onCancelUnbacked: () => void;
  readonly onOpenHistory?: (opener?: HTMLElement) => void;
}

// ProposalRecoveryActionProps pairs the typed recovery action on StudioSnapshot
// with its host availability, in-flight status, pending attempts, and handlers.
export interface ProposalRecoveryActionProps {
  readonly recovery: NonNullable<ProposalRecovery>;
  readonly availability: WorkspaceActionAvailability;
  readonly requesting?: boolean;
  readonly error?: string | null;
  readonly errorHint?: string;
  readonly pendingAttempts?: readonly PendingDesignNoteAttempt[];
  readonly unbackedConfirm?: UnbackedDesignNoteSend;
  readonly promptTick?: number;
  readonly related?: { address: WorkspaceAddress; onNavigate: (address: WorkspaceAddress) => void };
  readonly earlier?: {
    readonly targetKey: string;
    readonly requests: readonly (EarlierRequestLink & { revision: string; added: boolean })[];
    readonly editor?: ProposalRecoveryEditorProps;
    readonly onNavigate: (address: WorkspaceAddress) => void;
    readonly onOpen: () => void;
  };
  readonly onRequestUpdatedProposal: () => void;
  readonly onRetryProposalRefresh?: (attempt: PendingDesignNoteAttempt) => void;
  readonly onDismissProposalRefresh?: DiscardPendingDesignNoteAttempt;
  readonly refreshDraftKey?: string;
  readonly onSendUnbackedProposalRefresh?: () => void;
  readonly onCancelUnbackedProposalRefresh?: () => void;
  readonly onOpenHistory?: (opener?: HTMLElement) => void;
}

// DependencyFileName identifies one root module manifest returned by a comparison.
type DependencyFileName = GetProposalDependencyFileRequest["file"];

// DependencyFileRead tracks the current on-demand read of one manifest diff.
type DependencyFileRead =
  | { kind: "loading" }
  | { kind: "ready"; file: DependencyFileName; detail: FileChangeDetail }
  | { kind: "failed"; file: DependencyFileName; message: string; recovery: "reopen" | "retry" | "none" };

// dependencyReviewLinkLabel names the exact changed root manifest files.
function dependencyReviewLinkLabel(files: readonly DependencyFileName[]): string {
  if (files.length === 1) return `View ${files[0]} changes`;
  return `View ${files[0]} and ${files[1]} changes`;
}

// ProposalDependencyReview stays completely quiet when a proposal leaves
// go.mod and go.sum unchanged, renders one text link beside Agreement naming
// the changed file(s), and opens the shared side DetailPane to inspect Diff,
// Before, and After versions without disturbing unsaved proposal choices.
export function ProposalDependencyReview({
  changeID, revision, changes, active, hideUnavailableNote = false, onOpen, onClose, onRefreshProposal, request,
}: {
  changeID: string;
  revision: string;
  changes: ProposalDependencyChanges;
  active: boolean;
  hideUnavailableNote?: boolean;
  onOpen: () => void;
  onClose: () => void;
  onRefreshProposal?: () => void;
  request: WorkspaceRequest;
}) {
  const files: readonly DependencyFileName[] = changes?.kind === "compared" ? changes.files : [];
  const [opener, setOpener] = useState<HTMLButtonElement>();
  const [selectedFile, setSelectedFile] = useState<DependencyFileName>();
  const [attempt, setAttempt] = useState(0);
  const [read, setRead] = useState<DependencyFileRead>({ kind: "loading" });
  const body = useRef<HTMLDivElement | null>(null);
  const currentFile: DependencyFileName | undefined =
    selectedFile !== undefined && files.includes(selectedFile) ? selectedFile : files[0];
  const open = active && opener !== undefined && currentFile !== undefined;

  // Read only the selected manifest while the side pane is open; switching
  // files or closing the pane aborts any in-flight request.
  useEffect(() => {
    if (!open || currentFile === undefined) return;
    const controller = new AbortController();
    void request("get_proposal_dependency_file", {
      change_id: changeID,
      request_revision: revision,
      file: currentFile,
    }, controller.signal).then((result) => {
      if (controller.signal.aborted) return;
      if (result.ok) {
        setRead({ kind: "ready", file: currentFile, detail: result.result });
        return;
      }
      const stale = result.status === 409 || result.body?.name === "conflict" ||
        result.status === 404 || result.body?.name === "not_found";
      const recovery = stale ? "reopen"
        : result.kind === "network" || result.status === 0 || result.status >= 500 ? "retry" : "none";
      setRead({ kind: "failed", file: currentFile, message: result.message, recovery });
    });
    return () => controller.abort();
  }, [request, changeID, revision, open, currentFile, attempt]);

  // Reset the side pane scroll to the top when switching between manifests.
  useLayoutEffect(() => {
    if (open && body.current !== null) body.current.scrollTop = 0;
  }, [open, currentFile]);

  if (changes === undefined) return null;
  if (changes.kind === "unavailable") {
    return hideUnavailableNote ? null : <UnavailableProposalDependencies comparison={changes} onRetry={onRefreshProposal} />;
  }
  if (files.length === 0 || currentFile === undefined) return null;

  return (
    <div className="workspace-actions">
      <LinkButton variant="text" onClick={(event) => {
        if (open) return;
        setRead({ kind: "loading" });
        setAttempt((count) => count + 1);
        setOpener(event.currentTarget);
        onOpen();
      }}>
        {dependencyReviewLinkLabel(files)}
      </LinkButton>
      {!open ? null : (
        <DetailPane
          place="side"
          title={currentFile}
          sub="Dependency changes"
          returnTo="the proposal"
          returnFocusTo={opener}
          bodyRef={body}
          sourcePositionKey={`${changeID}:${revision}:${currentFile}`}
          onClose={() => {
            setOpener(undefined);
            onClose();
          }}
        >
          <div className="file-review-list" aria-busy={read.kind === "loading"}>
            {files.length < 2 ? null : (
              <PillSwitch
                label="Dependency files"
                options={files.map((file) => ({
                  key: file,
                  label: file,
                  selected: file === currentFile,
                  onSelect: () => {
                    if (file === currentFile) return;
                    setRead({ kind: "loading" });
                    setSelectedFile(file);
                  },
                }))}
              />
            )}
            {read.kind === "loading" ? (
              <p role="status">Loading {currentFile} changes…</p>
            ) : read.kind === "failed" ? (
              <>
                <p role="alert">{read.message}</p>
                {read.recovery === "reopen" ? (
                  onRefreshProposal === undefined ? null : (
                    <Button variant="secondary" onClick={onRefreshProposal}>
                      Reopen current proposal
                    </Button>
                  )
                ) : read.recovery === "retry" ? (
                  <Button variant="secondary" onClick={() => {
                    setRead({ kind: "loading" });
                    setAttempt((count) => count + 1);
                  }}>
                    Try again
                  </Button>
                ) : null}
              </>
            ) : (
              <FileReviewVersions
                key={`${changeID}:${revision}:${read.file}`}
                detail={read.detail}
                name={read.file}
              />
            )}
          </div>
        </DetailPane>
      )}
    </div>
  );
}

// pendingDesignUpdateBlocker describes why an unfinished Design update holds Agreement.
export function pendingDesignUpdateBlocker(
  update: DesignUpdate | undefined,
  onOpenHistory?: React.MouseEventHandler<HTMLButtonElement>,
): {
  message: string;
  actionLabel?: string;
  hideUnavailableDependencies?: boolean;
  onOpenHistory?: React.MouseEventHandler<HTMLButtonElement>;
} {
  const conflict = designUpdateConflictAttention(update);
  if (conflict !== undefined) {
    const isRefresh = update?.input.kind === "project_refresh";
    const subject = isRefresh ? "Your request to update the proposal" : "Your pending design update";
    const message = conflict.kind === "conflict"
      ? `${subject} has ${conflict.files.length === 1 ? "1 conflicting file" : `${conflict.files.length} conflicting files`}.`
      : `${subject} has a conflict that needs attention.`;
    return {
      message,
      actionLabel: "Review conflicting files",
      hideUnavailableDependencies: isRefresh,
      onOpenHistory,
    };
  }
  if (update?.input.kind === "project_refresh") {
    return {
      message: update.status.state === "needs_attention"
        ? "Your request to update the proposal needs attention. Open History to see what to do."
        : "The Architect is preparing an updated proposal before you can agree.",
      actionLabel: "View in History",
      hideUnavailableDependencies: true,
      onOpenHistory,
    };
  }
  if (update?.input.kind === "change_request") {
    return { message: "The Architect needs to update the design before you can agree. You can also withdraw this request in History." };
  }
  return { message: "Available when the Architect finishes your design update." };
}

// ProposalRecoveryNotice renders the one server-supplied recovery action when a
// current proposal's dependency comparison could not be read or needs a refresh
// on the committed project source. Both editable earlier-revisions refreshes
// and project-only one-click refreshes route through the shared DesignNote
// attempt ledger and blocked-storage guard.
export function ProposalRecoveryNotice({
  recovery, availability, requesting = false, error = null, errorHint, pendingAttempts, unbackedConfirm, promptTick,
  earlier, related, prominent = false, hideReason = false, reasonID, surface = "inline",
  onRequestUpdatedProposal, onRetryProposalRefresh, onDismissProposalRefresh, refreshDraftKey,
  onSendUnbackedProposalRefresh, onCancelUnbackedProposalRefresh, onOpenHistory,
}: ProposalRecoveryActionProps & {
  prominent?: boolean;
  hideReason?: boolean;
  reasonID?: string;
  surface?: "inline" | "notice";
}) {
  const reviewButton = useRef<HTMLButtonElement | null>(null);
  const requestButton = useRef<HTMLButtonElement | null>(null);
  const restoredRetry = useRef<HTMLButtonElement>(null);
  const undo = useDiscardUndo(refreshDraftKey ?? "");
  const { switchTarget } = useDesignNoteReveal();
  const writes = workspaceWriteAvailability(availability, useContext(WorkspaceReloadContext) !== undefined);
  const variant = prominent ? "primary" : "secondary";
  const isProjectOnly = earlier === undefined && recovery.kind === "request_updated_proposal" &&
    recovery.source.earlier_revisions.length === 0;
  const switchSlotMatch = earlier !== undefined && availability !== "unavailable" &&
    switchTarget !== null && switchTarget.key === earlier.targetKey;
  const pending = isProjectOnly ? (pendingAttempts ?? []) : [];
  const canShowHint = errorHint !== undefined && !requesting && writes === "available";
  const action = earlier !== undefined ? (earlier.editor === undefined ? (
    <Button ref={reviewButton} variant={variant} disabled={availability === "unavailable"} onClick={earlier.onOpen}>
      Review earlier requests
    </Button>
  ) : null) : isProjectOnly && unbackedConfirm === undefined && pending.length === 0 ? (
    <WorkspaceWriteButton
      ref={requestButton}
      variant={variant}
      availability={availability}
      busy={requesting}
      busyLabel="Requesting updated proposal…"
      onClick={() => { undo.withdraw(); onRequestUpdatedProposal(); }}
    >
      Request updated proposal
    </WorkspaceWriteButton>
  ) : null;
  const commit = recovery.kind === "request_updated_proposal" ? recovery.source.project_commit : undefined;
  const expandedEarlier = earlier?.editor !== undefined;
  const hasNewPrereq = earlier?.requests.some((row) => row.added) === true;
  const expandedDetails = !expandedEarlier ? null : <>
    {hideReason ? null : hasNewPrereq
      ? "You can’t agree until you request an updated proposal for a revised request and its new prerequisite. "
      : earlier.requests.length === 1
        ? "You can’t agree until you request an updated proposal for the revised request below. "
        : "You can’t agree until you request an updated proposal for the revised requests below. "}
    {commit === undefined
      ? (earlier.requests.length === 1 ? "The Architect will use this design:" : "The Architect will use these designs in order:")
      : <>The Architect will use commit <code title={commit}>{shortCommit(commit)}</code> and {earlier.requests.length === 1 ? "this design:" : "these designs in order:"}</>}
  </>;
  const details = expandedDetails ?? <>
    {hideReason ? null : <>{recovery.reason} </>}
    {commit === undefined ? null : <>The Architect will use commit <code title={commit}>{shortCommit(commit)}</code>.</>}
  </>;
  const reason = hideReason && commit === undefined && !expandedEarlier ? null
    : surface === "inline" ? <p id={reasonID} className="proposal-agreement-note">{details}</p>
    : <p id={reasonID}>{details}</p>;
  const hasDurable = pending.some((attempt) => attempt.durable);
  const hasTabOnly = pending.some((attempt) => !attempt.durable);
  const removeNote = hasDurable && hasTabOnly
    ? "Deleting or discarding removes only local copies and won’t cancel requests already received."
    : hasTabOnly
      ? "Discarding removes only this tab’s copy and won’t cancel a request already received."
      : "Deleting removes only this browser copy and won’t cancel a request already received.";

  function discardCopy(attempt: PendingDesignNoteAttempt) {
    if (onDismissProposalRefresh === undefined) return null;
    return <DiscardButton undo={undo} disabled={requesting} discard={() => {
      const restore = onDismissProposalRefresh(attempt);
      return restore === undefined ? undefined : {
        slot: attempt.id, name: "Saved copy", words: attempt.words, restore,
        control: () => restoredRetry.current ?? requestButton.current,
      };
    }}>
      {attempt.durable ? "Delete saved copy" : "Discard local copy"}
    </DiscardButton>;
  }

  const content = (
    <>
      <DiscardedNotice undo={undo} />
      {switchSlotMatch ? <DesignNoteSwitchSlot targetKey={switchTarget.key} /> : null}
      {reason}
      {related === undefined ? null : <WorkspaceLink address={related.address} onNavigate={related.onNavigate}>View earlier request</WorkspaceLink>}
      {earlier?.editor === undefined ? null : <>
        <ol className="proposal-source-revisions" aria-label="Earlier revisions the Architect will use">
          {earlier.requests.map((row) => <li key={row.id}>
            <WorkspaceLink address={row.address} onNavigate={earlier.onNavigate}>{row.title ?? row.changeID}</WorkspaceLink>{" "}
            <code title={row.revision}>{shortCommit(row.revision)}</code>{" · "}{row.added ? "New prerequisite" : "Revised request"}
          </li>)}
        </ol>
        <RowRequest
          editorKey={earlier.editor.key}
          intent="proposal_refresh"
          words={earlier.editor.words}
          availability={availability}
          saving={requesting}
          error={earlier.editor.error}
          errorHint={earlier.editor.errorHint}
          saveNotice={earlier.editor.saveNotice}
          closeGuard={earlier.editor.closeGuard}
          closePromptTick={earlier.editor.closePromptTick}
          pendingAttempts={earlier.editor.pendingAttempts}
          unbackedConfirm={earlier.editor.unbackedConfirm}
          onWords={earlier.editor.onWords}
          onSend={earlier.editor.onSend}
          onRetryAttempt={earlier.editor.onRetryAttempt}
          onDismissAttempt={earlier.editor.onDismissAttempt}
          onSendUnbacked={earlier.editor.onSendUnbacked}
          onCancelUnbacked={earlier.editor.onCancelUnbacked}
          onOpenHistory={earlier.editor.onOpenHistory}
          onCancel={(action) => {
            const closed = earlier.editor?.onCancel(action);
            if (closed) window.requestAnimationFrame(() => reviewButton.current?.focus({ preventScroll: true }));
            return closed;
          }}
        />
      </>}
      {action === null ? null : <div className="workspace-actions">{action}</div>}
      {error === null || earlier?.editor !== undefined ? null : unbackedConfirm !== undefined ? (
        <p className="row-request-help">{error}</p>
      ) : (
        <p className="workspace-error" role="alert">{canShowHint ? `${error} ${errorHint}` : error}</p>
      )}
      {!isProjectOnly || unbackedConfirm === undefined ? null : (
        <UnbackedSendGuard
          availability={writes}
          busy={requesting}
          focusKey={promptTick}
          onCancel={() => {
            onCancelUnbackedProposalRefresh?.();
            window.requestAnimationFrame(() => requestButton.current?.focus({ preventScroll: true }));
          }}
          onSendAnyway={() => onSendUnbackedProposalRefresh?.()}
        />
      )}
      {!isProjectOnly || unbackedConfirm !== undefined || pending.length === 0 ? null : (
        <div className="row-request-pending">
          <p className="row-request-label">{pending.length === 1 ? "Unconfirmed request" : "Unconfirmed requests"}</p>
          <p className="row-request-help" role="status">
            {pending.length === 1
              ? "Check History first. If it isn’t there, retry sending below."
              : "Check History first. If one isn’t there, retry sending below."}
          </p>
          {pending.length === 1 ? (
            <div className="row-request-actions">
              {onOpenHistory === undefined ? null : (
                <Button variant={variant} type="button" onClick={(event) => onOpenHistory(event.currentTarget)}>
                  Open History
                </Button>
              )}
              <WorkspaceWriteButton
                ref={requestButton}
                variant="secondary"
                availability={availability}
                busy={requesting}
                busyLabel="Retrying…"
                onClick={() => { undo.withdraw(); onRequestUpdatedProposal(); }}
              >
                Retry sending
              </WorkspaceWriteButton>
              {discardCopy(pending[0])}
            </div>
          ) : (
            <>
              {onOpenHistory === undefined ? null : (
                <div className="row-request-actions">
                  <Button variant={variant} type="button" onClick={(event) => onOpenHistory(event.currentTarget)}>
                    Open History
                  </Button>
                </div>
              )}
              {pending.map((attempt) => (
                <div key={attempt.id} className="row-request-actions">
                  {onRetryProposalRefresh === undefined ? null : (
                    <WorkspaceWriteButton ref={undo.discarded?.slot === attempt.id ? restoredRetry : undefined}
                      variant="secondary" availability={availability} busy={requesting}
                      onClick={() => { undo.withdraw(); onRetryProposalRefresh(attempt); }}>
                      Retry sending
                    </WorkspaceWriteButton>
                  )}
                  {discardCopy(attempt)}
                </div>
              ))}
            </>
          )}
          <p className="row-request-help">{removeNote}</p>
        </div>
      )}
    </>
  );
  if (surface === "notice") return <Alert role="status">{content}</Alert>;
  return content;
}
