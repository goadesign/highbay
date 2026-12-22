// The Agreement panel's account of the earlier requests that keep Agree
// disabled: one line saying what Agree waits for, then each kind of blocked
// request under a short label, each request a link when the person can open it.
import React, { useId, useState } from "react";
import { Button, Icon, WorkspaceLink } from "../../ui";
import type { EarlierRequestStates } from "../../domain/earlier-requests";
import type { WorkspaceAddress } from "../../domain/journey";

// EarlierRequestKind names one kind of earlier request Agree waits for.
export type EarlierRequestKind = "notReady" | "changed" | "unreadable" | "missing";

// earlierRequestKinds lists the kinds in the order the panel shows them.
export const earlierRequestKinds: readonly EarlierRequestKind[] = ["notReady", "changed", "unreadable", "missing"];

// EarlierRequestBlockerIDs names the consequence line and each kind's label,
// so Agree can be described by exactly what the panel shows.
export type EarlierRequestBlockerIDs = Record<EarlierRequestKind | "consequence", string>;

// EarlierRequestBlockersProps carries the blocked earlier requests and the
// element ids the panel's disabled Agree controls are described by.
export interface EarlierRequestBlockersProps {
  waiting: Omit<EarlierRequestStates, "included">;
  ids: EarlierRequestBlockerIDs;
  onNavigate: (address: WorkspaceAddress) => void;
  // onRequestUpdate opens this proposal's change request with the needed
  // update drafted; absent where the proposal on screen cannot be changed.
  onRequestUpdate?: () => void;
}

// kindLabels are the short labels that say what each kind of request needs.
const kindLabels: Record<EarlierRequestKind, string> = {
  notReady: "Not ready yet",
  changed: "Revised since this design",
  unreadable: "Can’t be read",
  missing: "Can’t be found",
};

// ListedEarlierRequest is one request as a group lists it: address is null
// for a request the person cannot open.
interface ListedEarlierRequest {
  id: string;
  changeID: string;
  title?: string;
  address: WorkspaceAddress | null;
}

// shownWithoutExpanding is how many requests of one kind show before the
// control that opens the rest; a list one longer than this shows whole.
const shownWithoutExpanding = 2;

// earlierRequestConsequence says once what Agree waits for. A revised or
// missing request can never become ready at the recorded revision, so any of
// them means this design needs an update; otherwise each request listed must
// become ready or readable where it opens.
export function earlierRequestConsequence({ notReady, changed, unreadable, missing }: Omit<EarlierRequestStates, "included">) {
  if (changed.length + missing.length > 0) return "The Architect needs to update this design before you can agree.";
  if (notReady.length > 0 && unreadable.length > 0) {
    return "You can agree once each earlier request below is ready and Highbay can read it.";
  }
  if (notReady.length > 0) return "You can agree once each earlier request below is ready.";
  if (unreadable.length > 0) return "You can agree once Highbay can read each earlier request below.";
  return undefined;
}

// EarlierRequestBlockers renders nothing when Agree waits for no earlier request.
export function EarlierRequestBlockers({ waiting, ids, onNavigate, onRequestUpdate }: EarlierRequestBlockersProps) {
  const consequence = earlierRequestConsequence(waiting);
  if (consequence === undefined) return null;
  const listed: Record<EarlierRequestKind, readonly ListedEarlierRequest[]> = {
    notReady: waiting.notReady, changed: waiting.changed, unreadable: waiting.unreadable,
    missing: waiting.missing.map((request) => ({ ...request, address: null })),
  };
  // Two requests can share a title; each of those also shows its change ID
  // so their links read differently.
  const titles = earlierRequestKinds.flatMap((kind) => listed[kind].flatMap(({ title }) => title ?? []));
  const repeated = new Set(titles.filter((title, index) => titles.indexOf(title) !== index));
  return <div className="proposal-agreement-earlier">
    <p id={ids.consequence} className="proposal-agreement-note">{consequence}</p>
    {earlierRequestKinds.map((kind) => (
      <EarlierRequestGroup key={kind} id={ids[kind]} label={kindLabels[kind]} requests={listed[kind]}
        repeated={repeated} onNavigate={onNavigate} />
    ))}
    {onRequestUpdate === undefined || waiting.changed.length + waiting.missing.length === 0 ? null : (
      <Button variant="secondary" onClick={onRequestUpdate}>Request this update</Button>
    )}
  </div>;
}

// EarlierRequestGroup lists one kind of blocked earlier request in design
// order. A request without a title, or whose title is repeated, shows its
// exact change ID, and one the person cannot open shows without a link.
function EarlierRequestGroup({ id, label, requests, repeated, onNavigate }: {
  id: string;
  label: string;
  requests: readonly ListedEarlierRequest[];
  repeated: ReadonlySet<string>;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  const [expanded, setExpanded] = useState(false);
  const listID = useId();
  if (requests.length === 0) return null;
  const collapsed = requests.length > shownWithoutExpanding + 1 ? requests.length - shownWithoutExpanding : 0;
  return <div className="proposal-agreement-earlier-group">
    <p id={id} className="proposal-agreement-earlier-label">{label}</p>
    <ul id={listID} className="proposal-agreement-earlier-list">
      {requests.map(({ id: key, changeID, title, address }, index) => {
        const name = title === undefined ? <code>{changeID}</code> : !repeated.has(title) ? title : <>
          {title}
          <span className="proposal-agreement-earlier-id"><code>{changeID}</code></span>
        </>;
        return <li key={key} hidden={!expanded && collapsed > 0 && index >= shownWithoutExpanding}>
          {address === null ? name : <WorkspaceLink address={address} onNavigate={onNavigate}>{name}</WorkspaceLink>}
        </li>;
      })}
    </ul>
    {collapsed === 0 ? null : (
      <div className="proposal-agreement-earlier-more">
        <Button variant="ghost" aria-controls={listID} aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
          <Icon name="chevron" />
          {expanded ? "Show fewer" : `Show ${collapsed} more`}
        </Button>
      </div>
    )}
  </div>;
}
