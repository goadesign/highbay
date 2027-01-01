// Companion dialogs and drawers controller: inline Live Trial reads/actions,
// Design Notes/Updates, Editable Path, Support & Reference.
import type {
  LiveTargetStatus, ModelConnection, Operations, ProposalSource, TraceSpan,
} from "./types";
import type { LiveTrialDraft, TrialModelDraft } from "./features/verdict/live-trial-panel";
import { draftKey, saveStoredValue, storedValue } from "./browser-storage";
import { briefCorrectionSubject, isProposalRefreshAddressKey, proposalRefreshDraftKey } from "./domain/corrections";
import {
  canSubmitDesignNote, describeBriefCorrectionReply, describeDesignUpdateReply, designNoteAddressKey,
  isIdempotentDesignNote, lossExceedsShown, type SettledNoteReply,
} from "./domain/design-note";
import {
  clearLegacyRetrySlot, clearSavedDesignNoteDraft, createPendingDesignNoteStore, editDesignNoteDraft,
  isDesignNoteDraftSaved, isPendingAttemptDismissNotice, isPendingDesignNoteAttemptStored, legacyPublishedRetryKey,
  openDesignNoteDraft, parsePendingAttemptKey, pendingAttemptPrefix, type PendingDesignNoteAttempt,
} from "./domain/design-note-storage";
import { replyUnconfirmed } from "./transport";
import {
  sameDiagram, type ArrangedDiagram, type DiagramLayoutDraft, type DiagramLayoutEditor, type DrawnArrangement,
  type LayoutRefusal,
} from "./domain/diagram-layout-draft";
import { keepDiagramLayouts } from "./domain/diagram-layout-storage";
import { designChangeSubject, rememberProposalQuestion, type ProposalFeedbackSubject } from "./domain/proposal-feedback";
import { workspaceURL, type WorkspaceAddress } from "./domain/journey";
import type { DesignNoteCloseLoss, DesignNoteContext, DesignNoteDraft, WorkspaceRequest } from "./workspace-route";
import type { AgentsController } from "./workspace-agents-controller";
import { canFocusCopyRecovery, writeClipboardText } from "./ui";

export interface CompanionControllerHost {
  draftScope: string;
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  // refreshDesign also waits until the page has read Current design again.
  refreshDesign: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
  readError: () => string | null;
  announceStatus: (text: string) => void;
  address: () => WorkspaceAddress;
  navigateDesignNote: (destination: WorkspaceAddress) => void;
  agents: Pick<AgentsController, "openChannel" | "rememberAcceptedMessage">;
}

function modelDraftMatchesPayload(
  draft: TrialModelDraft | null,
  payload: Operations["send_team_message" | "stop_live_target" | "configure_model"]["request"],
): boolean {
  if (draft === null) return false;
  if (draft.kind === "gateway") {
    return "gateway_addr" in payload && payload.gateway_addr !== undefined && draft.address.trim() === payload.gateway_addr;
  }
  return !("gateway_addr" in payload && payload.gateway_addr !== undefined) &&
    "provider" in payload && draft.provider === payload.provider &&
    "model_name" in payload && draft.model.trim() === (payload.model_name ?? "");
}

