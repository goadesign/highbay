// Details of a selected diagram item: a service, relationship, stream, pool,
// outside system or person. They float over a wide diagram. A narrow one has a
// Show details row that opens them below, beside or instead of it (diagram-room.ts).
import React, { useEffect, useRef, useState } from "react";
import type { DesignPosition, WorkspaceAddress } from "../domain/journey";
import { modelClientTarget, serviceContractForClient, serviceContractForElement } from "../domain/service-contracts";
import type {
  StudioPulsePool, StudioPulseStream, StudioServiceContract,
} from "../types";
import { arrowDetails } from "./diagram-arrow-card";
import {
  CLIENT_KIND_LABELS, DIFF_MARK_META, EXPOSURE_LABELS, boxContract, collectElementFlows, collectPersonStartedFlows,
  collectServiceCallers, groupPulseActions, isRelationshipRecord,
  pulseActionLabels, reserveSelectionRoom, summarizeProposalChanges, usedPulseResources, watchCardRoom,
  type DiagramSelection, type DiagramSnapshot, type DiffMarkKind, type SavedSelection, type SelectionRecord,
} from "./diagram-card-data";
import { PulseResourceDetails } from "./diagram-pulse-card";
import { sharesRoom, useClientLayoutEffect, type DetailsLayout } from "./diagram-room";
import { isBehindDialog } from "./dialog";
import { Icon } from "./icon";
import { usePresence } from "./motion";
import { preservePaneProse } from "./pane-text-reading";
import { Badge, Button, LinkButton } from "./primitives";
import { markMoreBelow, ScrollCue } from "./scroll-cue";
import { WorkspaceLink } from "./workspace-bar";

export { DIFF_MARK_META, diagramSelection, keepSelectionInView, placeDiagramCard, selectionShows, splitTags, type DiagramSnapshot, type DiffMarkKind } from "./diagram-card-data";

