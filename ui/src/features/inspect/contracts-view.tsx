// Contracts shows every evaluated service, event stream, job pool, exposure, and
// named type using DDD's rail-and-pane layout (assets/contracts.css).
import React, { useState } from "react";
import { actionName, toolWorkNote } from "../../domain/flow-actions";
import { designChecked, tabHasContent, uncheckedDesignText } from "../../domain/design-path";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import { modelItemLabels } from "../../domain/model-items";
import { modelClientTarget, serviceContractForClient } from "../../domain/service-contracts";
import { Badge, Button, Icon, Select, SplitPane, TextInput, WorkspaceLink } from "../../ui";
import type {
  StudioArea, StudioContractType, StudioContractValue, StudioMethod, StudioPulsePool, StudioPulseStream,
  StudioServiceContract, StudioSnapshot,
} from "../../types";
import {
  ContractValue, ToolRecord, TypeDetailPanel, WireFields,
  exposureLabels, grpcStatuses, methodWireSummary, type TypeResolver,
} from "./contracts-value";
import { ActionUsage, contractFlowAddress } from "./flow-tool-usage";

const CLIENT_KIND_LABELS: Readonly<Record<string, string>> = {
  http: "HTTP",
  grpc: "gRPC",
  jsonrpc: "JSON-RPC",
  pulse_stream: "Event stream",
  pulse_pool: "Job pool",
  mcp: "MCP",
};

interface ContractLinks {
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
}

type ContractPosition = Extract<DesignPosition, { kind: "contracts" }>;

