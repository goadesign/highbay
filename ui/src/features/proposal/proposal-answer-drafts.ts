// Place each unsent answer without changing the revision under which it was written.
import type { WorkspaceAddress } from "../../domain/journey";
import type { QuestionDraft } from "../../ui";
import {
  proposalDecisionStorageKey, readProposalAnswer, readProposalDrafts, readProposalRevisionDrafts,
  type ProposalAnswerDraft, type StoredProposalAnswer,
} from "../../workspace-route";
import type { ProposalQuestionItem } from "./decision-stepper";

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

// stillAnswers excludes a changed question or a choice the Architect withdrew.
function stillAnswers(question: ProposalQuestionItem, draft: ProposalAnswerDraft): boolean {
  if (question.text !== draft.question || question.earlier !== undefined || question.agreedObligations !== undefined ||
    question.answer !== undefined || question.earlierAnswerReview !== undefined) return false;
  if (!draft.choice.startsWith("option:")) return true;
  const choice = draft.choice.slice("option:".length);
  return question.decision?.options.some((option) => option.label === choice)
    ?? question.ambiguity?.options.includes(choice) ?? false;
}

// UnsentProposalAnswer keeps the question and displayed answer from one
// draft so the recovery view never pairs text from different editors.
export type UnsentProposalAnswer = Pick<ProposalAnswerDraft, "key" | "decisionKey" | "question" | "words">;

// proposalAnswerWords returns the words the reader entered or the label of
// their selected option.
export function proposalAnswerWords(draft: QuestionDraft): string {
  return draft.choice.startsWith("option:") ? draft.choice.slice("option:".length) : draft.words;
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
    if (draft.choice.startsWith("option:") || draft.words !== "") {
      const words = proposalAnswerWords(draft);
      return words === "" ? [] : [{ key, decisionKey, question: draft.question, words }];
    }
  }
  const receipt = proposal?.receipt;
  return readProposalRevisionDrafts(draftScope, address.id, proposal?.revision,
    receipt?.kind === "update" ? receipt.updateID : undefined)
    .map((draft) => ({ key: draft.key, decisionKey: draft.decisionKey, question: draft.question, words: proposalAnswerWords(draft) }))
    .filter((draft) => draft.words !== "");
}
