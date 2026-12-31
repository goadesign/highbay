// Body and Contracts link of a saved arrow's details. DiagramSelectionCard owns
// the frame: title, footer, placement, focus and Escape. This file shows only
// what the selected arrow declares, never what a sibling arrow between the same
// boxes does.
import React from "react";
import type { DesignPosition, WorkspaceAddress } from "../domain/journey";
import type { StudioPulsePool, StudioPulseStream } from "../types";
import {
  EXPOSURE_LABELS, boxContract, collectRelationshipFlowSteps, expandPoolJobs, expandStreamTopics,
  groupPulseActions, pulseActionLabels,
  type DiagramSnapshot, type PulseActionLink, type RelationshipPoolAction,
  type RelationshipSelectionRecord, type RelationshipStreamAction,
} from "./diagram-card-data";
import { Icon } from "./icon";
import { Badge } from "./primitives";
import { WorkspaceLink } from "./workspace-bar";

// arrowDetails returns the body and Contracts link of a saved arrow: its
// description, proposal changes, declared calls, events and jobs, and the trace
// steps that use it.
export function arrowDetails(
  itemKey: string,
  record: RelationshipSelectionRecord,
  proposalSummary: readonly string[],
  snapshot: DiagramSnapshot,
  address: (position: DesignPosition) => WorkspaceAddress,
  onNavigate: (address: WorkspaceAddress) => void,
): { readonly body: React.ReactNode; readonly links: React.ReactNode | undefined } {
  // Goa exposures match only by exact relationship_key.
  const relationshipMethods = snapshot.service_contracts.flatMap((item) =>
    item.methods.filter((method) => method.callers.some((caller) => caller.relationship_key === itemKey))
      .map((method) => ({ service: item, method })),
  );
  const { actions } = record;
  const matchedMethodNames = new Set(relationshipMethods.map(({ method }) => method.name));
  const declaredCalls = (actions?.calls ?? []).filter((op) => !matchedMethodNames.has(op));
  const eventGroups = actions === undefined ? [] : groupPulseActions(
    buildStreamLinks(actions.publishes, snapshot.pulse_streams),
    buildStreamLinks(actions.subscribes, snapshot.pulse_streams),
    pulseActionLabels("events", record.fromName),
  );
  const jobGroups = actions === undefined ? [] : groupPulseActions(
    buildPoolLinks(actions.dispatches, snapshot.pulse_pools),
    buildPoolLinks(actions.processes, snapshot.pulse_pools),
    pulseActionLabels("jobs", record.fromName),
  );

  const relationshipFlowSteps = collectRelationshipFlowSteps(snapshot, itemKey);

  // Open the one method, stream or pool this arrow uses, or the service whose
  // methods it calls. Otherwise name the box whose contract opens. Highbay
  // records events and jobs on the arrow's source, so only the source declares
  // them. A draft can use a stream or pool that it hasn't declared: that one
  // still counts as used, but Contracts can't open it.
  const source = boxContract(snapshot, record.fromKey, record.fromName);
  const target = boxContract(snapshot, record.toKey, record.toName);
  const pulseOnly = declaredCalls.length === 0 && (eventGroups.length > 0 || jobGroups.length > 0);
  const usedStreams = new Set([...actions?.publishes ?? [], ...actions?.subscribes ?? []].map((use) => use.stream));
  const usedPools = new Set([...actions?.dispatches ?? [], ...actions?.processes ?? []].map((use) => use.pool));
  const onlyResource = usedStreams.size + usedPools.size !== 1 ? undefined : [
    ...snapshot.pulse_streams.filter((stream) => usedStreams.has(stream.key)).map((stream) => `stream:${stream.key}`),
    ...snapshot.pulse_pools.filter((pool) => usedPools.has(pool.key)).map((pool) => `pool:${pool.key}`),
  ][0];
  const box = pulseOnly ? source : target ?? source;
  const contract: { label: string; serviceKey: string; exposure?: string } | undefined = relationshipMethods.length > 0
    ? {
      label: "Open in Contracts",
      serviceKey: relationshipMethods[0].service.service_key,
      exposure: relationshipMethods.length === 1 ? relationshipMethods[0].method.exposure_key : undefined,
    }
    : pulseOnly && onlyResource !== undefined
      ? { label: "Open in Contracts", serviceKey: onlyResource }
      : box === undefined ? undefined : { label: `${box.name} contract`, serviceKey: box.serviceKey };

  const links = contract === undefined ? undefined : (
    <WorkspaceLink
      address={address({ kind: "contracts", serviceKey: contract.serviceKey, exposure: contract.exposure })}
      onNavigate={onNavigate}
    >
      {contract.label} <Icon name="arrow" />
    </WorkspaceLink>
  );
  const body = (
    <>
      {record.description === undefined ? null : <p>{record.description}</p>}

      {proposalSummary.length > 0 ? (
        <div>
          <h4>In this proposal</h4>
          {proposalSummary.length === 1 ? <p>{proposalSummary[0]}</p> : (
            <ul>{proposalSummary.map((line) => <li key={line}>{line}</li>)}</ul>
          )}
        </div>
      ) : null}

      {relationshipMethods.length > 0 || declaredCalls.length > 0 ? (
        <div>
          <h4>Calls</h4>
          <ul>
            {relationshipMethods.map(({ service: target, method }) => (
              <li key={`${target.service_key}/${method.exposure_key}`}>
                <div className="diagram-card-row">
                  <WorkspaceLink
                    address={address({ kind: "contracts", serviceKey: target.service_key, exposure: method.exposure_key })}
                    onNavigate={onNavigate}
                  >
                    <code>{method.name}</code>
                  </WorkspaceLink>
                  <Badge>{EXPOSURE_LABELS[method.kind]}</Badge>
                </div>
                {method.description === undefined ? null : <p className="diagram-card-item-desc">{method.description}</p>}
              </li>
            ))}
            {declaredCalls.map((op) => (
              <li key={`call/${op}`}>
                <code>{op}</code>
              </li>
            ))}
          </ul>
        </div>
      ) : null}

      {eventGroups.length > 0 ? (
        <div>
          <h4>Events</h4>
          {eventGroups.map((group) => (
            <div className="diagram-card-group" key={group.label}>
              <p className="diagram-card-group-label">{group.label}</p>
              <ul>
                {group.items.map((event) => (
                  <li key={`${event.resourceKey}/${event.itemKey ?? "*"}`}>
                    {event.linkable ? (
                      <WorkspaceLink
                        address={address({ kind: "contracts", serviceKey: `stream:${event.resourceKey}`, exposure: event.itemKey })}
                        onNavigate={onNavigate}
                      >
                        <code>{event.itemKey === undefined ? event.resourceKey : `${event.resourceKey}/${event.itemKey}`}</code>
                      </WorkspaceLink>
                    ) : (
                      <code>{event.itemKey === undefined ? event.resourceKey : `${event.resourceKey}/${event.itemKey}`}</code>
                    )}
                  </li>
                ))}
              </ul>
            </div>
          ))}
        </div>
      ) : null}

      {jobGroups.length > 0 ? (
        <div>
          <h4>Jobs</h4>
          {jobGroups.map((group) => (
            <div className="diagram-card-group" key={group.label}>
              <p className="diagram-card-group-label">{group.label}</p>
              <ul>
                {group.items.map((job) => (
                  <li key={`${job.resourceKey}/${job.itemKey ?? "*"}`}>
                    {job.linkable ? (
                      <WorkspaceLink
                        address={address({ kind: "contracts", serviceKey: `pool:${job.resourceKey}`, exposure: job.itemKey })}
                        onNavigate={onNavigate}
                      >
                        <code>{job.itemKey === undefined ? job.resourceKey : `${job.resourceKey}/${job.itemKey}`}</code>
                      </WorkspaceLink>
                    ) : (
                      <code>{job.itemKey === undefined ? job.resourceKey : `${job.resourceKey}/${job.itemKey}`}</code>
                    )}
                  </li>
                ))}
              </ul>
            </div>
          ))}
        </div>
      ) : null}

      {relationshipFlowSteps.length > 0 ? (
        <div>
          <h4>Flow steps that use it</h4>
          <ul>
            {relationshipFlowSteps.map((entry) => (
              <li key={`${entry.flow.key}/${entry.stepKey ?? "flow"}`}>
                <div className="diagram-card-row">
                  <WorkspaceLink address={address({ kind: "overview", flowKey: entry.flow.key })} onNavigate={onNavigate}>
                    {entry.flow.title}
                  </WorkspaceLink>
                  {entry.flow.diagram_view_key === undefined ? null : (
                    <WorkspaceLink
                      address={address({ kind: "architecture", viewKey: entry.flow.diagram_view_key })}
                      onNavigate={onNavigate}
                    >
                      <span className="diagram-card-trace">Trace</span>
                    </WorkspaceLink>
                  )}
                </div>
                {entry.stepSummary === undefined ? null : (
                  <p className="diagram-card-item-desc">
                    {entry.stepNumber === undefined ? entry.stepSummary : `Step ${entry.stepNumber}. ${entry.stepSummary}`}
                  </p>
                )}
              </li>
            ))}
          </ul>
        </div>
      ) : null}
    </>
  );
  return { body, links };
}

