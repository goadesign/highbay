// Shared route, build-target, stage, draft-storage, and scroll-boundary rules for /views.
import type { QuestionDraft } from "./ui";
import { agreementKey } from "./features/build/build-model";
import { workspaceURL, type VerdictAddress, type WorkspaceAddress } from "./domain/journey";
import type {
  BuildAgreement, BuildVerificationList, ChangeCard, DesignUpdate,
  OperationName, Operations, ProposedRevision, StudioSnapshot, SubmittedBrief,
  VerificationReviewResult, WorkspaceOverview,
} from "./types";

export const sessionKey = "highbay.session";
export const channelDraftKey = "highbay.channel-draft";
export const channelReplyKey = "highbay.channel-reply";
export const channelRecipientKey = "highbay.channel-recipient";
export const dismissedYouMessageKey = "highbay.dismissed-you-message";

export type SessionStatus = "starting" | "active" | "ended" | "signed-out";
export type AgentsTab = "channel" | "terminals" | "models";
export type WorkspaceStageName = "Discover" | "Design" | "Build" | "Validate";

export type DesignNoteContext =
  | { kind: "correction" }
  | { kind: "walk"; location: string; flowKey: string }
  | { kind: "inspection"; location: string; label: "Design document" | "Contract" };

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
  | "set_aside_change"
  | "restore_set_aside_change"
  | "rebuild_from_scratch"
  | "run_checks_again";

export type BuildOperation = {
  [K in BuildAction]: { operation: K; payload: Operations[K]["request"] };
}[BuildAction];

export type AddAgreements = Operations["add_to_build"]["request"];

// BuildStartFailure retains a refused start so it can be retried with the exact saved choices.
export interface BuildStartFailure {
  request: AddAgreements;
  reason: string;
}

// VerdictRead holds the evidence for the addressed run and its own build history.
export interface VerdictRead {
  address: string;
  result: VerificationReviewResult;
  history: BuildVerificationList;
}

// SelectedChangeContent groups the brief, change card, and evaluated snapshot for an open change.
export interface SelectedChangeContent {
  brief: SubmittedBrief;
  card?: ChangeCard;
  design?: { revision: ChangeCard | ProposedRevision; snapshot: StudioSnapshot };
  earlierDesign?: StudioSnapshot;
  newerProposal?: string;
}

