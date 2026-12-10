// The workspace bar provides invariant global navigation (Project, location,
// cross-scope build shortcut, Needs you, and constant-width Agents toggle),
// while ChangeHeader anchors the four-stage Discover → Validate stepper inside
// a change so global controls never drift horizontally across live updates.
import React, { useRef } from "react";
import { DropdownItem, DropdownMenu } from "./dropdown";
import { Icon } from "./icon";
import { workspaceURL, type WorkspaceAddress } from "../domain/journey";

const stages = ["Discover", "Design", "Build", "Validate"] as const;

export type WorkspaceBarStage = typeof stages[number];

export interface WorkspaceBarProps {
  project: string;
  subject?: string;
  agreed?: boolean;
  merged?: boolean;
  reviewCount: number;
  statusUnknown: boolean;
  disconnected: boolean;
  address: WorkspaceAddress;
  buildStatus?: string;
  buildStatusAttention?: boolean;
  buildStatusPulse?: boolean;
  buildAddress?: WorkspaceAddress;
  onPauseBuild?: () => void;
  pauseBuildDisabled?: boolean;
  pausedBuild?: WorkspaceAddress;
  showAgents: boolean;
  agentsAttention?: boolean;
  agentsWorking?: boolean;
  agentsOpen: boolean;
  onAgents: () => void;
  onNavigate: (address: WorkspaceAddress) => void;
  onNewChange: () => void;
  onSupport: () => void;
  onReference: () => void;
}

// WorkspaceBar keeps Project name, Needs you, and Agents at invariant horizontal
// positions across live updates: cross-scope build status lives in the left
// context rail, and the Agents toggle uses a fixed-width status beacon.
export function WorkspaceBar({
  project, subject, agreed, merged = false, reviewCount, statusUnknown, disconnected, address,
  buildStatus, buildStatusAttention, buildStatusPulse = false, buildAddress,
  onPauseBuild, pauseBuildDisabled, pausedBuild,
  showAgents, agentsAttention, agentsWorking = false, agentsOpen, onAgents,
  onNavigate, onNewChange, onSupport, onReference,
}: WorkspaceBarProps) {
  const pendingOption = useRef<(() => void) | undefined>(undefined);
  const crewTone = agentsAttention ? "attention" : !disconnected && agentsWorking ? "working" : "idle";
  const showBackChevron = address.kind === "needs-you" || (address.kind !== "project-design" && subject !== undefined);
  return (
    <header className="workspace-bar">
      <nav className="workspace-where" aria-label="Current location">
        <WorkspaceLink address={{ kind: "project" }} title={`Go to ${project}`}
          current={address.kind === "project"} onNavigate={onNavigate}>
          {showBackChevron ? <span className="workspace-back" aria-hidden="true"><Icon name="chevron" /></span> : null}
          <span className="workspace-mark" aria-hidden="true">H</span>
          <span className="workspace-project-name">{project}</span>
        </WorkspaceLink>
        {address.kind === "needs-you" ? (
          <>
            <span className="workspace-separator" data-location="true" aria-hidden="true">/</span>
            <strong className="workspace-location">Needs you</strong>
          </>
        ) : address.kind === "project-design" || subject === undefined ? null : (
          <>
            <span className="workspace-separator" data-location="true" aria-hidden="true">/</span>
            <span className="workspace-subject" title={subject}>{subject}</span>
            {merged ? <span className="workspace-agreed">Merged</span> : agreed ? <span className="workspace-agreed">Agreed</span> : null}
          </>
        )}
      </nav>
      {buildStatus !== undefined && buildAddress !== undefined ? (
        <span className="workspace-run" data-attention={buildStatusAttention || undefined}>
          <WorkspaceLink address={buildAddress} onNavigate={onNavigate} title="Open active build">
            <span
              className="workspace-run-pip"
              data-pulse={!disconnected && !buildStatusAttention && buildStatusPulse || undefined}
              aria-hidden="true"
            />
            <span className="workspace-run-label">{buildStatus}</span>
          </WorkspaceLink>
          {onPauseBuild === undefined ? null : (
            <button className="workspace-run-stop" type="button" aria-label="Pause build"
              disabled={pauseBuildDisabled} onClick={onPauseBuild}><Icon name="pause" />Pause</button>
          )}
        </span>
      ) : null}
      {pausedBuild === undefined ? null : (
        <span className="workspace-run">
          <WorkspaceLink address={pausedBuild} onNavigate={onNavigate}>Build paused</WorkspaceLink>
        </span>
      )}
      <nav className="workspace-nav" aria-label="Workspace">
        {reviewCount > 0 || statusUnknown ? (
          <WorkspaceLink address={{ kind: "needs-you" }} onNavigate={onNavigate}
            current={address.kind === "needs-you"}
            attention={reviewCount > 0 && address.kind !== "needs-you"}
            label={disconnected && reviewCount > 0 ? `Needs you, last known count ${reviewCount}`
              : statusUnknown ? "Needs you, count unavailable" : undefined}>
            Needs you
            <span className="workspace-count" data-dimmed={disconnected || statusUnknown}>
              {statusUnknown && (!disconnected || reviewCount === 0) ? "?" : reviewCount}
            </span>
          </WorkspaceLink>
        ) : null}
        {showAgents ? (
          <button
            className="workspace-crew"
            id="highbay-agents-toggle"
            type="button"
            data-open={agentsOpen || undefined}
            data-attention={agentsAttention || undefined}
            data-working={crewTone === "working" || undefined}
            aria-label={agentsAttention ? "Agents, needs attention" : crewTone === "working" ? "Agents, working" : undefined}
            aria-expanded={agentsOpen}
            aria-controls={agentsOpen ? "highbay-agents" : undefined}
            onClick={onAgents}
          >
            <span
              className="workspace-crew-dot"
              data-tone={crewTone}
              data-pulse={crewTone === "working" || undefined}
              aria-hidden="true"
            />
            Agents
            <Icon name="caret" />
          </button>
        ) : null}
        <button className="workspace-link workspace-help" type="button" aria-label="Reference"
          title="Reference" onClick={onReference}>?</button>
        <DropdownMenu
          label="Project options"
          trigger={<Icon name="more" />}
          onClosed={() => {
            const selected = pendingOption.current;
            pendingOption.current = undefined;
            selected?.();
          }}
        >
          <DropdownItem onSelect={() => { pendingOption.current = onNewChange; }}>New change</DropdownItem>
          <DropdownItem onSelect={() => { pendingOption.current = onReference; }}>Reference</DropdownItem>
          <DropdownItem onSelect={() => { pendingOption.current = onSupport; }}>Support info</DropdownItem>
        </DropdownMenu>
      </nav>
    </header>
  );
}

