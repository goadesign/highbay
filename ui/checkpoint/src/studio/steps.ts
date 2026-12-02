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
// jobs it hands over and the jobs it runs, each verb once with all it
// applies to ("Calls intake.read_error_spans, correlator.get_correlation").
// Each cue names what the design names, by its key.
export function stepCues(step: StudioFlowStepItem): string[] {
  const cues: string[] = [];
  if (step.actor_key !== undefined) {
    cues.push("Started by " + step.actor_key);
  }
  if (step.by_agent !== undefined) {
    cues.push("Agent " + step.by_agent);
  }
  const cue = (verb: string, names: readonly string[]) => {
    if (names.length > 0) {
      cues.push(verb + " " + names.join(", "));
    }
  };
  cue("Calls", step.calls.map((call) => call.service_key + "." + call.operation));
  cue("Publishes", step.publishes.map((event) => event.topic));
  cue("Hands over", step.dispatches.map((job) => job.job_type));
  cue("Runs", step.processes.map((job) => job.job_type));
  return cues;
}
