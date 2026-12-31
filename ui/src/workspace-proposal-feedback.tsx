// Feedback on a proposal resolves the editor and Project channel posts for the
// exact subject currently on screen, and hosts the DesignNote inspection and
// cross-view recovery modal (#workspace-design-note).
import React, { useContext, useEffect, useRef } from "react";
import type { CorrectionRow } from "./domain/corrections";
import { canSubmitDesignNote, designNoteDeciding } from "./domain/design-note";
import { designNoteSaveNotice } from "./domain/design-note-storage";
import { workspaceURL, type WalkPosition, type WorkspaceAddress } from "./domain/journey";
import { hasProposalQuestions, proposalQuestionThreads } from "./domain/proposal-feedback";
import { ProposalFeedback } from "./features/proposal/proposal-feedback";
import { ProposalVersionNotice } from "./features/proposal/proposal-read-fallback";
import type { ChangeCard, TeamSnapshot, WorkspaceOverview } from "./types";
import {
  DesignNoteCloseGuard, focusDesignNoteControl, ModalDialog, ProjectChannelAudience, Textarea,
  useDesignNoteReveal, useMountedDesignNoteEditor, WorkspaceReloadContext, WorkspaceWriteButton,
} from "./ui";
import type { AgentsController } from "./workspace-agents-controller";
import type { CompanionController } from "./workspace-companion-controller";
import {
  isDesignNoteSourceValid, type SelectedChangeContent, type WorkspaceActionAvailability,
} from "./workspace-route";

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
      errorHint: designNote.errorHint, saveNotice: designNoteSaveNotice(designNote), closeGuard: designNote.closeGuard,
      closePromptTick: designNote.closePromptTick,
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

