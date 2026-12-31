// Shared route, build-target, stage, draft-storage, and scroll-boundary rules for /views.
import { saveStoredValue, storedValue } from "./browser-storage";
import { openBuildIncludesChange } from "./features/build/build-model";
import type { CorrectionTarget, CorrectionVersion, DiscoverCorrectionTarget } from "./domain/corrections";
import type { DesignNoteStorageState, PendingDesignNoteAttempt } from "./domain/design-note-storage";
import { designReadFailure, type SubjectReadError } from "./domain/subject-read";
import { addressFromURL, changeRevisionKey, isProposalOverview, workspaceURL, type DesignPosition, type VerdictAddress, type WorkspaceAddress } from "./domain/journey";
import { proposalReadyToWalk } from "./domain/roles";
import { retryableRead, type Failure } from "./transport";
import type { ActionAvailability } from "./ui";
import type {
  BuildAgreement, BuildVerificationList, ChangeBuild, ChangeCard, ChangeRevision, DecisionSubmission, DesignUpdate,
  OperationName, Operations, ProposedRevision, StudioSnapshot, SubmittedBrief, TeamSnapshot,
  TestFindings, VerificationReviewResult, WorkspaceOverview,
} from "./types";

export const sessionKey = "highbay.session";
export const activityPreferenceKey = "highbay.activity-panel";

export type SessionStatus = "starting" | "active" | "ended" | "signed-out";
// The workspace session decides whether actions can run: "reconnecting" while
// an active session waits for its next fresh read, "unavailable" once another
// tab replaced it. Buttons map it through the shared ActionAvailability.
export type WorkspaceActionAvailability = ActionAvailability;
export type AgentsTab = "activity" | "channel";
export type WorkspaceStageName = "Discover" | "Design" | "Build" | "Validate";

export type DesignNoteContext =
  | { kind: "correction"; version: Extract<CorrectionVersion, { kind: "discover" }>;
      target: DiscoverCorrectionTarget; replaces?: string }
  | ({ kind: "proposal_feedback"; revision: string; target: CorrectionTarget } &
      ({ mode: "ask"; location: string; team: Pick<TeamSnapshot, "team" | "channel"> } | { mode: "request" }))
  | { kind: "inspection"; revision: string; saved?: true; position: Extract<DesignPosition, { kind: "document" | "contracts" }> };

// PendingDesignNoteOpen holds the editor the person asked to switch to while
// confirming whether to keep, copy, or discard unsaved words in the open note.
export interface PendingDesignNoteOpen {
  changeID: string;
  subject: string;
  context: DesignNoteContext;
  initialWords: string;
}

// UnbackedDesignNoteSend stages an idempotent send whose retry ID could not be
// saved to browser storage so the person can cancel (safe default) or Send anyway.
export interface UnbackedDesignNoteSend {
  readonly id: string;
  readonly words: string;
}

// DesignNoteCloseLoss snapshots the exact draft text and unconfirmed tab copies
// at risk when a close or switch guard opened so confirm rechecks live.
export interface DesignNoteCloseLoss {
  readonly draftAtRisk: boolean;
  readonly unbackedIDs: readonly string[];
}

// DesignNoteCloseGuardState holds an active close or switch confirmation so
// every caller reads one cohesive guard state instead of separate booleans.
export interface DesignNoteCloseGuardState {
  readonly loss: DesignNoteCloseLoss;
  readonly pendingOpen?: PendingDesignNoteOpen;
}

export interface DesignNoteDraft extends DesignNoteStorageState {
  key: string;
  changeID: string;
  subject: string;
  words: string;
  // initialWords is the server-supplied baseline passed when opening (such as
  // Replace correction's already-saved wording), never a loaded browser draft.
  readonly initialWords: string;
  error: string | null;
  // errorHint adds the next-step send instruction only when the send action is visible and available.
  errorHint?: string;
  context: DesignNoteContext;
  // pendingAttempts holds unresolved durable and in-tab-only idempotent sends for this exact address.
  pendingAttempts?: readonly PendingDesignNoteAttempt[];
  // unbackedConfirm asks the person to Cancel or Send anyway when browser storage blocked saving a retry ID.
  unbackedConfirm?: UnbackedDesignNoteSend;
  // closeGuard asks the person to copy or confirm before closing or switching away from at-risk text.
  closeGuard?: DesignNoteCloseGuardState;
  // closePromptTick increments on every close, switch, keep-editing, or unbacked-send prompt so focus moves cleanly.
  closePromptTick?: number;
}

