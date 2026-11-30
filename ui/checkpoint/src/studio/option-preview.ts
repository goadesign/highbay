// option-preview.ts turns the changes an option of a decision makes to the
// structure of the system into what the system's diagram draws to preview
// them: the services and calls the option adds, drawn as proposals, and the
// services and calls it changes or removes, marked. A change the diagram
// cannot show (an event stream, a person's approval on a step) is listed
// apart, for the words that say it. Nothing here draws.

import type { StudioProposedDeltaItem, StudioSnapshotResult } from "../types";
import type { DiffMark, ProposedElement, ProposedRelationship } from "../vendor/model-viewer/model-viewer.js";
import { indexModel } from "./system-model";

// OptionPreview is what the diagram draws for the changes of one option.
export interface OptionPreview {
  // proposed holds the elements and relationships the option adds.
  readonly proposed: { elements: ProposedElement[]; relationships: ProposedRelationship[] };
  // diffMarks marks the elements and relationships the option changes or
  // removes, by key.
  readonly diffMarks: Record<string, DiffMark>;
  // unshown lists the changes the diagram cannot show.
  readonly unshown: StudioProposedDeltaItem[];
}

// CONTAINER_KINDS names the kinds of service an option may add.
const CONTAINER_KINDS: Readonly<Record<NonNullable<StudioProposedDeltaItem["container_kind"]>, string>> = {
  service: "Service",
  agent: "Agent",
  mcp: "MCP server",
  store: "Store",
  external: "External system",
};

// TRANSPORTS names the ways a proposed call is carried.
const TRANSPORTS: Readonly<Record<NonNullable<StudioProposedDeltaItem["transport"]>, string>> = {
  grpc: "gRPC",
  http: "HTTP",
  mcp: "MCP",
};

// optionPreview maps the changes of an option onto the model of the
// snapshot. An element is named by its key in the model; a call by the keys
// of its caller and callee. A change that names something the model does not
// have, and that the option does not add, cannot be drawn and is unshown.
export function optionPreview(studio: StudioSnapshotResult, deltas: readonly StudioProposedDeltaItem[]): OptionPreview {
  const index = indexModel(studio.model_json);
  const elements: ProposedElement[] = [];
  const relationships: ProposedRelationship[] = [];
  const diffMarks: Record<string, DiffMark> = {};
  const unshown: StudioProposedDeltaItem[] = [];
  // A new service goes into the system that holds the services of the design.
  const firstService = studio.service_contracts[0];
  const system =
    firstService === undefined ? undefined : index.element(firstService.container_key ?? firstService.service_key)?.parent;
  const added = new Set(deltas.filter((delta) => delta.op === "adds_container").map((delta) => delta.target));
  const exists = (key: string | undefined) => key !== undefined && (index.element(key) !== undefined || added.has(key));
  // mark marks an element of the model, and reports whether there was one.
  const mark = (key: string | undefined, how: DiffMark) => {
    if (key === undefined || index.element(key) === undefined) {
      return false;
    }
    diffMarks[key] = how;
    return true;
  };
  for (const delta of deltas) {
    switch (delta.op) {
      case "adds_container":
        if (index.element(delta.target) !== undefined) {
          unshown.push(delta);
          break;
        }
        elements.push({
          key: delta.target,
          name: delta.target,
          kind: delta.container_kind === undefined ? "Container" : CONTAINER_KINDS[delta.container_kind],
          description: delta.summary,
          parentKey: delta.container_kind === "external" ? undefined : system,
        });
        break;
      case "changes_container":
      case "removes_container":
        if (!mark(delta.target, delta.op === "changes_container" ? "changed" : "removed")) {
          unshown.push(delta);
        }
        break;
      case "adds_call":
        if (!exists(delta.target) || !exists(delta.detail) || delta.detail === undefined) {
          unshown.push(delta);
          break;
        }
        relationships.push({
          key: ["proposed", delta.target, delta.detail, delta.operation ?? String(relationships.length)].join("/"),
          sourceKey: delta.target,
          destinationKey: delta.detail,
          description: delta.operation ?? delta.summary,
          technology: delta.transport === undefined ? undefined : TRANSPORTS[delta.transport],
        });
        break;
      case "changes_call":
      case "removes_call": {
        const calls = delta.detail === undefined ? [] : index.between(delta.target, delta.detail);
        if (calls.length === 0) {
          unshown.push(delta);
        }
        for (const call of calls) {
          diffMarks[call.key] = delta.op === "changes_call" ? "changed" : "removed";
        }
        break;
      }
      case "moves_area": {
        // The area leaves its service for another: both services change.
        const from = studio.areas.find((area) => area.key === delta.target)?.container_key;
        const shown = [mark(from, "changed"), mark(delta.detail, "changed")];
        if (!shown.includes(true)) {
          unshown.push(delta);
        }
        break;
      }
      case "adds_stream":
      case "adds_confirmation":
        unshown.push(delta);
        break;
    }
  }
  return { proposed: { elements, relationships }, diffMarks, unshown };
}
