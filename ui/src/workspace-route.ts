// Shared route, build-target, stage, draft-storage, and scroll-boundary rules for /views.
import type { QuestionDraft } from "./ui";
import { draftKey, saveStoredValue, storedValue } from "./browser-storage";
import { openBuildIncludesChange } from "./features/build/build-model";
import type { CorrectionTarget, CorrectionVersion } from "./domain/corrections";
import { changeRevisionKey, isProposalOverview, workspaceURL, type DesignPosition, type VerdictAddress, type WorkspaceAddress } from "./domain/journey";
import { retryableRead, type Failure } from "./transport";
import type {
  BuildAgreement, BuildVerificationList, ChangeBuild, ChangeCard, ChangeRevision, DesignUpdate,
  OperationName, Operations, ProposedRevision, StudioSnapshot, SubmittedBrief, TeamSnapshot,
  TestFindings, VerificationReviewResult, WorkspaceOverview,
} from "./types";

export const sessionKey = "highbay.session";
export const activityPreferenceKey = "highbay.activity-panel";

export type SessionStatus = "starting" | "active" | "ended" | "signed-out";
export type AgentsTab = "activity" | "channel";
export type WorkspaceStageName = "Discover" | "Design" | "Build" | "Validate";

export const decisionRemovalLabel = { keep: "Keep my choice", remove: "Let this change drop it" };

export type DesignNoteContext =
  | { kind: "correction"; version: CorrectionVersion; target: CorrectionTarget }
  | ({ kind: "proposal_feedback"; revision: string; target: CorrectionTarget } &
      ({ mode: "ask"; location: string; team: Pick<TeamSnapshot, "team" | "channel"> } | { mode: "request" }))
  | { kind: "inspection"; revision: string; saved?: true; position: Extract<DesignPosition, { kind: "document" | "contracts" }> };

export interface DesignNoteDraft {
  key: string;
  changeID: string;
  subject: string;
  words: string;
  error: string | null;
  context: DesignNoteContext;
}

export type BuildAction =
  | "add_to_build"
  | "pause_build"
  | "resume_build"
  | "finish_build_setup"
  | "start_build_workers"
  | "check_build_working_copy"
  | "verify_build_target"
  | "approve_service_startup"
  | "set_aside_change"
  | "restore_set_aside_change"
  | "rebuild_from_scratch"
  | "run_checks_again";

export type BuildOperation = {
  [K in BuildAction]: { operation: K; payload: Operations[K]["request"] };
}[BuildAction];

export type AddAgreements = Operations["add_to_build"]["request"];

// VerdictRead holds the verdict run anchored by the URL's verdict= parameter,
// the selected evidence run (which differs only when inspecting an earlier run
// inside Evidence & runs), and the build's verification history.
export interface VerdictRead {
  runKey: string;
  result: VerificationReviewResult;
  evidenceResult: VerificationReviewResult;
  history: BuildVerificationList;
}

// verdictRunKey identifies the loaded verification run independently of which
// Validate tab (Overview, Try it live, Evidence & runs) is open, preventing
// flicker when switching tabs on the same run.
export function verdictRunKey(address: VerdictAddress): string {
  const selectedRun = address.tab === "evidence" && address.evidenceRunID !== undefined
    ? address.evidenceRunID
    : address.runID;
  return JSON.stringify([address.id, address.runID, selectedRun]);
}

// verdictAgreementFor reads the addressed member from the originating run
// while evidence for another attempt loads.
export function verdictAgreementFor(address: VerdictAddress, verdict: VerdictRead | null) {
  if (verdict?.runKey !== verdictRunKey(address)) return;
  return verdict.result.agreements.find((item) => item.change_id === address.id);
}

// SelectedChangeContent groups the brief, change card, and evaluated snapshot for an open change.
export interface SelectedChangeContent {
  brief: SubmittedBrief;
  card?: ChangeCard;
  design?: {
    revision: ChangeCard | ProposedRevision;
    snapshot: StudioSnapshot;
    questionsToAnswer: ReadonlySet<string>;
    deferred: boolean;
  };
  earlierDesign?: StudioSnapshot;
  newerProposal?: string;
}

// ProposalArrival lets a completed action or a history return focus its destination when it renders.
export type ProposalArrival = {
  changeID: string;
  revision: string;
  from?: DOMRect;
} & ({ kind: "deferred" | "agreed" | "review" | "build-admitted" } |
  { kind: "discarded"; title: string; buildStartedAt: string } |
  { kind: "agreement-comparison"; agreedRevision: string });

// completedProposalArrival names a saved deferral or the discard receipt for this Build visit.
export function completedProposalArrival(
  operation: OperationName, before: WorkspaceAddress, next: WorkspaceAddress,
  proposal: SelectedChangeContent["design"], openBuild: WorkspaceOverview["open_build"], from?: DOMRect,
): ProposalArrival | undefined {
  if (before.kind !== "change" || proposal === undefined) return;
  const { request_revision: revision, summary: title } = proposal.revision;
  if (operation === "defer_proposal") return { kind: "deferred", changeID: before.id, revision, from };
  if (operation === "decline_revision" && openBuild !== undefined && showsOpenBuild(next, openBuild)) {
    return { kind: "discarded", changeID: before.id, revision, from, title, buildStartedAt: openBuild.started_at };
  }
}

