// studio-outlines.tsx renders, as text, the services of the design with what
// each one owns and exposes. It is the keyboard and screen-reader reading of
// the system's diagram, which the System (C4) view draws above it.

import React from "react";
import type { StudioServiceContractItem, StudioSnapshotResult } from "../types";
import { Badge } from "../components/shadcn";
import { MARK_TONES, MARK_WORDS, diagramMarkOf, markOf, removedFromSystem } from "./change-marks";
import { RemovedLine } from "./removed-line";

// TRANSPORT_LABELS names the ways a service is reached.
const TRANSPORT_LABELS: Readonly<Record<string, string>> = {
  http: "HTTP",
  grpc: "gRPC",
  mcp: "MCP",
  sse: "SSE",
  pulse: "Pulse",
};

// OutlineProps gives an outline the snapshot to read.
export interface OutlineProps {
  studio: StudioSnapshotResult;
}

// SystemOutlineProps adds what opening a service of the list does.
export interface SystemOutlineProps extends OutlineProps {
  // onOpen makes the title of each service a button. It receives the key of
  // the service on the diagram and the button, to give the keyboard back to
  // when what it opened closes.
  onOpen?: (key: string, opener: HTMLElement) => void;
  // removed tells whether the outline lists what the change removed from
  // the system; a view that lists it itself turns it off.
  removed?: boolean;
}

// SystemOutline lists the services of the design with how each is reached,
// the state it owns, and what it exposes and exchanges with the others.
export function SystemOutline({ studio, onOpen, removed = true }: SystemOutlineProps) {
  const lost = removed ? <RemovedLine items={removedFromSystem(studio)} /> : null;
  if (studio.service_contracts.length === 0) {
    return (
      <>
        <p className="studio-empty">
          {studio.flows.length === 0
            ? "No service is designed yet. Services appear here once the first flow is drafted."
            : "The Architect is drafting the services from the flows. They appear here when the draft evaluates."}
        </p>
        {lost}
      </>
    );
  }
  return (
    <>
      <ul className="studio-services">
        {studio.service_contracts.map((contract) => (
          <ServiceOutline
            key={contract.service_key}
            contract={contract}
            mark={markOf(studio, "service", contract.service_key) ?? diagramMarkOf(studio, contract.container_key ?? contract.service_key)}
            onOpen={onOpen}
          />
        ))}
      </ul>
      {lost}
    </>
  );
}

// ServiceOutline renders one service: its title, transports, description and
// the counts of what its contract holds. With onOpen the title is a button
// that opens the service's contract.
function ServiceOutline({
  contract,
  mark,
  onOpen,
}: {
  contract: StudioServiceContractItem;
  // mark is what the change on screen does to the service, if anything.
  mark: ReturnType<typeof markOf>;
  onOpen?: (key: string, opener: HTMLElement) => void;
}) {
  const facts: string[] = [];
  count(facts, contract.methods.length, "method", "methods");
  count(facts, contract.agents.length, "agent", "agents");
  count(facts, contract.agent_tools.length, "agent tool", "agent tools");
  count(facts, contract.publishes.length, "event published", "events published");
  count(facts, contract.subscribes.length, "event consumed", "events consumed");
  count(facts, contract.dispatches.length, "job handed over", "jobs handed over");
  count(facts, contract.processes.length, "job run", "jobs run");
  count(facts, contract.clients.length, "client used", "clients used");
  return (
    <li className="studio-service" data-service-key={contract.service_key}>
      <div className="studio-service-head">
        <h3 className="studio-service-title">
          {onOpen === undefined ? (
            contract.title
          ) : (
            <button
              type="button"
              className="studio-service-open"
              onClick={(event) => onOpen(contract.container_key ?? contract.service_key, event.currentTarget)}
            >
              {contract.title}
            </button>
          )}
        </h3>
        {contract.transports.map((transport) => (
          <Badge key={transport} variant="outline">
            {TRANSPORT_LABELS[transport] ?? transport}
          </Badge>
        ))}
        {contract.doc_file === undefined && <Badge variant="outline">Specification pending</Badge>}
        {mark !== undefined && (
          <Badge variant={MARK_TONES[mark]} data-mark="change" title="What this change does to the service.">
            {MARK_WORDS[mark]}
          </Badge>
        )}
      </div>
      {contract.description !== undefined && <p className="studio-service-description">{contract.description}</p>}
      {contract.owned_state.length > 0 && (
        <p className="studio-service-detail">Owns: {contract.owned_state.join(", ")}</p>
      )}
      {facts.length > 0 && <p className="studio-service-detail">{facts.join(" · ")}</p>}
    </li>
  );
}

// count adds "<n> <noun>" to facts when n is not zero.
function count(facts: string[], n: number, singular: string, plural: string): void {
  if (n > 0) {
    facts.push(n + " " + (n === 1 ? singular : plural));
  }
}
