// role-labels.ts maps internal team wire identifiers ("guide", "builder",
// "test_writer") and Change Card records into plain-English Studio labels,
// short scannable titles, and deterministic 5-column Kanban placements without
// exposing internal handles, channels, or revision digests.

import type {
  ChangeBuild,
  ChangeList,
  ChangeListItem,
  TeamMessage,
  TeamRoleState,
} from "../types";

// StudioRole is one of the three collaborative agent roles in Highbay Studio.
export type StudioRole = TeamRoleState["role"];

// KanbanColumn identifies one of the five user-task columns on the Studio board.
export type KanbanColumn =
  | "planning"
  | "up_next"
  | "building"
  | "ready_to_merge"
  | "merged";

// ROLE_TITLES maps internal wire role keys to Highbay Studio role names.
export const ROLE_TITLES: Readonly<Record<StudioRole, string>> = {
  guide: "Architect",
  skeptic: "Skeptic",
  builder: "Builder",
  test_writer: "Tester",
};

// ROLE_ORDER lists the Studio roles in display order across header chips and tabs.
export const ROLE_ORDER: readonly StudioRole[] = ["guide", "skeptic", "builder", "test_writer"];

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

// KANBAN_COLUMN_TITLES names the five Studio board columns in workflow order.
export const KANBAN_COLUMN_TITLES: Readonly<Record<KanbanColumn, string>> = {
  planning: "Planning",
  up_next: "Up next",
  building: "Building",
  ready_to_merge: "Ready to merge",
  merged: "Merged",
};

// RoleChipPresentation describes a role's status dot, label, and live activity.
export interface RoleChipPresentation {
  role: StudioRole;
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
// of summary so tabs, chips, and Kanban cards never show raw slugs or digests.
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

// summaryRemainder returns the portion of summary not already shown in title so
// headings and Kanban cards do not repeat the opening sentence immediately below.
export function summaryRemainder(
  summary: string,
  title: string,
  compactCard = false,
): string {
  const normalized = summary.replace(/\s+/g, " ").trim();
  const cleanTitle = title.trim();
  if (normalized === "" || normalized.replace(/[.!?]+$/, "") === cleanTitle.replace(/[.!?]+$/, "")) {
    return "";
  }
  if (!cleanTitle.endsWith("…") && normalized.startsWith(cleanTitle)) {
    return normalized
      .slice(cleanTitle.length)
      .replace(/^[.!?—–;:]+\s*/, "")
      .trim();
  }
  if (compactCard && cleanTitle.endsWith("…")) {
    const prefix = cleanTitle.slice(0, -1).trim();
    if (prefix !== "" && normalized.startsWith(prefix)) {
      return normalized
        .slice(prefix.length)
        .replace(/^[,;:—–-]?\s*/, "")
        .trim();
    }
  }
  return normalized;
}

// isUserVisibleTeamMessage omits internal Highbay service wakeup pings directed
// at Builder/Tester (sender_role === "service") from the Architect chat rail.
export function isUserVisibleTeamMessage(msg: TeamMessage): boolean {
  return msg.sender_role !== "service";
}

// findChangeTitle resolves active_change_id against known Change Cards.
export function findChangeTitle(
  changeId: string | undefined,
  changes: readonly ChangeListItem[],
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
  role: StudioRole,
  changes: readonly ChangeListItem[],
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
  // "waiting"
  const changeTitle = findChangeTitle(roleState.active_change_id, changes);
  return {
    role,
    title,
    statusLabel: "Ready",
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

// isStudioRoleRelevant reports whether a role belongs in Studio Bar pills and
// Terminal Drawer tabs: Architect is always shown, while Builder and Tester
// appear only during an open build or while active, needing input, or holding a terminal.
export function isStudioRoleRelevant(
  chip: RoleChipPresentation,
  hasOpenBuild: boolean,
): boolean {
  return (
    chip.role === "guide" ||
    chip.isActive ||
    chip.needsAttention ||
    chip.hasTerminal ||
    (chip.role !== "skeptic" && hasOpenBuild)
  );
}

// classifyKanbanColumn places each ChangeListItem into exactly one of the five
// user-facing Kanban columns based on the server's open build, priority queue,
// and started-build taking state. A change is classified as "merged" only when
// its build taking state is "merged".
export function classifyKanbanColumn(
  item: ChangeListItem,
  list: ChangeList,
  buildsByChangeId?: ReadonlyMap<string, ChangeBuild>,
): KanbanColumn {
  const open = list.open_build;
  const loadedBuild = buildsByChangeId?.get(item.change_id);
  const started = loadedBuild?.build.state === "started" ? loadedBuild.build : null;

  if (open !== undefined && open.change_id === item.change_id) {
    const passed =
      started !== null
        ? started.taking.state === "passed"
        : item.latest_verification?.state === "passed" &&
          item.latest_verification.inputs_current;
    return passed ? "ready_to_merge" : "building";
  }
  if (list.build_queue.some((queued) => queued.change_id === item.change_id)) {
    return "up_next";
  }
  if (started?.taking.state === "merged") {
    return "merged";
  }
  return "planning";
}
