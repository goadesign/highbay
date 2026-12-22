// The earlier requests a proposal builds on, as the Agreement panel and the
// design read-failure view list them: each kind under a short label, each
// request a link when the person can open it. The panel first says once what
// its disabled Agree waits for.
import React, { useId, useState } from "react";
import { Button, Icon, WorkspaceLink } from "../../ui";
import type { EarlierRequestStates } from "../../domain/earlier-requests";
import type { WorkspaceAddress } from "../../domain/journey";

// EarlierRequestKind names one kind of earlier request Agree waits for.
export type EarlierRequestKind = "agreeFirst" | "alreadyAgreed" | "notReady" | "changed" | "unreadable" | "missing";

// earlierRequestKinds lists the kinds in the order the panel shows them.
export const earlierRequestKinds: readonly EarlierRequestKind[] = [
  "agreeFirst", "alreadyAgreed", "notReady", "changed", "unreadable", "missing",
];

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
  // update drafted; absent where the proposal on screen cannot be changed or
  // is not the current read of it.
  onRequestUpdate?: () => void;
}

// earlierRequestKindLabels are the short labels that say what each kind of
// request needs, wherever a view groups earlier requests by kind.
export const earlierRequestKindLabels: Record<EarlierRequestKind, string> = {
  agreeFirst: "Agree first",
  alreadyAgreed: "Already agreed",
  notReady: "Not ready yet",
  changed: "Revised since this design",
  unreadable: "Can’t be read",
  missing: "Not listed in this workspace",
};

// ListedEarlierRequest is one request as a group lists it: address is null
// for a request the person cannot open.
export interface ListedEarlierRequest {
  id: string;
  changeID: string;
  title?: string;
  address: WorkspaceAddress | null;
}

// shownWithoutExpanding is how many requests of one kind show before the
// control that opens the rest; a list one longer than this shows whole.
const shownWithoutExpanding = 2;

// EarlierRequestGroupList is one labeled group of earlier requests.
export interface EarlierRequestGroupList {
  // id names the label, so a control can be described by it.
  id: string;
  label: string;
  requests: readonly ListedEarlierRequest[];
}

// earlierRequestConsequence says once what Agree waits for. A revised request
// can never become ready at the recorded revision, so this design needs an
// update. A request Highbay can't read or find is not something the Architect
// can repair, so that line states only that Agree waits. An agreement after a
// request the person has not agreed to joins this design only once that
// request is agreed on its own, so the line names that request.
export function earlierRequestConsequence(waiting: Omit<EarlierRequestStates, "included">) {
  const { agreeFirst, notReady, changed, unreadable, missing } = waiting;
  if (changed.length > 0) return "The Architect needs to update this design before you can agree.";
  if (unreadable.length + missing.length > 0) return "You can’t agree while Highbay can’t read or find an earlier request below.";
  if (agreeFirst.length === 1) {
    const [first] = agreeFirst;
    return <>Agree to {first.title === undefined ? <code>{first.changeID}</code> : `“${first.title}”`} on its own, then agree here.</>;
  }
  if (agreeFirst.length > 1) return "Agree to each request under Agree first on its own, then agree here.";
  // Agree already includes the leading agreements, so an agreement here
  // always follows a request in one of the groups above.
  return notReady.length > 0 ? "You can agree once each earlier request below is ready." : undefined;
}

// EarlierRequestBlockers renders nothing when Agree waits for no earlier request.
export function EarlierRequestBlockers({ waiting, ids, onNavigate, onRequestUpdate }: EarlierRequestBlockersProps) {
  const consequence = earlierRequestConsequence(waiting);
  if (consequence === undefined) return null;
  const listed: Record<EarlierRequestKind, readonly ListedEarlierRequest[]> = {
    agreeFirst: waiting.agreeFirst, alreadyAgreed: waiting.alreadyAgreed,
    notReady: waiting.notReady, changed: waiting.changed, unreadable: waiting.unreadable,
    missing: waiting.missing.map((request) => ({ ...request, address: null })),
  };
  return <div className="proposal-agreement-earlier">
    <p id={ids.consequence} className="proposal-agreement-note">{consequence}</p>
    <EarlierRequestGroups onNavigate={onNavigate}
      groups={earlierRequestKinds.map((kind) => ({ id: ids[kind], label: earlierRequestKindLabels[kind], requests: listed[kind] }))} />
    {onRequestUpdate === undefined || waiting.changed.length === 0 ? null : (
      <Button variant="secondary" onClick={onRequestUpdate}>Request this update</Button>
    )}
  </div>;
}

// EarlierRequestGroups lists each non-empty group under its label. Two
// requests can share a title; each of those also shows its change ID so their
// links read differently.
export function EarlierRequestGroups({ groups, onNavigate }: {
  groups: readonly EarlierRequestGroupList[];
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  const titles = groups.flatMap(({ requests }) => requests.flatMap(({ title }) => title ?? []));
  const repeated = new Set(titles.filter((title, index) => titles.indexOf(title) !== index));
  return <>
    {groups.map(({ id, label, requests }) => (
      <EarlierRequestGroup key={id} id={id} label={label} requests={requests} repeated={repeated} onNavigate={onNavigate} />
    ))}
  </>;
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
