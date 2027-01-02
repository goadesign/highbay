// The workspace shares its agent state and page owner between Activity and Respond.
import { createResponseController } from "./features/respond/response";
import type { WorkspaceOverview } from "./types";
import { createAgentsController, type AgentsController, type AgentsControllerHost } from "./workspace-agents-controller";

export function createAgentSurfaces(host: AgentsControllerHost, view: HTMLElement, workspace: () => WorkspaceOverview | null) {
  let teamOpen = false;
  const agents: AgentsController = createAgentsController({
    ...host,
    openResponse: (target, opener) => response.open(target, opener ?? null),
    beforeReveal: (opener) => {
      const fromTeam = opener?.closest("#highbay-workspace-team-panel") !== null && opener !== undefined;
      teamOpen = false;
      response.close("channel");
      return fromTeam ? document.getElementById("highbay-team-toggle") ?? undefined : opener;
    },
  });
  const response = createResponseController({
    workspace: view, canAct: host.canAct, render: host.render,
    beforeOpen: () => {
      teamOpen = false;
      if (agents.state.open) agents.collapse();
    },
    openDraft: (question) => {
      const team = workspace()?.team;
      if (team !== undefined) agents.preparePersonReply(team, question);
    },
  });
  return {
    agents, response,
    teamOpen: () => teamOpen,
    toggleTeam() {
      teamOpen = !teamOpen;
      if (teamOpen) {
        response.close("channel");
        if (agents.state.open) agents.collapse();
        void host.refresh();
      }
      host.render();
    },
    closeTeam() {
      if (!teamOpen) return;
      teamOpen = false;
      host.render();
    },
  };
}
