import { useId, useState } from "react";
import { Button, ChannelPostAudience, WorkspaceLink } from "../../ui";
import type { WorkspaceAddress } from "../../domain/journey";
import { clearProposalAnswer, type ProposalAnswerDraft } from "../../workspace-route";
import { chosenOption, proposalAnswerWords } from "./proposal-answer-drafts";

// UnsentAnswer lets the reader recover a draft that does not belong in a current editor.
export function UnsentAnswer({ draft, removed, currentRevision, changeID, disabled, onNavigate, onSend }: {
  draft: ProposalAnswerDraft;
  removed: boolean;
  currentRevision: string;
  changeID: string;
  disabled: boolean;
  onNavigate: (address: WorkspaceAddress) => void;
  onSend: (draft: ProposalAnswerDraft) => Promise<boolean>;
}) {
  const questionID = useId();
  const [state, setState] = useState<"idle" | "sending" | "failed" | "discarded">("idle");
  if (state === "discarded") return null;
  const words = proposalAnswerWords(draft);
  const discard = () => {
    clearProposalAnswer(draft);
    setState("discarded");
  };
  async function send() {
    if (disabled || state === "sending") return;
    setState("sending");
    if (await onSend(draft)) discard();
    else setState("failed");
  }
  return (
    <section className="proposal-section unsent-answer" aria-label="Unsent answer">
      <p className="overview-status">{removed ? "The Architect removed this question." : "You drafted this answer on an earlier proposal."}</p>
      {draft.question === undefined ? null : <strong id={questionID}>{draft.question}</strong>}
      <UnsentAnswerQuote words={words} describedBy={draft.question === undefined ? undefined : questionID} />
      <ChannelPostAudience content="this" recipient="the Architect" mentions={chosenOption(draft) === undefined} />
      {state === "failed" ? <p role="alert">Highbay could not send the message. Try again.</p> : null}
      <div className="workspace-actions">
        {draft.revision === currentRevision ? null : <WorkspaceLink variant="quiet"
          address={{ kind: "change", id: changeID, proposal: { revision: draft.revision, saved: true } }}
          onNavigate={onNavigate}>Read the earlier proposal</WorkspaceLink>}
        <Button variant="secondary" disabled={disabled || state === "sending"} onClick={() => void send()}>
          {state === "sending" ? "Sending…" : "Send to Architect"}
        </Button>
        <Button variant="ghost" disabled={state === "sending"} onClick={discard}>Discard</Button>
      </div>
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
