// Place each unsent answer without changing the revision under which it was written.
import { readProposalDrafts, type ProposalAnswerDraft } from "../../workspace-route";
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
