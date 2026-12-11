// roles.ts maps internal team wire identifiers ("guide", "builder",
// "test_writer") and saved changes into plain-English workspace labels,
// role avatar badges, and short scannable titles without exposing internal
// handles, channels, or revision digests.

import type {
  TeamMessage, TeamMessageRef, TeamRoleState, VerificationScenario,
  WorkspaceAgentRequest, WorkspaceAttention, WorkspaceChange,
} from "../types";

// AgentRole identifies a role on the Highbay project team.
export type AgentRole = TeamRoleState["role"];

// ConfigurableAgentRole identifies a standard role whose client/model choice
// and start/restart controls can be configured directly by the owner.
export type ConfigurableAgentRole = Exclude<AgentRole, "test_repair" | "legacy_cleanup">;

// isConfigurableAgentRole reports whether role supports Models choices and restart.
export function isConfigurableAgentRole(role: AgentRole): role is ConfigurableAgentRole {
  return role !== "test_repair" && role !== "legacy_cleanup";
}

// hasUserTerminal identifies a live terminal whose attachment an individual
// Start or Restart must preserve, even when its agent has stopped.
function hasUserTerminal(role: Pick<TeamRoleState, "has_terminal" | "terminal_managed">): boolean {
  return role.has_terminal && !role.terminal_managed;
}

// canStartRoleSession reports whether the stopped role can start on demand.
export function canStartRoleSession(
  role: Pick<TeamRoleState, "role" | "availability" | "assignment" | "has_terminal" | "terminal_managed">,
): boolean {
  return role.availability === "stopped" && !hasUserTerminal(role) && isConfigurableAgentRole(role.role) &&
    (role.role === "guide" || role.assignment === "unread" || role.assignment === "nothing_owed");
}

// canRestartErroredRole reports whether Highbay can restart an errored agent
// directly from the UI.
export function canRestartErroredRole(
  role: Pick<TeamRoleState, "role" | "state" | "availability" | "has_terminal" | "terminal_managed">,
): boolean {
  return role.state === "error" && !hasUserTerminal(role) && isConfigurableAgentRole(role.role) &&
    (role.availability === "running" || role.availability === "stopped");
}

// ServerRoleAttentionKind names every non-message role attention decision
// produced by the server in GetWorkspace.Waiting.
export type ServerRoleAttentionKind = Exclude<WorkspaceAgentRequest["kind"], "message">;

// RoleAttentionMap indexes GetWorkspace.Waiting's per-handle decisions so every
// UI surface shares one server-owned rule without client-side re-derivation.
export type RoleAttentionMap = ReadonlyMap<string, ServerRoleAttentionKind>;

// serverRoleAttentionByHandle projects GetWorkspace.Waiting onto a per-handle
// map, suppressing settled build workers whose exited terminal already cleared.
export function serverRoleAttentionByHandle(
  waiting: readonly WorkspaceAttention[],
  settledWorkerHandles?: ReadonlySet<string>,
): RoleAttentionMap {
  const map = new Map<string, ServerRoleAttentionKind>();
  for (const { request } of waiting) {
    if (request.type !== "agent" || request.value.kind === "message") continue;
    if (request.value.kind === "error" && settledWorkerHandles?.has(request.value.handle)) continue;
    if (!map.has(request.value.handle)) {
      map.set(request.value.handle, request.value.kind);
    }
  }
  return map;
}

// roleAttentionKind returns the server's waiting attention kind for role.
export function roleAttentionKind(
  role: Pick<TeamRoleState, "handle">,
  roleAttention: RoleAttentionMap,
): ServerRoleAttentionKind | undefined {
  return roleAttention.get(role.handle);
}

// roleOwesErrorRecovery reports whether GetWorkspace.Waiting flags role as an
// errored session that still owes recovery.
export function roleOwesErrorRecovery(
  role: Pick<TeamRoleState, "handle">,
  roleAttention: RoleAttentionMap,
): boolean {
  return roleAttention.get(role.handle) === "error";
}

// roleNeedsUserInput reports whether GetWorkspace.Waiting flags role for human
// terminal input (permission, auth, question, unknown, or owed silent).
export function roleNeedsUserInput(
  role: Pick<TeamRoleState, "handle">,
  roleAttention: RoleAttentionMap,
): boolean {
  const kind = roleAttention.get(role.handle);
  return kind !== undefined && kind !== "error";
}