// ContractsView renders a searchable Services / Event streams / Job pools rail
// beside a single focused overview, exposure, or type pane.
export function ContractsView({ snapshot, position, address, onNavigate, onAsk }: ContractLinks & {
  snapshot: StudioSnapshot;
  position: ContractPosition;
  onAsk?: (position: ContractPosition, subject: string) => void;
}) {
  const [search, setSearch] = useState("");
  const term = search.trim().toLowerCase();

  const matches = (value: string) => value.toLowerCase().includes(term);
  const matchingServices = snapshot.service_contracts.flatMap((service) => {
    const serviceMatch = matches(service.title) || matches(service.service_key) ||
      service.publishes.some((event) => matches(`${event.stream_key}.${event.topic}`)) ||
      service.subscribes.some((event) => matches(`${event.stream_key}.${event.topic}`));
    const methods = serviceMatch ? service.methods : service.methods.filter((method) =>
      matches(method.name) || matches(exposureLabels[method.kind]),
    );
    return serviceMatch || methods.length > 0 ? [{ service, methods }] : [];
  });
  const matchingStreams = snapshot.pulse_streams.filter((stream) =>
    term === "" ||
    stream.key.toLowerCase().includes(term) ||
    Object.keys(stream.topics).some((topic) => `${stream.key}.${topic}`.toLowerCase().includes(term)),
  );
  const matchingPools = snapshot.pulse_pools.filter((pool) =>
    term === "" ||
    pool.key.toLowerCase().includes(term) ||
    Object.keys(pool.jobs).some((job) => `${pool.key}.${job}`.toLowerCase().includes(term)),
  );
  const nothingMatched = term !== "" && matchingServices.length === 0 && matchingStreams.length === 0 && matchingPools.length === 0;
  const changedServices = new Set(snapshot.changes.flatMap((change) => {
    if (change.kind === "service") return [change.key];
    return change.parent_key !== undefined && ["method", "agent", "tool", "client"].includes(change.kind)
      ? [change.parent_key] : [];
  }));
  const serviceGroups = snapshot.compared_with === "none" ? [{ title: "Services", entries: matchingServices }] : [
    { title: "Changed services", entries: matchingServices.filter(({ service }) => changedServices.has(service.service_key)) },
    { title: "Unchanged services", entries: matchingServices.filter(({ service }) => !changedServices.has(service.service_key)) },
  ];

  // Keep the open contract pane stable even when a search query matches nothing.
  const isStreamKey = position.serviceKey?.startsWith("stream:") === true;
  const isPoolKey = position.serviceKey?.startsWith("pool:") === true;
  const selectedStream = isStreamKey
    ? snapshot.pulse_streams.find((item) => item.key === position.serviceKey?.slice("stream:".length))
    : undefined;
  const selectedPool = isPoolKey
    ? snapshot.pulse_pools.find((item) => item.key === position.serviceKey?.slice("pool:".length))
    : undefined;
  const service = isStreamKey || isPoolKey
    ? undefined
    : position.serviceKey === undefined
      ? snapshot.service_contracts[0]
      : snapshot.service_contracts.find((item) => item.service_key === position.serviceKey);
  const method = service?.methods.find((item) => item.exposure_key === position.exposure);
  const tool = service?.agent_tools.find((item) => item.id === position.exposure);
  const selectedType = service?.types.find((item) => item.type_key === position.typeKey);
  const backToFlow = contractFlowAddress(position, address);
  const mobileContracts = [
    ...serviceGroups.flatMap(({ entries }) => entries.map(({ service }) => ({ value: service.service_key, label: service.title }))),
    ...matchingStreams.map((stream) => ({ value: `stream:${stream.key}`, label: `Stream · ${stream.key}` })),
    ...matchingPools.map((pool) => ({ value: `pool:${pool.key}`, label: `Pool · ${pool.key}` })),
  ];
  const selectedService = position.serviceKey ?? service?.service_key ?? "";
  const activePicker = mobileContracts.some((contract) => contract.value === selectedService);
  const mobileMethods = matchingServices.find((entry) => entry.service === service)?.methods ?? [];
  const selectedMethod = mobileMethods.some((item) => item === method) ? method?.exposure_key ?? "" : "";
  const hasSource = Object.keys(snapshot.design_docs.source_files).some((file) => file.endsWith(".go"));
  const actions = service === undefined || (!hasSource && service.doc_file === undefined && onAsk === undefined) ? null : (
    <div className="ct-doc">
      {!hasSource ? null : (
        <WorkspaceLink address={address({ kind: "source", declaration: { service: service.service_key, method: method?.name } })}
          onNavigate={onNavigate}>Source</WorkspaceLink>
      )}
      {service.doc_file === undefined ? null : (
        <WorkspaceLink address={address({ kind: "document", file: service.doc_file })} onNavigate={onNavigate}>
          Read in Design doc
        </WorkspaceLink>
      )}
      {onAsk === undefined ? null : (
        <Button variant="ghost" onClick={() => onAsk({
          kind: "contracts", serviceKey: service.service_key, exposure: method?.exposure_key, typeKey: selectedType?.type_key,
        }, method === undefined ? service.title : `${service.title} · ${method.name} (${exposureLabels[method.kind]})`)}>
          Ask Architect
        </Button>
      )}
    </div>
  );

  const openType = (key: string, label: string) => (
    <WorkspaceLink
      address={address({ kind: "contracts", serviceKey: service?.service_key, exposure: method?.exposure_key, typeKey: key })}
      onNavigate={onNavigate}
    >
      <code>{label}</code>
    </WorkspaceLink>
  );

  const hasAnyContracts = tabHasContent(snapshot, "contracts");
  if (!hasAnyContracts) {
    return (
      <div className="ct-body">
        <p className="ct-none">{!designChecked(snapshot)
          ? uncheckedDesignText(snapshot, "Contracts appear once Highbay has checked this design.")
          : "This design has no service contracts."}</p>
      </div>
    );
  }

  return (
    <div className="ct-body">
      <SplitPane
        storageKey="highbay:contracts-split"
        layout="content"
        defaultRatio={0.22}
        minRatio={0.14}
        maxRatio={0.42}
        label="Resize contracts list and detail panes"
        primary={
          <aside className="ct-rail" aria-label="Services">
        <div className="ct-find-wrap">
          <TextInput
            type="search"
            aria-label="Search contracts"
            placeholder="Filter contracts…"
            value={search}
            autoCorrect="off"
            autoCapitalize="none"
            spellCheck={false}
            onChange={(event) => setSearch(event.currentTarget.value)}
            onKeyDown={(event) => {
              if (event.key === "Escape" && search !== "") {
                event.preventDefault();
                setSearch("");
              }
            }}
          />
        </div>
        {nothingMatched ? <p className="ct-none">No matching service, method, or topic.</p> : null}
        {serviceGroups.map(({ title, entries }) => entries.length === 0 ? null : (
          <section className="ct-group" key={title} aria-label={title}>
            <h2>{title}</h2>
            <ul>
              {entries.map(({ service: item, methods }) => {
                const isOpen = service?.service_key === item.service_key;
                const showChildren = methods.length > 0 && (isOpen || term !== "");
                const methodCount = item.methods.length;
                const actionCount = item.agent_tools.length;
                const counts = [
                  methodCount > 0 ? `${methodCount} ${methodCount === 1 ? "method" : "methods"}` : "",
                  actionCount > 0 ? `${actionCount} ${actionCount === 1 ? "action" : "actions"}` : "",
                ].filter(Boolean).join(" · ");
                return (
                  <li key={item.service_key} className="ct-item" data-open={isOpen || undefined}>
                    <div className="ct-svc">
                      <WorkspaceLink
                        address={address({ kind: "contracts", serviceKey: item.service_key })}
                        current={isOpen && method === undefined && selectedType === undefined}
                        onNavigate={onNavigate}
                      >
                        <code>{item.service_key}</code>
                        {counts === "" ? null : <span className="ct-count">{counts}</span>}
                      </WorkspaceLink>
                    </div>
                    {showChildren ? (
                      <ul className="ct-children">
                        {methods.map((m) => (
                          <li key={m.exposure_key} className="ct-sub">
                            <WorkspaceLink
                              address={address({ kind: "contracts", serviceKey: item.service_key, exposure: m.exposure_key })}
                              current={isOpen && m.exposure_key === method?.exposure_key}
                              onNavigate={onNavigate}
                            >
                              <code>{m.name}</code>
                              {item.methods.filter((other) => other.name === m.name).length > 1 ? (
                                <span className="ct-count">{exposureLabels[m.kind]}</span>
                              ) : null}
                            </WorkspaceLink>
                          </li>
                        ))}
                      </ul>
                    ) : null}
                  </li>
                );
              })}
            </ul>
          </section>
        ))}
        {matchingStreams.length === 0 ? null : (
          <section className="ct-group" aria-label="Event streams">
            <h2>Event streams</h2>
            <ul>
              {matchingStreams.map((stream) => {
                const isOpen = selectedStream?.key === stream.key;
                const topics = Object.keys(stream.topics);
                const matchedTopics = term === "" ? topics : topics.filter((t) => `${stream.key}.${t}`.toLowerCase().includes(term));
                const showChildren = (isOpen && topics.length > 0) || (term !== "" && matchedTopics.length > 0);
                const listedTopics = term !== "" && matchedTopics.length > 0 ? matchedTopics : topics;
                return (
                  <li key={stream.key} className="ct-item" data-open={isOpen || undefined}>
                    <div className="ct-svc">
                      <WorkspaceLink
                        address={address({ kind: "contracts", serviceKey: `stream:${stream.key}` })}
                        current={isOpen && position.exposure === undefined}
                        onNavigate={onNavigate}
                      >
                        <code>{stream.key}</code>
                        <span className="ct-count">{topics.length} {topics.length === 1 ? "topic" : "topics"}</span>
                      </WorkspaceLink>
                    </div>
                    {showChildren ? (
                      <ul className="ct-children">
                        {listedTopics.map((topic) => (
                          <li key={topic} className="ct-sub">
                            <WorkspaceLink
                              address={address({ kind: "contracts", serviceKey: `stream:${stream.key}`, exposure: topic })}
                              current={isOpen && position.exposure === topic}
                              onNavigate={onNavigate}
                            >
                              <code>{topic}</code>
                            </WorkspaceLink>
                          </li>
                        ))}
                      </ul>
                    ) : null}
                  </li>
                );
              })}
            </ul>
          </section>
        )}
        {matchingPools.length === 0 ? null : (
          <section className="ct-group" aria-label="Job pools">
            <h2>Job pools</h2>
            <ul>
              {matchingPools.map((pool) => {
                const isOpen = selectedPool?.key === pool.key;
                const jobs = Object.keys(pool.jobs);
                const matchedJobs = term === "" ? jobs : jobs.filter((j) => `${pool.key}.${j}`.toLowerCase().includes(term));
                const showChildren = (isOpen && jobs.length > 0) || (term !== "" && matchedJobs.length > 0);
                const listedJobs = term !== "" && matchedJobs.length > 0 ? matchedJobs : jobs;
                return (
                  <li key={pool.key} className="ct-item" data-open={isOpen || undefined}>
                    <div className="ct-svc">
                      <WorkspaceLink
                        address={address({ kind: "contracts", serviceKey: `pool:${pool.key}` })}
                        current={isOpen && position.exposure === undefined}
                        onNavigate={onNavigate}
                      >
                        <code>{pool.key}</code>
                        <span className="ct-count">{jobs.length} {jobs.length === 1 ? "job" : "jobs"}</span>
                      </WorkspaceLink>
                    </div>
                    {showChildren ? (
                      <ul className="ct-children">
                        {listedJobs.map((job) => (
                          <li key={job} className="ct-sub">
                            <WorkspaceLink
                              address={address({ kind: "contracts", serviceKey: `pool:${pool.key}`, exposure: job })}
                              current={isOpen && position.exposure === job}
                              onNavigate={onNavigate}
                            >
                              <code>{job}</code>
                            </WorkspaceLink>
                          </li>
                        ))}
                      </ul>
                    ) : null}
                  </li>
                );
              })}
            </ul>
          </section>
        )}
          </aside>
        }
        secondary={
          <section className="ct-pane" aria-label="Selected contract">
          <div className="ct-pick">
            <label className="ct-pick-row">
              Search contracts
              <TextInput
                type="search"
                placeholder="Find a service, method, or topic…"
                value={search}
                autoCorrect="off"
                autoCapitalize="none"
                spellCheck={false}
                onChange={(event) => setSearch(event.currentTarget.value)}
                onKeyDown={(event) => {
                  if (event.key === "Escape" && search !== "") {
                    event.preventDefault();
                    setSearch("");
                  }
                }}
              />
            </label>
            {nothingMatched ? <p className="ct-none">No matching service, method, or topic.</p> : (
              <label className="ct-pick-row">
                Service or stream
                <Select
                  aria-label="Service"
                  value={activePicker ? selectedService : ""}
                  options={activePicker ? mobileContracts : [
                    { value: "", label: "Choose a contract", disabled: true },
                    ...mobileContracts,
                  ]}
                  onValueChange={(next) => onNavigate(address({ kind: "contracts", serviceKey: next }))}
                />
              </label>
            )}
            {service !== undefined && mobileMethods.length > 0 ? (
              <label className="ct-pick-row">
                Method
                <Select
                  aria-label="Method"
                  value={selectedMethod}
                  options={[
                    method !== undefined && selectedMethod === ""
                      ? { value: "", label: "Choose a matching method", disabled: true } : { value: "", label: "Service overview" },
                    ...mobileMethods.map((item) => ({
                      value: item.exposure_key,
                      label: `${item.name} · ${exposureLabels[item.kind]}`,
                    })),
                  ]}
                  onValueChange={(next) =>
                    onNavigate(address({ kind: "contracts", serviceKey: service.service_key, exposure: next || undefined }))}
                />
              </label>
            ) : null}
          </div>

        {backToFlow === undefined ? null : <div className="ct-back">
          <WorkspaceLink variant="accent" address={backToFlow} onNavigate={onNavigate}>
            <Icon name="back" />Back to flow
          </WorkspaceLink>
        </div>}
        {position.fromFlow !== undefined && tool === undefined && method === undefined ? (
          <p role="status">This action is no longer in the current design.</p>
        ) : selectedStream !== undefined ? (
          <StreamContract stream={selectedStream} selectedTopic={position.exposure} snapshot={snapshot} address={address} onNavigate={onNavigate} />
        ) : selectedPool !== undefined ? (
          <PoolContract pool={selectedPool} selectedJob={position.exposure} snapshot={snapshot} address={address} onNavigate={onNavigate} />
        ) : service === undefined ? (
          <p>{position.serviceKey === undefined ? "The design has no evaluated service contracts." : "This service is unavailable in the selected design."}</p>
        ) : tool !== undefined ? (
          <section className="ct-view" aria-label={actionName(tool.name)}>
            <div className="ct-head"><h2>{actionName(tool.name)}</h2></div>
            <dl className="ct-fields"><ToolRecord tool={tool} work={toolWorkNote(snapshot, tool)}
              usage={<ActionUsage snapshot={snapshot} address={address} onNavigate={onNavigate}
                serviceKey={service.service_key} toolKey={tool.id} />} /></dl>
          </section>
        ) : method !== undefined ? (
          <div className="ct-view">
            <div className="ct-back">
              <WorkspaceLink address={address({ kind: "contracts", serviceKey: service.service_key })} onNavigate={onNavigate}>
                ‹ <code>{service.service_key}</code>
              </WorkspaceLink>
            </div>
            <MethodContract
              service={service}
              method={method}
              selectedType={selectedType}
              snapshot={snapshot}
              resolver={{ types: service.types, openType }}
              actions={actions}
              address={address}
              onNavigate={onNavigate}
            />
          </div>
        ) : selectedType !== undefined ? (
          <div className="ct-view">
            <div className="ct-back">
              <WorkspaceLink address={address({ kind: "contracts", serviceKey: service.service_key })} onNavigate={onNavigate}>
                ‹ <code>{service.service_key}</code>
              </WorkspaceLink>
            </div>
            <TypeDetailPanel type={selectedType} resolver={{ types: service.types, openType }} />
          </div>
        ) : (
          <div className="ct-view">
            <div className="ct-head">
              <h2><code>{service.service_key}</code>{service.title !== service.service_key ? <Badge>{service.title}</Badge> : null}</h2>
              {actions}
            </div>
            {service.transports.length === 0 ? null : (
              <p className="ct-meta">{service.transports.map((t) => t.toUpperCase()).join(" · ")}</p>
            )}
            {service.description === undefined ? null : <p className="ct-sum">{service.description}</p>}
            {service.owned_state.length > 0 || service.area_keys.length > 0 ? (
              <dl className="ct-facts">
                {service.owned_state.length === 0 ? null : (
                  <div><dt>Owns</dt><dd>{service.owned_state.join(", ")}</dd></div>
                )}
                {service.area_keys.length === 0 ? null : (
                  <div>
                    <dt>Areas</dt>
                    <dd>{formatServiceAreas(service.area_keys, snapshot.areas).join(", ")}</dd>
                  </div>
                )}
              </dl>
            ) : null}
            {position.exposure !== undefined ? <p>This operation is unavailable in the selected design.</p> : null}
            {position.typeKey !== undefined ? <p>This type is unavailable in the selected design.</p> : null}
            {service.methods.length === 0 ? null : (
              <section className="ct-sec">
                <h3>Methods</h3>
                <ul className="ct-list">
                  {service.methods.map((item) => (
                    <li key={item.exposure_key} className="ct-row">
                      <WorkspaceLink
                        address={address({ kind: "contracts", serviceKey: service.service_key, exposure: item.exposure_key })}
                        onNavigate={onNavigate}
                      >
                        <span className="ct-row-name">
                          <code>{item.name}</code>{" "}
                          <span className="ct-cue">· {exposureLabels[item.kind]}</span>
                        </span>
                        <span className="ct-row-desc">{item.description ?? methodWireSummary(item) ?? ""}</span>
                        <span className="ct-row-arrow" aria-hidden="true">→</span>
                      </WorkspaceLink>
                    </li>
                  ))}
                </ul>
              </section>
            )}
            <ServiceRecords
              service={service}
              snapshot={snapshot}
              resolver={{ types: service.types, openType }}
              address={address}
              onNavigate={onNavigate}
            />
          </div>
        )}
          </section>
        }
      />
    </div>
  );
}

