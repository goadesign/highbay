// The workspace asks the mounted editors what their draft stores can restore.
import type { WorkspaceAddress } from "./domain/journey";
import { hasUnsentProposalDraft, readAddressedProposalAnswer, type StoredProposalAnswer } from "./domain/proposal-answer-storage";
import type { keepDocumentDrafts } from "./features/inspect/document-drafts";
import type { ReloadDraft } from "./features/project/update-view";
import { proposalAnswerTextAtRisk, type ReadInlineAnswerDrafts, type UnsentProposalAnswer } from "./features/proposal/proposal-answer-drafts";
import type { createAgentsController } from "./workspace-agents-controller";
import type { createBriefController } from "./workspace-brief-controller";
import type { createCompanionController } from "./workspace-companion-controller";

// The recovery dialog holds what the person was shown. Confirm samples the
// stores again so a write by a sibling tab cannot silently widen that loss.
export function createWorkspaceDraftRecovery(host: {
  draftScope: string;
  brief: ReturnType<typeof createBriefController>;
  agents: ReturnType<typeof createAgentsController>;
  companion: ReturnType<typeof createCompanionController>;
  documents: ReturnType<typeof keepDocumentDrafts>;
  proposal: () => {
    address: WorkspaceAddress;
    revision: string | undefined;
    focused: { key: string; value: StoredProposalAnswer } | null;
  };
  reload: () => void;
  render: () => void;
}) {
  let readInline: ReadInlineAnswerDrafts | undefined;
  const state = { dialog: null as ReloadDraft | null };

  function observeInlineDrafts(read: ReadInlineAnswerDrafts) {
    readInline = read;
    return () => { if (readInline === read) readInline = undefined; };
  }

  function proposalTextAtRisk() {
    const { address, revision, focused } = host.proposal();
    if (address.kind !== "change") return [];
    const inline = revision === undefined ? [] : readInline?.(address.id, revision) ?? [];
    const { key: focusedKey } = readAddressedProposalAnswer(host.draftScope, address, focused);
    const active = focused !== null && focused.key === focusedKey && !inline.some(({ key }) => key === focusedKey)
      ? [focused, ...inline] : inline;
    return active.flatMap(({ key, value }) => {
      const words = proposalAnswerTextAtRisk(key, value);
      return words === "" ? [] : [{ key, words }];
    });
  }

  function proposalCopyText(unsent: readonly UnsentProposalAnswer[]) {
    const atRisk = proposalTextAtRisk();
    return [...unsent.filter((answer) => !atRisk.some(({ key }) => key === answer.key)), ...atRisk]
      .map(({ words }) => words).join("\n");
  }

  // unsaved answers whether the browser asks before the person leaves the
  // page with words they haven't sent or a diagram move only this tab holds.
  function unsaved(): boolean {
    const { brief, agents, companion, documents } = host;
    const { address, focused } = host.proposal();
    return brief.hasUnsavedDraft() || agents.hasUnsavedDraft() || companion.hasUnsentDesignNote() ||
      companion.hasTabOnlyDiagramDraft() || hasUnsentProposalDraft(host.draftScope, address, focused) ||
      proposalTextAtRisk().length > 0 || documents.unsent().length > 0;
  }

  function collect(): ReloadDraft {
    const { brief, agents, companion, documents } = host;
    const request = brief.briefDraftAtRisk();
    const words = [request.words, agents.channelTextAtRisk(), ...agents.activityTextAtRisk(),
      companion.designNoteTextAtRisk(), ...proposalTextAtRisk().map(({ words }) => words), ...documents.documentTextAtRisk(),
    ].filter(Boolean).join("\n\n");
    const files = [
      ...[...brief.state.files, ...agents.state.channelFiles].map(({ name }) => name),
      ...agents.activityAttachmentNames(),
    ];
    return {
      words,
      files,
      checkRequest: request.checkRequest || companion.hasTabOnlyEmptyPendingRequest(),
      arrangement: companion.hasTabOnlyDiagramDraft(),
    };
  }

  function offerReload() {
    const draft = collect();
    if (draft.words === "" && draft.files.length === 0 && !draft.checkRequest && !draft.arrangement) {
      host.reload();
      return;
    }
    state.dialog = draft;
    host.render();
  }

  function confirmReload() {
    const shown = state.dialog;
    if (shown === null) return;
    const draft = collect();
    if ((draft.words !== "" && draft.words !== shown.words) ||
        draft.files.some((name) => !shown.files.includes(name)) || (draft.checkRequest && !shown.checkRequest) ||
        (draft.arrangement && !shown.arrangement)) {
      state.dialog = draft;
      host.render();
      return;
    }
    host.reload();
  }

  function dismissReload() {
    state.dialog = null;
    host.render();
  }

  return { state, observeInlineDrafts, proposalCopyText, unsaved, offerReload, confirmReload, dismissReload };
}
