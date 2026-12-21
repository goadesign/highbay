// ProposalFeedback keeps the two ways to respond with the design the person
// was reading. Only a change request goes into the proposal's update queue.
import React, { useId, useRef } from "react";
import type { proposalQuestionThreads } from "../../domain/proposal-feedback";
import { Button, LinkButton, RowRequest, renderMessageMarkdown } from "../../ui";

interface ProposalFeedbackProps {
  subject: string;
  questionSubject: string;
  editor?: { mode: "ask" | "request"; words: string; error: string | null };
  threads: ReturnType<typeof proposalQuestionThreads>;
  sentRequest?: string;
  editable: boolean;
  disabled: boolean;
  saving: boolean;
  onOpen: (mode: "ask" | "request") => void;
  onWords: (words: string) => void;
  onCancel: () => void;
  onSend: () => void;
  onHistory: (id: string) => void;
}

export function ProposalFeedback({
  subject, questionSubject, editor, threads, sentRequest, editable, disabled, saving,
  onOpen, onWords, onCancel, onSend, onHistory,
}: ProposalFeedbackProps) {
  const consequenceID = useId();
  const askButton = useRef<HTMLButtonElement | null>(null);
  const requestButton = useRef<HTMLButtonElement | null>(null);
  if (!editable && editor === undefined && threads.length === 0 && sentRequest === undefined) return null;

  function cancel() {
    const button = editor?.mode === "ask" ? askButton : requestButton;
    onCancel();
    window.requestAnimationFrame(() => button.current?.focus({ preventScroll: true }));
  }

  return <div className="proposal-feedback">
    {editable && editor === undefined ? <>
      <div className="workspace-actions">
        <Button ref={askButton} variant="ghost" disabled={disabled} onClick={() => onOpen("ask")}>Ask the Architect</Button>
        <LinkButton variant="text" disabled={disabled} aria-describedby={consequenceID}
          ref={requestButton} onClick={() => onOpen("request")}>Request a change</LinkButton>
      </div>
      <p className="overview-status" id={consequenceID}>A change request pauses Agreement.</p>
    </> : null}
    {editor === undefined ? null : <RowRequest
      intent={editor.mode} words={editor.words}
      help={editor.mode === "ask" ? `About “${questionSubject}”.` : `About “${subject}”. Agreement waits for a revised design or until you withdraw the request.`}
      saving={saving} disabled={!editable || disabled} error={editor.error}
      onWords={onWords} onCancel={cancel} onSend={onSend} />}
    {sentRequest === undefined ? null : <div className="workspace-actions">
      <span>Change request sent</span>
      <LinkButton variant="text" onClick={() => onHistory(sentRequest)}>View in History</LinkButton>
    </div>}
    {threads.map(({ id, post, replies }) => <div className="row-request" key={id}>
      {post === undefined ? <p className="overview-status">The question is unavailable in this conversation view.</p> : <>
        <strong>Question sent</strong>
        {renderMessageMarkdown(post.text)}
        {replies.map((reply) => <div key={reply.id}>
          <strong>Architect</strong>
          {renderMessageMarkdown(reply.text)}
        </div>)}
      </>}
    </div>)}
  </div>;
}
