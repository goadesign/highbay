// Pure domain rules, addressing, and server-outcome mapping for DesignNote
// editors (Discover corrections, Proposal change requests, and design questions).
import { draftKey } from "../browser-storage";
import type { BriefCorrection, DesignUpdate } from "../types";
import type { DesignNoteCloseLoss, DesignNoteContext } from "../workspace-route";
import { correctionDraftKey, proposalRefreshDraftKey } from "./corrections";
import { workspaceURL, type DesignPosition } from "./journey";
import { proposalQuestionDraftKey } from "./proposal-feedback";

// SettledNoteReply maps a definitive server outcome for an idempotent note
// write to truthful UI state without inventing new work or dropping drafts.
export interface SettledNoteReply {
  // active is true while the server holds an active correction or update from this submission.
  readonly active: boolean;
  // clearDraft is true when the submitted words were queued or already addressed;
  // withdrawn, replaced, and not-applied replays keep unsent words so the person
  // can send a new request explicitly or edit them first.
  readonly clearDraft: boolean;
  readonly announcement: string;
  readonly inlineError: string | null;
  readonly errorHint?: string;
}

// DesignNoteOperation names the operation kind that determines whether
// non-empty typed words are required before submission.
export type DesignNoteOperation = DesignNoteContext["kind"] | "ask" | "request" | "replacement";

// DesignUpdateConflictAttention narrows a DesignUpdate's attention payload to
// the two conflict states handled by the dedicated overlap review surface.
export type DesignUpdateConflictAttention = Extract<
  Extract<DesignUpdate["status"], { state: "needs_attention" }>["attention"],
  { kind: "conflict" | "conflict_unavailable" }
>;

// SettledDesignConflict remembers a submitted, rejected, or unconfirmed
// overlap resolution whose follow-up workspace refresh has not committed yet,
// preventing duplicate submissions while offering a safe read-only Refresh action.
export interface SettledDesignConflict {
  readonly changeID: string;
  readonly updateID: string;
  readonly revision: string;
  readonly outcome: "saved" | "stale" | "unconfirmed";
  readonly serverMessage?: string;
}

// DesignUpdateFocusTarget directs History to focus one exact update row after
// a pane-originated mutation and successful refresh without stealing focus
// from another active view.
export interface DesignUpdateFocusTarget {
  readonly changeID: string;
  readonly updateID: string;
  readonly seq: number;
}

// isCurrentUpdate is the single open-work predicate shared by History
// grouping and the decline confirmation dialog, identifying saved updates
// that can still change the design.
export function isCurrentUpdate({ status }: DesignUpdate): boolean {
  return status.state === "pending" || status.state === "applying" || status.state === "needs_attention";
}

// designUpdateConflictAttention is the single predicate shared by proposal
// blockers, History timeline rows, and the overlap review pane.
export function designUpdateConflictAttention(
  update: DesignUpdate | undefined,
): DesignUpdateConflictAttention | undefined {
  if (update?.status.state !== "needs_attention") return undefined;
  const { attention } = update.status;
  return attention.kind === "conflict" || attention.kind === "conflict_unavailable" ? attention : undefined;
}

// canCancelDesignUpdate is the single cancellation eligibility predicate
// shared by History controls and unconfirmed-cancellation reconciliation,
// matching CancelDesignUpdate on the server (applying is withdrawable only
// for change_request and project_refresh).
export function canCancelDesignUpdate(update: DesignUpdate | undefined): boolean {
  if (update === undefined) return false;
  const { input, status } = update;
  const withdrawableRequest = input.kind === "change_request" || input.kind === "project_refresh";
  return status.state === "pending" ||
    (withdrawableRequest && status.state === "applying") ||
    (status.state === "needs_attention" && designUpdateConflictAttention(update) === undefined);
}

