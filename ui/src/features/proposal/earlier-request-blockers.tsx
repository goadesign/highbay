// The Agreement panel's account of the earlier requests that keep Agree
// disabled: for each kind of blocker, one short lead that says what it needs,
// then the requests themselves, each a link when the person can open it.
import React, { useId, useState } from "react";
import { Button, LinkButton, WorkspaceLink } from "../../ui";
import type { EarlierRequestStates } from "../../domain/earlier-requests";
import type { WorkspaceAddress } from "../../domain/journey";

// EarlierRequestKind names one kind of earlier request Agree waits for.
export type EarlierRequestKind = "notReady" | "changed" | "unreadable" | "missing";

// EarlierRequestBlockersProps carries the blocked earlier requests and the
// element ids the panel's disabled Agree controls are described by.
export interface EarlierRequestBlockersProps {
  waiting: Omit<EarlierRequestStates, "included">;
  // leadIDs name each kind's lead paragraph, so Agree can be described by
  // exactly the leads shown.
  leadIDs: Record<EarlierRequestKind, string>;
  onNavigate: (address: WorkspaceAddress) => void;
  // onRequestUpdate opens this proposal's change request with the needed
  // update drafted; absent where the proposal on screen cannot be changed.
  onRequestUpdate?: () => void;
}

// shownWithoutExpanding is how many requests of one kind show before the
// control that opens the rest; a list one longer than this shows whole.
const shownWithoutExpanding = 2;

// EarlierRequestBlockers renders nothing when Agree waits for no earlier request.
export function EarlierRequestBlockers({ waiting, leadIDs, onNavigate, onRequestUpdate }: EarlierRequestBlockersProps) {
  const { notReady, changed, unreadable, missing } = waiting;
  const update = "The Architect needs to update the design before you can agree:";
  return <>
    <EarlierRequestGroup id={leadIDs.notReady} requests={notReady} onNavigate={onNavigate}
      lead={notReady.length === 1 ? "This earlier request isn’t ready to include yet:"
        : `These ${notReady.length} earlier requests aren’t ready to include yet:`} />
    <EarlierRequestGroup id={leadIDs.changed} requests={changed} onNavigate={onNavigate}
      lead={changed.length === 1 ? `This design was made with an earlier version of this request. ${update}`
        : `This design was made with earlier versions of these ${changed.length} requests. ${update}`} />
    <EarlierRequestGroup id={leadIDs.unreadable} requests={unreadable} onNavigate={onNavigate}
      lead={unreadable.length === 1 ? "Highbay can’t read this earlier request. Open it to see why:"
        : `Highbay can’t read these ${unreadable.length} earlier requests. Open each to see why:`} />
    <EarlierRequestGroup id={leadIDs.missing} requests={missing.map((item) => ({ ...item, address: null }))}
      onNavigate={onNavigate}
      lead={missing.length === 1 ? `Highbay can’t find this earlier request. ${update}`
        : `Highbay can’t find these ${missing.length} earlier requests. ${update}`} />
    {onRequestUpdate === undefined || (changed.length === 0 && missing.length === 0) ? null : (
      <Button variant="secondary" onClick={onRequestUpdate}>Request this update</Button>
    )}
  </>;
}

// EarlierRequestGroup lists one kind of blocked earlier request in design
// order. A request the person cannot open shows its title without a link.
function EarlierRequestGroup({ id, lead, requests, onNavigate }: {
  id: string;
  lead: string;
  requests: readonly { id: string; title: string; address: WorkspaceAddress | null }[];
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  const [expanded, setExpanded] = useState(false);
  const listID = useId();
  if (requests.length === 0) return null;
  const collapsed = requests.length > shownWithoutExpanding + 1 ? requests.length - shownWithoutExpanding : 0;
  return <div className="proposal-agreement-earlier">
    <p id={id} className="proposal-agreement-note">{lead}</p>
    <ul id={listID} className="proposal-agreement-earlier-list">
      {requests.map(({ id: key, title, address }, index) => (
        <li key={key} hidden={!expanded && collapsed > 0 && index >= shownWithoutExpanding}>
          {address === null ? title : <WorkspaceLink address={address} onNavigate={onNavigate}>{title}</WorkspaceLink>}
        </li>
      ))}
    </ul>
    {collapsed === 0 ? null : (
      <LinkButton variant="text" aria-controls={listID} aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
        {expanded ? "Show fewer" : `Show ${collapsed} more`}
      </LinkButton>
    )}
  </div>;
}
