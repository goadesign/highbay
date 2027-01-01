// Contract value and schema renderers for Goa exposures, wire fields, named
// types, and agent tools inside the Contracts view.
import React, { useState } from "react";
import { Button, Icon } from "../../ui";
import type {
  StudioContractType, StudioContractValue, StudioMethod, StudioWireField, ToolContract,
} from "../../types";

export type TypeResolver = {
  types: readonly StudioContractType[];
  openType?: (key: string, label: string) => React.ReactNode;
};

export const exposureLabels: Record<StudioMethod["kind"], string> = {
  http: "HTTP", http_sse: "HTTP event stream", http_websocket: "HTTP WebSocket", grpc: "gRPC",
  grpc_stream: "gRPC stream", mcp_tool: "MCP tool", mcp_resource: "MCP resource",
};

export const grpcStatuses = [
  "OK", "Canceled", "Unknown", "InvalidArgument", "DeadlineExceeded", "NotFound", "AlreadyExists", "PermissionDenied",
  "ResourceExhausted", "FailedPrecondition", "Aborted", "OutOfRange", "Unimplemented", "Internal", "Unavailable", "DataLoss", "Unauthenticated",
];

// TypeDetailPanel renders one named Goa type outside a method view.
export function TypeDetailPanel({ type, resolver }: { type: StudioContractType; resolver: TypeResolver }) {
  return (
    <section className="ct-view">
      <div className="ct-head">
        <h2><code>{type.name}</code></h2>
      </div>
      {type.media_type === undefined ? null : <p className="ct-meta"><code>{type.media_type}</code></p>}
      <ContractValue value={type.value} resolver={resolver} />
    </section>
  );
}

// ToolRecord opens a Goa-AI agent tool's argument and return schemas only when requested.
export function ToolRecord({ tool, link, work, usage }: { tool: ToolContract; link?: React.ReactNode; work?: string; usage?: React.ReactNode }) {
  const [open, setOpen] = useState(false);
  return (
    <div>
      <dt>
        {link ?? <code>{tool.name}</code>}
        <span className="ct-type"> · {tool.toolset}{tool.bounded_result ? " · BoundedResult" : ""}</span>
      </dt>
      <dd>
        <p>{tool.description}</p>
        {work === undefined ? null : <p className="ct-note">{work}</p>}
        {usage}
        {tool.requires_confirmation ? <p className="ct-note">Waits for a person’s approval</p> : null}
        <Button variant="ghost" aria-expanded={open} onClick={() => setOpen(!open)}>
          <Icon name={open ? "caret" : "chevron"} />{open ? "Hide schemas" : "View schemas"}
        </Button>
        {open ? <><pre><code>{tool.args_schema}</code></pre><pre><code>{tool.return_schema}</code></pre></> : null}
      </dd>
    </div>
  );
}

// WireFields distinguishes each declared Goa attribute from its serialized wire field.
export function WireFields({ fields, resolver }: { fields: StudioWireField[]; resolver: TypeResolver }) {
  return (
    <dl className="ct-fields">
      {fields.map((field) => (
        <div key={`${field.location}/${field.wire_name}`}>
          <dt>
            <code>{field.attribute}</code>
            <span className="ct-type">
              → {field.location} <code>{field.wire_name}</code> · {field.required ? "required" : "optional"}
            </span>
          </dt>
          <dd><ContractValue value={field.value} resolver={resolver} inlineSummary /></dd>
        </div>
      ))}
    </dl>
  );
}

