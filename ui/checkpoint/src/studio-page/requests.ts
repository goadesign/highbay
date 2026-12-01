// requests.ts turns what the user does in the Studio into the requests the
// views page sends the server. Each function takes what the Studio shows
// and what the user chose, and returns the request as the generated route
// expects it; the page sends it unchanged. Nothing here sends.
//
// Every request about a revision names the revision on screen
// (studio.request_revision): the Change Card's own revision, or the
// proposal the user is reviewing. A server that holds a newer revision
// refuses the request, and the page shows the refusal.

import type {
  AnswerDecisionRequest,
  ApproveAndMergePayload,
  ApproveAndMergeRequest,
  ConfirmIntentRequest,
  DeclineRevisionRequest,
  DismissSkepticFindingRequest,
  GetStudioSnapshotRequest,
  MergeChangePayload,
  MergeChangeRequest,
  RefineChangeContext,
  RoleAgentChoice,
  SaveDiagramLayoutRequest,
  SendTeamMessageRequest,
  SkepticFindingItem,
  StartBuildRequest,
  StudioDecisionItem,
  StudioKeyContext,
} from "../types";
import type { StudioGesture } from "../studio/gestures";
import type { BuildRequest, PrimaryAction, StudioSubject } from "../studio/studio-model";

// StudioSelection names what the Studio shows: the design in the
// repository (changeId null), or one Change Card, at the proposal the user
// is reviewing when revision names one.
export interface StudioSelection {
  readonly changeId: string | null;
  readonly revision?: string;
}

// WorkerChoices are the agents the user chose for the Builder and the
// Tester, by role, as start_build and start_team_agents take them.
export type WorkerChoices = Readonly<Record<string, RoleAgentChoice>>;

// snapshotRequest asks for the Studio snapshot of the selection.
export function snapshotRequest(selection: StudioSelection): GetStudioSnapshotRequest {
  if (selection.changeId === null) {
    return {};
  }
  return selection.revision === undefined
    ? { change_id: selection.changeId }
    : { change_id: selection.changeId, request_revision: selection.revision };
}

// agreeRequest agrees to the change on screen at its revision (confirm_intent).
// Studio cards carry no questions of the earlier card format (the Studio
// refuses to agree while one does), so no answers are sent, and the card's
// examples are confirmed as they stand. Agreeing without review waives a
// Skeptic review that has not finished. It is undefined for an action that
// is not an agreement or when no change is open.
export function agreeRequest(subject: StudioSubject, action: PrimaryAction): ConfirmIntentRequest | undefined {
  const change = subject.change;
  if (change === null || (action.kind !== "agree_and_build" && action.kind !== "agree_without_review")) {
    return undefined;
  }
  const request: ConfirmIntentRequest = {
    change_id: change.change_id,
    request_revision: change.request_revision,
    answers: {},
    examples: change.examples,
  };
  return action.kind === "agree_without_review" ? { ...request, waive_skeptic: true } : request;
}

// adoptRequest makes the proposal waiting for an agreed change the revision
// in force (confirm_intent at the proposal's revision), confirming the
// proposal's examples as they stand. It is undefined when the change has no
// proposal of that revision.
export function adoptRequest(subject: StudioSubject, revision: string): ConfirmIntentRequest | undefined {
  const change = subject.change;
  const proposal = change?.proposed_revision;
  if (change === null || proposal === undefined || proposal.request_revision !== revision) {
    return undefined;
  }
  return { change_id: change.change_id, request_revision: revision, answers: {}, examples: proposal.examples };
}

// declineRequest drops the proposal of the given revision (decline_revision).
export function declineRequest(changeId: string, revision: string): DeclineRevisionRequest {
  return { change_id: changeId, request_revision: revision };
}

// answerRequest records the user's answer to a decision of the revision on
// screen, which is also the revision the user saw when answering
// (answer_decision). It is undefined for the design in the repository.
export function answerRequest(
  subject: StudioSubject,
  decision: StudioDecisionItem,
  answer: string
): AnswerDecisionRequest | undefined {
  const { change_id, request_revision } = subject.studio;
  if (change_id === undefined || request_revision === undefined) {
    return undefined;
  }
  return { change_id, request_revision, decision_key: decision.key, seen_revision: request_revision, answer };
}

