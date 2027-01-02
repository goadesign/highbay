// Feedback on a proposal resolves the editor and Project channel posts for the
// exact subject currently on screen, and hosts the DesignNote inspection and
// cross-view recovery modal (#workspace-design-note).
import React, { useContext, useEffect, useRef, useState } from "react";
import { proposalRefreshDraftKey, proposalRefreshScope, type CorrectionRow, type CorrectionTarget } from "./domain/corrections";
import { canSubmitDesignNote, designNoteDeciding } from "./domain/design-note";
import { designNoteSaveNotice } from "./domain/design-note-storage";
import { earlierRevisionTitle, type EarlierRequestLink } from "./domain/earlier-requests";
import { changeRevisionKey, workspaceURL, type WalkPosition, type WorkspaceAddress } from "./domain/journey";
import { hasProposalQuestions, proposalQuestionThreads } from "./domain/proposal-feedback";
import { ProposalFeedback } from "./features/proposal/proposal-feedback";
import type { ProposalRecovery, ProposalRecoveryActionProps } from "./features/proposal/proposal-dependency-review";
import { ProposalVersionNotice } from "./features/proposal/proposal-read-fallback";
import type { ChangeCard, StudioSnapshot, TeamSnapshot, WorkspaceOverview } from "./types";
import {
  DesignNoteCloseGuard, DesignNoteSwitchSlot, focusDesignNoteControl, MessageReplyUnconfirmed, ModalDialog, ProjectChannelAudience, Textarea,
  useDesignNoteReveal, useMountedDesignNoteEditor, WorkspaceReloadContext, WorkspaceWriteButton,
  type DesignNoteTarget,
} from "./ui";
import type { AgentsController } from "./workspace-agents-controller";
import type { CompanionController } from "./workspace-companion-controller";
import {
  isDesignNoteOwnerRevisionCurrent, type DesignNoteDraft, type SelectedChangeContent, type WorkspaceActionAvailability,
  type WorkspaceStageName,
} from "./workspace-route";

