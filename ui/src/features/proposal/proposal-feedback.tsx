// ProposalFeedback keeps the two ways to respond with the design the person
// was reading. Only a change request goes into the proposal's update queue.
import React, { useRef } from "react";
import type { DiscardPendingDesignNoteAttempt, PendingDesignNoteAttempt } from "../../domain/design-note-storage";
import type { proposalQuestionThreads } from "../../domain/proposal-feedback";
import { Button, LinkButton, RowRequest, renderMessageMarkdown } from "../../ui";
import type { DesignNoteCloseGuardState, UnbackedDesignNoteSend, WorkspaceActionAvailability } from "../../workspace-route";

interface ProposalFeedbackProps {
  branch?: string;
  editor?: {
    key?: string;
    mode: "ask" | "request";
    words: string;
    error: string | null;
    errorHint?: string;
    saveNotice?: string;
    closeGuard?: DesignNoteCloseGuardState;
    closePromptTick?: number;
    pendingAttempts?: readonly PendingDesignNoteAttempt[];
    unbackedConfirm?: UnbackedDesignNoteSend;
  };
  threads: ReturnType<typeof proposalQuestionThreads>;
  sentRequest?: string;
  editable: boolean;
  availability: WorkspaceActionAvailability;
  saving: boolean;
  onOpen: (mode: "ask" | "request") => void;
  onWords: (words: string) => void;
  onCancel: (action?: "confirm" | "keep") => boolean | void;
  onSend: () => void;
  onRetryAttempt?: (attempt: PendingDesignNoteAttempt) => void;
  onDismissAttempt?: DiscardPendingDesignNoteAttempt;
  onSendUnbacked?: () => void;
  onCancelUnbacked?: () => void;
  onHistory: (id?: string, opener?: HTMLElement) => void;
  onOpenQuestion: (id: string, trigger: HTMLButtonElement) => void;
  onRecoverMessage?: (opener: HTMLButtonElement) => void;
}

export function ProposalFeedback({
  branch, editor, threads, sentRequest, editable, availability, saving,
  onOpen, onWords, onCancel, onSend, onRetryAttempt, onDismissAttempt, onSendUnbacked, onCancelUnbacked, onHistory, onOpenQuestion, onRecoverMessage,
}: ProposalFeedbackProps) {
  const askButton = useRef<HTMLButtonElement | null>(null);
  const requestButton = useRef<HTMLButtonElement | null>(null);
  if (!editable && editor === undefined && threads.length === 0 && sentRequest === undefined) return null;
  // Opening an editor sends nothing, so it stays through a reconnect; a
  // lasting reason or another note being sent keeps it closed.
  const opens = availability === "unavailable" || saving;

  function cancel(action?: "confirm" | "keep") {
    const button = editor?.mode === "ask" ? askButton : requestButton;
    const closed = onCancel(action);
    if (closed !== false && action !== "keep") {
      window.requestAnimationFrame?.(() => button.current?.focus({ preventScroll: true }));
    }
  }

  return <div className="proposal-feedback">
    {!editable || editor !== undefined ? null : (
      <div className="workspace-actions">
        <Button ref={askButton} variant="secondary" disabled={opens} onClick={() => onOpen("ask")}>Ask the Architect</Button>
        <Button ref={requestButton} variant="secondary" disabled={opens} onClick={() => onOpen("request")}>Request a change</Button>
      </div>
    )}
    {editor === undefined ? null : <RowRequest
      key={editor.key ?? editor.mode}
      editorKey={editor.key}
      intent={editor.mode} words={editor.words}
      help={branch === undefined ? undefined : editor.mode === "ask"
        ? `About the “${branch}” branch.` : "This request applies to the whole flow."}
      saving={saving} availability={editable ? availability : "unavailable"} error={editor.error}
      errorHint={editor.errorHint} saveNotice={editor.saveNotice} closeGuard={editor.closeGuard}
      closePromptTick={editor.closePromptTick}
      pendingAttempts={editor.pendingAttempts} unbackedConfirm={editor.unbackedConfirm}
      onWords={onWords} onCancel={cancel} onSend={onSend}
      onRecoverMessage={onRecoverMessage}
      onOpenHistory={(opener) => onHistory(undefined, opener)}
      onRetryAttempt={onRetryAttempt} onDismissAttempt={onDismissAttempt} onSendUnbacked={onSendUnbacked} onCancelUnbacked={onCancelUnbacked} />}
    {sentRequest === undefined ? null : <div className="workspace-actions">
      <span>Change request sent</span>
      <LinkButton variant="text" onClick={(event) => onHistory(sentRequest, event.currentTarget)}>View in History</LinkButton>
    </div>}
    {threads.map(({ id, post, replies }) => <div className="row-request" key={id}>
      {post === undefined ? <p className="overview-status">The question is unavailable in this conversation view.</p> : <>
        <LinkButton variant="text" onClick={(event) => onOpenQuestion(post.id, event.currentTarget)}>
          View question in Project channel
        </LinkButton>
        {renderMessageMarkdown(post.text)}
        {replies.map((reply) => <div key={reply.id}>
          <strong>Architect</strong>
          {renderMessageMarkdown(reply.text)}
        </div>)}
      </>}
    </div>)}
  </div>;
}
