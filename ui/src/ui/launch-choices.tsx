// Launch choices and Models controls use the installed coding-agent catalogs
// to render DDD's unified grouped Client · Model picker, inline Effort select,
// custom Model ID editing, and segmented Parallel Builders pills.
import React, { useEffect, useId, useRef, useState } from "react";
import { Popover as RadixPopover, RadioGroup } from "radix-ui";
import {
  CLIENT_NAMES,
  ROLE_DUTIES,
  describeClientAndModel,
  effortLabel,
  installedClient,
  keepsPromptsAnyway,
  uninstalledClientTitles,
  type AgentModels,
} from "../domain/launch-choices";
import { ROLE_TITLES, type ConfigurableAgentRole } from "../domain/roles";
import type { InstalledAgentOption, RoleAgentModel } from "../types";
import { useDialogPortalContainer } from "./dialog";
import { DockTabActive } from "./dock";
import { useFocusOnRemoval } from "./focus-on-removal";
import { Icon } from "./icon";
import { Popover } from "./popover";
import { Button, Checkbox, TextInput, actionControl, type ActionAvailability } from "./primitives";
import { Select, type SelectOption } from "./select";
import { RoleAvatar } from "./team-activity";

interface PickerEntry {
  key: string;
  client: InstalledAgentOption["client"];
  program: string;
  model: string | undefined;
  custom: boolean;
  label: string;
  resolved?: string;
  disabled: boolean;
}

// RolePermissionControl is the Models permission toggle: whether the shown
// executable's next managed start skips permission prompts, and the edit.
interface RolePermissionControl {
  unattended: boolean;
  onChange: (unattended: boolean) => void;
}

interface AgentChoiceFieldsProps {
  role: ConfigurableAgentRole;
  choice: RoleAgentModel | undefined;
  agents: readonly InstalledAgentOption[];
  launch?: boolean;
  statusLabel?: string;
  // disabled reflects an active mutation; availability separates reconnect
  // pauses so local model/effort/ID drafts stay editable while server-immediate
  // toggles pause without dropping keyboard focus.
  disabled?: boolean;
  availability?: ActionAvailability;
  modelError?: string;
  permissionError?: string;
  parallelBuilders?: {
    value: number;
    error?: string;
    onChange: (limit: number) => void;
  };
  // pendingContent receives a removal-focus callback bound to this role's
  // model picker so a focused transient control (such as explicit Save)
  // hands focus back to the role's picker when it unmounts on success.
  pendingContent?: (recoverFocus: React.RefCallback<HTMLElement>) => React.ReactNode;
  onChange: (choice: RoleAgentModel) => void;
  permission?: RolePermissionControl;
}

