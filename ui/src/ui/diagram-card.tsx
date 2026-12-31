// DDD collision-avoiding floating diagram selection card (desktop >900px) and
// mobile shelf + bottom sheet (<=900px) for services, relationships, streams,
// pools, outside systems, and people.
import React, { useEffect, useRef, useState } from "react";
import type { DesignPosition, WorkspaceAddress } from "../domain/journey";
import type {
  StudioClientPackage, StudioMethod, StudioPulsePool, StudioPulseStream, StudioServiceContract,
} from "../types";
import {
  DIFF_MARK_META, collectElementFlows, collectPersonStartedFlows, collectRelationshipFlowSteps,
  collectServiceCallers, keepSelectionVisibleAboveSheet, summarizeProposalChanges,
  type DiagramSnapshot, type DiffMarkKind, type SelectionRecord,
} from "./diagram-card-data";
import { isBehindDialog } from "./dialog";
import { Icon } from "./icon";
import { usePresence } from "./motion";
import { Badge, Button, LinkButton } from "./primitives";
import { useNarrowViewport } from "./stage";
import { WorkspaceLink } from "./workspace-bar";

export { DIFF_MARK_META, isRecord, placeDiagramCard, selectionRecord, splitTags, type DiagramSnapshot, type DiffMarkKind } from "./diagram-card-data";

const EXPOSURE_LABELS: Record<StudioMethod["kind"], string> = {
  http: "HTTP",
  http_sse: "HTTP SSE",
  http_websocket: "WebSocket",
  grpc: "gRPC",
  grpc_stream: "gRPC stream",
  mcp_tool: "MCP tool",
  mcp_resource: "MCP resource",
};

const CLIENT_KIND_LABELS: Record<StudioClientPackage["kind"], string> = {
  grpc: "gRPC",
  http: "HTTP",
  mcp: "MCP",
  pulse_stream: "Event stream",
  pulse_pool: "Job pool",
  external: "External",
};