// designNoteReturnState checks whether an open note's real editor is currently
// mounted on address, or returns the live route that can reopen and focus it.
// Superseded revisions, removed targets, and missing changes return no route.
export function designNoteReturnState(
  note: Pick<DesignNoteDraft, "changeID" | "context"> | null,
  address: WorkspaceAddress,
  card: ChangeCard | undefined,
  selected: SelectedChangeContent | null,
  workspace: Pick<WorkspaceOverview, "designing" | "ready_proposals">,
): { readonly visibleHere: boolean; readonly returnAddress?: WorkspaceAddress } {
  if (note === null || note.context.kind === "inspection") return { visibleHere: true };
  const { changeID, context } = note;
  const onOwnerChange = selected?.brief.change_id === changeID;
  if (context.kind === "correction") {
    const destination: WorkspaceAddress = { kind: "change", id: changeID, discover: true };
    if (onOwnerChange) {
      const outcomes = selected.brief.outcomes;
      const targetOK = outcomes !== undefined && outcomes.revision === context.version.revision &&
        (context.target[0] === "scope" || (context.target[1] >= 1 && context.target[1] <= outcomes.direction.outcomes.length));
      if (!targetOK) return { visibleHere: false };
      const onDiscover = address.kind === "change" && address.id === changeID &&
        (address.discover === true || (selected.design === undefined && selected.earlierDesign === undefined));
      return onDiscover ? { visibleHere: true } : { visibleHere: false, returnAddress: destination };
    }
    const exists = card?.change_id === changeID ||
      workspace.designing.some((item) => item.change_id === changeID) ||
      workspace.ready_proposals.some((item) => item.change_id === changeID);
    return exists ? { visibleHere: false, returnAddress: destination } : { visibleHere: false };
  }
  const ownerLatest = changeID === card?.change_id
    ? (card.proposed_revision?.request_revision ?? card.request_revision)
    : (workspace.designing.find((item) => item.change_id === changeID)?.request_revision ??
      workspace.ready_proposals.find((item) => item.change_id === changeID)?.request_revision);
  if (ownerLatest !== context.revision) return { visibleHere: false };
  let returnWalk: Extract<WorkspaceAddress, { kind: "change"; discover?: undefined }>["proposal"] extends infer P
    ? P extends { walk?: infer W } ? W : undefined : undefined;
  if (context.mode === "ask") {
    const queryIndex = context.location.indexOf("?");
    const parsedAsk = queryIndex < 0 ? undefined : addressFromURL(context.location.slice(queryIndex));
    if (parsedAsk?.kind === "change") returnWalk = parsedAsk.proposal?.walk;
  } else if (context.target[0] === "step") {
    returnWalk = { kind: "flow", flowKey: context.target[1], stepKey: context.target[2] };
  }
  const destination: WorkspaceAddress = {
    kind: "change",
    id: changeID,
    proposal: returnWalk === undefined ? { revision: context.revision } : { revision: context.revision, walk: returnWalk },
  };
  if (onOwnerChange && selected.design !== undefined) {
    if (selected.newerProposal !== undefined || selected.design.revision.request_revision !== context.revision ||
      selected.design.snapshot.subject_kind !== "proposal") return { visibleHere: false };
    const { flows } = selected.design.snapshot;
    const { target } = context;
    const targetOK = target[0] === "scope" ? true
      : target[0] === "outcome" ? target[1] >= 1 && target[1] <= (selected.brief.outcomes?.direction.outcomes.length ?? 0)
      : target[0] === "flow" ? flows.some((flow) => flow.key === target[1])
      : target[0] === "example" ? flows.some((flow) => flow.key === target[1] && flow.examples.some((ex) => ex.key === target[2]))
      : target[0] === "step" ? flows.some((flow) => flow.key === target[1] && flow.steps.some((step) => step.key === target[2]))
      : target[0] === "assumption" && flows.some((flow) => flow.key === target[1] && flow.steps.some((step) => step.key === target[2] && step.assumptions.includes(target[3])));
    if (!targetOK) return { visibleHere: false };
    const onProposal = address.kind === "change" && address.id === changeID && !address.discover &&
      address.proposal?.design === undefined && address.proposal?.decision === undefined &&
      !address.proposal?.saved && selected.earlierDesign === undefined;
    if (onProposal) {
      const walk = address.proposal?.walk;
      const overviewHidesSteps = proposalReadyToWalk(selected.design.snapshot.agreement, flows.length > 0) &&
        address.proposal?.receipt === undefined;
      const matchesWalk = context.mode === "ask"
        ? (walk?.kind === returnWalk?.kind && (walk?.kind !== "flow" || (returnWalk?.kind === "flow" &&
          walk.flowKey === returnWalk.flowKey && walk.stepKey === returnWalk.stepKey &&
          walk.path?.kind === returnWalk.path?.kind && walk.path?.key === returnWalk.path?.key)))
        : (walk === undefined ? (target[0] !== "step" || !overviewHidesSteps)
          : (walk.kind === "scope" && target[0] === "scope") ||
            (walk.kind === "flow" && target[0] === "step" && walk.flowKey === target[1] && walk.stepKey === target[2]) ||
            (walk.kind === "flow" && target[0] === "example" && walk.flowKey === target[1] && walk.stepKey === undefined && walk.path?.kind === "example" && walk.path.key === target[2]) ||
            (walk.kind === "flow" && target[0] === "flow" && walk.flowKey === target[1] && walk.stepKey === undefined && walk.path?.kind !== "example"));
      if (matchesWalk) return { visibleHere: true };
    }
  }
  return { visibleHere: false, returnAddress: destination };
}

