// Selects which saved workspace requests and observed agents get space in Team.
import type { TeamRoleState } from "../../types";

// TeamRequestLocation identifies a request whose action is already on the page.
// Design questions use their own location because the bar can summarize them together.
export type TeamRequestLocation = "current_page" | "design_question";

// TeamAgentState is the server's observed state for an agent on the project.
export type TeamAgentState = TeamRoleState["agent_state"]["type"];

// orderTeamRequests puts work needing a different view first and preserves the
// server's order within both groups.
export function orderTeamRequests<T extends { shownOn?: TeamRequestLocation }>(waiting: readonly T[]): T[] {
  return [
    ...waiting.filter((request) => request.shownOn === undefined),
    ...waiting.filter((request) => request.shownOn !== undefined),
  ];
}

// selectTeamAgents keeps the server's role order in Active and counts only
// observed starts and work. With no confirmed work, the bar gives an agent
// with unavailable status room for its last report before queued or paused work.
export function selectTeamAgents<T extends { agentState: TeamAgentState }>(agents: readonly T[]) {
  const active = agents.filter(({ agentState }) => {
    switch (agentState) {
      case "starting":
      case "working":
      case "queued":
      case "status_unavailable":
      case "paused":
        return true;
      default:
        return false;
    }
  });
  const workingCount = active.filter(({ agentState }) => agentState === "starting" || agentState === "working").length;
  const resting = active.find(({ agentState }) => agentState === "starting") ??
    (workingCount === 0 ? active.find(({ agentState }) => agentState === "status_unavailable") ?? active[0] : undefined);
  return { active, workingCount, resting };
}
