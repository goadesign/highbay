// Contracts shows the evaluated service, the chosen exposure, and its declared wire behavior.
import React, { useState } from "react";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import { Button, Ledger, LedgerRow, Select, TextInput, WorkspaceLink } from "../../ui";
import type {
  StudioContractValue, StudioMethod, StudioServiceContract, StudioSnapshot, StudioWireField, ToolContract,
} from "../../types";

interface ContractLinks {
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
}

const exposureLabels: Record<StudioMethod["kind"], string> = {
  http: "HTTP", http_sse: "HTTP event stream", http_websocket: "HTTP WebSocket", grpc: "gRPC",
  grpc_stream: "gRPC stream", mcp_tool: "MCP tool", mcp_resource: "MCP resource",
};

// gRPC publishes stable names for its numbered response statuses.
const grpcStatuses = [
  "OK", "Canceled", "Unknown", "InvalidArgument", "DeadlineExceeded", "NotFound", "AlreadyExists", "PermissionDenied",
  "ResourceExhausted", "FailedPrecondition", "Aborted", "OutOfRange", "Unimplemented", "Internal", "Unavailable", "DataLoss", "Unauthenticated",
];

// ContractsView links a service, then an exact exposure or named type within it.
export function ContractsView({ snapshot, position, address, onNavigate }: ContractLinks & {
  snapshot: StudioSnapshot;
  position: Extract<DesignPosition, { kind: "contracts" }>;
}) {
  const [search, setSearch] = useState("");
  const term = search.trim().toLowerCase();
  const services = snapshot.service_contracts.filter((service) => [service.title, service.service_key,
    ...service.methods.map((method) => method.name), ...service.publishes.map((event) => event.topic),
    ...service.subscribes.map((event) => event.topic),
  ].some((label) => label.toLowerCase().includes(term)));
  const service = position.serviceKey === undefined ? services[0] : snapshot.service_contracts.find((item) => item.service_key === position.serviceKey);
  const method = service?.methods.find((item) => item.exposure_key === position.exposure);
  const type = service?.types.find((item) => item.type_key === position.typeKey);
  const openType = (key: string, label: string) => (
    <WorkspaceLink address={address({ kind: "contracts", serviceKey: service?.service_key, typeKey: key })} onNavigate={onNavigate}>
      <code>{label}</code>
    </WorkspaceLink>
  );
  return <div className="inspect-reading">
    <aside className="inspect-list" aria-label="Services">
      <label>Search contracts<TextInput type="search" placeholder="Find a service, method, or topic…" value={search}
        autoCorrect="off" autoCapitalize="none" spellCheck={false}
        onChange={(event) => setSearch(event.currentTarget.value)} /></label>
      {services.length === 0 ? null : <>
        <label className="contract-picker">Service<Select
          aria-label="Service"
          value={service?.service_key ?? ""}
          options={[
            { value: "", label: "Choose a service" },
            ...services.map((item) => ({ value: item.service_key, label: item.title })),
          ]}
          onValueChange={(next) =>
            onNavigate(address({ kind: "contracts", serviceKey: next || undefined }))}
        /></label>
        <div className="contract-menu"><Ledger label="Services">
          {services.map((item) => <LedgerRow key={item.service_key}>
            <WorkspaceLink address={address({ kind: "contracts", serviceKey: item.service_key })}
              current={service?.service_key === item.service_key} onNavigate={onNavigate}>{item.title}</WorkspaceLink>
          </LedgerRow>)}
        </Ledger></div>
      </>}
      {services.length === 0 && term !== "" ? <p>No matching service.</p> : null}
    </aside>
    <section className="inspect-record" aria-label="Selected contract">
      {service === undefined ? <p>{position.serviceKey === undefined ? "The design has no evaluated service contracts." : "This service is unavailable in the selected design."}</p> : <>
        <h2>{service.title}</h2>
        {service.description === undefined ? null : <p>{service.description}</p>}
        {service.doc_file === undefined ? null : <WorkspaceLink address={address({ kind: "document", file: service.doc_file })}
          onNavigate={onNavigate}>Read in Design doc</WorkspaceLink>}
        {service.methods.length === 0 ? null : <>
          <label className="contract-picker">Method<Select
            aria-label="Method"
            value={method?.exposure_key ?? ""}
            options={[
              { value: "", label: "Service overview" },
              ...service.methods.map((item) => ({
                value: item.exposure_key,
                label: `${item.name} · ${exposureLabels[item.kind]}`,
              })),
            ]}
            onValueChange={(next) =>
              onNavigate(address({ kind: "contracts", serviceKey: service.service_key, exposure: next || undefined }))}
          /></label>
          <div className="contract-menu"><Ledger label="Methods">
            {service.methods.map((item) => <LedgerRow key={item.exposure_key}>
              <WorkspaceLink address={address({ kind: "contracts", serviceKey: service.service_key, exposure: item.exposure_key })}
                current={item.exposure_key === method?.exposure_key} onNavigate={onNavigate}>
                {item.name} · {exposureLabels[item.kind]}
              </WorkspaceLink>
            </LedgerRow>)}
          </Ledger></div>
        </>}
        {position.exposure !== undefined && method === undefined ? <p>This operation is unavailable in the selected design.</p> : null}
        {position.typeKey !== undefined && type === undefined ? <p>This type is unavailable in the selected design.</p> : null}
        {method === undefined ? null : <MethodContract method={method} openType={openType} address={address} onNavigate={onNavigate} />}
        {type === undefined ? null : <section>
          <h3>{type.name}</h3>
          {type.media_type === undefined ? null : <p><code>{type.media_type}</code></p>}
          <ContractValue value={type.value} openType={openType} />
        </section>}
        {method !== undefined || type !== undefined ? null : <ServiceRecords service={service} snapshot={snapshot}
          openType={openType} address={address} onNavigate={onNavigate} />}
      </>}
    </section>
  </div>;
}

