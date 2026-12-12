import { useState } from "react";
import { saveStoredValue } from "../../browser-storage";
import { Button } from "../../ui";
import { readProposalAnswer, type ProposalAnswerDraft } from "../../workspace-route";

// UnsentAnswer keeps the words of a question removed from the current proposal.
export function UnsentAnswer({ draft, disabled, onSend }: {
  draft: ProposalAnswerDraft;
  disabled: boolean;
  onSend: (question: string | undefined, words: string) => Promise<boolean>;
}) {
  const [state, setState] = useState<"idle" | "sending" | "failed" | "discarded">("idle");
  if (state === "discarded") return null;
  const words = draft.choice.startsWith("option:") ? draft.choice.slice("option:".length) : draft.words;
  const discard = () => {
    const saved = readProposalAnswer(draft.key);
    if (saved.words === draft.words && saved.choice === draft.choice && saved.question === draft.question) {
      saveStoredValue(draft.key, null);
    }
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
      <p className="overview-status">The Architect removed this question.</p>
      {draft.question === undefined ? null : <strong>{draft.question}</strong>}
      <figure className="unsent-answer-quote">
        <figcaption className="overview-status">Your answer</figcaption>
        <blockquote className="unsent-answer-words">{words}</blockquote>
      </figure>
      {state === "failed" ? <p role="alert">Highbay could not send the message. Try again.</p> : null}
      <div className="workspace-actions">
        <Button variant="secondary" disabled={disabled || state === "sending"} onClick={() => void send()}>
          {state === "sending" ? "Sending…" : "Send as a message"}
        </Button>
        <Button variant="ghost" disabled={state === "sending"} onClick={discard}>Discard</Button>
      </div>
    </section>
  );
}