// canUndoDesignUpdate is the single undo eligibility predicate shared by
// History rows and inline proposal document-edit feedback, matching
// UndoDesignUpdate on the server (suppressing non-applied updates and the
// four input kinds the server always refuses with 422, while keeping declined
// applied rows undoable as a request against the current design).
export function canUndoDesignUpdate(
  update: Pick<DesignUpdate, "input" | "status"> | undefined,
): boolean {
  if (update?.status.state !== "applied") return false;
  switch (update.input.kind) {
    case "project_refresh":
    case "resolve_question_answer":
    case "resolve_example_review":
    case "resolve_preserved_review":
      return false;
    case "change_request":
    case "document_edit":
    case "answer":
    case "resolve_removal":
    case "restore":
    case "undo":
      return true;
  }
}

// settledConflictRefreshMessage is the single status line shared by History
// rows and the side overlap footer when a choice settled on the server (saved
// or refused with 409) or had an unconfirmed reply before History refreshed.
export function settledConflictRefreshMessage(outcome: SettledDesignConflict["outcome"]): string {
  switch (outcome) {
    case "saved":
      return "Your choice was saved, but History couldn’t refresh yet.";
    case "stale":
      return "Your choice wasn’t applied, and History couldn’t refresh yet.";
    case "unconfirmed":
      return "We couldn’t confirm your choice. Refresh History to see what happened.";
  }
}

// designNoteRequiresWords reports whether operation requires non-empty words.
// A proposal refresh request may be submitted without added instructions.
export function designNoteRequiresWords(operation?: DesignNoteOperation): boolean {
  return operation !== "proposal_refresh";
}

// isIdempotentDesignNote reports whether context uses an idempotency key.
export function isIdempotentDesignNote(context: DesignNoteContext): boolean {
  return context.kind === "correction" ||
    context.kind === "proposal_refresh" ||
    (context.kind === "proposal_feedback" && context.mode === "request");
}

// designNoteDeciding reports whether a close, switch, or unbacked-send guard
// is active and must block ordinary send controls, Ctrl/Cmd+Enter, and submit.
export function designNoteDeciding(
  note: { readonly closeGuard?: unknown; readonly unbackedConfirm?: unknown } | null | undefined,
): boolean {
  return Boolean(note?.closeGuard !== undefined || note?.unbackedConfirm !== undefined);
}

// lossExceedsShown reports whether closing now would lose any unsaved draft or
// unconfirmed tab copy the person has not yet been warned about, independent of
// how many unconfirmed attempts remain.
export function lossExceedsShown(live: DesignNoteCloseLoss, shown?: DesignNoteCloseLoss): boolean {
  if (shown === undefined) return live.draftAtRisk || live.unbackedIDs.length > 0;
  if (live.draftAtRisk && !shown.draftAtRisk) return true;
  const confirmed = new Set(shown.unbackedIDs);
  return live.unbackedIDs.some((id) => !confirmed.has(id));
}

// designNoteAtRiskTexts lists every distinct non-empty text that closing or
// switching would discard so the guard displays and copies the exact same loss.
export function designNoteAtRiskTexts(
  words: string,
  unconfirmedAttempts?: readonly { readonly words: string }[],
  draftAtRisk = true,
): string[] {
  const parts: string[] = [];
  if (draftAtRisk && words !== "") parts.push(words);
  for (const attempt of unconfirmedAttempts ?? []) {
    if (attempt.words !== "" && !parts.includes(attempt.words)) {
      parts.push(attempt.words);
    }
  }
  return parts;
}

// designNoteGuardWords joins designNoteAtRiskTexts for clipboard copy.
export function designNoteGuardWords(
  words: string,
  unconfirmedAttempts?: readonly { readonly words: string }[],
  draftAtRisk = true,
): string {
  return designNoteAtRiskTexts(words, unconfirmedAttempts, draftAtRisk).join("\n\n");
}

// canSubmitDesignNote is the single submit rule shared by inline RowRequest,
// modal #workspace-design-note, and companion.sendDesignNote.
export function canSubmitDesignNote(options: {
  readonly operation?: DesignNoteOperation;
  readonly words: string;
  readonly saving: boolean;
  readonly available: boolean;
  readonly closeGuard?: unknown;
  readonly unbackedConfirm?: unknown;
  readonly allowUnbacked?: boolean;
  readonly blockedReason?: boolean;
}): boolean {
  if (options.saving || !options.available || options.blockedReason) return false;
  if (options.closeGuard !== undefined) return false;
  if (options.unbackedConfirm !== undefined && !options.allowUnbacked) return false;
  return !designNoteRequiresWords(options.operation) || options.words.trim() !== "";
}

