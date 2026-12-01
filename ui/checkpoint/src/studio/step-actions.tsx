// step-actions.tsx lets the user ask for a change to one step of a flow: add
// a step after it, reword it, delete it, move it to another area, give its
// area a service of its own, or ask the Architect about it. The user picks
// what to change, fills what that change needs, and sends it. The Studio
// hands the Architect the instruction; it does not change the design itself.
// Escape closes the panel.

import React, { useEffect, useId, useRef, useState } from "react";
import type { StudioFlowItem, StudioFlowStepItem, StudioSnapshotResult } from "../types";
import { Button } from "../components/shadcn";
import { type StudioGesture, addStepAfter, askAbout, crossing, deleteStep, moveStep, renameStep, splitArea } from "./gestures";
import { stepName } from "./steps";
import { useUnsentDraft } from "./unsent";

// Change names one of the changes the panel offers.
type Change = "add" | "reword" | "delete" | "move" | "split" | "ask";

// StepActionsProps gives the panel the step to change, the flow and snapshot
// it belongs to, and what to do with the instruction or with a close.
// Without onSend (while what the Studio shows may be stale) the panel keeps
// the user's words and offers no send.
export interface StepActionsProps {
  studio: StudioSnapshotResult;
  flow: StudioFlowItem;
  step: StudioFlowStepItem;
  onSend?: (gesture: StudioGesture) => void;
  onClose: () => void;
}

// StepActions renders the panel for one step.
export function StepActions({ studio, flow, step, onSend, onClose }: StepActionsProps) {
  const [change, setChange] = useState<Change | undefined>(undefined);
  const [words, setWords] = useState("");
  const [areaKey, setAreaKey] = useState("");
  const first = useRef<HTMLButtonElement>(null);
  const fieldId = useId();
  const area = studio.areas.find((item) => item.key === step.area_key);
  const otherAreas = studio.areas.filter((item) => item.key !== step.area_key);
  const target = studio.areas.find((item) => item.key === areaKey);
  const crosses = target === undefined ? undefined : crossing(studio, step, target.key);
  // Words written for a change and not sent yet; a rewording that keeps the
  // step's wording says nothing new.
  const written = words.trim() !== "" && !(change === "reword" && words.trim() === step.summary);
  useUnsentDraft("Change asked on “" + stepName(step) + "”", change !== undefined && written ? words : "");

  // The panel opens on the keyboard: its first choice takes it.
  useEffect(() => {
    first.current?.focus();
  }, [step.key]);

  // choose starts one change, with the step's own wording when rewording.
  const choose = (next: Change) => {
    setChange(next);
    setWords(next === "reword" ? step.summary : "");
  };

  // gesture returns the instruction the panel holds, or undefined while what
  // the chosen change needs is missing.
  const gesture = (): StudioGesture | undefined => {
    const said = words.trim();
    switch (change) {
      case "add":
        return said === "" ? undefined : addStepAfter(flow.key, step, said);
      case "reword":
        return said === "" || said === step.summary ? undefined : renameStep(flow.key, step, said);
      case "delete":
        return deleteStep(flow.key, step);
      case "move":
        return target === undefined ? undefined : moveStep(studio, flow.key, step, target);
      case "split":
        return area === undefined ? undefined : splitArea(flow.key, area);
      case "ask":
        return said === "" ? undefined : askAbout(flow.key, step, said);
      case undefined:
        return undefined;
    }
  };
  const ready = gesture();

  const choices: Array<readonly [Change, string]> = [
    ["add", "Add a step after"],
    ["reword", "Reword"],
    ["delete", "Delete"],
  ];
  if (otherAreas.length > 0) {
    choices.push(["move", "Move to another area"]);
  }
  if (area !== undefined) {
    choices.push(["split", "Give its area its own service"]);
  }
  choices.push(["ask", "Ask the Architect"]);

  return (
    <section
      className="studio-step-actions"
      aria-label="Change a step"
      data-step-key={step.key}
      onKeyDown={(event) => {
        if (event.key === "Escape") {
          event.stopPropagation();
          onClose();
        }
      }}
    >
      <p className="studio-step-actions-title">
        Change the step <q>{stepName(step)}</q>
      </p>
      <div className="studio-step-actions-choices" role="group" aria-label="What to change">
        {choices.map(([name, label], index) => (
          <Button
            key={name}
            ref={index === 0 ? first : undefined}
            variant="pill"
            aria-pressed={change === name}
            data-change={name}
            onClick={() => choose(name)}
          >
            {label}
          </Button>
        ))}
        <Button variant="ghost" className="studio-step-actions-close" onClick={onClose}>
          Close
        </Button>
      </div>
      {change !== undefined && (
        <form
          className="studio-step-actions-form"
          onSubmit={(event) => {
            event.preventDefault();
            if (ready !== undefined && onSend !== undefined) {
              onSend(ready);
            }
          }}
        >
          {(change === "add" || change === "reword" || change === "ask") && (
            <>
              <label htmlFor={fieldId}>
                {change === "add"
                  ? "What should happen after it?"
                  : change === "reword"
                  ? "What should the step say?"
                  : "What do you want to ask about it?"}
              </label>
              <input
                id={fieldId}
                className="highbay-input studio-step-actions-words"
                type="text"
                value={words}
                onChange={(event) => setWords(event.target.value)}
              />
            </>
          )}
          {change === "delete" && <p>The Architect removes this step and reconnects the steps around it.</p>}
          {change === "split" && area !== undefined && (
            <p>
              The area <q>{area.title}</q> gets a service of its own, with contracts to the services it exchanges with.
            </p>
          )}
          {change === "move" && (
            <>
              <label htmlFor={fieldId}>Which area should it move to?</label>
              <select
                id={fieldId}
                className="highbay-input studio-step-actions-area"
                value={areaKey}
                onChange={(event) => setAreaKey(event.target.value)}
              >
                <option value="">Choose an area</option>
                {otherAreas.map((item) => (
                  <option key={item.key} value={item.key}>
                    {item.title}
                  </option>
                ))}
              </select>
              {crosses !== undefined && (
                <p className="studio-step-actions-crossing">
                  Crosses {crosses.from} → {crosses.to} · the two services need a contract for it.
                </p>
              )}
            </>
          )}
          <Button className="studio-step-actions-send" type="submit" disabled={ready === undefined || onSend === undefined}>
            Send to the Architect
          </Button>
        </form>
      )}
    </section>
  );
}