// workspaceProposalRecovery connects a snapshot's server-derived proposal
// recovery action to the single DesignNote/pending-attempt controller for both
// project-only refreshes and editable earlier-revisions refreshes.
export function workspaceProposalRecovery(
  draftScope: string,
  changeID: string,
  revision: string,
  recovery: ProposalRecovery,
  availability: WorkspaceActionAvailability,
  companion: CompanionController,
  basedOn: StudioSnapshot["based_on"],
  workspace: WorkspaceOverview,
  onNavigate: (address: WorkspaceAddress) => void,
): ProposalRecoveryActionProps | undefined {
  if (recovery === undefined) return undefined;
  if (recovery.kind === "restore_proposal_source") {
    const related = recovery.related_revision;
    return {
      recovery,
      availability,
      related: related === undefined ? undefined : {
        address: { kind: "change", id: related.change_id, proposal: { revision: related.request_revision, saved: true } },
        onNavigate,
      },
      onRequestUpdatedProposal: () => {},
    };
  }
  const source = recovery.source;
  const key = proposalRefreshDraftKey(draftScope, changeID, revision, source);
  if (source.earlier_revisions.length === 0) {
    const notice = companion.state.proposalRefreshNotice?.key === key ? companion.state.proposalRefreshNotice : null;
    return {
      recovery,
      availability,
      requesting: companion.state.sendingDesignNote && notice !== null,
      error: notice?.error ?? null,
      errorHint: notice?.errorHint,
      pendingAttempts: companion.pendingProposalRefreshAttempts(changeID, revision, source),
      refreshDraftKey: key,
      unbackedConfirm: notice?.unbackedConfirm,
      promptTick: notice?.promptTick,
      onRequestUpdatedProposal: () => void companion.requestProposalRefresh(changeID, revision, source),
      onRetryProposalRefresh: (attempt) => void companion.requestProposalRefresh(changeID, revision, source, { attempt }),
      onDismissProposalRefresh: (attempt) => companion.dismissProposalRefreshAttempt(changeID, revision, source, attempt),
      onSendUnbackedProposalRefresh: () => void companion.requestProposalRefresh(changeID, revision, source, { allowUnbacked: true }),
      onCancelUnbackedProposalRefresh: companion.cancelUnbackedProposalRefresh,
      onOpenHistory: (opener) => companion.showDesignUpdates(changeID, undefined, { returnTo: "this proposal", opener }),
    };
  }
  const targetScope = proposalRefreshScope(changeID, revision, source);
  const note = companion.state.designNote;
  const isOpen = note !== null && note.context.kind === "proposal_refresh" &&
    proposalRefreshScope(note.changeID, note.context.revision, note.context.source) === targetScope;
  const editor = !isOpen ? undefined : {
    key: note.key,
    words: note.words,
    error: note.error,
    errorHint: note.errorHint,
    saveNotice: designNoteSaveNotice(note),
    closeGuard: note.closeGuard,
    closePromptTick: note.closePromptTick,
    pendingAttempts: note.pendingAttempts,
    unbackedConfirm: note.unbackedConfirm,
    onWords: companion.draftDesignNote,
    onCancel: companion.closeDesignNote,
    onSend: () => void companion.sendDesignNote(),
    onRetryAttempt: (attempt: Parameters<CompanionController["dismissPendingDesignNoteAttempt"]>[0]) =>
      void companion.sendDesignNote({ attempt }),
    onDismissAttempt: companion.dismissPendingDesignNoteAttempt,
    onSendUnbacked: () => void companion.sendDesignNote({ allowUnbacked: true }),
    onCancelUnbacked: companion.cancelUnbackedSend,
    onOpenHistory: (opener?: HTMLElement) => companion.showDesignUpdates(changeID, undefined, { returnTo: "your draft", opener }),
  };
  const requests = source.earlier_revisions.map((ref): EarlierRequestLink & { revision: string; added: boolean } => ({
    id: changeRevisionKey(ref),
    changeID: ref.change_id,
    revision: ref.request_revision,
    added: !basedOn.some((original) => original.change_id === ref.change_id),
    title: earlierRevisionTitle(workspace, ref),
    address: { kind: "change", id: ref.change_id, proposal: { revision: ref.request_revision, saved: true } },
  }));
  return {
    recovery,
    availability,
    requesting: isOpen && companion.state.sendingDesignNote,
    earlier: {
      targetKey: key,
      requests,
      editor,
      onNavigate,
      onOpen: () => companion.openDesignNote(changeID, "Update earlier requests", { kind: "proposal_refresh", revision, source }),
    },
    onRequestUpdatedProposal: () => {},
  };
}