export function createCompanionController(host: CompanionControllerHost) {
  const state = {
    trialCommit: undefined as string | undefined,
    trialLive: undefined as LiveTargetStatus | undefined,
    trialModel: undefined as ModelConnection | undefined,
    trialReadError: undefined as string | undefined,
    trialActionError: undefined as string | undefined,
    trialNotice: undefined as string | undefined,
    trialPending: false,
    trialDraftCommit: undefined as string | undefined,
    trialDraft: { serviceKey: "", words: "", modelDraft: null } as LiveTrialDraft,
    designNote: null as DesignNoteDraft | null,
    sentProposalRequest: null as { subject: ProposalFeedbackSubject; updateID: string } | null,
    sendingDesignNote: false,
    sendingAttemptID: null as string | null,
    // proposalRefreshNotice holds transient error or blocked-storage confirmation
    // for the project-only one-click action while sharing the DesignNote send
    // lock and pending-attempt store without clobbering any unrelated open note.
    proposalRefreshNotice: null as {
      readonly key: string;
      readonly error: string | null;
      readonly errorHint?: string;
      readonly unbackedConfirm?: { readonly id: string; readonly words: "" };
      readonly promptTick?: number;
    } | null,
    openDesignUpdates: null as { changeID: string; updateID?: string; returnTo?: string; opener?: HTMLElement } | null,
    designUpdatePending: false,
    designUpdateError: null as string | null,
    editablePath: null as { changeID: string; file: string; opener: HTMLButtonElement; path?: string; error?: string } | null,
    layoutSave: null as DrawnArrangement | null,
    // layoutRefusals explains the saves that failed, the newest first.
    layoutRefusals: [] as LayoutRefusal[],
    // layoutCommits lists the commits Current design has shown, the newest last.
    layoutCommits: [] as string[],
    supportOpen: false,
    supportRefreshing: false,
    supportRefreshed: false,
    supportError: null as string | null,
    traces: [] as TraceSpan[],
    referenceOpen: false,
  };

  const layouts = keepDiagramLayouts(host.draftScope);
  // refusedSaves counts the layout saves the server refused.
  let refusedSaves = 0;
  const pendingStore = createPendingDesignNoteStore(host.draftScope);
  // noteOpenSeq, noteSendSeq, notePromptSeq, and noteSwitchSeq isolate open
  // sessions, sends, prompt-focus transitions, and pending switches monotonically.
  let noteOpenSeq = 0;
  let noteSendSeq = 0;
  let notePromptSeq = 0;
  let noteSwitchSeq = 0;

  function closeLossFor(note: DesignNoteDraft, unstored: readonly PendingDesignNoteAttempt[]): DesignNoteCloseLoss {
    return {
      draftAtRisk: !isDesignNoteDraftSaved(note.key, note.words, note.initialWords),
      unbackedIDs: unstored.map((item) => item.id),
    };
  }

  function finishSend(sendSeq: number) {
    if (sendSeq !== noteSendSeq) return;
    state.sendingDesignNote = false;
    state.sendingAttemptID = null;
  }

  function pendingAttemptsFor(key: string, context: DesignNoteContext): PendingDesignNoteAttempt[] {
    if (!isIdempotentDesignNote(context)) return [];
    const attempts = pendingStore.pendingFor(key);
    return state.sendingAttemptID === null ? attempts : attempts.filter((item) => item.id !== state.sendingAttemptID);
  }

  // clearLayoutSession forgets a save whose answer can no longer arrive. The
  // arrangements stay, with the conflicts that can name another version.
  function clearLayoutSession() {
    state.layoutSave = null;
    state.layoutRefusals = state.layoutRefusals.filter(({ conflict }) => conflict);
    state.layoutCommits = [];
  }

  function resetSession(returnToUpdate?: { changeID: string; updateID: string }) {
    state.editablePath = null;
    state.proposalRefreshNotice = null;
    clearLayoutSession();
    state.trialCommit = undefined;
    state.trialLive = undefined;
    state.trialModel = undefined;
    state.trialReadError = undefined;
    state.trialActionError = undefined;
    state.trialNotice = undefined;
    state.trialDraftCommit = undefined;
    state.trialDraft = { serviceKey: "", words: "", modelDraft: null };
    if (returnToUpdate !== undefined) state.openDesignUpdates = returnToUpdate;
  }

  function trialDraftFor(candidateCommit: string): LiveTrialDraft {
    if (state.trialDraftCommit !== candidateCommit) {
      return { serviceKey: "", words: "", modelDraft: null };
    }
    return state.trialDraft;
  }

  function setTrialDraft(candidateCommit: string, patch: Partial<LiveTrialDraft>) {
    const base = trialDraftFor(candidateCommit);
    state.trialDraftCommit = candidateCommit;
    state.trialDraft = { ...base, ...patch };
    host.render();
  }

  // refreshLiveTrial reads the observed live target and saved model config only
  // when the Validate "Try it live" tab is active; it never starts a server and
  // keeps prior action errors separate from read errors.
  async function refreshLiveTrial(candidateCommit: string | undefined, signal: AbortSignal): Promise<boolean> {
    if (candidateCommit === undefined) {
      return true;
    }
    if (state.trialCommit !== candidateCommit) {
      state.trialCommit = candidateCommit;
      state.trialLive = undefined;
      state.trialModel = undefined;
      state.trialReadError = undefined;
      state.trialActionError = undefined;
      state.trialNotice = undefined;
    }
    const [live, model] = await Promise.all([
      host.request("get_live_target", {}, signal),
      host.request("get_model_connection", {}, signal),
    ]);
    if (signal.aborted || (!live.ok && live.kind === "session") || (!model.ok && model.kind === "session")) {
      return false;
    }
    if (state.trialCommit === candidateCommit) {
      state.trialLive = live.ok ? live.result : undefined;
      state.trialModel = model.ok ? model.result : undefined;
      if (!live.ok) state.trialReadError = live.message;
      else if (!model.ok) state.trialReadError = model.message;
      else state.trialReadError = undefined;
    }
    return true;
  }

  async function updateLiveTrial<K extends "send_team_message" | "stop_live_target" | "configure_model">(
    candidateCommit: string,
    operation: K,
    payload: Operations[K]["request"],
    notice?: string,
  ): Promise<boolean> {
    if (state.trialPending || !host.canAct()) return false;
    state.trialCommit = candidateCommit;
    state.trialPending = true;
    state.trialActionError = undefined;
    state.trialNotice = undefined;
    host.render();
    const updated = await host.request(operation, payload);
    if (state.trialCommit === candidateCommit) {
      if (updated.ok || updated.status === 409) await host.refresh();
      if (state.trialCommit === candidateCommit) {
        if (updated.ok) {
          state.trialNotice = notice;
          if (operation === "configure_model" && state.trialDraftCommit === candidateCommit &&
            modelDraftMatchesPayload(state.trialDraft.modelDraft, payload)) {
            state.trialDraft = { ...state.trialDraft, modelDraft: null };
          } else if (operation === "send_team_message" && state.trialDraftCommit === candidateCommit &&
            "text" in payload && state.trialDraft.words === payload.text) {
            state.trialDraft = { ...state.trialDraft, words: "" };
          }
        } else if (updated.kind !== "session") {
          state.trialActionError = updated.message;
        }
      }
    }
    state.trialPending = false;
    host.render();
    return updated.ok;
  }

  function setCloseGuard(note: DesignNoteDraft, closeGuard: NonNullable<DesignNoteDraft["closeGuard"]>, bumpPrompt = true): false {
    state.designNote = {
      ...note, closeGuard, pendingAttempts: pendingAttemptsFor(note.key, note.context), unbackedConfirm: undefined,
      ...(bumpPrompt ? { closePromptTick: ++notePromptSeq } : {}),
    };
    host.render();
    return false;
  }

  // openDesignNote opens the note editor at its published plaintext key without
  // writing to browser storage. If another open note has unsaved words or an
  // unconfirmed in-tab-only send, it opens the copy-or-discard guard first.
  function openDesignNote(
    changeID: string, subject: string, context: DesignNoteContext, initialWords = "", destination?: WorkspaceAddress,
  ): boolean {
    if (state.sendingDesignNote) return false;
    const key = designNoteAddressKey(host.draftScope, changeID, subject, context);
    const resolvedDestination = destination ?? (context.kind === "inspection" ? undefined
      : context.kind === "correction" ? { kind: "change" as const, id: changeID, discover: true as const }
      : host.address());
    const shouldNavigate = resolvedDestination !== undefined && workspaceURL(resolvedDestination) !== workspaceURL(host.address());
    const current = state.designNote;
    if (current !== null && current.key === key) {
      state.designNote = current.unbackedConfirm !== undefined
        ? { ...current, closePromptTick: ++notePromptSeq }
        : { ...current, closeGuard: undefined, closePromptTick: ++notePromptSeq };
      if (shouldNavigate) host.navigateDesignNote(resolvedDestination);
      else host.render();
      return true;
    }
    if (current !== null) {
      const loss = closeLossFor(current, pendingStore.liveUnstored(current.key));
      if (lossExceedsShown(loss)) {
        return setCloseGuard(current, { loss, pendingOpen: { key, changeID, subject, context, initialWords, destination: resolvedDestination } });
      }
    }
    const opened = openDesignNoteDraft(key, initialWords, legacyPublishedRetryKey(host.draftScope, context, key));
    noteOpenSeq++;
    state.designNote = {
      key, changeID, subject, words: opened.words, initialWords, error: null, context, sourceAddress: resolvedDestination,
      stored: opened.stored, legacyRetry: opened.legacyRetry, saveProblem: opened.saveProblem,
      pendingAttempts: pendingAttemptsFor(key, context),
    };
    if (shouldNavigate) host.navigateDesignNote(resolvedDestination);
    else host.render();
    return true;
  }

  function draftDesignNote(words: string) {
    const note = state.designNote;
    if (note === null) return;
    const updated = editDesignNoteDraft(note.key, words, note);
    const edited = words !== note.words;
    state.designNote = {
      ...note, ...updated, words, closeGuard: undefined, unbackedConfirm: undefined,
      error: edited ? null : note.error, errorHint: edited ? undefined : note.errorHint,
    };
    host.render();
  }

  // closeDesignNote closes immediately when safe; plain confirm discards tab-only
  // copies, while a pending switch preserves A until its destination owner confirms.
  function closeDesignNote(action?: "confirm" | "keep"): boolean {
    const note = state.designNote;
    if (note === null) return true;
    if (state.sendingDesignNote) return false;
    if (action === "keep") {
      state.designNote = { ...note, closeGuard: undefined, unbackedConfirm: undefined, closePromptTick: ++notePromptSeq };
      host.render();
      return false;
    }
    const unstored = pendingStore.liveUnstored(note.key);
    const loss = closeLossFor(note, unstored);
    if (action !== "confirm") {
      if (lossExceedsShown(loss)) return setCloseGuard(note, { loss });
    } else {
      if (lossExceedsShown(loss, note.closeGuard?.loss)) return setCloseGuard(note, { loss, pendingOpen: note.closeGuard?.pendingOpen });
      if (note.closeGuard?.pendingOpen !== undefined) return setCloseGuard(note, { ...note.closeGuard, resolvingSwitch: ++noteSwitchSeq }, false);
      for (const attempt of unstored) pendingStore.forget(note.key, attempt.id);
    }
    noteOpenSeq++;
    state.designNote = null;
    host.render();
    return true;
  }

  // commitDesignNoteSwitch retires the preserved draft and opens the pending
  // target only after its actual destination editor owner confirms eligibility,
  // rechecking that the exact switch is still current and live loss did not grow.
  function commitDesignNoteSwitch(fromKey: string, resolvingSwitch: number): boolean {
    const note = state.designNote;
    if (note === null || state.sendingDesignNote || note.key !== fromKey ||
      note.closeGuard?.resolvingSwitch !== resolvingSwitch || note.closeGuard.pendingOpen === undefined) return false;
    const unstored = pendingStore.liveUnstored(note.key);
    const loss = closeLossFor(note, unstored);
    if (lossExceedsShown(loss, note.closeGuard.loss)) return setCloseGuard(note, { loss, pendingOpen: note.closeGuard.pendingOpen });
    const next = note.closeGuard.pendingOpen;
    for (const attempt of unstored) pendingStore.forget(note.key, attempt.id);
    noteOpenSeq++;
    state.designNote = null;
    const confirmedDestination = next.context.kind === "inspection" ? undefined : host.address();
    return openDesignNote(next.changeID, next.subject, next.context, next.initialWords, confirmedDestination);
  }

  // stopDesignNoteSwitch halts an unresolved switch without discarding words
  // or tab-only copies, showing stopReason when the destination refused it.
  function stopDesignNoteSwitch(fromKey: string, resolvingSwitch: number, reason?: string): boolean {
    const note = state.designNote;
    if (note === null || state.sendingDesignNote || note.key !== fromKey ||
      note.closeGuard?.resolvingSwitch !== resolvingSwitch) return false;
    const loss = closeLossFor(note, pendingStore.liveUnstored(note.key));
    const target = note.closeGuard.pendingOpen?.subject.trim();
    const stopReason = reason === undefined ? undefined
      : target ? `Couldn’t switch to “${target}”. ${reason}` : `Couldn’t switch. ${reason}`;
    return setCloseGuard(note, stopReason === undefined ? { loss } : { loss, stopReason });
  }

  // cancelUnbackedSend dismisses the storage-blocked send confirmation without sending.
  function cancelUnbackedSend() {
    const note = state.designNote;
    if (note === null || note.unbackedConfirm === undefined) return;
    state.designNote = { ...note, unbackedConfirm: undefined };
    host.render();
  }

  // dismissPendingDesignNoteAttempt honors the clicked action's scope: Delete
  // saved copy (`durable`) deletes from storage (failing visibly without
  // retiring if blocked); Discard local copy (`!durable`) drops only this
  // tab's memory copy and never deletes from storage even if access resumed.
  function dismissPendingDesignNoteAttempt(attempt: PendingDesignNoteAttempt) {
    const note = state.designNote;
    if (note === null || state.sendingDesignNote) return;
    const outcome = pendingStore.dismiss(note.key, attempt);
    const clearNotice = outcome.cleared && isPendingAttemptDismissNotice(note.error);
    state.designNote = {
      ...note, pendingAttempts: outcome.pendingAttempts,
      error: outcome.error !== null ? outcome.error : clearNotice ? null : note.error,
      errorHint: outcome.error !== null || clearNotice ? undefined : note.errorHint,
    };
    host.render();
  }

  // hasTabOnlyEmptyPendingRequest reports whether reloading this tab would lose
  // a tab-only unconfirmed proposal-refresh retry identity that carries no text.
  function hasTabOnlyEmptyPendingRequest(): boolean {
    return pendingStore.allUnstored().some((item) => item.words === "");
  }

  // hasTabOnlyDesignNoteRisk reports whether reloading or closing this tab
  // would lose unsaved draft words or an unconfirmed send not currently stored
  // in browser storage (kept distinct from copyable text).
  function hasTabOnlyDesignNoteRisk(): boolean {
    const note = state.designNote;
    if (note !== null && !isDesignNoteDraftSaved(note.key, note.words, note.initialWords)) return true;
    return pendingStore.allUnstored().length > 0;
  }

  // hasUnsentDesignNote reports whether native page-leave confirmation should
  // fire for unsent typed words or any tab-only design-note risk.
  function hasUnsentDesignNote(): boolean {
    const note = state.designNote;
    if (note !== null && note.words !== "" && note.words !== note.initialWords) return true;
    return hasTabOnlyDesignNoteRisk();
  }

  // A reload can lose unsaved words or any unconfirmed attempt not currently in storage.
  function designNoteTextAtRisk(): string {
    const parts: string[] = [];
    const note = state.designNote;
    if (note !== null && !isDesignNoteDraftSaved(note.key, note.words, note.initialWords)) {
      parts.push(note.words);
    }
    for (const attempt of pendingStore.allUnstored()) {
      if (attempt.words !== "" && !parts.includes(attempt.words)) parts.push(attempt.words);
    }
    return parts.join("\n\n");
  }

  // designNoteStorageChanged marks an open note conflicted when another tab
  // edits or clears its plaintext draft, refreshes live pending attempts, and
  // re-renders proposal-refresh recovery notices on cross-tab refresh keys.
  function designNoteStorageChanged(changedKey: string | null) {
    let shouldRender = false;
    const note = state.designNote;
    if (note !== null) {
      let next = note;
      if (changedKey === null || changedKey === note.key) {
        if (!isDesignNoteDraftSaved(note.key, note.words, note.initialWords) && note.saveProblem !== "changed") {
          next = { ...next, saveProblem: "changed" };
        }
      }
      if (isIdempotentDesignNote(note.context) &&
        (changedKey === null || changedKey.startsWith(pendingAttemptPrefix(host.draftScope, note.key)))) {
        const refreshed = pendingAttemptsFor(note.key, note.context);
        const prev = note.pendingAttempts ?? [];
        if (refreshed.length !== prev.length || refreshed.some((item, i) =>
          item.id !== prev[i]?.id || item.words !== prev[i]?.words || item.durable !== prev[i]?.durable)) {
          next = { ...next, pendingAttempts: refreshed };
        }
      }
      if (next !== note) {
        state.designNote = next;
        shouldRender = true;
      }
    }
    if (!shouldRender) {
      if (changedKey === null || isProposalRefreshAddressKey(host.draftScope, changedKey)) {
        shouldRender = true;
      } else {
        const pending = parsePendingAttemptKey(host.draftScope, changedKey);
        if (pending !== null && isProposalRefreshAddressKey(host.draftScope, pending.addressKey)) {
          shouldRender = true;
        }
      }
    }
    if (shouldRender) host.render();
  }

  // sameInFlightNote matches only the same open editor session and words so a
  // late reply can never dismiss or overwrite a newer note, even on the same key.
  function sameInFlightNote(current: DesignNoteDraft | null, sent: DesignNoteDraft, openSeq: number): boolean {
    return openSeq === noteOpenSeq && current !== null && current.key === sent.key && current.words === sent.words;
  }

  async function sendDesignNote(options?: { attempt?: PendingDesignNoteAttempt; allowUnbacked?: boolean }): Promise<string | undefined> {
    const note = state.designNote;
    if (note === null || !canSubmitDesignNote({
      operation: note.context.kind,
      words: options?.attempt?.words ?? note.words,
      saving: state.sendingDesignNote,
      available: host.canAct(),
      closeGuard: note.closeGuard,
      unbackedConfirm: note.unbackedConfirm,
      allowUnbacked: options?.allowUnbacked,
    })) return undefined;
    const context = note.context;
    if (context.kind === "correction" || context.kind === "proposal_refresh" ||
      (context.kind === "proposal_feedback" && context.mode === "request")) {
      return sendIdempotentDesignNote(note, context, options);
    }
    const openSeq = noteOpenSeq;
    const sendSeq = ++noteSendSeq;
    const sendingNote: DesignNoteDraft = { ...note, error: null, errorHint: undefined, closeGuard: undefined };
    state.designNote = sendingNote;
    state.sendingDesignNote = true;
    host.render();
    const reference = context.kind === "proposal_feedback" ? { reference: `Design in view: ${context.location}`, quotation: sendingNote.subject } : {
        reference: (context.position.kind === "document" ? "Design document: " : "Contract: ") + workspaceURL({
          kind: "change", id: sendingNote.changeID, proposal: { revision: context.revision, saved: true, design: context.position },
        }),
        quotation: sendingNote.subject,
      };
    const result = await host.request("send_team_message", {
      to: "guide",
      text: sendingNote.words,
      context: { type: "design_note", value: reference },
      attachments: [],
    });
    if (sendSeq === noteSendSeq) state.sendingDesignNote = false;
    if (result.ok) {
      if (openSeq === noteOpenSeq) clearSavedDesignNoteDraft(sendingNote.key, sendingNote.stored);
      if (sameInFlightNote(state.designNote, sendingNote, openSeq)) {
        noteOpenSeq++;
        state.designNote = null;
      }
      host.announceStatus("Question sent to the Architect.");
      if (context.kind === "proposal_feedback") {
        rememberProposalQuestion(host.draftScope, context.team, {
          changeID: sendingNote.changeID, revision: context.revision, target: context.target, location: context.location,
        }, result.result);
        host.agents.rememberAcceptedMessage(result.result);
        void host.refresh();
      } else host.agents.openChannel();
    } else if (state.designNote !== null && sameInFlightNote(state.designNote, sendingNote, openSeq)) {
      state.designNote = { ...state.designNote, error: result.message, errorHint: undefined };
    }
    host.render();
    return undefined;
  }

  // sendIdempotentDesignNote persists an independent per-attempt retry entry
  // before sending, deletes only that entry on definitive server resolution or
  // definitive refusal, and never overwrites or dismisses newer edits.
  async function sendIdempotentDesignNote(
    note: DesignNoteDraft,
    context: Extract<DesignNoteContext, { kind: "correction" | "proposal_refresh" }> | Extract<DesignNoteContext, { kind: "proposal_feedback"; mode: "request" }>,
    options?: { attempt?: PendingDesignNoteAttempt; allowUnbacked?: boolean },
  ): Promise<string | undefined> {
    const proposalTarget = context.kind === "proposal_feedback" ? designChangeSubject(context.target) : undefined;
    if (context.kind === "proposal_feedback" && proposalTarget === undefined) return undefined;

    const alreadyPending = pendingStore.pendingFor(note.key);
    const reserved = pendingStore.reserve(note.key, note.words, options, note.unbackedConfirm);
    if ("blocked" in reserved) {
      state.designNote = {
        ...note, pendingAttempts: reserved.liveAttempts, unbackedConfirm: reserved.blocked,
        error: null, errorHint: undefined, closePromptTick: ++notePromptSeq,
      };
      host.render();
      return undefined;
    }
    const { attempt } = reserved;

    const openSeq = noteOpenSeq;
    const sendSeq = ++noteSendSeq;
    const retryingOtherText = attempt.words !== note.words;
    state.sendingAttemptID = alreadyPending.some((item) => item.id === attempt.id) ? null : attempt.id;
    const sendingNote: DesignNoteDraft = {
      ...note, error: null, errorHint: undefined, closeGuard: undefined, unbackedConfirm: undefined,
      pendingAttempts: pendingAttemptsFor(note.key, context),
    };
    state.designNote = sendingNote;
    state.sendingDesignNote = true;
    host.render();

    let savedID: string | undefined;
    if (context.kind === "correction") {
      const result = await host.request("submit_brief_correction", {
        change_id: sendingNote.changeID, outcomes_revision: context.version.revision,
        subject: briefCorrectionSubject(context.target), text: attempt.words,
        idempotency_key: attempt.id, replaces: context.replaces,
      });
      if (result.ok) {
        finishSend(sendSeq);
        const removed = pendingStore.settle(sendingNote.key, attempt);
        const legacyRetry = clearLegacyRetrySlot(sendingNote.legacyRetry);
        const outcome = describeBriefCorrectionReply(result.result.disposition, context.replaces !== undefined);
        applySettledOutcome(sendingNote, context, attempt, outcome, retryingOtherText, removed, legacyRetry, openSeq);
        host.announceStatus(retryingOtherText ? `Earlier correction: ${outcome.announcement}` : outcome.announcement);
        if (await host.refresh() && outcome.active) savedID = result.result.correction_id;
      } else {
        finishSend(sendSeq);
        applyFailedOutcome(sendingNote, context, attempt, result, "saved corrections", openSeq);
        if (result.status === 409) await host.refresh();
      }
    } else if (context.kind === "proposal_refresh") {
      const result = await host.request("request_proposal_refresh", {
        change_id: sendingNote.changeID, request_revision: context.revision,
        source: context.source, instructions: attempt.words, idempotency_key: attempt.id,
      });
      finishSend(sendSeq);
      if (result.ok) {
        const removed = pendingStore.settle(sendingNote.key, attempt);
        const outcome = describeDesignUpdateReply(result.result);
        applySettledOutcome(sendingNote, context, attempt, outcome, retryingOtherText, removed, undefined, openSeq);
        host.announceStatus(retryingOtherText ? `Earlier request: ${outcome.announcement}` : outcome.announcement);
        await host.refresh();
      } else {
        applyFailedOutcome(sendingNote, context, attempt, result, "History", openSeq);
        if (result.status === 409 || result.status === 422) await host.refresh();
      }
    } else {
      const subject: ProposalFeedbackSubject = { changeID: note.changeID, revision: context.revision, target: context.target };
      const result = await host.request("submit_design_change_request", {
        change_id: subject.changeID, request_revision: subject.revision,
        subject: proposalTarget!, text: attempt.words, idempotency_key: attempt.id,
      });
      finishSend(sendSeq);
      if (result.ok) {
        const removed = pendingStore.settle(sendingNote.key, attempt);
        const legacyRetry = clearLegacyRetrySlot(sendingNote.legacyRetry);
        const outcome = describeDesignUpdateReply(result.result);
        applySettledOutcome(sendingNote, context, attempt, outcome, retryingOtherText, removed, legacyRetry, openSeq);
        if (outcome.active) state.sentProposalRequest = { subject, updateID: result.result.update_id };
        host.announceStatus(retryingOtherText ? `Earlier request: ${outcome.announcement}` : outcome.announcement);
        await host.refresh();
      } else {
        applyFailedOutcome(sendingNote, context, attempt, result, "History", openSeq);
        if (result.status === 409) await host.refresh();
      }
    }
    host.render();
    return savedID;
  }

  // requestProposalRefresh routes the project-only one-click action through the
  // same pending-request store, send lock, and DesignUpdate outcome mapper as
  // editable proposal refreshes without disturbing an unrelated open DesignNote.
  async function requestProposalRefresh(
    changeID: string,
    revision: string,
    source: ProposalSource,
    options?: { attempt?: PendingDesignNoteAttempt; allowUnbacked?: boolean },
  ) {
    if (state.sendingDesignNote || !host.canAct()) return;
    const key = proposalRefreshDraftKey(host.draftScope, changeID, revision, source);
    const currentNotice = state.proposalRefreshNotice?.key === key ? state.proposalRefreshNotice : null;
    if (currentNotice?.unbackedConfirm !== undefined && !options?.allowUnbacked && options?.attempt === undefined) return;
    const alreadyPending = pendingStore.pendingFor(key);
    const reserved = pendingStore.reserve(key, "", options, currentNotice?.unbackedConfirm);
    if ("blocked" in reserved) {
      state.proposalRefreshNotice = {
        key, error: null, unbackedConfirm: { id: reserved.blocked.id, words: "" }, promptTick: ++notePromptSeq,
      };
      host.render();
      return;
    }
    const { attempt } = reserved;
    const sendSeq = ++noteSendSeq;
    state.proposalRefreshNotice = { key, error: null };
    state.sendingAttemptID = alreadyPending.some((item) => item.id === attempt.id) ? null : attempt.id;
    state.sendingDesignNote = true;
    host.render();
    const result = await host.request("request_proposal_refresh", {
      change_id: changeID, request_revision: revision, source,
      instructions: attempt.words, idempotency_key: attempt.id,
    });
    finishSend(sendSeq);
    if (result.ok) {
      pendingStore.settle(key, attempt);
      const outcome = describeDesignUpdateReply(result.result);
      state.proposalRefreshNotice = outcome.inlineError === null
        ? null : { key, error: outcome.inlineError, errorHint: outcome.errorHint };
      host.announceStatus(outcome.announcement);
      await host.refresh();
    } else {
      const unconfirmed = replyUnconfirmed(result);
      if (!unconfirmed) pendingStore.settle(key, attempt);
      const unstored = !isPendingDesignNoteAttemptStored(host.draftScope, key, attempt.id);
      const errorHint = unconfirmed && unstored
        ? "Keep this tab open to retry without creating a duplicate, or check History before sending from another tab."
        : undefined;
      state.proposalRefreshNotice = result.kind === "session" ? null : { key, error: result.message, errorHint };
      if (result.status === 409 || result.status === 422) await host.refresh();
    }
    host.render();
  }

  function pendingProposalRefreshAttempts(changeID: string, revision: string, source: ProposalSource): PendingDesignNoteAttempt[] {
    const attempts = pendingStore.pendingFor(proposalRefreshDraftKey(host.draftScope, changeID, revision, source));
    return state.sendingAttemptID === null ? attempts : attempts.filter((item) => item.id !== state.sendingAttemptID);
  }

  function dismissProposalRefreshAttempt(changeID: string, revision: string, source: ProposalSource, attempt: PendingDesignNoteAttempt) {
    if (state.sendingDesignNote) return;
    const key = proposalRefreshDraftKey(host.draftScope, changeID, revision, source);
    const outcome = pendingStore.dismiss(key, attempt);
    state.proposalRefreshNotice = outcome.error === null ? null : { key, error: outcome.error };
    host.render();
  }

  function cancelUnbackedProposalRefresh() {
    if (state.proposalRefreshNotice?.unbackedConfirm === undefined) return;
    state.proposalRefreshNotice = null;
    host.render();
  }

  function applySettledOutcome(
    sendingNote: DesignNoteDraft,
    context: DesignNoteContext,
    attempt: PendingDesignNoteAttempt,
    outcome: SettledNoteReply,
    retryingOtherText: boolean,
    removed: boolean,
    legacyRetry: DesignNoteDraft["legacyRetry"],
    openSeq: number,
  ) {
    const remaining = pendingAttemptsFor(sendingNote.key, context);
    const current = state.designNote;
    if (current === null || !sameInFlightNote(current, sendingNote, openSeq)) {
      // A newer note opened or edits changed mid-flight: never dismiss or clear it,
      // and refresh pendingAttempts if the open note shares this address.
      if (current !== null && current.key === sendingNote.key) {
        state.designNote = { ...current, pendingAttempts: remaining, legacyRetry };
      }
      return;
    }
    const preserveCurrentDraft = retryingOtherText || attempt.words !== current.words;
    if (!preserveCurrentDraft && outcome.clearDraft) {
      clearSavedDesignNoteDraft(sendingNote.key, sendingNote.stored);
    }
    if (preserveCurrentDraft) {
      // Never overwrite or dismiss the person's current edits when retrying a different original attempt.
      state.designNote = {
        ...current, pendingAttempts: remaining, legacyRetry,
        error: outcome.clearDraft ? null : outcome.inlineError,
        errorHint: undefined,
      };
      return;
    }
    if (outcome.clearDraft) {
      if (remaining.length === 0) {
        noteOpenSeq++;
        state.designNote = null;
      } else {
        // Re-read the plaintext draft so another tab's newer wording stays visible alongside remaining attempts.
        const reloaded = openDesignNoteDraft(sendingNote.key, "", legacyRetry?.key);
        state.designNote = {
          ...current, words: reloaded.words, stored: reloaded.stored, pendingAttempts: remaining, legacyRetry,
          saveProblem: reloaded.saveProblem, error: null, errorHint: undefined,
        };
      }
      return;
    }
    const unsaved = !isDesignNoteDraftSaved(sendingNote.key, sendingNote.words, sendingNote.initialWords);
    state.designNote = {
      ...current, pendingAttempts: remaining, legacyRetry,
      saveProblem: !removed ? "storage" : current.saveProblem ?? (unsaved ? "changed" : undefined),
      error: outcome.inlineError, errorHint: outcome.errorHint,
    };
  }

  function applyFailedOutcome(
    sendingNote: DesignNoteDraft,
    context: DesignNoteContext,
    attempt: PendingDesignNoteAttempt,
    result: Extract<Awaited<ReturnType<WorkspaceRequest>>, { ok: false }>,
    whereToCheck: string,
    openSeq: number,
  ) {
    const unconfirmed = replyUnconfirmed(result);
    if (!unconfirmed) pendingStore.settle(sendingNote.key, attempt);
    const remaining = pendingAttemptsFor(sendingNote.key, context);
    const current = state.designNote;
    if (current === null || !sameInFlightNote(current, sendingNote, openSeq)) {
      if (current !== null && current.key === sendingNote.key) {
        state.designNote = { ...current, pendingAttempts: remaining };
      }
      return;
    }
    const unstored = !isPendingDesignNoteAttemptStored(host.draftScope, sendingNote.key, attempt.id);
    const errorHint = unconfirmed && unstored
      ? `Keep this tab open to retry without creating a duplicate, or check ${whereToCheck} before sending from another tab.`
      : undefined;
    state.designNote = { ...current, pendingAttempts: remaining, error: result.message, errorHint };
  }

  function showDesignUpdates(
    changeID: string,
    updateID?: string,
    options?: { returnTo?: string; opener?: HTMLElement },
  ) {
    state.openDesignUpdates = { changeID, updateID, returnTo: options?.returnTo, opener: options?.opener };
    state.designUpdateError = null;
    host.render();
  }

  // toggleDesignUpdates opens the history pane, or closes it when the
  // same change's pane is already open from the History button.
  function toggleDesignUpdates(changeID: string) {
    state.openDesignUpdates = state.openDesignUpdates?.changeID === changeID ? null : { changeID };
    state.designUpdateError = null;
    host.render();
  }

  async function changeDesignUpdate<K extends "cancel_design_update" | "resolve_design_update" | "undo_design_update" | "restore_design_revision">(
    operation: K,
    payload: Operations[K]["request"],
    retryKey?: string,
  ) {
    if (state.designUpdatePending || !host.canAct()) return;
    state.designUpdatePending = true;
    state.designUpdateError = null;
    host.render();
    const outcome = await host.request(operation, payload);
    state.designUpdatePending = false;
    if (outcome.ok) {
      if (retryKey !== undefined) saveStoredValue(retryKey, null);
      await host.refresh();
    } else {
      if ((operation === "cancel_design_update" || operation === "resolve_design_update") && outcome.status === 409) {
        await host.refresh();
      }
      state.designUpdateError = outcome.message;
    }
    host.render();
  }

  function requestDesignAction(changeID: string, revision: string, action: "undo" | "restore", target: string) {
    const retryKey = draftKey(host.draftScope, "design-action:") + JSON.stringify([changeID, revision, action, target]);
    const idempotencyKey = storedValue(retryKey) ?? crypto.randomUUID();
    saveStoredValue(retryKey, idempotencyKey);
    if (action === "undo") {
      void changeDesignUpdate("undo_design_update", { change_id: changeID, update_id: target, idempotency_key: idempotencyKey }, retryKey);
    } else {
      void changeDesignUpdate("restore_design_revision", {
        change_id: changeID, base_revision: revision, target_revision: target, idempotency_key: idempotencyKey,
      }, retryKey);
    }
  }

  async function copyEditablePath(changeID: string, revision: string, file: string, opener: HTMLButtonElement) {
    const opening = { changeID, file, opener };
    const source = window.location.href;
    const previousFocus = document.activeElement;
    state.editablePath = opening;
    host.render();
    const outcome = await host.request("open_design_document", { change_id: changeID, request_revision: revision, path: file });
    if (state.editablePath !== opening) return;
    const copied = outcome.ok && opener.isConnected && window.location.href === source &&
      await writeClipboardText(outcome.result.editable_path);
    if (state.editablePath !== opening) return;
    if (!opener.isConnected || window.location.href !== source) state.editablePath = null;
    else if (!outcome.ok) state.editablePath = { ...opening, error: outcome.message };
    else if (copied) {
      state.editablePath = null;
      host.announceStatus("Editable path copied.");
    } else if (canFocusCopyRecovery(opener, previousFocus)) {
      state.editablePath = { ...opening, path: outcome.result.editable_path };
    } else {
      state.editablePath = { ...opening, error: "Couldn't copy the file path. Choose Copy path to try again." };
    }
    host.render();
  }

  function diagramLayoutStorageChanged(key: string | null) {
    if (layouts.storageChanged(key, state.layoutSave)) host.render();
  }

  // followCommit takes the commit Current design now shows. A failed save is
  // explained only until the project moves on: on its return, the reason is
  // gone. A draft that conflicts with the saved layout still shows that itself.
  function followCommit(commit: string | undefined) {
    if (commit === undefined || commit === state.layoutCommits.at(-1)) return;
    if (state.layoutCommits.length > 0) state.layoutRefusals = [];
    state.layoutCommits = [...state.layoutCommits.filter((shown) => shown !== commit), commit];
  }

  // clearLayoutRefusals drops what the page says about failed saves of a
  // diagram, except the conflicts when the person still needs them.
  function clearLayoutRefusals(diagram: ArrangedDiagram, keepConflicts: boolean) {
    state.layoutRefusals = state.layoutRefusals.filter((refused) =>
      !sameDiagram(refused.diagram, diagram) || (keepConflicts && refused.conflict));
  }

  // refuseLayout adds the newest reason. The same reason moves to the front.
  function refuseLayout(diagram: ArrangedDiagram, message: string, conflict: boolean) {
    refusedSaves += 1;
    state.layoutRefusals = [
      { diagram, message, attempt: refusedSaves, earlier: false, conflict },
      ...state.layoutRefusals.filter((refused) => !sameDiagram(refused.diagram, diagram) || refused.message !== message)
        .map((refused) => sameDiagram(refused.diagram, diagram) ? { ...refused, earlier: true } : refused),
    ];
  }

  function changeDiagramLayout(drawn: DrawnArrangement, baseDigest: string, layout: string) {
    layouts.change(drawn, baseDigest, layout);
    clearLayoutRefusals(drawn.diagram, true);
    host.render();
  }

  function chooseDiagramLayout(diagram: ArrangedDiagram, draft: DiagramLayoutDraft | null): number {
    const edit = layouts.choose(diagram, draft);
    host.render();
    return edit;
  }

  function discardDiagramLayout(drawn: DrawnArrangement) {
    layouts.drop(drawn);
    clearLayoutRefusals(drawn.diagram, layouts.unsaved(drawn.diagram).length > 0);
    host.render();
  }

  // finishMatchedLayout ends an arrangement that is already the saved layout,
  // as after a save whose answer was lost, or one that could not put another
  // program's version back. A conflict the person may not have read stays.
  function finishMatchedLayout(drawn: DrawnArrangement) {
    layouts.drop(drawn);
    clearLayoutRefusals(drawn.diagram, true);
    host.announceStatus("The saved layout already matches your arrangement.");
    host.render();
  }

  // saveDiagramLayout sends the arrangement the person was looking at.
  async function saveDiagramLayout(drawn: DrawnArrangement, layoutDigest: string) {
    if (state.layoutSave !== null || !host.canAct()) return;
    const draft = layouts.current(drawn);
    if (draft === null) return;
    const { diagram } = drawn;
    const entries = layouts.entriesOf(draft);
    state.layoutSave = drawn;
    state.layoutRefusals = state.layoutRefusals.filter(({ conflict }) => conflict);
    host.render();
    const saved = await host.request("save_current_design_layout", {
      head_commit: diagram.commit,
      layout_digest: layoutDigest,
      view_key: diagram.viewKey,
      view_layout_json: draft.layout,
    });
    if (saved.ok) {
      clearLayoutRefusals(diagram, false);
      // The arrangement on screen now starts from the saved one, also after a
      // move made during the save or while the page reads the design again.
      layouts.rebase(drawn, draft, entries, saved.result.view_layout_digest);
      if (state.layoutSave === drawn) {
        host.announceStatus("Saved diagram/layout.json.");
        await host.refreshDesign();
      }
      if (layouts.current(drawn)?.layout === draft.layout) layouts.drop(drawn);
      if (state.layoutSave === drawn) state.layoutSave = null;
      host.render();
      return;
    }
    if (saved.body?.name === "conflict") {
      await host.refreshDesign();
      refuseLayout(diagram, saved.message, true);
    } else if (state.layoutSave === drawn && saved.kind !== "session" && saved.kind !== "aborted") {
      refuseLayout(diagram, saved.message, false);
    }
    if (state.layoutSave === drawn) state.layoutSave = null;
    host.render();
  }

  // diagramLayoutElsewhere tells a person whose unsaved arrangement of this
  // diagram stayed on a commit the project left while the page was open how to
  // get back to it. It says nothing once that arrangement is saved or dropped.
  function diagramLayoutElsewhere({ commit, viewKey }: ArrangedDiagram): string | null {
    const unsaved = (left: string) => layouts.unsaved({ commit: left, viewKey });
    const left = state.layoutCommits.filter((shown) => shown !== commit && unsaved(shown).length > 0).at(-1);
    if (left === undefined) return null;
    const kept = unsaved(left).some(layouts.isTabOnly)
      ? "Your changes are kept only in this tab, until you reload or close it."
      : "Your changes are kept in this browser.";
    return `The project moved to another commit. Check out ${left.slice(0, 7)} to continue arranging. ${kept}`;
  }

  const diagramLayoutEditor: DiagramLayoutEditor = {
    read: layouts.read,
    tabOnly: layouts.isTabOnly,
    onChange: changeDiagramLayout,
    onChoose: chooseDiagramLayout,
    onSave: (drawn, layoutDigest) => { void saveDiagramLayout(drawn, layoutDigest); },
    onDiscard: discardDiagramLayout,
    onMatched: finishMatchedLayout,
    saving: () => state.layoutSave?.diagram ?? null,
    refusals: (diagram) => state.layoutRefusals.filter((refused) => sameDiagram(refused.diagram, diagram)),
    notice: diagramLayoutElsewhere,
  };

  function openSupport() {
    state.supportOpen = true;
    void readSupport(false);
  }

  async function readSupport(refreshOperations: boolean) {
    if (state.supportRefreshing) return;
    state.supportRefreshing = true;
    state.supportRefreshed = false;
    state.supportError = null;
    host.render();
    const [recent, workspaceRefreshed] = await Promise.all([
      host.request("list_traces", { status: "all", limit: 20 }),
      refreshOperations ? host.refresh() : null,
    ]);
    if (recent.ok) state.traces = recent.result.spans;
    state.supportError = !recent.ok ? recent.message : workspaceRefreshed === false ? host.readError() : null;
    state.supportRefreshed = recent.ok && workspaceRefreshed === true;
    state.supportRefreshing = false;
    host.render();
  }

  return {
    state, resetSession, clearLayoutSession, refresh: host.refresh,
    trialDraftFor, setTrialDraft, refreshLiveTrial, updateLiveTrial,
    openDesignNote, draftDesignNote, closeDesignNote, commitDesignNoteSwitch, stopDesignNoteSwitch,
    cancelUnbackedSend, dismissPendingDesignNoteAttempt,
    requestProposalRefresh, pendingProposalRefreshAttempts, dismissProposalRefreshAttempt, cancelUnbackedProposalRefresh,
    hasUnsentDesignNote, hasTabOnlyEmptyPendingRequest, designNoteTextAtRisk, designNoteStorageChanged, sendDesignNote,
    showDesignUpdates, toggleDesignUpdates, changeDesignUpdate,
    requestDesignAction, copyEditablePath,
    diagramLayoutStorageChanged, followCommit, hasTabOnlyDiagramDraft: layouts.hasTabOnly, diagramLayoutEditor,
    openSupport, readSupport,
  };
}

export type CompanionController = ReturnType<typeof createCompanionController>;
