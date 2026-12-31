// Companion dialogs and drawers controller: inline Live Trial reads/actions,
// Design Notes/Updates, Editable Path, Support & Reference.
import type {
  BriefCorrection, DesignUpdate, LiveTargetStatus, ModelConnection, Operations, TraceSpan,
} from "./types";
import type { LiveTrialDraft, TrialModelDraft } from "./features/verdict/live-trial-panel";
import { draftKey, saveStoredValue, storedValue } from "./browser-storage";
import { briefCorrectionSubject, correctionDraftKey } from "./domain/corrections";
import {
  beginDesignNoteSubmission, clearSavedDesignNote, designNoteStorageKey, editDesignNoteEntry,
  isDesignNoteSavedInStorage, legacyPublishedRetryKey, openDesignNoteEntry, settleDesignNoteSubmission,
} from "./domain/design-note-storage";
import {
  sameDiagram, type ArrangedDiagram, type DiagramLayoutDraft, type DiagramLayoutEditor, type DrawnArrangement,
  type LayoutRefusal,
} from "./domain/diagram-layout-draft";
import { keepDiagramLayouts } from "./domain/diagram-layout-storage";
import { designChangeSubject, proposalQuestionDraftKey, rememberProposalQuestion, type ProposalFeedbackSubject } from "./domain/proposal-feedback";
import { workspaceURL, type DesignPosition } from "./domain/journey";
import type { DesignNoteContext, DesignNoteDraft, WorkspaceRequest } from "./workspace-route";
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
  agents: Pick<AgentsController, "openChannel" | "rememberAcceptedMessage">;
}

interface SettledNoteReply {
  // active is true while the server holds an active correction or update from this submission.
  active: boolean;
  // clearDraft is true when the submitted words were queued or already addressed;
  // withdrawn, replaced, and not-applied replays keep unsent words so the person
  // can send a new request explicitly or edit them first.
  clearDraft: boolean;
  announcement: string;
  inlineError: string | null;
  errorHint?: string;
}

// describeChangeRequestReply maps the actual DesignUpdate status returned by
// submit_design_change_request to truthful UI state so a terminal replay never
// announces new work or drops unsent words.
function describeChangeRequestReply(status: DesignUpdate["status"]): SettledNoteReply {
  switch (status.state) {
    case "pending":
    case "applying":
      return { active: true, clearDraft: true, announcement: "Change request sent to the Architect.", inlineError: null };
    case "needs_attention":
      return { active: true, clearDraft: true, announcement: "Your change request needs attention in History.", inlineError: null };
    case "applied":
      return { active: false, clearDraft: true, announcement: "This earlier change request was already included in a newer proposal.", inlineError: null };
    case "cancelled": {
      const statusText = "That earlier request was withdrawn in History.";
      const hint = "Choose Send change request again to send a new request.";
      return { active: false, clearDraft: false, announcement: `${statusText} ${hint}`, inlineError: statusText, errorHint: hint };
    }
    case "not_applied": {
      const statusText = "That earlier request was closed without being applied in History.";
      const hint = "Choose Send change request again to send a new request.";
      return { active: false, clearDraft: false, announcement: `${statusText} ${hint}`, inlineError: statusText, errorHint: hint };
    }
  }
}

