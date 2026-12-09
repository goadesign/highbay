// Reusable live work-progress card driven by observed role state and
// agent-reported report_progress checklists across Discover, Design, Build,
// and Validate. Observed state always governs liveness; unmanaged or offline
// sessions stay motionless so the UI never fakes active progress.
import React from "react";
import { formatRelativeTime, formatSenderName, roleNeedsUserInput } from "../domain/roles";
import type { TeamMessage, TeamRoleState } from "../types";
import { Icon } from "./icon";
import { LinkButton } from "./primitives";
import { AgentMessageCallout, RoleAvatar, StageAttentionBanner } from "./team-activity";

export interface AgentWorkCardProps {
  // roles are the active working roles relevant to the current stage.
  roles: readonly TeamRoleState[];
  // changeID scopes progress cards so work on another change never leaks in.
  changeID?: string;
  // offline pauses active pulsing animation while the browser is reconnecting.
  offline?: boolean;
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

// activeStageWorkRoles returns working roles whose reported progress or
// observed activity belongs to changeID when scoped to a change. Unbound work
// without a matching change identity renders only on Project home (changeID
// undefined), keeping AgentWorkCard and StageLiveRegion governed by one rule.
function activeStageWorkRoles(roles: readonly TeamRoleState[], changeID?: string): TeamRoleState[] {
  return roles.filter((role) => {
    if (role.state !== "working") return false;
    const progress = role.progress;
    const hasSignal = progress !== undefined || (role.activity !== undefined && role.activity !== "");
    if (!hasSignal) return false;
    if (changeID !== undefined) {
      const workChangeID = progress !== undefined ? progress.change_id : role.active_change_id;
      return workChangeID === changeID;
    }
    return true;
  });
}

// stageWorkRoleHandles returns the handles of roles currently rendered in
// AgentWorkCard for stage/changeID so secondary channel footers never repeat a
// second working-status line for the same role.
export function stageWorkRoleHandles(
  stage: StageLiveRegionProps["stage"],
  roles: readonly TeamRoleState[],
  changeID?: string,
): ReadonlySet<string> {
  const stageRoles = STAGE_WORK_ROLES[stage];
  const relevant = roles.filter((role) => stageRoles.includes(role.role));
  return new Set(activeStageWorkRoles(relevant, changeID).map((role) => role.handle));
}

// AgentWorkCard renders calm, unframed live report_progress checklists (or
// quiet observed work notes) for actively working roles, showing update age
// and keeping non-managed or offline sessions free of false motion.
export function AgentWorkCard({
  roles,
  changeID,
  offline = false,
  serviceTitles,
  singleServiceKey,
  onFocusAgent,
}: AgentWorkCardProps) {
  const active = activeStageWorkRoles(roles, changeID);
  if (active.length === 0) return null;

  return (
    <section className="agent-work-stack" aria-label="Live agent work">
      {active.map((role) => {
        const title = formatSenderName(role.role, role.service_key, serviceTitles, singleServiceKey);
        const progress = role.progress;
        const headline = progress?.headline ?? role.activity ?? "Working";
        const stageLabel = progress === undefined ? undefined : STAGE_LABELS[progress.stage];
        const parsedAt = progress === undefined ? NaN : Date.parse(progress.updated_at);
        const age = Number.isFinite(parsedAt) ? formatRelativeTime(parsedAt) : "";
        const animate = !offline && role.terminal_managed;
        const steps = progress?.steps ?? [];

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
                {stageLabel === undefined ? null : (
                  <span className="agent-work-stage">{stageLabel}</span>
                )}
                <span className="agent-work-dot" data-pulse={animate || undefined} aria-hidden="true" />
                {age === "" ? null : <time className="agent-work-age">{age}</time>}
                {!role.terminal_managed ? (
                  <span className="agent-work-external">in your session</span>
                ) : null}
              </div>
            </div>
            <p className="agent-work-headline">{headline}</p>
            {steps.length === 0 ? null : (
              <ol className="agent-work-steps">
                {steps.map((step, index) => (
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
            {progress?.next_step === undefined ? null : (
              <p className="agent-work-next">Next: {progress.next_step}</p>
            )}
          </article>
        );
      })}
    </section>
  );
}

export interface StageLiveRegionProps {
  stage: "project" | "discover" | "design" | "build" | "validate";
  roles: readonly TeamRoleState[];
  changeID?: string;
  offline?: boolean;
  showWorkCard?: boolean;
  attentionMessage?: TeamMessage;
  attentionQuotedParent?: TeamMessage;
  sendingReply?: boolean;
  replyError?: string | null;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  onQuickReply?: (message: TeamMessage, text: string) => Promise<boolean>;
  onClearReplyError?: () => void;
  onReply: (message: TeamMessage) => void;
  onOpenChannel: () => void;
  onDismissMessage: (messageID: string) => void;
  onFocusAgent: (role: TeamRoleState, messageID?: string) => void;
  onOpenTerminal: (role: TeamRoleState) => void;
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
  changeID,
  offline = false,
  showWorkCard = true,
  attentionMessage,
  attentionQuotedParent,
  sendingReply = false,
  replyError = null,
  serviceTitles,
  singleServiceKey,
  onQuickReply,
  onClearReplyError,
  onReply,
  onOpenChannel,
  onDismissMessage,
  onFocusAgent,
  onOpenTerminal,
}: StageLiveRegionProps) {
  const allowed = STAGE_WORK_ROLES[stage];
  const stageRoles = roles.filter((role) => allowed.includes(role.role));
  const hasBlocked = !offline && roles.some(roleNeedsUserInput);
  const hasWork = showWorkCard && activeStageWorkRoles(stageRoles, changeID).length > 0;
  if (!hasBlocked && attentionMessage === undefined && !hasWork) return null;

  return (
    <div className="stage-live-region">
      <StageAttentionBanner
        roles={roles}
        offline={offline}
        serviceTitles={serviceTitles}
        singleServiceKey={singleServiceKey}
        onOpenTerminal={onOpenTerminal}
        onFocusAgent={(role) => onFocusAgent(role)}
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
          offline={offline}
          serviceTitles={serviceTitles}
          singleServiceKey={singleServiceKey}
          onFocusAgent={(role) => onFocusAgent(role)}
        />
      ) : null}
    </div>
  );
}
