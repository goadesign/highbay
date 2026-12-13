// Earlier answers stay beside the commitments the person can authorize at Agreement.
import React from "react";
import type { QuestionCarry, RevisionDecision } from "../../types";
import { sentenceEnd } from "../../domain/roles";
import { Ledger, LedgerRow } from "../../ui";

// ProposalCarriedAnswers shows the earlier answer and the exact Story commitment.
export function ProposalCarriedAnswers({ carries, decisions, children }: {
  carries: readonly QuestionCarry[];
  decisions: readonly RevisionDecision[];
  children: (missingCarry: boolean) => React.ReactNode;
}) {
  if (carries.length === 0) return <>{children(false)}</>;
  const choices = carries.map((carry) => ({
    previous: carry.previous,
    commitment: decisions.find((item) => item.key === carry.decision_key)
      ?.options.find((item) => item.label === carry.option && item.in_draft)?.commitment,
  }));
  return <>
    <Ledger label="Earlier choices in this design">
      {choices.map(({ previous, commitment }) => commitment === undefined ? null : (
        <LedgerRow key={previous.question_id}>
          <p><strong>{previous.question}</strong>{" "}You chose {previous.answer}, and this draft keeps it as{" "}
            <strong>{commitment}</strong>{sentenceEnd(commitment)}
          </p>
        </LedgerRow>
      ))}
    </Ledger>
    {children(choices.some(({ commitment }) => commitment === undefined))}
  </>;
}
