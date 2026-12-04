// walk-controls.tsx renders "Step through" for the flow on screen: the
// button that starts a walk of the flow with one of its examples, and, once
// started, the controls of the walk (which example, one moment back or
// forward, any moment by the slider, stop) and what each step happening
// does at that moment. The Flows view places the button in the row of the
// flow's title and the controls under it.

import React, { useId } from "react";
import type { StudioFlowItem } from "../types";
import { Button, Select } from "../components/shadcn";
import { type TraceRun, type Walk, type WalkPlace, cuesAt } from "./step-through";
import { stepName } from "./steps";

// StepThrough offers to walk the flow with one of its examples and, once
// started, the controls of the walk: which example, one moment back or
// forward, any moment by the slider, and stop. Under them it says what each
// step happening does through the contracts and what it sees or produces,
// and says it again to a screen reader at each moment.
export function StepThrough({
  flow,
  runs,
  walk,
  onChange,
}: {
  flow: StudioFlowItem;
  runs: readonly TraceRun[];
  walk: Walk | undefined;
  onChange: (place: WalkPlace | null) => void;
}) {
  const sliderId = useId();
  if (runs.length === 0) {
    return <p className="studio-walk-none">This flow has no example to step through yet.</p>;
  }
  if (walk === undefined) {
    return (
      <div className="studio-walk">
        <Button className="studio-walk-start" onClick={() => onChange({ run: runs[0].id, position: 0 })}>
          <span aria-hidden="true">▶</span> Step through
        </Button>
      </div>
    );
  }
  const { run, position } = walk;
  const last = run.ticks.length - 1;
  const names = new Map(flow.steps.map((step) => [step.key, stepName(step)]));
  return (
    <div className="studio-walk" role="group" aria-label="Step through">
      <div className="studio-walk-controls">
        {runs.length > 1 && (
          <label className="studio-walk-run">
            Example
            <Select
              value={runs.indexOf(run)}
              onChange={(event) => onChange({ run: runs[Number(event.target.value)].id, position: 0 })}
            >
              {runs.map((item, index) => (
                <option key={item.id} value={index}>
                  {runTitle(flow, item)}
                </option>
              ))}
            </Select>
          </label>
        )}
        <Button
          className="studio-walk-back"
          disabled={position <= 0}
          onClick={() => onChange({ run: run.id, position: position - 1 })}
        >
          Back
        </Button>
        <label className="studio-walk-position" htmlFor={sliderId}>
          Moment {position + 1} of {run.ticks.length}
        </label>
        <input
          id={sliderId}
          className="studio-walk-slider"
          type="range"
          min={0}
          max={last}
          step={1}
          value={position}
          aria-valuetext={"Moment " + (position + 1) + " of " + run.ticks.length}
          onChange={(event) => onChange({ run: run.id, position: Number(event.target.value) })}
        />
        <Button
          className="studio-walk-next"
          disabled={position >= last}
          onClick={() => onChange({ run: run.id, position: position + 1 })}
        >
          Next
        </Button>
        <Button className="studio-walk-stop" variant="ghost" onClick={() => onChange(null)}>
          Stop
        </Button>
      </div>
      {runs.length === 1 && <p className="studio-walk-example">{runTitle(flow, run)}</p>}
      <ul className="studio-walk-says" aria-live="polite">
        {cuesAt(run, position).map((cue) => (
          <li key={cue.step_key}>
            <strong>{names.get(cue.step_key) ?? cue.step_key}</strong>
            {cue.contract_ref !== undefined && cue.contract_ref !== "" && (
              <code className="studio-walk-contract">{cue.contract_ref}</code>
            )}
            {cue.unbound && <span className="studio-walk-unbound">Not connected to a service yet</span>}
            {cue.value_summary !== undefined && <span className="studio-walk-value">{cue.value_summary}</span>}
          </li>
        ))}
      </ul>
    </div>
  );
}

// runTitle names a walk by its example, and by its branch when it takes one.
function runTitle(flow: StudioFlowItem, run: TraceRun): string {
  const example = flow.examples.find((item) => item.key === run.exampleKey)?.title ?? run.exampleKey ?? "Without an example";
  return run.branchLabel === undefined ? example : example + " — branch " + run.branchLabel;
}
