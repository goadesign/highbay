// studio-outlines.tsx renders, as text, what the Studio stage shows for the
// System (C4) and Design Doc views: the services of the design with what
// each one owns and exposes, and its design documents. These outlines are
// the keyboard and screen-reader reading of the design; the System (C4)
// view draws the diagram above the first.

import React from "react";
import type { StudioServiceContractItem, StudioSnapshotResult } from "../types";
import { Badge } from "../components/shadcn";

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
}

// SystemOutline lists the services of the design with how each is reached,
// the state it owns, and what it exposes and exchanges with the others.
export function SystemOutline({ studio, onOpen }: SystemOutlineProps) {
  if (studio.service_contracts.length === 0) {
    return (
      <p className="studio-empty">
        {studio.flows.length === 0
          ? "No service is designed yet. Services appear here once the first flow is drafted."
          : "The Architect is drafting the services from the flows. They appear here when the draft evaluates."}
      </p>
    );
  }
  return (
    <ul className="studio-services">
      {studio.service_contracts.map((contract) => (
        <ServiceOutline key={contract.service_key} contract={contract} onOpen={onOpen} />
      ))}
    </ul>
  );
}

// ServiceOutline renders one service: its title, transports, description and
// the counts of what its contract holds. With onOpen the title is a button
// that opens the service's contract.
function ServiceOutline({
  contract,
  onOpen,
}: {
  contract: StudioServiceContractItem;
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

// DesignDocOutline lists the design documents of the system: the index, one
// specification per service, and one record per decision. A service without
// its specification is listed as pending.
export function DesignDocOutline({ studio }: OutlineProps) {
  const docs = studio.design_docs;
  const pending = studio.service_contracts.filter((contract) => contract.doc_file === undefined);
  if (docs.files.length === 0 && pending.length === 0) {
    return (
      <p className="studio-empty">
        No design document is written yet. The Architect writes one per service once the services are drafted.
      </p>
    );
  }
  return (
    <ul className="studio-docs">
      {docs.files.map((file) => (
        <li key={file} className="studio-doc">
          <code>{file}</code>
        </li>
      ))}
      {pending.map((contract) => (
        <li key={contract.service_key} className="studio-doc" data-pending="true">
          <code>{"docs/design/" + contract.service_key + ".md"}</code>
          <Badge variant="outline">Being written</Badge>
        </li>
      ))}
    </ul>
  );
}
