// The build scope card links to each request's saved agreement in Build and Validate.
import React from "react";
import type { WorkspaceAddress } from "../domain/journey";
import { WorkspaceLink } from "./workspace-bar";

interface BuildScopeCardProps {
  requests: readonly {
    id: string;
    title: string;
    address: WorkspaceAddress;
    detail?: string;
    action?: React.ReactNode;
  }[];
  onNavigate: (address: WorkspaceAddress) => void;
  headerAction?: React.ReactNode;
  children?: React.ReactNode;
}

// BuildScopeCard shows the requests in the displayed build and any actions its caller owns.
// The list is named "In this build" (data-request-list) and each row by its
// request (data-request-row), so a Set aside that removes one (or disables its
// action while pending) can hand focus to that request or the one in its place,
// even after a later target mounts the card again. For a single-request build,
// headerAction sits beside the heading and maps to that row via
// data-request-row-header.
export function BuildScopeCard({ requests, onNavigate, headerAction, children }: BuildScopeCardProps) {
  const soloRowID = requests.length === 1 && headerAction !== null && headerAction !== undefined ? requests[0].id : undefined;
  return (
    <section className="build-agreement-card" aria-label="In this build">
      <div className="build-agreement-head" data-request-row-header={soloRowID}>
        <h2>In this build</h2>
        {headerAction}
      </div>
      <div className="build-membership">
        {requests.length === 0 ? null : <ul data-request-list="In this build">
          {requests.map(({ id, title, address, detail, action }) => <li key={id} data-request-row={id}>
            <div>
              <WorkspaceLink address={address} onNavigate={onNavigate}>{title}</WorkspaceLink>
              {detail === undefined ? null : <small>{detail}</small>}
            </div>
            {action}
          </li>)}
        </ul>}
        {children}
      </div>
    </section>
  );
}
