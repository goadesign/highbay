// steps.ts words a step of a flow: the name it goes by, and who does it and
// what it does through the contracts of the design. Nothing here draws.

import type { StudioFlowStepItem } from "../types";

// stepName returns what a step is called: its sentence, or its key while an
// early draft has no sentence for it yet.
export function stepName(step: Pick<StudioFlowStepItem, "key" | "summary">): string {
  return step.summary !== "" ? step.summary : step.key;
}

// stepCues says who starts or runs the step, then what it does through the
// contracts: the methods and tools it calls, the events it publishes, the
// jobs it hands over and the jobs it runs. Each cue names what the design
// names, by its key.
export function stepCues(step: StudioFlowStepItem): string[] {
  const cues: string[] = [];
  if (step.actor_key !== undefined) {
    cues.push("Started by " + step.actor_key);
  }
  if (step.by_agent !== undefined) {
    cues.push("Agent " + step.by_agent);
  }
  for (const call of step.calls) {
    cues.push("Calls " + call.service_key + "." + call.operation);
  }
  for (const event of step.publishes) {
    cues.push("Publishes " + event.topic);
  }
  for (const job of step.dispatches) {
    cues.push("Hands over " + job.job_type);
  }
  for (const job of step.processes) {
    cues.push("Runs " + job.job_type);
  }
  return cues;
}
