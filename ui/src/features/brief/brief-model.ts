// The browser keeps the brief draft until Highbay confirms its saved change.
import { isPlainObject, isRoleAgentChoice, type RoleAgentChoice, type SubmitBriefRequestBody } from "../../types";
import type { AdoptionService, AdoptionStrategy } from "../../domain/adoption";
import { encodeAttachments } from "../../domain/attachments";

// BriefDraft keeps the exact words, uploaded file names, and optional per-request
// adoption strategy and service target for a pending save across browser reloads.
export interface BriefDraft {
  key: string;
  words: string;
  fileNames: string[];
  attempted: boolean;
  architectChoice?: RoleAgentChoice;
  skepticChoice?: RoleAgentChoice;
  // Older drafts can carry an explicit choice to keep permission prompts.
  skipPermissions?: false;
  service?: AdoptionService;
  strategy?: AdoptionStrategy;
}

// parseStrategySelection narrows a stored draft adoption strategy without casts.
function parseStrategySelection(value: unknown): AdoptionStrategy | undefined {
  return value === "adopt_with_request" || value === "migrate_first" ? value : undefined;
}

// parseServiceSelection narrows a stored draft service value without type casts.
function parseServiceSelection(value: unknown): AdoptionService | undefined {
  if (!isPlainObject(value) || typeof value.type !== "string" || !isPlainObject(value.value)) return undefined;
  if (value.type === "new_service") return { type: "new_service", value: {} };
  if (value.type === "existing" && typeof value.value.package_dir === "string" && value.value.package_dir.length > 0) {
    return { type: "existing", value: { package_dir: value.value.package_dir } };
  }
  return undefined;
}

// restoreBriefDraft reads the current draft kept by this browser for this project.
export function restoreBriefDraft(draftKey: string): BriefDraft {
  try {
    const value: unknown = JSON.parse(window.localStorage.getItem(draftKey) ?? "null");
    if (isPlainObject(value) &&
      typeof value.key === "string" &&
      typeof value.words === "string" &&
      Array.isArray(value.fileNames) &&
      value.fileNames.every((name): name is string => typeof name === "string") &&
      typeof value.attempted === "boolean") {
      return {
        key: value.key, words: value.words, fileNames: value.fileNames, attempted: value.attempted,
        architectChoice: isRoleAgentChoice(value.architectChoice) ? value.architectChoice : undefined,
        skepticChoice: isRoleAgentChoice(value.skepticChoice) ? value.skepticChoice : undefined,
        skipPermissions: value.skipPermissions === false ? false : undefined,
        service: parseServiceSelection(value.service),
        strategy: parseStrategySelection(value.strategy),
      };
    }
  } catch {
    // The workspace still works when draft storage is unavailable.
  }
  return newBriefDraft();
}

// newBriefDraft starts a separate request without opening another tab's work.
export function newBriefDraft(): BriefDraft {
  return { key: crypto.randomUUID(), words: "", fileNames: [], attempted: false };
}

// storeBriefDraft saves the current draft without touching an accepted change.
export function storeBriefDraft(draftKey: string, draft: BriefDraft): void {
  try {
    window.localStorage.setItem(draftKey, JSON.stringify(draft));
  } catch {
    // The in-memory draft can still be submitted.
  }
}

// clearBriefDraft removes the exact draft once this tab knows the brief was saved.
export function clearBriefDraft(draftKey: string, draft: BriefDraft): void {
  try {
    if (restoreBriefDraft(draftKey).key === draft.key) {
      window.localStorage.removeItem(draftKey);
    }
  } catch {
    // Finished submissions remain recoverable by their saved key.
  }
}

// briefSubmission builds the generated wire request from the selected files.
export async function briefSubmission(draft: BriefDraft, files: File[]): Promise<SubmitBriefRequestBody> {
  return {
    submission_key: draft.key,
    brief: draft.words,
    attachments: await encodeAttachments(files),
  };
}