// buildStreamLinks expands one arrow's Pulse stream actions into candidate
// links, marking only streams and topics present in the evaluated snapshot.
function buildStreamLinks(
  actions: readonly RelationshipStreamAction[],
  streams: readonly StudioPulseStream[],
): PulseActionLink[] {
  const out: PulseActionLink[] = [];
  for (const item of actions) {
    const evaluated = streams.find((stream) => stream.key === item.stream);
    const topics = expandStreamTopics(item, streams);
    if (topics.length === 0) {
      out.push({ resourceKey: item.stream, linkable: evaluated !== undefined });
      continue;
    }
    for (const topic of topics) {
      out.push({
        resourceKey: item.stream,
        itemKey: topic,
        linkable: evaluated !== undefined && Object.hasOwn(evaluated.topics, topic),
      });
    }
  }
  return out;
}

// buildPoolLinks expands one arrow's Pulse worker-pool actions into candidate
// links, marking only pools and job types present in the evaluated snapshot.
function buildPoolLinks(
  actions: readonly RelationshipPoolAction[],
  pools: readonly StudioPulsePool[],
): PulseActionLink[] {
  const out: PulseActionLink[] = [];
  for (const item of actions) {
    const evaluated = pools.find((pool) => pool.key === item.pool);
    const jobs = expandPoolJobs(item, pools);
    if (jobs.length === 0) {
      out.push({ resourceKey: item.pool, linkable: evaluated !== undefined });
      continue;
    }
    for (const jobType of jobs) {
      out.push({
        resourceKey: item.pool,
        itemKey: jobType,
        linkable: evaluated !== undefined && Object.hasOwn(evaluated.jobs, jobType),
      });
    }
  }
  return out;
}
