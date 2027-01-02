// Name what the Architect still has to do before the person can agree.
import type { DesignUpdate, StudioSnapshot } from "../../types";
import { savedUpdateAnswers } from "../../workspace-route";

// ArchitectPendingItem is one saved answer or review note the proposal waits for.
export interface ArchitectPendingItem {
  key: string;
  text: string;
  // waiting is true until the Architect takes the saved answer.
  waiting: boolean;
}

// architectPendingItems lists the saved answers and review notes that hold
// Agreement. An answer in shownAnswers already has its state in the receipt.
export function architectPendingItems(
  snapshot: StudioSnapshot, designUpdates: readonly DesignUpdate[], shownAnswers: { has: (key: string) => boolean },
): ArchitectPendingItem[] {
  const savedAnswers = new Map<string, "pending" | "applying">();
  for (const update of designUpdates) {
    if (update.status.state !== "pending" && update.status.state !== "applying") continue;
    for (const answer of savedUpdateAnswers(update)) savedAnswers.set(answer.decision_key, update.status.state);
    if (update.input.kind === "resolve_removal") savedAnswers.set(update.input.decision_key, update.status.state);
    if (update.input.kind === "resolve_question_answer") savedAnswers.set(update.input.previous.question_id, update.status.state);
    if (update.input.kind === "resolve_example_review") savedAnswers.set(update.input.previous.example_id, update.status.state);
    if (update.input.kind === "resolve_preserved_review") savedAnswers.set(update.input.previous.text, update.status.state);
  }
  return snapshot.agreement?.blockers.flatMap((item) => {
    const state = item.target_key === undefined ? undefined : savedAnswers.get(item.target_key);
    if (item.kind === "decision" && item.target_key !== undefined && state !== undefined && !shownAnswers.has(item.target_key)) {
      const match = snapshot.decisions.find((entry) => entry.key === item.target_key);
      const status = state === "pending" ? "Saved · waiting for the Architect to pick it up" : "The Architect has taken this answer";
      return [{
        key: `${item.kind}-${item.target_key}`,
        text: match === undefined ? status : `${match.prompt} · ${status}`,
        waiting: state === "pending",
      }];
    }
    if (item.kind === "review_note") {
      const match = snapshot.skeptic_findings.find((entry) => entry.id === item.target_key);
      return [{
        key: `${item.kind}-${item.target_key ?? "review"}`,
        text: match !== undefined
          ? `Design review item still needs to be linked to a decision: ${match.title}`
          : "A design review item still needs to be linked to a decision.",
        waiting: false,
      }];
    }
    return [];
  }) ?? [];
}
