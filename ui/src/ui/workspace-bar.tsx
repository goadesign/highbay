// The workspace bar identifies the open project and guides navigation between views.
import React from "react";
import { DropdownItem, DropdownMenu } from "./dropdown";
import { Icon } from "./icon";
import { workspaceURL, type WorkspaceAddress } from "../domain/journey";

export interface WorkspaceBarProps {
  project: string;
  subject?: string;
  reviewCount: number;
  statusUnknown: boolean;
  disconnected: boolean;
  address: WorkspaceAddress;
  stage?: "Brief" | "Proposal" | "Build" | "Verdict";
  buildStatus?: "Building" | "Verifying";
  onPauseBuild?: () => void;
  pauseBuildDisabled?: boolean;
  pausedBuild?: WorkspaceAddress;
  showAgents: boolean;
  inspectAddress?: WorkspaceAddress;
  agentsOpen: boolean;
  onAgents: () => void;
  onNavigate: (address: WorkspaceAddress) => void;
  onNewChange: () => void;
  onSupport: () => void;
  onReference: () => void;
}

export function WorkspaceBar({
  project, subject, reviewCount, statusUnknown, disconnected, address, stage, buildStatus, onPauseBuild, pauseBuildDisabled, pausedBuild,
  showAgents, inspectAddress, agentsOpen, onAgents, onNavigate, onNewChange, onSupport, onReference,
}: WorkspaceBarProps) {
  return (
    <header className="workspace-bar">
      <nav className="workspace-where" aria-label="Current location">
        <span className="workspace-mark" aria-hidden="true">H</span>
        <WorkspaceLink address={{ kind: "project" }} onNavigate={onNavigate}>{project}</WorkspaceLink>
        {address.kind === "needs-you" ? (
          <><span className="workspace-separator" aria-hidden="true">/</span><strong className="workspace-location">Needs you</strong></>
        ) : subject === undefined ? null : <span className="workspace-subject">{subject}</span>}
      </nav>
      {stage !== undefined ? (
        <ol className="workspace-journey" aria-label="Change stages">
          {["Brief", "Proposal", "Build", "Verdict"].map((step) => (
            <li key={step} aria-current={step === stage ? "step" : undefined}>{step}</li>
          ))}
        </ol>
      ) : null}
      <nav className="workspace-nav" aria-label="Workspace">
        {buildStatus === undefined ? null : <span className="workspace-run"><span />{buildStatus}</span>}
        {onPauseBuild === undefined ? null : <button className="workspace-link" type="button" aria-label="Pause build"
          disabled={pauseBuildDisabled} onClick={onPauseBuild}>Pause</button>}
        {pausedBuild === undefined ? null : <WorkspaceLink address={pausedBuild} onNavigate={onNavigate}>Build paused</WorkspaceLink>}
        <WorkspaceLink address={{ kind: "needs-you" }} onNavigate={onNavigate}
          current={address.kind === "needs-you"}
          label={disconnected && reviewCount > 0 ? `Needs you, last known count ${reviewCount}`
            : statusUnknown ? "Needs you, count unavailable" : undefined}>
          Needs you
          {reviewCount > 0 || statusUnknown ? (
            <span className="workspace-count" data-dimmed={disconnected || statusUnknown}>
              {statusUnknown && (!disconnected || reviewCount === 0) ? "?" : reviewCount}
            </span>
          ) : null}
        </WorkspaceLink>
        {showAgents ? (
          <button className="workspace-link" id="highbay-agents-toggle" type="button"
            aria-expanded={agentsOpen} aria-controls={agentsOpen ? "highbay-agents" : undefined} onClick={onAgents}>
            Agents
          </button>
        ) : null}
        {inspectAddress === undefined ? null : <WorkspaceLink address={inspectAddress} onNavigate={onNavigate}
          current={address.kind === "project-design" || (address.kind === "change" && address.proposal?.design !== undefined)}>
          {inspectAddress.kind === "project-design" ? "Design" : "Inspect"}
        </WorkspaceLink>}
        <button className="workspace-link workspace-help" type="button" aria-label="Help"
          title="Help" onClick={onReference}>?</button>
        <DropdownMenu label="Project options" trigger={<Icon name="more" />}>
          <DropdownItem onSelect={onNewChange}>New change</DropdownItem>
          <DropdownItem onSelect={onSupport}>Support info</DropdownItem>
        </DropdownMenu>
      </nav>
    </header>
  );
}

export function WorkspaceLink({ address, current, label, children, onNavigate }: {
  address: WorkspaceAddress;
  current?: boolean;
  label?: string;
  children: React.ReactNode;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  return (
    <a className="workspace-link" href={workspaceURL(address)} aria-current={current ? "page" : undefined} aria-label={label}
      onClick={(event) => {
        if (event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
        event.preventDefault();
        onNavigate(address);
      }}>
      {children}
    </a>
  );
}
