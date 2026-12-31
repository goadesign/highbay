// Feedback on a proposal resolves the editor and Project channel posts for the
// exact subject currently on screen.
import React from "react";
import type { CorrectionRow } from "./domain/corrections";
import { designNoteSaveNotice } from "./domain/design-note-storage";
import { workspaceURL, type WalkPosition } from "./domain/journey";
import { hasProposalQuestions, proposalQuestionThreads } from "./domain/proposal-feedback";
import { ProposalFeedback } from "./features/proposal/proposal-feedback";
import type { TeamSnapshot } from "./types";
import type { AgentsController } from "./workspace-agents-controller";
import type { CompanionController } from "./workspace-companion-controller";
import type { WorkspaceActionAvailability } from "./workspace-route";

export function WorkspaceProposalFeedback({
  changeID, revision, row, editable, availability, position, branch, draftScope, team, agents, companion,
}: {
  changeID: string;
  revision: string;
  row: CorrectionRow;
  editable: boolean;
  availability: WorkspaceActionAvailability;
  position?: WalkPosition;
  branch?: string;
  draftScope: string;
  team: TeamSnapshot;
  agents: AgentsController;
  companion: CompanionController;
}) {
  const subject = { changeID, revision, target: row.target };
  const questionSubject = branch === undefined ? row.subject : `${row.subject} · ${branch}`;
  const walk = position?.kind !== "flow" ? position : { ...position, tick: undefined, diagram: undefined };
  const location = workspaceURL({ kind: "change", id: changeID, proposal: walk === undefined
    ? { revision, saved: true, design: { kind: "overview" } } : { revision, saved: true, walk } });
  const match = (saved: typeof subject) => saved.changeID === changeID && saved.revision === revision &&
    JSON.stringify(saved.target) === JSON.stringify(row.target);
  const { designNote, sentProposalRequest, sendingDesignNote } = companion.state;
  const editor = designNote?.context.kind === "proposal_feedback" &&
    (designNote.context.mode === "request" || designNote.context.location === location) &&
    match({ changeID: designNote.changeID, revision: designNote.context.revision, target: designNote.context.target })
    ? {
      key: designNote.key, mode: designNote.context.mode, words: designNote.words, error: designNote.error,
      errorHint: designNote.errorHint, saveNotice: designNoteSaveNotice(designNote), closingUnsaved: designNote.closingUnsaved,
      closingDraftUnsaved: designNote.closingDraftUnsaved, switchingUnsaved: designNote.pendingOpen !== undefined, closePromptTick: designNote.closePromptTick,
      pendingAttempts: designNote.pendingAttempts, unbackedConfirm: designNote.unbackedConfirm,
    } : undefined;
  const threads = hasProposalQuestions(draftScope, team, changeID)
    ? proposalQuestionThreads(draftScope, team, { ...subject, location }, agents.mergedMessages(team)) : [];
  return <ProposalFeedback key={JSON.stringify([changeID, revision, row.target])}
    branch={branch} editable={editable} availability={availability}
    saving={sendingDesignNote} editor={editor} threads={threads}
    sentRequest={sentProposalRequest && match(sentProposalRequest.subject) ? sentProposalRequest.updateID : undefined}
    onOpen={(mode) => companion.openDesignNote(changeID, mode === "ask" ? questionSubject : row.subject, mode === "ask"
      ? { kind: "proposal_feedback", mode, revision, target: row.target, location, team }
      : { kind: "proposal_feedback", mode, revision, target: row.target })}
    onWords={companion.draftDesignNote} onCancel={companion.closeDesignNote} onSend={() => void companion.sendDesignNote()}
    onRetryAttempt={(attempt) => void companion.sendDesignNote({ attempt })}
    onDismissAttempt={companion.dismissPendingDesignNoteAttempt}
    onSendUnbacked={() => void companion.sendDesignNote({ allowUnbacked: true })}
    onCancelUnbacked={companion.cancelUnbackedSend}
    onHistory={(updateID) => companion.showDesignUpdates(changeID, updateID)}
    onOpenQuestion={agents.focusChannelMessage} />;
}
