// ModelsView renders DDD's two-column role preferences with immediate auto-save,
// per-pair independence guidance, inline restart notices for running terminals,
// and segmented Parallel Builders pills.
import React from "react";
import {
  agentIsRunning,
  choicesEqual,
  describeChoice,
  displayedAgentChoice,
  installedClient,
  type AgentChoices,
  type AgentRestartFailure,
  type ModelAction,
  type ModelActionFailure,
} from "../../domain/launch-choices";
import {
  ROLE_TITLES, canStartRoleSession, describeRoleChip, formatRoleModelBadge, formatSenderName,
  type ConfigurableAgentRole, type RoleAttentionMap,
} from "../../domain/roles";
import { AgentChoiceFields, Button, LaunchOptionsNotice } from "../../ui";
import type { ListTeamAgentOptionsResponseBody, RoleAgentChoice, TeamRoleState, TeamSnapshot } from "../../types";

interface ModelsViewProps {
  team: TeamSnapshot;
  roleAttention: RoleAttentionMap;
  options: ListTeamAgentOptionsResponseBody | null;
  draft: AgentChoices;
  discoveryError: string | null;
  actionFailure: ModelActionFailure | null;
  pendingAction: ModelAction | null;
  restartingHandle: string | null;
  restartFailure: AgentRestartFailure | null;
  refreshing: boolean;
  working: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  onRefresh: () => void;
  onChoice: (role: ConfigurableAgentRole, choice: RoleAgentChoice) => void;
  onSave: (role: ConfigurableAgentRole, choice: RoleAgentChoice) => void;
  onPermissions: (role: ConfigurableAgentRole, choice: RoleAgentChoice, unattended: boolean) => void;
  onStart: (role: ConfigurableAgentRole, service?: string, choice?: RoleAgentChoice) => void;
  onRestart: (role: TeamRoleState, choice?: RoleAgentChoice) => void;
  onLimit: (limit: number) => void;
}

// roleStatusSummary describes the selected launch and the server's role status.
function roleStatusSummary(
  role: ConfigurableAgentRole, instances: readonly TeamRoleState[], roleAttention: RoleAttentionMap,
): {
  label: string;
  running: boolean;
} {
  const runningInstances = instances.filter((item) => agentIsRunning(item));
  const attached = instances.find((instance) => instance.availability === "connected");
  if (attached !== undefined) {
    const client = formatRoleModelBadge(attached);
    return { label: client === undefined ? "Your attached session" : `Your ${client} session`, running: true };
  }
  if (instances.some((instance) => instance.availability === "unknown")) {
    return { label: "Status unavailable", running: false };
  }
  if (role === "guide") {
    return {
      label: describeRoleChip(instances[0], role, [], roleAttention).statusLabel,
      running: runningInstances.length > 0,
    };
  }
  if (runningInstances.length > 0) {
    if (role === "builder" && runningInstances.length > 1) {
      return { label: `${runningInstances.length} running`, running: true };
    }
    if (runningInstances.some((item) => item.state === "starting")) {
      return { label: "Starting…", running: true };
    }
    return { label: role === "builder" ? "1 running" : "Running", running: true };
  }
  if (instances.some((item) => item.state === "error")) {
    return { label: "Stopped with error", running: false };
  }
  return { label: "Idle", running: false };
}

