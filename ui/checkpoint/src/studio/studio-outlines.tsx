// studio-outlines.tsx renders what the Studio stage shows for each view as
// text: the flows of the design with their steps in order, its services with
// what each one owns and exposes, and its design documents. These outlines
// are the keyboard and screen-reader reading of the design. The Flows
// swimlanes and the System (C4) diagram are drawn beside them by later
// components; the outlines stay.

import React from "react";
import type {
  SkepticFindingItem,
  StudioDecisionItem,
  StudioFlowItem,
  StudioFlowStepItem,
  StudioServiceContractItem,
  StudioSnapshotResult,
} from "../types";
import { Badge } from "../components/shadcn";
import { decisionAnswer, openDecisions, unsettledReviewNotes } from "./studio-model";

// STEP_KIND_LABELS names the three kinds of step in plain words.
const STEP_KIND_LABELS: Readonly<Record<StudioFlowStepItem["kind"], string>> = {
  trigger: "Trigger",
  happens: "What happens",
  reaction: "Reaction",
};

// TRANSPORT_LABELS names the ways a service is reached.
const TRANSPORT_LABELS: Readonly<Record<string, string>> = {
  http: "HTTP",
  grpc: "gRPC",
  mcp: "MCP",
  sse: "SSE",
  pulse: "Pulse",
};

// FlowsOutlineProps gives the outline the snapshot to read.
export interface OutlineProps {
  studio: StudioSnapshotResult;
}

// FlowsOutline lists every flow of the design with its steps in the order
// they were declared, the area each step happens in, and the decisions that
// await the user on a step. Review notes that need a decision and point to
// none come first: they await the user like a decision does.
export function FlowsOutline({ studio }: OutlineProps) {
  const notes = unsettledReviewNotes(studio);
  if (studio.flows.length === 0 && notes.length === 0) {
    return (
      <p className="studio-empty">
        No flow is described yet. Tell the Architect what the system should do; the first flow appears here.
      </p>
    );
  }
  const areaTitles = new Map(studio.areas.map((area) => [area.key, area.title]));
  const open = new Set(openDecisions(studio).map((decision) => decision.key));
  return (
    <div className="studio-outline">
      {notes.length > 0 && (
        <section className="studio-review-notes" aria-label="Review notes that need your decision">
          {notes.map((note) => (
            <ReviewNoteLine key={note.id} note={note} />
          ))}
        </section>
      )}
      {studio.flows.map((flow) => (
        <FlowOutline key={flow.key} flow={flow} studio={studio} areaTitles={areaTitles} openDecisions={open} />
      ))}
    </div>
  );
}

// FlowOutline renders one flow as a heading and an ordered list of steps.
function FlowOutline({
  flow,
  studio,
  areaTitles,
  openDecisions: open,
}: {
  flow: StudioFlowItem;
  studio: StudioSnapshotResult;
  areaTitles: ReadonlyMap<string, string>;
  openDecisions: ReadonlySet<string>;
}) {
  // A decision is shown on the step it names. One that names no step, or a
  // step the flow no longer has, is shown under the flow.
  const stepKeys = new Set(flow.steps.map((step) => step.key));
  const decisionsByStep = new Map<string, StudioDecisionItem[]>();
  for (const decision of flow.decisions) {
    const place = decision.step_key !== undefined && stepKeys.has(decision.step_key) ? decision.step_key : "";
    const list = decisionsByStep.get(place) ?? [];
    list.push(decision);
    decisionsByStep.set(place, list);
  }
  return (
    <section className="studio-flow" aria-labelledby={"studio-flow-" + flow.key}>
      <h3 id={"studio-flow-" + flow.key} className="studio-flow-title">
        {flow.title}
        {!flow.complete && <Badge variant="outline">Incomplete</Badge>}
      </h3>
      {flow.description !== undefined && <p className="studio-flow-description">{flow.description}</p>}
      <ol className="studio-steps">
        {flow.steps.map((step) => (
          <li key={step.key} className="studio-step" data-kind={step.kind} data-step-key={step.key}>
            <div className="studio-step-head">
              <span className="studio-step-kind">{STEP_KIND_LABELS[step.kind]}</span>
              {step.area_key !== undefined && (
                <span className="studio-step-area">{areaTitles.get(step.area_key) ?? step.area_key}</span>
              )}
              {step.branch_label !== undefined && <Badge variant="outline">Branch: {step.branch_label}</Badge>}
              {step.by_agent !== undefined && <Badge variant="accent">Agent: {step.by_agent}</Badge>}
              {step.requires_confirmation && <Badge variant="outline">Waits for a person's approval</Badge>}
              {step.is_outcome && <Badge variant="success">Outcome</Badge>}
            </div>
            <p className="studio-step-summary">{step.summary}</p>
            {step.sees !== undefined && <p className="studio-step-detail">Sees: {step.sees}</p>}
            {(decisionsByStep.get(step.key) ?? []).map((decision) => (
              <DecisionLine
                key={decision.key}
                decision={decision}
                open={open.has(decision.key)}
                answer={decisionAnswer(studio, decision.key)}
              />
            ))}
          </li>
        ))}
      </ol>
      {(decisionsByStep.get("") ?? []).map((decision) => (
        <DecisionLine
          key={decision.key}
          decision={decision}
          open={open.has(decision.key)}
          answer={decisionAnswer(studio, decision.key)}
        />
      ))}
    </section>
  );
}

// DecisionLine shows one decision of a flow: the question, and either that
// it awaits the user or the answer the user confirmed.
function DecisionLine({ decision, open, answer }: { decision: StudioDecisionItem; open: boolean; answer?: string }) {
  return (
    <div className="studio-decision" data-decision-key={decision.key} data-open={open ? "true" : "false"}>
      <Badge variant={open ? "warning" : "success"}>{open ? "Decision needed" : "Decided"}</Badge>
      <span className="studio-decision-prompt">{decision.prompt}</span>
      {answer !== undefined && <span className="studio-decision-answer">{answer}</span>}
    </div>
  );
}

// ReviewNoteLine shows one review note that awaits the user's decision: what
// the reviewer found and why it matters.
function ReviewNoteLine({ note }: { note: SkepticFindingItem }) {
  return (
    <div className="studio-decision" data-review-note={note.id} data-open="true">
      <Badge variant="warning">Review note needs your decision</Badge>
      <span className="studio-decision-prompt">{note.title}</span>
      <span className="studio-decision-detail">{note.skeptic_view}</span>
    </div>
  );
}

// SystemOutline lists the services of the design with how each is reached,
// the state it owns, and what it exposes and exchanges with the others.
export function SystemOutline({ studio }: OutlineProps) {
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
        <ServiceOutline key={contract.service_key} contract={contract} />
      ))}
    </ul>
  );
}

// ServiceOutline renders one service: its title, transports, description and
// the counts of what its contract holds.
function ServiceOutline({ contract }: { contract: StudioServiceContractItem }) {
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
        <h3 className="studio-service-title">{contract.title}</h3>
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