// roleNeedsRecovery reports whether GetWorkspace.Waiting flags role for either
// terminal user input or active error recovery.
export function roleNeedsRecovery(
  role: Pick<TeamRoleState, "handle">,
  roleAttention: RoleAttentionMap,
): boolean {
  return roleAttention.has(role.handle);
}

// roleMatchesChangeScope is the single scope predicate shared by AgentWorkCard,
// stageWorkRoleHandles, BuildView, buildStageWorkers, and buildBarStatus so
// work lines, pulses, timers, and attention blockers stay bounded to the active
// change or build.
export function roleMatchesChangeScope(
  role: TeamRoleState,
  changeID?: string,
  changeIDs?: ReadonlySet<string>,
): boolean {
  if (role.role === "test_repair" || role.role === "legacy_cleanup") {
    return true;
  }
  const hasProgress = role.progress !== undefined;
  const workChangeID = hasProgress ? role.progress?.change_id : role.active_change_id;
  if (changeIDs !== undefined && changeIDs.size > 0) {
    if (workChangeID !== undefined) return changeIDs.has(workChangeID);
    if (hasProgress) return false;
    return (role.role === "builder" || role.role === "test_writer") && role.assignment !== "no_work";
  }
  if (changeID !== undefined) {
    return workChangeID === changeID;
  }
  return true;
}

// roleHasLiveWork reports whether role has starting state or active work
// evidence (reported progress, observed terminal activity, active operation
// step, or an active non-idle assignment). Keeps top-bar live beacons, active
// role faces, and channel footers quiet once the server retires stale
// pre-agreement design work on a settled change.
export function roleHasLiveWork(role: TeamRoleState): boolean {
  if (role.state === "starting") return true;
  if (role.state !== "working") return false;
  if (role.progress !== undefined) return true;
  if (role.observed_activity !== undefined && role.observed_activity.trim() !== "") return true;
  if (role.activity !== undefined && role.activity.trim() !== "") return true;
  return role.assignment !== "no_work";
}

// hasAgentAttentionWaiting reports whether server GetWorkspace.Waiting holds
// an active agent request (permission/auth/question prompt, active role error
// not already settled, or unanswered agent message). Driving the top-bar
// Agents attention dot from server waiting guarantees it never contradicts
// "Nothing needs you."
export function hasAgentAttentionWaiting(
  waiting: readonly WorkspaceAttention[],
  settledWorkerHandles?: ReadonlySet<string>,
  isMessageAnswered?: (ref: TeamMessageRef) => boolean,
): boolean {
  return waiting.some(({ request }) => {
    if (request.type !== "agent") return false;
    if (request.value.kind === "error" && settledWorkerHandles?.has(request.value.handle)) {
      return false;
    }
    if (
      request.value.kind === "message" &&
      request.value.message !== undefined &&
      isMessageAnswered?.(request.value.message) === true
    ) {
      return false;
    }
    return true;
  });
}

// hasLiveManagedWork reports whether any Highbay-managed agent has active live
// work, driving the top-bar Agents pulsating beacon.
export function hasLiveManagedWork(roles: readonly TeamRoleState[]): boolean {
  return roles.some((role) => role.availability === "running" && roleHasLiveWork(role));
}

// ChangeTitle names a saved change for the role's activity text.
export type ChangeTitle = Pick<WorkspaceChange, "change_id" | "summary">;

// ROLE_TITLES maps internal wire role keys to workspace role names.
export const ROLE_TITLES: Readonly<Record<AgentRole, string>> = {
  guide: "Architect",
  skeptic: "Skeptic",
  builder: "Builder",
  test_writer: "Tester",
  test_repair: "Test repair",
  legacy_cleanup: "Legacy cleanup",
};

// KnownSenderRole identifies a server-attributed Highbay role, the owner, or
// Highbay itself (excluding unbound external Chorus participants).
export type KnownSenderRole = Exclude<TeamMessage["sender_role"], "peer">;

