// Open-decision eligibility for Design Studio reading surfaces, matching the
// server's studio_agreement.go resolution rules (confirmed answers, confirmed
// superseding chains, pending_architect revisions, and incomplete flows) so
// FlowsView and FlowStepLane never contradict Proposal Overview or Needs you.
import type { StudioDecision, StudioSnapshot } from "../types";

// isDecisionResolvedForOwner reports whether decisionKey no longer requires an
// answer from the project owner: either directly confirmed, awaiting the
// Architect's revision (pending_architect), or superseded by a decision that
// resolves to confirmed/pending_architect.
export function isDecisionResolvedForOwner(
  snapshot: Pick<StudioSnapshot, "decision_answers">,
  decisionKey: string,
): boolean {
  const answersByKey = new Map(
    snapshot.decision_answers.map((answer) => [answer.decision_key, answer]),
  );
  const visited = new Set<string>();
  let current = decisionKey;
  while (current !== "" && !visited.has(current)) {
    visited.add(current);
    const answer = answersByKey.get(current);
    if (answer === undefined) return false;
    if (answer.status === "confirmed" || answer.status === "pending_architect") {
      return true;
    }
    if (answer.status === "superseded" && answer.superseded_by !== undefined && answer.superseded_by !== "") {
      current = answer.superseded_by;
      continue;
    }
    return false;
  }
  return false;
}

// openDecisionsByFlowForOwner returns the decisions still awaiting the owner's
// answer grouped by flow key. Committed Current design snapshots (subject_kind
// !== "proposal") and unfinished flows (!flow.complete) return zero open
// questions, matching computeStudioAgreementReadiness and GetWorkspace.
export function openDecisionsByFlowForOwner(
  snapshot: Pick<StudioSnapshot, "subject_kind" | "flows" | "decisions" | "decision_answers">,
): Map<string, StudioDecision[]> {
  const byFlow = new Map<string, StudioDecision[]>();
  if (snapshot.subject_kind !== "proposal") return byFlow;
  const completeFlows = new Set(
    snapshot.flows.filter((flow) => flow.complete).map((flow) => flow.key),
  );
  for (const decision of snapshot.decisions) {
    if (decision.flow_key === undefined || !completeFlows.has(decision.flow_key)) continue;
    if (isDecisionResolvedForOwner(snapshot, decision.key)) continue;
    const list = byFlow.get(decision.flow_key);
    if (list === undefined) byFlow.set(decision.flow_key, [decision]);
    else list.push(decision);
  }
  return byFlow;
}