// ContractValue renders structured object and union fields as DDD .ct-fields cards while
// preserving recursive named types, collections, validation rules, and concrete examples.
export function ContractValue({ value, resolver, inlineSummary = false }: {
  value: StudioContractValue;
  resolver: TypeResolver;
  inlineSummary?: boolean;
}) {
  const typeName = resolveTypeDisplay(value, resolver);
  const rules = validationSummary(value);
  const isUnion = value.union !== undefined;

  if (value.fields !== undefined && value.fields.length > 0 && !inlineSummary) {
    return (
      <dl className="ct-fields">
        {value.fields.map((field) => {
          const fieldTypeName = resolveTypeDisplay(field.value, resolver);
          const fieldRules = validationSummary(field.value);
          const requirement = isUnion ? "variant" : field.required ? "required" : "optional";
          const metaParts = [
            ...fieldRules,
            requirement,
            ...(field.number === undefined ? [] : [`field ${field.number}`]),
          ];
          return (
            <div key={field.name}>
              <dt>
                <code>{field.name}</code>
                <span className="ct-type">
                  {field.value.type_key !== undefined && resolver.openType !== undefined
                    ? resolver.openType(field.value.type_key, fieldTypeName)
                    : <code>{fieldTypeName}</code>}
                  {metaParts.length === 0 ? null : ` · ${metaParts.join(" · ")}`}
                </span>
              </dt>
              {field.value.description === undefined ? null : <dd>{field.value.description}</dd>}
              {field.value.fields !== undefined || field.value.item !== undefined || field.value.key !== undefined || field.value.value !== undefined ? (
                <dd className="ct-nested">
                  <ContractValue value={field.value} resolver={resolver} />
                </dd>
              ) : null}
            </div>
          );
        })}
      </dl>
    );
  }

  return (
    <dl className="ct-fields">
      <div>
        <dt>
          <span className="ct-type">
            {value.type_key !== undefined && resolver.openType !== undefined
              ? resolver.openType(value.type_key, typeName)
              : <code>{typeName}</code>}
            {rules.length === 0 ? null : ` · ${rules.join(" · ")}`}
          </span>
        </dt>
        {value.description === undefined ? null : <dd>{value.description}</dd>}
        {value.union === undefined ? null : (
          <dd className="ct-note">
            {value.union.untagged ? "Untagged variants" : "Tagged variants"}
            {value.union.flatten ? " · Flattened" : ""}
            {value.union.type_field === undefined ? "" : ` · Type field ${value.union.type_field}`}
            {value.union.value_field === undefined ? "" : ` · Value field ${value.union.value_field}`}
          </dd>
        )}
        {value.item === undefined ? null : (
          <dd className="ct-nested">
            <span className="ct-note">Array item</span>
            <ContractValue value={value.item} resolver={resolver} />
          </dd>
        )}
        {value.key === undefined ? null : (
          <dd className="ct-nested">
            <span className="ct-note">Map key</span>
            <ContractValue value={value.key} resolver={resolver} />
          </dd>
        )}
        {value.value === undefined ? null : (
          <dd className="ct-nested">
            <span className="ct-note">Map value</span>
            <ContractValue value={value.value} resolver={resolver} />
          </dd>
        )}
        {value.examples?.map((example, index) => (
          <dd key={index}>
            <figure className="ct-example">
              <figcaption>{example.summary ?? "Example"}</figcaption>
              {example.description === undefined ? null : <p className="ct-note">{example.description}</p>}
              <pre><code>{example.value_json}</code></pre>
            </figure>
          </dd>
        ))}
      </div>
    </dl>
  );
}

// methodWireSummary builds a concise one-line transport route/method summary for lists and headers.
export function methodWireSummary(method: StudioMethod): string | undefined {
  const parts: string[] = [];
  if (method.wire.protocol_method !== undefined) parts.push(method.wire.protocol_method);
  if (method.wire.routes !== undefined) {
    for (const route of method.wire.routes) parts.push(`${route.verb} ${route.path}`);
  }
  if (method.wire.resource_uri !== undefined) parts.push(method.wire.resource_uri);
  if (method.wire.request_encoding !== undefined) parts.push(method.wire.request_encoding);
  if (method.wire.resource_mime_type !== undefined) parts.push(method.wire.resource_mime_type);
  return parts.length === 0 ? undefined : parts.join(" · ");
}

// resolveTypeDisplay replaces the backend's placeholder "named" type marker with the declared type name.
function resolveTypeDisplay(value: StudioContractValue, resolver: TypeResolver): string {
  if (value.type_key !== undefined) {
    const found = resolver.types.find((item) => item.type_key === value.type_key);
    if (found !== undefined) return found.name;
  }
  return value.type;
}

// validationSummary formats Goa validation rules into concise inline text.
function validationSummary(value: StudioContractValue): string[] {
  const rules = value.validation;
  const parts: string[] = [];
  if (rules?.format !== undefined) parts.push(rules.format);
  if (rules?.enum_json !== undefined && rules.enum_json.length > 0) parts.push(rules.enum_json.join(" | "));
  if (rules?.minimum !== undefined) parts.push(`>= ${rules.minimum}`);
  if (rules?.exclusive_minimum !== undefined) parts.push(`> ${rules.exclusive_minimum}`);
  if (rules?.maximum !== undefined) parts.push(`<= ${rules.maximum}`);
  if (rules?.exclusive_maximum !== undefined) parts.push(`< ${rules.exclusive_maximum}`);
  if (rules?.min_length !== undefined) parts.push(`min len ${rules.min_length}`);
  if (rules?.max_length !== undefined) parts.push(`max len ${rules.max_length}`);
  if (rules?.pattern !== undefined) parts.push(`/${rules.pattern}/`);
  if (value.default_json !== undefined) parts.push(`default ${value.default_json}`);
  if (value.non_nullable_items) parts.push("non-null items");
  return parts;
}