export interface ChangeHeaderProps {
  stage: WorkspaceBarStage;
  stageAddresses?: Partial<Record<WorkspaceBarStage, WorkspaceAddress>>;
  build?: { complete: boolean; attention: boolean };
  merged?: boolean;
  onNavigate: (address: WorkspaceAddress) => void;
}

// ChangeHeader renders the change-scoped Discover → Design → Build → Validate
// stepper directly beneath the invariant global top bar.
export function ChangeHeader({ stage, stageAddresses, build, merged = false, onNavigate }: ChangeHeaderProps) {
  const stageIndex = stages.indexOf(stage);
  return (
    <div className="change-header">
      <ol className="workspace-journey" aria-label="Change stages">
        {stages.map((step, index) => {
          const current = step === stage;
          const buildStep = step === "Build" && !merged ? build : undefined;
          const attention = buildStep?.attention === true;
          const showAttentionIcon = attention && index < stageIndex;
          const done = !attention && buildStep?.complete !== false &&
            (index < stageIndex || (merged && step === "Validate"));
          const target = stageAddresses?.[step];
          return (
            <li
              key={step}
              data-done={done || undefined}
              data-attention={attention || undefined}
              data-current={current || undefined}
              aria-current={target === undefined && current ? "step" : undefined}
            >
              {target !== undefined ? (
                <WorkspaceLink
                  address={target}
                  current={current ? "step" : undefined}
                  onNavigate={onNavigate}
                >
                  {done ? <Icon name="check" /> : showAttentionIcon ? <Icon name="warn" /> : null}
                  {step}
                </WorkspaceLink>
              ) : (
                <>
                  {done ? <Icon name="check" /> : showAttentionIcon ? <Icon name="warn" /> : null}
                  {step}
                </>
              )}
            </li>
          );
        })}
      </ol>
    </div>
  );
}

export function WorkspaceLink({ address, current, muted, attention, label, title, variant, children, onNavigate }: {
  address: WorkspaceAddress;
  current?: boolean | "step";
  muted?: boolean;
  attention?: boolean;
  label?: string;
  title?: string;
  variant?: "primary" | "quiet" | "accent";
  children: React.ReactNode;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  return (
    <a className="workspace-link" href={workspaceURL(address)} data-variant={variant}
      data-muted={muted || undefined} data-attention={attention || undefined} title={title}
      aria-current={current === true ? "page" : current || undefined} aria-label={label}
      onClick={(event) => {
        if (event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
        event.preventDefault();
        onNavigate(address);
      }}>
      {children}
    </a>
  );
}
