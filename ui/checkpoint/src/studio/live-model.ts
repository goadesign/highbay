// live-model.ts words the live target and the model it uses for the Try Live
// drawer. The live target is the candidate build the Builder starts so the
// user can try the services before agreeing to merge; the model is the AI
// model its agents call. Nothing here draws.

import type { LiveTargetStatus, ModelConnection } from "../types";

// liveWords says in one sentence where the live target stands.
export function liveWords(status: LiveTargetStatus): string {
  const target = status.live_target;
  switch (target.state) {
    case "none":
      return "No live target is running.";
    case "starting":
      return "The Builder is starting the live target for commit " + shortCommit(target.candidate_commit) + ".";
    case "running":
      return "The live target for commit " + shortCommit(target.candidate_commit) + " is running at " + target.url + ".";
    case "not_confirmed_stopped":
      return "The live target may still be running: " + target.message;
    case "ended":
      return "The live target ended: " + target.message;
  }
}

// modelWords names the model the live target's agents call, or says none is
// set.
export function modelWords(model: ModelConnection | null): string {
  if (model === null) {
    return "The model is not known yet.";
  }
  const connection = model.connection;
  switch (connection.kind) {
    case "none":
      return "No model is set: the agents of the live target cannot answer.";
    case "direct":
      return (connection.provider === "anthropic" ? "Anthropic" : "OpenAI") + " · " + connection.model_name;
    case "gateway":
      return "Model gateway at " + connection.gateway_addr;
  }
}

// shortCommit returns the first 7 characters of a commit ID.
function shortCommit(commit: string): string {
  return commit.slice(0, 7);
}