// MethodContract presents one exact exposure cleanly: heading, wire summary,
// auth & callers, side-by-side Takes/Returns field cards, errors, and flow links.
function MethodContract({ service, method, selectedType, snapshot, resolver, address, onNavigate, actions }: ContractLinks & {
  service: StudioServiceContract;
  method: StudioMethod;
  selectedType?: StudioContractType;
  snapshot: StudioSnapshot;
  resolver: TypeResolver;
  actions: React.ReactNode;
}) {
  const grpc = method.kind === "grpc" || method.kind === "grpc_stream";
  const wireLine = methodWireSummary(method);
  const usingFlows = snapshot.flows.filter((flow) =>
    flow.steps.some((step) => step.calls.some((call) => call.service_key === service.service_key && call.operation === method.name)),
  );
  const modelLabels = method.callers.length > 0 ? modelItemLabels(snapshot.model_json) : undefined;
  const calls = method.callers.map((caller) => {
    const callerService = caller.service_key === undefined ? undefined :
      snapshot.service_contracts.find((peer) => peer.service_key === caller.service_key);
    const name = modelLabels?.get(caller.caller_key) ?? callerService?.title ?? caller.caller_key;
    const description = modelLabels?.get(caller.relationship_key);
    const label = description === undefined ? name : `${name} · ${description}`;
    return { caller, name, label };
  });
  const callLabelCounts = new Map<string, number>();
  for (const { label } of calls) callLabelCounts.set(label, (callLabelCounts.get(label) ?? 0) + 1);
  const extraInputs = [
    { label: "Stream input", value: method.streaming_payload },
    { label: "Stream output", value: method.streaming_result },
    { label: "Wire request body", value: method.wire.request },
    { label: "Wire stream request", value: method.wire.stream_request },
  ].filter((entry): entry is { label: string; value: StudioContractValue } => entry.value !== undefined);

  return (
    <section className="ct-view" aria-label={`${method.name} · ${exposureLabels[method.kind]}`}>
      <div className="ct-head">
        <h2>
          <code>{method.name}</code>
          <Badge>{exposureLabels[method.kind]}</Badge>
        </h2>
        {actions}
      </div>
      {wireLine === undefined ? null : <p className="ct-meta"><code>{wireLine}</code></p>}
      {method.description === undefined ? null : <p className="ct-sum">{method.description}</p>}
      {method.kind !== "mcp_tool" ? null : <ActionUsage snapshot={snapshot} address={address} onNavigate={onNavigate}
        serviceKey={service.service_key} toolKey={method.exposure_key} />}
      {method.wire.body_attribute === undefined && method.wire.query_map_attribute === undefined ? null : (
        <p className="ct-note">
          {method.wire.body_attribute === undefined ? null : <>Body uses <code>{method.wire.body_attribute}</code>. </>}
          {method.wire.query_map_attribute === undefined ? null : <>Query map uses <code>{method.wire.query_map_attribute}</code>.</>}
        </p>
      )}

      {selectedType === undefined ? null : (
        <div className="ct-type-panel">
          <div className="ct-head">
            <h3><code>{selectedType.name}</code></h3>
            <WorkspaceLink
              address={address({ kind: "contracts", serviceKey: service.service_key, exposure: method.exposure_key })}
              onNavigate={onNavigate}
            >
              Close type
            </WorkspaceLink>
          </div>
          {selectedType.media_type === undefined ? null : <p className="ct-note"><code>{selectedType.media_type}</code></p>}
          <ContractValue value={selectedType.value} resolver={resolver} />
        </div>
      )}

      {method.access.length === 0 ? null : (
        <section className="ct-sec">
          <h3>Who may call it</h3>
          <dl className="ct-fields">
            {method.access.map((rule, index) => (
              <div key={index}>
                <dt>
                  {rule.schemes.map((scheme, ordinal) => (
                    <span key={ordinal}>
                      <strong>{scheme.name ?? scheme.kind}</strong>
                      {scheme.name === undefined ? "" : ` (${scheme.kind})`}
                      {scheme.wire_name === undefined ? "" : ` · ${scheme.wire_name}`}
                      {scheme.location === undefined ? "" : ` in ${scheme.location}`}
                    </span>
                  ))}
                </dt>
                {rule.scopes.length === 0 ? null : <dd>Scopes: <code>{rule.scopes.join(", ")}</code></dd>}
              </div>
            ))}
          </dl>
        </section>
      )}

      {method.payload !== undefined || method.result !== undefined ? (
        <div className="ct-io">
          {method.payload === undefined ? null : (
            <section className="ct-sec">
              <h3>Takes</h3>
              <ContractValue value={method.payload} resolver={resolver} />
            </section>
          )}
          {method.result === undefined ? null : (
            <section className="ct-sec">
              <h3>Returns</h3>
              <ContractValue value={method.result} resolver={resolver} />
            </section>
          )}
        </div>
      ) : null}

      {extraInputs.map(({ label, value }) => (
        <section className="ct-sec" key={label}>
          <h3>{label}</h3>
          <ContractValue value={value} resolver={resolver} />
        </section>
      ))}

      {method.wire.request_fields.length === 0 ? null : (
        <section className="ct-sec">
          <h3>Request fields on the wire</h3>
          <WireFields fields={method.wire.request_fields} resolver={resolver} />
        </section>
      )}

      {method.errors.length === 0 ? null : (
        <section className="ct-sec">
          <h3>Errors</h3>
          <dl className="ct-fields">
            {method.errors.map((error) => {
              const matchingResponse = method.wire.responses.find((r) => r.error_name === error.name);
              const statusLabel = matchingResponse?.code === undefined ? undefined : grpc
                ? `${grpcStatuses[matchingResponse.code] ?? "Status"} (${matchingResponse.code})`
                : `${matchingResponse.code}`;
              return (
                <div key={error.name}>
                  <dt>
                    <code>{error.name}</code>
                    {statusLabel === undefined ? null : <span className="ct-type">{statusLabel}</span>}
                  </dt>
                  {error.description === undefined ? null : <dd>{error.description}</dd>}
                  <dd><ContractValue value={error.value} resolver={resolver} inlineSummary /></dd>
                </div>
              );
            })}
          </dl>
        </section>
      )}

      {method.wire.responses.length === 0 ? null : (
        <section className="ct-sec">
          <h3>Responses on the wire</h3>
          <dl className="ct-fields">
            {method.wire.responses.map((response, index) => (
              <div key={index}>
                <dt>
                  {response.code === undefined ? null : (
                    <strong>{grpc ? `${grpcStatuses[response.code] ?? "Status"} (${response.code})` : response.code}</strong>
                  )}
                  {response.error_name === undefined ? null : <code>{response.error_name}</code>}
                  {response.content_type === undefined ? null : <span className="ct-type"><code>{response.content_type}</code></span>}
                </dt>
                {response.description === undefined ? null : <dd>{response.description}</dd>}
                {response.attribute === undefined ? null : <dd className="ct-note">Body uses <code>{response.attribute}</code></dd>}
                {response.when_attribute === undefined ? null : (
                  <dd className="ct-note">When <code>{response.when_attribute} = {response.when_value}</code></dd>
                )}
                {response.body === undefined ? null : <dd><ContractValue value={response.body} resolver={resolver} /></dd>}
                {response.fields.length === 0 ? null : <dd><WireFields fields={response.fields} resolver={resolver} /></dd>}
              </div>
            ))}
          </dl>
        </section>
      )}

      {calls.length === 0 ? null : (
        <section className="ct-sec">
          <h3>Declared calls in Architecture</h3>
          <ul className="ct-callers">
            {calls.map(({ caller, name, label }) => {
              const technicalID = caller.service_key ?? caller.caller_key;
              return (
                <li key={caller.relationship_key}>
                  <WorkspaceLink address={address({ kind: "architecture", selection: caller.relationship_key })} onNavigate={onNavigate}>
                    {label}
                    {(callLabelCounts.get(label) ?? 0) > 1 ? <> · <code>{caller.relationship_key}</code></> : null}
                  </WorkspaceLink>
                  {name !== technicalID ? (
                    <span className="ct-note"> · {caller.service_key === undefined ? "Diagram ID" : "Goa service"} <code>{technicalID}</code></span>
                  ) : null}
                </li>
              );
            })}
          </ul>
        </section>
      )}

      {usingFlows.length === 0 ? null : (
        <section className="ct-sec">
          <h3>Used in flows</h3>
          <ul className="ct-flows">
            {usingFlows.map((flow) => (
              <li key={flow.key}>
                <WorkspaceLink address={address({ kind: "overview", flowKey: flow.key })} onNavigate={onNavigate}>
                  {flow.title}
                </WorkspaceLink>
              </li>
            ))}
          </ul>
        </section>
      )}
    </section>
  );
}