// DiagramSelectionCard renders rich DDD-aligned details for any selected element
// or relationship on desktop (floating 4-corner card) and mobile (shelf + sheet).
export function DiagramSelectionCard({
  open = true, slotRef, floating, itemKey, record, service, stream, pool, diffMark, snapshot, stageRef, showSource, address,
  onNavigate, onAskSelection, focusSelection, onMobileSheetChange, onClear,
}: {
  open?: boolean;
  slotRef?: React.RefObject<HTMLDivElement | null>;
  floating: boolean;
  itemKey: string;
  record: SelectionRecord | undefined;
  service: StudioServiceContract | undefined;
  stream: StudioPulseStream | undefined;
  pool: StudioPulsePool | undefined;
  diffMark: DiffMarkKind | undefined;
  snapshot: DiagramSnapshot;
  stageRef: React.RefObject<HTMLDivElement | null>;
  showSource?: boolean;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  onAskSelection?: (subject: string) => void;
  focusSelection?: { token: number; onReturnFocus?: () => boolean };
  onMobileSheetChange?: (open: boolean) => void;
  onClear: () => void;
}) {
  const narrow = useNarrowViewport();
  const [mobileExpanded, setMobileExpanded] = useState(false);
  const panelRef = useRef<HTMLElement | null>(null);
  const showButtonRef = useRef<HTMLButtonElement | null>(null);
  const openedFromShelfRef = useRef(false);
  const lastFocusedTokenRef = useRef(0);

  useEffect(() => {
    setMobileExpanded(false);
    openedFromShelfRef.current = false;
    onMobileSheetChange?.(false);
  }, [itemKey]);

  useEffect(() => {
    onMobileSheetChange?.(open && narrow && mobileExpanded);
    return () => onMobileSheetChange?.(false);
  }, [open, narrow, mobileExpanded, onMobileSheetChange]);

  const showPanel = !narrow || mobileExpanded;
  const showShelf = narrow && !mobileExpanded;
  const panelPresence = usePresence(showPanel, panelRef);

  // Move keyboard focus onto the newly selected result after cross-scope or
  // toolbar service lookup so focus never drops to document.body on view mount.
  useEffect(() => {
    const token = focusSelection?.token ?? 0;
    if (!open || token <= 0 || token === lastFocusedTokenRef.current) return;
    lastFocusedTokenRef.current = token;
    const frame = window.requestAnimationFrame(() => {
      if (narrow) {
        showButtonRef.current?.focus({ preventScroll: true });
        showButtonRef.current?.scrollIntoView({ block: "nearest" });
      } else {
        panelRef.current?.focus({ preventScroll: true });
      }
    });
    return () => window.cancelAnimationFrame(frame);
  }, [open, focusSelection?.token, itemKey, narrow]);

  // On mobile viewports, scroll the selected node into the visible band above
  // the open bottom sheet so long descriptions never obscure the chosen node.
  useEffect(() => {
    if (!open || !narrow || !mobileExpanded) return;
    const align = () => keepSelectionVisibleAboveSheet(stageRef.current, panelRef.current);
    const frame = window.requestAnimationFrame(() => {
      align();
      window.requestAnimationFrame(align);
    });
    window.addEventListener("resize", align);
    return () => {
      window.cancelAnimationFrame(frame);
      window.removeEventListener("resize", align);
    };
  }, [open, narrow, mobileExpanded, itemKey, stageRef]);

  const dismiss = () => {
    if (narrow && openedFromShelfRef.current) {
      openedFromShelfRef.current = false;
      setMobileExpanded(false);
      onMobileSheetChange?.(false);
      window.requestAnimationFrame(() => showButtonRef.current?.focus({ preventScroll: true }));
      return;
    }
    onClear();
    if (!focusSelection?.onReturnFocus?.()) {
      window.requestAnimationFrame(() => {
        const viewerEl = stageRef.current?.querySelector<HTMLElement>(".mdl-viewer");
        viewerEl?.focus({ preventScroll: true });
      });
    }
  };

  const dismissRef = useRef(dismiss);
  dismissRef.current = dismiss;

  useEffect(() => {
    if (!open) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.key !== "Escape" || isBehindDialog(stageRef.current)) return;
      event.preventDefault();
      dismissRef.current();
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [open]);

  const details = record?.origin === "proposed"
    ? proposedDetails(record, snapshot, address, onNavigate)
    : savedDetails({ itemKey, record, service, stream, pool, snapshot, showSource, address, onNavigate });
  const { kindLabel, titleText, displayLabel, metaLine } = details;
  const diffMeta = diffMark === undefined ? undefined : DIFF_MARK_META.find((item) => item.mark === diffMark);
  const hasFooter = details.links !== undefined || onAskSelection !== undefined;

  return (
    <div
      ref={slotRef}
      className="diagram-card"
      data-state={open ? "open" : "closing"}
      inert={!open}
      data-diagram-card-presentation={floating ? "architecture" : "inline"}
      data-diagram-card-floating={floating ? "true" : undefined}
    >
      {showShelf ? (
        <div className="diagram-card-shelf">
          <span className="diagram-card-selection">Selected {displayLabel}</span>
          <Button
            ref={showButtonRef}
            variant="secondary"
            aria-expanded={mobileExpanded}
            onClick={() => {
              openedFromShelfRef.current = true;
              onMobileSheetChange?.(true);
              setMobileExpanded(true);
              window.requestAnimationFrame(() => panelRef.current?.focus({ preventScroll: true }));
            }}
          >
            Show details
          </Button>
        </div>
      ) : null}
      {panelPresence.mounted ? (
        <section
          ref={panelRef}
          className="diagram-card-panel"
          data-state={open ? panelPresence.state : "closing"}
          inert={!open || !showPanel}
          aria-label="Selected diagram item"
          tabIndex={-1}
        >
          <header className="diagram-card-head">
            <div className="diagram-card-heading">
              <div className="diagram-card-tags">
                <span>{kindLabel}</span>
                {diffMeta === undefined ? null : <Badge variant={diffMeta.variant}>{diffMeta.label}</Badge>}
              </div>
              <h3>
                {details.titleIsKey ? <code>{titleText}</code> : titleText}
              </h3>
              {metaLine === undefined ? null : <p className="diagram-card-meta">{metaLine}</p>}
            </div>
            <div className="diagram-card-close">
              <Button variant="ghost" aria-label="Close diagram details" title="Close" onClick={dismiss}>
                <Icon name="close" />
              </Button>
            </div>
          </header>
          <div className="diagram-card-content">
            {details.body}

            {hasFooter ? (
              <footer>
                {details.links}
                {onAskSelection === undefined ? null : (
                  <LinkButton variant="text" onClick={() => onAskSelection(`${kindLabel}: ${displayLabel}`)}>
                    Ask Architect
                  </LinkButton>
                )}
              </footer>
            ) : null}
          </div>
        </section>
      ) : null}
    </div>
  );
}

// CardDetails is what the card frame shows for one selected item.
interface CardDetails {
  readonly kindLabel: string;
  readonly titleText: string;
  // titleIsKey sets the title in code style, for a saved item named by its key.
  readonly titleIsKey: boolean;
  readonly displayLabel: string;
  readonly metaLine: string | undefined;
  readonly body: React.ReactNode;
  readonly links: React.ReactNode | undefined;
}

// proposedDetails describes an item that only the previewed option adds, using
// the option's own facts. An arrow links to the Contracts page of a service it
// touches when the Model box at that end is the service's own.
function proposedDetails(
  record: SelectionRecord,
  snapshot: DiagramSnapshot,
  address: (position: DesignPosition) => WorkspaceAddress,
  onNavigate: (address: WorkspaceAddress) => void,
): CardDetails {
  const title = record.fromName !== undefined && record.toName !== undefined
    ? `${record.fromName} → ${record.toName}` : record.name ?? record.kind;
  const contractAt = (key: string | undefined, name: string | undefined) => {
    const service = key === undefined ? undefined : snapshot.service_contracts.find((item) => item.container_key === key);
    return service === undefined ? undefined : { serviceKey: service.service_key, name: name ?? service.service_key };
  };
  const linked = contractAt(record.toKey, record.toName) ?? contractAt(record.fromKey, record.fromName);
  return {
    kindLabel: record.kind, titleText: title, titleIsKey: false, displayLabel: title, metaLine: record.technology,
    body: record.description === undefined ? null : <p>{record.description}</p>,
    links: linked === undefined ? undefined : (
      <WorkspaceLink address={address({ kind: "contracts", serviceKey: linked.serviceKey })} onNavigate={onNavigate}>
        {linked.name} contract <Icon name="arrow" />
      </WorkspaceLink>
    ),
  };
}

