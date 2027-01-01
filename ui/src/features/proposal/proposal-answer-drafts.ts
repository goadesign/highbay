// Place each unsent answer without changing the revision under which it was written.
import { workspaceURL, type WorkspaceAddress } from "../../domain/journey";
import type { Operations } from "../../types";
import {
  hasProposalAnswerDraft, proposalDecisionStorageKey, readProposalAnswer, readProposalDrafts, readProposalRevisionDrafts,
  restoreProposalAnswer,
  type ProposalAnswerDraft, type StoredProposalAnswer,
} from "../../domain/proposal-answer-storage";
import { submittedAnswerLabel } from "../../review-labels";
import { replyUnconfirmed } from "../../transport";
import type { DiscardedDraft } from "../../ui";
import type { AgentsController } from "../../workspace-agents-controller";
import type { WorkspaceRequest } from "../../workspace-route";
import type { ProposalQuestionItem } from "./decision-stepper";

// A mounted editor can supply the drafts it owns for this exact proposal.
export type ReadInlineAnswerDrafts = (changeID: string, revision: string) =>
  readonly { key: string; value: StoredProposalAnswer }[];

// sendUnsentAnswer posts an earlier answer as a Project channel message. Its
// caller keeps the draft while delivery is uncertain.
export async function sendUnsentAnswer(
  request: WorkspaceRequest, agents: Pick<AgentsController, "rememberAcceptedMessage" | "focusChannelMessage">,
  changeID: string, draft: ProposalAnswerDraft,
) {
  const posted = await request("send_team_message", unsentAnswerMessage(changeID, draft));
  if (!posted.ok) {
    return replyUnconfirmed(posted) ? { kind: "unconfirmed" as const } : { kind: "failed" as const, message: posted.message };
  }
  agents.rememberAcceptedMessage(posted.result);
  agents.focusChannelMessage(posted.result.id);
  return { kind: "sent" as const };
}

// proposalAnswerTextAtRisk keeps the exact question and chosen answer with
// the person's words when this editor's draft cannot be restored.
export function proposalAnswerTextAtRisk(key: string, draft: StoredProposalAnswer): string {
  if (!hasProposalAnswerDraft(draft) || (draft.stored !== undefined && readProposalAnswer(key).stored === draft.stored)) return "";
  const answer = draft.attempt?.answer;
  const choice = answer !== undefined && (answer.type !== "custom_answer" || draft.words === "")
    ? submittedAnswerLabel(answer) : draft.choice === "custom" ? "" : draft.choice;
  return [draft.question, choice, draft.words].filter(Boolean).join("\n");
}

// proposalAnswerDrafts keeps exact drafts in their editors and lets an unchanged
// question use one earlier draft until the reader edits or submits its answer.
// The other drafts stay visible with their original wording and storage keys.
export function proposalAnswerDrafts(
  draftScope: string, changeID: string, revision: string, showEarlier: boolean, questions: readonly ProposalQuestionItem[],
) {
  const drafts = readProposalDrafts(draftScope, changeID, showEarlier ? undefined : revision)
    .filter((draft) => draft.updateID === undefined);
  const byQuestion = new Map<string, ProposalAnswerDraft[]>();
  for (const draft of drafts) {
    const group = byQuestion.get(draft.decisionKey);
    if (group === undefined) byQuestion.set(draft.decisionKey, [draft]);
    else group.push(draft);
  }
  const carried = new Map<string, ProposalAnswerDraft>();
  const unplaced: { draft: ProposalAnswerDraft; removed: boolean }[] = [];
  for (const [key, group] of byQuestion) {
    const question = questions.find((item) => item.key === key);
    const removed = question === undefined || question.removal !== undefined || question.earlierAnswerReview?.change === "removed";
    for (const draft of group) {
      if (removed) {
        unplaced.push({ draft, removed: true });
      } else if (draft.revision !== revision) {
        if (group.length === 1 && stillAnswers(question, draft)) carried.set(key, draft);
        else unplaced.push({ draft, removed: false });
      }
    }
  }
  return { carried, unplaced };
}

// finishInlineAnswer applies a submission result only to the editor that sent it.
export function finishInlineAnswer(
  drafts: Record<string, StoredProposalAnswer>, key: string,
  submitted: StoredProposalAnswer, next?: StoredProposalAnswer,
): Record<string, StoredProposalAnswer> {
  if (drafts[key] !== submitted) return drafts;
  if (next !== undefined) return { ...drafts, [key]: next };
  const remaining = { ...drafts };
  delete remaining[key];
  return remaining;
}

// discardedAnswer describes a discarded answer draft for Undo. slot is the
// editor or card it left, and removedFrom is the key it goes back to. An empty
// draft has nothing to bring back.
export function discardedAnswer(
  slot: string, removedFrom: string, draft: StoredProposalAnswer, control: DiscardedDraft["control"],
): DiscardedDraft | undefined {
  if (!hasProposalAnswerDraft(draft)) return undefined;
  const answer = draft.attempt?.answer;
  return {
    slot, name: "Draft", control,
    words: answer === undefined || answer.type === "custom_answer" ? draft.words : submittedAnswerLabel(answer),
    restore: () => restoreProposalAnswer(removedFrom, draft),
  };
}

// stillAnswers excludes a changed question.
function stillAnswers(question: ProposalQuestionItem, draft: ProposalAnswerDraft): boolean {
  return question.text === draft.question && question.earlier === undefined && question.agreedObligations === undefined &&
    question.answer === undefined && question.earlierAnswerReview === undefined;
}

// UnsentProposalAnswer keeps the question and displayed answer from one
// draft so the recovery view never pairs text from different editors.
export type UnsentProposalAnswer = Pick<ProposalAnswerDraft, "key" | "decisionKey" | "question" | "words">;

// unsentAnswerMessage asks the Architect about an answer drafted on an
// earlier proposal. The question is the Architect's wording, so it travels as
// the quoted design reference, which names the saved proposal and question;
// only the words the reader typed become the message text, with their
// mentions.
export function unsentAnswerMessage(changeID: string, draft: ProposalAnswerDraft): Operations["send_team_message"]["request"] {
  return {
    to: "guide",
    text: draft.words,
    context: {
      type: "design_note",
      value: {
        reference: "Earlier proposal question: " + workspaceURL({
          kind: "change", id: changeID, proposal: { revision: draft.revision, saved: true, decision: draft.decisionKey },
        }),
        quotation: draft.question ?? "",
      },
    },
    attachments: [],
  };
}

// unsentProposalAnswers reads the focused draft or the drafts saved under
// the exact proposal revision the person was reading.
export function unsentProposalAnswers(
  draftScope: string,
  address: WorkspaceAddress,
  inMemoryDraft: { key: string; value: StoredProposalAnswer } | null,
): UnsentProposalAnswer[] {
  if (address.kind !== "change") return [];
  const proposal = address.proposal;
  if (proposal?.decision !== undefined) {
    const decisionKey = proposal.decision;
    const key = proposalDecisionStorageKey(draftScope, address.id, proposal.revision, decisionKey);
    const draft = inMemoryDraft?.key === key ? inMemoryDraft.value : readProposalAnswer(key);
    if (draft.words !== "") return [{ key, decisionKey, question: draft.question, words: draft.words }];
  }
  const receipt = proposal?.receipt;
  return readProposalRevisionDrafts(draftScope, address.id, proposal?.revision,
    receipt?.kind === "update" ? receipt.updateID : undefined)
    .map((draft) => ({ key: draft.key, decisionKey: draft.decisionKey, question: draft.question, words: draft.words }))
    .filter((draft) => draft.words !== "");
}