// StreamContract displays a Pulse event stream and its declared topics and payloads.
function StreamContract({ stream, selectedTopic, snapshot, address, onNavigate }: ContractLinks & {
  stream: StudioPulseStream;
  selectedTopic?: string;
  snapshot: StudioSnapshot;
}) {
  const topics = Object.entries(stream.topics);
  const shown = selectedTopic !== undefined && Object.hasOwn(stream.topics, selectedTopic)
    ? [[selectedTopic, stream.topics[selectedTopic]] as const]
    : topics;
  const publishers = snapshot.service_contracts.filter((s) => s.publishes.some((e) => e.stream_key === stream.key));
  const subscribers = snapshot.service_contracts.filter((s) => s.subscribes.some((e) => e.stream_key === stream.key));
  return (
    <div className="ct-view">
      {selectedTopic === undefined ? null : (
        <div className="ct-back">
          <WorkspaceLink address={address({ kind: "contracts", serviceKey: `stream:${stream.key}` })} onNavigate={onNavigate}>
            ‹ <code>{stream.key}</code>
          </WorkspaceLink>
        </div>
      )}
      <div className="ct-head">
        <h2><code>{selectedTopic ?? stream.key}</code><Badge>Event stream</Badge></h2>
      </div>
      <p className="ct-meta">{stream.unbounded ? "Unbounded stream" : `Max length ${stream.max_len.toLocaleString()} events`}</p>
      {stream.description === undefined ? null : <p className="ct-sum">{stream.description}</p>}
      {publishers.length > 0 || subscribers.length > 0 ? (
        <dl className="ct-facts">
          {publishers.length === 0 ? null : (
            <div><dt>Published by</dt><dd>{publishers.map((s) => s.service_key).join(", ")}</dd></div>
          )}
          {subscribers.length === 0 ? null : (
            <div><dt>Subscribed by</dt><dd>{subscribers.map((s) => s.service_key).join(", ")}</dd></div>
          )}
        </dl>
      ) : null}
      <section className="ct-sec">
        <h3>{selectedTopic === undefined ? "Topics" : "Payload"}</h3>
        <dl className="ct-fields">
          {shown.map(([topic, payload]) => {
            const type = stream.types.find((item) => item.type_key === payload.type_key);
            return (
              <div key={topic}>
                <dt>
                  <code>{topic}</code>
                  <span className="ct-type"><code>{payload.type_name}</code></span>
                </dt>
                {payload.description === undefined ? null : <dd>{payload.description}</dd>}
                {type === undefined ? null : <dd><ContractValue value={type.value} resolver={{ types: stream.types }} /></dd>}
              </div>
            );
          })}
        </dl>
      </section>
    </div>
  );
}