// AgentChoiceFields renders one DDD role row in either ModelsView or the launch Change popover.
export function AgentChoiceFields({
  role,
  choice,
  agents,
  launch = false,
  statusLabel,
  disabled = false,
  availability = "available",
  modelError,
  permissionError,
  parallelBuilders,
  pendingContent,
  onChange,
  permission,
}: AgentChoiceFieldsProps) {
  const localDisabled = disabled || availability === "unavailable";
  const segmentControl = actionControl({ availability, disabled });
  function changeParallelLimit(next: string) {
    if (availability === "available") parallelBuilders?.onChange(Number(next));
  }
  const portalContainer = useDialogPortalContainer();
  const staleNoteID = useId();
  const listID = useId();
  const permissionEffectID = useId();
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const recoverPendingFocus = useFocusOnRemoval(triggerRef);
  const customInputRef = useRef<HTMLInputElement | null>(null);
  const [menuOpen, setMenuOpen] = useState(false);
  const active = React.useContext(DockTabActive);
  const [editingCustomClient, setEditingCustomClient] = useState<InstalledAgentOption | null>(null);
  const [customDraft, setCustomDraft] = useState("");
  const [activeIndex, setActiveIndex] = useState(0);

  const title = role === "builder" ? "Builders" : ROLE_TITLES[role];
  const agent = installedClient(agents, choice);
  // A saved opt-in stays on for its executable even when that executable now
  // reports no unattended mode; its next start then keeps the prompts.
  const promptsAnyway = permission?.unattended === true && keepsPromptsAnyway(agent);
  const showPermissionDescription = permission?.unattended === false || promptsAnyway ||
    agent?.yolo_effect !== undefined;
  const model = agent?.models.find((entry) => entry.id === choice?.model);
  const efforts = model?.efforts ?? agent?.default_efforts ?? [];
  const selectedModel = choice?.model;
  const isCustomOrUnlisted = selectedModel !== undefined && model === undefined;
  const isStaleCatalogChoice =
    editingCustomClient === null &&
    agent?.catalog_status === "reported" &&
    selectedModel !== undefined &&
    model === undefined;

  useEffect(() => {
    if (editingCustomClient !== null) {
      customInputRef.current?.focus();
    }
  }, [editingCustomClient]);

  useEffect(() => {
    if (!active) setMenuOpen(false);
  }, [active]);

  const groups = agents.map((client) => {
    const entries: PickerEntry[] = [];
    const hasExplicitDefault = client.models.some((item) => item.id === "default");
    if (!hasExplicitDefault) {
      entries.push({
        key: `${client.program}::default`,
        client: client.client,
        program: client.program,
        model: undefined,
        custom: false,
        label: client.models.length > 0 ? "Default (recommended)" : "Default model",
        resolved: client.models[0]?.resolved_model,
        disabled: false,
      });
    }
    for (const item of client.models) {
      entries.push({
        key: `${client.program}::model:${item.id}`,
        client: client.client,
        program: client.program,
        model: item.id,
        custom: false,
        label: item.display_name,
        resolved: item.resolved_model,
        disabled: false,
      });
    }
    if (client.model_supported) {
      entries.push({
        key: `${client.program}::custom`,
        client: client.client,
        program: client.program,
        model: undefined,
        custom: true,
        label: "Custom model ID…",
        disabled: false,
      });
    }
    return { client, entries };
  });

  const flatEntries = groups.flatMap((group) => group.entries);
  const selectedKey = choice === undefined
    ? undefined
    : isCustomOrUnlisted && agent?.model_supported
      ? `${choice.program}::custom`
      : model !== undefined
        ? `${choice.program}::model:${model.id}`
        : `${choice.program}::default`;

  const triggerText = choice === undefined
    ? agents.length === 0 ? "No coding agent found" : "Choose a coding agent"
    : agent === undefined
      ? `${describeClientAndModel(choice, agents)} (unavailable)`
      : describeClientAndModel(choice, agents);

  function selectModelChoice(targetClient: InstalledAgentOption, nextModel: string | undefined) {
    const nextDescriptor = targetClient.models.find((item) => item.id === nextModel);
    const allowedEfforts = nextDescriptor?.efforts ?? targetClient.default_efforts;
    const sameClient = choice?.client === targetClient.client && choice?.program === targetClient.program;
    const keepThinking = sameClient &&
      choice?.thinking !== undefined &&
      targetClient.thinking_supported &&
      allowedEfforts.includes(choice.thinking)
      ? choice.thinking
      : undefined;
    onChange({
      client: targetClient.client,
      program: targetClient.program,
      model: nextModel,
      thinking: keepThinking,
    });
  }

  function handlePickEntry(entry: PickerEntry) {
    const targetClient = agents.find((item) => item.client === entry.client && item.program === entry.program);
    if (targetClient === undefined) return;
    setMenuOpen(false);
    if (entry.custom) {
      const existing = choice?.client === targetClient.client && isCustomOrUnlisted ? (choice.model ?? "") : "";
      setCustomDraft(existing);
      setEditingCustomClient(targetClient);
      return;
    }
    setEditingCustomClient(null);
    selectModelChoice(targetClient, entry.model);
  }

  function commitCustomModel() {
    if (editingCustomClient === null) return;
    const targetClient = editingCustomClient;
    const trimmed = customDraft.trim();
    setEditingCustomClient(null);
    selectModelChoice(targetClient, trimmed === "" ? undefined : trimmed);
  }

  const defaultEffortText = model?.default_effort === undefined
    ? "Default"
    : `Default (${effortLabel(model.default_effort)})`;
  const effortOptions: SelectOption[] = [
    { value: "", label: defaultEffortText },
    ...(choice?.thinking !== undefined && !efforts.includes(choice.thinking)
      ? [{ value: choice.thinking, label: `${effortLabel(choice.thinking)} · unlisted` }]
      : []),
    ...efforts.map((effort) => ({ value: effort, label: effortLabel(effort) })),
  ];
  const uninstalled = uninstalledClientTitles(agents);

  return (
    <section className="model-control-row" data-launch={launch || undefined} aria-label={title}>
      <div className="model-identity">
        <RoleAvatar role={role} />
        <h3>{title}</h3>
        {!launch && statusLabel !== undefined ? (
          <span className="model-status">{statusLabel}</span>
        ) : null}
        {!launch ? <p className="model-duty">{ROLE_DUTIES[role]}</p> : null}
      </div>

      <div className="model-action-fields">
        <div className="model-picker">
          <RadixPopover.Root
            open={active && menuOpen}
            onOpenChange={(nextOpen) => {
              if (nextOpen) {
                if (!active || localDisabled || agents.length === 0) return;
                const currentIdx = flatEntries.findIndex((item) => item.key === selectedKey);
                setActiveIndex(currentIdx >= 0 ? currentIdx : 0);
              }
              setMenuOpen(nextOpen);
            }}
          >
            <RadixPopover.Trigger
              ref={triggerRef}
              type="button"
              className="ui-select"
              disabled={!active || localDisabled || agents.length === 0}
              aria-label={`${title} model, ${triggerText}`}
              aria-haspopup="listbox"
              aria-controls={active && menuOpen ? listID : undefined}
              aria-describedby={isStaleCatalogChoice ? staleNoteID : undefined}
            >
              <span className="ui-select-value">{triggerText}</span>
              <span className="ui-select-icon"><Icon name="caret" /></span>
            </RadixPopover.Trigger>
            <RadixPopover.Portal container={portalContainer}>
              <RadixPopover.Content
                className="ui-select-content model-choice-menu"
                align="start"
                sideOffset={5}
                collisionPadding={12}
                onCloseAutoFocus={(event) => { if (!active) event.preventDefault(); }}
                onKeyDown={(event) => {
                  if (flatEntries.length === 0) return;
                  if (event.key === "ArrowDown") {
                    event.preventDefault();
                    setActiveIndex((prev) => (prev + 1) % flatEntries.length);
                  } else if (event.key === "ArrowUp") {
                    event.preventDefault();
                    setActiveIndex((prev) => (prev + flatEntries.length - 1) % flatEntries.length);
                  } else if (event.key === "Home") {
                    event.preventDefault();
                    setActiveIndex(0);
                  } else if (event.key === "End") {
                    event.preventDefault();
                    setActiveIndex(flatEntries.length - 1);
                  } else if (event.key === "Enter" || event.key === " ") {
                    const current = flatEntries[activeIndex];
                    if (current !== undefined && !current.disabled) {
                      event.preventDefault();
                      handlePickEntry(current);
                    }
                  }
                }}
              >
                <div
                  id={listID}
                  className="model-choice-list"
                  role="listbox"
                  aria-label={`${title} client and model`}
                >
                  {groups.map(({ client, entries }) => (
                    <div
                      key={client.program}
                      className="model-choice-group"
                      role="group"
                      aria-label={client.title}
                    >
                      <div className="model-choice-client" aria-hidden="true">{client.title}</div>
                      {client.sign_in_status === "signed_out" ? (
                        <p className="model-login-hint">
                          Not signed in{client.login_command === undefined ? null : (
                            <> · Run <code>{client.login_command}</code> in your terminal</>
                          )}
                        </p>
                      ) : null}
                      {entries.map((entry) => {
                        const flatIdx = flatEntries.findIndex((candidate) => candidate.key === entry.key);
                        const isSelected = entry.key === selectedKey;
                        const isHighlighted = flatIdx === activeIndex;
                        return (
                          <button
                            key={entry.key}
                            type="button"
                            role="option"
                            aria-selected={isSelected}
                            data-highlighted={isHighlighted || undefined}
                            disabled={entry.disabled}
                            className="model-choice-option"
                            onMouseEnter={() => setActiveIndex(flatIdx)}
                            onClick={() => handlePickEntry(entry)}
                          >
                            <span className="model-choice-title">{entry.label}</span>
                            {entry.resolved === undefined ? null : (
                              <code className="model-resolved">{entry.resolved}</code>
                            )}
                            <span className="ui-select-check" data-checked={isSelected || undefined}>
                              <Icon name="check" />
                            </span>
                          </button>
                        );
                      })}
                    </div>
                  ))}
                </div>
                {uninstalled.length === 0 ? null : (
                  <p className="model-uninstalled">
                    Not installed on this computer: {uninstalled.join(", ")}
                  </p>
                )}
              </RadixPopover.Content>
            </RadixPopover.Portal>
          </RadixPopover.Root>
        </div>

        {choice !== undefined && agent?.model_supported && isCustomOrUnlisted && editingCustomClient === null ? (
          <button
            type="button"
            className="model-edit-id"
            disabled={localDisabled}
            onClick={() => {
              setCustomDraft(choice.model ?? "");
              setEditingCustomClient(agent);
            }}
          >
            Edit ID
          </button>
        ) : null}

        {choice !== undefined && agent?.thinking_supported && (efforts.length > 0 || choice.thinking !== undefined) ? (
          <div className="model-effort-row">
            <span>Effort</span>
            <Select
              aria-label={`${title} effort`}
              value={choice.thinking ?? ""}
              options={effortOptions}
              disabled={localDisabled}
              onValueChange={(nextEffort) => {
                onChange({ ...choice, thinking: nextEffort === "" ? undefined : nextEffort });
              }}
            />
          </div>
        ) : null}

        {modelError === undefined ? null : <p role="alert" className="model-error">Couldn't save the model. {modelError}</p>}
        {permission !== undefined && choice !== undefined && agent !== undefined &&
          (agent.yolo_supported || permission.unattended) ? (
          <div className="model-permissions">
            <label className="model-permission-label">
              <Checkbox
                aria-label={`${title}: Skip permission prompts`}
                aria-describedby={showPermissionDescription ? permissionEffectID : undefined}
                checked={permission.unattended}
                availability={availability}
                disabled={disabled}
                onChange={(event) => permission.onChange(event.currentTarget.checked)}
              />
              <span>Skip permission prompts</span>
            </label>
            {!showPermissionDescription ? null : (
              <div id={permissionEffectID} className="model-permission-description">
                {promptsAnyway
                  ? <p>Setting saved. {agent.title} will still ask for permission.</p>
                  : permission.unattended ? null : <p>Uses {agent.title}’s permission settings.</p>}
                {agent.yolo_effect === undefined || promptsAnyway ? null : (
                  <p>{permission.unattended ? null : <><strong>When enabled</strong><br /></>}{agent.yolo_effect}</p>
                )}
              </div>
            )}
          </div>
        ) : null}
        {permissionError === undefined ? null : (
          <p role="alert" className="model-error">Couldn't save the permission setting. {permissionError}</p>
        )}

        {editingCustomClient !== null ? (
          <label className="model-id-field">
            Model ID
            <TextInput
              ref={customInputRef}
              value={customDraft}
              placeholder="Enter model ID"
              autoCorrect="off"
              autoCapitalize="none"
              spellCheck={false}
              disabled={localDisabled}
              onChange={(event) => setCustomDraft(event.currentTarget.value)}
              onBlur={commitCustomModel}
              onKeyDown={(event) => {
                if (event.nativeEvent.isComposing) return;
                if (event.key === "Enter") {
                  event.preventDefault();
                  event.stopPropagation();
                  commitCustomModel();
                  triggerRef.current?.focus();
                } else if (event.key === "Escape") {
                  event.preventDefault();
                  event.stopPropagation();
                  setEditingCustomClient(null);
                  triggerRef.current?.focus();
                }
              }}
            />
          </label>
        ) : null}

        {isStaleCatalogChoice && agent !== undefined ? (
          <div className="model-stale-choice" id={staleNoteID}>
            <span>Saved model {choice?.model} is outside {agent.title}’s current catalog.</span>
            <Button
              variant="ghost"
              disabled={localDisabled}
              onClick={() => selectModelChoice(agent, undefined)}
            >
              Use default model
            </Button>
          </div>
        ) : null}

        {agent?.sign_in_status === "signed_out" ? (
          <p className="model-login-notice">
            {agent.title} is signed out.
            {agent.login_command === undefined ? null : (
              <> Run <code>{agent.login_command}</code> in your terminal.</>
            )}
          </p>
        ) : null}

        {parallelBuilders === undefined ? null : (
          <div className="model-segment-line">
            <span>Up to</span>
            <RadioGroup.Root
              className="model-segments"
              aria-label="Parallel Builders"
              value={String(parallelBuilders.value)}
              disabled={localDisabled}
              onValueChange={changeParallelLimit}
            >
              {[1, 2, 3, 4].map((limit) => (
                <RadioGroup.Item
                  key={limit}
                  value={String(limit)}
                  className="model-segment"
                  {...segmentControl}
                >
                  {limit}
                </RadioGroup.Item>
              ))}
            </RadioGroup.Root>
            <span>Builders in parallel</span>
          </div>
        )}
        {parallelBuilders?.error === undefined ? null : (
          <p role="alert" className="model-error">Couldn't save the Builder limit. {parallelBuilders.error}</p>
        )}
      </div>

      {pendingContent?.(recoverPendingFocus)}
    </section>
  );
}

// CheckInstalledAgentsButton checks which local coding agents and options are available.
export function CheckInstalledAgentsButton({ refreshing, availability, onRefresh }: {
  refreshing: boolean;
  availability?: ActionAvailability;
  onRefresh: () => void;
}) {
  return (
    <Button variant="secondary" availability={availability} busy={refreshing} onClick={onRefresh}>
      {refreshing ? "Checking for agents…" : "Check installed agents"}
    </Button>
  );
}

// AgentDiscoveryNotice shows lookup progress or a settled reason to check again.
export function AgentDiscoveryNotice({ checking, error, onRefresh }: {
  checking: boolean;
  error: string | null;
  onRefresh: () => void;
}) {
  if (checking) {
    return <p className="model-discovery-progress" role="status">Looking for installed coding agents…</p>;
  }
  return (
    <div className="model-install">
      <p role={error === null ? "status" : "alert"}>
        {error ?? "Highbay found no supported coding agents. Install Claude Code, Codex, Antigravity, Cursor, or OpenCode, then check again."}
      </p>
      <CheckInstalledAgentsButton refreshing={false} onRefresh={onRefresh} />
    </div>
  );
}

// LaunchOptionsNotice gives a visible retry when an installed client did not
// report its options. The picker keeps the executable and any saved choice.
export function LaunchOptionsNotice({ agents }: { agents: readonly InstalledAgentOption[] }) {
  const unchecked = agents.filter((agent) => agent.launch_options_status === "unavailable");
  if (unchecked.length === 0) return null;
  const names = new Intl.ListFormat("en").format(unchecked.map((agent) => agent.title));
  return (
    <p className="model-login-notice" role="status">
      Couldn’t check launch options for {names}. Select Check installed agents to retry.
    </p>
  );
}

interface LaunchChoicesBoxProps {
  roles: readonly ConfigurableAgentRole[];
  runningArchitect?: boolean;
  choices: AgentModels;
  agents: readonly InstalledAgentOption[] | null;
  onChoice: (role: ConfigurableAgentRole, choice: RoleAgentModel) => void;
  onOpen: () => void;
  onRefresh: () => void;
  onModels: (opener: HTMLButtonElement) => void;
  refreshing: boolean;
  refreshError: string | null;
}

// LaunchChoicesBox offers client and model choices for the current request.
// Models owns permission preferences for each role.
export function LaunchChoicesBox({
  roles, runningArchitect, choices, agents, onChoice, onOpen, onRefresh, onModels, refreshing, refreshError,
}: LaunchChoicesBoxProps) {
  const trigger = useRef<HTMLButtonElement>(null);
  const controls = useRef<HTMLDivElement>(null);
  const openingModels = useRef(false);
  if (roles.length === 0) return null;
  const isDesignGroup = roles.some((role) => role === "guide" || role === "skeptic");
  const groupLabel = isDesignGroup ? "Design agents" : roles.length === 1 && roles[0] === "builder" ? "Build agent" : "Build agents";
  const discovering = agents === null && refreshing;

  return (
    <div className="model-launch">
      <Popover label={groupLabel} triggerRef={trigger}
        onOpenChange={(open) => { if (open) onOpen(); }}
        onOpenAutoFocus={(event) => {
          if (agents !== null || controls.current === null) return;
          // Start before the role fields so Tab reaches them when the catalog arrives.
          event.preventDefault();
          controls.current.focus();
        }}
        onCloseAutoFocus={(event) => {
          if (!openingModels.current) return;
          openingModels.current = false;
          event.preventDefault();
        }}>
        <div className="models-controls" ref={controls} tabIndex={-1}>
          {runningArchitect && !roles.includes("guide") ? <p>Architect is already running.</p> : null}
          {discovering ? (
            <p className="model-discovery-progress" role="status">Checking available models and sign-in…</p>
          ) : null}
          {agents?.length === 0 ? <p role="status">No supported coding agents are installed.</p> : null}
          {agents !== null && agents.length > 0 ? roles.map((role) => (
            <AgentChoiceFields
              key={role}
              role={role}
              launch
              choice={choices[role]}
              agents={agents}
              onChange={(choice) => onChoice(role, choice)}
            />
          )) : null}
          {refreshError === null ? null : <p className="model-error" role="alert">{refreshError}</p>}
          {agents === null ? null : <LaunchOptionsNotice agents={agents} />}
          <div className="model-popover-foot">
            {discovering ? null : <CheckInstalledAgentsButton refreshing={refreshing} onRefresh={onRefresh} />}
            <RadixPopover.Close asChild>
              <Button variant="ghost" onClick={() => {
                if (trigger.current === null) return;
                openingModels.current = true;
                onModels(trigger.current);
              }}>
                Models <Icon name="arrow" />
              </Button>
            </RadixPopover.Close>
          </div>
        </div>
      </Popover>
    </div>
  );
}