// matchesProposalFeedbackSlot is the single identity rule shared by rendering
// ProposalFeedback's editor, confirming an eligible switch slot, and reporting
// explicit Walk unavailability (including Ask's exact resolved location).
function matchesProposalFeedbackSlot(
  note: Pick<DesignNoteDraft, "changeID" | "context"> | null,
  slot: { changeID: string; revision: string; target: CorrectionTarget; location: string },
): boolean {
  if (note === null || note.changeID !== slot.changeID ||
    note.context.kind !== "proposal_feedback" || note.context.revision !== slot.revision) return false;
  if (JSON.stringify(note.context.target) !== JSON.stringify(slot.target)) return false;
  return note.context.mode === "request" || note.context.location === slot.location;
}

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
  const slot = { changeID, revision, target: row.target, location };
  const { designNote, sentProposalRequest, sendingDesignNote } = companion.state;
  const { resolvingTarget, switchTarget, reportRevealUnavailable } = useDesignNoteReveal();
  const editor = designNote !== null && designNote.context.kind === "proposal_feedback" &&
    matchesProposalFeedbackSlot(designNote, slot)
    ? {
      key: designNote.key, mode: designNote.context.mode, words: designNote.words, error: designNote.error,
      errorHint: designNote.errorHint, saveNotice: designNoteSaveNotice(designNote), closeGuard: designNote.closeGuard,
      closePromptTick: designNote.closePromptTick,
      pendingAttempts: designNote.pendingAttempts, unbackedConfirm: designNote.unbackedConfirm,
    } : undefined;
  const switchSlotMatch = switchTarget !== null && editable && matchesProposalFeedbackSlot(switchTarget, slot);
  // WalkFlow mounts one WorkspaceProposalFeedback for the active flow, example,
  // or step, and Overview mounts one for ["scope"]; a mismatch here (including
  // Ask's resolved location after reevaluation or non-editable state) explicitly
  // rejects the target.
  const ownsResolvingSlot = position !== undefined ||
    (resolvingTarget?.context.kind === "proposal_feedback" && resolvingTarget.context.target[0] === "scope");
  const slotMismatch = ownsResolvingSlot && resolvingTarget !== null &&
    resolvingTarget.changeID === changeID && resolvingTarget.context.kind === "proposal_feedback" &&
    resolvingTarget.context.revision === revision && !(editable && matchesProposalFeedbackSlot(resolvingTarget, slot));
  useEffect(() => {
    if (slotMismatch && resolvingTarget !== null) {
      reportRevealUnavailable(resolvingTarget.key, "That item isn’t editable in this view.");
    }
  }, [slotMismatch, resolvingTarget?.key, reportRevealUnavailable]);
  const threads = hasProposalQuestions(draftScope, team, changeID)
    ? proposalQuestionThreads(draftScope, team, { ...subject, location }, agents.mergedMessages(team)) : [];
  return (
    <>
      {switchSlotMatch ? <DesignNoteSwitchSlot targetKey={switchTarget.key} /> : null}
      <ProposalFeedback key={JSON.stringify([changeID, revision, row.target])}
        branch={branch} editable={editable} availability={availability}
        saving={sendingDesignNote} editor={editor} threads={threads}
        sentRequest={sentProposalRequest && sentProposalRequest.subject.changeID === changeID &&
          sentProposalRequest.subject.revision === revision &&
          JSON.stringify(sentProposalRequest.subject.target) === JSON.stringify(row.target)
          ? sentProposalRequest.updateID : undefined}
        onOpen={(mode) => companion.openDesignNote(changeID, mode === "ask" ? questionSubject : row.subject, mode === "ask"
          ? { kind: "proposal_feedback", mode, revision, target: row.target, location, team }
          : { kind: "proposal_feedback", mode, revision, target: row.target })}
        onWords={companion.draftDesignNote} onCancel={companion.closeDesignNote} onSend={() => void companion.sendDesignNote()}
        onRetryAttempt={(attempt) => void companion.sendDesignNote({ attempt })}
        onDismissAttempt={companion.dismissPendingDesignNoteAttempt}
        onSendUnbacked={() => void companion.sendDesignNote({ allowUnbacked: true })}
        onCancelUnbacked={companion.cancelUnbackedSend}
        onRecoverMessage={editor !== undefined && designNote?.messageUnconfirmed ? agents.openChannelFrom : undefined}
        onHistory={(updateID, opener) => companion.showDesignUpdates(changeID, updateID,
          updateID === undefined ? { returnTo: "your draft", opener } : undefined)}
        onOpenQuestion={agents.focusChannelMessage} />
    </>
  );
}

// nonOwningStageStopReason reports explicit route/load/revision unavailability
// once a destination finishes loading, without treating a pending row ref as a
// refusal while an owning stage is mounted.
function nonOwningStageStopReason({
  target, address, stage, card, selected, workspace, subjectLoadFailed,
}: {
  target: DesignNoteTarget;
  address: WorkspaceAddress;
  stage?: WorkspaceStageName;
  card: ChangeCard | undefined;
  selected: SelectedChangeContent | null;
  workspace: Pick<WorkspaceOverview, "designing" | "ready_proposals" | "agreement_summaries">;
  subjectLoadFailed: boolean;
}): string | undefined {
  if (subjectLoadFailed) {
    return "Can’t confirm that item is still editable from this view.";
  }
  const onTargetChange = address.kind === "change" && address.id === target.changeID && stage !== "Build";
  if (selected?.brief.change_id === target.changeID && !isDesignNoteOwnerRevisionCurrent(target, card, selected, workspace)) {
    return target.context.kind === "proposal_refresh"
      ? "That updated proposal source is no longer current."
      : "That item is no longer editable on this revision.";
  }
  if (!onTargetChange) {
    return "Can’t confirm that item is still editable from this view.";
  }
  if (target.context.kind === "correction") {
    return address.discover || selected?.design === undefined ? undefined
      : "That item is no longer editable on this revision.";
  }
  if (target.context.kind === "proposal_refresh") {
    if (address.discover || selected?.design === undefined) {
      return "That updated proposal source isn’t editable in this view.";
    }
    return undefined;
  }
  if (target.context.kind === "proposal_feedback") {
    if (address.discover || address.proposal?.saved === true || address.proposal?.design !== undefined || selected?.design === undefined) {
      return "That item isn’t editable in this view.";
    }
  }
  return undefined;
}

