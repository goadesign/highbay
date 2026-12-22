// Place each unsent answer without changing the revision under which it was written.
import { workspaceURL, type WorkspaceAddress } from "../../domain/journey";
import type { Operations } from "../../types";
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
  const choice = chosenOption(draft);
  if (choice === undefined) return true;
  return question.decision?.options.some((option) => option.label === choice)
    ?? question.ambiguity?.options.includes(choice) ?? false;
}

// UnsentProposalAnswer keeps the question and displayed answer from one
// draft so the recovery view never pairs text from different editors.
export type UnsentProposalAnswer = Pick<ProposalAnswerDraft, "key" | "decisionKey" | "question" | "words">;

// proposalAnswerWords returns the words the reader entered or the label of
// their selected option.
export function proposalAnswerWords(draft: QuestionDraft): string {
  return chosenOption(draft) ?? draft.words;
}

// chosenOption returns the option label a draft saved before choices were
// sent on selection, or undefined for words the reader typed.
export function chosenOption(draft: QuestionDraft): string | undefined {
  return draft.choice.startsWith("option:") ? draft.choice.slice("option:".length) : undefined;
}

// unsentAnswerMessage asks the Architect about an answer drafted on an
// earlier proposal. The question and a chosen option are the Architect's
// words, so they travel as the quoted design reference, which names the
// saved proposal and question; only words the reader typed become the
// message text, with their mentions.
export function unsentAnswerMessage(changeID: string, draft: ProposalAnswerDraft): Operations["send_team_message"]["request"] {
  const option = chosenOption(draft);
  const quotation = [draft.question, option === undefined ? undefined : "Chosen option: " + option]
    .filter((line) => line !== undefined).join("\n");
  return {
    to: "guide",
    text: option === undefined ? draft.words : "I chose this option on an earlier proposal.",
    context: {
      type: "design_note",
      value: {
        reference: "Earlier proposal question: " + workspaceURL({
          kind: "change", id: changeID, proposal: { revision: draft.revision, saved: true, decision: draft.decisionKey },
        }),
        quotation,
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
    if (chosenOption(draft) !== undefined || draft.words !== "") {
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
