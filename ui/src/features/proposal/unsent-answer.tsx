import { useState } from "react";
import { Button, WorkspaceLink } from "../../ui";
import type { WorkspaceAddress } from "../../domain/journey";
import { clearProposalAnswer, type ProposalAnswerDraft } from "../../workspace-route";

// UnsentAnswer lets the reader recover a draft that does not belong in a current editor.
export function UnsentAnswer({ draft, removed, currentRevision, changeID, disabled, onNavigate, onSend }: {
  draft: ProposalAnswerDraft;
  removed: boolean;
  currentRevision: string;
  changeID: string;
  disabled: boolean;
  onNavigate: (address: WorkspaceAddress) => void;
  onSend: (question: string | undefined, words: string) => Promise<boolean>;
}) {
  const [state, setState] = useState<"idle" | "sending" | "failed" | "discarded">("idle");
  if (state === "discarded") return null;
  const words = draft.choice.startsWith("option:") ? draft.choice.slice("option:".length) : draft.words;
  const discard = () => {
    clearProposalAnswer(draft);
    setState("discarded");
  };
  async function send() {
    if (disabled || state === "sending") return;
    setState("sending");
    if (await onSend(draft.question, words)) discard();
    else setState("failed");
  }
  return (
    <section className="proposal-section unsent-answer" aria-label="Unsent answer">
      <p className="overview-status">{removed ? "The Architect removed this question." : "You drafted this answer on an earlier proposal."}</p>
      {draft.question === undefined ? null : <strong>{draft.question}</strong>}
      <figure className="unsent-answer-quote">
        <figcaption className="overview-status">Your answer</figcaption>
        <blockquote className="unsent-answer-words">{words}</blockquote>
      </figure>
      {state === "failed" ? <p role="alert">Highbay could not send the message. Try again.</p> : null}
      <div className="workspace-actions">
        {draft.revision === currentRevision ? null : <WorkspaceLink variant="quiet"
          address={{ kind: "change", id: changeID, proposal: { revision: draft.revision, saved: true } }}
          onNavigate={onNavigate}>Read the earlier proposal</WorkspaceLink>}
        <Button variant="secondary" disabled={disabled || state === "sending"} onClick={() => void send()}>
          {state === "sending" ? "Sending…" : "Send as a message"}
        </Button>
        <Button variant="ghost" disabled={state === "sending"} onClick={discard}>Discard</Button>
      </div>
    </section>
  );
}
