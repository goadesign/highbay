// role-labels.ts maps internal team wire identifiers ("guide", "builder",
// "test_writer") and saved changes into plain-English workspace labels and
// short scannable titles without exposing internal handles, channels, or
// revision digests.

import type { TeamMessage, TeamRoleState, WorkspaceChange } from "../types";

// AgentRole identifies a role on the Highbay project team.
export type AgentRole = TeamRoleState["role"];

// ChangeTitle names a saved change for the role's activity text.
export type ChangeTitle = Pick<WorkspaceChange, "change_id" | "summary">;

// ROLE_TITLES maps internal wire role keys to workspace role names.
export const ROLE_TITLES: Readonly<Record<AgentRole, string>> = {
  guide: "Architect",
  skeptic: "Skeptic",
  builder: "Builder",
  test_writer: "Tester",
};

// SENDER_TITLES maps conversation message sender roles to plain-English names.
export const SENDER_TITLES: Readonly<Record<TeamMessage["sender_role"], string>> = {
  you: "You",
  guide: "Architect",
  skeptic: "Skeptic",
  builder: "Builder",
  test_writer: "Tester",
  service: "Highbay",
  peer: "Teammate",
};

// RoleChipPresentation describes a role's status dot, label, and live activity.
export interface RoleChipPresentation {
  role: AgentRole;
  title: string;
  statusLabel: string;
  detail: string | null;
  tone: "idle" | "working" | "attention" | "error";
  isActive: boolean;
  needsAttention: boolean;
  hasTerminal: boolean;
}

// humanizeSlug converts a kebab-case or snake_case identifier into sentence case
// only as a fallback when no plain-English summary is available yet.
export function humanizeSlug(raw: string): string {
  const cleaned = raw.replace(/[-_]+/g, " ").trim();
  if (cleaned === "") {
    return "Untitled change";
  }
  return cleaned.charAt(0).toUpperCase() + cleaned.slice(1);
}

// changeShortTitle derives a scannable title from the first sentence or clause
// of summary so titles never show raw slugs or digests.
export function changeShortTitle(summary: string, fallbackId: string, maxChars = 56): string {
  const normalized = summary.replace(/\s+/g, " ").trim();
  if (normalized === "") {
    return humanizeSlug(fallbackId);
  }
  const firstClause = normalized.split(/(?<=[.!?])\s+|\s+[—–]\s+|;\s+/)[0] ?? normalized;
  const trimmed = firstClause.replace(/[.]+$/, "").trim();
  const base = trimmed !== "" ? trimmed : normalized;
  if (base.length <= maxChars) {
    return base;
  }
  const cut = base.slice(0, maxChars - 1);
  const lastSpace = cut.lastIndexOf(" ");
  return (lastSpace >= 24 ? cut.slice(0, lastSpace) : cut).trimEnd() + "…";
}

// findChangeTitle resolves active_change_id against known Change Cards.
function findChangeTitle(
  changeId: string | undefined,
  changes: readonly ChangeTitle[],
): string | null {
  if (changeId === undefined || changeId === "") {
    return null;
  }
  const match = changes.find((item) => item.change_id === changeId);
  return match !== undefined
    ? changeShortTitle(match.summary, match.change_id, 36)
    : humanizeSlug(changeId);
}

// describeRoleAttention explains why an agent needs user input in plain English.
export function describeRoleAttention(attention: TeamRoleState["attention"]): string {
  switch (attention) {
    case "permission":
      return "Needs permission";
    case "question":
      return "Asked a question";
    case "auth":
      return "Sign-in needed";
    case "silent":
      return "Paused in terminal";
    default:
      return "Needs your input";
  }
}

// describeRoleChip computes the Studio header and terminal tab summary for a role.
export function describeRoleChip(
  roleState: TeamRoleState | undefined,
  role: AgentRole,
  changes: readonly ChangeTitle[],
): RoleChipPresentation {
  const title = ROLE_TITLES[role];
  if (roleState === undefined || roleState.state === "not_started") {
    return {
      role,
      title,
      statusLabel: "Idle",
      detail: null,
      tone: "idle",
      isActive: false,
      needsAttention: false,
      hasTerminal: false,
    };
  }
  if (roleState.state === "ended") {
    return {
      role,
      title,
      statusLabel: "Stopped",
      detail: null,
      tone: "idle",
      isActive: false,
      needsAttention: false,
      hasTerminal: roleState.has_terminal,
    };
  }
  if (roleState.state === "error") {
    return {
      role,
      title,
      statusLabel: "Stopped with error",
      detail: roleState.activity ?? null,
      tone: "error",
      isActive: false,
      needsAttention: true,
      hasTerminal: roleState.has_terminal,
    };
  }
  if (roleState.state === "needs_you") {
    const reason = describeRoleAttention(roleState.attention);
    const changeTitle = findChangeTitle(roleState.active_change_id, changes);
    return {
      role,
      title,
      statusLabel: reason,
      detail: changeTitle !== null ? changeTitle + " · " + reason : reason,
      tone: "attention",
      isActive: true,
      needsAttention: true,
      hasTerminal: roleState.has_terminal,
    };
  }
  if (roleState.state === "starting") {
    return {
      role,
      title,
      statusLabel: "Starting…",
      detail: "Starting…",
      tone: "working",
      isActive: true,
      needsAttention: false,
      hasTerminal: roleState.has_terminal,
    };
  }
  if (roleState.state === "working") {
    const changeTitle = findChangeTitle(roleState.active_change_id, changes);
    const step =
      role === "guide"
        ? "Working"
        : roleState.activity ?? "Working";
    const detailText =
      role === "guide" && roleState.activity !== undefined
        ? "Working · last step: " + roleState.activity
        : step;
    return {
      role,
      title,
      statusLabel: step,
      detail: changeTitle !== null ? changeTitle + " · " + detailText : detailText,
      tone: "working",
      isActive: true,
      needsAttention: false,
      hasTerminal: roleState.has_terminal,
    };
  }
  if (roleState.state === "unknown") {
    return {
      role,
      title,
      statusLabel: "Status unavailable",
      detail: "Status unavailable",
      tone: "idle",
      isActive: false,
      needsAttention: false,
      hasTerminal: roleState.has_terminal,
    };
  }
  // "waiting": idle, the word the Studio's Team rail uses too. It never says
  // "Ready", which is what the Studio's bar says of a design.
  const changeTitle = findChangeTitle(roleState.active_change_id, changes);
  return {
    role,
    title,
    statusLabel: "Idle",
    detail: roleState.activity !== undefined
      ? (changeTitle !== null
          ? changeTitle + " · last step: " + roleState.activity
          : "Last step: " + roleState.activity)
      : null,
    tone: "idle",
    isActive: false,
    needsAttention: false,
    hasTerminal: roleState.has_terminal,
  };
}