// savedDetails describes an item the design already holds, with the saved
// contracts, calls, events, jobs and flows that belong to it.
function savedDetails({ itemKey, record, service, stream, pool, snapshot, showSource, address, onNavigate }: {
  itemKey: string;
  record: SelectionRecord | undefined;
  service: StudioServiceContract | undefined;
  stream: StudioPulseStream | undefined;
  pool: StudioPulsePool | undefined;
  snapshot: DiagramSnapshot;
  showSource?: boolean;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
}): CardDetails {
  const isRelationship = record?.kind === "Relationship";
  const isPerson = record?.kind === "Person";
  const isOutside = record?.kind === "Outside system" || record?.kind === "Data store";
  const titleText = record?.fromName !== undefined && record.toName !== undefined
    ? `${record.fromName} → ${record.toName}`
    : service?.service_key ?? stream?.key ?? pool?.key ?? record?.name ?? record?.description ?? itemKey;
  const displayLabel = record?.fromName !== undefined && record.toName !== undefined
    ? `${record.fromName} → ${record.toName}`
    : service?.title || titleText;
  const kindLabel = service !== undefined ? "Service"
    : stream !== undefined ? "Event stream"
      : pool !== undefined ? "Job pool"
        : record?.kind ?? "Item";
  const metaLine = service !== undefined
    ? [
      service.title !== "" && service.title.toLowerCase() !== service.service_key.toLowerCase() ? service.title : undefined,
      record?.technology ?? (service.transports.length > 0 ? service.transports.map((item) => item.toUpperCase()).join(" · ") : undefined),
    ].filter(Boolean).join(" · ") || undefined
    : stream !== undefined
      ? (stream.unbounded ? "Unbounded stream" : `Max ${stream.max_len.toLocaleString()} events`)
      : pool !== undefined
        ? `Max ${pool.max_queued_jobs.toLocaleString()} queued jobs`
        : record?.technology;
  const description = service?.description ?? stream?.description ?? pool?.description ??
    (record?.name === undefined && !isRelationship ? undefined : record?.description);

  const findService = (key: string | undefined): StudioServiceContract | undefined => key === undefined ? undefined :
    snapshot.service_contracts.find((item) => item.container_key === key || item.service_key === key);
  const findStream = (key: string | undefined): StudioPulseStream | undefined => key === undefined ? undefined :
    snapshot.pulse_streams?.find((item) => item.key === key);
  const findPool = (key: string | undefined): StudioPulsePool | undefined => key === undefined ? undefined :
    snapshot.pulse_pools?.find((item) => item.key === key);

  const proposalSummary = snapshot.subject_kind === "proposal"
    ? summarizeProposalChanges(snapshot.changes ?? [], itemKey, service)
    : [];

  // Service incoming callers (from service.methods[].callers + model incoming links).
  const serviceCallers = service === undefined ? [] : collectServiceCallers(service, record?.incoming ?? [], snapshot.service_contracts);

  // Service outgoing clients + unmodeled outgoing links, excluding Pulse
  // streams and pools already shown under Events/Jobs with their typed verbs.
  const serviceClients = service === undefined ? [] : service.clients.filter((client) => {
    if (client.kind === "pulse_stream" && (
      service.publishes.some((event) => event.stream_key === client.target_key) ||
      service.subscribes.some((event) => event.stream_key === client.target_key)
    )) return false;
    if (client.kind === "pulse_pool" && (
      service.dispatches.some((job) => job.pool_key === client.target_key) ||
      service.processes.some((job) => job.pool_key === client.target_key)
    )) return false;
    return true;
  });
  const extraOutgoing = service === undefined ? [] : (record?.outgoing ?? []).filter((rel) =>
    !serviceClients.some((client) => client.target_key === rel.peerKey) &&
    !service.publishes.some((event) => event.stream_key === rel.peerKey) &&
    !service.subscribes.some((event) => event.stream_key === rel.peerKey) &&
    !service.dispatches.some((job) => job.pool_key === rel.peerKey) &&
    !service.processes.some((job) => job.pool_key === rel.peerKey),
  );

  // Service events & jobs.
  const serviceEvents = service === undefined ? [] : [
    ...service.publishes.map((event) => ({ ...event, action: "Publishes" })),
    ...service.subscribes.map((event) => ({ ...event, action: "Subscribes to" })),
  ];
  const serviceJobs = service === undefined ? [] : [
    ...service.dispatches.map((job) => ({ ...job, action: "Dispatches" })),
    ...service.processes.map((job) => ({ ...job, action: "Processes" })),
  ];

  // Relationship details: called RPC methods, outgoing client operations, stream/pool events, and flow steps.
  const relationshipMethods = !isRelationship ? [] : snapshot.service_contracts.flatMap((item) =>
    item.methods.filter((method) => method.callers.some((caller) => caller.relationship_key === itemKey))
      .map((method) => ({ service: item, method })),
  );
  const relSourceService = isRelationship ? findService(record?.fromKey) : undefined;
  const relTargetService = isRelationship ? findService(record?.toKey) : undefined;
  const relTargetStream = isRelationship ? findStream(record?.toKey) : undefined;
  const relTargetPool = isRelationship ? findPool(record?.toKey) : undefined;
  const relSourceStream = isRelationship ? findStream(record?.fromKey) : undefined;
  const relSourcePool = isRelationship ? findPool(record?.fromKey) : undefined;
  const relationshipStreamEvents = !isRelationship ? [] : [
    ...(relSourceService !== undefined && relTargetStream !== undefined
      ? relSourceService.publishes.filter((event) => event.stream_key === relTargetStream.key)
        .map((event) => ({ action: "Publishes", streamKey: relTargetStream.key, topic: event.topic }))
      : []),
    ...(relSourceService !== undefined && relTargetStream !== undefined
      ? relSourceService.subscribes.filter((event) => event.stream_key === relTargetStream.key)
        .map((event) => ({ action: "Subscribes to", streamKey: relTargetStream.key, topic: event.topic }))
      : []),
    ...(relTargetService !== undefined && relSourceStream !== undefined
      ? relTargetService.subscribes.filter((event) => event.stream_key === relSourceStream.key)
        .map((event) => ({ action: "Subscribes to", streamKey: relSourceStream.key, topic: event.topic }))
      : []),
  ];
  const relationshipPoolJobs = !isRelationship ? [] : [
    ...(relSourceService !== undefined && relTargetPool !== undefined
      ? relSourceService.dispatches.filter((job) => job.pool_key === relTargetPool.key)
        .map((job) => ({ action: "Dispatches", poolKey: relTargetPool.key, jobType: job.job_type }))
      : []),
    ...(relSourceService !== undefined && relTargetPool !== undefined
      ? relSourceService.processes.filter((job) => job.pool_key === relTargetPool.key)
        .map((job) => ({ action: "Processes", poolKey: relTargetPool.key, jobType: job.job_type }))
      : []),
    ...(relTargetService !== undefined && relSourcePool !== undefined
      ? relTargetService.processes.filter((job) => job.pool_key === relSourcePool.key)
        .map((job) => ({ action: "Processes", poolKey: relSourcePool.key, jobType: job.job_type }))
      : []),
  ];
  const relationshipClients = !isRelationship || relSourceService === undefined ? [] :
    relSourceService.clients.filter((client) => {
      const matchesTarget = client.target_key === record?.toKey ||
        (relTargetService !== undefined && client.target_key === relTargetService.service_key);
      if (!matchesTarget) return false;
      if (client.kind === "pulse_stream" && relationshipStreamEvents.length > 0) return false;
      if (client.kind === "pulse_pool" && relationshipPoolJobs.length > 0) return false;
      return true;
    });
  const relationshipFlowSteps = !isRelationship ? [] : collectRelationshipFlowSteps(
    snapshot, itemKey, record?.fromKey, relSourceService, relTargetService, relTargetStream, relTargetPool,
  );

  // Stream & pool participants.
  const streamPublishers = stream === undefined ? [] : snapshot.service_contracts.filter((item) =>
    item.publishes.some((event) => event.stream_key === stream.key),
  );
  const streamSubscribers = stream === undefined ? [] : snapshot.service_contracts.filter((item) =>
    item.subscribes.some((event) => event.stream_key === stream.key),
  );
  const poolDispatchers = pool === undefined ? [] : snapshot.service_contracts.filter((item) =>
    item.dispatches.some((job) => job.pool_key === pool.key),
  );
  const poolWorkers = pool === undefined ? [] : snapshot.service_contracts.filter((item) =>
    item.processes.some((job) => job.pool_key === pool.key),
  );

  // Outside system / Data store usage.
  const outsideClientCallers = !isOutside ? [] : snapshot.service_contracts.flatMap((item) =>
    item.clients.filter((client) => client.target_key === itemKey).map((client) => ({ service: item, client })),
  );
  const outsideIncoming = !isOutside ? [] : (record?.incoming ?? []).filter((rel) =>
    !outsideClientCallers.some(({ service: caller }) => caller.container_key === rel.peerKey || caller.service_key === rel.peerKey),
  );

  // Flows touching services, people, outside systems, streams, or pools.
  const personStartedFlows = isPerson ? collectPersonStartedFlows(snapshot, itemKey) : [];
  const relatedFlows = isRelationship ? [] : collectElementFlows(snapshot, itemKey, service, stream, pool, isPerson);

  const docPath = service === undefined ? undefined : snapshot.design_docs?.service_docs[service.service_key] ?? service.doc_file;
  const contractsAddress: WorkspaceAddress | undefined = service !== undefined
    ? address({ kind: "contracts", serviceKey: service.service_key })
    : stream !== undefined
      ? address({ kind: "contracts", serviceKey: `stream:${stream.key}` })
      : pool !== undefined
        ? address({ kind: "contracts", serviceKey: `pool:${pool.key}` })
        : isRelationship
          ? relationshipMethods.length === 1
            ? address({
              kind: "contracts",
              serviceKey: relationshipMethods[0].service.service_key,
              exposure: relationshipMethods[0].method.exposure_key,
            })
            : relTargetService !== undefined
              ? address({ kind: "contracts", serviceKey: relTargetService.service_key })
              : relTargetStream !== undefined
                ? address({ kind: "contracts", serviceKey: `stream:${relTargetStream.key}` })
                : relTargetPool !== undefined
                  ? address({ kind: "contracts", serviceKey: `pool:${relTargetPool.key}` })
                  : relSourceService !== undefined
                    ? address({ kind: "contracts", serviceKey: relSourceService.service_key })
                    : undefined
          : undefined;

  return {
    kindLabel, titleText, displayLabel, metaLine,
    titleIsKey: service !== undefined || stream !== undefined || pool !== undefined,
    links: contractsAddress === undefined && docPath === undefined ? undefined : (
              <>
                {contractsAddress === undefined ? null : (
                  <WorkspaceLink address={contractsAddress} onNavigate={onNavigate}>
                    Open in Contracts <Icon name="arrow" />
                  </WorkspaceLink>
                )}
                {service === undefined || !showSource ? null : (
                  <WorkspaceLink address={address({ kind: "source", declaration: { service: service.service_key } })} onNavigate={onNavigate}>
                    Source
                  </WorkspaceLink>
                )}
                {docPath === undefined ? null : (
                  <WorkspaceLink address={address({ kind: "document", file: docPath })} onNavigate={onNavigate}>
                    Read in Design doc <Icon name="arrow" />
                  </WorkspaceLink>
                )}
              </>
    ),
    body: (
          <>
            {description === undefined ? null : <p>{description}</p>}

            {proposalSummary.length > 0 ? (
              <div>
                <h4>In this proposal</h4>
                {proposalSummary.length === 1 ? <p>{proposalSummary[0]}</p> : (
                  <ul>{proposalSummary.map((line) => <li key={line}>{line}</li>)}</ul>
                )}
              </div>
            ) : null}

            {service !== undefined && service.owned_state.length > 0 ? (
              <div>
                <h4>Owns</h4>
                <p>{service.owned_state.join(", ")}</p>
              </div>
            ) : null}

            {service !== undefined && service.methods.length > 0 ? (
              <div>
                <h4>Methods</h4>
                <ul>
                  {service.methods.slice(0, 6).map((method) => (
                    <li key={method.exposure_key}>
                      <div className="diagram-card-row">
                        <WorkspaceLink
                          address={address({ kind: "contracts", serviceKey: service.service_key, exposure: method.exposure_key })}
                          onNavigate={onNavigate}
                        >
                          <code>{method.name}</code>
                        </WorkspaceLink>
                        <Badge>{EXPOSURE_LABELS[method.kind]}</Badge>
                      </div>
                      {method.description === undefined ? null : <p className="diagram-card-item-desc">{method.description}</p>}
                    </li>
                  ))}
                </ul>
                {service.methods.length > 6 ? (
                  <p className="diagram-card-more">
                    <WorkspaceLink address={address({ kind: "contracts", serviceKey: service.service_key })} onNavigate={onNavigate}>
                      All {service.methods.length} methods in Contracts <Icon name="arrow" />
                    </WorkspaceLink>
                  </p>
                ) : null}
              </div>
            ) : null}

            {service !== undefined && serviceCallers.length > 0 ? (
              <div>
                <h4>Called by</h4>
                <ul>
                  {serviceCallers.map((caller) => (
                    <li key={caller.key}>
                      {caller.service === undefined ? (
                        <strong>{caller.label}</strong>
                      ) : (
                        <WorkspaceLink address={address({ kind: "contracts", serviceKey: caller.service.service_key })} onNavigate={onNavigate}>
                          <code>{caller.service.service_key}</code>
                        </WorkspaceLink>
                      )}
                      {caller.detail === undefined ? null : <span className="diagram-card-inline-detail"> — {caller.detail}</span>}
                    </li>
                  ))}
                </ul>
              </div>
            ) : null}

            {service !== undefined && (serviceClients.length > 0 || extraOutgoing.length > 0) ? (
              <div>
                <h4>Calls</h4>
                <ul>
                  {serviceClients.map((client) => {
                    const targetService = findService(client.target_key);
                    const targetStream = findStream(client.target_key);
                    const targetPool = findPool(client.target_key);
                    const outgoingMatch = record?.outgoing?.find((rel) => rel.peerKey === client.target_key);
                    return (
                      <li key={client.doc_symbol}>
                        <div className="diagram-card-row">
                          {targetService !== undefined ? (
                            <WorkspaceLink address={address({ kind: "contracts", serviceKey: targetService.service_key })} onNavigate={onNavigate}>
                              <code>{targetService.service_key}</code>
                            </WorkspaceLink>
                          ) : targetStream !== undefined ? (
                            <WorkspaceLink address={address({ kind: "contracts", serviceKey: `stream:${targetStream.key}` })} onNavigate={onNavigate}>
                              <code>{targetStream.key}</code>
                            </WorkspaceLink>
                          ) : targetPool !== undefined ? (
                            <WorkspaceLink address={address({ kind: "contracts", serviceKey: `pool:${targetPool.key}` })} onNavigate={onNavigate}>
                              <code>{targetPool.key}</code>
                            </WorkspaceLink>
                          ) : (
                            <strong>{outgoingMatch?.peerName ?? client.target_key}</strong>
                          )}
                          <Badge>{CLIENT_KIND_LABELS[client.kind]}</Badge>
                        </div>
                        {client.operations.length > 0 ? (
                          <p className="diagram-card-item-desc">
                            {client.operations.map((operation, idx) => {
                              const targetMethod = targetService?.methods.find(
                                (item) => item.name === operation && (item.kind === client.kind || item.kind.startsWith(client.kind + "_")),
                              );
                              return (
                                <React.Fragment key={operation}>
                                  {idx > 0 ? ", " : null}
                                  {targetService !== undefined && targetMethod !== undefined ? (
                                    <WorkspaceLink
                                      address={address({ kind: "contracts", serviceKey: targetService.service_key, exposure: targetMethod.exposure_key })}
                                      onNavigate={onNavigate}
                                    >
                                      <code>{operation}</code>
                                    </WorkspaceLink>
                                  ) : <code>{operation}</code>}
                                </React.Fragment>
                              );
                            })}
                          </p>
                        ) : outgoingMatch?.description !== undefined ? (
                          <p className="diagram-card-item-desc">{outgoingMatch.description}</p>
                        ) : null}
                      </li>
                    );
                  })}
                  {extraOutgoing.map((rel) => {
                    const targetService = findService(rel.peerKey);
                    return (
                      <li key={rel.key}>
                        {targetService !== undefined ? (
                          <WorkspaceLink address={address({ kind: "contracts", serviceKey: targetService.service_key })} onNavigate={onNavigate}>
                            <code>{targetService.service_key}</code>
                          </WorkspaceLink>
                        ) : <strong>{rel.peerName}</strong>}
                        {rel.description === undefined ? null : <span className="diagram-card-inline-detail"> — {rel.description}</span>}
                      </li>
                    );
                  })}
                </ul>
              </div>
            ) : null}

            {serviceEvents.length > 0 ? (
              <div>
                <h4>Events</h4>
                <ul>
                  {serviceEvents.map((event) => (
                    <li key={`${event.action}/${event.stream_key}/${event.topic}`}>
                      <span>{event.action} </span>
                      <WorkspaceLink
                        address={address({ kind: "contracts", serviceKey: `stream:${event.stream_key}`, exposure: event.topic })}
                        onNavigate={onNavigate}
                      >
                        <code>{event.stream_key}/{event.topic}</code>
                      </WorkspaceLink>
                    </li>
                  ))}
                </ul>
              </div>
            ) : null}

            {serviceJobs.length > 0 ? (
              <div>
                <h4>Jobs</h4>
                <ul>
                  {serviceJobs.map((job) => (
                    <li key={`${job.action}/${job.pool_key}/${job.job_type}`}>
                      <span>{job.action} </span>
                      <WorkspaceLink
                        address={address({ kind: "contracts", serviceKey: `pool:${job.pool_key}`, exposure: job.job_type })}
                        onNavigate={onNavigate}
                      >
                        <code>{job.pool_key}/{job.job_type}</code>
                      </WorkspaceLink>
                    </li>
                  ))}
                </ul>
              </div>
            ) : null}

            {service !== undefined && service.agents.length > 0 ? (
              <div>
                <h4>Agents</h4>
                <ul>
                  {service.agents.map((agent) => (
                    <li key={agent.agent_id}>
                      <code>{agent.agent_id}</code>
                      {service.agent_tools.length > 0 ? (
                        <span className="diagram-card-inline-detail">
                          {" · "}{service.agent_tools.length} {service.agent_tools.length === 1 ? "tool" : "tools"}
                        </span>
                      ) : null}
                    </li>
                  ))}
                </ul>
              </div>
            ) : null}

            {stream !== undefined && Object.keys(stream.topics).length > 0 ? (
              <div>
                <h4>Topics</h4>
                <ul>
                  {Object.entries(stream.topics).map(([topicKey, topic]) => (
                    <li key={topicKey}>
                      <WorkspaceLink
                        address={address({ kind: "contracts", serviceKey: `stream:${stream.key}`, exposure: topicKey })}
                        onNavigate={onNavigate}
                      >
                        <code>{topicKey}</code>
                      </WorkspaceLink>
                      {topic.type_name ? <span className="diagram-card-inline-detail"> · <code>{topic.type_name}</code></span> : null}
                      {topic.description ? <p className="diagram-card-item-desc">{topic.description}</p> : null}
                    </li>
                  ))}
                </ul>
              </div>
            ) : null}

            {stream !== undefined && (streamPublishers.length > 0 || streamSubscribers.length > 0) ? (
              <div>
                <h4>{streamSubscribers.length > 0 ? "Publisher and subscriber" : "Publisher"}</h4>
                <ul>
                  {streamPublishers.length > 0 ? (
                    <li>
                      <span>Publishes: </span>
                      {streamPublishers.map((svc, idx) => (
                        <React.Fragment key={svc.service_key}>
                          {idx > 0 ? ", " : null}
                          <WorkspaceLink address={address({ kind: "contracts", serviceKey: svc.service_key })} onNavigate={onNavigate}>
                            <code>{svc.service_key}</code>
                          </WorkspaceLink>
                        </React.Fragment>
                      ))}
                    </li>
                  ) : null}
                  {streamSubscribers.length > 0 ? (
                    <li>
                      <span>Subscribes: </span>
                      {streamSubscribers.map((svc, idx) => (
                        <React.Fragment key={svc.service_key}>
                          {idx > 0 ? ", " : null}
                          <WorkspaceLink address={address({ kind: "contracts", serviceKey: svc.service_key })} onNavigate={onNavigate}>
                            <code>{svc.service_key}</code>
                          </WorkspaceLink>
                        </React.Fragment>
                      ))}
                    </li>
                  ) : null}
                </ul>
              </div>
            ) : null}

            {pool !== undefined && Object.keys(pool.jobs).length > 0 ? (
              <div>
                <h4>Jobs</h4>
                <ul>
                  {Object.entries(pool.jobs).map(([jobKey, job]) => (
                    <li key={jobKey}>
                      <WorkspaceLink
                        address={address({ kind: "contracts", serviceKey: `pool:${pool.key}`, exposure: jobKey })}
                        onNavigate={onNavigate}
                      >
                        <code>{jobKey}</code>
                      </WorkspaceLink>
                      {job.type_name ? <span className="diagram-card-inline-detail"> · <code>{job.type_name}</code></span> : null}
                      {job.description ? <p className="diagram-card-item-desc">{job.description}</p> : null}
                    </li>
                  ))}
                </ul>
              </div>
            ) : null}

            {pool !== undefined && (poolDispatchers.length > 0 || poolWorkers.length > 0) ? (
              <div>
                <h4>Dispatcher and worker</h4>
                <ul>
                  {poolDispatchers.length > 0 ? (
                    <li>
                      <span>Dispatches: </span>
                      {poolDispatchers.map((svc, idx) => (
                        <React.Fragment key={svc.service_key}>
                          {idx > 0 ? ", " : null}
                          <WorkspaceLink address={address({ kind: "contracts", serviceKey: svc.service_key })} onNavigate={onNavigate}>
                            <code>{svc.service_key}</code>
                          </WorkspaceLink>
                        </React.Fragment>
                      ))}
                    </li>
                  ) : null}
                  {poolWorkers.length > 0 ? (
                    <li>
                      <span>Processes: </span>
                      {poolWorkers.map((svc, idx) => (
                        <React.Fragment key={svc.service_key}>
                          {idx > 0 ? ", " : null}
                          <WorkspaceLink address={address({ kind: "contracts", serviceKey: svc.service_key })} onNavigate={onNavigate}>
                            <code>{svc.service_key}</code>
                          </WorkspaceLink>
                        </React.Fragment>
                      ))}
                    </li>
                  ) : null}
                </ul>
              </div>
            ) : null}

            {isRelationship && (
              relationshipMethods.length > 0 || relationshipClients.length > 0 ||
              relationshipStreamEvents.length > 0 || relationshipPoolJobs.length > 0
            ) ? (
              <div>
                <h4>{relationshipMethods.length === 0 && relationshipClients.length === 0
                  ? (relationshipStreamEvents.length > 0 ? "Events" : "Jobs")
                  : "Calls"}</h4>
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
                  {relationshipMethods.length === 0 ? relationshipClients.flatMap((client) =>
                    client.operations.length > 0 ? client.operations.map((op) => (
                      <li key={`${client.doc_symbol}/${op}`}>
                        {relTargetStream !== undefined ? (
                          <WorkspaceLink
                            address={address({ kind: "contracts", serviceKey: `stream:${relTargetStream.key}`, exposure: op })}
                            onNavigate={onNavigate}
                          >
                            <code>{op}</code>
                          </WorkspaceLink>
                        ) : relTargetPool !== undefined ? (
                          <WorkspaceLink
                            address={address({ kind: "contracts", serviceKey: `pool:${relTargetPool.key}`, exposure: op })}
                            onNavigate={onNavigate}
                          >
                            <code>{op}</code>
                          </WorkspaceLink>
                        ) : <code>{op}</code>}
                      </li>
                    )) : [
                      <li key={client.doc_symbol}>
                        <span>{CLIENT_KIND_LABELS[client.kind]} client </span>
                        <code>{client.package_name}</code>
                      </li>,
                    ],
                  ) : null}
                  {relationshipMethods.length === 0 && relationshipClients.length === 0 ? relationshipStreamEvents.map((event) => (
                    <li key={`${event.action}/${event.streamKey}/${event.topic}`}>
                      <span>{event.action} </span>
                      <WorkspaceLink
                        address={address({ kind: "contracts", serviceKey: `stream:${event.streamKey}`, exposure: event.topic })}
                        onNavigate={onNavigate}
                      >
                        <code>{event.streamKey}/{event.topic}</code>
                      </WorkspaceLink>
                    </li>
                  )) : null}
                  {relationshipMethods.length === 0 && relationshipClients.length === 0 ? relationshipPoolJobs.map((job) => (
                    <li key={`${job.action}/${job.poolKey}/${job.jobType}`}>
                      <span>{job.action} </span>
                      <WorkspaceLink
                        address={address({ kind: "contracts", serviceKey: `pool:${job.poolKey}`, exposure: job.jobType })}
                        onNavigate={onNavigate}
                      >
                        <code>{job.poolKey}/{job.jobType}</code>
                      </WorkspaceLink>
                    </li>
                  )) : null}
                </ul>
              </div>
            ) : null}

            {isRelationship && relationshipFlowSteps.length > 0 ? (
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

            {isOutside && (outsideClientCallers.length > 0 || outsideIncoming.length > 0) ? (
              <div>
                <h4>How flows use it</h4>
                <ul>
                  {outsideClientCallers.map(({ service: caller, client }) => (
                    <li key={`${caller.service_key}/${client.doc_symbol}`}>
                      <WorkspaceLink address={address({ kind: "contracts", serviceKey: caller.service_key })} onNavigate={onNavigate}>
                        <code>{caller.service_key}</code>
                      </WorkspaceLink>
                      {client.operations.length > 0 ? (
                        <span className="diagram-card-inline-detail">
                          {" calls "}
                          {client.operations.map((op, idx) => (
                            <React.Fragment key={op}>{idx > 0 ? ", " : null}<code>{op}</code></React.Fragment>
                          ))}
                        </span>
                      ) : null}
                    </li>
                  ))}
                  {outsideIncoming.map((rel) => {
                    const callerService = findService(rel.peerKey);
                    return (
                      <li key={rel.key}>
                        {callerService !== undefined ? (
                          <WorkspaceLink address={address({ kind: "contracts", serviceKey: callerService.service_key })} onNavigate={onNavigate}>
                            <code>{callerService.service_key}</code>
                          </WorkspaceLink>
                        ) : <strong>{rel.peerName}</strong>}
                        {rel.description === undefined ? null : <span className="diagram-card-inline-detail"> — {rel.description}</span>}
                      </li>
                    );
                  })}
                </ul>
              </div>
            ) : null}

            {isPerson && personStartedFlows.length > 0 ? (
              <div>
                <h4>Starts flows</h4>
                <ul>
                  {personStartedFlows.map((flow) => (
                    <li key={flow.key}>
                      <div className="diagram-card-row">
                        <WorkspaceLink address={address({ kind: "overview", flowKey: flow.key })} onNavigate={onNavigate}>
                          {flow.title}
                        </WorkspaceLink>
                        {flow.diagram_view_key === undefined ? null : (
                          <WorkspaceLink address={address({ kind: "architecture", viewKey: flow.diagram_view_key })} onNavigate={onNavigate}>
                            <span className="diagram-card-trace">Trace</span>
                          </WorkspaceLink>
                        )}
                      </div>
                    </li>
                  ))}
                </ul>
              </div>
            ) : null}

            {isPerson && (record?.outgoing?.length ?? 0) > 0 ? (
              <div>
                <h4>Reaches</h4>
                <ul>
                  {(record?.outgoing ?? []).map((rel) => {
                    const targetService = findService(rel.peerKey);
                    return (
                      <li key={rel.key}>
                        {targetService !== undefined ? (
                          <WorkspaceLink address={address({ kind: "contracts", serviceKey: targetService.service_key })} onNavigate={onNavigate}>
                            <code>{targetService.service_key}</code>
                          </WorkspaceLink>
                        ) : <strong>{rel.peerName}</strong>}
                        {rel.description === undefined ? null : <span className="diagram-card-inline-detail"> — {rel.description}</span>}
                      </li>
                    );
                  })}
                </ul>
              </div>
            ) : null}

            {relatedFlows.length > 0 ? (
              <div>
                <h4>Flows</h4>
                <ul>
                  {relatedFlows.map((flow) => (
                    <li key={flow.key}>
                      <div className="diagram-card-row">
                        <WorkspaceLink address={address({ kind: "overview", flowKey: flow.key })} onNavigate={onNavigate}>
                          {flow.title}
                        </WorkspaceLink>
                        {flow.diagram_view_key === undefined ? null : (
                          <WorkspaceLink address={address({ kind: "architecture", viewKey: flow.diagram_view_key })} onNavigate={onNavigate}>
                            <span className="diagram-card-trace">Trace</span>
                          </WorkspaceLink>
                        )}
                      </div>
                    </li>
                  ))}
                </ul>
              </div>
            ) : null}
          </>
    ),
  };
}
