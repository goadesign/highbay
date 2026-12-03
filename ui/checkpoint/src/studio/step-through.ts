// step-through.ts reads the recorded walk of a flow: for one example of the
// flow, and one branch when the flow has several ways to end, which steps
// happen at each moment and what each one sees or produces. The server
// compiles these moments ("ticks") from the design; nothing here invents
// one. The Flows view steps through them to show a flow happening.

import type { StudioSnapshotResult, TraceStepCueItem, TraceTickItem } from "../types";

// TraceRun is one walk of a flow: the ticks of one example, on one branch
// when it names one, in the order they happen.
export interface TraceRun {
  // id names the walk among the walks of its flow, and stays the same when
  // the design is evaluated again: it is made of the example and the branch.
  readonly id: string;
  readonly flowKey: string;
  // exampleKey names the example whose values the walk shows, if any.
  readonly exampleKey?: string;
  // branchLabel names the branch the walk takes, if it leaves the main path.
  readonly branchLabel?: string;
  readonly ticks: readonly TraceTickItem[];
}

// WalkPlace is where a walk stands: which walk, by its id, and which of its
// moments, counted from 0.
export interface WalkPlace {
  readonly run: string;
  readonly position: number;
}

// FlowWalk is where a walk stands together with the key of the flow it
// walks: the Studio keeps it while the user moves between views.
export interface FlowWalk {
  readonly flowKey: string;
  readonly place: WalkPlace;
}

// Walk is a walk under way: the walk and the moment it stands at, which is
// always one of its moments.
export interface Walk {
  readonly run: TraceRun;
  readonly position: number;
}

// StepMoment says where a step stands at one tick of a walk: it happened
// before ("done"), it is happening ("now"), or it has yet to happen
// ("later"). A step the walk never reaches has no moment.
export type StepMoment = "done" | "now" | "later";

// traceRuns returns the walks recorded for the flow with the given key: the
// walks of an example first, then the walks without one, each group in the
// order the snapshot first mentions them. The server sends an empty example
// key or branch label for a walk that has none; here both are absent.
export function traceRuns(studio: StudioSnapshotResult, flowKey: string): TraceRun[] {
  const runs = new Map<string, TraceTickItem[]>();
  for (const tick of studio.trace_ticks) {
    if (tick.flow_key !== flowKey) {
      continue;
    }
    const id = (tick.example_key ?? "") + "\n" + (tick.branch_label ?? "");
    runs.set(id, [...(runs.get(id) ?? []), tick]);
  }
  const all = [...runs].map(([id, ticks]) => ({
    id,
    flowKey,
    exampleKey: named(ticks[0].example_key),
    branchLabel: named(ticks[0].branch_label),
    ticks: [...ticks].sort((a, b) => a.tick_index - b.tick_index),
  }));
  return [...all.filter((run) => run.exampleKey !== undefined), ...all.filter((run) => run.exampleKey === undefined)];
}

// walkAt returns the walk under way at the given place among the walks of a
// flow, or undefined when no walk is under way or the flow has no walk left.
// The design may have changed since the place was taken: when the walk it
// names is gone the first walk takes over from its start, and a moment past
// the end of a walk that got shorter becomes its last moment.
export function walkAt(runs: readonly TraceRun[], place: WalkPlace | null): Walk | undefined {
  if (place === null || runs.length === 0) {
    return undefined;
  }
  const run = runs.find((item) => item.id === place.run);
  if (run === undefined) {
    return { run: runs[0], position: 0 };
  }
  return { run, position: Math.max(0, Math.min(place.position, run.ticks.length - 1)) };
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

// walkHighlights returns what the system's diagram highlights at the moment
// a walk stands at: the services and the relationships of the steps
// happening, by their keys. It is empty when no walk is under way, or when
// the walk no longer has a moment to stand at.
export function walkHighlights(studio: StudioSnapshotResult, walk: FlowWalk | null): ReadonlySet<string> {
  const keys = new Set<string>();
  if (walk === null) {
    return keys;
  }
  const current = walkAt(traceRuns(studio, walk.flowKey), walk.place);
  if (current === undefined) {
    return keys;
  }
  for (const cue of cuesAt(current.run, current.position)) {
    if (cue.container_key !== undefined && cue.container_key !== "") {
      keys.add(cue.container_key);
    }
    for (const edge of cue.c4_edge_keys) {
      keys.add(edge);
    }
  }
  return keys;
}

// named returns value when it is a non-empty string.
function named(value: string | undefined): string | undefined {
  return value === undefined || value === "" ? undefined : value;
}
