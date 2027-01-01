import { useEffect, useId, useRef, useState } from "react";
import {
  DiscardButton, MessageReplyUnconfirmed, ProjectChannelAudience, WorkspaceLink, WorkspaceWriteButton, type DiscardedDraft, type DiscardUndo,
} from "../../ui";
import type { WorkspaceAddress } from "../../domain/journey";
import { clearProposalAnswer, proposalAnswerDiscardChanged, proposalAnswerDiscardFailure,
  type ProposalAnswerDraft } from "../../domain/proposal-answer-storage";
import { discardedAnswer } from "./proposal-answer-drafts";

type EarlierDraftDelivery =
  | { kind: "sent" }
  | { kind: "failed"; message: string }
  | { kind: "unconfirmed" };
type EarlierDraftState = "idle" | "sending" | "unconfirmed" | "discard_failed" | "changed" | "sent" |
  Extract<EarlierDraftDelivery, { kind: "failed" }>;
// EarlierDraftResult is what happened to the saved text the reader acted on.
type EarlierDraftResult = { stored: string | undefined; state: EarlierDraftState };

// UnsentAnswer lets the reader recover a draft that does not belong in a current editor.
// It stays mounted while its draft is saved, also when another editor replaces the text.
// onSettled rereads the saved drafts, which removes the card once its draft is gone.
// undo belongs to the page, which offers the discarded draft where the card was.
export function UnsentAnswer({ draft, removed, currentRevision, changeID, disabled, undo, onNavigate, onOpenChannel, onSend, onSettled }: {
  draft: ProposalAnswerDraft;
  removed: boolean;
  currentRevision: string;
  changeID: string;
  disabled: boolean;
  undo: DiscardUndo;
  onNavigate: (address: WorkspaceAddress) => void;
  onOpenChannel: (opener: HTMLButtonElement) => void;
  onSend: (draft: ProposalAnswerDraft) => Promise<EarlierDraftDelivery>;
  onSettled: () => void;
}) {
  const questionID = useId();
  const audienceID = useId();
  const card = useRef<HTMLElement>(null);
  const earlierLink = useRef<HTMLAnchorElement>(null);
  const [result, setResult] = useState<EarlierDraftResult>({ stored: draft.stored, state: "idle" });
  const latest = useRef(result);
  useEffect(() => { latest.current = result; }, [result]);
  // A result describes only the text it was about. The notice that a newer
  // draft was kept stays until the reader acts on that draft.
  if (result.stored !== draft.stored) {
    setResult({ stored: draft.stored, state: result.state === "changed" ? "changed" : "idle" });
  }
  const { state } = result;
  const setState = (next: EarlierDraftState) => setResult({ stored: draft.stored, state: next });
  const sent = state === "sent";
  const problem = state === "discard_failed" ? proposalAnswerDiscardFailure
    : typeof state === "object" ? state.message : undefined;
  const discard = (): DiscardedDraft | undefined => {
    const outcome = clearProposalAnswer(draft);
    if (outcome === "blocked") {
      if (!sent) setState("discard_failed");
      return undefined;
    }
    // Move off Discard, so pressing it again cannot remove the newer draft.
    if (outcome === "changed" && !sent) {
      (earlierLink.current ?? card.current)?.focus({ preventScroll: true });
      setState("changed");
    }
    onSettled();
    return outcome === "changed" ? undefined : discardedAnswer(draft.key, draft.key, draft, () =>
      [...document.querySelectorAll<HTMLElement>(".unsent-answer")].find((item) => item.dataset.draft === draft.key) ?? null);
  };
  async function send() {
    if (disabled || state === "sending" || sent) return;
    const attempt: EarlierDraftResult = { stored: draft.stored, state: "sending" };
    latest.current = attempt;
    setResult(attempt);
    const delivery = await onSend(draft);
    // The draft changed while the message was on its way, so this answer is
    // not about the draft shown now, even if its text is the same again.
    if (latest.current !== attempt) return;
    if (delivery.kind !== "sent") setState(delivery.kind === "unconfirmed" ? "unconfirmed" : delivery);
    else if (clearProposalAnswer(draft) === "blocked") setState("sent");
    else onSettled();
  }
  return (
    <section ref={card} tabIndex={-1} className="proposal-section unsent-answer" aria-label="Saved answer draft" data-draft={draft.key}>
      <p className="overview-status">{removed ? "The Architect removed this question." : "You drafted this answer on an earlier proposal."}</p>
      {draft.question === undefined ? null : <strong id={questionID}>{draft.question}</strong>}
      <UnsentAnswerQuote words={draft.words} describedBy={draft.question === undefined ? undefined : questionID} />
      {sent ? <p role="status">Sent to the Architect. This browser couldn’t clear the draft, so it may reappear when you reopen this proposal.</p>
        : <ProjectChannelAudience id={audienceID} notify="Architect and anyone you @mention" />}
      <div className="workspace-actions">
        {draft.revision === currentRevision ? null : <WorkspaceLink ref={earlierLink} variant="quiet"
          address={{ kind: "change", id: changeID, proposal: { revision: draft.revision, saved: true } }}
          onNavigate={onNavigate}>Read the earlier proposal</WorkspaceLink>}
        {sent ? null : <WorkspaceWriteButton variant="secondary" disabled={disabled || state === "sending"} aria-describedby={audienceID} onClick={() => void send()}>
          {state === "sending" ? "Sending…" : state === "unconfirmed" ? "Send again" : "Send as a new message"}
        </WorkspaceWriteButton>}
        <DiscardButton undo={undo} disabled={state === "sending"} discard={discard} />
      </div>
      {state === "unconfirmed" ? <MessageReplyUnconfirmed action="open-channel" onAction={onOpenChannel} /> : null}
      {state === "changed" ? <p className="overview-status" role="status">{proposalAnswerDiscardChanged}</p> : null}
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