// followProposal keeps the current location when its subject exists in the newer design.
export function followProposal(
  address: Extract<WorkspaceAddress, { kind: "change" }>,
  revision: ChangeCard | ProposedRevision,
  snapshot: StudioSnapshot,
): WorkspaceAddress {
  const current = address.proposal;
  const next = { revision: revision.request_revision };
  if (current?.decision !== undefined && !snapshot.decisions.some((item) => item.key === current.decision) &&
    !revision.ambiguities?.some((item) => item.id === current.decision)) return { ...address, proposal: next };
  if (current?.walk?.kind === "flow") {
    const walk = current.walk;
    const flow = snapshot.flows.find((item) => item.key === walk.flowKey);
    if (flow === undefined) return { ...address, proposal: next };
    const path = walk.path;
    if (path !== undefined && (path.kind === "example"
      ? !flow.examples.some((example) => example.key === path.key)
      : !flow.branches.some((branch) => branch.label === path.key))) {
      return { ...address, proposal: { ...next, walk: { ...walk, path: undefined, tick: undefined } } };
    }
  }
  if (current?.design?.kind === "document") {
    const file = current.design.file;
    if (file !== undefined && !snapshot.design_docs.files.includes(file)) {
      return { ...address, proposal: { ...next, design: { kind: "document" } } };
    }
  }
  return { ...address, proposal: { ...current, ...next } };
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

export function storedValue(key: string): string | null {
  try {
    return window.localStorage.getItem(key);
  } catch {
    return null;
  }
}

export function saveStoredValue(key: string, value: string | null) {
  try {
    if (value === null) window.localStorage.removeItem(key);
    else window.localStorage.setItem(key, value);
  } catch {
    // A session remains usable in this tab when browser storage is unavailable.
  }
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

// proposalDecisionStorageKey ties unfinished answers to one exact change,
// revision, and decision key across focused and inline stepper views.
export function proposalDecisionStorageKey(
  changeID: string,
  revision: string | undefined,
  decisionKey: string,
): string {
  return "highbay.proposal-answer:" + JSON.stringify([changeID, revision, decisionKey]);
}

// proposalAnswerKey ties unfinished answers to the exact question the person saw.
export function proposalAnswerKey(address: WorkspaceAddress): string | null {
  if (address.kind !== "change" || address.proposal?.decision === undefined) return null;
  return proposalDecisionStorageKey(address.id, address.proposal.revision, address.proposal.decision);
}

// readProposalRevisionDrafts scans stored unfinished answers for (changeID, revision)
// so inline DecisionStepper drafts survive background revisions and reload recovery.
export function readProposalRevisionDrafts(
  changeID: string,
  revision: string | undefined,
): { choice: string; words: string }[] {
  if (revision === undefined) return [];
  const prefix = "highbay.proposal-answer:" + JSON.stringify([changeID, revision]).slice(0, -1) + ",";
  const found: { choice: string; words: string }[] = [];
  try {
    const storage = window.localStorage;
    for (let i = 0; i < storage.length; i++) {
      const key = storage.key(i);
      if (key === null || !key.startsWith(prefix)) continue;
      const draft = readProposalAnswer(key);
      if (draft.choice !== "" || draft.words !== "") found.push(draft);
    }
  } catch {
    // Storage access is optional.
  }
  return found;
}

// clearProposalRevisionDrafts removes all stored staged answers for one revision.
export function clearProposalRevisionDrafts(changeID: string, revision: string | undefined) {
  if (revision === undefined) return;
  const prefix = "highbay.proposal-answer:" + JSON.stringify([changeID, revision]).slice(0, -1) + ",";
  try {
    const storage = window.localStorage;
    const keys: string[] = [];
    for (let i = 0; i < storage.length; i++) {
      const key = storage.key(i);
      if (key !== null && key.startsWith(prefix)) keys.push(key);
    }
    for (const key of keys) storage.removeItem(key);
  } catch {
    // Storage access is optional.
  }
}

// hasUnsentProposalDraft reports whether the focused question or any inline
// stepper question on the viewed proposal revision holds an unsaved draft.
export function hasUnsentProposalDraft(
  address: WorkspaceAddress,
  inMemoryDraft: { key: string; value: { choice: string; words: string } } | null,
): boolean {
  const key = proposalAnswerKey(address);
  if (key !== null) {
    const draft = inMemoryDraft?.key === key ? inMemoryDraft.value : readProposalAnswer(key);
    if (draft.choice !== "" || draft.words !== "") return true;
  }
  return address.kind === "change" && address.proposal !== undefined &&
    readProposalRevisionDrafts(address.id, address.proposal.revision).length > 0;
}

// unsentProposalDraftText returns the focused question's draft text or any
// staged inline stepper answers for the current change revision.
export function unsentProposalDraftText(
  address: WorkspaceAddress,
  inMemoryDraft: { key: string; value: { choice: string; words: string } } | null,
): string {
  const key = proposalAnswerKey(address);
  if (key !== null) {
    const draft = inMemoryDraft?.key === key ? inMemoryDraft.value : readProposalAnswer(key);
    return draft.choice.startsWith("option:") ? draft.choice.slice("option:".length) : draft.words;
  }
  if (address.kind !== "change" || address.proposal === undefined) return "";
  return readProposalRevisionDrafts(address.id, address.proposal.revision)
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

// submittedBatchDecisionKeys returns the storage keys cleared after answer_decisions succeeds.
export function submittedBatchDecisionKeys(payload: unknown): string[] {
  if (typeof payload !== "object" || payload === null) return [];
  if (!("change_id" in payload) || typeof payload.change_id !== "string") return [];
  if (!("request_revision" in payload) || typeof payload.request_revision !== "string") return [];
  if (!("answers" in payload) || !Array.isArray(payload.answers)) return [];
  const keys: string[] = [];
  for (const item of payload.answers) {
    if (typeof item === "object" && item !== null && "decision_key" in item && typeof item.decision_key === "string") {
      keys.push(proposalDecisionStorageKey(payload.change_id, payload.request_revision, item.decision_key));
    }
  }
  return keys;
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
export function readProposalAnswer(key: string | null): QuestionDraft {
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
        return { choice: draft.choice, words: draft.words };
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
  if (address.kind !== "change" || address.proposal !== undefined) return false;
  const target = openBuild?.target_progress?.target;
  if (target !== undefined) {
    return target.agreements.some((item) => item.change_id === address.id);
  }
  return openBuild?.change_id === address.id;
}

// workspaceStageFor derives the four-step journey badge shown in the top bar.
export function workspaceStageFor(
  address: WorkspaceAddress,
  options: {
    showBuild: boolean;
    hasRefusedStart: boolean;
    hasSelectedDesign: boolean;
    projectHasChanges: boolean;
  },
): WorkspaceStageName | undefined {
  if (options.showBuild || options.hasRefusedStart) return "Build";
  if (address.kind === "verdict") return "Validate";
  if (address.kind === "change") {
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
    case "needs-you":
      return "needs-you";
    case "build":
      return "build";
    case "project-design":
      return `project-design:${address.design.kind}:${address.design.kind === "document" ? address.design.file ?? "" : ""}`;
    case "verdict":
      return `verdict:${address.id}:${address.runID}:${address.evidence?.kind ?? ""}`;
    case "change": {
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

// inspectAddressFor resolves the top-bar Inspect / Design shortcut for the current view.
export function inspectAddressFor(
  address: WorkspaceAddress,
  options: {
    showBuild: boolean;
    openBuild: WorkspaceOverview["open_build"];
    selectedDesignRevision?: string;
    verdict: VerdictRead | null;
    hasMergedChanges: boolean;
  },
): WorkspaceAddress | undefined {
  if (options.showBuild && options.openBuild !== undefined) {
    return {
      kind: "change",
      id: options.openBuild.change_id,
      proposal: { revision: options.openBuild.request_revision, saved: true, design: { kind: "overview" } },
    };
  }
  if (address.kind === "change" && options.selectedDesignRevision !== undefined) {
    return {
      kind: "change",
      id: address.id,
      proposal: { revision: options.selectedDesignRevision, saved: address.proposal?.saved, design: { kind: "overview" } },
    };
  }
  if (address.kind === "verdict" && options.verdict !== null) {
    return options.verdict.history.merged_branch?.run_id === options.verdict.result.run_id
      ? { kind: "project-design", design: { kind: "architecture" } }
      : {
          kind: "change",
          id: options.verdict.result.change_id,
          proposal: { revision: options.verdict.result.request_revision, saved: true, design: { kind: "overview" } },
        };
  }
  if (address.kind === "project-design" || (address.kind === "project" && options.hasMergedChanges)) {
    return { kind: "project-design", design: { kind: "overview" } };
  }
  return undefined;
}

// readBookmarkedVerdict loads the addressed verification run and its build history.
export async function readBookmarkedVerdict(
  current: VerdictAddress,
  signal: AbortSignal,
  request: WorkspaceRequest,
): Promise<{ ok: true; read: VerdictRead } | { ok: false; aborted: boolean; error?: string }> {
  const origin = await request("review_verification", { run_id: current.runID }, signal);
  if (signal.aborted || (!origin.ok && origin.kind === "session")) return { ok: false, aborted: true };
  if (!origin.ok) return { ok: false, aborted: false, error: origin.message };
  const run = origin.result;
  if (run.run_id !== current.runID || !run.agreements.some((agreement) => agreement.change_id === current.id)) {
    return { ok: false, aborted: false, error: "This result does not belong to the change in the link." };
  }
  const history = await request("list_target_verifications", { target_id: run.target_id }, signal);
  if (signal.aborted || (!history.ok && history.kind === "session")) return { ok: false, aborted: true };
  if (!history.ok) return { ok: false, aborted: false, error: history.message };
  let result = run;
  const selectedRun = current.evidence?.kind === "runs" ? current.evidence.runID : run.run_id;
  if (selectedRun !== run.run_id) {
    const member = history.result.runs.find((item) => item.run_id === selectedRun);
    if (member === undefined) {
      return { ok: false, aborted: false, error: "The selected check does not belong to this build." };
    }
    const evidence = await request("review_verification", { run_id: selectedRun }, signal);
    if (signal.aborted || (!evidence.ok && evidence.kind === "session")) return { ok: false, aborted: true };
    if (!evidence.ok) return { ok: false, aborted: false, error: evidence.message };
    if (evidence.result.run_id !== member.run_id || evidence.result.target_id !== member.target_id) {
      return { ok: false, aborted: false, error: "The selected check changed while it was opening." };
    }
    result = evidence.result;
  }
  return { ok: true, read: { address: workspaceURL(current), result, history: history.result } };
}

// agreementRowFor formats a confirmed agreement into a row linked to its saved overview.
export function agreementRowFor(agreement: BuildAgreement, titles: ReadonlyMap<string, string>) {
  const id = agreementKey(agreement);
  const address: WorkspaceAddress = {
    kind: "change",
    id: agreement.change_id,
    proposal: { revision: agreement.request_revision, saved: true, design: { kind: "overview" } },
  };
  return { id, title: titles.get(id) ?? "Agreement title unavailable", address };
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
  ].some((agreement) => !titles.has(agreementKey(agreement)));
}

// StageKey is the canonical lowercase stage identifier shared by live work cards
// and contextual quick-message prompt suggestions.
export type StageKey = "project" | "discover" | "design" | "build" | "validate";

// stageKeyFor maps the workspace bar's stage label to its lowercase StageKey.
export function stageKeyFor(stage: "Discover" | "Design" | "Build" | "Validate" | undefined): StageKey {
  switch (stage) {
    case "Discover": return "discover";
    case "Design": return "design";
    case "Build": return "build";
    case "Validate": return "validate";
    default: return "project";
  }
}

// resetWorkspaceScroll returns the document and stage container to the top on a stage change.
export function resetWorkspaceScroll(view: HTMLElement) {
  const scroller = document.scrollingElement ?? document.documentElement;
  if (scroller !== null) scroller.scrollTop = 0;
  if (document.body !== null) document.body.scrollTop = 0;
  view.scrollTop = 0;
  const mainStage = view.querySelector("main");
  if (mainStage !== null) mainStage.scrollTop = 0;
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
