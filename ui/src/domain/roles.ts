// roles.ts maps internal team wire identifiers ("guide", "builder",
// "test_writer") and saved changes into plain-English workspace labels,
// role avatar badges, and short scannable titles without exposing internal
// handles, channels, or revision digests.

import type {
  BuildWorker, StudioAgreementBlocker, TeamMessage, TeamMessageRef, TeamRoleState, VerificationScenario,
  WorkspaceActivity, WorkspaceAgentRequest, WorkspaceAttention, WorkspaceChange,
} from "../types";
import { CLIENT_NAMES } from "./launch-choices";

// AgentRole identifies a role on the Highbay project team.
export type AgentRole = TeamRoleState["role"];

// ConfigurableAgentRole identifies a standard role whose client/model choice
// and start/restart controls can be configured directly by the owner.
export type ConfigurableAgentRole = Exclude<AgentRole, "test_repair" | "legacy_cleanup">;

// needsYouLabel names work that requires the person to act.
export const needsYouLabel = "Needs you";

// agentChecklistMark says how to mark an unfinished reported step from the
// agent's current state. The report itself can outlast the agent's work.
export function agentChecklistMark(state: TeamRoleState["agent_state"] | undefined) {
  switch (state?.type) {
    case "working":
    case "starting": return "working";
    case "needs_terminal_input": return "waiting";
    default: return "neutral";
  }
}

// isConfigurableAgentRole reports whether role supports Models choices and restart.
export function isConfigurableAgentRole(role: AgentRole): role is ConfigurableAgentRole {
  return role !== "test_repair" && role !== "legacy_cleanup";
}

// canStartRoleSession reads the action Highbay admitted for this agent.
export function canStartRoleSession(role: Pick<TeamRoleState, "launch_action">): boolean {
  return role.launch_action.type === "start";
}

// canRestartErroredRole keeps recovery reachable when Highbay has admitted a restart.
export function canRestartErroredRole(role: Pick<TeamRoleState, "agent_state" | "launch_action">): boolean {
  return role.launch_action.type === "restart" &&
    (role.agent_state.type === "recovery" || role.agent_state.type === "status_unavailable");
}

// canInspectTerminal keeps the existing terminal or start/recovery view reachable.
export function canInspectTerminal(role: TeamRoleState): boolean {
  const state = role.agent_state;
  return role.has_terminal || canRestartErroredRole(role) || canStartRoleSession(role) &&
    (state.type === "idle" && state.value.session === "not_started" ||
      state.type === "recovery" && (state.value.reason === "not_started" || state.value.reason === "launch_failed"));
}

// ServerRoleAttentionKind names every non-message role attention decision
// produced by the server in GetWorkspace.Waiting.
export type ServerRoleAttentionKind = WorkspaceAgentRequest["kind"];

// roleAttentionKind supplies the label key for the agent's observed request.
export function roleAttentionKind(role: Pick<TeamRoleState, "agent_state">): ServerRoleAttentionKind | undefined {
  const state = role.agent_state;
  if (state.type === "needs_terminal_input") {
    return state.value.reason === "unspecified" ? "unknown" : state.value.reason;
  }
  if (state.type === "recovery" && state.value.reason === "session_failed") {
    return "error";
  }
  if (state.type === "recovery" && state.value.reason === "first_turn_without_tools") {
    return state.value.reason;
  }
  return undefined;
}

// hasCompetingManagedTerminals indicates that the restart confirmation lists multiple sessions.
export function hasCompetingManagedTerminals(
  role: Pick<TeamRoleState, "launch_action" | "managed_terminal_ids">,
): boolean {
  return role.launch_action.type === "restart" && role.managed_terminal_ids.length > 1;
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

// workingAgentHandles selects the agents that Highbay currently observes working.
export function workingAgentHandles(
  roles: readonly TeamRoleState[], activity?: readonly WorkspaceActivity[],
): ReadonlySet<string> {
  const scoped = activity === undefined ? undefined : new Set(activity.flatMap(({ work }) =>
    work.flatMap(({ actor }) => actor.type === "agent" ? [actor.value.handle] : [])));
  return new Set(roles.filter((role) => role.agent_state.type === "working" &&
    (scoped === undefined || scoped.has(role.handle))).map((role) => role.handle));
}

// terminalActivityNotice describes the observed terminal turn. A turn may
// continue after the agent's saved work is complete.
export function terminalActivityNotice(role: TeamRoleState): string | undefined {
  return role.has_terminal && role.state === "working" ? "Terminal active" : undefined;
}

// hasAgentAttentionWaiting reports whether the server has an agent request or an open question.
export function hasAgentAttentionWaiting(waiting: readonly WorkspaceAttention[]): boolean {
  return waiting.some(({ request }) => request.type === "person_question" || request.type === "agent");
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

// formatRoleModelBadge returns a short client/model label for an active managed
// or user-attached role without exposing raw handles or launch flags.
export function formatRoleModelBadge(
  role: Pick<TeamRoleState, "launched" | "attached_client">,
): string | undefined {
  if (role.launched !== undefined) {
    const client = CLIENT_NAMES[role.launched.client];
    return role.launched.model === undefined || role.launched.model === ""
      ? client
      : `${client} · ${role.launched.model}`;
  }
  return role.attached_client === undefined ? undefined : CLIENT_NAMES[role.attached_client];
}

// formatShortDateTime formats an RFC3339 timestamp into a compact locale date/time string.
const shortDateTime = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });
export function formatShortDateTime(raw: string): string {
  const parsed = Date.parse(raw);
  return Number.isFinite(parsed) ? shortDateTime.format(new Date(parsed)) : raw;
}

