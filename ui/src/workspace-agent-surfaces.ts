// The workspace shares its agent state and page owner between Activity and Respond.
import { createResponseController } from "./features/respond/response";
import type { WorkspaceOverview } from "./types";
import { createAgentsController, type AgentsController, type AgentsControllerHost } from "./workspace-agents-controller";

export function createAgentSurfaces(host: AgentsControllerHost, view: HTMLElement, workspace: () => WorkspaceOverview | null) {
  const agents: AgentsController = createAgentsController({
    ...host,
    openResponse: (target, opener) => response.open(target, opener ?? null),
  });
  const response = createResponseController({
    workspace: view, canAct: host.canAct, render: host.render,
    beforeOpen: () => {
      if (agents.state.visibleTerminalHandle !== undefined) agents.collapse();
    },
    openDraft: (question) => {
      const team = workspace()?.team;
      if (team !== undefined) agents.preparePersonReply(team, question);
    },
  });
  return { agents, response };
}
