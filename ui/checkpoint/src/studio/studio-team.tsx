// studio-team.tsx renders the Team rail of the Studio: each agent of the
// team with what it is doing, and the checks of the design under them; and,
// when the rail is collapsed, the strip of one dot per agent that reopens it.

import React from "react";
import type { TeamRoleState } from "../types";
import { ROLE_TITLES, describeRoleChip } from "../components/role-labels";
import type { StudioSubject } from "./studio-model";
import { plural } from "./words";

// TeamPanel lists the agents of the team with what each is doing, and under
// them one line that counts what the last evaluation and the review
// reported. With terminalsOnly it lists only the agents that have a terminal.
export function TeamPanel({ subject, terminalsOnly }: { subject: StudioSubject; terminalsOnly: boolean }) {
  const roles = subject.team.roles.filter((role) => !terminalsOnly || role.has_terminal);
  const { studio } = subject;
  const failed = studio.refresh_state === "failed";
  const checks: string[] = [];
  if (studio.diagnostics.length > 0) {
    checks.push(plural(studio.diagnostics.length, failed ? "error" : "issue", failed ? "errors" : "issues"));
  }
  if (studio.skeptic_findings.length > 0) {
    checks.push(plural(studio.skeptic_findings.length, "review note", "review notes"));
  }
  return (
    <div className="studio-team">
      <h2 className="studio-team-title">{terminalsOnly ? "Terminals" : "Team"}</h2>
      {roles.length === 0 ? (
        <p className="studio-empty">
          {terminalsOnly ? "No agent has a terminal yet. One opens when an agent starts." : "No agent has joined yet."}
        </p>
      ) : (
        <ul className="studio-roles">
          {roles.map((role) => (
            <RoleLine key={role.handle} role={role} />
          ))}
        </ul>
      )}
      {!terminalsOnly && checks.length > 0 && (
        <p className="studio-checks" data-checks="collapsed">
          Checks: {checks.join(" · ")}
        </p>
      )}
    </div>
  );
}

// AgentStatus is how one agent's state is shown: one word, a tone for its
// dot, and what it is doing or last did.
interface AgentStatus {
  word: string;
  tone: "idle" | "working" | "attention" | "error";
  detail?: string;
}

// agentStatus words the state of an agent. The word never says "Ready":
// that is what the bar says of the design.
function agentStatus(role: TeamRoleState): AgentStatus {
  switch (role.state) {
    case "working":
      return { word: "Working", tone: "working", detail: role.activity };
    case "starting":
      return { word: "Starting", tone: "working", detail: role.activity };
    case "needs_you":
      return { word: "Needs you", tone: "attention", detail: describeRoleChip(role, role.role, []).statusLabel };
    case "error":
      return { word: "Stopped with an error", tone: "error", detail: role.activity };
    case "ended":
      return { word: "Stopped", tone: "idle" };
    case "not_started":
      return { word: "Not started", tone: "idle" };
    case "waiting":
      return { word: "Idle", tone: "idle", detail: role.activity };
    case "unknown":
      return { word: "Status unavailable", tone: "idle" };
  }
}

// RoleLine shows one agent: its role (and the service it builds) and its
// state on one line, and what it is doing or last did on the next.
function RoleLine({ role }: { role: TeamRoleState }) {
  const shown = agentStatus(role);
  return (
    <li className="studio-role" data-tone={shown.tone}>
      <span className="studio-role-dot" aria-hidden="true" />
      <span className="studio-role-name">{roleName(role)}</span>
      <span className="studio-role-status">{shown.word}</span>
      {shown.detail !== undefined && <span className="studio-role-activity">{shown.detail}</span>}
    </li>
  );
}

// TeamStrip is the collapsed rail: one dot per agent, and a button that opens
// the rail.
export function TeamStrip({ roles, onOpen }: { roles: readonly TeamRoleState[]; onOpen: () => void }) {
  return (
    <button type="button" className="studio-team-strip" aria-label={"Show the team (" + roles.length + ")"} onClick={onOpen}>
      {roles.map((role) => (
        <span key={role.handle} className="studio-role-initial" data-tone={agentStatus(role).tone} title={roleName(role)}>
          {ROLE_TITLES[role.role].charAt(0)}
        </span>
      ))}
    </button>
  );
}

// roleName names an agent by its role, and by its service when it builds one.
function roleName(role: TeamRoleState): string {
  const title = ROLE_TITLES[role.role];
  return role.service_key === undefined ? title : title + " (" + role.service_key + ")";
}
