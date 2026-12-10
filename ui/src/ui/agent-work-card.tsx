// Reusable live work-progress card and single-precedence work resolver driven
// by observed role state, report_progress checklists, and live terminal status
// across Discover, Design, Build, and Validate. Observed state always governs
// liveness; unmanaged or offline sessions stay motionless without fake progress.
import React, { useEffect, useState } from "react";
import {
  formatElapsedDuration, formatRelativeTime, formatSenderName, roleHasLiveWork, roleMatchesChangeScope, roleNeedsRecovery,
} from "../domain/roles";
export { roleMatchesChangeScope };
import type { ProgressStep, TeamMessage, TeamRoleState } from "../types";
import { Icon } from "./icon";
import { LinkButton } from "./primitives";
import { AgentMessageCallout, RoleAvatar, StageAttentionBanner } from "./team-activity";

export interface RoleLiveWork {
  source: "progress" | "observed" | "activity";
  headline: string;
  stageLabel?: string;
  steps: readonly ProgressStep[];
  nextStep?: string;
  updatedAtMs?: number;
  sinceMs?: number;
}

export interface AgentWorkCardProps {
  // roles are the active working roles relevant to the current stage.
  roles: readonly TeamRoleState[];
  // changeID scopes progress cards so work on another change never leaks in.
  changeID?: string;
  // changeIDs scopes multi-agreement build cards across every included change.
  changeIDs?: ReadonlySet<string>;
  // offline pauses active pulsing animation while the browser is reconnecting.
  offline?: boolean;
  // compact collapses multi-step checklists into a single-line live status strip
  // so human decisions and primary proposal/verdict content stay above the fold.
  compact?: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  // onFocusAgent opens Project channel focused on the clicked role (channel-first).
  onFocusAgent?: (role: TeamRoleState) => void;
}

const STAGE_LABELS: Readonly<Record<string, string>> = {
  discovering: "Discovering",
  designing: "Designing",
  reviewing: "Reviewing",
  building: "Building",
  testing: "Writing tests",
  verifying: "Verifying",
  fixing: "Fixing",
};

function parseTimestampMs(raw: string | undefined): number | undefined {
  if (raw === undefined || raw === "") return undefined;
  const parsed = Date.parse(raw);
  return Number.isFinite(parsed) ? parsed : undefined;
}