// followProposal keeps the current location when its subject exists in the newer design.
export function followProposal(
  address: Extract<WorkspaceAddress, { kind: "change" }>,
  revision: ChangeCard | ProposedRevision,
  snapshot: StudioSnapshot,
): WorkspaceAddress {
  const current = address.proposal;
  const next = { revision: revision.request_revision };
  const base = { kind: "change" as const, id: address.id };
  if (current?.decision !== undefined && !snapshot.decisions.some((item) => item.key === current.decision) &&
    !revision.ambiguities?.some((item) => item.id === current.decision)) {
    return { ...base, proposal: { ...next, receipt: current.receipt } };
  }
  if (current?.walk?.kind === "flow") {
    const walk = current.walk;
    const flow = snapshot.flows.find((item) => item.key === walk.flowKey);
    if (flow === undefined) return { ...base, proposal: next };
    const path = walk.path;
    if (path !== undefined && (path.kind === "example"
      ? !flow.examples.some((example) => example.key === path.key)
      : !flow.branches.some((branch) => branch.label === path.key))) {
      return { ...base, proposal: { ...next, walk: { ...walk, path: undefined, tick: undefined } } };
    }
  }
  if (current?.design?.kind === "document") {
    const file = current.design.file;
    if (file !== undefined && !snapshot.design_docs.files.includes(file)) {
      return { ...base, proposal: { ...next, design: { kind: "document" } } };
    }
  }
  return { ...base, proposal: { ...current, ...next } };
}

// WorkspaceRequest sends one typed operation using the active browser session.
export type WorkspaceRequest = <K extends OperationName>(
  op: K,
  payload: Operations[K]["request"],
  signal?: AbortSignal,
) => ReturnType<typeof import("./transport").send<K>>;

export function browserLink(): string | null {
  return new URLSearchParams(window.location.hash.slice(1)).get("link") || null;
}

// lastDocumentEdit finds the last accepted update for a file that matches the requested state.
export function lastDocumentEdit(
  items: readonly DesignUpdate[],
  file: string,
  match: (status: DesignUpdate["status"]) => boolean,
) {
  for (let index = items.length - 1; index >= 0; index--) {
    const item = items[index];
    if (item.input.kind === "document_edit" && item.input.path === file && match(item.status)) {
      return { update_id: item.update_id, source: item.source, input: item.input, status: item.status };
    }
  }
}

// pendingDocumentEdit finds the accepted text still in progress for this file.
export function pendingDocumentEdit(items: readonly DesignUpdate[], file: string) {
  return lastDocumentEdit(
    items,
    file,
    ({ state }) => state === "pending" || state === "applying" || state === "needs_attention",
  );
}

// savedUpdateAnswers yields the choices and reply recorded by a Design update.
export function* savedUpdateAnswers(update: DesignUpdate) {
  if (update.input.kind === "answer") yield* update.input.choices;
  if (update.reply !== undefined) yield update.reply;
}

// proposalDecisionStorageKey ties unfinished answers to one exact change,
// revision, decision, and the addressed update when changing a saved answer.
export function proposalDecisionStorageKey(
  draftScope: string,
  changeID: string,
  revision: string | undefined,
  decisionKey: string,
  updateID?: string,
): string {
  const parts = [changeID, revision, decisionKey];
  if (updateID !== undefined) parts.push(updateID);
  return draftKey(draftScope, "proposal-answer:") + JSON.stringify(parts);
}

// proposalAnswerKey ties unfinished answers to the exact question the person saw.
export function proposalAnswerKey(draftScope: string, address: WorkspaceAddress): string | null {
  if (address.kind !== "change" || address.proposal?.decision === undefined) return null;
  return proposalDecisionStorageKey(draftScope, address.id, address.proposal.revision, address.proposal.decision);
}

// readProposalRevisionDrafts scans stored unfinished answers for (changeID, revision)
// so inline DecisionStepper drafts survive background revisions and reload recovery.
export function readProposalRevisionDrafts(
  draftScope: string,
  changeID: string,
  revision: string | undefined,
  updateID?: string,
): ProposalAnswerDraft[] {
  return revision === undefined ? [] : readProposalDrafts(draftScope, changeID, revision)
    .filter((draft) => draft.updateID === undefined || draft.updateID === updateID);
}

// ProposalAnswerDraft keeps the question a person was answering with the draft's storage identity.
export interface ProposalAnswerDraft extends QuestionDraft {
  key: string;
  revision: string;
  decisionKey: string;
  updateID?: string;
  question?: string;
}

// SubmittedAnswerDraft identifies the words this tab was editing when the
// person answered. Another tab may already have changed the shared value.
export type SubmittedAnswerDraft = Pick<ProposalAnswerDraft, "key" | "words">;

// carryProposalDrafts opens earlier unsent answers on the latest proposal.
// If the person has distinct drafts for one question, keep each in its own version.
function carryProposalDrafts(draftScope: string, changeID: string, revision: string): Set<string> {
  const drafts = readProposalDrafts(draftScope, changeID).filter((draft) => draft.updateID === undefined);
  const moved = new Set<string>();
  const counts = new Map<string, number>();
  for (const { decisionKey } of drafts) counts.set(decisionKey, (counts.get(decisionKey) ?? 0) + 1);
  for (const draft of drafts) {
    if (draft.revision === revision || counts.get(draft.decisionKey) !== 1) continue;
    const nextKey = proposalDecisionStorageKey(draftScope, changeID, revision, draft.decisionKey);
    const stored = storedValue(draft.key);
    if (stored === null || storedValue(nextKey) !== null) continue;
    saveStoredValue(nextKey, stored);
    if (storedValue(nextKey) === stored && storedValue(draft.key) === stored) {
      saveStoredValue(draft.key, null);
      moved.add(draft.key);
    }
  }
  return moved;
}

