// Companion dialogs and drawers controller: inline Live Trial reads/actions,
// Design Notes/Updates, Editable Path, Support & Reference.
import type {
  LiveTargetStatus, ModelConnection, Operations, TraceSpan,
} from "./types";
import type { LiveTrialDraft, TrialModelDraft } from "./features/verdict/live-trial-panel";
import { draftKey, saveStoredValue, storedValue } from "./browser-storage";
import { briefCorrectionSubject, correctionDraftKey } from "./domain/corrections";
import {
  diagramLayoutStorageKey, diagramLayoutStoragePrefix, parseDiagramLayoutDraft,
  serializeDiagramLayoutDraft, type DiagramLayoutDraft, type DiagramLayoutEditor, type DiagramLayoutSave,
} from "./domain/diagram-layout-draft";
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
    layoutSave: null as DiagramLayoutSave | null,
    layoutError: null as { commit: string; viewKey: string; message: string } | null,
    // layoutCommits lists the commits Current design has shown, the newest last.
    layoutCommits: [] as string[],
    // layoutConflict is the last save the server refused because the commit or
    // the layout file had changed. layoutDigest is the file it was sent for.
    layoutConflict: null as { commit: string; viewKey: string; layoutDigest: string; message: string } | null,
    supportOpen: false,
    supportRefreshing: false,
    supportRefreshed: false,
    supportError: null as string | null,
    traces: [] as TraceSpan[],
    referenceOpen: false,
  };

  // memoryLayoutDrafts and tabOnlyLayoutKeys preserve drafts inside this tab
  // when browser localStorage is blocked or full, without hiding that state.
  const memoryLayoutDrafts = new Map<string, DiagramLayoutDraft>();
  const tabOnlyLayoutKeys = new Set<string>();

  function clearLayoutSession() {
    state.layoutSave = null;
    state.layoutError = null;
    state.layoutConflict = null;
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

  // openDesignNote opens the note editor for one subject. A saved draft wins;
  // otherwise initialWords, when given, start the draft.
  function openDesignNote(changeID: string, subject: string, context: DesignNoteContext, initialWords = "") {
    let key: string;
    switch (context.kind) {
      case "correction":
        key = correctionDraftKey(host.draftScope, changeID, context.version, context.target);
        if (context.replaces !== undefined) key += ":" + JSON.stringify(context.replaces);
        break;
      case "proposal_feedback":
        key = context.mode === "ask"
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
        key = draftKey(host.draftScope, "design-note:") + location + ":" +
          (position.kind === "document" ? subject.trim() : subject);
        break;
      }
    }
    state.designNote = { key, changeID, subject, words: storedValue(key) ?? initialWords, error: null, context };
    host.render();
  }

  function draftDesignNote(words: string) {
    if (state.designNote === null) return;
    if (state.designNote.words !== words) {
      if (state.designNote.context.kind === "correction") saveStoredValue(briefCorrectionRetryKey(state.designNote.key), null);
      if (state.designNote.context.kind === "proposal_feedback" && state.designNote.context.mode === "request") {
        saveStoredValue(proposalRequestRetryKey(state.designNote.key), null);
      }
    }
    state.designNote = { ...state.designNote, words };
    saveStoredValue(state.designNote.key, words === "" ? null : words);
    host.render();
  }

  function closeDesignNote() {
    state.designNote = null;
    host.render();
  }

  // A reload can reopen the note's words only from its own design address.
  function designNoteTextAtRisk(): string {
    const note = state.designNote;
    return note === null || storedValue(note.key) === note.words ? "" : note.words;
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
    state.sendingDesignNote = true;
    note.error = null;
    host.render();
    const reference = context.kind === "proposal_feedback" ? { reference: `Design in view: ${context.location}`, quotation: note.subject } : {
        reference: (context.position.kind === "document" ? "Design document: " : "Contract: ") + workspaceURL({
          kind: "change", id: note.changeID, proposal: { revision: context.revision, saved: true, design: context.position },
        }),
        quotation: note.subject,
      };
    const result = await host.request("send_team_message", {
      to: "guide",
      text: note.words,
      context: { type: "design_note", value: reference },
      attachments: [],
    });
    state.sendingDesignNote = false;
    if (result.ok) {
      if (storedValue(note.key) === note.words) saveStoredValue(note.key, null);
      if (state.designNote === note) state.designNote = null;
      host.announceStatus("Question sent to the Architect.");
      if (context.kind === "proposal_feedback") {
        rememberProposalQuestion(host.draftScope, context.team, {
          changeID: note.changeID, revision: context.revision, target: context.target, location: context.location,
        }, result.result);
        host.agents.rememberAcceptedMessage(result.result);
        void host.refresh();
      } else host.agents.openChannel();
    } else note.error = result.message;
    host.render();
  }

  // saveBriefCorrection keeps the exact text until Highbay confirms the saved correction.
  async function saveBriefCorrection(note: DesignNoteDraft, context: Extract<DesignNoteContext, { kind: "correction" }>) {
    const retry = briefCorrectionRetryKey(note.key);
    const idempotencyKey = storedValue(retry) ?? crypto.randomUUID();
    saveStoredValue(retry, idempotencyKey);
    state.sendingDesignNote = true;
    note.error = null;
    host.render();
    const result = await host.request("submit_brief_correction", {
      change_id: note.changeID, outcomes_revision: context.version.revision, subject: briefCorrectionSubject(context.target),
      text: note.words, idempotency_key: idempotencyKey, replaces: context.replaces,
    });
    state.sendingDesignNote = false;
    let savedID: string | undefined;
    if (result.ok) {
      if (storedValue(note.key) === note.words && storedValue(retry) === idempotencyKey) {
        saveStoredValue(note.key, null);
        saveStoredValue(retry, null);
      }
      if (state.designNote === note) state.designNote = null;
      host.announceStatus("Correction saved.");
      if (await host.refresh()) savedID = result.result.correction_id;
    } else {
      note.error = result.message;
      if (result.status === 409) await host.refresh();
    }
    host.render();
    return savedID;
  }

  // briefCorrectionRetryKey is separate from the draft words shown in Earlier correction drafts.
  function briefCorrectionRetryKey(noteKey: string): string {
    return draftKey(host.draftScope, "brief-correction-submission:") + noteKey;
  }

  // sendProposalRequest keeps the retry identity until the same subject and
  // words have a confirmed response from the project server.
  async function sendProposalRequest(note: DesignNoteDraft, subject: ProposalFeedbackSubject) {
    const target = designChangeSubject(subject.target);
    if (target === undefined) return;
    const retry = proposalRequestRetryKey(note.key);
    const idempotencyKey = storedValue(retry) ?? crypto.randomUUID();
    saveStoredValue(retry, idempotencyKey);
    state.sendingDesignNote = true;
    note.error = null;
    host.render();
    const result = await host.request("submit_design_change_request", {
      change_id: subject.changeID, request_revision: subject.revision, subject: target,
      text: note.words, idempotency_key: idempotencyKey,
    });
    state.sendingDesignNote = false;
    if (result.ok) {
      if (storedValue(note.key) === note.words && storedValue(retry) === idempotencyKey) {
        saveStoredValue(note.key, null);
        saveStoredValue(retry, null);
      }
      if (state.designNote === note) state.designNote = null;
      state.sentProposalRequest = { subject, updateID: result.result.update_id };
      host.announceStatus("Change request sent to the Architect.");
      await host.refresh();
    } else {
      note.error = result.message;
      if (result.status === 409) await host.refresh();
    }
    host.render();
  }

  // proposalRequestRetryKey keeps a submission identifier outside the storage
  // namespace Earlier correction drafts uses to list the person's words.
  function proposalRequestRetryKey(noteKey: string): string {
    return draftKey(host.draftScope, "proposal-request-submission:") + noteKey;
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

  function readStoredLayoutDraft(key: string): DiagramLayoutDraft | null {
    if (tabOnlyLayoutKeys.has(key)) return memoryLayoutDrafts.get(key) ?? null;
    const stored = storedValue(key);
    return stored === null ? null : parseDiagramLayoutDraft(stored);
  }

  function writeStoredLayoutDraft(key: string, draft: DiagramLayoutDraft) {
    const persisted = saveStoredValue(key, serializeDiagramLayoutDraft(draft));
    if (persisted) {
      memoryLayoutDrafts.delete(key);
      tabOnlyLayoutKeys.delete(key);
    } else {
      memoryLayoutDrafts.set(key, draft);
      tabOnlyLayoutKeys.add(key);
    }
  }

  function deleteStoredLayoutDraft(key: string) {
    memoryLayoutDrafts.delete(key);
    tabOnlyLayoutKeys.delete(key);
    saveStoredValue(key, null);
  }

  function diagramLayoutStorageChanged(key: string | null) {
    const prefix = diagramLayoutStoragePrefix(host.draftScope);
    if (key !== null && !key.startsWith(prefix)) return;
    if (key === null) {
      memoryLayoutDrafts.clear();
      tabOnlyLayoutKeys.clear();
    } else {
      memoryLayoutDrafts.delete(key);
      tabOnlyLayoutKeys.delete(key);
    }
    host.render();
  }

  function diagramLayoutDraft(commit: string, viewKey: string): DiagramLayoutDraft | null {
    return readStoredLayoutDraft(diagramLayoutStorageKey(host.draftScope, commit, viewKey));
  }

  function diagramLayoutTabOnly(commit: string, viewKey: string): boolean {
    return tabOnlyLayoutKeys.has(diagramLayoutStorageKey(host.draftScope, commit, viewKey));
  }

  // followCommit takes the commit Current design now shows. A failed save is
  // explained only until the project moves on: on its return, the reason is
  // gone. A draft that conflicts with the saved layout still shows that itself.
  function followCommit(commit: string | undefined) {
    if (commit === undefined || commit === state.layoutCommits.at(-1)) return;
    state.layoutCommits = [...state.layoutCommits.filter((shown) => shown !== commit), commit];
    state.layoutError = null;
    state.layoutConflict = null;
  }

  function hasTabOnlyDiagramDraft(): boolean {
    return tabOnlyLayoutKeys.size > 0;
  }

  function changeDiagramLayout(commit: string, baseDigest: string, viewKey: string, layout: string) {
    const key = diagramLayoutStorageKey(host.draftScope, commit, viewKey);
    const existing = readStoredLayoutDraft(key);
    // Establish the diagram's base digest once when a draft starts; later
    // moves keep that original base so external edits to the same view are detected.
    writeStoredLayoutDraft(key, {
      baseDigest: existing !== null ? existing.baseDigest : baseDigest,
      layout,
    });
    if (state.layoutError?.commit === commit && state.layoutError.viewKey === viewKey) {
      state.layoutError = null;
    }
    state.layoutConflict = null;
    host.render();
  }

  function discardDiagramLayoutDraft(commit: string, viewKey: string, statusMessage?: string) {
    deleteStoredLayoutDraft(diagramLayoutStorageKey(host.draftScope, commit, viewKey));
    if (state.layoutError?.commit === commit && state.layoutError.viewKey === viewKey) {
      state.layoutError = null;
    }
    if (state.layoutConflict?.commit === commit && state.layoutConflict.viewKey === viewKey) {
      state.layoutConflict = null;
    }
    if (statusMessage !== undefined) host.announceStatus(statusMessage);
    host.render();
  }

  async function saveDiagramLayout(commit: string, layoutDigest: string, viewKey: string) {
    if (state.layoutSave !== null || !host.canAct()) return;
    const key = diagramLayoutStorageKey(host.draftScope, commit, viewKey);
    const draft = readStoredLayoutDraft(key);
    if (draft === null) return;
    const active = { commit, viewKey };
    state.layoutSave = active;
    state.layoutError = null;
    state.layoutConflict = null;
    host.render();
    const saved = await host.request("save_current_design_layout", {
      head_commit: commit,
      layout_digest: layoutDigest,
      view_key: viewKey,
      view_layout_json: draft.layout,
    });
    if (saved.ok) {
      // The draft now starts from the saved arrangement, also for a move made
      // during the save or while the page reads the design again.
      const latest = readStoredLayoutDraft(key);
      if (latest !== null) {
        writeStoredLayoutDraft(key, { baseDigest: saved.result.view_layout_digest, layout: latest.layout });
      }
      if (state.layoutSave === active) {
        host.announceStatus("Saved diagram/layout.json.");
        await host.refreshDesign();
      }
      if (readStoredLayoutDraft(key)?.layout === draft.layout) deleteStoredLayoutDraft(key);
      if (state.layoutSave === active) {
        state.layoutSave = null;
        host.render();
      }
      return;
    }
    if (state.layoutSave !== active) return;
    if (saved.kind === "session" || saved.kind === "aborted") {
      state.layoutSave = null;
      host.render();
      return;
    }
    if (saved.body?.name === "conflict") {
      const conflict = { commit, viewKey, layoutDigest, message: saved.message };
      state.layoutConflict = conflict;
      const refreshed = await host.refreshDesign();
      if (state.layoutSave === active) state.layoutSave = null;
      if (!refreshed && state.layoutConflict === conflict) {
        state.layoutError = { commit, viewKey, message: saved.message };
      }
      host.render();
      return;
    }
    state.layoutSave = null;
    state.layoutError = { commit, viewKey, message: saved.message };
    host.render();
  }

  function diagramLayoutError(
    commit: string, layoutDigest: string, viewKey: string, inConflict = false,
  ): string | null {
    if (state.layoutError?.commit === commit && state.layoutError.viewKey === viewKey) {
      return state.layoutError.message;
    }
    if (!inConflict && state.layoutConflict?.commit === commit && state.layoutConflict.viewKey === viewKey &&
      state.layoutConflict.layoutDigest !== layoutDigest) {
      return state.layoutConflict.message;
    }
    return null;
  }

  // diagramLayoutElsewhere tells a person whose unsaved arrangement of this
  // diagram stayed on a commit the project left while the page was open how to
  // get back to it. It says nothing once that arrangement is saved or dropped.
  function diagramLayoutElsewhere(commit: string, viewKey: string): string | null {
    const left = state.layoutCommits.filter((shown) => shown !== commit && diagramLayoutDraft(shown, viewKey) !== null).at(-1);
    if (left === undefined) return null;
    const kept = diagramLayoutTabOnly(left, viewKey)
      ? "Your changes are kept only in this tab, until you reload or close it."
      : "Your changes are kept in this browser.";
    return `The project moved to another commit. Check out ${left.slice(0, 7)} to continue arranging. ${kept}`;
  }

  const diagramLayoutEditor: DiagramLayoutEditor = {
    draft: diagramLayoutDraft,
    tabOnly: diagramLayoutTabOnly,
    onChange: changeDiagramLayout,
    onSave: (commit, layoutDigest, viewKey) => { void saveDiagramLayout(commit, layoutDigest, viewKey); },
    onDiscard: discardDiagramLayoutDraft,
    saving: () => state.layoutSave,
    error: diagramLayoutError,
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
    sendDesignNote,
    showDesignUpdates,
    toggleDesignUpdates,
    changeDesignUpdate,
    requestDesignAction,
    copyEditablePath,
    diagramLayoutStorageChanged,
    followCommit,
    diagramLayoutDraft,
    hasTabOnlyDiagramDraft,
    changeDiagramLayout,
    discardDiagramLayoutDraft,
    saveDiagramLayout,
    diagramLayoutEditor,
    openSupport,
    readSupport,
  };
}

export type CompanionController = ReturnType<typeof createCompanionController>;