// DiagramSelectionCard renders rich DDD-aligned details for any selected element
// or relationship: floating over a wide diagram, or a row and details that share
// the room of a narrow one.
export function DiagramSelectionCard({
  open = true, slotRef, layout, selected, diffMark, snapshot, stageRef, showSource, address,
  onNavigate, onAskSelection, focusSelection, refitDiagram, onClear,
}: {
  open?: boolean;
  slotRef: React.RefObject<HTMLDivElement | null>;
  layout: DetailsLayout;
  selected: DiagramSelection;
  diffMark: DiffMarkKind | undefined;
  snapshot: DiagramSnapshot;
  stageRef: React.RefObject<HTMLDivElement | null>;
  showSource?: boolean;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  onAskSelection?: (subject: string) => void;
  focusSelection?: { token: number; onReturnFocus?: () => boolean };
  // refitDiagram fits the drawing to the room the open details leave it, and keeps
  // the selected item in view.
  refitDiagram: () => void;
  onClear: () => void;
}) {
  const { itemKey } = selected;
  const shares = sharesRoom(layout);
  const [expanded, setExpanded] = useState(false);
  const panelRef = useRef<HTMLElement | null>(null);
  const showButtonRef = useRef<HTMLButtonElement | null>(null);
  const lastFocusedTokenRef = useRef(0);

  useEffect(() => {
    setExpanded(false);
  }, [itemKey]);

  // Details the person has seen stay open when the diagram narrows, as when
  // Reference opens beside it.
  useEffect(() => {
    if (shares) return;
    const frame = window.requestAnimationFrame(() => setExpanded(true));
    return () => window.cancelAnimationFrame(frame);
  }, [shares, itemKey]);

  const showPanel = !shares || expanded;
  const showShelf = shares && !expanded;
  const panelPresence = usePresence(showPanel, panelRef);

  // Move keyboard focus onto the newly selected result after cross-scope or
  // toolbar service lookup so focus never drops to document.body on view mount.
  useEffect(() => {
    const token = focusSelection?.token ?? 0;
    if (!open || token <= 0 || token === lastFocusedTokenRef.current) return;
    lastFocusedTokenRef.current = token;
    const frame = window.requestAnimationFrame(() => {
      if (shares) {
        showButtonRef.current?.focus({ preventScroll: true });
        showButtonRef.current?.scrollIntoView({ block: "nearest" });
      } else {
        panelRef.current?.focus({ preventScroll: true });
      }
    });
    return () => window.cancelAnimationFrame(frame);
  }, [open, focusSelection?.token, itemKey, shares]);

  // Below or beside the diagram, the selection's row and its details take room
  // from it. Keep the selected item in what is left as they open and close, and
  // when the page around them shrinks.
  useEffect(() => {
    if (!open || !shares) return;
    const align = () => {
      reserveSelectionRoom(stageRef.current);
      refitDiagram();
    };
    const frame = window.requestAnimationFrame(align);
    window.addEventListener("resize", align);
    const stopWatching = watchCardRoom(slotRef.current, align);
    return () => {
      window.cancelAnimationFrame(frame);
      window.removeEventListener("resize", align);
      stopWatching?.();
    };
  }, [open, shares, layout, expanded, itemKey, slotRef, stageRef, refitDiagram]);

  // The drawing is out of reach behind details that took its place, so the
  // keyboard focus it had moves to them.
  useClientLayoutEffect(() => {
    if (layout === "instead" && showPanel && stageRef.current?.contains(document.activeElement)) {
      panelRef.current?.focus({ preventScroll: true });
    }
  }, [layout, showPanel, stageRef]);

  // Close and Escape take one step back: from open details to the selected item's
  // row, where there is one, and then from the item to the drawing.
  const dismiss = () => {
    if (shares && expanded) {
      setExpanded(false);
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

  const details = selected.origin === "proposed"
    ? proposedDetails(selected.record, snapshot, address, onNavigate)
    : savedDetails(selected, snapshot, showSource, address, onNavigate);
  const { kindLabel, titleText, displayLabel, metaLine } = details;
  const diffMeta = diffMark === undefined ? undefined : DIFF_MARK_META.find((item) => item.mark === diffMark);
  const systems = recordSystems(selected.record);
  const hasFooter = details.links !== undefined || onAskSelection !== undefined;
  const heading = (
    <div className="diagram-card-heading">
      <div className="diagram-card-tags">
        <span>{kindLabel}</span>
        {diffMeta === undefined ? null : <Badge variant={diffMeta.variant}>{diffMeta.label}</Badge>}
      </div>
      <h3>
        {details.titleIsKey ? <code>{titleText}</code> : titleText}
      </h3>
      {metaLine === undefined ? null : <p className="diagram-card-meta">{metaLine}</p>}
      {systems.length === 0 ? null : (
        <p className="diagram-card-meta">{systems.length === 1 ? "System" : "Systems"}: {systems.join(" → ")}</p>
      )}
    </div>
  );
  // Details that open instead of the drawing can have two lines of room, so
  // their heading scrolls with the text.
  const headingScrolls = layout === "instead";

  return (
    <div
      ref={slotRef}
      className="diagram-card"
      data-state={open ? "open" : "closing"}
      inert={!open}
    >
      {showShelf ? (
        <div className="diagram-card-shelf">
          <span className="diagram-card-selection">Selected {displayLabel}</span>
          <Button
            ref={showButtonRef}
            variant="secondary"
            aria-expanded={expanded}
            onClick={() => {
              setExpanded(true);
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
            {headingScrolls ? null : heading}
            <div className="diagram-card-close">
              <Button variant="ghost" aria-label="Close diagram details" title="Close" onClick={dismiss}>
                <Icon name="close" />
              </Button>
            </div>
          </header>
          <div key={itemKey} className="diagram-card-content" role="group" aria-label={`${displayLabel} details`} ref={followDetails}>
            {headingScrolls ? heading : null}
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
          <ScrollCue />
        </section>
      ) : null}
    </div>
  );
}

// recordSystems lists the software systems the details name: a box's own, or the
// caller's and then the destination's for a call.
function recordSystems(record: SelectionRecord): readonly string[] {
  if (isRelationshipRecord(record)) return record.systems ?? [];
  return record.system === undefined ? [] : [record.system];
}

// followDetails shows the panel's cue while its details continue below, and keeps
// the text a person is reading in view when Agents or the window changes the room.
// Details that scroll are a Tab stop, so the arrow keys can scroll them. Details
// that stop scrolling while they have the keyboard focus keep it. Each item has its
// own element, so another item's details start at the beginning.
function followDetails(content: HTMLDivElement | null) {
  if (!content?.parentElement) return;
  const unmark = markMoreBelow(content.parentElement, content, (scrolls) => { content.tabIndex = scrolls ? 0 : -1; });
  const release = preservePaneProse(content, ".diagram-card-heading");
  return () => {
    unmark();
    release();
  };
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
  const arrow = isRelationshipRecord(record) ? record : undefined;
  const title = isRelationshipRecord(record)
    ? record.fromName !== undefined && record.toName !== undefined ? `${record.fromName} → ${record.toName}` : record.kind
    : record.name ?? record.kind;
  const linked = boxContract(snapshot, arrow?.toKey, arrow?.toName) ?? boxContract(snapshot, arrow?.fromKey, arrow?.fromName);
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
function savedDetails(
  selected: SavedSelection,
  snapshot: DiagramSnapshot,
  showSource: boolean | undefined,
  address: (position: DesignPosition) => WorkspaceAddress,
  onNavigate: (address: WorkspaceAddress) => void,
): CardDetails {
  const { itemKey, record, service } = selected;
  const proposalSummary = snapshot.subject_kind === "proposal"
    ? summarizeProposalChanges(snapshot.changes, selected)
    : [];
  if (isRelationshipRecord(record)) {
    const title = record.fromName !== undefined && record.toName !== undefined
      ? `${record.fromName} → ${record.toName}` : record.description ?? itemKey;
    return {
      kindLabel: record.kind, titleText: title, titleIsKey: false, displayLabel: title, metaLine: record.technology,
      ...arrowDetails(itemKey, record, proposalSummary, snapshot, address, onNavigate),
    };
  }
  const isPerson = record.kind === "Person";
  const isOutside = record.kind === "Outside system" || record.kind === "Data store";
  const titleText = service?.service_key ?? record.name ?? record.description ?? itemKey;
  const displayLabel = service?.title || titleText;
  const kindLabel = service !== undefined ? "Service"
    : record.kind;
  const metaLine = service !== undefined
    ? [
      service.title !== "" && service.title.toLowerCase() !== service.service_key.toLowerCase() ? service.title : undefined,
      record.technology ?? (service.transports.length > 0 ? service.transports.map((item) => item.toUpperCase()).join(" · ") : undefined),
    ].filter(Boolean).join(" · ") || undefined
    : record.technology;
  const description = service?.description ??
    (record.name === undefined ? undefined : record.description);

  const contractForElement = (key: string | undefined) => serviceContractForElement(snapshot.service_contracts, key);
  const findStream = (key: string | undefined): StudioPulseStream | undefined => key === undefined ? undefined :
    snapshot.pulse_streams.find((item) => item.key === key);
  const findPool = (key: string | undefined): StudioPulsePool | undefined => key === undefined ? undefined :
    snapshot.pulse_pools.find((item) => item.key === key);

  // Service incoming callers (from service.methods[].callers + model incoming links).
  const serviceCallers = service === undefined ? [] : collectServiceCallers(service, record.incoming ?? [], snapshot.service_contracts);
  const callerNameCounts = new Map<string, number>();
  for (const { label } of serviceCallers) callerNameCounts.set(label, (callerNameCounts.get(label) ?? 0) + 1);

  // Name the peer as drawn and make the Contracts destination explicit in mixed lists.
  const peerContractLink = (peer: StudioServiceContract) => (
    <>
      <WorkspaceLink address={address({ kind: "contracts", serviceKey: peer.service_key })} onNavigate={onNavigate}>
        {peer.title} contract
      </WorkspaceLink>
      {peer.title !== peer.service_key ? (
        <span className="diagram-card-inline-detail"> · Goa service <code>{peer.service_key}</code></span>
      ) : null}
    </>
  );

  // Service outgoing clients + unmodeled outgoing links, excluding arrows that
  // only use Pulse streams and pools already shown under Events/Jobs.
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
  const extraOutgoing = service === undefined ? [] : (record.outgoing ?? []).filter((rel) =>
    !serviceClients.some((client) => modelClientTarget(client) === rel.peerKey) &&
    (rel.actions?.calls.length !== 0 || usedPulseResources(snapshot, [rel]).length === 0),
  );

  // Service events & jobs grouped so each topic or job renders one Contracts link.
  const serviceEventGroups = service === undefined ? [] : groupPulseActions(
    service.publishes.map((event) => ({ resourceKey: event.stream_key, itemKey: event.topic, linkable: true })),
    service.subscribes.map((event) => ({ resourceKey: event.stream_key, itemKey: event.topic, linkable: true })),
    pulseActionLabels("events"),
  );
  const serviceJobGroups = service === undefined ? [] : groupPulseActions(
    service.dispatches.map((job) => ({ resourceKey: job.pool_key, itemKey: job.job_type, linkable: true })),
    service.processes.map((job) => ({ resourceKey: job.pool_key, itemKey: job.job_type, linkable: true })),
    pulseActionLabels("jobs"),
  );

  // A service already lists its own events and jobs. Any other box shows the
  // streams and job pools that its arrows use.
  const pulseResources = service !== undefined ? [] :
    usedPulseResources(snapshot, [...record.outgoing ?? [], ...record.incoming ?? []]);

  // Outside system / Data store usage.
  const outsideClientCallers = !isOutside ? [] : snapshot.service_contracts.flatMap((item) =>
    item.clients.filter((client) => modelClientTarget(client) === itemKey).map((client) => ({ service: item, client })),
  );
  const outsideIncoming = !isOutside ? [] : (record.incoming ?? []).filter((rel) =>
    !outsideClientCallers.some(({ service: caller }) => caller.container_key === rel.peerKey),
  );

  // Flows touching services, people, outside systems, streams, or pools.
  const personStartedFlows = isPerson ? collectPersonStartedFlows(snapshot, itemKey) : [];
  const relatedFlows = collectElementFlows(snapshot, itemKey, service, pulseResources, isPerson);

  const docPath = service === undefined ? undefined : snapshot.design_docs.service_docs[service.service_key] ?? service.doc_file;
  const contractsAddress: WorkspaceAddress | undefined = service !== undefined
    ? address({ kind: "contracts", serviceKey: service.service_key })
    : undefined;

  return {
    kindLabel, titleText, displayLabel, metaLine,
    titleIsKey: service !== undefined,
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
                      ) : peerContractLink(caller.service)}
                      {(callerNameCounts.get(caller.label) ?? 0) > 1 ? (
                        <span className="diagram-card-inline-detail"> · Diagram ID <code>{caller.key}</code></span>
                      ) : null}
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
                    const targetService = serviceContractForClient(snapshot.service_contracts, client);
                    const targetStream = client.kind === "pulse_stream" ? findStream(client.target_key) : undefined;
                    const targetPool = client.kind === "pulse_pool" ? findPool(client.target_key) : undefined;
                    const outgoingMatches = (record.outgoing ?? []).filter((rel) => rel.peerKey === modelClientTarget(client));
                    const outgoingPeerName = outgoingMatches[0]?.peerName;
                    const singleOutgoingDescription = outgoingMatches.length === 1 ? outgoingMatches[0].description : undefined;
                    return (
                      <li key={client.doc_symbol}>
                        <div className="diagram-card-row">
                          {targetService !== undefined ? peerContractLink(targetService) : targetStream !== undefined ? (
                            <WorkspaceLink address={address({ kind: "contracts", serviceKey: `stream:${targetStream.key}` })} onNavigate={onNavigate}>
                              <code>{targetStream.key}</code>
                            </WorkspaceLink>
                          ) : targetPool !== undefined ? (
                            <WorkspaceLink address={address({ kind: "contracts", serviceKey: `pool:${targetPool.key}` })} onNavigate={onNavigate}>
                              <code>{targetPool.key}</code>
                            </WorkspaceLink>
                          ) : (
                            <strong>{outgoingPeerName ?? client.target_key}</strong>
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
                        ) : singleOutgoingDescription !== undefined ? (
                          <p className="diagram-card-item-desc">{singleOutgoingDescription}</p>
                        ) : null}
                      </li>
                    );
                  })}
                  {extraOutgoing.map((rel) => {
                    const targetService = contractForElement(rel.peerKey);
                    return (
                      <li key={rel.key}>
                        {targetService !== undefined ? peerContractLink(targetService) : <strong>{rel.peerName}</strong>}
                        {rel.description === undefined ? null : <span className="diagram-card-inline-detail"> — {rel.description}</span>}
                      </li>
                    );
                  })}
                </ul>
              </div>
            ) : null}

            {serviceEventGroups.length > 0 ? (
              <div>
                <h4>Events</h4>
                {serviceEventGroups.map((group) => (
                  <div className="diagram-card-group" key={group.label}>
                    <p className="diagram-card-group-label">{group.label}</p>
                    <ul>
                      {group.items.map((event) => (
                        <li key={`${event.resourceKey}/${event.itemKey ?? "*"}`}>
                          <WorkspaceLink
                            address={address({ kind: "contracts", serviceKey: `stream:${event.resourceKey}`, exposure: event.itemKey })}
                            onNavigate={onNavigate}
                          >
                            <code>{event.itemKey === undefined ? event.resourceKey : `${event.resourceKey}/${event.itemKey}`}</code>
                          </WorkspaceLink>
                        </li>
                      ))}
                    </ul>
                  </div>
                ))}
              </div>
            ) : null}

            {serviceJobGroups.length > 0 ? (
              <div>
                <h4>Jobs</h4>
                {serviceJobGroups.map((group) => (
                  <div className="diagram-card-group" key={group.label}>
                    <p className="diagram-card-group-label">{group.label}</p>
                    <ul>
                      {group.items.map((job) => (
                        <li key={`${job.resourceKey}/${job.itemKey ?? "*"}`}>
                          <WorkspaceLink
                            address={address({ kind: "contracts", serviceKey: `pool:${job.resourceKey}`, exposure: job.itemKey })}
                            onNavigate={onNavigate}
                          >
                            <code>{job.itemKey === undefined ? job.resourceKey : `${job.resourceKey}/${job.itemKey}`}</code>
                          </WorkspaceLink>
                        </li>
                      ))}
                    </ul>
                  </div>
                ))}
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

            {pulseResources.map((resource) => (
              <PulseResourceDetails
                key={resource.contractKey} resource={resource} address={address} onNavigate={onNavigate} contractLink={peerContractLink}
              />
            ))}

            {isOutside && (outsideClientCallers.length > 0 || outsideIncoming.length > 0) ? (
              <div>
                <h4>How flows use it</h4>
                <ul>
                  {outsideClientCallers.map(({ service: caller, client }) => (
                    <li key={`${caller.service_key}/${client.doc_symbol}`}>
                      {peerContractLink(caller)}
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
                    const callerService = contractForElement(rel.peerKey);
                    return (
                      <li key={rel.key}>
                        {callerService !== undefined ? peerContractLink(callerService) : <strong>{rel.peerName}</strong>}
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

            {isPerson && (record.outgoing?.length ?? 0) > 0 ? (
              <div>
                <h4>Reaches</h4>
                <ul>
                  {(record.outgoing ?? []).map((rel) => {
                    const targetService = contractForElement(rel.peerKey);
                    return (
                      <li key={rel.key}>
                        {targetService !== undefined ? peerContractLink(targetService) : <strong>{rel.peerName}</strong>}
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