// readProposalDrafts verifies cached question addresses before exposing their words.
function readProposalDrafts(draftScope: string, changeID: string, revision?: string): ProposalAnswerDraft[] {
  const scope = revision === undefined ? [changeID] : [changeID, revision];
  const answers = draftKey(draftScope, "proposal-answer:");
  const prefix = answers + JSON.stringify(scope).slice(0, -1) + ",";
  const found: ProposalAnswerDraft[] = [];
  try {
    const storage = window.localStorage;
    for (let i = 0; i < storage.length; i++) {
      const key = storage.key(i);
      if (key === null || !key.startsWith(prefix)) continue;
      const parts: unknown = JSON.parse(key.slice(answers.length));
      if (!Array.isArray(parts) || (parts.length !== 3 && parts.length !== 4) ||
        typeof parts[1] !== "string" || typeof parts[2] !== "string" ||
        (parts.length === 4 && typeof parts[3] !== "string")) continue;
      const draft = readProposalAnswer(key);
      if (draft.choice !== "" || draft.words !== "") {
        found.push({
          ...draft, key, revision: parts[1], decisionKey: parts[2],
          updateID: typeof parts[3] === "string" ? parts[3] : undefined,
        });
      }
    }
  } catch {
    // Storage access is optional.
  }
  return found;
}

// hasUnsentProposalDraft reports whether the focused question or any inline
// stepper question on the viewed proposal revision holds an unsaved draft.
export function hasUnsentProposalDraft(
  draftScope: string,
  address: WorkspaceAddress,
  inMemoryDraft: { key: string; value: { choice: string; words: string } } | null,
): boolean {
  const key = proposalAnswerKey(draftScope, address);
  if (key !== null) {
    const draft = inMemoryDraft?.key === key ? inMemoryDraft.value : readProposalAnswer(key);
    if (draft.choice !== "" || draft.words !== "") return true;
  }
  return address.kind === "change" && address.proposal !== undefined &&
    readProposalRevisionDrafts(draftScope, address.id, address.proposal.revision,
      address.proposal.receipt?.kind === "update" ? address.proposal.receipt.updateID : undefined).length > 0;
}

// unsentProposalDraftText reads answers for the focused question or the exact
// proposal revision the person was reading when a new one arrived.
export function unsentProposalDraftText(
  draftScope: string,
  address: WorkspaceAddress,
  inMemoryDraft: { key: string; value: { choice: string; words: string } } | null,
  selected: SelectedChangeContent | null,
): string {
  const key = proposalAnswerKey(draftScope, address);
  if (key !== null) {
    const draft = inMemoryDraft?.key === key ? inMemoryDraft.value : readProposalAnswer(key);
    if (draft.choice.startsWith("option:")) return draft.choice.slice("option:".length);
    if (draft.words !== "") return draft.words;
  }
  if (address.kind !== "change") return "";
  const receipt = address.proposal?.receipt;
  const returnedRevision = selected?.newerProposal === undefined ? undefined : selected.earlierDesign?.request_revision;
  return readProposalRevisionDrafts(draftScope, address.id, address.proposal?.revision ?? returnedRevision,
    receipt?.kind === "update" ? receipt.updateID : undefined)
    .map((draft) => draft.choice.startsWith("option:") ? draft.choice.slice("option:".length) : draft.words)
    .filter(Boolean)
    .join("\n");
}

// reviseAnswersMessage builds the send_team_message payload for legacy ambiguity answers.
export function reviseAnswersMessage(
  changeID: string,
  requestRevision: string,
  answers: Record<string, string>,
): Operations["send_team_message"]["request"] {
  return {
    to: "guide",
    text: Object.values(answers).join("\n"),
    context: {
      type: "revise_answers",
      value: { change_id: changeID, request_revision: requestRevision, answers },
    },
  };
}

// confirmationFor sends the stored examples and answers of the proposal the owner selected.
export function confirmationFor(
  changeID: string,
  revision: ChangeCard | ProposedRevision,
): Operations["confirm_intent"]["request"] {
  return {
    change_id: changeID,
    request_revision: revision.request_revision,
    answers: revision.draft_answers ?? {},
    examples: revision.examples,
  };
}

// readProposalAnswer validates the browser's saved draft before using it in the question.
export function readProposalAnswer(key: string | null): QuestionDraft & { question?: string } {
  const stored = key === null ? null : storedValue(key);
  if (stored !== null) {
    try {
      const draft: unknown = JSON.parse(stored);
      if (
        draft !== null &&
        typeof draft === "object" &&
        "choice" in draft &&
        "words" in draft &&
        typeof draft.choice === "string" &&
        typeof draft.words === "string"
      ) {
        return {
          choice: draft.choice, words: draft.words,
          question: "question" in draft && typeof draft.question === "string" ? draft.question : undefined,
        };
      }
    } catch {
      // An incomplete browser draft cannot supply an answer.
    }
  }
  return { choice: "", words: "" };
}

// verdictAt selects the exact waiting run and agreement without displacing a newer proposal.
export function verdictAt(
  address: WorkspaceAddress,
  card: ChangeCard,
  waiting: WorkspaceOverview["waiting"],
) {
  if (address.kind === "change" && (address.proposal !== undefined || card.proposed_revision !== undefined)) {
    return undefined;
  }
  if (address.kind !== "change" && address.kind !== "verdict") return undefined;
  const match = waiting.find(
    ({ request }) =>
      request.type === "verdict" &&
      request.value.change_id === address.id &&
      request.value.request_revision === card.request_revision &&
      (address.kind !== "verdict" || request.value.run_id === address.runID),
  );
  return match?.request.type === "verdict" ? match.request.value : undefined;
}

