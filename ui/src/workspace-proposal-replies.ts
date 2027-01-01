import type { AnswerReceiptAddress, WorkspaceAddress } from "./domain/journey";
import type { SubmittedAnswerDraft } from "./domain/proposal-answer-storage";
import type { DeclineReply } from "./features/proposal/proposal-decline";
import { savedAnswerReply, type SavedAnswerReply } from "./features/proposal/saved-answer-reply";
import type { AcceptedDecisionAnswer, DecisionSubmission, WorkspaceOpenBuild } from "./types";
import { completedProposalArrival, type ProposalArrival, type SelectedChangeContent, type WorkspaceRequest } from "./workspace-route";

interface ProposalRepliesHost {
  request: WorkspaceRequest;
  current: () => { address: WorkspaceAddress; selected: SelectedChangeContent | null; openBuild?: WorkspaceOpenBuild };
  refresh: () => Promise<boolean>;
  stagePosition: () => DOMRect | undefined;
  acceptAnswer: (changeID: string, revision: string, receipt: AnswerReceiptAddress, draft: SubmittedAnswerDraft) => Promise<void>;
  navigate: (address: WorkspaceAddress, arrival?: ProposalArrival) => void;
}

// createProposalReplyChecks checks the saved change after a lost reply without
// repeating the answer or decline on behalf of the person.
export function createProposalReplyChecks(host: ProposalRepliesHost) {
  async function checkAnswer(
    revision: string, answer: DecisionSubmission, draft: SubmittedAnswerDraft,
    updateID?: string, previous?: AcceptedDecisionAnswer,
  ): Promise<SavedAnswerReply> {
    const before = host.current().address;
    if (before.kind !== "change" || !await host.refresh()) return { kind: "unreadable" };
    const { address, selected } = host.current();
    if (address !== before || selected?.card?.change_id !== before.id) return { kind: "unreadable" };
    let snapshot = selected.newerProposal === undefined ? selected.design?.snapshot : undefined;
    if (snapshot?.request_revision !== revision) {
      const exact = await host.request("get_studio_snapshot", { change_id: before.id, request_revision: revision });
      if (host.current().address !== before || !exact.ok || exact.result.request_revision !== revision) return { kind: "unreadable" };
      snapshot = exact.result;
    }
    const saved = savedAnswerReply(selected.card, snapshot, revision, answer, updateID, previous);
    if (saved.kind === "saved") await host.acceptAnswer(before.id, revision, saved.receipt, draft);
    return saved;
  }

  async function checkDecline(changeID: string, proposalRevision: string, agreedRevision: string, next: WorkspaceAddress): Promise<DeclineReply> {
    const before = host.current();
    const source = host.stagePosition();
    const saved = await host.request("get_change", { change_id: changeID });
    if (host.current().address !== before.address || !saved.ok || saved.result.card.change_id !== changeID) return "unreadable";
    const { card } = saved.result;
    if (card.request_revision === agreedRevision && card.proposed_revision === undefined) {
      host.navigate(next, completedProposalArrival("decline_revision", before.address, next, before.selected?.design, before.openBuild, source));
      return "saved";
    }
    if (card.request_revision === agreedRevision && card.proposed_revision?.request_revision === proposalRevision) return "waiting";
    await host.refresh();
    return "changed";
  }
  return { checkAnswer, checkDecline };
}

export type ProposalReplyChecks = ReturnType<typeof createProposalReplyChecks>;
