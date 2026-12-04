// studio-team.tsx renders the Team rail of the Studio: each agent of the
// team with what it is doing and, when it has one, a way to its terminal,
// and under them one line that says where the Skeptic's review of the
// change stands; and, when the rail is collapsed, the strip of one dot per
// agent that reopens it.

import React from "react";
import type { TeamRoleState } from "../types";
import { ROLE_TITLES, describeRoleChip } from "../components/role-labels";
import { Button } from "../components/shadcn";
import { type ReviewTarget, reviewLine } from "./needs-you-model";
import type { StudioSubject } from "./studio-model";

// TeamPanel lists the agents of the team with what each is doing, and under
// them, when a change is on screen and while it can matter, where the
// Skeptic's review stands. With terminalsOnly it lists only the agents that
// have a terminal. onOpenTerminal opens an agent's terminal from the button
// that asked, or closes it when it is the one open; without it the rows
// offer none. terminalOpen names the role whose terminal is open, if any.
// onShowReview opens, in the panel of what awaits the user's decision, what
// the review line names (see reviewLine); without it the line says how many
// and leads nowhere.
export function TeamPanel({
  subject,
  terminalsOnly,
  onOpenTerminal,
  terminalOpen,
  onShowReview,
}: {
  subject: StudioSubject;
  terminalsOnly: boolean;
  onOpenTerminal?: (role: TeamRoleState, invoker: HTMLElement) => void;
  terminalOpen?: string;
  onShowReview?: (target: ReviewTarget) => void;
}) {
  const roles = subject.team.roles.filter((role) => !terminalsOnly || role.has_terminal);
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
            <RoleLine key={role.handle} role={role} onOpenTerminal={onOpenTerminal} open={terminalOpen === role.role} />
          ))}
        </ul>
      )}
      {!terminalsOnly && subject.change !== null && <ReviewLine subject={subject} onShowReview={onShowReview} />}
    </div>
  );
}

// ReviewLine says in one line where the Skeptic's review of the revision on
// screen stands, or nothing once that no longer matters. Once the review
// finished with review notes that await the user, the line is a button that
// opens what its words name.
function ReviewLine({
  subject,
  onShowReview,
}: {
  subject: StudioSubject;
  onShowReview?: (target: ReviewTarget) => void;
}) {
  const line = reviewLine(subject.studio);
  if (line === undefined) {
    return null;
  }
  const target = line.target;
  return (
    <p className="studio-review-line" data-review={subject.studio.skeptic_status}>
      {target !== undefined && onShowReview !== undefined ? (
        <button type="button" className="studio-review-link" onClick={() => onShowReview(target)}>
          {line.words} <span aria-hidden="true">→</span>
        </button>
      ) : (
        line.words
      )}
    </p>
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
// state on one line, and what it is doing or last did on the next, with a
// button to its terminal when it has one, which says whether that terminal
// is open.
function RoleLine({
  role,
  onOpenTerminal,
  open,
}: {
  role: TeamRoleState;
  onOpenTerminal?: (role: TeamRoleState, invoker: HTMLElement) => void;
  open: boolean;
}) {
  const shown = agentStatus(role);
  return (
    <li className="studio-role" data-tone={shown.tone} data-role={role.role} data-service-key={role.service_key}>
      <span className="studio-role-dot" aria-hidden="true" />
      <span className="studio-role-name">{roleName(role)}</span>
      <span className="studio-role-status">{shown.word}</span>
      {role.has_terminal && onOpenTerminal !== undefined && (
        <Button
          variant="ghost"
          className="studio-role-terminal"
          aria-label={"Terminal of the " + roleName(role)}
          aria-expanded={open}
          aria-controls={open ? "highbay-terminal-drawer" : undefined}
          onClick={(event) => onOpenTerminal(role, event.currentTarget)}
        >
          Terminal
        </Button>
      )}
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