// designNoteAddressKey computes the published plaintext storage key for a note.
export function designNoteAddressKey(
  scope: string,
  changeID: string,
  subject: string,
  context: DesignNoteContext,
): string {
  switch (context.kind) {
    case "correction": {
      const base = correctionDraftKey(scope, changeID, context.version, context.target);
      return context.replaces === undefined ? base : `${base}:${JSON.stringify(context.replaces)}`;
    }
    case "proposal_feedback":
      return context.mode === "ask"
        ? proposalQuestionDraftKey(scope, { changeID, revision: context.revision, target: context.target, location: context.location })
        : correctionDraftKey(scope, changeID, { kind: "proposal", revision: context.revision }, context.target);
    case "proposal_refresh":
      return proposalRefreshDraftKey(scope, changeID, context.revision, context.source);
    case "inspection": {
      // Preserve the existing draft key when the sent reference gains a saved version, section, or type.
      const { position } = context;
      const design: DesignPosition = position.kind === "document" ? { kind: "document", file: position.file } :
        { kind: "contracts", serviceKey: position.serviceKey, exposure: position.exposure };
      const location = workspaceURL({ kind: "change", id: changeID, proposal: {
        revision: context.revision, saved: context.saved, design,
      } });
      return draftKey(scope, "design-note:") + location + ":" +
        (position.kind === "document" ? subject.trim() : subject);
    }
  }
}

// describeDesignUpdateReply maps the server-returned DesignUpdate (using its
// actual input.kind and status) to truthful UI state so a terminal replay
// never announces new work or drops unsent words.
export function describeDesignUpdateReply(update: Pick<DesignUpdate, "input" | "status">): SettledNoteReply {
  const isRefresh = update.input.kind === "project_refresh";
  const retryAction = isRefresh ? "Request updated proposal" : "Send change request";
  switch (update.status.state) {
    case "pending":
    case "applying":
      return {
        active: true,
        clearDraft: true,
        announcement: isRefresh ? "Updated proposal requested from the Architect." : "Change request sent to the Architect.",
        inlineError: null,
      };
    case "needs_attention":
      return {
        active: true,
        clearDraft: true,
        announcement: isRefresh
          ? "Your updated proposal request needs attention in History."
          : "Your change request needs attention in History.",
        inlineError: null,
      };
    case "applied":
      if (update.status.proposal_outcome === "declined") {
        const statusText = "That earlier request was applied to a proposal that was later declined.";
        const hint = `Choose ${retryAction} again to send a new request.`;
        return { active: false, clearDraft: false, announcement: `${statusText} ${hint}`, inlineError: statusText, errorHint: hint };
      }
      return {
        active: false,
        clearDraft: true,
        announcement: isRefresh
          ? "This earlier updated proposal request was already included in a newer proposal."
          : "This earlier change request was already included in a newer proposal.",
        inlineError: null,
      };
    case "cancelled": {
      const statusText = "That earlier request was withdrawn in History.";
      const hint = `Choose ${retryAction} again to send a new request.`;
      return { active: false, clearDraft: false, announcement: `${statusText} ${hint}`, inlineError: statusText, errorHint: hint };
    }
    case "not_applied": {
      const statusText = "That earlier request was closed without being applied in History.";
      const hint = `Choose ${retryAction} again to send a new request.`;
      return { active: false, clearDraft: false, announcement: `${statusText} ${hint}`, inlineError: statusText, errorHint: hint };
    }
  }
}

// describeBriefCorrectionReply maps the actual BriefCorrection disposition
// returned by submit_brief_correction so replaying a withdrawn or replaced
// correction keeps unsent words and requires an explicit new save.
export function describeBriefCorrectionReply(disposition: BriefCorrection["disposition"], replacing: boolean): SettledNoteReply {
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
