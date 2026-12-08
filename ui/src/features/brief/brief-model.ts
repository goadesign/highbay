// The browser keeps the brief draft until Highbay confirms its saved change.
import { isPlainObject, isRoleAgentChoice, type RoleAgentChoice, type SubmitBriefRequestBody } from "../../types";
import type { AdoptionService } from "../../domain/adoption";
import { encodeAttachments } from "../../domain/attachments";

const draftKey = "highbay.brief";

// BriefDraft keeps the exact words, uploaded file names, and optional per-request
// service target for a pending save across browser reloads.
export interface BriefDraft {
  key: string;
  words: string;
  fileNames: string[];
  attempted: boolean;
  architectChoice?: RoleAgentChoice;
  skepticChoice?: RoleAgentChoice;
  skipPermissions: boolean;
  service?: AdoptionService;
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
export function restoreBriefDraft(): BriefDraft {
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
        skipPermissions: value.skipPermissions !== false,
        service: parseServiceSelection(value.service),
      };
    }
  } catch {
    // The workspace still works when draft storage is unavailable.
  }
  return { key: crypto.randomUUID(), words: "", fileNames: [], attempted: false, skipPermissions: true };
}

// storeBriefDraft saves the current draft without touching an accepted change.
export function storeBriefDraft(draft: BriefDraft): void {
  try {
    window.localStorage.setItem(draftKey, JSON.stringify(draft));
  } catch {
    // The in-memory draft can still be submitted.
  }
}

// clearBriefDraft removes the exact draft once this tab knows the brief was saved.
export function clearBriefDraft(draft: BriefDraft): void {
  try {
    if (restoreBriefDraft().key === draft.key) {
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
