// Shared drawing-review target identity, pending Work titles, and status copy
// across Proposal, Work, and Needs you so every surface reflects one server decision.
import type { ProposalArchitecture, WorkspaceChange } from "../types";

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
      return `available:${repair.value.repair_change_id}`;
    case "checkout_changed":
      return JSON.stringify([repair.type, repair.value.change_id, repair.value.branch, repair.value.commit, repair.value.step]);
    case "ready_to_continue":
    case "revising_feature":
      return `${repair.type}:${repair.value.change_id}:${repair.value.landed_commit}`;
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
    case "landing_unavailable":
    case "ready_to_continue":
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

// drawingReviewStep maps an accepted linked drawing-review state into its
// shared badge, Work row label, and Needs you detail copy. Returns undefined
// when no accepted drawing review is linked to the proposal.
export function drawingReviewStep(repair: DrawingReviewState | undefined): DrawingReviewStep | undefined {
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
    case "landing_unavailable":
      return {
        badge: "Couldn’t confirm the merge",
        summary: "Couldn’t confirm the merge",
        variant: "warning",
      };
    case "ready_to_continue":
      return {
        badge: "Drawings merged",
        summary: "Drawings merged · Continue this feature",
        variant: "success",
      };
    case "revising_feature":
      return {
        badge: "Refreshing proposal",
        summary: "Refreshing proposal",
        variant: "default",
      };
    default:
      return undefined;
  }
}