// PoolContract displays a Pulse worker pool and its declared job payloads.
function PoolContract({ pool, selectedJob, snapshot, address, onNavigate }: ContractLinks & {
  pool: StudioPulsePool;
  selectedJob?: string;
  snapshot: StudioSnapshot;
}) {
  const jobs = Object.entries(pool.jobs);
  const shown = selectedJob !== undefined && Object.hasOwn(pool.jobs, selectedJob)
    ? [[selectedJob, pool.jobs[selectedJob]] as const]
    : jobs;
  const dispatchers = snapshot.service_contracts.filter((s) => s.dispatches.some((j) => j.pool_key === pool.key));
  const processors = snapshot.service_contracts.filter((s) => s.processes.some((j) => j.pool_key === pool.key));
  return (
    <div className="ct-view">
      {selectedJob === undefined ? null : (
        <div className="ct-back">
          <WorkspaceLink address={address({ kind: "contracts", serviceKey: `pool:${pool.key}` })} onNavigate={onNavigate}>
            ‹ <code>{pool.key}</code>
          </WorkspaceLink>
        </div>
      )}
      <div className="ct-head">
        <h2><code>{selectedJob ?? pool.key}</code><Badge>Job pool</Badge></h2>
      </div>
      <p className="ct-meta">
        Max queued jobs: {pool.max_queued_jobs.toLocaleString()}
        {pool.recovery_grace === undefined ? "" : ` · Recovery grace ${pool.recovery_grace}`}
      </p>
      {pool.description === undefined ? null : <p className="ct-sum">{pool.description}</p>}
      {dispatchers.length > 0 || processors.length > 0 ? (
        <dl className="ct-facts">
          {dispatchers.length === 0 ? null : (
            <div><dt>Dispatched by</dt><dd>{dispatchers.map((s) => s.service_key).join(", ")}</dd></div>
          )}
          {processors.length === 0 ? null : (
            <div><dt>Processed by</dt><dd>{processors.map((s) => s.service_key).join(", ")}</dd></div>
          )}
        </dl>
      ) : null}
      <section className="ct-sec">
        <h3>{selectedJob === undefined ? "Jobs" : "Payload"}</h3>
        <dl className="ct-fields">
          {shown.map(([job, payload]) => {
            const type = pool.types.find((item) => item.type_key === payload.type_key);
            return (
              <div key={job}>
                <dt>
                  <code>{job}</code>
                  <span className="ct-type"><code>{payload.type_name}</code></span>
                </dt>
                {payload.description === undefined ? null : <dd>{payload.description}</dd>}
                {type === undefined ? null : <dd><ContractValue value={type.value} resolver={{ types: pool.types }} /></dd>}
              </div>
            );
          })}
        </dl>
      </section>
    </div>
  );
}