// WorkspaceDesignNoteModal renders Ask the Architect inspection questions and
// cross-view recovery guards, coordinating the single target resolution shared
// by direct opening, Keep editing, and confirmed pending switches.
export function WorkspaceDesignNoteModal({
  address, stage, card, selected, workspace, subjectLoadFailed = false, actionAvailability, companion, onNavigate,
  channelOpen, onOpenChannel,
}: {
  address: WorkspaceAddress;
  stage?: WorkspaceStageName;
  card: ChangeCard | undefined;
  selected: SelectedChangeContent | null;
  workspace: Pick<WorkspaceOverview, "designing" | "ready_proposals" | "agreement_summaries">;
  subjectLoadFailed?: boolean;
  actionAvailability: WorkspaceActionAvailability;
  companion: CompanionController;
  onNavigate: (destination: WorkspaceAddress, content?: SelectedChangeContent | null) => void;
  channelOpen: boolean;
  onOpenChannel: (opener: HTMLButtonElement) => void;
}) {
  const designNote = companion.state.designNote;
  const [recoveringInChannel, setRecoveringInChannel] = useState<string>();
  useEffect(() => { if (!channelOpen) setRecoveringInChannel(undefined); }, [channelOpen]);
  const sending = companion.state.sendingDesignNote;
  const deciding = designNoteDeciding(designNote);
  const unconfirmedCount = designNote?.closeGuard?.loss.unbackedIDs.length ?? 0;
  const newerProposal = selected?.newerProposal;
  const submit = {
    operation: designNote?.context.kind, words: designNote?.words ?? "", closeGuard: designNote?.closeGuard,
    unbackedConfirm: designNote?.unbackedConfirm, blockedReason: newerProposal !== undefined,
  };
  const canSendLocally = canSubmitDesignNote({ ...submit, saving: false, available: true });
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const canSendNow = canSubmitDesignNote({
    ...submit, saving: sending, available: actionAvailability === "available" && !requiresReload,
  });
  const textarea = useRef<HTMLTextAreaElement>(null);
  const guardSafeButton = useRef<HTMLButtonElement | null>(null);
  const {
    activeResolution, mountedSwitchSlotKey, revealUnavailable,
    requestReveal, clearReveal, reportRevealUnavailable,
  } = useDesignNoteReveal();
  const pendingSwitch = designNote !== null && designNote.closeGuard?.resolvingSwitch !== undefined &&
    designNote.closeGuard.pendingOpen !== undefined
    ? { fromKey: designNote.key, seq: designNote.closeGuard.resolvingSwitch, next: designNote.closeGuard.pendingOpen }
    : null;
  const unavailableReason = designNote !== null && revealUnavailable !== null &&
    revealUnavailable.mode === "keep" && revealUnavailable.key === designNote.key
    ? revealUnavailable.reason : undefined;
  const saveNotice = designNote?.context.kind === "inspection" ? designNoteSaveNotice(designNote) : undefined;
  const mountedEditor = useMountedDesignNoteEditor(designNote?.key);
  const returnAddress = designNote?.sourceAddress !== undefined &&
    isDesignNoteOwnerRevisionCurrent(designNote, card, selected, workspace) ? designNote.sourceAddress : undefined;
  const staleSource = designNote !== null && designNote.context.kind !== "inspection" &&
    (returnAddress === undefined || unavailableReason !== undefined);
  const open = designNote !== null && !(channelOpen && designNote.key === recoveringInChannel) &&
    (designNote.context.kind === "inspection" || (designNote.closeGuard !== undefined && mountedEditor === null));

  const currentAddressURL = workspaceURL(address);
  const changeLoading = address.kind === "change" && stage !== "Build" && !subjectLoadFailed &&
    selected?.brief.change_id !== address.id;
  const wasOpen = useRef(open);
  const prevOpen = useRef<{ key: string; promptTick: number | undefined } | null>(null);
  const navigateForTarget = (destination: WorkspaceAddress) => {
    if (workspaceURL(destination) === currentAddressURL) return;
    const sameChange = destination.kind === "change" && selected?.brief.change_id === destination.id &&
      (destination.proposal === undefined || selected.design?.revision.request_revision === destination.proposal.revision)
      ? selected : null;
    onNavigate(destination, sameChange);
  };

  // Runs strictly after child ModalDialog's useEffect closes the top-layer
  // <dialog> (clearing background inertness) and after navigate's focusStage().
  useEffect(() => {
    const closedNow = wasOpen.current && !open;
    wasOpen.current = open;
    const prev = prevOpen.current;
    prevOpen.current = designNote === null ? null : { key: designNote.key, promptTick: designNote.closePromptTick };

    // 1. Settle any explicit owner-reported unavailability first.
    if (revealUnavailable !== null) {
      if (revealUnavailable.mode === "switch") {
        clearReveal(revealUnavailable.key);
        if (pendingSwitch !== null && pendingSwitch.fromKey === revealUnavailable.fromKey &&
          pendingSwitch.seq === revealUnavailable.resolvingSwitch) {
          companion.stopDesignNoteSwitch(pendingSwitch.fromKey, pendingSwitch.seq, revealUnavailable.reason);
        }
        return;
      }
      if (revealUnavailable.mode === "open") {
        clearReveal(revealUnavailable.key);
        return;
      }
    }

    // 2. Start resolution when a confirmed pending switch activates.
    if (pendingSwitch !== null && (activeResolution?.target.mode !== "switch" ||
      activeResolution.target.resolvingSwitch !== pendingSwitch.seq)) {
      const target: DesignNoteTarget = {
        mode: "switch",
        fromKey: pendingSwitch.fromKey,
        resolvingSwitch: pendingSwitch.seq,
        key: pendingSwitch.next.key,
        changeID: pendingSwitch.next.changeID,
        context: pendingSwitch.next.context,
        destination: pendingSwitch.next.destination,
      };
      const expectedURL = target.destination === undefined ? currentAddressURL : workspaceURL(target.destination);
      requestReveal(target, currentAddressURL, expectedURL);
      if (target.destination !== undefined) navigateForTarget(target.destination);
      return;
    }

    // 3. Start direct-open resolution when a newly opened or re-opened inline note is not yet mounted.
    const openedOrRepromptedInline = designNote !== null && designNote.context.kind !== "inspection" &&
      designNote.closeGuard === undefined &&
      (prev === null || prev.key !== designNote.key || prev.promptTick !== designNote.closePromptTick);
    if (openedOrRepromptedInline) {
      if (mountedEditor !== null) {
        if (activeResolution?.target.key === designNote.key) clearReveal(designNote.key);
        if (designNote.unbackedConfirm === undefined) {
          focusDesignNoteControl(mountedEditor.field, mountedEditor.form(), mountedEditor.field);
        }
        return;
      }
      const target: DesignNoteTarget = {
        mode: "open", key: designNote.key, changeID: designNote.changeID,
        context: designNote.context, destination: designNote.sourceAddress,
      };
      const expectedURL = target.destination === undefined ? currentAddressURL : workspaceURL(target.destination);
      requestReveal(target, currentAddressURL, expectedURL);
      return;
    }

    // 4. Advance or cancel any active resolution target.
    if (activeResolution !== null) {
      const { target, arrived, userNavigatedAway } = activeResolution;
      if (target.mode === "switch") {
        if (pendingSwitch === null || pendingSwitch.fromKey !== target.fromKey ||
          pendingSwitch.seq !== target.resolvingSwitch) {
          clearReveal(target.key);
          return;
        }
        if (userNavigatedAway) {
          clearReveal(target.key);
          companion.stopDesignNoteSwitch(pendingSwitch.fromKey, pendingSwitch.seq);
          return;
        }
        if (!arrived || changeLoading) return;
        if (target.context.kind === "inspection") {
          if (isDesignNoteOwnerRevisionCurrent(target, card, selected, workspace)) {
            clearReveal(target.key);
            companion.commitDesignNoteSwitch(pendingSwitch.fromKey, pendingSwitch.seq);
          } else {
            reportRevealUnavailable(target.key, subjectLoadFailed
              ? "Can’t confirm that item is still editable from this view."
              : "That item is no longer editable on this revision.");
          }
          return;
        }
        if (mountedSwitchSlotKey === target.key) {
          clearReveal(target.key);
          companion.commitDesignNoteSwitch(pendingSwitch.fromKey, pendingSwitch.seq);
          return;
        }
        const stop = nonOwningStageStopReason({
          target, address, stage, card, selected, workspace, subjectLoadFailed,
        });
        if (stop !== undefined) reportRevealUnavailable(target.key, stop);
        return;
      }

      if (designNote === null || designNote.key !== target.key || userNavigatedAway) {
        clearReveal(target.key);
        return;
      }
      if (!arrived) return;
      if (mountedEditor !== null) {
        clearReveal(target.key);
        if (designNote.closeGuard !== undefined) companion.closeDesignNote("keep");
        if (designNote.unbackedConfirm === undefined) {
          focusDesignNoteControl(mountedEditor.field, mountedEditor.form(), mountedEditor.field);
        }
        return;
      }
      if (changeLoading) return;
      const stop = nonOwningStageStopReason({
        target, address, stage, card, selected, workspace, subjectLoadFailed,
      });
      if (stop !== undefined) reportRevealUnavailable(target.key, stop);
      return;
    }

    // 5. Hand focus cleanly to an inline guard after the modal closes on Back.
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
    if (pendingSwitch !== null) {
      clearReveal(pendingSwitch.next.key);
      companion.stopDesignNoteSwitch(pendingSwitch.fromKey, pendingSwitch.seq);
    }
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
    const target: DesignNoteTarget = {
      mode: "keep", key: designNote.key, changeID: designNote.changeID,
      context: designNote.context, destination: returnAddress,
    };
    requestReveal(target, currentAddressURL, workspaceURL(returnAddress));
    navigateForTarget(returnAddress);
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
  const subjectTitle = designNote?.context.kind === "inspection" ? undefined
    : unconfirmedCount === 0 ? "Draft subject"
      : designNote?.context.kind === "correction" ? "Correction subject" : "Request subject";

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
        <WorkspaceWriteButton variant={designNote?.messageUnconfirmed ? "secondary" : "primary"} type="submit" form="workspace-design-note-form"
          availability={actionAvailability} busy={sending} disabled={!canSendLocally}>
          {sending ? "Sending…" : designNote?.messageUnconfirmed ? "Send again" : "Send to Architect"}
        </WorkspaceWriteButton>
      )}
    >
      {!open ? null : (
        <div onKeyDown={onKeyDown}>
          {/* The quoted passage or contract is part of the message the person sends. */}
          <figure className="document-question-included">
            {designNote.context.kind !== "inspection" ? null : (
              <figcaption id="workspace-design-note-included" className="overview-status">
                {designNote.context.position.kind === "document"
                  ? "Selected passage, included with your message" : "Selected contract, included with your message"}
              </figcaption>
            )}
            <blockquote className="document-question-quote message-markdown-quote" tabIndex={0}
              aria-labelledby={designNote.context.kind === "inspection" ? "workspace-design-note-included" : undefined}
              aria-label={subjectTitle}>{designNote.subject}</blockquote>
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
                      if (canSendNow && !designNote.messageUnconfirmed) void companion.sendDesignNote();
                    }
                  }} />
                <ProjectChannelAudience id="workspace-design-note-audience" notify="Architect and anyone you @mention" />
              </>
            )}
            {designNote.error === null ? null : designNote.closeGuard !== undefined
              ? <p className="row-request-help">{designNote.error}</p>
              : <p role="alert" className="workspace-error">{designNote.error}</p>}
            {designNote.messageUnconfirmed && !sending && !deciding ? (
              <MessageReplyUnconfirmed action="open-channel" onAction={(opener) => {
                setRecoveringInChannel(designNote.key);
                onOpenChannel(opener);
              }} />
            ) : null}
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
