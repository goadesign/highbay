import { draftKey } from "../browser-storage";
import type { DesignNoteReference } from "../types";
import type { DesignNoteDraft } from "../workspace-route";
import { addressFromURL, workspaceURL } from "./journey";

// CorrectionVersion is the saved design or direction the person is reading.
export type CorrectionVersion = { kind: "proposal"; revision: string } | { kind: "discover"; revision: number };

// CorrectionTarget identifies one row within the saved version.
export type CorrectionTarget =
  | readonly ["scope"]
  | readonly ["outcome", number]
  | readonly ["flow", string]
  | readonly ["example" | "step", string, string]
  | readonly ["assumption", string, string, string];

export interface CorrectionRow {
  target: CorrectionTarget;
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

// earlierCorrectionFilter matches draft keys for this request whose row or version is no longer in view.
export function earlierCorrectionFilter(scope: string, changeID: string, version?: CorrectionVersion): (key: string) => boolean {
  const legacy = draftKey(scope, `design-note:${changeID}:`);
  const prefix = correctionPrefix(scope, changeID);
  const current = version === undefined ? undefined : correctionVersionPrefix(scope, changeID, version);
  const walk = draftKey(scope, "design-note:/views?");
  const question = draftKey(scope, "proposal-question-draft:") + `[${JSON.stringify(changeID)},`;
  const currentQuestion = version?.kind === "proposal" ? question + `${JSON.stringify(version.revision)},` : undefined;
  return (key) => {
    if (key.startsWith(legacy)) return true;
    if (key.startsWith(prefix)) return current === undefined || !key.startsWith(current);
    if (key.startsWith(question)) return currentQuestion === undefined || !key.startsWith(currentQuestion);
    if (!key.startsWith(walk)) return false;
    const address = addressFromURL(key.slice(walk.length));
    return address.kind === "change" && address.id === changeID && address.proposal?.walk?.kind === "flow";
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

// correctionReference quotes the subject the person saw and identifies its saved row.
export function correctionReference(changeID: string, version: CorrectionVersion, target: CorrectionTarget, subject: string): DesignNoteReference {
  const [kind, key, child] = target;
  if (version.kind === "discover") {
    const row = kind === "outcome" ? `outcome ${key}` : "system scope";
    return { reference: `Discover v${version.revision}, ${row} (${changeID})`, quotation: subject };
  }
  if (kind === "scope" || kind === "outcome") return { reference: `Proposal revision ${version.revision}.`, quotation: "" };
  const address = workspaceURL({ kind: "change", id: changeID, proposal: {
    revision: version.revision, saved: true, walk: { kind: "flow", flowKey: key,
      path: kind === "example" ? { kind: "example", key: child } : undefined },
  } });
  const reference = `Design in view: ${address}`;
  if (kind === "step") return { reference: `${reference}\nStep key: ${child}`, quotation: subject };
  if (kind === "assumption") return { reference: `${reference}\nAssumption on step: ${child}`, quotation: target[3] };
  return { reference, quotation: subject };
}