// formatRecentClockTime shows when an event happened in the reader's local time.
// Events before today include their date.
const clockTime = new Intl.DateTimeFormat(undefined, { timeStyle: "short" });
export function formatRecentClockTime(sentAtMs: number, now = new Date()): string | undefined {
  const sent = new Date(sentAtMs);
  if (!Number.isFinite(sent.valueOf()) || sentAtMs <= 0) return undefined;
  return sent.toDateString() === now.toDateString() ? clockTime.format(sent) : shortDateTime.format(sent);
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
  attention: ServerRoleAttentionKind,
): string {
  switch (attention) {
    case "permission":
      return "Needs permission";
    case "question":
    case "unknown":
      return "Needs your input";
    case "auth":
      return "Sign-in needed";
    case "error":
      return "Agent error";
    case "first_turn_without_tools":
      return "Stopped before using Highbay";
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

// describeRoleChip presents the same state in a role chip, the status bar, and its activity row.
export function describeRoleChip(
  roleState: TeamRoleState | undefined,
  role: AgentRole,
  changes: readonly ChangeTitle[],
): RoleChipPresentation {
  const common = {
    role, title: ROLE_TITLES[role], detail: null,
    isActive: false, needsAttention: false, hasTerminal: roleState?.has_terminal === true,
  };
  if (roleState === undefined) return { ...common, statusLabel: "Not started", tone: "idle" };
  const state = roleState.agent_state;
  const changeTitle = findChangeTitle(roleState.active_change_id, changes);
  const onChange = (text: string) => changeTitle === null ? text : `${changeTitle} · ${text}`;
  switch (state.type) {
    case "needs_terminal_input": {
      const reason = state.value.reason;
      const statusLabel = describeRoleAttention(reason === "unspecified" ? "unknown" : reason);
      const detail = state.value.terminal === "attached" ? "Respond in your own terminal" : statusLabel;
      return { ...common, statusLabel, detail: onChange(detail), tone: "attention", needsAttention: true };
    }
    case "recovery": {
      const statusLabel = {
        not_started: "Not started",
        session_failed: describeRoleError(roleState.availability),
        launch_failed: "Couldn’t start",
        first_turn_without_tools: describeRoleAttention("first_turn_without_tools"),
        stopped_while_owed: "Stopped before finishing",
        stopped_before_open: "Stopped before opening your request",
      }[state.value.reason];
      return { ...common, statusLabel, tone: "error", needsAttention: true };
    }
    case "starting":
      return { ...common, statusLabel: "Starting…", tone: "idle" };
    case "working": {
      const step = role === "guide" ? "Working" : roleState.activity ?? "Working";
      return { ...common, statusLabel: step, detail: onChange(step), tone: "working", isActive: true };
    }
    case "queued":
      return { ...common, statusLabel: "Queued", tone: "idle" };
    case "status_unavailable": {
      const report = state.value.last_report;
      const detail = report === undefined ? null : `${report.headline} · ${formatRelativeTime(Date.parse(report.reported_at))}`;
      return { ...common, statusLabel: "Status unavailable", detail, tone: "idle" };
    }
    case "paused":
      return { ...common, statusLabel: "Paused", tone: "idle" };
    case "idle": {
      const statusLabel = {
        not_started: "Not started", waiting: "Idle", failed: "Reported an error", stopped: "Stopped", unknown: "Idle",
      }[state.value.session];
      const detail = roleState.activity === undefined ? null : onChange(`Last step: ${roleState.activity}`);
      return { ...common, statusLabel, detail, tone: state.value.session === "failed" ? "error" : "idle" };
    }
  }
}