// SENDER_TITLES maps known conversation sender roles to plain-English names.
export const SENDER_TITLES: Readonly<Record<KnownSenderRole, string>> = {
  you: "You",
  guide: "Architect",
  skeptic: "Skeptic",
  builder: "Builder",
  test_writer: "Tester",
  test_repair: "Test repair",
  legacy_cleanup: "Legacy cleanup",
  service: "Highbay",
};

// SENDER_INITIALS maps known conversation sender roles to one-letter avatar marks.
export const SENDER_INITIALS: Readonly<Record<KnownSenderRole, string>> = {
  you: "Y",
  guide: "A",
  skeptic: "S",
  builder: "B",
  test_writer: "T",
  test_repair: "R",
  legacy_cleanup: "L",
  service: "H",
};

// CrewFace represents an active role badge in the top workspace Agents pill.
export interface CrewFace {
  key: string;
  role: AgentRole;
  initial: string;
}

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

// activeCrewFaces summarizes currently working or server-flagged team roles
// for the workspace bar's Agents toggle pill (for example A, S, B×2, T).
export function activeCrewFaces(
  roles: readonly TeamRoleState[],
  roleAttention: RoleAttentionMap = new Map(),
): CrewFace[] {
  const active = roles.filter((role) => roleNeedsUserInput(role, roleAttention) || roleHasLiveWork(role));
  const faces: CrewFace[] = [];
  for (const kind of ["guide", "skeptic", "builder", "test_writer", "test_repair", "legacy_cleanup"] as const) {
    const matching = active.filter((role) => role.role === kind);
    if (matching.length === 0) continue;
    const base = SENDER_INITIALS[kind];
    faces.push({
      key: kind,
      role: kind,
      initial: matching.length > 1 ? `${base}×${matching.length}` : base,
    });
  }
  return faces;
}

// formatSenderName formats a live team role or mention with its human service
// title when the project has multiple services, omitting raw single-package slugs.
export function formatSenderName(
  senderRole: KnownSenderRole,
  serviceKey: string | undefined,
  serviceTitles?: ReadonlyMap<string, string>,
  singleServiceKey?: string,
): string {
  const base = SENDER_TITLES[senderRole];
  if (serviceKey === undefined || serviceKey === "" || senderRole !== "builder") {
    return base;
  }
  if (singleServiceKey !== undefined && serviceKey === singleServiceKey) {
    return base;
  }
  const title = serviceTitles?.get(serviceKey) ?? humanizeSlug(serviceKey);
  return `${base} · ${title}`;
}

// formatMessageSender formats the sender label for a conversation message using
// only the server's attributed role and handle (never overlaying mutable live
// Builder slot assignments onto historical posts). Unbound Chorus participants
// display their @handle rather than an ambiguous role label.
export function formatMessageSender(
  message: Pick<TeamMessage, "sender" | "sender_role">,
): string {
  if (message.sender_role === "peer") {
    return `@${message.sender}`;
  }
  return SENDER_TITLES[message.sender_role];
}

// messageSenderInitial returns the single-character avatar badge for one
// conversation message, deriving an unbound participant's mark from its handle.
export function messageSenderInitial(
  message: Pick<TeamMessage, "sender" | "sender_role">,
): string {
  if (message.sender_role === "peer") {
    return message.sender[0].toUpperCase();
  }
  return SENDER_INITIALS[message.sender_role];
}

// formatRelativeTime renders compact relative timestamps ("just now", "3 min ago")
// for live activity cards and channel rows.
export function formatRelativeTime(sentAtMs: number, nowMs = Date.now()): string {
  if (!Number.isFinite(sentAtMs) || sentAtMs <= 0) return "";
  const seconds = Math.max(0, Math.floor((nowMs - sentAtMs) / 1000));
  if (seconds < 60) return "just now";
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes} min ago`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours} hr ago`;
  return new Date(sentAtMs).toLocaleDateString([], { month: "short", day: "numeric" });
}

const SHORT_CLIENT_NAMES: Readonly<Record<NonNullable<TeamRoleState["attached_client"]>, string>> = {
  claude: "Claude Code",
  codex: "Codex",
  antigravity: "Antigravity",
  cursor: "Cursor",
  opencode: "OpenCode",
};