// MethodContract presents the declared data separately from its wire mapping.
function MethodContract({ method, openType, address, onNavigate }: ContractLinks & {
  method: StudioMethod;
  openType: (key: string, label: string) => React.ReactNode;
}) {
  const grpc = method.kind === "grpc" || method.kind === "grpc_stream";
  const values = [
    { label: "Takes", value: method.payload }, { label: "Returns", value: method.result },
    { label: "Stream input", value: method.streaming_payload }, { label: "Stream output", value: method.streaming_result },
    { label: "Wire request body", value: method.wire.request }, { label: "Wire stream request", value: method.wire.stream_request },
  ];
  return <section aria-label={`${method.name} · ${exposureLabels[method.kind]}`}>
    {method.description === undefined ? null : <p>{method.description}</p>}
    {method.wire.protocol_method === undefined ? null : <p><code>{method.wire.protocol_method}</code></p>}
    {method.wire.routes?.map(({ verb, path }) => <p key={verb + path}><code>{verb} {path}</code></p>)}
    {method.wire.resource_uri === undefined ? null : <p><code>{method.wire.resource_uri}</code></p>}
    {method.wire.resource_mime_type === undefined ? null : <p>Media type <code>{method.wire.resource_mime_type}</code></p>}
    {method.wire.request_encoding === undefined ? null : <p>Request encoding <code>{method.wire.request_encoding}</code></p>}
    {method.wire.body_attribute === undefined ? null : <p>Body uses <code>{method.wire.body_attribute}</code></p>}
    {method.wire.query_map_attribute === undefined ? null : <p>Query map uses <code>{method.wire.query_map_attribute}</code></p>}
    {method.access.length === 0 ? null : <section>
      <h3>Who may call it</h3>
      <ul>{method.access.map((rule, index) => <li key={index}>
        {rule.schemes.map((scheme, ordinal) => <p key={ordinal}>
          {scheme.name ?? scheme.kind}{scheme.name === undefined ? "" : ` (${scheme.kind})`}
          {scheme.wire_name === undefined ? "" : ` · ${scheme.wire_name}`}{scheme.location === undefined ? "" : ` in ${scheme.location}`}
        </p>)}
        {rule.scopes.length === 0 ? null : <p>Scopes {rule.scopes.join(", ")}</p>}
      </li>)}</ul>
    </section>}
    {method.callers.length === 0 ? null : <section>
      <h3>Declared callers</h3>
      <ul>{method.callers.map((caller) => <li key={caller.relationship_key}>
        <WorkspaceLink address={address({ kind: "architecture", selection: caller.relationship_key })} onNavigate={onNavigate}>
          {caller.service_key ?? caller.caller_key}
        </WorkspaceLink>
      </li>)}</ul>
    </section>}
    {values.map(({ label, value }) => value === undefined ? null : <section key={label}>
      <h3>{label}</h3><ContractValue value={value} openType={openType} />
    </section>)}
    {method.wire.request_fields.length === 0 ? null : <section>
      <h3>Request fields on the wire</h3><WireFields fields={method.wire.request_fields} openType={openType} />
    </section>}
    {method.wire.responses.length === 0 ? null : <section>
      <h3>Responses on the wire</h3>
      <ul>{method.wire.responses.map((response, index) => <li key={index}>
        {response.code === undefined ? null : <strong>{grpc ? `${grpcStatuses[response.code] ?? "Status"} (${response.code})` : response.code}</strong>}
        {response.error_name === undefined && response.description === undefined ? null : ` ${response.error_name ?? response.description}`}
        {response.error_name === undefined || response.description === undefined ? null : <p>{response.description}</p>}
        {response.attribute === undefined ? null : <p>Body uses <code>{response.attribute}</code></p>}
        {response.content_type === undefined ? null : <p><code>{response.content_type}</code></p>}
        {response.when_attribute === undefined ? null : <p>When <code>{response.when_attribute} = {response.when_value}</code></p>}
        {response.body === undefined ? null : <ContractValue value={response.body} openType={openType} />}
        {response.fields.length === 0 ? null : <WireFields fields={response.fields} openType={openType} />}
      </li>)}</ul>
    </section>}
    {method.errors.length === 0 ? null : <section>
      <h3>Errors</h3>
      <ul>{method.errors.map((error) => <li key={error.name}>
        <strong>{error.name}</strong>{error.description === undefined ? null : <p>{error.description}</p>}
        <ContractValue value={error.value} openType={openType} />
      </li>)}</ul>
    </section>}
  </section>;
}

