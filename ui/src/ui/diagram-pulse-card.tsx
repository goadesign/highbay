// One stream or job pool inside a box's details. The box's own arrows name it,
// so the entry describes the resource and never the box.
import React from "react";
import type { DesignPosition, WorkspaceAddress } from "../domain/journey";
import type { StudioServiceContract } from "../types";
import { DIFF_MARK_META, type PulseResource } from "./diagram-card-data";
import { Badge } from "./primitives";
import { WorkspaceLink } from "./workspace-bar";

// PulseResourceDetails shows what the resource holds, who uses it, and what the
// proposal changes about it. Its key and each topic or job open in Contracts.
export function PulseResourceDetails({ resource, address, onNavigate, contractLink }: {
  resource: PulseResource;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  // contractLink draws a service the way the rest of the card links it.
  contractLink: (service: StudioServiceContract) => React.ReactNode;
}) {
  const { change, contractKey } = resource;
  const mark = change === undefined ? undefined : DIFF_MARK_META.find((item) => item.mark === change.change);
  const items = Object.entries(resource.items);
  const users = resource.users.filter((group) => group.services.length > 0);
  return (
    <div>
      <h4>{resource.kindLabel}</h4>
      <div className="diagram-card-row">
        <WorkspaceLink address={address({ kind: "contracts", serviceKey: contractKey })} onNavigate={onNavigate}>
          <code>{resource.key}</code>
        </WorkspaceLink>
        <span className="diagram-card-inline-detail">{resource.limit}</span>
        {mark === undefined ? null : <Badge variant={mark.variant}>{mark.label}</Badge>}
      </div>
      {resource.description === undefined ? null : <p className="diagram-card-item-desc">{resource.description}</p>}
      {change?.before === undefined ? null : <p className="diagram-card-item-desc">Before: {change.before}</p>}
      {items.length === 0 ? null : (
        <div className="diagram-card-group">
          <p className="diagram-card-group-label">{resource.itemsLabel}</p>
          <ul>
            {items.map(([itemKey, payload]) => (
              <li key={itemKey}>
                <WorkspaceLink address={address({ kind: "contracts", serviceKey: contractKey, exposure: itemKey })} onNavigate={onNavigate}>
                  <code>{itemKey}</code>
                </WorkspaceLink>
                {payload.type_name ? <span className="diagram-card-inline-detail"> · <code>{payload.type_name}</code></span> : null}
                {payload.description ? <p className="diagram-card-item-desc">{payload.description}</p> : null}
              </li>
            ))}
          </ul>
        </div>
      )}
      {users.map((group) => (
        <div className="diagram-card-group" key={group.label}>
          <p className="diagram-card-group-label">{group.label}</p>
          <ul>{group.services.map((service) => <li key={service.service_key}>{contractLink(service)}</li>)}</ul>
        </div>
      ))}
    </div>
  );
}