// buildVerdictAddress opens the passing result that Needs you can approve.
// When there is no approval to act on, it opens the newest completed attempt.
export function buildVerdictAddress(
  openBuild: WorkspaceOverview["open_build"],
  waiting: WorkspaceOverview["waiting"],
): VerdictAddress | undefined {
  if (openBuild?.target_progress === undefined) return undefined;
  const progress = openBuild.target_progress;
  const pending = waiting.find(({ request }) =>
    request.type === "verdict" && request.value.target_id === progress.target.id)?.request;
  const latest = progress.verification?.latest_attempt;
  const runID = pending?.type === "verdict" ? pending.value.run_id
    : latest?.state !== "running" ? latest?.run_id : undefined;
  return runID === undefined ? undefined : { kind: "verdict", id: openBuild.change_id, runID };
}

// addressForBuildTarget keeps single-agreement builds on their canonical ?change=<id> URL.
export function addressForBuildTarget(agreements: readonly BuildAgreement[]): WorkspaceAddress {
  return agreements.length === 1 ? { kind: "change", id: agreements[0].change_id } : { kind: "build" };
}

// showsOpenBuild is the single predicate deciding whether an address displays the active Build.
export function showsOpenBuild(
  address: WorkspaceAddress,
  openBuild: WorkspaceOverview["open_build"],
): boolean {
  if (address.kind === "build") return true;
  if (address.kind !== "change" || address.discover === true || address.proposal !== undefined) return false;
  return openBuildIncludesChange(openBuild, address.id);
}

// workspaceStageFor derives the four-step journey badge shown in the top bar.
export function workspaceStageFor(
  address: WorkspaceAddress,
  options: {
    showBuild: boolean;
    hasSelectedDesign: boolean;
    projectHasChanges: boolean;
  },
): WorkspaceStageName | undefined {
  if (options.showBuild || address.kind === "build-requests") return "Build";
  if (address.kind === "verdict") return "Validate";
  if (address.kind === "change") {
    if (address.discover === true) return "Discover";
    return address.proposal !== undefined || options.hasSelectedDesign ? "Design" : "Discover";
  }
  if (address.kind === "project" && !options.projectHasChanges) return "Discover";
  return undefined;
}

// stageScrollKey changes whenever the user or live server transitions to a new stage or subject,
// while staying stable across in-place refreshes and step/case switches inside one flow walk.
export function stageScrollKey(
  address: WorkspaceAddress,
  stage: WorkspaceStageName | undefined,
  showBuild: boolean,
): string {
  if (showBuild) return "build";
  switch (address.kind) {
    case "project":
      return stage === "Discover" ? "start" : "project";
    case "build":
      return "build";
    case "build-requests":
      return "build-requests";
    case "project-design": {
      const design = address.design;
      return `project-design:${design?.kind ?? "current"}:${design?.kind === "document" ? design.file ?? "" : ""}`;
    }
    case "verdict":
      return `verdict:${address.id}:${address.runID}:${address.tab ?? "overview"}`;
    case "change": {
      if (address.discover === true) return `discover:${address.id}`;
      const proposal = address.proposal;
      if (proposal?.walk !== undefined) {
        const flowKey = proposal.walk.kind === "flow" ? proposal.walk.flowKey : "";
        return `walk:${address.id}:${proposal.revision}:${proposal.walk.kind}:${flowKey}`;
      }
      if (proposal?.design !== undefined) {
        const file = proposal.design.kind === "document" ? proposal.design.file ?? "" : "";
        return `inspect:${address.id}:${proposal.revision}:${proposal.design.kind}:${file}`;
      }
      if (proposal?.decision !== undefined) {
        return `question:${address.id}:${proposal.revision}:${proposal.decision}`;
      }
      return `${stage ?? "change"}:${address.id}:${proposal?.revision ?? ""}`;
    }
  }
}

// selectedDesignRevisionFor returns the single known design revision for a
// change across its loaded snapshot, card, or workspace proposal summary.
export function selectedDesignRevisionFor(
  selected: SelectedChangeContent | null | undefined,
  readyProposals: WorkspaceOverview["ready_proposals"],
  changeID: string | null | undefined,
): string | undefined {
  return selected?.design?.revision.request_revision ??
    selected?.card?.proposed_revision?.request_revision ??
    selected?.card?.request_revision ??
    (changeID === null || changeID === undefined
      ? undefined
      : readyProposals.find((item) => item.change_id === changeID)?.request_revision);
}