export type BuildAction =
  | "add_to_build"
  | "pause_build"
  | "resume_build"
  | "finish_build_setup"
  | "start_build_workers"
  | "check_build_working_copy"
  | "prepare_tests_again"
  | "verify_build_target"
  | "approve_service_startup"
  | "set_aside_change"
  | "restore_set_aside_change"
  | "run_checks_again";

export type BuildOperation = {
  [K in BuildAction]: { operation: K; payload: Operations[K]["request"] };
}[BuildAction];

// BuildRunActionState tells the Pause and Resume controls whether they can act,
// need to wait for the active session to reconnect, or await their own request.
export type BuildRunActionState = WorkspaceActionAvailability | "pausing" | "resuming";

// buildRunActionState only attributes an outstanding action to the target it names.
export function buildRunActionState(
  availability: WorkspaceActionAvailability, targetID: string | undefined, pending: BuildOperation | undefined,
  missingAgreementTitle: boolean, proposalPending: boolean,
): BuildRunActionState {
  if (availability === "unavailable" || targetID === undefined || missingAgreementTitle) return "unavailable";
  if (pending?.operation === "pause_build" && pending.payload.target_id === targetID) return "pausing";
  if (pending?.operation === "resume_build" && pending.payload.target_id === targetID) return "resuming";
  return pending !== undefined || proposalPending ? "unavailable" : availability;
}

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
  return JSON.stringify([address.id, address.runID, selectedRun, address.checkLink]);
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

// proposalReviewArrival focuses the exact proposal opened from Work or Needs you.
export function proposalReviewArrival(proposal?: ChangeRevision): ProposalArrival | undefined {
  return proposal === undefined ? undefined :
    { kind: "review", changeID: proposal.change_id, revision: proposal.request_revision };
}

