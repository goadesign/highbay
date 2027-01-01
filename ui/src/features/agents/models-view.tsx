// ModelsView renders DDD's two-column role preferences with immediate auto-save,
// per-pair independence guidance, inline restart notices for running terminals,
// and segmented Parallel Builders pills.
import React, { useContext } from "react";
import {
  agentIsRunning,
  agentStartResolved,
  choicesEqual,
  describeChoice,
  installedClient,
  keepsPromptsAnyway,
  matchesStart,
  sameExecutable,
  shownAgentModel,
  skipsPermissionPrompts,
  unconfirmedLaunchMessage,
  type AgentModels,
  type AgentRestartFailure,
  type ModelAction,
  type ModelActionFailure,
  type UnconfirmedAgentLaunch,
} from "../../domain/launch-choices";
import {
  ROLE_TITLES, canStartRoleInModels, describeRoleChip, formatRoleModelBadge, formatSenderName, hasCompetingManagedTerminals,
  type ConfigurableAgentRole, type RoleAttentionMap,
} from "../../domain/roles";
import { AgentChoiceFields, Alert, Button, CheckInstalledAgentsButton, LaunchOptionsNotice, ModalDialog,
  WorkspaceReloadContext, workspaceWriteAvailability, type ActionAvailability } from "../../ui";
import type { ListTeamAgentOptionsResponseBody, RoleAgentModel, TeamRoleState, TeamSnapshot } from "../../types";
import type { PendingRestart } from "./model-actions";

interface ModelsViewProps {
  team: TeamSnapshot;
  roleAttention: RoleAttentionMap;
  options: ListTeamAgentOptionsResponseBody | null;
  draft: AgentModels;
  discoveryError: string | null;
  actionFailure: ModelActionFailure | null;
  pendingAction: ModelAction | null;
  restartingHandle: string | null;
  restartFailure: AgentRestartFailure | null;
  restartModelKept?: string | null;
  unconfirmedLaunch?: (role: ConfigurableAgentRole, serviceKey?: string) => UnconfirmedAgentLaunch | undefined;
  refreshing: boolean;
  // working reflects an active model/start/restart mutation; availability
  // separates reconnect pauses so local draft choices stay editable while
  // server actions pause without dropping keyboard focus.
  working: boolean;
  availability?: ActionAvailability;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  onRefresh: () => void;
  onChoice: (role: ConfigurableAgentRole, choice: RoleAgentModel) => void;
  onSave: (role: ConfigurableAgentRole, choice: RoleAgentModel, source: "auto" | "explicit") => void;
  onPermissions: (role: ConfigurableAgentRole, choice: RoleAgentModel, unattended: boolean) => void;
  onStart: (role: ConfigurableAgentRole, service?: string, choice?: RoleAgentModel) => void;
  onRestart: (role: TeamRoleState, choice?: RoleAgentModel) => void;
  onLimit: (limit: number) => void;
}

// roleStatusLabel keeps observed errors visible beside the attached-session
// identity or the number of other Builders running.
function roleStatusLabel(
  role: ConfigurableAgentRole, instances: readonly TeamRoleState[], roleAttention: RoleAttentionMap,
): string {
  const attached = instances.find((instance) => instance.availability === "connected");
  const attachedSession = attached === undefined ? undefined
    : `${formatRoleModelBadge(attached) ?? "attached"} session`;
  const starting = instances.filter((item) => item.availability === "unknown" && item.state === "starting").length;
  const observed = instances.map((instance) => ({ instance, chip: describeRoleChip(instance, role, [], roleAttention) }));
  const errors = observed.filter(({ chip }) => chip.tone === "error");
  const [firstError] = errors;
  if (firstError !== undefined) {
    if (role !== "builder" || instances.length === 1) {
      const label = firstError.chip.statusLabel;
      return attachedSession === undefined ? label : `${label} · Your ${attachedSession}`;
    }
    const running = observed.filter(({ instance, chip }) => chip.tone !== "error" && agentIsRunning(instance)).length;
    const labels = running === 0 ? [] : [`${running} running`];
    if (starting > 0) labels.push(`${starting} starting`);
    const errorCounts = new Map<string, number>();
    for (const { chip } of errors) {
      errorCounts.set(chip.statusLabel, (errorCounts.get(chip.statusLabel) ?? 0) + 1);
    }
    for (const [label, count] of errorCounts) labels.push(`${count} ${label.toLowerCase()}`);
    if (attachedSession !== undefined) labels.push(`Includes your ${attachedSession}`);
    return labels.join(" · ");
  }
  if (attachedSession !== undefined) return `Your ${attachedSession}`;
  if (instances.some((instance) => instance.availability === "unknown" && instance.state !== "starting")) {
    return "Status unavailable";
  }
  if (role !== "builder") {
    return describeRoleChip(instances[0], role, [], roleAttention).statusLabel;
  }
  const runningInstances = instances.filter((item) => agentIsRunning(item));
  if (starting > 0) {
    return runningInstances.length === 0 ? "Starting…" : `${runningInstances.length} running · ${starting} starting`;
  }
  if (runningInstances.length > 0) {
    if (runningInstances.length === 1 && runningInstances[0].state === "starting") {
      return "Starting…";
    }
    return `${runningInstances.length} running`;
  }
  const stopped = instances.find((item) => item.state === "ended");
  return describeRoleChip(stopped, role, [], roleAttention).statusLabel;
}

