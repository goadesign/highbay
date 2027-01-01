import { draftKey } from "../browser-storage";
import type { BriefCorrectionSubject, ProposalSource, SubmittedBrief } from "../types";
import type { DesignNoteContext, DesignNoteDraft } from "../workspace-route";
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

// proposalRefreshScope identifies the exact committed source and earlier
// revisions reviewed with this proposal revision.
export function proposalRefreshScope(changeID: string, revision: string, source: ProposalSource): string {
  return JSON.stringify([
    changeID,
    revision,
    source.project_commit,
    source.earlier_revisions.map((earlier) => [earlier.change_id, earlier.request_revision]),
  ]);
}

// proposalRefreshDraftKey keeps optional refresh instructions and pending
// retry keys bound to the exact source the person reviewed.
export function proposalRefreshDraftKey(scope: string, changeID: string, revision: string, source: ProposalSource): string {
  return draftKey(scope, "proposal-refresh-draft:") + proposalRefreshScope(changeID, revision, source);
}

// isProposalRefreshAddressKey reports whether addressKey belongs to a proposal refresh.
export function isProposalRefreshAddressKey(scope: string, addressKey: string): boolean {
  return addressKey.startsWith(draftKey(scope, "proposal-refresh-draft:"));
}

// parseProposalRefreshDraftKey decodes the exact change, revision, and project
// commit from a proposal-refresh draft key so recovery UI names the exact source.
export function parseProposalRefreshDraftKey(
  scope: string,
  addressKey: string,
): { readonly changeID: string; readonly revision: string; readonly projectCommit: string; readonly earlierCount: number } | null {
  const prefix = draftKey(scope, "proposal-refresh-draft:");
  if (!addressKey.startsWith(prefix)) return null;
  try {
    const parsed: unknown = JSON.parse(addressKey.slice(prefix.length));
    if (!Array.isArray(parsed) || parsed.length !== 4) return null;
    const [changeID, revision, projectCommit, earlier] = parsed;
    if (typeof changeID !== "string" || typeof revision !== "string" ||
      typeof projectCommit !== "string" || !Array.isArray(earlier)) return null;
    return { changeID, revision, projectCommit, earlierCount: earlier.length };
  } catch {
    return null;
  }
}

// correctionVersionPrefix groups the saved rows of one version of the request.
function correctionVersionPrefix(scope: string, changeID: string, version: CorrectionVersion): string {
  return `${correctionPrefix(scope, changeID)}${versionKey(version)}:`;
}

// matchesCorrectionRow reports whether note targets the exact change, version, and row.
export function matchesCorrectionRow(
  note: Pick<DesignNoteDraft, "changeID" | "context"> | null,
  changeID: string,
  version: CorrectionVersion,
  target: CorrectionTarget,
): boolean {
  if (note?.changeID !== changeID) return false;
  const context = note.context;
  const matchesVersion = context.kind === "correction" ? versionKey(context.version) === versionKey(version) :
    context.kind === "proposal_feedback" && context.mode === "request" && version.kind === "proposal" &&
      context.revision === version.revision;
  return matchesVersion && "target" in context && JSON.stringify(context.target) === JSON.stringify(target);
}

// rowCorrection returns the open draft only for the same change, version and row.
export function rowCorrection(note: DesignNoteDraft | null, changeID: string, version: CorrectionVersion, target: CorrectionTarget) {
  return matchesCorrectionRow(note, changeID, version, target) ? note : null;
}

// isDiscoverCorrectionAvailable reports whether BriefView can currently host a
// Discover correction or replacement editor on brief's active outcomes revision.
export function isDiscoverCorrectionAvailable(
  context: Extract<DesignNoteContext, { kind: "correction" }>,
  brief: Pick<SubmittedBrief, "outcomes" | "feedback">,
  hasDesign: boolean,
): boolean {
  const outcomes = brief.outcomes;
  if (hasDesign || outcomes === undefined || outcomes.revision !== context.version.revision) return false;
  if (context.target[0] !== "scope" && (context.target[1] < 1 || context.target[1] > outcomes.direction.outcomes.length)) {
    return false;
  }
  return context.replaces === undefined || brief.feedback?.corrections.some((item) =>
    item.correction_id === context.replaces && item.disposition.type === "pending") === true;
}

// discoverSwitchSlotKey returns the pending switch key when brief can host
// target's exact Discover row editor right now.
export function discoverSwitchSlotKey(
  switchTarget: (Pick<DesignNoteDraft, "key" | "changeID" | "context">) | null,
  brief: Pick<SubmittedBrief, "change_id" | "outcomes" | "feedback">,
  hasDesign: boolean,
  target: DiscoverCorrectionTarget,
): string | undefined {
  if (switchTarget === null || switchTarget.changeID !== brief.change_id ||
    switchTarget.context.kind !== "correction" || brief.outcomes === undefined) return undefined;
  const version: CorrectionVersion = { kind: "discover", revision: brief.outcomes.revision };
  return isDiscoverCorrectionAvailable(switchTarget.context, brief, hasDesign) &&
    matchesCorrectionRow(switchTarget, brief.change_id, version, target) ? switchTarget.key : undefined;
}

// earlierCorrectionFilter matches saved plaintext drafts and unconfirmed
// pending-request entries for this request whose revision, row, or positively
// terminal replacement target is no longer active in view.
export function earlierCorrectionFilter(
  scope: string,
  changeID: string,
  version?: CorrectionVersion,
  retiredReplacesIDs?: ReadonlySet<string>,
  refreshDraft?: string,
): (key: string) => boolean {
  const legacy = draftKey(scope, `design-note:${changeID}:`);
  const prefix = correctionPrefix(scope, changeID);
  const current = version === undefined ? undefined : correctionVersionPrefix(scope, changeID, version);
  const walk = draftKey(scope, "design-note:/views?");
  const question = draftKey(scope, "proposal-question-draft:") + `[${JSON.stringify(changeID)},`;
  const refresh = draftKey(scope, "proposal-refresh-draft:") + `[${JSON.stringify(changeID)},`;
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
    if (addressKey.startsWith(refresh)) return addressKey !== refreshDraft;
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