// workspaceStageAddressesFor resolves clickable top-bar Discover, Design, Build,
// and Validate links for whichever stages are reachable on the current change.
export function workspaceStageAddressesFor(
  address: WorkspaceAddress,
  options: {
    showBuild: boolean;
    openBuild: WorkspaceOverview["open_build"];
    waiting: WorkspaceOverview["waiting"];
    merged?: WorkspaceOverview["merged"];
    selectedDesignRevision?: string;
    verdict: VerdictRead | null;
    buildAddress: WorkspaceAddress;
    buildVerdict?: VerdictAddress;
  },
): Partial<Record<WorkspaceStageName, WorkspaceAddress>> {
  const { openBuild, waiting, merged = [], selectedDesignRevision, verdict, buildAddress, buildVerdict } = options;
  const links: Partial<Record<WorkspaceStageName, WorkspaceAddress>> = {};
  const changeID = address.kind === "change"
    ? address.id
    : address.kind === "verdict"
      ? address.id
      : options.showBuild
        ? openBuild?.change_id
        : undefined;

  if (changeID !== undefined) {
    links.Discover = { kind: "change", id: changeID, discover: true };
  }

  const targetAgreements = openBuild?.target_progress?.target.agreements;
  const memberAgreement = address.kind === "change"
    ? targetAgreements?.find((item) => item.change_id === address.id)
    : undefined;

  // Design target: prefer the explicitly addressed change member (including its
  // saved agreement revision inside a multi-agreement build), falling back to
  // the open build's primary agreement only when no member is addressed.
  if (address.kind === "verdict" && verdict !== null) {
    const verdictAgreement = verdictAgreementFor(address, verdict);
    links.Design = {
      kind: "change",
      id: verdictAgreement?.change_id ?? verdict.result.change_id,
      proposal: {
        revision: verdictAgreement?.request_revision ?? verdict.result.request_revision,
        saved: true,
        design: { kind: "overview" },
      },
    };
  } else if (options.showBuild && memberAgreement !== undefined) {
    links.Design = {
      kind: "change",
      id: memberAgreement.change_id,
      proposal: { revision: memberAgreement.request_revision, saved: true, design: { kind: "overview" } },
    };
  } else if (address.kind === "change" && selectedDesignRevision !== undefined) {
    links.Design = {
      kind: "change",
      id: address.id,
      proposal: { revision: selectedDesignRevision, saved: address.proposal?.saved },
    };
  } else if (options.showBuild && openBuild !== undefined) {
    links.Design = {
      kind: "change",
      id: openBuild.change_id,
      proposal: { revision: openBuild.request_revision, saved: true, design: { kind: "overview" } },
    };
  }

  // Build target: reachable whenever the active change belongs to the open build.
  const inOpenBuild = openBuild !== undefined && (
    address.kind === "build" ||
    (changeID !== undefined && (
      openBuild.change_id === changeID ||
      targetAgreements?.some((item) => item.change_id === changeID) === true
    ))
  );
  if (inOpenBuild) {
    links.Build = buildAddress;
  }

  // Validate target: reachable when viewing a verdict or a finished run exists for this change/build.
  if (address.kind === "verdict") {
    links.Validate = { kind: "verdict", id: address.id, runID: address.runID };
  } else if (inOpenBuild && buildVerdict !== undefined) {
    links.Validate = buildVerdict;
  } else if (changeID !== undefined) {
    const waitingVerdict = waiting.find((item) =>
      item.request.type === "verdict" && item.request.value.change_id === changeID,
    );
    if (waitingVerdict?.request.type === "verdict") {
      links.Validate = { kind: "verdict", id: changeID, runID: waitingVerdict.request.value.run_id };
    } else {
      const mergedVerdict = merged.find((item) => item.change_id === changeID);
      if (mergedVerdict !== undefined) {
        links.Validate = { kind: "verdict", id: changeID, runID: mergedVerdict.run_id };
      }
    }
  }

  return links;
}

// readOpenBuild loads the active build details, its agreed StudioSnapshot, and
// any matching test-writer findings for the current target.
export async function readOpenBuild(
  openBuild: NonNullable<WorkspaceOverview["open_build"]>,
  cachedDesign: { targetID: string; snapshot: StudioSnapshot } | null,
  signal: AbortSignal,
  request: WorkspaceRequest,
): Promise<
  | { aborted: true }
  | {
    aborted: false;
    buildDetails: ChangeBuild["build"] | null;
    buildDesign: { targetID: string; snapshot: StudioSnapshot } | null;
    testFindings: TestFindings | null;
    testFindingsError?: string;
    subjectError: string | null;
  }
> {
  const targetID = openBuild.target_progress?.target.id;
  const [read, design] = await Promise.all([
    openBuild.target_progress === undefined ? null : request("get_build", { change_id: openBuild.change_id }, signal),
    targetID === undefined || cachedDesign?.targetID === targetID ? null : request("get_studio_snapshot", {
      change_id: openBuild.change_id, request_revision: openBuild.request_revision,
    }, signal),
  ]);
  if (signal.aborted || (read !== null && !read.ok && read.kind === "session")) return { aborted: true };
  let nextDesign = cachedDesign;
  if (design !== null && targetID !== undefined) {
    if (!design.ok && design.kind === "session") return { aborted: true };
    nextDesign = design.ok && design.result.subject_kind === "confirmed" &&
      design.result.change_id === openBuild.change_id && design.result.request_revision === openBuild.request_revision
      ? { targetID, snapshot: design.result } : null;
  }
  const saved = read?.ok ? read.result.build : null;
  const testReport = saved?.state === "started" && targetID !== undefined &&
    saved.target_progress?.target.id === targetID && saved.test_writer.tests.state === "needs_changes" ? saved : null;
  const found = testReport === null ? null : await request("get_test_findings", { change_id: openBuild.change_id }, signal);
  if (signal.aborted || (found !== null && !found.ok && found.kind === "session")) return { aborted: true };
  let findings: TestFindings | null = null;
  let findingsError: string | undefined;
  if (testReport !== null && found !== null) {
    const check = testReport.test_writer.tests;
    if (found.ok && found.result.change_id === openBuild.change_id && found.result.request_revision === testReport.request_revision &&
      found.result.started_at === testReport.started_at && found.result.report === testReport.test_writer.report &&
      check.state === "needs_changes" && found.result.checked_at === check.checked_at) {
      findings = found.result;
    } else if (found.ok) {
      findingsError = "The test report changed while opening its findings.";
    } else {
      const name = found.body?.name;
      findingsError = name === "not_found" || name === "conflict"
        ? "These test findings are no longer available."
        : found.message;
    }
  }
  const subjectError = read === null || read.ok ? null
    : read.body?.name === "not_found" ? "Highbay could not find the request for this build."
    : read.message;
  return {
    aborted: false,
    buildDetails: saved,
    buildDesign: nextDesign,
    testFindings: findings,
    testFindingsError: findingsError,
    subjectError,
  };
}