// ServiceRecords lists modeled state, named types, clients, event payloads, and agents.
function ServiceRecords({ service, snapshot, openType, address, onNavigate }: ContractLinks & {
  service: StudioServiceContract;
  snapshot: StudioSnapshot;
  openType: (key: string, label: string) => React.ReactNode;
}) {
  const events = [...service.publishes.map((event) => ({ ...event, action: "Publishes" })),
    ...service.subscribes.map((event) => ({ ...event, action: "Subscribes to" }))];
  const jobs = [...service.dispatches.map((job) => ({ ...job, action: "Dispatches" })),
    ...service.processes.map((job) => ({ ...job, action: "Processes" }))];
  return <>
    {service.owned_state.length === 0 ? null : <section><h3>Owns</h3><ul>{service.owned_state.map((name) => <li key={name}>{name}</li>)}</ul></section>}
    {service.types.length === 0 ? null : <section><h3>Types</h3><ul>{service.types.map((type) => <li key={type.type_key}>{openType(type.type_key, type.name)}</li>)}</ul></section>}
    {service.clients.length === 0 ? null : <section>
      <h3>Clients it uses</h3>
      <ul>{service.clients.map((client) => <li key={client.doc_symbol}>
        <code>{client.package_name}</code> · {client.kind}
        <ul>{client.operations.map((operation) => {
          const target = snapshot.service_contracts.find((item) => item.service_key === client.target_key);
          const method = target?.methods.find((item) => item.name === operation &&
            (item.kind === client.kind || item.kind.startsWith(client.kind + "_")));
          return <li key={operation}>{method === undefined || target === undefined ? operation : (
            <WorkspaceLink address={address({ kind: "contracts", serviceKey: target.service_key, exposure: method.exposure_key })}
              onNavigate={onNavigate}>{operation}</WorkspaceLink>
          )}</li>;
        })}</ul>
      </li>)}</ul>
    </section>}
    {events.length === 0 ? null : <section><h3>Events</h3><ul>{events.map((event) => {
      const stream = snapshot.pulse_streams.find((item) => item.key === event.stream_key);
      const payload = stream?.topics[event.topic];
      const type = stream?.types.find((item) => item.type_key === payload?.type_key);
      return <li key={`${event.action}/${event.stream_key}/${event.topic}`}>
        {event.action} <code>{event.stream_key}/{event.topic}</code>
        {payload === undefined ? null : <p>{payload.type_name}{payload.description === undefined ? "" : ` · ${payload.description}`}</p>}
        {type === undefined ? null : <ContractValue value={type.value} />}
      </li>;
    })}</ul></section>}
    {jobs.length === 0 ? null : <section><h3>Jobs</h3><ul>{jobs.map((job) => {
      const pool = snapshot.pulse_pools.find((item) => item.key === job.pool_key);
      const payload = pool?.jobs[job.job_type];
      const type = pool?.types.find((item) => item.type_key === payload?.type_key);
      return <li key={`${job.action}/${job.pool_key}/${job.job_type}`}>
        {job.action} <code>{job.pool_key}/{job.job_type}</code>
        {payload === undefined ? null : <p>{payload.type_name}{payload.description === undefined ? "" : ` · ${payload.description}`}</p>}
        {type === undefined ? null : <ContractValue value={type.value} />}
      </li>;
    })}</ul></section>}
    {service.agents.length === 0 ? null : <section><h3>Agents</h3><ul>{service.agents.map((agent) => <li key={agent.agent_id}>{agent.agent_id}</li>)}</ul></section>}
    {service.agent_tools.length === 0 ? null : <section><h3>Agent tools</h3><ul>{service.agent_tools.map((tool) => <ToolRecord key={tool.id} tool={tool} />)}</ul></section>}
  </>;
}

