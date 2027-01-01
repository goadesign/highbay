// Resolve step actions and declared work destinations against the saved design.
import type { StudioFlow, StudioFlowStep, StudioServiceContract, StudioSnapshot, ToolContract } from "../types";

export type FlowAction = {
  serviceKey: string;
  key: string;
  name: string;
  description?: string;
  work?: string;
};

type FlowStepAction = FlowAction & { declaresConfirmation: boolean };

// actionName turns an authored identifier into a short readable label.
export function actionName(name: string): string {
  const words = name.replace(/[_-]+/g, " ").trim();
  return words.charAt(0).toUpperCase() + words.slice(1);
}

// flowActionKey disambiguates two services that expose the same MCP tool name.
export function flowActionKey(serviceKey: string, key: string): string {
  return JSON.stringify([serviceKey, key]);
}

// flowStepActions links each declared action to the contract that defined it.
// An unresolved tool gets its design diagnostic instead of a broken link.
export function flowStepActions(snapshot: StudioSnapshot, flow: StudioFlow, step: StudioFlowStep): FlowStepAction[] {
  const actions: FlowStepAction[] = [];
  const container = snapshot.areas.find((area) => area.key === step.area_key)?.container_key;
  const service = container === undefined ? undefined : snapshot.service_contracts.find((candidate) => candidate.container_key === container);
  if (service !== undefined && step.agent_id !== undefined) {
    const tools = new Map(service.agent_tools.map((tool) => [tool.id, tool]));
    const later = laterAgents(flow, step);
    for (const id of step.uses_tools) {
      const tool = tools.get(`${step.agent_id}/${id}`);
      if (tool !== undefined) {
        actions.push({ serviceKey: service.service_key, key: tool.id, name: actionName(tool.name),
          description: tool.description, work: toolWorkNote(snapshot, tool, later), declaresConfirmation: tool.requires_confirmation });
      }
    }
  }
  for (const call of step.calls) {
    if (call.mcp_tool === undefined) continue;
    const target = snapshot.service_contracts.find((item) => item.service_key === call.service_key || item.container_key === call.service_key);
    const method = target?.methods.find((item) => item.exposure_key === call.mcp_tool);
    if (target !== undefined && method !== undefined) {
      actions.push({ serviceKey: target.service_key, key: method.exposure_key, name: actionName(method.name),
        description: method.description, declaresConfirmation: false });
    }
  }
  return Array.from(new Map(actions.map((action) => [flowActionKey(action.serviceKey, action.key), action])).values());
}

// toolWorkNote describes the declared destination. In a flow, later identifies
// the agents shown downstream and plain method calls stay quiet.
export function toolWorkNote(snapshot: StudioSnapshot, tool: ToolContract, later?: ReadonlySet<string>): string | undefined {
  switch (tool.work.type) {
    case "agent":
      return `Handled by ${actionName(tool.work.value.name)}${later === undefined || later.has(tool.work.value.agent_id) ? "" : " · steps not shown in this flow"}`;
    case "method": {
      const binding = tool.work.value;
      const service = snapshot.service_contracts.find((item) => item.service_key === binding.service_key);
      const agents = serviceAgents(service);
      if (agents.length === 0 && later !== undefined) return undefined;
      const destination = `Calls ${service?.title ?? actionName(binding.service_key)} (${binding.method})`;
      return agents.length === 0 ? destination : `${destination} — this service also runs ${agents}`;
    }
    case "mcp": {
      const key = tool.work.value.service_key;
      const service = snapshot.service_contracts.find((item) => item.service_key === key);
      const agents = serviceAgents(service);
      return `Calls ${service?.title ?? actionName(key)} over MCP${agents.length === 0 ? "" : ` — this service also runs ${agents}`}`;
    }
    case "outside_design":
      return tool.work.value.provider === undefined ? "Outside this design" : `Outside this design: ${tool.work.value.provider}`;
    case "unspecified":
      return "Design doesn’t say what runs this";
  }
}

// laterAgents follows causal links, so steps on a different branch or before
// this action never stand in for the agent work that follows it.
function laterAgents(flow: StudioFlow, step: StudioFlowStep): Set<string> {
  const children = new Map<string, StudioFlowStep[]>();
  for (const candidate of flow.steps) {
    const predecessors = candidate.when === undefined ? candidate.after : [...candidate.after, candidate.when];
    for (const key of predecessors) {
      const list = children.get(key);
      if (list === undefined) children.set(key, [candidate]);
      else list.push(candidate);
    }
  }
  const visited = new Set([step.key]);
  const agents = new Set<string>();
  const pending = [...(children.get(step.key) ?? [])];
  for (const child of pending) {
    if (visited.has(child.key)) continue;
    visited.add(child.key);
    if (child.agent_id !== undefined) agents.add(child.agent_id);
    pending.push(...(children.get(child.key) ?? []));
  }
  return agents;
}

function serviceAgents(service: StudioServiceContract | undefined): string {
  const names = service?.agents.map((agent) => actionName(agent.agent_id.slice(`agent:${service.service_key}.`.length))) ?? [];
  return new Intl.ListFormat("en").format(names);
}