// readBookmarkedVerdict loads the addressed verification run and its build history.
export async function readBookmarkedVerdict(
  current: VerdictAddress,
  signal: AbortSignal,
  request: WorkspaceRequest,
  openBuild?: WorkspaceOverview["open_build"],
): Promise<{ ok: true; read: VerdictRead } | { ok: false; aborted: boolean; error?: string }> {
  const origin = await request("review_verification", { run_id: current.runID }, signal);
  if (signal.aborted || (!origin.ok && origin.kind === "session")) return { ok: false, aborted: true };
  if (!origin.ok) return { ok: false, aborted: false, error: verificationReadError(origin) };
  let run = origin.result;
  if (run.run_id !== current.runID || !run.agreements.some((agreement) => agreement.change_id === current.id)) {
    return { ok: false, aborted: false, error: "This result belongs to a different request." };
  }
  const history = await request("list_target_verifications", { target_id: run.target_id }, signal);
  if (signal.aborted || (!history.ok && history.kind === "session")) return { ok: false, aborted: true };
  if (!history.ok) {
    let error = history.message;
    switch (history.body?.name) {
      case "not_found":
        error = "Highbay could not find the build for this verification result.";
        break;
      case "unavailable":
        error = "Highbay could not read this build's verification history.";
        break;
    }
    return { ok: false, aborted: false, error };
  }
  const attempt = openBuild?.target_progress?.verification?.latest_attempt;
  // A link to a saved approval must still open its exact record after a rerun.
  if ((current.tab === undefined || current.tab === "overview") && attempt !== undefined &&
      history.result.current_target_id === run.target_id && attempt.target_id === run.target_id &&
      history.result.merged_branch?.run_id !== run.run_id && attempt.run_id !== run.run_id &&
      run.review.approval.state !== "recorded" && run.review.approval.state !== "unverified") {
    const latest = await request("review_verification", { run_id: attempt.run_id }, signal);
    if (signal.aborted || (!latest.ok && latest.kind === "session")) return { ok: false, aborted: true };
    if (!latest.ok) return { ok: false, aborted: false, error: verificationReadError(latest) };
    if (latest.result.run_id !== attempt.run_id || latest.result.target_id !== run.target_id ||
        !latest.result.agreements.some(item => item.change_id === current.id)) {
      return { ok: false, aborted: false, error: "The current check belongs to a different request or build." };
    }
    run = latest.result;
  }
  let evidenceResult = run;
  const selectedRun = current.tab === "evidence" && current.evidenceRunID !== undefined
    ? current.evidenceRunID
    : run.run_id;
  if (selectedRun !== run.run_id) {
    const member = history.result.runs.find((item) => item.run_id === selectedRun);
    if (member === undefined) {
      return { ok: false, aborted: false, error: "The selected check does not belong to this build." };
    }
    const evidence = await request("review_verification", { run_id: selectedRun }, signal);
    if (signal.aborted || (!evidence.ok && evidence.kind === "session")) return { ok: false, aborted: true };
    if (!evidence.ok) return { ok: false, aborted: false, error: verificationReadError(evidence) };
    if (evidence.result.run_id !== member.run_id || evidence.result.target_id !== member.target_id) {
      return { ok: false, aborted: false, error: "The selected check changed while it was opening." };
    }
    evidenceResult = evidence.result;
  }
  return { ok: true, read: { runKey: verdictRunKey(current), result: run, evidenceResult, history: history.result } };
}

// verificationReadError explains a missing result from either verification
// read while retaining the details of other failures.
function verificationReadError(failure: Failure): string {
  return failure.body?.name === "not_found"
    ? "Highbay could not find this verification result."
    : failure.message;
}

// readSelectedChange loads the submitted brief, Change Card, and evaluated
// StudioSnapshot for a change address while preserving active edits on older revisions.
export async function readSelectedChange(
  current: Extract<WorkspaceAddress, { kind: "change" }>,
  latest: WorkspaceOverview,
  existing: SelectedChangeContent | null,
  signal: AbortSignal,
  request: WorkspaceRequest,
  options: {
    draftScope: string;
    editingProposal: (address: WorkspaceAddress) => boolean;
    returnedOverviewRevision?: string;
    returningToDesignReading?: (readingKey?: string) => boolean;
    observeUpdates: (changeID: string, items: readonly DesignUpdate[]) => void;
  },
): Promise<
  | { kind: "aborted" }
  | { kind: "outdated" }
  | { kind: "retry"; message: string }
  | { kind: "verdict"; changeID: string; runID: string }
  | {
    kind: "ok"; selected?: SelectedChangeContent; subjectError: string | null;
    followAddress?: WorkspaceAddress; carriedDrafts?: ReadonlySet<string>;
  }
