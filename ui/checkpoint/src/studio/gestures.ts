// gestures.ts words the changes a user asks for directly on a step of a
// flow: add a step after it, rename it, delete it, move it to another area,
// give its area a service of its own, or ask the Architect about it; and the
// questions a user asks about a service or a relationship of the system's
// diagram. The Studio does not edit the design; it hands the Architect an
// instruction that names its target by key, and the Architect changes the
// design.

import type { StudioAreaItem, StudioFlowStepItem, StudioKeyContext, StudioSnapshotResult } from "../types";
import { stepName } from "./steps";

// GestureKind names what the user asks for.
export type GestureKind = NonNullable<StudioKeyContext["gesture"]>;

// StudioGesture is one instruction for the Architect: what is asked, about
// which target, and the words that say it. A step or an area is asked about
// within a flow; a service (a container of the system's diagram) or a
// relationship is asked about on the diagram, where the only gesture is a
// question.
export type StudioGesture =
  | {
      readonly flowKey: string;
      readonly targetKind: "step" | "area";
      // targetKey names the target. A step is named by the key of its flow,
      // a slash and its own key ("checkout/charge_card"), because the key of
      // a step is unique only inside its flow; an area is named by its key.
      readonly targetKey: string;
      readonly gesture: GestureKind;
      readonly text: string;
    }
  | {
      readonly targetKind: "container" | "relationship";
      // targetKey is the key of the container or relationship on the
      // diagram.
      readonly targetKey: string;
      readonly gesture: "ask_architect";
      readonly text: string;
    };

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

// stepTarget returns the key that names a step among all the flows.
export function stepTarget(flowKey: string, step: StudioFlowStepItem): string {
  return flowKey + "/" + step.key;
}

// theStep names a step in the words of an instruction: by its sentence in
// quotes, or by the key that names it among all the flows while it has no
// sentence yet.
function theStep(flowKey: string, step: StudioFlowStepItem): string {
  return step.summary !== "" ? "the step “" + stepName(step) + "”" : "the step " + stepTarget(flowKey, step);
}

// addStepAfter asks for a new step after the given one.
export function addStepAfter(flowKey: string, step: StudioFlowStepItem, what: string): StudioGesture {
  return {
    flowKey,
    targetKind: "step",
    targetKey: stepTarget(flowKey, step),
    gesture: "add_step",
    text: "After " + theStep(flowKey, step) + ", add a step: " + what,
  };
}

// renameStep asks for new wording of a step.
export function renameStep(flowKey: string, step: StudioFlowStepItem, wording: string): StudioGesture {
  return {
    flowKey,
    targetKind: "step",
    targetKey: stepTarget(flowKey, step),
    gesture: "rename",
    text: "Reword " + theStep(flowKey, step) + " as: " + wording,
  };
}

// deleteStep asks for a step to be removed.
export function deleteStep(flowKey: string, step: StudioFlowStepItem): StudioGesture {
  return {
    flowKey,
    targetKind: "step",
    targetKey: stepTarget(flowKey, step),
    gesture: "delete",
    text: "Delete " + theStep(flowKey, step) + ".",
  };
}

// moveStep asks for a step to move to another area, which the words name by
// its title and its key. Moving to an area of another service is a different
// request: it needs a contract between the two services.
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
    targetKey: stepTarget(flowKey, step),
    gesture: crosses === undefined ? "move_to_area" : "move_to_service",
    text:
      "Move " +
      theStep(flowKey, step) +
      " to the area “" +
      area.title +
      "” (" +
      area.key +
      ")" +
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

// askAboutDiagram sends the Architect the user's own question about a
// service or a relationship of the system's diagram, which the words name
// by what the sheet calls it.
export function askAboutDiagram(
  targetKind: "container" | "relationship",
  targetKey: string,
  name: string,
  question: string
): StudioGesture {
  return { targetKind, targetKey, gesture: "ask_architect", text: "About " + name + ": " + question };
}

// askAbout sends the Architect the user's own words about a step.
export function askAbout(flowKey: string, step: StudioFlowStepItem, question: string): StudioGesture {
  return { flowKey, targetKind: "step", targetKey: stepTarget(flowKey, step), gesture: "ask_architect", text: question };
}
