import React, { useLayoutEffect, useRef, useState } from "react";
import type { AnswerReceiptAddress } from "../../domain/journey";
import type { DecisionSubmission } from "../../types";
import { Alert, Button, MessageReplyUnconfirmed } from "../../ui";
import { AnswerConflictNotice } from "./answer-receipt";
import type { SavedAnswerReply } from "./saved-answer-reply";

interface AnswerFeedback {
  key: string;
  message?: string;
  checking?: boolean;
  recorded?: Extract<SavedAnswerReply, { kind: "recorded_differently" }>;
}

// useAnswerRecovery rereads the attempted answer and leaves focus on the
// draft's existing actions when the person can resume or review a receipt.
export function useAnswerRecovery() {
  const checking = useRef<string | undefined>(undefined);
  const [feedback, setFeedback] = useState<AnswerFeedback>();

  async function check(
    key: string, opener: HTMLButtonElement, read: () => Promise<SavedAnswerReply>, settled: (result: SavedAnswerReply) => void,
  ) {
    if (checking.current !== undefined) return;
    const section = opener.closest("[data-obligation-answer], [data-activity-question]");
    checking.current = key;
    setFeedback({ key, checking: true });
    const result = await read();
    checking.current = undefined;
    settled(result);
    switch (result.kind) {
      case "saved":
      case "changed":
        setFeedback(undefined);
        return;
      case "unreadable":
        setFeedback({ key, message: "Still couldn’t check whether this answer was saved." });
        return;
      case "recorded_differently":
        setFeedback({ key, recorded: result });
        break;
      case "missing":
        setFeedback({ key, message: "No saved answer found. Your draft is still here." });
        break;
    }
    window.requestAnimationFrame(() => {
      if (document.activeElement !== document.body && document.activeElement !== opener) return;
      const action = section?.querySelector<HTMLElement>('[data-saved-answer-review], button[type="submit"]:not(:disabled), button[data-save-answer]:not(:disabled)')
        ?? section?.querySelector<HTMLElement>(".ui-question-pick:not(:disabled), [data-obligation-action]:not(:disabled)");
      action?.focus({ preventScroll: true });
    });
  }
  return { feedback, setFeedback, check };
}

export function AnswerRecoveryNotice({ unconfirmed, feedback, attempt, disabled, onCheck, onOpenChannel, onSendAgain, onReview }: {
  unconfirmed?: "answer" | "message";
  feedback?: AnswerFeedback;
  attempt?: DecisionSubmission;
  disabled: boolean;
  onCheck: (opener: HTMLButtonElement) => void;
  onOpenChannel: (opener: HTMLButtonElement) => void;
  onSendAgain?: () => void;
  onReview: (receipt: AnswerReceiptAddress) => void;
}) {
  const check = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    if (unconfirmed !== "answer" || disabled) return;
    const focused = document.activeElement;
    const item = check.current?.closest("[data-obligation-answer], [data-activity-question]");
    if (focused === document.body || item?.contains(focused) &&
      focused?.matches('button[type="submit"], .ui-question-pick, [data-answer-choice], [data-obligation-action]')) {
      check.current?.focus({ preventScroll: true });
    }
  }, [unconfirmed, disabled]);
  if (unconfirmed === "answer") return <Alert variant="warning">
    <p role="status">{feedback?.message ?? "Highbay didn’t get a reply. Your answer may already be saved."}</p>
    <Button ref={check} variant="primary" disabled={disabled} busy={feedback?.checking} busyLabel="Checking…"
      onClick={(event) => onCheck(event.currentTarget)}>Check saved answer</Button>
  </Alert>;
  if (unconfirmed === "message" && onSendAgain !== undefined) return <>
    <MessageReplyUnconfirmed action="open-channel" onAction={onOpenChannel} />
    <Button variant="secondary" disabled={disabled} onClick={onSendAgain}>Send again</Button>
  </>;
  const recorded = feedback?.recorded;
  if (recorded !== undefined) return <div>
    {recorded.answer === undefined ? <p role="status">A different answer was saved.</p>
      : <AnswerConflictNotice title="This question was already answered" current={recorded.answer} attempt={attempt} />}
    <Button variant="secondary" data-saved-answer-review onClick={() => onReview(recorded.receipt)}>Review saved answer</Button>
  </div>;
  return feedback?.message === undefined ? null : <p role="status">{feedback.message}</p>;
}