// completedProposalArrival tells this Build visit which update was discarded.
export function completedProposalArrival(
  operation: OperationName, before: WorkspaceAddress, next: WorkspaceAddress,
  proposal: SelectedChangeContent["design"], openBuild: WorkspaceOverview["open_build"], from?: DOMRect,
): ProposalArrival | undefined {
  if (before.kind !== "change" || proposal === undefined) return;
  const { request_revision: revision, summary: title } = proposal.revision;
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

// reviewableUpdateAnswers gives the receipt and its links the same set of
// saved choices that can be edited on the design being read.
export function reviewableUpdateAnswers(
  update: DesignUpdate, decisions: readonly StudioSnapshot["decisions"][number][],
): ReadonlySet<string> {
  if (update.status.state !== "needs_attention" || update.status.attention.kind !== "cannot_apply") return new Set();
  const keys = new Set(decisions.filter(({ assessment: { standing } }) =>
    standing.kind !== "decide_in_predecessor" && standing.kind !== "settled_in_predecessor").map(({ key }) => key));
  return new Set(Array.from(savedUpdateAnswers(update), ({ decision_key }) => decision_key).filter((key) => keys.has(key)));
}

// reviseAnswersMessage asks the Architect to implement the person's answer to
// a Change Card question. The answers carry the exact answer the server
// records and quotes. Only words the person typed become the message text,
// with their mentions; a chosen option is the Architect's own label, so the
// text only says that the person chose one.
export function reviseAnswersMessage(
  changeID: string,
  requestRevision: string,
  questionID: string,
  answer: Extract<DecisionSubmission["answer"], { type: "selected_option" | "custom_answer" }>,
): Operations["send_team_message"]["request"] {
  return {
    to: "guide",
    text: answer.type === "custom_answer" ? answer.value : "I chose this option.",
    context: {
      type: "revise_answers",
      value: { change_id: changeID, request_revision: requestRevision, answers: { [questionID]: answer.value } },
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
  workspace: Pick<WorkspaceOverview, "team" | "open_build">,
): Promise<{ ok: true; read: VerdictRead } | { ok: false; aborted: boolean; error?: string }> {
  const link = current.checkLink;
  if (link?.kind === "invalid") {
    return { ok: false, aborted: false, error: "This link does not identify a saved verification check." };
  }
  if (link !== undefined && link.project !== workspace.team.team) {
    return { ok: false, aborted: false, error: "This verification check belongs to a different project." };
  }
  const origin = await request("review_verification", { run_id: current.runID }, signal);
  if (signal.aborted || (!origin.ok && origin.kind === "session")) return { ok: false, aborted: true };
  if (!origin.ok) return { ok: false, aborted: false, error: verificationReadError(origin) };
  let run = origin.result;
  if (run.run_id !== current.runID || !run.agreements.some((agreement) => agreement.change_id === current.id)) {
    return { ok: false, aborted: false, error: "This result belongs to a different request." };
  }
  if (link !== undefined) {
    const report = run.state.type === "completed" ? run.state.value.report : undefined;
    const scenario = report?.scenarios.find((item) => item.id === link.location.scenario_id);
    if (run.change_id !== current.id || report?.passed !== false || scenario?.outcome !== "failed" ||
        scenario.error?.trim() || scenario.checks?.[link.location.check_index]?.passed !== false) {
      return { ok: false, aborted: false, error: "Highbay could not find this failed check in the saved result." };
    }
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
  const attempt = workspace.open_build?.target_progress?.verification?.latest_attempt;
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
    editingProposal: (address: WorkspaceAddress) => boolean;
    returningToDesignReading?: (readingKey?: string) => boolean;
    observeUpdates: (changeID: string, items: readonly DesignUpdate[]) => void;
  },
): Promise<
  | { kind: "aborted" }
  | { kind: "outdated"; selected?: SelectedChangeContent }
  | { kind: "retry"; message: string }
  | { kind: "verdict"; changeID: string; runID: string }
  | {
    kind: "ok"; selected?: SelectedChangeContent; subjectError: SubjectReadError | null;
    followAddress?: WorkspaceAddress;
  }
> {
  const unreadable = latest.unreadable.find((item) => item.change_id === current.id);
  if (unreadable !== undefined) {
    const message = unreadable.summary === undefined
      ? `Highbay couldn’t read the saved request ${current.id}.`
      : `Highbay couldn’t read the saved request “${unreadable.summary}”.`;
    return { kind: "ok", subjectError: { message, failure: { kind: "unreadable" } } };
  }
  const opened = current.proposal;
  const hasProposal = opened !== undefined ||
    latest.designing.some((item) => item.change_id === current.id && item.state === "proposal") ||
    latest.merged.some((item) => item.change_id === current.id) ||
    latest.agreement_summaries.some((item) => item.change_id === current.id);
  const [briefRead, proposal] = await Promise.all([
    request("read_submitted_brief", { change_id: current.id, correction_details: true }, signal),
    hasProposal ? request("get_change", { change_id: current.id }, signal) : null,
  ]);
  if (signal.aborted) return { kind: "aborted" };
  const issue = !briefRead.ok ? briefRead : proposal !== null && !proposal.ok ? proposal : null;
  if (issue !== null && retryableRead(issue)) return { kind: "retry", message: issue.message };
  if (issue?.kind === "session") return { kind: "aborted" };
  if (!briefRead.ok) {
    const message = briefRead.body?.name === "not_found"
      ? "Highbay could not find a saved request at this link."
      : briefRead.message;
    return { kind: "ok", subjectError: { message } };
  }
  const missingDesign = "Highbay could not find a saved design for this request.";
  if (proposal !== null && !proposal.ok) {
    return { kind: "ok", subjectError: { message: proposal.body?.name === "not_found" ? missingDesign : proposal.message } };
  }
  if (proposal === null) return { kind: "ok", selected: { brief: briefRead.result }, subjectError: null };

  const card = proposal.result;
  const workspaceProposal = latest.designing.find((item) => item.state === "proposal" && item.change_id === current.id);
  const savedProposal = card.proposed_revision ?? (card.status === "needs_confirmation" ? card : undefined);
  // An ordinary revision can land between the two reads. Keep the previous
  // view until the workspace and Change Card describe the same live proposal.
  if (opened?.saved !== true && workspaceProposal?.request_revision !== savedProposal?.request_revision) {
    // A request page with no design open has none to mix with its newer saved
    // request, so it shows that request now: an action its reply used is gone.
    const requestOnly = opened === undefined && existing?.brief.change_id === current.id && existing.card === undefined;
    return requestOnly ? { kind: "outdated", selected: { brief: briefRead.result } } : { kind: "outdated" };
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
  // Keep the revision named by a retry or the reading link being returned to.
  // An earlier Overview with unsent work still follows the draft recovery path.
  const openedReference = opened?.design?.kind === "document" && opened.design.repositoryCommit !== undefined;
  const walkReading = opened?.walk === undefined ? undefined : workspaceURL({
    kind: "change", id: current.id, proposal: { revision: opened.revision, walk: opened.walk },
  });
  const returningToOverview = opened !== undefined && isProposalOverview(opened) &&
    options.returningToDesignReading?.(changeRevisionKey({ change_id: current.id, request_revision: opened.revision })) === true;
  const pinEarlierDesign = changed && !opened.saved && (
    openedReference || options.returningToDesignReading?.(walkReading) === true ||
    ((opened.focus === "review-recovery" || returningToOverview) && !options.editingProposal(current))
  );
  const keepDraft = () => changed && !opened.saved && !pinEarlierDesign && options.editingProposal(current);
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
    if (snapshot.ok) return { kind: "ok", subjectError: { message: "The design changed while you were opening it." } };
    if (snapshot.body !== undefined && "fault" in snapshot.body && snapshot.body.fault) {
      // Only the Change Card's own record of the requested revision says what
      // it builds on; an older revision has no such record here.
      const basedOn = requested === published.request_revision ? published.based_on
        : requested === card.request_revision ? card.based_on : undefined;
      return { kind: "ok", subjectError: { message: snapshot.message, failure: { kind: "fault", basedOn } } };
    }
    switch (snapshot.body?.name) {
      case "not_found":
        return { kind: "ok", subjectError: { message: missingDesign } };
      case "conflict":
        return {
          kind: "ok",
          selected: { ...(retain ?? { brief: briefRead.result }), card },
          subjectError: { message: "This link points to a design version that Highbay could not find." },
        };
    }
    return { kind: "ok", subjectError: designReadFailure(snapshot) };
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
  // Needs you points to the addressed update. The same Change Card and
  // live design reads tell whether its next action opens the answer receipt.
  const target = opened?.design?.kind === "document" && opened.design.file === undefined &&
    opened.design.section === undefined && opened.design.repositoryCommit === undefined ? opened.design.update : undefined;
  const update = target === undefined ? undefined : card.design_updates?.items.find(({ update_id }) => update_id === target);
  if (opened?.saved !== true && requested === published.request_revision && update !== undefined &&
      reviewableUpdateAnswers(update, resolved.decisions).size > 0) {
    return { kind: "ok", selected: nextSelected, subjectError: null, followAddress: {
      kind: "change", id: current.id, proposal: { revision: requested, receipt: { kind: "update", updateID: update.update_id } },
    } };
  }
  const followAddress = pinEarlierDesign
    ? { ...current, proposal: opened.focus === "review-recovery"
      ? { revision: opened.revision, saved: true }
      : { ...opened, saved: true } } satisfies WorkspaceAddress
    : changed && !opened.saved ? followProposal(current, published, resolved) : undefined;
  return { kind: "ok", selected: nextSelected, subjectError: null, followAddress };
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
  | { ok: true; confirmations: { confirmation: Operations["confirm_intent"]["request"]; title: string }[] }
  | { ok: false; message: string }
> {
  const cards = await Promise.all(pending.map((ref) => request("get_change", { change_id: ref.change_id })));
  const confirmations: { confirmation: Operations["confirm_intent"]["request"]; title: string }[] = [];
  for (const [index, card] of cards.entries()) {
    const expected = pending[index];
    if (!card.ok) return { ok: false, message: card.message };
    const proposed = card.result.proposed_revision ?? (card.result.status === "needs_confirmation" ? card.result : undefined);
    if (proposed === undefined || card.result.change_id !== expected.change_id || proposed.request_revision !== expected.request_revision) {
      return { ok: false, message: "An earlier proposal changed. Review the current proposals before agreeing." };
    }
    confirmations.push({ confirmation: confirmationFor(expected.change_id, proposed), title: proposed.summary });
  }
  return { ok: true, confirmations };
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