> {
  if (latest.unreadable.some((item) => item.change_id === current.id)) {
    return { kind: "ok", subjectError: "Retry or ask the Architect to check the saved design." };
  }
  const returnedRevision = options.returnedOverviewRevision;
  const opened: typeof current.proposal = current.proposal ?? (returnedRevision === undefined ? undefined : { revision: returnedRevision });
  const hasProposal = opened !== undefined ||
    latest.designing.some((item) => item.change_id === current.id && item.state === "proposal") ||
    latest.merged.some((item) => item.change_id === current.id) ||
    latest.agreement_summaries.some((item) => item.change_id === current.id);
  const [briefRead, proposal] = await Promise.all([
    request("read_submitted_brief", { change_id: current.id }, signal),
    hasProposal ? request("get_change", { change_id: current.id }, signal) : null,
  ]);
  if (signal.aborted) return { kind: "aborted" };
  const issue = !briefRead.ok ? briefRead : proposal !== null && !proposal.ok ? proposal : null;
  if (issue !== null && retryableRead(issue)) return { kind: "retry", message: issue.message };
  if (issue?.kind === "session") return { kind: "aborted" };
  if (!briefRead.ok) {
    const subjectError = briefRead.body?.name === "not_found"
      ? "Highbay could not find a saved request at this link."
      : briefRead.message;
    return { kind: "ok", subjectError };
  }
  const missingDesign = "Highbay could not find a saved design for this request.";
  if (proposal !== null && !proposal.ok) {
    return { kind: "ok", subjectError: proposal.body?.name === "not_found" ? missingDesign : proposal.message };
  }
  if (proposal === null) return { kind: "ok", selected: { brief: briefRead.result }, subjectError: null };

  const card = proposal.result;
  const workspaceProposal = latest.designing.find((item) => item.state === "proposal" && item.change_id === current.id);
  const savedProposal = card.proposed_revision ?? (card.status === "needs_confirmation" ? card : undefined);
  // An ordinary revision can land between the two reads. Keep the previous
  // view until the workspace and Change Card describe the same live proposal.
  if (opened?.saved !== true && workspaceProposal?.request_revision !== savedProposal?.request_revision) {
    return { kind: "outdated" };
  }
  options.observeUpdates(card.change_id, card.design_updates?.items ?? []);
  if (current.discover === true) {
    return { kind: "ok", selected: { brief: briefRead.result, card }, subjectError: null };
  }
  const pendingVerdict = verdictAt(current, card, latest.waiting);
  if (pendingVerdict !== undefined) {
    return { kind: "verdict", changeID: pendingVerdict.change_id, runID: pendingVerdict.run_id };
  }
  const published = savedProposal ?? card;
  const changed = opened !== undefined && opened.revision !== published.request_revision;
  // When returning from a reading link, keep the revision that held the link.
  // An earlier Overview with unsent work still follows the draft recovery path.
  const openedReference = opened?.design?.kind === "document" && opened.design.repositoryCommit !== undefined;
  const walkReading = opened?.walk === undefined ? undefined : workspaceURL({
    kind: "change", id: current.id, proposal: { revision: opened.revision, walk: opened.walk },
  });
  const returningToOverview = opened !== undefined && isProposalOverview(opened) &&
    options.returningToDesignReading?.(changeRevisionKey({ change_id: current.id, request_revision: opened.revision })) === true;
  const readingAddress = current.proposal === undefined && opened !== undefined
    ? { ...current, proposal: opened } : current;
  const pinEarlierDesign = changed && !opened.saved && (
    openedReference || options.returningToDesignReading?.(walkReading) === true ||
    (returningToOverview && !options.editingProposal(readingAddress))
  );
  const keepDraft = () => changed && !opened.saved && !pinEarlierDesign && options.editingProposal(readingAddress);
  const retain = existing?.brief.change_id === current.id &&
    existing.design?.revision.request_revision === opened?.revision ? existing : null;
  if (keepDraft() && retain !== null) {
    return { kind: "ok", selected: { ...retain, card, newerProposal: published.request_revision }, subjectError: null };
  }
  const requested = changed && (opened.saved || pinEarlierDesign || keepDraft())
    ? opened.revision : published.request_revision;
  const snapshot = await request("get_studio_snapshot", {
    change_id: current.id, request_revision: requested,
  }, signal);
  if (signal.aborted || (!snapshot.ok && snapshot.kind === "session")) return { kind: "aborted" };
  if (!snapshot.ok && retryableRead(snapshot)) return { kind: "retry", message: snapshot.message };
  const resolved = snapshot.ok && snapshot.result.request_revision === requested ? snapshot.result : undefined;
  if (keepDraft()) {
    const earlierDesign = requested === opened?.revision ? resolved : undefined;
    return {
      kind: "ok",
      selected: { ...(retain ?? { brief: briefRead.result, earlierDesign }), card, newerProposal: published.request_revision },
      subjectError: null,
    };
  }
  if (resolved === undefined) {
    if (snapshot.ok) return { kind: "ok", subjectError: "The design changed while you were opening it." };
    let subjectError = snapshot.message;
    switch (snapshot.body?.name) {
      case "not_found":
        subjectError = missingDesign;
        break;
      case "conflict":
        return {
          kind: "ok",
          selected: { ...(retain ?? { brief: briefRead.result }), card },
          subjectError: "This link points to a design version that Highbay could not find.",
        };
    }
    return { kind: "ok", subjectError };
  }
  const revision = requested === published.request_revision ? published :
    requested === card.request_revision ? card : undefined;
  // Keep answerability with the revision it described. A refreshed workspace
  // can list a newer revision while the previous question remains open.
  const deferral = workspaceProposal?.request_revision === requested ? workspaceProposal.deferral : undefined;
  const questionsToAnswer = new Set(deferral?.question_keys ?? latest.waiting.flatMap(({ request }) =>
    request.type === "question" && request.value.change_id === current.id &&
      request.value.request_revision === requested ? [request.value.decision_key] : []));
  const nextSelected: SelectedChangeContent = revision === undefined
    ? { brief: briefRead.result, card, earlierDesign: resolved }
    : { brief: briefRead.result, card, design: { revision, snapshot: resolved, questionsToAnswer, deferred: deferral !== undefined } };
  const followAddress = pinEarlierDesign
    ? { ...current, proposal: { ...opened, saved: true } } satisfies WorkspaceAddress
    : changed && !opened.saved ? followProposal(current, published, resolved) : undefined;
  const carriedDrafts = requested === published.request_revision && !opened?.saved &&
    existing?.design?.revision.request_revision !== requested ? carryProposalDrafts(options.draftScope, current.id, requested) : undefined;
  return { kind: "ok", selected: nextSelected, subjectError: null, followAddress, carriedDrafts };
}