// dismissRequest dismisses a review note of the revision on screen with the
// user's reason (dismiss_skeptic_finding).
export function dismissRequest(
  subject: StudioSubject,
  finding: SkepticFindingItem,
  reason: string
): DismissSkepticFindingRequest | undefined {
  const { change_id, request_revision } = subject.studio;
  if (change_id === undefined || request_revision === undefined) {
    return undefined;
  }
  return { change_id, request_revision, finding_id: finding.id, reason };
}

// gestureMessage hands the Architect a change asked for on the design: the
// user's words, with the target named by key in a studio_key context, about
// the revision on screen when a change is open.
export function gestureMessage(subject: StudioSubject, gesture: StudioGesture): SendTeamMessageRequest {
  const { change_id, request_revision } = subject.studio;
  const target: StudioKeyContext = {
    target_key: gesture.targetKey,
    target_kind: gesture.targetKind,
    gesture: gesture.gesture,
  };
  const value: StudioKeyContext =
    change_id === undefined || request_revision === undefined ? target : { ...target, change_id, request_revision };
  return { to: "guide", text: gesture.text, context: { type: "studio_key", value } };
}

// architectMessage sends the Architect the user's words about a change, at
// the revision the Studio named (refine_change).
export function architectMessage(text: string, context: RefineChangeContext): SendTeamMessageRequest {
  return { to: "guide", text, context: { type: "refine_change", value: context } };
}

// startMessage sends the Architect the first goal of a project, naming the
// agent the user chose for the Architect when it is not running yet.
export function startMessage(goal: string, guideChoice?: RoleAgentChoice): SendTeamMessageRequest {
  return guideChoice === undefined ? { to: "guide", text: goal } : { to: "guide", text: goal, guide_choice: guideChoice };
}

// newChangeMessage asks the Architect for a new change, drafted as a Change
// Card of its own beside the others.
export function newChangeMessage(request: string, guideChoice?: RoleAgentChoice): SendTeamMessageRequest {
  const message: SendTeamMessageRequest = {
    to: "guide",
    text: request,
    context: { type: "new_change", value: { scope: "separate_card" } },
  };
  return guideChoice === undefined ? message : { ...message, guide_choice: guideChoice };
}

// builderMessage sends the Builder the user's words, about one service when
// the user named one.
export function builderMessage(text: string, serviceKey?: string): SendTeamMessageRequest {
  return serviceKey === undefined ? { to: "builder", text } : { to: "builder", text, service_key: serviceKey };
}

// startBuildRequest starts the build the Studio asked for with the agents the
// user chose (start_build). Choices the user did not make are left to the
// server's saved and default choices.
export function startBuildRequest(request: BuildRequest, choices: WorkerChoices): StartBuildRequest {
  return Object.keys(choices).length === 0 ? { ...request } : { ...request, choices: { ...choices } };
}

// approveRequest and mergeRequest land the change on screen: approve the
// passed build's report and merge it, or merge the approval on record.
export function approveRequest(changeId: string, payload: ApproveAndMergePayload): ApproveAndMergeRequest {
  return { change_id: changeId, ...payload };
}

// mergeRequest merges the approval on record of the change on screen.
export function mergeRequest(changeId: string, payload: MergeChangePayload): MergeChangeRequest {
  return { change_id: changeId, ...payload };
}

// layoutRequest saves the arrangement of a view of the system's diagram:
// on the Change Card on screen, or, for the design in the repository, in
// the project's saved arrangement (save_diagram_layout).
export function layoutRequest(subject: StudioSubject, viewKey: string, viewLayoutJson: string): SaveDiagramLayoutRequest {
  const changeId = subject.studio.change_id;
  return changeId === undefined
    ? { view_key: viewKey, view_layout_json: viewLayoutJson }
    : { change_id: changeId, view_key: viewKey, view_layout_json: viewLayoutJson };
}
