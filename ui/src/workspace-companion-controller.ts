// Companion dialogs and drawers controller: Live Trial, Design Notes/Updates, Editable Path, Support & Reference.
import type {
  LiveTargetStatus, LiveTargetTrialRef, ModelConnection, Operations, StudioSnapshot, TraceSpan,
} from "./types";
import {
  saveStoredValue, storedValue,
  type DesignNoteContext, type DesignNoteDraft, type WorkspaceRequest,
} from "./workspace-route";

export interface CompanionControllerHost {
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
  readError: () => string | null;
  announceStatus: (text: string) => void;
  openChannel: () => void;
  getMergedDesign: () => StudioSnapshot | null;
  setMergedDesign: (next: StudioSnapshot) => void;
}

export function createCompanionController(host: CompanionControllerHost) {
  const state = {
    liveTrial: undefined as { subject: LiveTargetTrialRef; fromBuild: boolean } | undefined,
    trialLive: undefined as LiveTargetStatus | undefined,
    trialModel: undefined as ModelConnection | undefined,
    trialError: undefined as string | undefined,
    trialNotice: undefined as string | undefined,
    trialPending: false,
    designNote: null as DesignNoteDraft | null,
    sentWalkNote: null as { location: string; words: string } | null,
    sendingDesignNote: false,
    openDesignUpdates: null as string | null,
    designUpdatePending: false,
    designUpdateError: null as string | null,
    editablePath: null as { changeID: string; file: string; path?: string; error?: string } | null,
    savingLayout: false,
    layoutError: null as string | null,
    supportOpen: false,
    supportRefreshing: false,
    supportRefreshed: false,
    supportError: null as string | null,
    traces: [] as TraceSpan[],
    referenceOpen: false,
  };

  function resetSession() {
    state.liveTrial = undefined;
  }

  function closeLiveTrial() {
    state.liveTrial = undefined;
    host.render();
  }

  function discardDesignNote() {
    if (state.designNote !== null) saveStoredValue(state.designNote.key, null);
    state.designNote = null;
  }

  function openLiveTrial(subject: LiveTargetTrialRef, fromBuild: boolean) {
    state.liveTrial = { subject, fromBuild };
    state.trialLive = undefined;
    state.trialModel = undefined;
    state.trialError = undefined;
    state.trialNotice = undefined;
    host.render();
    void host.refresh();
  }

  async function refreshLiveTrialIfOpen(signal: AbortSignal): Promise<boolean> {
    const openTrial = state.liveTrial;
    if (openTrial === undefined) return true;
    const [live, model] = await Promise.all([
      host.request("get_live_target", {}, signal),
      host.request("get_model_connection", {}, signal),
    ]);
    if (signal.aborted || (!live.ok && live.kind === "session") || (!model.ok && model.kind === "session")) {
      return false;
    }
    if (state.liveTrial === openTrial) {
      state.trialLive = live.ok ? live.result : undefined;
      state.trialModel = model.ok ? model.result : undefined;
      if (!live.ok) state.trialError = live.message;
      else if (!model.ok) state.trialError = model.message;
    }
    return true;
  }

  async function updateLiveTrial<K extends "send_team_message" | "stop_live_target" | "configure_model">(
    operation: K,
    payload: Operations[K]["request"],
    notice?: string,
  ): Promise<boolean> {
    const trial = state.liveTrial;
    if (trial === undefined || state.trialPending || !host.canAct()) return false;
    state.trialPending = true;
    state.trialError = undefined;
    state.trialNotice = undefined;
    host.render();
    const updated = await host.request(operation, payload);
    if (state.liveTrial === trial) {
      if (updated.ok || updated.status === 409) await host.refresh();
      if (state.liveTrial === trial) {
        if (updated.ok) state.trialNotice = notice;
        else if (updated.kind !== "session") state.trialError = updated.message;
      }
    }
    state.trialPending = false;
    host.render();
    return updated.ok;
  }

  function openDesignNote(changeID: string, subject: string, context: DesignNoteContext = { kind: "correction" }) {
    const key = "highbay.design-note:" + (context.kind === "walk"
      ? context.location
      : (context.kind === "inspection" ? context.location : changeID) + ":" + subject);
    state.designNote = { key, changeID, subject, words: storedValue(key) ?? "", error: null, context };
    host.render();
  }

  function draftDesignNote(words: string) {
    if (state.designNote === null) return;
    state.designNote.words = words;
    saveStoredValue(state.designNote.key, words === "" ? null : words);
    host.render();
  }

  function closeDesignNote() {
    state.designNote = null;
    host.render();
  }

  async function sendDesignNote() {
    const note = state.designNote;
    if (note === null || note.words.trim() === "" || state.sendingDesignNote || !host.canAct()) return;
    state.sendingDesignNote = true;
    note.error = null;
    host.render();
    const context = note.context;
    const quote = "> " + note.subject.replaceAll("\n", "\n> ");
    const text = context.kind === "walk" ? note.words + "\n\nDesign in view: " + context.location :
      context.kind === "inspection" ? note.words + "\n\n" + quote + "\n\n" + context.label + ": " + context.location :
        "Correction for change " + note.changeID + "\n\n" + quote + "\n\n" + note.words;
    const result = await host.request("send_team_message", {
      to: "guide",
      text,
      context: context.kind !== "walk" ? undefined : {
        type: "story_flow",
        value: { change_id: note.changeID, flow_key: context.flowKey, story: note.subject },
      },
      attachments: [],
    });
    state.sendingDesignNote = false;
    if (result.ok) {
      saveStoredValue(note.key, null);
      if (state.designNote === note) state.designNote = null;
      host.announceStatus(context.kind === "inspection" ? "Question sent to the Architect." : "Correction sent to the Architect.");
      if (context.kind === "walk") state.sentWalkNote = { location: context.location, words: note.words };
      else host.openChannel();
    } else note.error = result.message;
    host.render();
  }

  function showDesignUpdates(changeID: string) {
    state.openDesignUpdates = changeID;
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
    } else state.designUpdateError = outcome.message;
    host.render();
  }

  function requestDesignAction(changeID: string, revision: string, action: "undo" | "restore", target: string) {
    const retryKey = "highbay.design-action:" + JSON.stringify([changeID, revision, action, target]);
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

  async function copyEditablePath(changeID: string, revision: string, file: string) {
    const opening = { changeID, file };
    state.editablePath = opening;
    host.render();
    const outcome = await host.request("open_design_document", { change_id: changeID, request_revision: revision, path: file });
    if (state.editablePath !== opening) return;
    if (!outcome.ok) state.editablePath = { ...opening, error: outcome.message };
    else {
      const path = outcome.result.editable_path;
      try {
        await navigator.clipboard.writeText(path);
        host.announceStatus("Editable path copied.");
        if (state.editablePath === opening) state.editablePath = null;
      } catch {
        if (state.editablePath === opening) state.editablePath = { ...opening, path };
      }
    }
    host.render();
  }

  function diagramLayoutKey(viewKey: string): string {
    return "highbay.diagram-layout:" + JSON.stringify([host.getMergedDesign()?.head_commit, viewKey]);
  }

  function diagramLayoutDraft(viewKey: string): string | null {
    const stored = storedValue(diagramLayoutKey(viewKey));
    if (stored === null) return null;
    try {
      const layout: unknown = JSON.parse(stored);
      return layout !== null && typeof layout === "object" && !Array.isArray(layout) ? stored : null;
    } catch {
      return null;
    }
  }

  function changeDiagramLayout(viewKey: string, layout: string) {
    saveStoredValue(diagramLayoutKey(viewKey), layout);
    state.layoutError = null;
    host.render();
  }

  async function saveDiagramLayout(viewKey: string) {
    const before = host.getMergedDesign();
    if (state.savingLayout || !host.canAct() || before?.subject_kind !== "repository_head") return;
    const key = diagramLayoutKey(viewKey);
    const layout = diagramLayoutDraft(viewKey);
    state.savingLayout = true;
    state.layoutError = null;
    host.render();
    if (layout !== null) {
      const staged = await host.request("save_diagram_layout", { view_key: viewKey, view_layout_json: layout });
      if (!staged.ok) {
        state.layoutError = staged.message;
        state.savingLayout = false;
        host.render();
        return;
      }
      if (storedValue(key) === layout) saveStoredValue(key, null);
      if (host.getMergedDesign() === before) {
        host.setMergedDesign({
          ...before,
          layout_json: staged.result.layout_json,
          baseline_layout_dirty: staged.result.baseline_layout_dirty,
        });
      }
    }
    const written = await host.request("write_baseline_layout", {});
    state.savingLayout = false;
    if (written.ok) {
      host.announceStatus("Saved " + written.result.path + ".");
      await host.refresh();
    } else {
      state.layoutError = written.message;
      host.render();
    }
  }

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
    closeLiveTrial,
    discardDesignNote,
    openLiveTrial,
    refreshLiveTrialIfOpen,
    updateLiveTrial,
    openDesignNote,
    draftDesignNote,
    closeDesignNote,
    sendDesignNote,
    showDesignUpdates,
    changeDesignUpdate,
    requestDesignAction,
    copyEditablePath,
    diagramLayoutDraft,
    changeDiagramLayout,
    saveDiagramLayout,
    openSupport,
    readSupport,
  };
}

export type CompanionController = ReturnType<typeof createCompanionController>;
