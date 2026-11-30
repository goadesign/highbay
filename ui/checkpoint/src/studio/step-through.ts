// step-through.ts reads the recorded walk of a flow: for one example of the
// flow, and one branch when the flow has several ways to end, which steps
// happen at each moment and what each one sees or produces. The server
// compiles these moments ("ticks") from the design; nothing here invents
// one. The Flows view steps through them to show a flow happening.

import type { StudioSnapshotResult, TraceStepCueItem, TraceTickItem } from "../types";

// TraceRun is one walk of a flow: the ticks of one example, on one branch
// when it names one, in the order they happen.
export interface TraceRun {
  readonly flowKey: string;
  // exampleKey names the example whose values the walk shows, if any.
  readonly exampleKey?: string;
  // branchLabel names the branch the walk takes, if it leaves the main path.
  readonly branchLabel?: string;
  readonly ticks: readonly TraceTickItem[];
}

// StepMoment says where a step stands at one tick of a walk: it happened
// before ("done"), it is happening ("now"), or it has yet to happen
// ("later"). A step the walk never reaches has no moment.
export type StepMoment = "done" | "now" | "later";

// traceRuns returns the walks recorded for the flow with the given key, in
// the order the snapshot first mentions them.
export function traceRuns(studio: StudioSnapshotResult, flowKey: string): TraceRun[] {
  const runs = new Map<string, TraceTickItem[]>();
  for (const tick of studio.trace_ticks) {
    if (tick.flow_key !== flowKey) {
      continue;
    }
    const run = (tick.example_key ?? "") + "\n" + (tick.branch_label ?? "");
    runs.set(run, [...(runs.get(run) ?? []), tick]);
  }
  return [...runs.values()].map((ticks) => ({
    flowKey,
    exampleKey: ticks[0].example_key,
    branchLabel: ticks[0].branch_label,
    ticks: [...ticks].sort((a, b) => a.tick_index - b.tick_index),
  }));
}

// stepMoments returns where each step of the walk stands at the tick with
// the given position (0 for the first tick of the walk).
export function stepMoments(run: TraceRun, position: number): Map<string, StepMoment> {
  const moments = new Map<string, StepMoment>();
  run.ticks.forEach((tick, index) => {
    const moment: StepMoment = index < position ? "done" : index === position ? "now" : "later";
    for (const cue of tick.steps) {
      // A step that happens twice is shown by its latest moment so far.
      if (moment !== "later" || !moments.has(cue.step_key)) {
        moments.set(cue.step_key, moment);
      }
    }
  });
  return moments;
}

// cuesAt returns what happens at the tick with the given position: one cue
// per step, with what the step sees or produces when the example says.
export function cuesAt(run: TraceRun, position: number): readonly TraceStepCueItem[] {
  return run.ticks[position]?.steps ?? [];
}
