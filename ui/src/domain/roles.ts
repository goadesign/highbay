// roles.ts maps internal team wire identifiers ("guide", "builder",
// "test_writer") and saved changes into plain-English workspace labels,
// role avatar badges, and short scannable titles without exposing internal
// handles, channels, or revision digests.

import type {
  BuildWorker, StudioAgreementBlocker, TeamMessage, TeamMessageRef, TeamRoleState, VerificationScenario,
  WorkspaceActivity, WorkspaceAgentActivity, WorkspaceAgentRequest, WorkspaceAttention, WorkspaceChange,
} from "../types";

// AgentRole identifies a role on the Highbay project team.
export type AgentRole = TeamRoleState["role"];

// ConfigurableAgentRole identifies a standard role whose client/model choice
// and start/restart controls can be configured directly by the owner.
export type ConfigurableAgentRole = Exclude<AgentRole, "test_repair" | "legacy_cleanup">;

// needsYouLabel names work that requires the person to act.
export const needsYouLabel = "Needs you";

// isConfigurableAgentRole reports whether role supports Models choices and restart.
export function isConfigurableAgentRole(role: AgentRole): role is ConfigurableAgentRole {
  return role !== "test_repair" && role !== "legacy_cleanup";
}

// canStartRoleSession reports whether the stopped role can start on demand.
export function canStartRoleSession(
  role: Pick<TeamRoleState, "role" | "availability" | "assignment">,
): boolean {
  return role.availability === "stopped" && isConfigurableAgentRole(role.role) &&
    (role.role === "guide" || role.assignment === "unread" || role.assignment === "nothing_owed");
}

// canStartRoleInModels reports whether Models renders a Start action for this
// observed role instance. Needs you and Activity own recovery for an existing
// errored Architect terminal.
export function canStartRoleInModels(
  role: Pick<TeamRoleState, "role" | "state" | "availability" | "assignment" | "has_terminal">,
): boolean {
  const guideNeedsRestart = role.role === "guide" && role.state === "error" && role.has_terminal;
  return canStartRoleSession(role) && !guideNeedsRestart;
}

// canRestartErroredRole reports whether Highbay can restart an errored agent
// directly from the UI.
export function canRestartErroredRole(
  role: Pick<TeamRoleState, "role" | "state" | "availability">,
): boolean {
  return role.state === "error" && isConfigurableAgentRole(role.role) &&
    (role.availability === "running" || role.availability === "stopped");
}

// terminalRestartCanStart reports whether a role's Restart press can go
// straight to start_team_role: the role is stopped and startable, and a
// Builder names the service_key the start call requires. The start call
// refuses when a session is already live, so this route can never end one
// unwarned. Every restart_team_role call sits behind a confirmation instead
// (see restartTerminal in model-actions): running, unknown, and stopped
// roles outside this set ask first; connected roles are not offered Restart
// at all.
export function terminalRestartCanStart(
  role: Pick<TeamRoleState, "role" | "availability" | "assignment" | "service_key">,
): boolean {
  return canStartRoleSession(role) && (role.role !== "builder" || role.service_key !== undefined);
}

// canInspectTerminal keeps a live terminal and existing first-start or error
// recovery views reachable in the terminal switcher.
export function canInspectTerminal(role: TeamRoleState): boolean {
  return role.has_terminal || canRestartErroredRole(role) ||
    (role.state === "not_started" && canStartRoleSession(role));
}

// ServerRoleAttentionKind names every non-message role attention decision
// produced by the server in GetWorkspace.Waiting.
export type ServerRoleAttentionKind = WorkspaceAgentRequest["kind"];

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
    if (request.type !== "agent") continue;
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

// roleOwesRestart reports whether GetWorkspace.Waiting offers session recovery.
export function roleOwesRestart(
  role: Pick<TeamRoleState, "handle">,
  roleAttention: RoleAttentionMap,
): boolean {
  const kind = roleAttention.get(role.handle);
  return kind === "error" || kind === "first_turn_without_tools";
}

// hasCompetingManagedTerminals identifies roles the person can recover by
// confirming a restart of the competing Highbay sessions.
export function hasCompetingManagedTerminals(
  role: Pick<TeamRoleState, "role" | "availability" | "managed_terminal_ids">,
): boolean {
  return isConfigurableAgentRole(role.role) && role.availability !== "connected" && role.managed_terminal_ids.length > 1;
}

// roleNeedsUserInput reports whether GetWorkspace.Waiting flags role for human
// terminal input (permission, auth, question, or an unspecified prompt).
export function roleNeedsUserInput(
  role: Pick<TeamRoleState, "handle">,
  roleAttention: RoleAttentionMap,
): boolean {
  const kind = roleAttention.get(role.handle);
  return kind !== undefined && !roleOwesRestart(role, roleAttention);
}

// roleNeedsRecovery reports whether GetWorkspace.Waiting flags role for either
// terminal user input or active error recovery.
export function roleNeedsRecovery(
  role: Pick<TeamRoleState, "handle">,
  roleAttention: RoleAttentionMap,
): boolean {
  return roleAttention.has(role.handle);
}

// roleMatchesChangeScope checks whether role activity belongs to the change or
// one of the agreements in the build.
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

// agentActivityIsWorking identifies the server-selected states that count as live work.
export function agentActivityIsWorking(state: WorkspaceAgentActivity["state"]): boolean {
  if (state.type !== "current") return false;
  const { status } = state.value;
  return status === "starting" || status === "reading" || status === "working";
}

