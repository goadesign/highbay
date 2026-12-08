// Models separates the role's next launch choice from each running terminal.
import React from "react";
import { agentIsRunning, describeChoice, installedClient, type AgentChoices } from "../../domain/launch-choices";
import type { AgentRole } from "../../domain/roles";
import { AgentChoiceFields, Button, Select } from "../../ui";
import type { ListTeamAgentOptionsResponseBody, RoleAgentChoice, TeamRoleState, TeamSnapshot } from "../../types";

interface ModelsViewProps {
  team: TeamSnapshot;
  options: ListTeamAgentOptionsResponseBody | null;
  draft: AgentChoices;
  discoveryError: string | null;
  actionError: string | null;
  refreshing: boolean;
  working: boolean;
  onRefresh: () => void;
  onChoice: (role: AgentRole, choice: RoleAgentChoice) => void;
  onSave: (role: AgentRole, choice: RoleAgentChoice) => void;
  onStart: (role: AgentRole, service?: string, choice?: RoleAgentChoice) => void;
  onRestart: (role: TeamRoleState, choice?: RoleAgentChoice) => void;
  onLimit: (limit: number) => void;
}

// ModelsView edits a single future preference per role. Each running row
// belongs to an observed terminal and can act only on that terminal's role.
export function ModelsView({
  team, options, draft, discoveryError, actionError, refreshing, working,
  onRefresh, onChoice, onSave, onStart, onRestart, onLimit,
}: ModelsViewProps) {
  const agents = options?.agents ?? [];
  const groups: { title: string; roles: readonly AgentRole[] }[] = [
    { title: "Design and independent review", roles: ["guide", "skeptic"] },
    { title: "Build and independent verification", roles: options?.build_roles ?? ["builder", "test_writer"] },
  ];
  return (
    <section className="models-controls" aria-label="Coding agents and models">
      <div className="models-discovery">
        <Button variant="ghost" onClick={onRefresh} disabled={refreshing}>
          {refreshing ? "Checking installed coding agents…" : "Refresh installed"}
        </Button>
        {discoveryError === null ? null : <p role="alert">{discoveryError}</p>}
      </div>
      {actionError === null ? null : <p role="alert" className="model-error">{actionError}</p>}
      {options === null ? null : (
        <>
          {agents.length === 0 ? (
            <p role="status">No supported coding agent was found on this computer. Install Claude Code, Codex, Antigravity, Cursor, or OpenCode, then click Refresh installed.</p>
          ) : new Set(agents.map((agent) => agent.client)).size === 1 ? (
            <p className="model-status">Architect and Skeptic both use {agents[0].title}. A different client gives Skeptic a more independent review.</p>
          ) : null}
          {groups.map((group) => (
            <section key={group.title} className="models-pair" aria-label={group.title}>
              <h3>{group.title}</h3>
              {group.roles.map((role) => {
                const saved = team.saved_choices[role];
                const selected = draft[role] ?? saved ?? options.suggested_choices[role];
                const edited = draft[role];
                const available = installedClient(agents, selected) !== undefined;
                const instances = team.roles.filter((item) => item.role === role);
                const guideCanStart = role === "guide" && instances.length === 0;
                return (
                  <div className="model-role" key={role}>
                    <AgentChoiceFields role={role} choice={selected} agents={agents}
                      onChange={(choice) => onChoice(role, choice)} />
                    {edited === undefined ? null : (
                      <Button variant="secondary" onClick={() => onSave(role, edited)} disabled={working || !available}>
                        Save for next start
                      </Button>
                    )}
                    {guideCanStart ? <Button variant="ghost" disabled={working || !available}
                      onClick={() => onStart("guide", undefined, edited)}>Start Architect</Button> : null}
                    {instances.map((item) => {
                      const running = agentIsRunning(item);
                      const attached = item.has_terminal && !item.terminal_managed;
                      const workerAssigned = item.role === "guide" || item.assignment === "unread" || item.assignment === "nothing_owed";
                      return (
                        <div key={item.handle} className="model-instance">
                          {item.service_key === undefined ? null : <strong>{item.service_key}</strong>}
                          {item.launched !== undefined ? (
                            <span>{running ? "Running" : "Last launch"} · {describeChoice(item.launched, agents)}</span>
                          ) :
                            attached || running && !item.terminal_managed ? <span>Attached session</span> : null}
                          {running && item.terminal_managed ? (
                            <Button variant="ghost" disabled={working || !available}
                              onClick={() => onRestart(item, edited)}>Restart</Button>
                          ) : !running && !attached && workerAssigned ? (
                            <Button variant="ghost" disabled={working || !available}
                              onClick={() => onStart(item.role, item.service_key, edited)}>Start</Button>
                          ) : null}
                        </div>
                      );
                    })}
                  </div>
                );
              })}
            </section>
          ))}
          <label className="model-field">
            Parallel Builders
            <Select value={team.max_parallel_builders} disabled={working} onChange={(event) => onLimit(Number(event.currentTarget.value))}>
              {[1, 2, 3, 4].map((limit) => <option value={limit} key={limit}>{limit}</option>)}
            </Select>
            Applies from the next build
          </label>
        </>
      )}
    </section>
  );
}
