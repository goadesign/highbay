// Shared drawing-review target identity, pending Work titles, and status copy
// across Proposal, Work, and Needs you so every surface reflects one server decision.
import { agentActivityRestartAction } from "./activity";
import { ROLE_TITLES, canStartRoleInModels } from "./roles";
import type {
  DrawingReviewPrerequisiteBlocker, ProposalArchitecture, SeparateArchitectureRepairAvailable, TeamRoleState,
  WorkspaceActivity, WorkspaceChange,
} from "../types";

export type DrawingReviewState = ProposalArchitecture["separate_repair"];

// DrawingReviewStep describes one active linked drawing-review state for
// badges, Work rows, and Needs you entries.
export interface DrawingReviewStep {
  // badge is the short status label on the Architecture review card.
  badge: string;
  // summary is the status shown on Work rows and actionable Needs you entries.
  summary: string;
  // variant maps the state to a shared Badge tone.
  variant: "default" | "success" | "warning";
}

// architectureRepairTargetKey identifies the active separate drawing-review
// target for both explicit consent reset and failed-action binding.
export function architectureRepairTargetKey(repair: DrawingReviewState | undefined): string {
  if (repair === undefined) return "";
  switch (repair.type) {
    case "available":
      return JSON.stringify([repair.type, repair.value.repair_change_id, repair.value.prerequisites]);
    case "starting_checkout_changed":
      return `${repair.type}:${repair.value.starting_commit}`;
    case "blocked":
      return `${repair.type}:${repair.value.reason}`;
    case "waiting":
      return JSON.stringify([repair.type, repair.value.change_id, repair.value.in_open_build]);
    case "checkout_changed":
      return JSON.stringify([repair.type, repair.value.change_id, repair.value.branch, repair.value.commit, repair.value.in_open_build]);
    case "ready_to_continue":
      return JSON.stringify([
        repair.type,
        repair.value.change_id,
        repair.value.branch,
        repair.value.commit,
        repair.value.landed_commit,
        repair.value.continuation_version,
      ]);
    case "external_merge":
    case "new_checkout":
      return JSON.stringify([
        repair.type,
        repair.value.change_id,
        repair.value.branch,
        repair.value.commit,
        repair.value.continuation_version,
      ]);
    case "revising_feature":
      return JSON.stringify([
        repair.type,
        repair.value.change_id,
        repair.value.branch,
        repair.value.commit,
        repair.value.continuation_version,
        repair.value.notice,
      ]);
    default: {
      const reviewID = acceptedDrawingReviewID(repair);
      return reviewID === undefined ? repair.type : `${repair.type}:${reviewID}`;
    }
  }
}

// acceptedDrawingReviewID returns the linked drawing review's change ID only
// when the owner has accepted a separate drawing review.
export function acceptedDrawingReviewID(repair: DrawingReviewState | undefined): string | undefined {
  switch (repair?.type) {
    case "waiting":
    case "checkout_changed":
    case "merge_pending":
    case "landing_unavailable":
    case "checkout_required":
    case "ready_to_continue":
    case "external_merge":
    case "new_checkout":
    case "revising_feature":
      return repair.value.change_id;
    default:
      return undefined;
  }
}

// pendingDrawingReviewTitles maps each accepted drawing-review change ID to a
// clear Work title derived from the feature proposal that authorized it. Work
// applies this only to pending rows before the review has its own proposal.
export function pendingDrawingReviewTitles(
  changes: readonly Pick<WorkspaceChange, "change_id" | "summary" | "separate_repair">[],
): ReadonlyMap<string, string> {
  const titles = new Map<string, string>();
  for (const change of changes) {
    const reviewID = acceptedDrawingReviewID(change.separate_repair);
    if (reviewID !== undefined && !titles.has(reviewID)) {
      titles.set(reviewID, `Drawing review for ${change.summary}`);
    }
  }
  return titles;
}

// ArchitectRefreshRecovery names the single live destination action the owner
// can take when an authorized proposal refresh is waiting on the Architect:
// Restart in Activity or Start Architect in Models.
export type ArchitectRefreshRecovery =
  | { kind: "restart"; handle: string; label: string }
  | { kind: "start" };

// architectRefreshRecovery derives Architect recovery from Activity's and
// Models' shared action eligibility so Work, Needs you, and Proposal only link
// to a live control the person can actually take. Activity Restart takes
// precedence over Models Start so errored sessions never split prompts.
export function architectRefreshRecovery(
  roles: readonly Pick<TeamRoleState, "role" | "handle" | "state" | "availability" | "assignment" | "has_terminal" | "managed_terminal_ids">[],
  activity: readonly WorkspaceActivity[] = [],
): ArchitectRefreshRecovery | undefined {
  const guide = roles.find((role) => role.role === "guide");
  if (guide === undefined) return undefined;
  for (const group of activity) {
    for (const { actor } of group.work) {
      if (actor.type !== "agent" || actor.value.handle !== guide.handle) continue;
      const label = agentActivityRestartAction(guide, actor.value.state, ROLE_TITLES.guide);
      if (label !== undefined) {
        return { kind: "restart", handle: guide.handle, label };
      }
    }
  }
  if (canStartRoleInModels(guide)) {
    return { kind: "start" };
  }
  return undefined;
}

