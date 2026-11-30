// gestures.ts words the changes a user asks for directly on a step of a
// flow: add a step after it, rename it, delete it, move it to another area,
// give its area a service of its own, or ask the Architect about it. The
// Studio does not edit the design; it hands the Architect an instruction
// that names the step or area by key, and the Architect changes the design.

import type { StudioAreaItem, StudioFlowStepItem, StudioKeyContext, StudioSnapshotResult } from "../types";

// GestureKind names what the user asks for.
export type GestureKind = NonNullable<StudioKeyContext["gesture"]>;

// StudioGesture is one instruction for the Architect: what is asked, about
// which step or area of which flow, and the words that say it.
export interface StudioGesture {
  readonly flowKey: string;
  readonly targetKind: "step" | "area";
  readonly targetKey: string;
  readonly gesture: GestureKind;
  readonly text: string;
}

// Crossing names the two services a step would move between.
export interface Crossing {
  readonly from: string;
  readonly to: string;
}

// crossing returns the services a step leaves and joins when it moves to the
// area with the given key, or undefined when both areas belong to the same
// service. A step that changes service needs a contract between the two.
export function crossing(studio: StudioSnapshotResult, step: StudioFlowStepItem, areaKey: string): Crossing | undefined {
  const service = (key: string | undefined) => studio.areas.find((area) => area.key === key)?.container_key;
  const from = service(step.area_key);
  const to = service(areaKey);
  if (from === undefined || to === undefined || from === to) {
    return undefined;
  }
  const title = (key: string) =>
    studio.service_contracts.find((contract) => (contract.container_key ?? contract.service_key) === key)?.title ?? key;
  return { from: title(from), to: title(to) };
}

// addStepAfter asks for a new step after the given one.
export function addStepAfter(flowKey: string, step: StudioFlowStepItem, what: string): StudioGesture {
  return {
    flowKey,
    targetKind: "step",
    targetKey: step.key,
    gesture: "add_step",
    text: "After the step “" + step.summary + "”, add a step: " + what,
  };
}

// renameStep asks for new wording of a step.
export function renameStep(flowKey: string, step: StudioFlowStepItem, wording: string): StudioGesture {
  return {
    flowKey,
    targetKind: "step",
    targetKey: step.key,
    gesture: "rename",
    text: "Reword the step “" + step.summary + "” as: " + wording,
  };
}

// deleteStep asks for a step to be removed.
export function deleteStep(flowKey: string, step: StudioFlowStepItem): StudioGesture {
  return {
    flowKey,
    targetKind: "step",
    targetKey: step.key,
    gesture: "delete",
    text: "Delete the step “" + step.summary + "”.",
  };
}

// moveStep asks for a step to move to another area. Moving to an area of
// another service is a different request: it needs a contract between the
// two services.
export function moveStep(
  studio: StudioSnapshotResult,
  flowKey: string,
  step: StudioFlowStepItem,
  area: StudioAreaItem
): StudioGesture {
  const crosses = crossing(studio, step, area.key);
  return {
    flowKey,
    targetKind: "step",
    targetKey: step.key,
    gesture: crosses === undefined ? "move_to_area" : "move_to_service",
    text:
      "Move the step “" +
      step.summary +
      "” to the area “" +
      area.title +
      "”" +
      (crosses === undefined ? "." : ", which moves it from " + crosses.from + " to " + crosses.to + "."),
  };
}

// splitArea asks for an area to become a service of its own.
export function splitArea(flowKey: string, area: StudioAreaItem): StudioGesture {
  return {
    flowKey,
    targetKind: "area",
    targetKey: area.key,
    gesture: "split_area_to_service",
    text: "Give the area “" + area.title + "” a service of its own.",
  };
}

// askAbout sends the Architect the user's own words about a step.
export function askAbout(flowKey: string, step: StudioFlowStepItem, question: string): StudioGesture {
  return { flowKey, targetKind: "step", targetKey: step.key, gesture: "ask_architect", text: question };
}
