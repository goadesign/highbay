// Select what the stage renders and what remains in the floating panel from the
// same workspace read, so work on another request still has a home.
import { backgroundActivity } from "./domain/activity";
import type { WorkspaceAddress } from "./domain/journey";
import { workingAgentHandles } from "./domain/roles";
import { buildStageWork } from "./features/build/build-model";
import type {
  ChangeBuild, TeamRoleState, WorkspaceActivity, WorkspaceActivityWork, WorkspaceAgentActivity, WorkspaceOverview,
} from "./types";
import type { SelectedChangeContent, VerdictRead } from "./workspace-route";

export interface GuideStageWork {
  role: TeamRoleState;
  // subject is the request whose overview shows this work, which a dated
  // report names when it belongs to other work.
  subject: WorkspaceActivity["subject"];
  state: Extract<WorkspaceAgentActivity["state"], { type: "current" | "reported" }>;
}

// selectStageActivity gives the live Build its own current target and a request
// overview its own Architect. Document, walk, and saved version readers keep
// the floating panel where they can consult it without changing their page.
export function selectStageActivity(
  address: WorkspaceAddress,
  workspace: WorkspaceOverview,
  selected: SelectedChangeContent | null,
  buildDetails: ChangeBuild["build"] | null,
  onBuild: boolean,
  disconnected: boolean,
  verdict: VerdictRead | null,
) {
  const activity = disconnected ? [] : workspace.activity;
  const { roles } = workspace.team;
  const buildWork = buildStageWork(workspace.open_build?.target_progress, buildDetails, roles, activity);
  const change = address.kind === "change"
    ? activity.find(({ subject }) => subject.type === "change" && subject.value === address.id) : undefined;
  const displayed = new Set<WorkspaceActivityWork["actor"]>(onBuild ? buildWork?.displayed : undefined);
  let guideWork: GuideStageWork | undefined;
  if (!onBuild && address.kind === "change" && selected?.brief.change_id === address.id &&
      selected.newerProposal === undefined && address.proposal?.saved !== true &&
      address.proposal?.design === undefined && address.proposal?.walk === undefined &&
      address.proposal?.decision === undefined) {
    const role = roles.find(({ role }) => role === "guide");
    const actor = change?.work.map(({ actor }) => actor)
      .find(item => item.type === "agent" && item.value.handle === role?.handle);
    const state = actor?.type === "agent" ? actor.value.state : undefined;
    if (role !== undefined && change !== undefined && actor !== undefined && state !== undefined && (
      state.type === "reported" || state.type === "current" &&
        (role.agent_state.type === "working" || role.agent_state.type === "starting" || state.value.status === "between_steps" || state.value.status === "waiting_to_open"))) {
      guideWork = { role, subject: change.subject, state };
      displayed.add(actor);
    }
  }
  if (!onBuild && address.kind === "change" && selected?.brief.change_id === address.id) {
    const receipt = address.proposal?.receipt;
    if (receipt?.kind === "update" &&
        selected.card?.design_updates?.items.some(item => item.update_id === receipt.updateID)) {
      for (const { actor } of change?.work ?? []) {
        if (actor.type === "design_update" && actor.value.update_id === receipt.updateID) displayed.add(actor);
      }
    }
  }
  const attempt = onBuild ? workspace.open_build?.target_progress?.verification?.latest_attempt : undefined;
  const runningID = attempt?.state === "running" ? attempt.run_id :
    address.kind === "verdict" && (address.tab === undefined || address.tab === "overview") &&
      verdict?.result.state.type === "running" ? verdict.result.run_id : undefined;
  if (runningID !== undefined) {
    const running = activity.find(({ subject }) => subject.type === "verification" && subject.value.run_id === runningID);
    for (const { actor } of running?.work ?? []) {
      if (actor.type === "highbay" && actor.value === "verification_running") displayed.add(actor);
    }
  }
  const stageHandles = new Set(Array.from(displayed).flatMap((actor) => actor.type === "agent" &&
    (actor.value.state.type === "current" || actor.value.state.type === "reported") ? [actor.value.handle] : []));
  return {
    buildWork, guideWork, backgroundWork: backgroundActivity(activity, displayed),
    stageAgents: roles.filter(({ handle }) => stageHandles.has(handle)),
    working: workingAgentHandles(roles, activity),
  };
}