// drawingReviewStep maps an accepted linked drawing-review state into its
// shared badge, Work row label, and Needs you detail copy. Returns undefined
// when no accepted drawing review is linked to the proposal.
export function drawingReviewStep(
  repair: DrawingReviewState | undefined,
  architectRecovery?: ArchitectRefreshRecovery["kind"],
): DrawingReviewStep | undefined {
  switch (repair?.type) {
    case "waiting":
      return {
        badge: "Waiting on drawing review",
        summary: "Waiting on drawing review",
        variant: "warning",
      };
    case "checkout_changed":
      return {
        badge: "Checkout changed",
        summary: "Checkout changed",
        variant: "warning",
      };
    case "merge_pending":
      return {
        badge: "Drawing merge pending",
        summary: "Drawing merge pending",
        variant: "default",
      };
    case "landing_unavailable":
      return {
        badge: "Drawing review status unavailable",
        summary: "Drawing review status unavailable",
        variant: "warning",
      };
    case "checkout_required":
      return {
        badge: "Local branch needed",
        summary: "Local branch needed",
        variant: "warning",
      };
    case "ready_to_continue":
      return {
        badge: "Drawings merged",
        summary: "Drawings merged · Continue this feature",
        variant: "success",
      };
    case "external_merge":
      return {
        badge: "Drawings merged outside Highbay",
        summary: "Drawings merged outside Highbay · Refresh proposal",
        variant: "warning",
      };
    case "new_checkout":
      return {
        badge: "Checkout changed",
        summary: "Checkout changed · Refresh proposal",
        variant: "warning",
      };
    case "revising_feature":
      if (repair.value.notice === "continue") {
        return {
          badge: "Proposal waiting",
          summary: "Proposal waiting · Send to Architect",
          variant: "warning",
        };
      }
      if (repair.value.notice === "retry") {
        return {
          badge: "Proposal waiting",
          summary: "Proposal waiting · Retry notification",
          variant: "warning",
        };
      }
      if (architectRecovery === "restart") {
        return {
          badge: "Proposal waiting",
          summary: "Proposal waiting · Restart Architect",
          variant: "warning",
        };
      }
      if (architectRecovery === "start") {
        return {
          badge: "Proposal waiting",
          summary: "Proposal waiting · Start Architect",
          variant: "warning",
        };
      }
      return {
        badge: "Proposal waiting",
        summary: "Proposal waiting",
        variant: "default",
      };
    default:
      return undefined;
  }
}

// drawingReviewPrerequisiteNote describes the setup files a separate drawing
// review will record or add alongside the drawings when required.
export function drawingReviewPrerequisiteNote(
  prerequisites: SeparateArchitectureRepairAvailable["prerequisites"],
): string {
  const hasInventory = prerequisites.includes("import_inventory");
  const hasTests = prerequisites.includes("test_suite");
  if (hasInventory && hasTests) {
    return " The drawing review will also record the list of service commands and packages used for checks, and add the Highbay test module and its tests.";
  }
  if (hasInventory) {
    return " The drawing review will also record the list of service commands and packages used for checks.";
  }
  if (hasTests) {
    return " The drawing review will also add the Highbay test module and its tests.";
  }
  return "";
}

// drawingReviewBlockedMessage translates closed prerequisite blocker reasons
// into plain guidance without exposing internal names or promising a fix.
export function drawingReviewBlockedMessage(reason: DrawingReviewPrerequisiteBlocker["reason"]): string {
  switch (reason) {
    case "operator_evaluator":
      return "This project uses operator-run verification checks, so a separate drawing review isn’t available. Review the drawings here and include them with this feature instead.";
    case "test_layout":
      return "A separate drawing review can’t use this repository’s existing test suite layout. Commit a compatible Highbay test suite layout, then refresh this proposal to try again.";
    case "invalid_inventory":
      return "Highbay can’t read the service inventory or match it to this design. Commit a corrected inventory, then refresh the proposal.";
    case "missing_service_command":
      return "A committed service is missing the runnable command required for separate drawing review checks. Commit that command, then refresh this proposal to try again.";
    case "generation_version":
      return "Highbay needs an exact version to create the test module for a separate drawing review. Install Highbay from a tag or a published commit.";
    case "prerequisites_unavailable":
      return "Highbay couldn’t check whether this project is ready for a separate drawing review right now.";
  }
}