// agreementRowFor formats a confirmed agreement into a row linked to its saved overview.
export function agreementRowFor(agreement: BuildAgreement, titles: ReadonlyMap<string, string>) {
  const id = changeRevisionKey(agreement);
  const address: WorkspaceAddress = {
    kind: "change",
    id: agreement.change_id,
    proposal: { revision: agreement.request_revision, saved: true, design: { kind: "overview" } },
  };
  return { id, title: titles.get(id) ?? "Request title unavailable", address };
}

// hasMissingAgreementTitle reports whether any active, queued, or mergeable
// agreement is missing its title in workspace.agreement_summaries.
export function hasMissingAgreementTitle(
  workspace: WorkspaceOverview,
  targetAgreements: readonly BuildAgreement[] | undefined,
  titles: ReadonlyMap<string, string>,
): boolean {
  return [
    ...(targetAgreements ?? []), ...workspace.waiting_agreements, ...workspace.preparing_agreements,
    ...workspace.set_aside_agreements, ...workspace.ready_agreements,
    ...workspace.checkable_merges.flatMap((merge) => merge.agreements),
  ].some((agreement) => !titles.has(changeRevisionKey(agreement)));
}

// StageKey is the canonical lowercase stage identifier shared by live work cards
// and contextual quick-message prompt suggestions.
export type StageKey = "project" | "discover" | "design" | "build" | "validate";

export function stageKeyFor(stage: "Discover" | "Design" | "Build" | "Validate" | undefined): StageKey {
  switch (stage) {
    case "Discover": return "discover";
    case "Design": return "design";
    case "Build": return "build";
    case "Validate": return "validate";
    default: return "project";
  }
}

// collectPendingConfirmations loads pending predecessor proposals and verifies
// each revision still matches what the owner reviewed before confirming.
export async function collectPendingConfirmations(
  pending: readonly ChangeRevision[],
  request: WorkspaceRequest,
): Promise<
  | { ok: true; confirmations: Operations["confirm_intent"]["request"][] }
  | { ok: false; message: string }
> {
  const cards = await Promise.all(pending.map((ref) => request("get_change", { change_id: ref.change_id })));
  const confirmations: Operations["confirm_intent"]["request"][] = [];
  for (const [index, card] of cards.entries()) {
    const expected = pending[index];
    if (!card.ok) return { ok: false, message: card.message };
    const proposed = card.result.proposed_revision ?? (card.result.status === "needs_confirmation" ? card.result : undefined);
    if (proposed === undefined || card.result.change_id !== expected.change_id || proposed.request_revision !== expected.request_revision) {
      return { ok: false, message: "An earlier proposal changed. Review the current proposals before agreeing." };
    }
    confirmations.push(confirmationFor(expected.change_id, proposed));
  }
  return { ok: true, confirmations };
}

// buildWorkspaceAgreementLists derives the included, waiting, preparing, and
// set-aside build membership rows from the saved workspace overview.
export function buildWorkspaceAgreementLists(
  workspace: WorkspaceOverview,
  agreementTitles: ReadonlyMap<string, string>,
  missingAgreementTitle: boolean,
  onSetAside: (targetID: string, agreement: BuildAgreement) => void,
  onRestore: (agreement: BuildAgreement) => void,
) {
  const agreementRow = (agreement: BuildAgreement) => agreementRowFor(agreement, agreementTitles);
  const activeTarget = workspace.open_build?.target_progress?.target;
  const readyKeys = new Set(workspace.ready_agreements.map(changeRevisionKey));
  return {
    agreementRow,
    included: activeTarget === undefined ? [] : activeTarget.agreements.map((agreement) => ({
      ...agreementRow(agreement),
      setAside: missingAgreementTitle ? undefined : () => onSetAside(activeTarget.id, agreement),
    })),
    waitingAgreements: workspace.waiting_agreements.map((agreement) => ({
      ...agreementRow(agreement),
      detail: workspace.ready_agreements.length < workspace.waiting_agreements.length && readyKeys.has(changeRevisionKey(agreement))
        ? "Ready to add" : undefined,
    })),
    preparingAgreements: workspace.preparing_agreements.map(agreementRow),
    setAsideAgreements: workspace.set_aside_agreements.map((agreement) => ({
      ...agreementRow(agreement),
      restore: () => onRestore(agreement),
    })),
  };
}

// browserPause lets a hidden tab or an ended session interrupt a wait.
export function browserPause(ms: number, signal: AbortSignal): Promise<void> {
  if (signal.aborted) return Promise.resolve();
  return new Promise((resolve) => {
    function done() {
      window.clearTimeout(timer);
      signal.removeEventListener("abort", done);
      resolve();
    }
    const timer = window.setTimeout(done, ms);
    signal.addEventListener("abort", done);
  });
}
