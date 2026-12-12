// The workspace uses the same ordered subject rows for its headline and lists.
import { agentActivityIsWorking } from "./roles";
import type { TeamRoleState, WorkspaceActivity, WorkspaceActivityWork, WorkspaceAgentActivity } from "../types";

type ActivityActor = WorkspaceActivityWork["actor"];
type ActivityRow = (Extract<ActivityActor, { type: "agent" }> & { role: TeamRoleState }) |
  Exclude<ActivityActor, { type: "agent" }>;

interface ActivitySubjectRows {
  subject: WorkspaceActivity["subject"];
  rows: readonly ActivityRow[];
}

// backgroundActivity leaves each exact subject's other work available when
// the current stage already renders one of its actors.
export function backgroundActivity(
  observed: readonly WorkspaceActivity[], displayed: ReadonlySet<ActivityActor> | undefined,
): readonly WorkspaceActivity[] {
  if (displayed === undefined || displayed.size === 0) return observed;
  return observed.flatMap(({ subject, work }) => {
    const remaining = work.filter(({ actor }) => !displayed.has(actor));
    return remaining.length === 0 ? [] : [{ subject, work: remaining }];
  });
}

// selectActivityRows attaches registered roles to the server's assignment-scoped
// work. Within each subject, attention comes first and live work second.
// Rows of equal priority keep the server's fixed order and reported steps.
export function selectActivityRows(
  activity: readonly WorkspaceActivity[],
  roles: readonly TeamRoleState[],
): ActivitySubjectRows[] {
  const roster = new Map(roles.map((role) => [role.handle, role]));
  return activity.map(({ subject, work }) => {
    const rows = work.flatMap(({ actor }): ActivityRow[] => {
      if (actor.type !== "agent") return [actor];
      const role = roster.get(actor.value.handle);
      return role === undefined ? [] : [{ ...actor, role }];
    });
    return { subject, rows: rows.sort((a, b) => rowPriority(a) - rowPriority(b)) };
  });
}

// agentActivityTone classifies the observed state for ordering and presentation.
export function agentActivityTone(state: WorkspaceAgentActivity["state"]): "working" | "queued" | "stopped" | "you" {
  if (agentActivityIsWorking(state)) return "working";
  switch (state) {
    case "waiting_to_open": case "between_steps": return "queued";
    case "stopped": case "stopped_before_open": return "stopped";
    default: return "you";
  }
}

// rowPriority leaves queued updates and finished work available after live work.
function rowPriority(row: ActivityRow): number {
  if (row.type === "agent") {
    const tone = agentActivityTone(row.value.state);
    return { you: 0, working: 1, queued: 2, stopped: 2 }[tone];
  }
  return row.type === "highbay" && row.value !== "verification_passed" ? 1 : 2;
}
