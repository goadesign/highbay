// Show how finished flows use the actions the design offers to agents.
import React, { useEffect, useId, useRef, useState } from "react";
import { actionName, flowActionKey, type FlowAction } from "../../domain/flow-actions";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import type { StudioSnapshot } from "../../types";
import { Button, Icon, WorkspaceLink, restoreDocumentReadingPlace, returningFlowLink } from "../../ui";

type UsageLinks = {
  snapshot: StudioSnapshot;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
};

// UnusedFlowActions groups the server's unused actions by consumer. The reader
// can open a contract and return to its link in the expanded group.
export function UnusedFlowActions({ snapshot, address, onNavigate, flowKey, focusedTool }: UsageLinks & {
  flowKey?: string;
  focusedTool?: string;
}) {
  const groups = new Map<string, { label: string; actions: FlowAction[] }>();
  const focusLink = useRef<HTMLAnchorElement>(null);
  for (const row of snapshot.tool_usage) {
    if (row.flow_keys.length > 0) continue;
    const service = snapshot.service_contracts.find((candidate) => candidate.service_key === row.service_key);
    if (service === undefined) continue;
    const key = row.tool.value;
    const outside = row.tool.type === "mcp";
    const contract = outside ? service.methods.find((item) => item.exposure_key === key)
      : service.agent_tools.find((item) => item.id === key);
    if (contract === undefined) continue;
    const groupKey = outside ? "" : key.slice(0, key.indexOf("/"));
    let group = groups.get(groupKey);
    if (group === undefined) {
      const name = actionName(groupKey.slice(groupKey.indexOf(".") + 1));
      group = { label: outside ? "Other actions offered to outside agents" : `Other actions ${name} can take`, actions: [] };
      groups.set(groupKey, group);
    }
    group.actions.push({ serviceKey: row.service_key, key, name: actionName(contract.name), description: contract.description });
  }
  if (groups.size === 0) return null;
  return <section className="fl-sec flow-other-actions" aria-label="Actions outside finished flows">
    {Array.from(groups, ([key, group]) => {
      const focused = group.actions.find((action) => flowActionKey(action.serviceKey, action.key) === focusedTool);
      return <UsageDisclosure key={key} readingKey={JSON.stringify([flowKey, "unused", key])}
        focusLink={focused === undefined ? undefined : focusLink}
        label={`${group.label} (not in a finished flow yet): ${group.actions.length}`}>
        <p>Unfinished flows may not list every action yet. Review these if you want to remove an action that shouldn’t be offered.</p>
        <ul>
          {group.actions.map((action) => <li key={flowActionKey(action.serviceKey, action.key)}>
            <WorkspaceLink variant="accent" flowLink ref={action === focused ? focusLink : undefined}
              address={address({ kind: "contracts", serviceKey: action.serviceKey, exposure: action.key,
                fromFlow: { kind: "unused", flowKey } })}
              onNavigate={onNavigate}>{action.name}</WorkspaceLink>
            {action.description === undefined ? null : <p>{action.description}</p>}
          </li>)}
        </ul>
      </UsageDisclosure>;
    })}
  </section>;
}

// ActionUsage links an action contract back to the finished flows that use it.
export function ActionUsage({ snapshot, address, onNavigate, serviceKey, toolKey }: UsageLinks & { serviceKey: string; toolKey: string }) {
  const usage = snapshot.tool_usage.find((row) => row.service_key === serviceKey && row.tool.value === toolKey);
  if (usage === undefined) return null;
  if (usage.flow_keys.length === 0) return <p className="ct-note">Not listed in a finished flow yet</p>;
  const flows = usage.flow_keys.flatMap((key) => snapshot.flows.find((flow) => flow.key === key) ?? []);
  if (flows.length === 1) return <p className="ct-note">
    <WorkspaceLink address={address({ kind: "overview", flowKey: flows[0].key })} onNavigate={onNavigate}>Used in 1 flow</WorkspaceLink>
  </p>;
  return <UsageDisclosure label={`Used in ${flows.length} flows`}>
    <ul>{flows.map((flow) => <li key={flow.key}>
      <WorkspaceLink address={address({ kind: "overview", flowKey: flow.key })} onNavigate={onNavigate}>{flow.title}</WorkspaceLink>
    </li>)}</ul>
  </UsageDisclosure>;
}

// UsageDisclosure keeps infrequently reviewed action details in place.
function UsageDisclosure({ label, children, readingKey, focusLink }: {
  label: string;
  children: React.ReactNode;
  readingKey?: string;
  focusLink?: React.RefObject<HTMLAnchorElement | null>;
}) {
  const [open, setOpen] = useState(() => focusLink !== undefined || (readingKey !== undefined && returningFlowLink(readingKey)));
  const region = useRef<HTMLDivElement>(null);
  const list = useId();
  useEffect(() => {
    if (!open || readingKey === undefined || restoreDocumentReadingPlace(region.current)) return;
    focusLink?.current?.focus({ preventScroll: true });
    focusLink?.current?.scrollIntoView?.({ block: "nearest" });
  }, [open, readingKey, focusLink]);
  return <div ref={region} className="flow-usage" data-flow-reading={readingKey}>
    <Button variant="ghost" aria-controls={list} aria-expanded={open} onClick={() => setOpen(!open)}>
      <Icon name={open ? "caret" : "chevron"} />{label}
    </Button>
    <div id={list} hidden={!open}>{children}</div>
  </div>;
}

// contractFlowAddress returns to the step or unused-action group that opened the contract.
export function contractFlowAddress(position: Extract<DesignPosition, { kind: "contracts" }>,
  address: UsageLinks["address"]): WorkspaceAddress | undefined {
  const from = position.fromFlow;
  if (from === undefined) return undefined;
  const focusTool = position.exposure === undefined || position.serviceKey === undefined ? undefined
    : flowActionKey(position.serviceKey, position.exposure);
  if (from.kind === "unused") return address({ kind: "overview", flowKey: from.flowKey, focusTool });
  const overview = address({ kind: "overview", flowKey: from.flowKey, stepKey: from.stepKey, focusTool });
  if (!from.walk || overview.kind !== "change" || overview.proposal === undefined) return overview;
  return {
    kind: "change", id: overview.id, proposal: { revision: overview.proposal.revision, saved: overview.proposal.saved,
      walk: { kind: "flow", flowKey: from.flowKey, stepKey: from.stepKey, path: from.path, focusTool } },
  };
}