// RestartRoleDialog asks before replacing the managed terminal the page saw.
// If the page saw no such terminal, confirming can start a stopped role.
export function RestartRoleDialog({ pending, label, availability, onConfirm, onCancel }: {
  pending: PendingRestart | undefined;
  label: string;
  availability: ActionAvailability;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const writes = workspaceWriteAvailability(availability, requiresReload);
  const pendingAvailability = pending?.role.availability;
  const terminalCount = pending?.terminalIDs.length ?? 0;
  const body = terminalCount === 0
    ? `Highbay will start ${label} if its terminal has stopped. An active session stays open.`
    : terminalCount === 1
      ? "Highbay replaces only the terminal you saw. Its session and scrollback are cleared if it’s still running. Files and commits stay intact."
      : pending?.role.managed_terminal_ids.length === terminalCount
        ? `${terminalCount} terminals are running for ${label}. Highbay will end ${terminalCount === 2 ? "both" : "all of them"}, clear their sessions and scrollback, and start one new session. Files and commits stay intact.`
        : `Highbay can still end the ${terminalCount} terminals you confirmed. Any of those sessions still running will lose their scrollback. Files and commits stay intact.`;
  const cancelLabel = pendingAvailability === "running" && terminalCount === 1 ? "Keep it running" : "Cancel";
  return <ModalDialog id="restart-role" open={pending !== undefined} title={`Restart ${label}?`} availability={availability} onClose={onCancel}
    footer={<div className="build-confirm-actions">
      <Button variant="primary" onClick={onCancel}>{cancelLabel}</Button>
      <Button variant="secondary" availability={writes} onClick={onConfirm}>Restart {label}</Button>
    </div>}>
    <p>{body}</p>
  </ModalDialog>;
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
  restartModelKept,
  unconfirmedLaunch,
  refreshing,
  working,
  availability = "available",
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
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const writes = workspaceWriteAvailability(availability, requiresReload);
  const agents = options?.agents ?? [];
  const groups: { title: string; roles: readonly ConfigurableAgentRole[] }[] = [
    { title: "Design and independent review", roles: ["guide", "skeptic"] },
    { title: "Build and independent verification", roles: options?.build_roles ?? ["builder", "test_writer"] },
  ];

  function resolveChoice(role: ConfigurableAgentRole): RoleAgentModel | undefined {
    return draft[role] ?? shownAgentModel(team.saved_choices[role], options?.suggested_choices[role]);
  }

  return (
    <section className="models-controls" aria-label="Coding agents and models">
      <div className="models-discovery">
        <CheckInstalledAgentsButton refreshing={refreshing} availability={availability}
          onRefresh={() => { if (availability === "available") onRefresh(); }} />
        {discoveryError === null ? null : <p role="alert" className="model-error">{discoveryError}</p>}
        <LaunchOptionsNotice agents={agents} />
      </div>
      {options === null ? null : (
        <>
          {agents.length === 0 ? (
            <p className="model-install" role="status">
              Highbay found no supported coding agents. Install Claude Code, Codex, Antigravity, Cursor, or OpenCode, then check again.
            </p>
          ) : <p className="models-launch-note">These settings apply the next time Highbay starts an agent.</p>}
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
                  const agent = installedClient(agents, selected);
                  const available = agent !== undefined;
                  // The toggle shows the saved setting for this executable;
                  // the next start keeps prompts when the client can't skip them.
                  const unattended = selected !== undefined &&
                    skipsPermissionPrompts(team.saved_choices[role], options?.suggested_choices[role], selected);
                  const nextSkipsPrompts = unattended && !keepsPromptsAnyway(agent);
                  const instances = team.roles.filter((item) => item.role === role);
                  const startableInstances = instances.filter((item) => canStartRoleInModels(item) &&
                    unconfirmedLaunch?.(role, item.service_key)?.kind !== "restart");
                  const startTargets = role === "guide" && instances.length === 0
                    ? [{ handle: undefined, service_key: undefined }]
                    : startableInstances;
                  const mismatchedRunning = instances.filter((item) =>
                    item.availability === "running" &&
                    item.launched !== undefined &&
                    (!choicesEqual(item.launched, selected) ||
                      (selected !== undefined && item.launched.skip_permissions !== nextSkipsPrompts)));
                  const restartTargets = instances.filter((item) => mismatchedRunning.includes(item) ||
                    hasCompetingManagedTerminals(item) ||
                    item.availability === "running" && (restartModelKept === item.handle || restartFailure?.handle === item.handle) ||
                    item.availability !== "connected" && unconfirmedLaunch?.(role, item.service_key)?.kind === "restart");

                  const startFailureTarget = actionFailure !== null &&
                    actionFailure.target.kind === "start" &&
                    actionFailure.target.role === role &&
                    actionFailure.target.deliveryMessageKey === undefined
                    ? actionFailure.target : null;
                  const unmatchedStartFailure = startFailureTarget !== null && actionFailure !== null &&
                    !startTargets.some(({ service_key }) => matchesStart(startFailureTarget, role, service_key)) &&
                    !instances.some((item) => item.service_key === startFailureTarget.serviceKey && agentStartResolved(item))
                    ? {
                        label: formatSenderName(role, startFailureTarget.serviceKey, serviceTitles, singleServiceKey),
                        message: actionFailure.message,
                      }
                    : undefined;

                  const roleDraft = draft[role];
                  const savedOrSuggested = shownAgentModel(team.saved_choices[role], options?.suggested_choices[role]);
                  const hasUnsavedDraft = roleDraft !== undefined && available && !choicesEqual(roleDraft, savedOrSuggested);
                  const savingDraft = pendingAction?.kind === "model" && pendingAction.role === role;
                  const autoSavingModel = savingDraft && pendingAction.source === "auto";
                  const explicitSavingModel = savingDraft && pendingAction.source === "explicit";
                  // Keep an explicit Save button mounted through the post-save
                  // workspace refresh until pendingAction clears and re-enables
                  // the role's model picker in the same commit, so removing the
                  // focused Save button hands focus cleanly to that picker.
                  const showExplicitSave = (hasUnsavedDraft && !autoSavingModel) || explicitSavingModel;
                  // Keep the permission checkbox mounted (and disabled via working)
                  // during a same-executable connected auto-save so following rows
                  // do not jump; hide it on executable changes or unsaved/explicit
                  // drafts until the server confirms that executable's saved permission.
                  const showPermission = selected !== undefined && !explicitSavingModel && (
                    !hasUnsavedDraft ||
                    (autoSavingModel && savedOrSuggested !== undefined && sameExecutable(selected, savedOrSuggested))
                  );
                  const hasPending = showExplicitSave || startTargets.length > 0 || restartTargets.length > 0 || unmatchedStartFailure !== undefined;

                  return (
                    <AgentChoiceFields
                      key={role}
                      role={role}
                      choice={selected}
                      agents={agents}
                      statusLabel={roleStatusLabel(role, instances, roleAttention)}
                      disabled={working}
                      availability={writes}
                      modelError={actionFailure?.target.kind === "model" && actionFailure.target.role === role
                        ? actionFailure.message : undefined}
                      permissionError={actionFailure?.target.kind === "permissions" && actionFailure.target.role === role
                        ? actionFailure.message : undefined}
                      permission={!showPermission ? undefined : {
                        unattended,
                        onChange: (next) => { if (writes === "available") onPermissions(role, selected, next); },
                      }}
                      parallelBuilders={role === "builder" ? {
                        value: team.max_parallel_builders,
                        error: actionFailure?.target.kind === "builder-limit" ? actionFailure.message : undefined,
                        onChange: (limit) => { if (writes === "available") onLimit(limit); },
                      } : undefined}
                      onChange={(nextChoice) => {
                        onChoice(role, nextChoice);
                        if (writes === "available" && installedClient(agents, nextChoice) !== undefined) {
                          onSave(role, nextChoice, showExplicitSave ? "explicit" : "auto");
                        }
                      }}
                      pendingContent={!hasPending ? undefined : (recoverFocus) => (
                        <div className="model-pending">
                          {showExplicitSave ? (
                            <div ref={recoverFocus} className="model-pending-line">
                              <Button
                                variant="secondary"
                                availability={writes}
                                busy={savingDraft}
                                busyLabel={`Saving ${ROLE_TITLES[role]}…`}
                                disabled={working && !savingDraft}
                                onClick={() => {
                                  if (roleDraft !== undefined) onSave(role, roleDraft, "explicit");
                                }}
                              >
                                {`Save ${ROLE_TITLES[role]}`}
                              </Button>
                            </div>
                          ) : null}
                          {startTargets.map(({ handle, service_key }) => {
                            const label = formatSenderName(role, service_key, serviceTitles, singleServiceKey);
                            const launch = unconfirmedLaunch?.(role, service_key);
                            const startingRole = matchesStart(pendingAction, role, service_key);
                            const startError = actionFailure !== null && matchesStart(actionFailure.target, role, service_key)
                              ? `Couldn't start ${label}. ${actionFailure.message}` : undefined;
                            const restartError = handle !== undefined && restartFailure?.handle === handle
                              ? `Couldn't restart ${label}. ${restartFailure.message}` : undefined;
                            const error = startError ?? restartError;
                            return (
                              <div key={handle ?? role} className="model-pending-line">
                                {role === "guide" ? null : <span>{label} stopped before finishing its assignment.</span>}
                                <Button
                                  variant="secondary"
                                  availability={writes}
                                  busy={startingRole}
                                  disabled={(working && !startingRole) || !available}
                                  onClick={() => onStart(role, service_key, roleDraft)}
                                >
                                  {startingRole ? `Starting ${label}…` : `Start ${label}`}
                                </Button>
                                {error !== undefined ? (
                                  <p role="alert" className="model-error">{error}</p>
                                ) : null}
                                {launch?.kind === "start" ? (
                                  <Alert variant="warning" role="status">{unconfirmedLaunchMessage(launch, label)}</Alert>
                                ) : null}
                              </div>
                            );
                          })}
                          {unmatchedStartFailure === undefined ? null : (
                            <p role="alert" className="model-error">
                              Couldn't start {unmatchedStartFailure.label}. {unmatchedStartFailure.message}
                            </p>
                          )}
                          {restartTargets.map((item) => {
                            const label = formatSenderName(item.role, item.service_key, serviceTitles, singleServiceKey);
                            const launch = unconfirmedLaunch?.(role, item.service_key);
                            const currentDesc = item.launched === undefined ? "an earlier choice" : describeChoice(item.launched, agents);
                            const restartingItem = restartingHandle === item.handle;
                            return (
                              <div key={item.handle} className="model-pending-line">
                                {item.availability === "running" ? <span>
                                  {role === "builder" ? `${label} is running ${currentDesc}` : `Running ${currentDesc}`}
                                </span> : null}
                                <Button
                                  variant="secondary"
                                  availability={writes}
                                  busy={restartingItem}
                                  disabled={(working && !restartingItem) || !available}
                                  onClick={() => onRestart(item, roleDraft)}
                                >
                                  {restartingItem
                                    ? `Restarting ${role === "builder" && item.service_key !== undefined ? label.replace(/^Builder · /, "") : ROLE_TITLES[item.role]}…`
                                    : `Restart ${role === "builder" && item.service_key !== undefined ? label.replace(/^Builder · /, "") : ROLE_TITLES[item.role]}`}
                                </Button>
                                {restartFailure?.handle === item.handle ? (
                                  <p role="alert" className="model-error">Couldn't restart {label}. {restartFailure.message}</p>
                                ) : null}
                                {restartModelKept === item.handle ? (
                                  <Alert variant="warning" role="status">Highbay kept the running session. Your new model choice wasn’t saved.</Alert>
                                ) : null}
                                {launch?.kind === "restart" ? (
                                  <Alert variant="warning" role="status">{unconfirmedLaunchMessage(launch, label)}</Alert>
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