// formatServiceAreas keeps distinct Area titles clean and disambiguates
// same-title Areas belonging to different Stories by appending their Story name.
export function formatServiceAreas(
  areaKeys: readonly string[],
  areas: readonly StudioArea[],
): string[] {
  const byKey = new Map<string, StudioArea>();
  for (const area of areas) byKey.set(area.key, area);
  const resolved = areaKeys.map((key) => ({ key, area: byKey.get(key) }));
  const storiesByTitle = new Map<string, Set<string>>();
  for (const item of resolved) {
    if (item.area === undefined) continue;
    let stories = storiesByTitle.get(item.area.title);
    if (stories === undefined) {
      stories = new Set<string>();
      storiesByTitle.set(item.area.title, stories);
    }
    stories.add(item.area.story);
  }
  return resolved.map(({ key, area }) => {
    if (area === undefined) return key;
    if ((storiesByTitle.get(area.title)?.size ?? 0) > 1) {
      return `${area.title} (${area.story})`;
    }
    return area.title;
  });
}

// ServiceRecords lists named types, clients, events, jobs, agents, and agent tools cleanly.
function ServiceRecords({ service, snapshot, resolver, address, onNavigate }: ContractLinks & {
  service: StudioServiceContract;
  snapshot: StudioSnapshot;
  resolver: TypeResolver;
}) {
  const events = [
    ...service.publishes.map((event) => ({ ...event, action: "Publishes" })),
    ...service.subscribes.map((event) => ({ ...event, action: "Subscribes to" })),
  ];
  const jobs = [
    ...service.dispatches.map((job) => ({ ...job, action: "Dispatches" })),
    ...service.processes.map((job) => ({ ...job, action: "Processes" })),
  ];
  const modelLabels = service.clients.length > 0 ? modelItemLabels(snapshot.model_json) : undefined;
  return (
    <>
      {events.length === 0 ? null : (
        <section className="ct-sec">
          <h3>Events</h3>
          <dl className="ct-fields">
            {events.map((event) => {
              const stream = snapshot.pulse_streams.find((item) => item.key === event.stream_key);
              const payload = stream?.topics[event.topic];
              return (
                <div key={`${event.action}/${event.stream_key}/${event.topic}`}>
                  <dt>
                    <span>{event.action}</span>
                    <WorkspaceLink
                      address={address({ kind: "contracts", serviceKey: `stream:${event.stream_key}`, exposure: event.topic })}
                      onNavigate={onNavigate}
                    >
                      <code>{event.stream_key}/{event.topic}</code>
                    </WorkspaceLink>
                    {payload === undefined ? null : <span className="ct-type"><code>{payload.type_name}</code></span>}
                  </dt>
                  {payload?.description === undefined ? null : <dd>{payload.description}</dd>}
                </div>
              );
            })}
          </dl>
        </section>
      )}
      {jobs.length === 0 ? null : (
        <section className="ct-sec">
          <h3>Jobs</h3>
          <dl className="ct-fields">
            {jobs.map((job) => {
              const pool = snapshot.pulse_pools.find((item) => item.key === job.pool_key);
              const payload = pool?.jobs[job.job_type];
              return (
                <div key={`${job.action}/${job.pool_key}/${job.job_type}`}>
                  <dt>
                    <span>{job.action}</span>
                    <WorkspaceLink
                      address={address({ kind: "contracts", serviceKey: `pool:${job.pool_key}`, exposure: job.job_type })}
                      onNavigate={onNavigate}
                    >
                      <code>{job.pool_key}/{job.job_type}</code>
                    </WorkspaceLink>
                    {payload === undefined ? null : <span className="ct-type"><code>{payload.type_name}</code></span>}
                  </dt>
                  {payload?.description === undefined ? null : <dd>{payload.description}</dd>}
                </div>
              );
            })}
          </dl>
        </section>
      )}
      {service.clients.length === 0 ? null : (
        <section className="ct-sec">
          <h3>Clients it uses</h3>
          <dl className="ct-clients">
            {service.clients.map((client) => {
              const target = serviceContractForClient(snapshot.service_contracts, client);
              const modelKey = modelClientTarget(client);
              const targetID = target?.service_key ?? client.target_key;
              const targetName = target?.title ?? (modelKey === undefined ? undefined : modelLabels?.get(modelKey)) ?? targetID;
              const showPackage = client.package_name !== "" && client.package_name !== targetID;
              return (
                <div key={client.doc_symbol}>
                  <dt>
                    {target === undefined ? (targetName === targetID ? <code>{targetID}</code> : <strong>{targetName}</strong>) : (
                      <WorkspaceLink address={address({ kind: "contracts", serviceKey: target.service_key })} onNavigate={onNavigate}>
                        {targetName} contract
                      </WorkspaceLink>
                    )}
                    <span className="ct-note">
                      {CLIENT_KIND_LABELS[client.kind] ?? client.kind}
                      {targetName === targetID ? null : (
                        <> · {target === undefined ? "Diagram ID" : "Goa service"} <code>{targetID}</code></>
                      )}
                      {showPackage ? <> · <code>{client.package_name}</code></> : null}
                    </span>
                  </dt>
                  <dd>
                    {client.operations.map((operation) => {
                      const targetMethod = target?.methods.find(
                        (item) => item.name === operation && (item.kind === client.kind || item.kind.startsWith(client.kind + "_")),
                      );
                      return targetMethod === undefined || target === undefined ? (
                        <code key={operation}>{operation}</code>
                      ) : (
                        <WorkspaceLink
                          key={operation}
                          address={address({ kind: "contracts", serviceKey: target.service_key, exposure: targetMethod.exposure_key })}
                          onNavigate={onNavigate}
                        >
                          <code>{operation}</code>
                        </WorkspaceLink>
                      );
                    })}
                  </dd>
                </div>
              );
            })}
          </dl>
        </section>
      )}
      {service.types.length === 0 ? null : (
        <section className="ct-sec">
          <h3>Types</h3>
          <ul className="ct-inline-links">
            {service.types.map((type) => (
              <li key={type.type_key}>{resolver.openType?.(type.type_key, type.name) ?? <code>{type.name}</code>}</li>
            ))}
          </ul>
        </section>
      )}
      {service.agents.length === 0 ? null : (
        <section className="ct-sec">
          <h3>Agents</h3>
          <dl className="ct-fields">
            {service.agents.map((agent) => (
              <div key={agent.agent_id}>
                <dt>
                  <code>{agent.agent_id}</code>
                  <span className="ct-type">
                    Max {agent.max_tool_calls} tool calls · {agent.max_execution_seconds}s budget · {agent.max_recovery_turns} recovery turns
                  </span>
                </dt>
              </div>
            ))}
          </dl>
        </section>
      )}
      {service.agent_tools.length === 0 ? null : (
        <section className="ct-sec">
          <h3>Agent tools</h3>
          <dl className="ct-fields">
            {service.agent_tools.map((tool) => <ToolRecord key={tool.id} tool={tool} work={toolWorkNote(snapshot, tool)}
              link={<WorkspaceLink address={address({ kind: "contracts", serviceKey: service.service_key, exposure: tool.id })}
                onNavigate={onNavigate}>{actionName(tool.name)}</WorkspaceLink>}
              usage={<ActionUsage snapshot={snapshot} address={address} onNavigate={onNavigate}
                serviceKey={service.service_key} toolKey={tool.id} />} />)}
          </dl>
        </section>
      )}
    </>
  );
}
