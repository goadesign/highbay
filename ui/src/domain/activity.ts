// The workspace uses the same ordered subject rows for its headline and lists.
import { canRestartErroredRole, formatShortDateTime, hasCompetingManagedTerminals, type ChangeTitle } from "./roles";
import type {
  AgentReport, CurrentAgentActivity, PersonQuestionRequest, TeamRoleState, WorkspaceActivity, WorkspaceActivityWork, WorkspaceAgentActivity,
} from "../types";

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

// describeActivitySubject labels the server's subject while keeping its identity as the display key.
export function describeActivitySubject(subject: WorkspaceActivity["subject"], changes: readonly ChangeTitle[]) {
  switch (subject.type) {
    case "project": return { id: "project", title: "Project" };
    case "change": return { id: "change:" + subject.value, title: changes.find((change) => change.change_id === subject.value)?.summary };
    case "build": return { id: "build:" + subject.value, title: "Build" };
    case "verification": return { id: "verification:" + subject.value.run_id, title: "Verification" };
  }
}

// questionActivitySubject uses the subject saved with the question. A role
// may be working on a different request when the person opens an older question.
export function questionActivitySubject(question: PersonQuestionRequest): WorkspaceActivity["subject"] {
  const subject = question.subject.subject;
  return subject.type === "change_id" ? { type: "change", value: subject.value } : subject;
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

// agentActivityTone presents the server's current state and treats a dated report as history.
export function agentActivityTone(
  role: TeamRoleState, evidence: WorkspaceAgentActivity["state"],
): "working" | "queued" | "stopped" | "you" | "done" {
  switch (role.agent_state.type) {
    case "working": return "working";
    case "needs_terminal_input": return "you";
    case "recovery": return evidence.type === "stopped" ? "stopped" : "you";
    case "idle":
      if (evidence.type === "idle") return "done";
      return evidence.type === "stopped" ? "stopped" : "queued";
    default: return "queued";
  }
}

// agentActivityRestartLabel names the existing Restart action for recovery
// offered by the activity. A running agent that skipped Highbay gets a
// role-specific action so the user knows which live terminal will change.
export function agentActivityRestartLabel(
  role: Pick<TeamRoleState, "agent_state" | "launch_action" | "managed_terminal_ids">,
  name: string,
): string | undefined {
  if (hasCompetingManagedTerminals(role)) return "Restart";
  if (role.agent_state.type === "recovery" && role.agent_state.value.reason === "first_turn_without_tools" &&
      role.launch_action.type === "restart") {
    return `Restart ${name}`;
  }
  if (role.agent_state.type === "recovery" && canRestartErroredRole(role)) return "Restart";
  return undefined;
}

// agentReportStep describes the same checklist position in a live or saved report.
export function agentReportStep({ steps, headline }: Pick<CurrentAgentActivity, "steps" | "headline">) {
  const current = steps.findIndex(step => step.status === "in_progress");
  const position = current >= 0 ? current + 1 : steps.filter(step => step.status === "done").length;
  return {
    title: current >= 0 ? steps[current].title : headline,
    count: position === 0 ? undefined : `${position} of ${steps.length}`,
  };
}

// agentReportHistoryLine describes the saved report an activity shows as
// history: a stopped role's last report, or the last report of a running role
// Highbay does not see working, which claims neither work nor a stop.
export function agentReportHistoryLine(
  state: WorkspaceAgentActivity["state"], scope: WorkspaceActivity["subject"],
  changes: readonly ChangeTitle[] = [], services?: ReadonlyMap<string, string>,
): string | undefined {
  if (state.type === "reported") return agentReportLine(state.value.last_report, scope, changes, services);
  if (state.type !== "stopped" || state.value.last_report.type === "none") return undefined;
  return agentReportLine(state.value.last_report.value, scope, changes, services);
}

// agentReportLine dates one saved report and names its step, where no
// checklist beside it shows that step.
function agentReportLine(
  report: AgentReport, scope: WorkspaceActivity["subject"],
  changes: readonly ChangeTitle[] = [], services?: ReadonlyMap<string, string>,
): string {
  return `${agentReportLabel(report, scope, changes, services)} · ${agentReportStepLine(report)}`;
}

// agentReportHeading is the line every view puts above a saved report's
// checklist: the report's time alone when the checklist it heads has steps,
// which already show the step, and its time and step otherwise.
export function agentReportHeading(
  report: AgentReport, scope: WorkspaceActivity["subject"], checklist: boolean,
  changes: readonly ChangeTitle[] = [], services?: ReadonlyMap<string, string>,
): string {
  return checklist && report.steps.length > 0
    ? agentReportLabel(report, scope, changes, services)
    : agentReportLine(report, scope, changes, services);
}

// agentReportStepLine names the step a saved report was on and its place in
// the checklist, or the report's headline when it has no steps.
export function agentReportStepLine(report: AgentReport): string {
  const step = agentReportStep(report);
  const count = step.count === undefined ? "" : ` (${step.count})`;
  return `${step.title ?? report.headline}${count}`;
}

// agentReportLabel dates one saved report. It names earlier work when the
// saved subject differs from the place the reader opened. Its timestamp never
// changes as the page waits.
export function agentReportLabel(
  report: AgentReport, scope: WorkspaceActivity["subject"],
  changes: readonly ChangeTitle[] = [], services?: ReadonlyMap<string, string>,
): string {
  const subject = report.subject;
  let where = "";
  switch (subject.type) {
    case "project":
      if (scope.type !== "project") where = " for the project";
      break;
    case "request":
      if (scope.type !== "change" || scope.value !== subject.value) {
        const request = changes.find(change => change.change_id === subject.value);
        where = request === undefined ? " for an earlier request" : ` for ${request.summary}`;
      }
      break;
    case "build": {
      const build = subject.value;
      // Only an assignment Highbay has read as ended is earlier; one it has
      // not read yet is still this build's.
      const earlier = build.assignment === "earlier";
      if (scope.type !== "build" || scope.value !== build.target_id || earlier) {
        const service = build.service_key === undefined ? undefined : services?.get(build.service_key);
        const assignment = earlier ? "an earlier build assignment" : "the build";
        where = service === undefined ? ` for ${assignment}` : ` for ${service} in ${assignment}`;
      }
      break;
    }
  }
  return `Last report ${formatShortDateTime(report.reported_at)}${where}`;
}

// rowPriority leaves queued updates and finished work available after live work.
function rowPriority(row: ActivityRow): number {
  if (row.type === "agent") {
    const tone = agentActivityTone(row.role, row.value.state);
    return { you: 0, working: 1, queued: 2, stopped: 2, done: 2 }[tone];
  }
  return row.type === "design_check" || row.type === "repository_check" ||
    row.type === "highbay" && row.value !== "verification_passed" ? 1 : 2;
}