// ModelsView edits role preferences immediately and offers explicit restart
// only for currently running managed terminals whose launch differs.
export function ModelsView({
  team,
  roleAttention,
  options,
  draft,
  discoveryError,
  actionFailure,
  pendingAction,
  restartingHandle,
  restartFailure,
  refreshing,
  working,
  serviceTitles,
  singleServiceKey,
  onRefresh,
  onChoice,
  onSave,
  onPermissions,
  onStart,
  onRestart,
  onLimit,
}: ModelsViewProps) {
  const agents = options?.agents ?? [];
  const groups: { title: string; roles: readonly ConfigurableAgentRole[] }[] = [
    { title: "Design and independent review", roles: ["guide", "skeptic"] },
    { title: "Build and independent verification", roles: options?.build_roles ?? ["builder", "test_writer"] },
  ];

  function resolveChoice(role: ConfigurableAgentRole): RoleAgentChoice | undefined {
    return draft[role] ?? displayedAgentChoice(team.saved_choices[role], options?.suggested_choices[role]);
  }

  return (
    <section className="models-controls" aria-label="Coding agents and models">
      <div className="models-discovery">
        <Button variant="ghost" onClick={onRefresh} disabled={refreshing}>
          {refreshing ? "Checking installed coding agents…" : "Refresh installed"}
        </Button>
        {discoveryError === null ? null : <p role="alert" className="model-error">{discoveryError}</p>}
        <LaunchOptionsNotice agents={agents} />
      </div>
      {options === null ? null : (
        <>
          {agents.length === 0 ? (
            <p className="model-install" role="status">
              No supported coding agent was found on this computer. Install Claude Code, Codex, Antigravity, Cursor, or OpenCode, then click Refresh installed.
            </p>
          ) : null}
          {groups.map((group) => {
            const firstRole = group.roles[0];
            const secondRole = group.roles[1];
            const firstChoice = firstRole === undefined ? undefined : resolveChoice(firstRole);
            const secondChoice = secondRole === undefined ? undefined : resolveChoice(secondRole);
            const sharedClient =
              firstRole !== undefined &&
              secondRole !== undefined &&
              firstChoice !== undefined &&
              secondChoice !== undefined &&
              firstChoice.client === secondChoice.client
                ? installedClient(agents, firstChoice)
                : undefined;

            return (
              <section key={group.title} className="models-pair" aria-label={group.title}>
                <h2 className="models-pair-title">{group.title}</h2>
                {group.roles.map((role) => {
                  const selected = resolveChoice(role);
                  const available = installedClient(agents, selected) !== undefined;
                  const instances = team.roles.filter((item) => item.role === role);
                  const status = roleStatusSummary(role, instances, roleAttention);
                  const guideCanStart = role === "guide" && instances.length === 0;
                  const startableInstances = instances.filter((item) => {
                    // Needs you owns recovery for an existing Architect terminal.
                    const guideNeedsRestart = item.role === "guide" && item.state === "error" && item.has_terminal;
                    return canStartRoleSession(item) && !guideNeedsRestart;
                  });
                  const mismatchedRunning = instances.filter((item) =>
                    item.availability === "running" &&
                    item.launched !== undefined &&
                    (!choicesEqual(item.launched, selected) ||
                      (selected !== undefined && item.launched.skip_permissions !== selected.yolo)));

                  const hasPending = guideCanStart || startableInstances.length > 0 || mismatchedRunning.length > 0;

                  return (
                    <AgentChoiceFields
                      key={role}
                      role={role}
                      choice={selected}
                      agents={agents}
                      statusLabel={status.label}
                      running={status.running}
                      disabled={working}
                      modelError={actionFailure?.target.kind === "model" && actionFailure.target.role === role
                        ? actionFailure.message : undefined}
                      permissionError={actionFailure?.target.kind === "permissions" && actionFailure.target.role === role
                        ? actionFailure.message : undefined}
                      onPermissions={selected === undefined || draft[role] !== undefined ? undefined :
                        (unattended) => onPermissions(role, selected, unattended)}
                      parallelBuilders={role === "builder" ? {
                        value: team.max_parallel_builders,
                        error: actionFailure?.target.kind === "builder-limit" ? actionFailure.message : undefined,
                        onChange: onLimit,
                      } : undefined}
                      onChange={(nextChoice) => {
                        onChoice(role, nextChoice);
                        if (installedClient(agents, nextChoice) !== undefined) {
                          onSave(role, nextChoice);
                        }
                      }}
                      pendingContent={!hasPending ? undefined : (
                        <div className="model-pending">
                          {guideCanStart ? (
                            <div className="model-pending-line">
                              <Button
                                variant="secondary"
                                disabled={working || !available}
                                onClick={() => onStart("guide", undefined, draft[role])}
                              >
                                {matchesStart(pendingAction, "guide", undefined) ? "Starting Architect…" : "Start Architect"}
                              </Button>
                              {actionFailure !== null && matchesStart(actionFailure.target, "guide", undefined) ? (
                                <p role="alert" className="model-error">Couldn't start Architect. {actionFailure.message}</p>
                              ) : null}
                            </div>
                          ) : null}
                          {startableInstances.map((item) => {
                            const label = formatSenderName(item.role, item.service_key, serviceTitles, singleServiceKey);
                            return (
                              <div key={item.handle} className="model-pending-line">
                                {role === "guide" ? null : <span>{label} stopped before finishing its assignment.</span>}
                                <Button
                                  variant="secondary"
                                  disabled={working || !available}
                                  onClick={() => onStart(role, item.service_key, draft[role])}
                                >
                                  {matchesStart(pendingAction, role, item.service_key) ? `Starting ${label}…` : `Start ${label}`}
                                </Button>
                                {actionFailure !== null && matchesStart(actionFailure.target, role, item.service_key) ? (
                                  <p role="alert" className="model-error">Couldn't start {label}. {actionFailure.message}</p>
                                ) : null}
                              </div>
                            );
                          })}
                          {mismatchedRunning.map((item) => {
                            const label = formatSenderName(item.role, item.service_key, serviceTitles, singleServiceKey);
                            const currentDesc = item.launched === undefined ? "an earlier choice" : describeChoice(item.launched, agents);
                            return (
                              <div key={item.handle} className="model-pending-line">
                                <span>
                                  {role === "builder" ? `${label} is running ${currentDesc}` : `Running ${currentDesc}`}
                                </span>
                                <Button
                                  variant="secondary"
                                  disabled={working || !available}
                                  onClick={() => onRestart(item, draft[role])}
                                >
                                  {restartingHandle === item.handle
                                    ? `Restarting ${role === "builder" && item.service_key !== undefined ? label.replace(/^Builder · /, "") : ROLE_TITLES[item.role]}…`
                                    : `Restart ${role === "builder" && item.service_key !== undefined ? label.replace(/^Builder · /, "") : ROLE_TITLES[item.role]}`}
                                </Button>
                                {restartFailure?.handle === item.handle ? (
                                  <p role="alert" className="model-error">Couldn't restart {label}. {restartFailure.message}</p>
                                ) : null}
                              </div>
                            );
                          })}
                          {mismatchedRunning.length > 0 ? (
                            <p className="model-pending-note">
                              The new choice applies next run. Restarting clears the agent’s conversation and terminal scrollback. It keeps files, commits, progress, and channel messages.
                            </p>
                          ) : null}
                        </div>
                      )}
                    />
                  );
                })}
                {sharedClient !== undefined && firstRole !== undefined && secondRole !== undefined ? (
                  <p className="model-advice">
                    {firstRole === "builder" ? "Builders" : ROLE_TITLES[firstRole]} and {ROLE_TITLES[secondRole]} both use {sharedClient.title}. A different client gives {ROLE_TITLES[secondRole]} a more independent {secondRole === "skeptic" ? "review" : "verification"}.
                  </p>
                ) : null}
              </section>
            );
          })}
        </>
      )}
    </section>
  );
}

// A Start belongs to a role and service even before the terminal exists.
function matchesStart(action: ModelAction | null, role: ConfigurableAgentRole, serviceKey: string | undefined) {
  return action?.kind === "start" && action.role === role && action.serviceKey === serviceKey;
}
