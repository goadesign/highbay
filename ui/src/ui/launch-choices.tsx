// Briefs, proposals, and Models use the installed client's catalog to show
// the available options and the current launch selection.
import React, { useId, useState } from "react";
import { describeChoice, effortLabel, installedClient, type AgentChoices } from "../domain/launch-choices";
import { ROLE_TITLES, type AgentRole } from "../domain/roles";
import type { InstalledAgentOption, RoleAgentChoice } from "../types";
import { Button, Checkbox, Select, TextInput } from "./primitives";
import { Popover } from "./popover";

interface AgentChoiceFieldsProps {
  role: AgentRole;
  choice: RoleAgentChoice | undefined;
  agents: readonly InstalledAgentOption[];
  onChange: (choice: RoleAgentChoice) => void;
}

// AgentChoiceFields edits one role using the client's reported capabilities.
export function AgentChoiceFields({ role, choice, agents, onChange }: AgentChoiceFieldsProps) {
  const id = useId();
  const [editingID, setEditingID] = useState(false);
  const agent = installedClient(agents, choice);
  const model = agent?.models.find((entry) => entry.id === choice?.model);
  const efforts = model?.efforts ?? agent?.default_efforts ?? [];
  const selectedModel = choice?.model;
  const unlisted = agent?.catalog_status === "reported" && selectedModel !== undefined && model === undefined;
  const showCustom = editingID || selectedModel !== undefined && model === undefined;
  const title = role === "builder" ? "Builders" : ROLE_TITLES[role];
  return (
    <fieldset className="model-control-row">
      <legend>{title}</legend>
      <div className="model-action-fields">
        <label className="model-field">
          Coding agent
          <Select aria-label={title + " coding agent"} value={choice?.program ?? ""} onChange={(event) => {
            const next = agents.find((item) => item.program === event.currentTarget.value);
            if (next === undefined) return;
            setEditingID(false);
            onChange({ client: next.client, program: next.program, yolo: false });
          }}>
            {agents.length === 0 ? <option value="">No coding agent found</option> : null}
            {choice === undefined && agents.length > 0 ? <option value="">Choose a coding agent</option> : null}
            {choice !== undefined && agent === undefined ? (
              <option value={choice.program}>{describeChoice(choice, agents)} · unavailable</option>
            ) : null}
            {agents.map((item) => <option value={item.program} key={item.program}>{item.title}</option>)}
          </Select>
        </label>
        {choice !== undefined && agent?.model_supported ? (
          <label className="model-field">
            Model
            <Select aria-label={title + " model"} aria-describedby={unlisted ? id : undefined}
              value={showCustom ? "custom" : model === undefined ? "" : "model:" + model.id}
              onChange={(event) => {
                const value = event.currentTarget.value;
                setEditingID(value === "custom");
                onChange({ ...choice, model: value.startsWith("model:") ? value.slice(6) : undefined, thinking: undefined });
              }}>
              <option value="">Default model</option>
              {agent.models.map((entry) => (
                <option value={"model:" + entry.id} key={entry.id}>
                  {entry.display_name}{entry.resolved_model === undefined ? "" : " · " + entry.resolved_model}
                </option>
              ))}
              <option value="custom">Custom model ID</option>
            </Select>
          </label>
        ) : null}
        {choice !== undefined && agent?.model_supported && showCustom ? (
          <label className="model-field">
            Model ID
            <TextInput value={choice.model ?? ""} spellCheck={false}
              onChange={(event) => onChange({ ...choice, model: event.currentTarget.value || undefined })} />
          </label>
        ) : null}
        {choice !== undefined && agent?.thinking_supported && (efforts.length > 0 || choice.thinking !== undefined) ? (
          <label className="model-field">
            Effort
            <Select aria-label={title + " effort"} value={choice.thinking ?? ""} onChange={(event) => {
              onChange({ ...choice, thinking: event.currentTarget.value || undefined });
            }}>
              <option value="">Default{model?.default_effort === undefined ? "" : " · " + effortLabel(model.default_effort)}</option>
              {choice.thinking !== undefined && !efforts.includes(choice.thinking) ?
                <option value={choice.thinking}>{effortLabel(choice.thinking)} · unlisted</option> : null}
              {efforts.map((effort) => <option key={effort} value={effort}>{effortLabel(effort)}</option>)}
            </Select>
          </label>
        ) : null}
      </div>
      {unlisted ? <p className="model-status" id={id}>This model is outside the current catalog.</p> : null}
      {agent?.sign_in_status === "signed_out" ? (
        <p className="model-status">{agent.title} is signed out.{agent.login_command === undefined ? null :
          <> Run <code>{agent.login_command}</code> in your terminal.</>}</p>
      ) : null}
    </fieldset>
  );
}

interface LaunchChoicesBoxProps {
  roles: readonly AgentRole[];
  choices: AgentChoices;
  agents: readonly InstalledAgentOption[];
  skipPermissions: boolean;
  onChoice: (role: AgentRole, choice: RoleAgentChoice) => void;
  onPermissions: (skip: boolean) => void;
  onRefresh: () => void;
  refreshing: boolean;
  refreshError: string | null;
}

// LaunchChoicesBox discloses what a start will launch and the effect of its
// permission setting. It only changes the draft; the page submits the choices.
export function LaunchChoicesBox({
  roles, choices, agents, skipPermissions, onChoice, onPermissions, onRefresh, refreshing, refreshError,
}: LaunchChoicesBoxProps) {
  if (roles.length === 0) return null;
  const effects = new Set<string>();
  for (const role of roles) {
    const effect = installedClient(agents, choices[role])?.yolo_effect;
    if (effect !== undefined) effects.add(effect);
  }
  const isDesignGroup = roles.some((role) => role === "guide" || role === "skeptic");
  const groupPrefix = isDesignGroup ? "Design agents:" : roles.length === 1 && roles[0] === "builder" ? "Build agent:" : "Build agents:";
  const summaries = roles.flatMap((role) => {
    const choice = choices[role];
    return choice === undefined ? [] : [{
      role,
      text: `${role === "builder" ? roles.length === 1 ? "Builder" : "Builders" : ROLE_TITLES[role]} (${describeChoice(choice, agents)})`,
    }];
  });
  return (
    <div className="model-launch">
      <span className="model-launch-summary">
        {summaries.length > 0 ? `${groupPrefix} ${summaries.map((item) => item.text).join(" and ")}` : groupPrefix.slice(0, -1)}
      </span>
      <Popover label="Change">
        {roles.map((role) => <AgentChoiceFields key={role} role={role} choice={choices[role]} agents={agents}
          onChange={(choice) => onChoice(role, choice)} />)}
        {effects.size > 0 ? (
          <div className="model-permissions">
            <label><Checkbox checked={skipPermissions}
              onChange={(event) => onPermissions(event.currentTarget.checked)} /> Skip permission prompts</label>
            {Array.from(effects, (effect) => <p key={effect}>{effect}</p>)}
          </div>
        ) : null}
        {refreshError === null ? null : <p className="model-error" role="alert">{refreshError}</p>}
        <Button variant="ghost" disabled={refreshing} onClick={onRefresh}>
          {refreshing ? "Checking installed coding agents…" : "Refresh installed"}
        </Button>
      </Popover>
    </div>
  );
}