// WorkspaceDesignNoteModal renders Ask the Architect inspection questions and
// cross-view recovery guards when an inline editor with at-risk text lives on
// another view. Keep editing and Escape return focus to the real inline editor
// when reachable, or cancel cleanly on the current view when the source is gone.
export function WorkspaceDesignNoteModal({
  address, card, selected, workspace, actionAvailability, companion, onNavigate,
}: {
  address: WorkspaceAddress;
  card: ChangeCard | undefined;
  selected: SelectedChangeContent | null;
  workspace: Pick<WorkspaceOverview, "designing" | "ready_proposals">;
  actionAvailability: WorkspaceActionAvailability;
  companion: CompanionController;
  onNavigate: (destination: WorkspaceAddress, content?: SelectedChangeContent | null) => void;
}) {
  const designNote = companion.state.designNote;
  const sending = companion.state.sendingDesignNote;
  const deciding = designNoteDeciding(designNote);
  const unconfirmedCount = designNote?.closeGuard?.loss.unbackedIDs.length ?? 0;
  const newerProposal = selected?.newerProposal;
  const submit = {
    words: designNote?.words ?? "", closeGuard: designNote?.closeGuard,
    unbackedConfirm: designNote?.unbackedConfirm, blockedReason: newerProposal !== undefined,
  };
  const canSendLocally = canSubmitDesignNote({ ...submit, saving: false, available: true });
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const canSendNow = canSubmitDesignNote({
    ...submit, saving: sending, available: actionAvailability === "available" && !requiresReload,
  });
  const textarea = useRef<HTMLTextAreaElement>(null);
  const guardSafeButton = useRef<HTMLButtonElement | null>(null);
  const { revealingKey, revealUnavailable, requestReveal, clearReveal } = useDesignNoteReveal();
  const unavailableReason = designNote !== null && revealUnavailable !== null && revealUnavailable.key === designNote.key
    ? revealUnavailable.reason : undefined;
  const saveNotice = designNote?.context.kind === "inspection" ? designNoteSaveNotice(designNote) : undefined;
  const mountedEditor = useMountedDesignNoteEditor(designNote?.key);
  const returnAddress = designNote?.sourceAddress !== undefined &&
    isDesignNoteSourceValid(designNote, card, selected, workspace) ? designNote.sourceAddress : undefined;
  const staleSource = designNote !== null && designNote.context.kind !== "inspection" &&
    (returnAddress === undefined || unavailableReason !== undefined);
  const open = designNote !== null &&
    (designNote.context.kind === "inspection" || (designNote.closeGuard !== undefined && mountedEditor === null));

  const wasOpen = useRef(open);
  const prevNote = useRef<{ key: string; hadPendingSwitch: boolean } | null>(null);
  // Runs strictly after child ModalDialog's useEffect closes the top-layer
  // <dialog> (clearing background inertness) and after navigate's focusStage().
  useEffect(() => {
    const closedNow = wasOpen.current && !open;
    wasOpen.current = open;
    const switchedToInline = prevNote.current !== null && prevNote.current.hadPendingSwitch &&
      designNote !== null && designNote.key !== prevNote.current.key &&
      designNote.context.kind !== "inspection";
    prevNote.current = designNote === null ? null : {
      key: designNote.key,
      hadPendingSwitch: designNote.closeGuard?.pendingOpen !== undefined,
    };
    if (switchedToInline && mountedEditor === null) {
      requestReveal(designNote.key);
      return;
    }
    if (revealingKey !== null) {
      if (designNote === null || designNote.key !== revealingKey) {
        clearReveal(revealingKey);
      } else if (mountedEditor !== null) {
        clearReveal(revealingKey);
        if (designNote.closeGuard !== undefined) companion.closeDesignNote("keep");
        focusDesignNoteControl(mountedEditor.field, mountedEditor.form(), mountedEditor.field);
        return;
      } else if (returnAddress === undefined) {
        clearReveal(revealingKey);
      }
    }
    if (!open && closedNow && mountedEditor !== null && designNote?.closeGuard !== undefined) {
      const safeAction = mountedEditor.guardSafeAction();
      focusDesignNoteControl(
        safeAction ?? mountedEditor.field,
        mountedEditor.form(),
        mountedEditor.guardActions() ?? safeAction ?? mountedEditor.field,
      );
    }
  });

  function keepEditing() {
    if (designNote === null) return;
    if (designNote.context.kind === "inspection") {
      companion.closeDesignNote("keep");
      textarea.current?.focus({ preventScroll: true });
      return;
    }
    if (staleSource || returnAddress === undefined) {
      clearReveal(designNote.key);
      companion.closeDesignNote("keep");
      return;
    }
    if (workspaceURL(returnAddress) !== workspaceURL(address)) {
      const sameChange = selected?.brief.change_id === designNote.changeID ? selected : null;
      onNavigate(returnAddress, sameChange);
    }
    requestReveal(designNote.key);
  }

  function onKeyDown(event: React.KeyboardEvent) {
    if (event.nativeEvent.isComposing || event.key !== "Escape" || sending) return;
    event.preventDefault();
    event.stopPropagation();
    if (designNote?.closeGuard !== undefined) keepEditing();
    else companion.closeDesignNote();
  }

  const title = designNote?.context.kind === "inspection" ? "Ask the Architect"
    : unconfirmedCount === 0 ? "Unsaved draft"
      : designNote?.context.kind === "correction"
        ? (unconfirmedCount > 1 ? "Unconfirmed corrections" : "Unconfirmed correction")
        : (unconfirmedCount > 1 ? "Unconfirmed requests" : "Unconfirmed request");

  return (
    <ModalDialog
      id="workspace-design-note" open={open} title={title} availability={actionAvailability}
      dismissible={!sending && !deciding}
      initialFocus={designNote?.closeGuard !== undefined ? guardSafeButton : textarea}
      returnFocusTo={() => {
        if (mountedEditor === null || companion.state.designNote?.closeGuard !== undefined) return null;
        return mountedEditor.field;
      }}
      onClose={companion.closeDesignNote}
      footer={deciding ? undefined : (
        <WorkspaceWriteButton variant="primary" type="submit" form="workspace-design-note-form"
          availability={actionAvailability} busy={sending} disabled={!canSendLocally}>
          {sending ? "Sending…" : "Send to Architect"}
        </WorkspaceWriteButton>
      )}
    >
      {!open ? null : (
        <div onKeyDown={onKeyDown}>
          {/* The quoted passage or contract is part of the message the person sends. */}
          <figure className="document-question-included">
            <figcaption id="workspace-design-note-included" className="overview-status">
              {designNote.context.kind !== "inspection"
                ? (unconfirmedCount === 0 ? "Unsaved draft on another view"
                  : designNote.context.kind === "correction" ? "Correction on another view" : "Request on another view")
                : designNote.context.position.kind === "document"
                  ? "Selected passage, included with your message" : "Selected contract, included with your message"}
            </figcaption>
            <blockquote className="document-question-quote message-markdown-quote" tabIndex={0}
              aria-labelledby="workspace-design-note-included">{designNote.subject}</blockquote>
          </figure>
          <span id="proposal-update-dialog-status" className="highbay-visually-hidden" role="status" />
          {newerProposal === undefined ? null : (
            <ProposalVersionNotice onReview={() => {
              if (companion.closeDesignNote()) onNavigate({ kind: "change", id: designNote.changeID, proposal: { revision: newerProposal } });
            }} />
          )}
          <form id="workspace-design-note-form" className="document-question-form" onSubmit={(event) => {
            event.preventDefault();
            if (canSendNow) void companion.sendDesignNote();
          }}>
            {designNote.context.kind !== "inspection" ? null : (
              <>
                <Textarea ref={textarea} aria-label="Question" placeholder="Write your question"
                  aria-describedby={designNote.closeGuard === undefined && saveNotice !== undefined
                    ? "workspace-design-note-audience workspace-design-note-included workspace-design-note-save-notice"
                    : "workspace-design-note-audience workspace-design-note-included"}
                  value={designNote.words} rows={4} maxLength={3000} readOnly={sending}
                  onChange={(event) => companion.draftDesignNote(event.currentTarget.value)}
                  onKeyDown={(event) => {
                    if (!event.nativeEvent.isComposing && (event.metaKey || event.ctrlKey) && event.key === "Enter") {
                      event.preventDefault();
                      if (canSendNow) void companion.sendDesignNote();
                    }
                  }} />
                <ProjectChannelAudience id="workspace-design-note-audience" notify="Architect and anyone you @mention" />
              </>
            )}
            {designNote.error === null ? null : designNote.closeGuard !== undefined
              ? <p className="row-request-help">{designNote.error}</p>
              : <p role="alert" className="workspace-error">{designNote.error}</p>}
            {designNote.closeGuard !== undefined ? (
              <DesignNoteCloseGuard words={designNote.words} pendingAttempts={designNote.pendingAttempts} closeGuard={designNote.closeGuard}
                isCorrection={designNote.context.kind === "correction"} showAllAtRisk={designNote.context.kind !== "inspection"}
                staleSource={staleSource} unavailableReason={unavailableReason}
                safeButtonRef={guardSafeButton} focusKey={designNote.closePromptTick}
                onKeep={keepEditing} onDiscardClose={() => companion.closeDesignNote("confirm")} />
            ) : saveNotice === undefined ? null : (
              <p id="workspace-design-note-save-notice" role="status" className="row-request-help">{saveNotice}</p>
            )}
          </form>
        </div>
      )}
    </ModalDialog>
  );
}
