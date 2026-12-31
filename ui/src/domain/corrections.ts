import { draftKey } from "../browser-storage";
import type { BriefCorrectionSubject } from "../types";
import type { DesignNoteDraft } from "../workspace-route";
import { parsePendingAttemptKey } from "./design-note-storage";
import { addressFromURL } from "./journey";

// CorrectionVersion is the saved design or direction the person is reading.
export type CorrectionVersion = { kind: "proposal"; revision: string } | { kind: "discover"; revision: number };

// CorrectionTarget identifies one row within the saved version.
export type DiscoverCorrectionTarget =
  | readonly ["scope"]
  | readonly ["outcome", number];

export type CorrectionTarget =
  | DiscoverCorrectionTarget
  | readonly ["flow", string]
  | readonly ["example" | "step", string, string]
  | readonly ["assumption", string, string, string];

export interface CorrectionRow<Target extends CorrectionTarget = CorrectionTarget> {
  target: Target;
  subject: string;
}

function correctionPrefix(scope: string, changeID: string): string {
  return draftKey(scope, `design-correction:${JSON.stringify(changeID)}:`);
}

function versionKey(version: CorrectionVersion): string {
  return JSON.stringify([version.kind, version.revision]);
}

// correctionDraftKey scopes typed words to one row of the version in view.
export function correctionDraftKey(scope: string, changeID: string, version: CorrectionVersion, target: CorrectionTarget): string {
  return correctionVersionPrefix(scope, changeID, version) + JSON.stringify(target);
}

// correctionVersionPrefix groups the saved rows of one version of the request.
function correctionVersionPrefix(scope: string, changeID: string, version: CorrectionVersion): string {
  return `${correctionPrefix(scope, changeID)}${versionKey(version)}:`;
}

// rowCorrection returns the open draft only for the same change, version and row.
export function rowCorrection(note: DesignNoteDraft | null, changeID: string, version: CorrectionVersion, target: CorrectionTarget) {
  if (note?.changeID !== changeID) return null;
  const context = note.context;
  const matchesVersion = context.kind === "correction" ? versionKey(context.version) === versionKey(version) :
    context.kind === "proposal_feedback" && context.mode === "request" && version.kind === "proposal" &&
      context.revision === version.revision;
  return matchesVersion && "target" in context && JSON.stringify(context.target) === JSON.stringify(target) ? note : null;
}

// earlierCorrectionFilter matches saved plaintext drafts and unconfirmed
// pending-request entries for this request whose revision, row, or positively
// terminal replacement target is no longer active in view.
export function earlierCorrectionFilter(
  scope: string,
  changeID: string,
  version?: CorrectionVersion,
  retiredReplacesIDs?: ReadonlySet<string>,
): (key: string) => boolean {
  const legacy = draftKey(scope, `design-note:${changeID}:`);
  const prefix = correctionPrefix(scope, changeID);
  const current = version === undefined ? undefined : correctionVersionPrefix(scope, changeID, version);
  const walk = draftKey(scope, "design-note:/views?");
  const question = draftKey(scope, "proposal-question-draft:") + `[${JSON.stringify(changeID)},`;
  const currentQuestion = version?.kind === "proposal" ? question + `${JSON.stringify(version.revision)},` : undefined;
  function matchesRetiredReplace(addressKey: string): boolean {
    if (current === undefined || retiredReplacesIDs === undefined || retiredReplacesIDs.size === 0) return false;
    if (!addressKey.startsWith(current)) return false;
    const tail = addressKey.slice(current.length);
    const sep = tail.lastIndexOf("]:");
    if (sep < 0) return false;
    try {
      const replaces: unknown = JSON.parse(tail.slice(sep + 2));
      return typeof replaces === "string" && retiredReplacesIDs.has(replaces);
    } catch {
      return false;
    }
  }
  function matchesAddress(addressKey: string): boolean {
    if (addressKey.startsWith(legacy)) return true;
    if (addressKey.startsWith(prefix)) {
      if (current === undefined || !addressKey.startsWith(current)) return true;
      return matchesRetiredReplace(addressKey);
    }
    if (addressKey.startsWith(question)) return currentQuestion === undefined || !addressKey.startsWith(currentQuestion);
    if (!addressKey.startsWith(walk)) return false;
    const parsed = addressFromURL(addressKey.slice(walk.length));
    return parsed.kind === "change" && parsed.id === changeID && parsed.proposal?.walk?.kind === "flow";
  }
  return (key) => {
    const pending = parsePendingAttemptKey(scope, key);
    return pending !== null ? matchesAddress(pending.addressKey) : matchesAddress(key);
  };
}

// earlierCorrectionKeys locates recoverable drafts without reading their contents.
export function* earlierCorrectionKeys(matches: (key: string) => boolean): IterableIterator<string> {
  try {
    const storage = window.localStorage;
    for (let i = 0; i < storage.length; i++) {
      const key = storage.key(i);
      if (key !== null && matches(key)) yield key;
    }
  } catch {
    // Browser storage can be unavailable in this tab.
  }
}

// briefCorrectionSubject identifies a selected Discover row for the generated correction operation.
export function briefCorrectionSubject(target: DiscoverCorrectionTarget): BriefCorrectionSubject {
  return target[0] === "scope" ? { target: { type: "scope", value: {} } }
    : { target: { type: "outcome", value: { number: target[1] } } };
}