// ToolRecord opens a tool's declarations only when the reader asks to see them.
function ToolRecord({ tool }: { tool: ToolContract }) {
  const [open, setOpen] = useState(false);
  return <li>
    <strong>{tool.name}</strong> · {tool.toolset}<p>{tool.description}</p>
    {tool.requires_confirmation ? <p>Waits for a person’s approval</p> : null}
    <Button variant="ghost" aria-expanded={open} onClick={() => setOpen(!open)}>{open ? "Hide schemas" : "View schemas"}</Button>
    {open ? <><pre><code>{tool.args_schema}</code></pre><pre><code>{tool.return_schema}</code></pre></> : null}
  </li>;
}

// WireFields distinguishes the declared attribute from the serialized field name.
function WireFields({ fields, openType }: { fields: StudioWireField[]; openType: (key: string, label: string) => React.ReactNode }) {
  return <ul>{fields.map((field) => <li key={`${field.location}/${field.wire_name}`}>
    <code>{field.attribute}</code> → {field.location} <code>{field.wire_name}</code> · {field.required ? "Required" : "Optional"}
    <ContractValue value={field.value} openType={openType} />
  </li>)}</ul>;
}

// ContractValue displays the declared shape and preserves nested collection rules.
function ContractValue({ value, openType }: { value: StudioContractValue; openType?: (key: string, label: string) => React.ReactNode }) {
  const rules = value.validation;
  const checks = [
    ["Minimum", rules?.minimum], ["Greater than", rules?.exclusive_minimum],
    ["Maximum", rules?.maximum], ["Less than", rules?.exclusive_maximum],
    ["Minimum length", rules?.min_length], ["Maximum length", rules?.max_length],
    ["Format", rules?.format], ["Pattern", rules?.pattern], ["Default", value.default_json],
    ["Allowed values", rules?.enum_json?.join(", ")], ["Required fields", rules?.required_fields?.join(", ")],
  ].filter(([, item]) => item !== undefined);
  return <div className="contract-value">
    <p>{value.type_key !== undefined && openType !== undefined ? openType(value.type_key, value.type) : <code>{value.type}</code>}
      {value.description === undefined ? null : ` · ${value.description}`}
    </p>
    {checks.length === 0 ? null : <dl>{checks.map(([label, item]) => <React.Fragment key={label}><dt>{label}</dt><dd><code>{item}</code></dd></React.Fragment>)}</dl>}
    {value.non_nullable_items ? <p>Items cannot be null.</p> : null}
    {value.fields === undefined ? null : <ul>{value.fields.map((field) => <li key={field.name}>
      <strong>{field.name}</strong> · {field.required ? "Required" : "Optional"}
      {field.number === undefined ? null : ` · Field ${field.number}`}
      <ContractValue value={field.value} openType={openType} />
    </li>)}</ul>}
    {value.union === undefined ? null : <p>
      {value.union.untagged ? "Untagged variants" : "Tagged variants"}{value.union.flatten ? " · Flattened" : ""}
      {value.union.type_field === undefined ? "" : ` · Type field ${value.union.type_field}`}
      {value.union.value_field === undefined ? "" : ` · Value field ${value.union.value_field}`}
    </p>}
    {value.item === undefined ? null : <section><strong>Array item</strong><ContractValue value={value.item} openType={openType} /></section>}
    {value.key === undefined ? null : <section><strong>Map key</strong><ContractValue value={value.key} openType={openType} /></section>}
    {value.value === undefined ? null : <section><strong>Map value</strong><ContractValue value={value.value} openType={openType} /></section>}
    {value.examples?.map((example, index) => <figure key={index}>
      <figcaption>{example.summary ?? "Example"}</figcaption>
      {example.description === undefined ? null : <p>{example.description}</p>}
      <pre><code>{example.value_json}</code></pre>
    </figure>)}
  </div>;
}
