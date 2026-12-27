import { useId, useRef, useState } from "react";
import { Button, ProjectChannelAudience, WorkspaceLink, WorkspaceWriteButton } from "../../ui";
import type { WorkspaceAddress } from "../../domain/journey";
import { clearProposalAnswer, proposalAnswerDiscardChanged, proposalAnswerDiscardFailure,
  type ProposalAnswerDraft } from "../../domain/proposal-answer-storage";

type EarlierDraftDelivery =
  | { kind: "sent" }
  | { kind: "failed" }
  | { kind: "delivery_unknown"; message: string };
type EarlierDraftState = "idle" | "sending" | "send_failed" | "discard_failed" | "changed" | "sent" | "discarded" |
  Extract<EarlierDraftDelivery, { kind: "delivery_unknown" }>;

// UnsentAnswer lets the reader recover a draft that does not belong in a current editor.
export function UnsentAnswer({ draft, removed, currentRevision, changeID, disabled, onNavigate, onSend }: {
  draft: ProposalAnswerDraft;
  removed: boolean;
  currentRevision: string;
  changeID: string;
  disabled: boolean;
  onNavigate: (address: WorkspaceAddress) => void;
  onSend: (draft: ProposalAnswerDraft) => Promise<EarlierDraftDelivery>;
}) {
  const questionID = useId();
  const audienceID = useId();
  const card = useRef<HTMLElement>(null);
  const earlierLink = useRef<HTMLAnchorElement>(null);
  const [state, setState] = useState<EarlierDraftState>("idle");
  if (state === "discarded") return null;
  const sent = state === "sent";
  const replaced = state === "changed";
  const problem = state === "discard_failed" ? proposalAnswerDiscardFailure
      : state === "send_failed" ? "Highbay could not send the message. Try again."
        : typeof state === "object" ? state.message : undefined;
  const discard = () => {
    const result = clearProposalAnswer(draft);
    if (sent) {
      if (result !== "blocked") setState("discarded");
    } else {
      if (result === "changed") (earlierLink.current ?? card.current)?.focus({ preventScroll: true });
      setState(result === "blocked" ? "discard_failed" : result === "changed" ? "changed" : "discarded");
    }
  };
  async function send() {
    if (disabled || state === "sending" || sent) return;
    setState("sending");
    const delivery = await onSend(draft);
    if (delivery.kind === "sent") {
      setState(clearProposalAnswer(draft) === "blocked" ? "sent" : "discarded");
    } else setState(delivery.kind === "delivery_unknown" ? delivery : "send_failed");
  }
  return (
    <section ref={card} tabIndex={-1} className="proposal-section unsent-answer" aria-label="Saved answer draft">
      <p className="overview-status">{removed ? "The Architect removed this question." : "You drafted this answer on an earlier proposal."}</p>
      {draft.question === undefined ? null : <strong id={questionID}>{draft.question}</strong>}
      {replaced ? null : <UnsentAnswerQuote words={draft.words} describedBy={draft.question === undefined ? undefined : questionID} />}
      {sent ? <p role="status">Sent to the Architect. This browser couldn’t clear the draft, so it may reappear when you reopen this proposal.</p>
        : replaced ? null : <ProjectChannelAudience id={audienceID} notify="Architect and anyone you @mention" />}
      <div className="workspace-actions">
        {draft.revision === currentRevision ? null : <WorkspaceLink ref={earlierLink} variant="quiet"
          address={{ kind: "change", id: changeID, proposal: { revision: draft.revision, saved: true } }}
          onNavigate={onNavigate}>Read the earlier proposal</WorkspaceLink>}
        {sent || replaced ? null : <WorkspaceWriteButton variant="secondary" disabled={disabled || state === "sending"} aria-describedby={audienceID} onClick={() => void send()}>
          {state === "sending" ? "Sending…" : "Send as a new message"}
        </WorkspaceWriteButton>}
        {replaced ? null : <Button variant="ghost" disabled={state === "sending"} onClick={discard}>Discard draft</Button>}
      </div>
      {replaced ? <p className="overview-status" role="status">{proposalAnswerDiscardChanged}</p> : null}
      {problem === undefined ? null : <p className="workspace-error" role="alert">{problem}</p>}
    </section>
  );
}

// UnsentAnswerQuote presents the full draft as selectable text with its
// original question as its accessible description.
export function UnsentAnswerQuote({ words, caption = "Your answer", describedBy }: {
  words: string;
  caption?: string;
  describedBy?: string;
}) {
  return (
    <figure className="unsent-answer-quote" aria-describedby={describedBy}>
      <figcaption className="overview-status">{caption}</figcaption>
      <blockquote className="unsent-answer-words">{words}</blockquote>
    </figure>
  );
}