// workingAgentHandles selects agents with current work for the workspace's indicators.
export function workingAgentHandles(activity: readonly WorkspaceActivity[]): ReadonlySet<string> {
  const handles = new Set<string>();
  for (const group of activity) {
    for (const { actor } of group.work) {
      if (actor.type === "agent" && agentActivityIsWorking(actor.value.state)) handles.add(actor.value.handle);
    }
  }
  return handles;
}

// terminalActivityNotice describes a working terminal without attributing its
// activity to a particular request or message.
export function terminalActivityNotice(role: TeamRoleState): string | undefined {
  return role.has_terminal && role.state === "working" ? "Terminal active" : undefined;
}

// hasAgentAttentionWaiting reports whether server GetWorkspace.Waiting holds
// an active agent request (permission/auth/question prompt, active role error
// not already settled, or an open person question). Driving the top-bar
// Agents attention dot from server waiting guarantees it never contradicts
// "Nothing needs you."
export function hasAgentAttentionWaiting(
  waiting: readonly WorkspaceAttention[],
  settledWorkerHandles?: ReadonlySet<string>,
): boolean {
  return waiting.some(({ request }) => {
    if (request.type === "person_question") return true;
    if (request.type !== "agent") return false;
    if (request.value.kind === "error" && settledWorkerHandles?.has(request.value.handle)) {
      return false;
    }
    return true;
  });
}

// hasLiveManagedWork reports whether any Highbay-managed agent has active live
// work, driving the top-bar Agents pulsating beacon.
export function hasLiveManagedWork(roles: readonly TeamRoleState[], working: ReadonlySet<string>): boolean {
  return roles.some((role) => role.availability === "running" && working.has(role.handle));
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

// copyReviewTitle names the worker who owns the copy in Needs you.
export function copyReviewTitle(
  worker: BuildWorker | undefined,
  serviceTitles?: ReadonlyMap<string, string>,
  singleServiceKey?: string,
): string {
  if (worker === undefined) return "Review the working copy";
  const name = worker.role === "test_writer" ? "Tester" : worker.service_key === undefined ? "Builder"
    : serviceBuilderTitle(worker.service_key, serviceTitles, singleServiceKey);
  return `Review the ${name}’s working copy`;
}

// serviceBuilderTitle names the Builder of one service in a sentence or
// title: "Builder" when the build has one service, otherwise "Shop Builder".
export function serviceBuilderTitle(
  serviceKey: string,
  serviceTitles?: ReadonlyMap<string, string>,
  singleServiceKey?: string,
): string {
  return serviceKey === singleServiceKey
    ? "Builder" : `${serviceTitles?.get(serviceKey) ?? humanizeSlug(serviceKey)} Builder`;
}

// uncommittedCopyFiles describes the paths counted by the completed check.
export function uncommittedCopyFiles(count: number): string {
  return `${count} uncommitted ${count === 1 ? "file" : "files"}`;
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
    return "Untitled request";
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

// sentenceEnd closes a sentence when its last displayed words lack punctuation.
export function sentenceEnd(words: string): string {
  return /[.!?…]$/u.test(words.trimEnd()) ? "" : ".";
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
    case "error":
      return "Agent error";
    case "first_turn_without_tools":
      return "First turn used no Highbay tools";
    default:
      return needsYouLabel;
  }
}

// describeRoleError distinguishes a confirmed stop from an error a session reported.
export function describeRoleError(availability: TeamRoleState["availability"]): string {
  return availability === "stopped" ? "Stopped with error" : "Reported an error";
}

// firstTurnWithoutTools names the managed role whose first assigned turn ended
// without an admitted Highbay tool call.
export function firstTurnWithoutTools(name: string): string {
  return `The ${name} finished its first turn without using Highbay’s tools.`;
}

// onlyReviewHolds reports that nothing the team still owes holds Agree: an
// active architecture choice, a separate repair, an existing program, an
// unreadable dependency comparison or the Skeptic's review keeps the evaluated
// proposal and its diagram in view.
export function onlyReviewHolds(blockers: readonly StudioAgreementBlocker[]): boolean {
  return blockers.length > 0 && blockers.every(({ kind }) => kind === "architecture_choice" ||
    kind === "architecture_repair" || kind === "existing_program" ||
    kind === "dependencies_unavailable" || kind === "skeptic_running");
}

// agreementBlockerPersonText writes the person's sentence for an Agreement
// blocker. The server's message is the Architect's fact (it names the tool to
// run and carries compiler output); for the three evaluation states the
// person reads these plain lines instead. Every other kind keeps the
// server's message.
export function agreementBlockerPersonText(blocker: StudioAgreementBlocker): string {
  switch (blocker.kind) {
    case "evaluation_failed":
      return "Highbay couldn't check the design. The Architect fixes the problem, then you can confirm it.";
    case "evaluation_not_run":
      return "Highbay hasn't checked the design yet.";
    case "evaluation_running":
      return "Highbay is checking the design…";
    default:
      return blocker.message;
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
      statusLabel: "Not started",
      detail: null,
      tone: "idle",
      isActive: false,
      needsAttention: false,
      hasTerminal: false,
    };
  }
  const attention = roleAttentionKind(roleState, roleAttention);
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
  if (attention === "error" || roleState.state === "error") {
    return {
      role,
      title,
      statusLabel: describeRoleError(roleState.availability),
      detail: null,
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