// useLiveNow ticks once per second only while active is true so elapsed timers
// stay visibly alive during active builds and checks with zero idle overhead.
export function useLiveNow(active: boolean): number {
  const [nowMs, setNowMs] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return;
    setNowMs(Date.now());
    const timer = window.setInterval(() => setNowMs(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [active]);
  return nowMs;
}

// resolveRoleLiveWork selects the last reported checklist or one current
// source of activity. A checklist can stay visible between turns.
export function resolveRoleLiveWork(role: TeamRoleState): RoleLiveWork | undefined {
  if (role.state === "starting") {
    return {
      source: "activity",
      headline: role.activity?.trim() || "Starting…",
      steps: [],
      sinceMs: parseTimestampMs(role.state_since),
    };
  }
  const working = role.state === "working";
  const betweenSteps = role.state === "waiting" || role.state === "needs_you";
  if (!working && (!betweenSteps || role.progress === undefined)) return undefined;
  const stateSinceMs = working ? parseTimestampMs(role.state_since) : undefined;
  if (role.progress !== undefined) {
    return {
      source: "progress",
      headline: role.progress.headline,
      stageLabel: STAGE_LABELS[role.progress.stage],
      steps: role.progress.steps ?? [],
      nextStep: role.progress.next_step,
      updatedAtMs: parseTimestampMs(role.progress.updated_at),
      sinceMs: stateSinceMs,
    };
  }
  const observed = role.observed_activity?.trim();
  if (observed !== undefined && observed !== "") {
    return {
      source: "observed",
      headline: observed,
      steps: [],
      sinceMs: stateSinceMs,
    };
  }
  const activity = role.activity?.trim();
  if (activity !== undefined && activity !== "") {
    return {
      source: "activity",
      headline: activity,
      steps: [],
      sinceMs: parseTimestampMs(role.activity_since) ?? stateSinceMs,
    };
  }
  return undefined;
}

// resolveScopedRoleLiveWork applies resolveRoleLiveWork and roleMatchesChangeScope
// so AgentWorkCard and inline Build worker cards never disagree or leak
// progress from a previous build target.
export function resolveScopedRoleLiveWork(
  role: TeamRoleState,
  changeID?: string,
  changeIDs?: ReadonlySet<string>,
): RoleLiveWork | undefined {
  const work = resolveRoleLiveWork(role);
  if (work === undefined) return undefined;
  return roleMatchesChangeScope(role, changeID, changeIDs) ? work : undefined;
}

// activeStageWorkRoles returns working roles with live work belonging to the
// current change or multi-agreement build. Unbound work renders only on Project
// home (no change scope), keeping AgentWorkCard and StageLiveRegion aligned.
function activeStageWorkRoles(
  roles: readonly TeamRoleState[],
  changeID?: string,
  changeIDs?: ReadonlySet<string>,
): { role: TeamRoleState; work: RoleLiveWork }[] {
  const active: { role: TeamRoleState; work: RoleLiveWork }[] = [];
  for (const role of roles) {
    const work = resolveScopedRoleLiveWork(role, changeID, changeIDs);
    if (work === undefined) continue;
    active.push({ role, work });
  }
  return active;
}

// stageWorkRoleHandles returns the handles of roles currently rendered in
// AgentWorkCard for stage/change scope so secondary channel footers never
// repeat a second working-status line for the same role.
export function stageWorkRoleHandles(
  stage: StageLiveRegionProps["stage"],
  roles: readonly TeamRoleState[],
  changeID?: string,
  changeIDs?: ReadonlySet<string>,
): ReadonlySet<string> {
  const stageRoles = STAGE_WORK_ROLES[stage];
  const relevant = roles.filter((role) => stageRoles.includes(role.role));
  return new Set(activeStageWorkRoles(relevant, changeID, changeIDs).map(({ role }) => role.handle));
}

// RoleLiveWorkBody renders the single-precedence headline, ordered checklist,
// and next-step note shared by AgentWorkCard and inline Build worker cards.
export function RoleLiveWorkBody({ work }: { work: RoleLiveWork }) {
  return (
    <>
      <p className="agent-work-headline">{work.headline}</p>
      {work.steps.length === 0 ? null : (
        <ol className="agent-work-steps">
          {work.steps.map((step, index) => (
            <li
              key={`${index}-${step.title}`}
              data-status={step.status}
              aria-current={step.status === "in_progress" ? "step" : undefined}
            >
              <span className="agent-work-mark" aria-hidden="true">
                {step.status === "done" ? <Icon name="check" /> : null}
              </span>
              <span className="agent-work-step-copy">
                <span>{step.title}</span>
                {step.detail === undefined ? null : (
                  <span className="agent-work-step-detail">{step.detail}</span>
                )}
              </span>
            </li>
          ))}
        </ol>
      )}
      {work.nextStep === undefined ? null : (
        <p className="agent-work-next">Next: {work.nextStep}</p>
      )}
    </>
  );
}

// AgentWorkCard renders calm, unframed live checklists or single-precedence
// observed work notes for actively working roles, with ticking elapsed time and
// zero false motion for unmanaged or offline sessions.
export function AgentWorkCard({
  roles,
  changeID,
  changeIDs,
  offline = false,
  compact = false,
  serviceTitles,
  singleServiceKey,
  onFocusAgent,
}: AgentWorkCardProps) {
  const active = activeStageWorkRoles(roles, changeID, changeIDs);
  const needsTick = !offline && active.some(({ role, work }) =>
    roleHasLiveWork(role) && (work.sinceMs !== undefined || work.updatedAtMs !== undefined));
  const nowMs = useLiveNow(needsTick);
  if (active.length === 0) return null;

  if (compact) {
    return (
      <section className="agent-work-strip" aria-label="Live agent work">
        {active.map(({ role, work }) => {
          const title = formatSenderName(role.role, role.service_key, serviceTitles, singleServiceKey);
          const working = roleHasLiveWork(role);
          const animate = !offline && working && role.terminal_managed;
          const timing = !working ? "" : work.updatedAtMs !== undefined
            ? formatRelativeTime(work.updatedAtMs, nowMs)
            : work.sinceMs !== undefined
              ? formatElapsedDuration(work.sinceMs, nowMs)
              : "";
          const doneCount = work.steps.filter((step) => step.status === "done").length;
          const stepCounter = work.steps.length > 0 ? `${doneCount}/${work.steps.length}` : "";
          return (
            <div key={role.handle} className="agent-work-chip" data-animated={animate || undefined}>
              <RoleAvatar role={role.role} />
              {onFocusAgent !== undefined ? (
                <LinkButton variant="quiet" onClick={() => onFocusAgent(role)}>
                  {title}
                </LinkButton>
              ) : (
                <strong>{title}</strong>
              )}
              {!role.terminal_managed ? (
                <span className="agent-work-external">in your session</span>
              ) : null}
              <span className="agent-work-dot" data-pulse={animate || undefined} aria-hidden="true" />
              <span className="agent-work-chip-copy">{work.headline}</span>
              {stepCounter === "" ? null : <span className="agent-work-stage">{stepCounter}</span>}
              {timing === "" ? null : <time className="agent-work-age">{timing}</time>}
            </div>
          );
        })}
      </section>
    );
  }

  return (
    <section className="agent-work-stack" aria-label="Live agent work">
      {active.map(({ role, work }) => {
        const title = formatSenderName(role.role, role.service_key, serviceTitles, singleServiceKey);
        const working = roleHasLiveWork(role);
        const animate = !offline && working && role.terminal_managed;
        const timing = !working ? "" : work.updatedAtMs !== undefined
          ? formatRelativeTime(work.updatedAtMs, nowMs)
          : work.sinceMs !== undefined
            ? formatElapsedDuration(work.sinceMs, nowMs)
            : "";

        return (
          <article key={role.handle} className="agent-work-card" data-animated={animate || undefined}>
            <div className="agent-work-head">
              <RoleAvatar role={role.role} />
              <div className="agent-work-title">
                {onFocusAgent !== undefined ? (
                  <LinkButton variant="quiet" onClick={() => onFocusAgent(role)}>
                    {title}
                  </LinkButton>
                ) : (
                  <strong>{title}</strong>
                )}
                {!role.terminal_managed ? (
                  <span className="agent-work-external">in your session</span>
                ) : null}
                {work.stageLabel === undefined ? null : (
                  <span className="agent-work-stage">{work.stageLabel}</span>
                )}
                <span className="agent-work-dot" data-pulse={animate || undefined} aria-hidden="true" />
                {timing === "" ? null : <time className="agent-work-age">{timing}</time>}
              </div>
            </div>
            <RoleLiveWorkBody work={work} />
          </article>
        );
      })}
    </section>
  );
}

export interface StageLiveRegionProps {
  stage: "project" | "discover" | "design" | "build" | "validate";
  roles: readonly TeamRoleState[];
  settledWorkerHandles?: ReadonlySet<string>;
  changeID?: string;
  changeIDs?: ReadonlySet<string>;
  offline?: boolean;
  disabled?: boolean;
  showWorkCard?: boolean;
  compactWorkCard?: boolean;
  attentionMessage?: TeamMessage;
  attentionQuotedParent?: TeamMessage;
  sendingReply?: boolean;
  replyError?: string | null;
  restartingHandle?: string | null;
  restartErrorHandle?: string | null;
  restartErrorMessage?: string | null;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  onQuickReply?: (message: TeamMessage, text: string) => Promise<boolean>;
  onClearReplyError?: () => void;
  onReply: (message: TeamMessage) => void;
  onOpenChannel: () => void;
  onDismissMessage: (messageID: string) => void;
  onFocusAgent: (role: TeamRoleState, messageID?: string) => void;
  onOpenTerminal: (role: TeamRoleState) => void;
  onRestartRole?: (role: TeamRoleState) => void;
}

const STAGE_WORK_ROLES: Readonly<Record<StageLiveRegionProps["stage"], readonly TeamRoleState["role"][]>> = {
  project: ["guide", "skeptic", "builder", "test_writer", "test_repair", "legacy_cleanup"],
  discover: ["guide", "test_repair", "legacy_cleanup"],
  design: ["guide", "skeptic"],
  build: ["builder", "test_writer"],
  validate: ["builder", "test_writer", "guide"],
};

// StageLiveRegion composes the top-of-stage attention banner (needs_you),
// unanswered agent reply callout, and stage-relevant live AgentWorkCard into
// one consistent surface rendered via StageBannerProvider across every stage.
export function StageLiveRegion({
  stage,
  roles,
  settledWorkerHandles,
  changeID,
  changeIDs,
  offline = false,
  disabled = false,
  showWorkCard = true,
  compactWorkCard = false,
  attentionMessage,
  attentionQuotedParent,
  sendingReply = false,
  replyError = null,
  restartingHandle = null,
  restartErrorHandle = null,
  restartErrorMessage = null,
  serviceTitles,
  singleServiceKey,
  onQuickReply,
  onClearReplyError,
  onReply,
  onOpenChannel,
  onDismissMessage,
  onFocusAgent,
  onOpenTerminal,
  onRestartRole,
}: StageLiveRegionProps) {
  const allowed = STAGE_WORK_ROLES[stage];
  const stageRoles = roles.filter((role) => allowed.includes(role.role));
  const hasBlocked = !offline && roles.some((role) =>
    !(role.state === "error" && settledWorkerHandles?.has(role.handle)) && roleNeedsRecovery(role));
  const hasWork = showWorkCard && activeStageWorkRoles(stageRoles, changeID, changeIDs).length > 0;
  if (!hasBlocked && attentionMessage === undefined && !hasWork) return null;

  return (
    <div className="stage-live-region">
      <StageAttentionBanner
        roles={roles}
        settledWorkerHandles={settledWorkerHandles}
        offline={offline}
        disabled={disabled}
        serviceTitles={serviceTitles}
        singleServiceKey={singleServiceKey}
        restartingHandle={restartingHandle}
        restartErrorHandle={restartErrorHandle}
        restartErrorMessage={restartErrorMessage}
        onOpenTerminal={onOpenTerminal}
        onFocusAgent={(role) => onFocusAgent(role)}
        onRestartRole={onRestartRole}
      />
      {attentionMessage === undefined ? null : (
        <AgentMessageCallout
          message={attentionMessage}
          quotedParent={attentionQuotedParent}
          roles={roles}
          serviceTitles={serviceTitles}
          singleServiceKey={singleServiceKey}
          sendingReply={sendingReply}
          replyError={replyError}
          onQuickReply={onQuickReply}
          onClearReplyError={onClearReplyError}
          onReply={onReply}
          onOpenChannel={onOpenChannel}
          onDismiss={onDismissMessage}
          onFocusAgent={onFocusAgent}
          onOpenTerminal={onOpenTerminal}
        />
      )}
      {showWorkCard ? (
        <AgentWorkCard
          roles={stageRoles}
          changeID={changeID}
          changeIDs={changeIDs}
          offline={offline}
          compact={compactWorkCard}
          serviceTitles={serviceTitles}
          singleServiceKey={singleServiceKey}
          onFocusAgent={(role) => onFocusAgent(role)}
        />
      ) : null}
    </div>
  );
}
