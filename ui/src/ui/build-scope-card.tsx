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
export function BuildScopeCard({ requests, onNavigate, headerAction, children }: BuildScopeCardProps) {
  return (
    <section className="build-agreement-card" aria-label="In this build">
      <div className="build-agreement-head">
        <h2>In this build</h2>
        {headerAction}
      </div>
      <div className="build-membership">
        {requests.length === 0 ? null : <ul>
          {requests.map(({ id, title, address, detail, action }) => <li key={id}>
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