// formatRoleModelBadge returns a short client/model label for an active managed
// or user-attached role without exposing raw handles or launch flags.
export function formatRoleModelBadge(
  role: Pick<TeamRoleState, "launched" | "attached_client">,
): string | undefined {
  if (role.launched !== undefined) {
    const client = SHORT_CLIENT_NAMES[role.launched.client];
    return role.launched.model === undefined || role.launched.model === ""
      ? client
      : `${client} · ${role.launched.model}`;
  }
  return role.attached_client === undefined ? undefined : SHORT_CLIENT_NAMES[role.attached_client];
}

// formatShortDateTime formats an RFC3339 timestamp into a compact locale date/time string.
const shortDateTime = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });
export function formatShortDateTime(raw: string): string {
  const parsed = Date.parse(raw);
  return Number.isFinite(parsed) ? shortDateTime.format(new Date(parsed)) : raw;
}

// formatVerificationEnvironment translates internal suite tokens into plain
// user-facing descriptions shared by Validate, Evidence, Live trial, and Cleanup.
export function formatVerificationEnvironment(environment: string): string {
  const trimmed = environment.trim();
  switch (trimmed) {
    case "sim":
    case "simulation":
    case "test":
      return "simulated dependencies";
    case "scripted-model":
      return "simulated model responses";
    case "service-test":
      return "isolated service tests";
    default:
      return trimmed;
  }
}

// verificationScenarioOutcomeLabel translates a VerificationScenario outcome
// into plain user-facing wording shared by Validate, Evidence & runs, and Cleanup.
export function verificationScenarioOutcomeLabel(outcome: VerificationScenario["outcome"]): string {
  switch (outcome) {
    case "passed":
      return "Passed";
    case "failed":
      return "Failed";
    case "not_run":
      return "Did not run";
    case "harness_error":
      return "Could not run";
  }
}

// verificationScenarioBadgeVariant maps a VerificationScenario outcome to its
// Badge variant, reserving destructive styling strictly for failing tests.
export function verificationScenarioBadgeVariant(
  outcome: VerificationScenario["outcome"],
): "success" | "destructive" | "outline" {
  switch (outcome) {
    case "passed":
      return "success";
    case "failed":
      return "destructive";
    case "not_run":
    case "harness_error":
      return "outline";
  }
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

// formatBranchLabel keeps human-authored branch labels intact while turning
// raw snake_case or kebab-case keys (like "payment_declined_retry") into readable labels.
export function formatBranchLabel(label: string): string {
  const trimmed = label.trim();
  if (trimmed === "") return "";
  if (!/\s/.test(trimmed) && /[_-]/.test(trimmed)) {
    return humanizeSlug(trimmed);
  }
  return trimmed;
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
export function describeRoleAttention(
  attention: ServerRoleAttentionKind | TeamRoleState["attention"],
): string {
  switch (attention) {
    case "permission":
      return "Needs permission";
    case "question":
      return "Asked a question";
    case "auth":
      return "Sign-in needed";
    case "silent":
      return "Not responding";
    case "error":
      return "Stopped with error";
    default:
      return "Needs your input";
  }
}

// describeRoleChip computes the Studio header and terminal tab summary for a role.
export function describeRoleChip(
  roleState: TeamRoleState | undefined,
  role: AgentRole,
  changes: readonly ChangeTitle[],
  roleAttention: RoleAttentionMap = new Map(),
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
  const attention = roleAttentionKind(roleState, roleAttention);
  const idleArchitect = role === "guide" && attention === undefined &&
    (roleState.state === "ended" || roleState.state === "error");
  if (idleArchitect || roleState.state === "ended") {
    return {
      role,
      title,
      statusLabel: idleArchitect ? "Idle" : "Stopped",
      detail: null,
      tone: "idle",
      isActive: false,
      needsAttention: false,
      hasTerminal: roleState.has_terminal,
    };
  }
  if (attention === "error" || roleState.state === "error") {
    return {
      role,
      title,
      statusLabel: "Stopped with error",
      detail: roleState.activity ?? null,
      tone: "error",
      isActive: false,
      needsAttention: attention === "error",
      hasTerminal: roleState.has_terminal,
    };
  }
  if (attention !== undefined) {
    const reason = describeRoleAttention(attention);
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