// describeBriefCorrectionReply maps the actual BriefCorrection disposition
// returned by submit_brief_correction so replaying a withdrawn or replaced
// correction keeps unsent words and requires an explicit new save.
function describeBriefCorrectionReply(disposition: BriefCorrection["disposition"], replacing: boolean): SettledNoteReply {
  const retryAction = replacing ? "Save replacement" : "Save correction";
  switch (disposition.type) {
    case "pending":
    case "clarification_requested":
      return { active: true, clearDraft: true, announcement: "Correction saved.", inlineError: null };
    case "already_covered":
    case "reworded":
    case "outcome_removed":
      return { active: false, clearDraft: true, announcement: "This earlier correction was already addressed.", inlineError: null };
    case "withdrawn": {
      const statusText = "That earlier correction was withdrawn.";
      const hint = `Choose ${retryAction} again to send a new correction.`;
      return { active: false, clearDraft: false, announcement: `${statusText} ${hint}`, inlineError: statusText, errorHint: hint };
    }
    case "replaced": {
      const statusText = "That earlier correction was replaced.";
      const hint = `Choose ${retryAction} again to send a new correction.`;
      return { active: false, clearDraft: false, announcement: `${statusText} ${hint}`, inlineError: statusText, errorHint: hint };
    }
  }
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
    openDesignUpdates: null as { changeID: string; updateID?: string } | null,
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

  // clearLayoutSession forgets a save whose answer can no longer arrive. The
  // arrangements stay, with the conflicts that can name another version.
  function clearLayoutSession() {
    state.layoutSave = null;
    state.layoutRefusals = state.layoutRefusals.filter(({ conflict }) => conflict);
    state.layoutCommits = [];
  }

  function resetSession(returnToUpdate?: { changeID: string; updateID: string }) {
    state.editablePath = null;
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

  // openDesignNote opens the note editor for one subject without writing to
  // browser storage. A v2 stored draft wins; otherwise a published legacy
  // plaintext draft or initialWords starts the editor.
  function openDesignNote(changeID: string, subject: string, context: DesignNoteContext, initialWords = "") {
    let legacyKey: string;
    switch (context.kind) {
      case "correction":
        legacyKey = correctionDraftKey(host.draftScope, changeID, context.version, context.target);
        if (context.replaces !== undefined) legacyKey += ":" + JSON.stringify(context.replaces);
        break;
      case "proposal_feedback":
        legacyKey = context.mode === "ask"
          ? proposalQuestionDraftKey(host.draftScope, { changeID, revision: context.revision, target: context.target, location: context.location })
          : correctionDraftKey(host.draftScope, changeID, { kind: "proposal", revision: context.revision }, context.target);
        break;
      case "inspection": {
        // Preserve the existing draft key when the sent reference gains a saved version, section, or type.
        const { position } = context;
        const design: DesignPosition = position.kind === "document" ? { kind: "document", file: position.file } :
          { kind: "contracts", serviceKey: position.serviceKey, exposure: position.exposure };
        const location = workspaceURL({ kind: "change", id: changeID, proposal: {
          revision: context.revision, saved: context.saved, design,
        } });
        legacyKey = draftKey(host.draftScope, "design-note:") + location + ":" +
          (position.kind === "document" ? subject.trim() : subject);
        break;
      }
    }
    const key = designNoteStorageKey(host.draftScope, legacyKey);
    const legacyRetryKey = legacyPublishedRetryKey(host.draftScope, context, legacyKey);
    const opened = openDesignNoteEntry(host.draftScope, key, initialWords, legacyKey, legacyRetryKey);
    state.designNote = {
      key, changeID, subject, words: opened.words, error: null, context,
      submission: opened.submission, retiredSubmission: opened.retiredSubmission, stored: opened.stored,
      legacy: opened.legacy, legacyRetry: opened.legacyRetry, saveProblem: opened.saveProblem,
    };
    host.render();
  }

  function draftDesignNote(words: string) {
    const note = state.designNote;
    if (note === null) return;
    const updated = editDesignNoteEntry(host.draftScope, note.key, note.words, words, note);
    const edited = words !== note.words;
    state.designNote = {
      ...note, ...updated, words, closingUnsaved: false,
      error: edited ? null : note.error,
      errorHint: edited ? undefined : note.errorHint,
    };
    host.render();
  }

  // closeDesignNote closes immediately when visible words are empty or saved in
  // browser storage. Otherwise the first close opens the inline copy-or-close guard.
  function closeDesignNote(action?: "confirm" | "keep") {
    const note = state.designNote;
    if (note === null) return;
    if (action === "keep") {
      state.designNote = { ...note, closingUnsaved: false };
      host.render();
      return;
    }
    if (action !== "confirm" && !isDesignNoteSavedInStorage(host.draftScope, note.key, note.words, note.legacy)) {
      state.designNote = { ...note, closingUnsaved: true };
      host.render();
      return;
    }
    state.designNote = null;
    host.render();
  }

  // A reload can reopen the note's words only from its own design address.
  function designNoteTextAtRisk(): string {
    const note = state.designNote;
    return note === null || isDesignNoteSavedInStorage(host.draftScope, note.key, note.words, note.legacy) ? "" : note.words;
  }

  // designNoteStorageChanged marks an open note conflicted when another tab
  // changes or clears its slot so the person sees the notice immediately.
  function designNoteStorageChanged(key: string | null) {
    const note = state.designNote;
    if (note === null) return;
    if (key !== null && key !== note.key && key !== note.legacy?.key) return;
    if (note.words !== "" && !isDesignNoteSavedInStorage(host.draftScope, note.key, note.words, note.legacy)) {
      if (note.saveProblem !== "changed") {
        state.designNote = { ...note, saveProblem: "changed" };
        host.render();
      }
    }
  }

  // sameInFlightNote matches the active editor even if a background storage
  // event updated saveProblem while sending, while returning false if the
  // person edited text or opened another note.
  function sameInFlightNote(current: DesignNoteDraft | null, sent: DesignNoteDraft): current is DesignNoteDraft {
    return current !== null && current.key === sent.key &&
      current.words === sent.words && current.submission === sent.submission;
  }

  async function sendDesignNote() {
    const note = state.designNote;
    if (note === null || note.words.trim() === "" || state.sendingDesignNote || !host.canAct()) return;
    const context = note.context;
    if (context.kind === "correction") {
      return saveBriefCorrection(note, context);
    }
    if (context.kind === "proposal_feedback" && context.mode === "request") {
      await sendProposalRequest(note, { changeID: note.changeID, revision: context.revision, target: context.target });
      return;
    }
    const sendingNote: DesignNoteDraft = { ...note, error: null, errorHint: undefined, closingUnsaved: false };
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
    state.sendingDesignNote = false;
    if (result.ok) {
      clearSavedDesignNote(host.draftScope, sendingNote.key, sendingNote.stored, sendingNote.legacy);
      if (sameInFlightNote(state.designNote, sendingNote)) state.designNote = null;
      host.announceStatus("Question sent to the Architect.");
      if (context.kind === "proposal_feedback") {
        rememberProposalQuestion(host.draftScope, context.team, {
          changeID: sendingNote.changeID, revision: context.revision, target: context.target, location: context.location,
        }, result.result);
        host.agents.rememberAcceptedMessage(result.result);
        void host.refresh();
      } else host.agents.openChannel();
    } else if (sameInFlightNote(state.designNote, sendingNote)) {
      state.designNote = { ...state.designNote, error: result.message, errorHint: undefined };
    }
    host.render();
  }

  // saveBriefCorrection keeps the exact text and submission ID until Highbay confirms the saved correction.
  async function saveBriefCorrection(note: DesignNoteDraft, context: Extract<DesignNoteContext, { kind: "correction" }>) {
    const started = beginDesignNoteSubmission(host.draftScope, note.key, note.words, note);
    const sendingNote: DesignNoteDraft = { ...note, ...started.next, error: null, errorHint: undefined, closingUnsaved: false };
    state.designNote = sendingNote;
    state.sendingDesignNote = true;
    host.render();
    const result = await host.request("submit_brief_correction", {
      change_id: sendingNote.changeID, outcomes_revision: context.version.revision, subject: briefCorrectionSubject(context.target),
      text: sendingNote.words, idempotency_key: started.idempotencyKey, replaces: context.replaces,
    });
    state.sendingDesignNote = false;
    let savedID: string | undefined;
    if (result.ok) {
      const outcome = describeBriefCorrectionReply(result.result.disposition, context.replaces !== undefined);
      const settled = settleDesignNoteSubmission(
        host.draftScope, sendingNote.key, sendingNote.words, started.submittedStored, outcome.clearDraft,
        sendingNote.legacy, sendingNote.legacyRetry,
      );
      if (sameInFlightNote(state.designNote, sendingNote)) {
        const unsaved = !outcome.clearDraft && sendingNote.words !== "" &&
          !isDesignNoteSavedInStorage(host.draftScope, sendingNote.key, sendingNote.words, settled.legacy);
        state.designNote = outcome.clearDraft ? null : {
          ...state.designNote, submission: undefined,
          retiredSubmission: settled.writeFailed ? started.idempotencyKey : state.designNote.retiredSubmission,
          stored: settled.stored !== undefined ? settled.stored : state.designNote.stored,
          legacy: settled.legacy, legacyRetry: settled.legacyRetry,
          saveProblem: settled.writeFailed ? "storage" : state.designNote.saveProblem ?? (unsaved ? "changed" : undefined),
          error: outcome.inlineError, errorHint: outcome.errorHint,
        };
      }
      host.announceStatus(outcome.announcement);
      if (await host.refresh() && outcome.active) savedID = result.result.correction_id;
    } else {
      if (sameInFlightNote(state.designNote, sendingNote)) state.designNote = { ...state.designNote, error: result.message, errorHint: undefined };
      if (result.status === 409) await host.refresh();
    }
    host.render();
    return savedID;
  }

  // sendProposalRequest keeps one submission ID tied to the exact subject and
  // words until the project server returns a confirmed response.
  async function sendProposalRequest(note: DesignNoteDraft, subject: ProposalFeedbackSubject) {
    const target = designChangeSubject(subject.target);
    if (target === undefined) return;
    const started = beginDesignNoteSubmission(host.draftScope, note.key, note.words, note);
    const sendingNote: DesignNoteDraft = { ...note, ...started.next, error: null, errorHint: undefined, closingUnsaved: false };
    state.designNote = sendingNote;
    state.sendingDesignNote = true;
    host.render();
    const result = await host.request("submit_design_change_request", {
      change_id: subject.changeID, request_revision: subject.revision, subject: target,
      text: sendingNote.words, idempotency_key: started.idempotencyKey,
    });
    state.sendingDesignNote = false;
    if (result.ok) {
      const outcome = describeChangeRequestReply(result.result.status);
      const settled = settleDesignNoteSubmission(
        host.draftScope, sendingNote.key, sendingNote.words, started.submittedStored, outcome.clearDraft,
        sendingNote.legacy, sendingNote.legacyRetry,
      );
      if (sameInFlightNote(state.designNote, sendingNote)) {
        const unsaved = !outcome.clearDraft && sendingNote.words !== "" &&
          !isDesignNoteSavedInStorage(host.draftScope, sendingNote.key, sendingNote.words, settled.legacy);
        state.designNote = outcome.clearDraft ? null : {
          ...state.designNote, submission: undefined,
          retiredSubmission: settled.writeFailed ? started.idempotencyKey : state.designNote.retiredSubmission,
          stored: settled.stored !== undefined ? settled.stored : state.designNote.stored,
          legacy: settled.legacy, legacyRetry: settled.legacyRetry,
          saveProblem: settled.writeFailed ? "storage" : state.designNote.saveProblem ?? (unsaved ? "changed" : undefined),
          error: outcome.inlineError, errorHint: outcome.errorHint,
        };
      }
      if (outcome.active) state.sentProposalRequest = { subject, updateID: result.result.update_id };
      host.announceStatus(outcome.announcement);
      await host.refresh();
    } else {
      if (sameInFlightNote(state.designNote, sendingNote)) state.designNote = { ...state.designNote, error: result.message, errorHint: undefined };
      if (result.status === 409) await host.refresh();
    }
    host.render();
  }

  function showDesignUpdates(changeID: string, updateID?: string) {
    state.openDesignUpdates = { changeID, updateID };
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
      if (operation === "cancel_design_update" && outcome.status === 409) await host.refresh();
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
    state,
    resetSession,
    clearLayoutSession,
    trialDraftFor,
    setTrialDraft,
    refreshLiveTrial,
    updateLiveTrial,
    openDesignNote,
    draftDesignNote,
    closeDesignNote,
    designNoteTextAtRisk,
    designNoteStorageChanged,
    sendDesignNote,
    showDesignUpdates,
    toggleDesignUpdates,
    changeDesignUpdate,
    requestDesignAction,
    copyEditablePath,
    diagramLayoutStorageChanged,
    followCommit,
    hasTabOnlyDiagramDraft: layouts.hasTabOnly,
    diagramLayoutEditor,
    openSupport,
    readSupport,
  };
}

export type CompanionController = ReturnType<typeof createCompanionController>;
