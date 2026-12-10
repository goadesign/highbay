// The workspace bar identifies the open project, shows where the change stands,
// and keeps active build controls and the team room one click away.
import React, { useRef } from "react";
import { DropdownItem, DropdownMenu } from "./dropdown";
import { Icon } from "./icon";
import { workspaceURL, type WorkspaceAddress } from "../domain/journey";
import type { CrewFace } from "../domain/roles";

const stages = ["Discover", "Design", "Build", "Validate"] as const;

export type WorkspaceBarStage = typeof stages[number];

export interface WorkspaceBarProps {
  project: string;
  subject?: string;
  agreed?: boolean;
  reviewCount: number;
  statusUnknown: boolean;
  disconnected: boolean;
  address: WorkspaceAddress;
  stage?: WorkspaceBarStage;
  stageAddresses?: Partial<Record<WorkspaceBarStage, WorkspaceAddress>>;
  buildStatus?: string;
  buildStatusAttention?: boolean;
  buildStatusPulse?: boolean;
  onPauseBuild?: () => void;
  pauseBuildDisabled?: boolean;
  pausedBuild?: WorkspaceAddress;
  showAgents: boolean;
  agentsAttention?: boolean;
  agentsWorking?: boolean;
  activeFaces?: readonly CrewFace[];
  agentsOpen: boolean;
  onAgents: () => void;
  onNavigate: (address: WorkspaceAddress) => void;
  onNewChange: () => void;
  onSupport: () => void;
  onReference: () => void;
}

export function WorkspaceBar({
  project, subject, agreed, reviewCount, statusUnknown, disconnected, address, stage, stageAddresses,
  buildStatus, buildStatusAttention, buildStatusPulse = false, onPauseBuild, pauseBuildDisabled, pausedBuild,
  showAgents, agentsAttention, agentsWorking = false, activeFaces = [], agentsOpen, onAgents, onNavigate, onNewChange, onSupport, onReference,
}: WorkspaceBarProps) {
  const pendingOption = useRef<(() => void) | undefined>(undefined);
  const stageIndex = stage === undefined ? -1 : stages.indexOf(stage);
  const reachableStages = stage === undefined ? [] : stages.flatMap((step) => {
    const target = stageAddresses?.[step];
    return target === undefined ? [] : [{ step, target, current: step === stage }];
  });
  const hasStagePicker = reachableStages.length > 1;
  return (
    <header className="workspace-bar">
      <nav className="workspace-where" aria-label="Current location">
        <WorkspaceLink address={{ kind: "project" }} title={`Go to ${project}`}
          current={address.kind === "project"} onNavigate={onNavigate}>
          <span className="workspace-mark" aria-hidden="true">H</span>
          <span className="workspace-project-name">{project}</span>
        </WorkspaceLink>
        {address.kind === "needs-you" ? (
          <><span className="workspace-separator" data-location="true" aria-hidden="true">/</span><strong className="workspace-location">Needs you</strong></>
        ) : subject === undefined ? null : (
          <>
            <span className="workspace-separator" aria-hidden="true">/</span>
            <span className="workspace-subject" title={subject}>{subject}</span>
            {agreed ? <span className="workspace-agreed">Agreed</span> : null}
          </>
        )}
      </nav>
      {stage !== undefined ? (
        <>
          <ol className="workspace-journey" data-picker={hasStagePicker || undefined} aria-label="Change stages">
            {stages.map((step, index) => {
              const current = step === stage;
              const target = stageAddresses?.[step];
              return (
                <li
                  key={step}
                  data-done={index < stageIndex || undefined}
                  data-current={current || undefined}
                  aria-current={target === undefined && current ? "step" : undefined}
                >
                  {target !== undefined ? (
                    <WorkspaceLink
                      address={target}
                      current={current ? "step" : undefined}
                      onNavigate={onNavigate}
                    >
                      {index < stageIndex ? <Icon name="check" /> : null}
                      {step}
                    </WorkspaceLink>
                  ) : (
                    <>
                      {index < stageIndex ? <Icon name="check" /> : null}
                      {step}
                    </>
                  )}
                </li>
              );
            })}
          </ol>
          {hasStagePicker ? (
            <div className="workspace-stage-picker">
              <DropdownMenu
                label={`Change stage: ${stage}`}
                trigger={<><span>{stage}</span><Icon name="caret" /></>}
              >
                {reachableStages.map(({ step, target, current }) => (
                  <DropdownItem key={step} onSelect={() => onNavigate(target)}>
                    <span className="workspace-stage-option" data-current={current || undefined}>
                      {current ? <Icon name="check" /> : null}
                      {step}
                    </span>
                  </DropdownItem>
                ))}
              </DropdownMenu>
            </div>
          ) : null}
        </>
      ) : null}
      <nav className="workspace-nav" aria-label="Workspace">
        {buildStatus === undefined ? null : (
          <span className="workspace-run" data-attention={buildStatusAttention || undefined}>
            <span
              className="workspace-run-pip"
              data-pulse={!disconnected && !buildStatusAttention && buildStatusPulse || undefined}
              aria-hidden="true"
            />
            <span className="workspace-run-label">{buildStatus}</span>
            {onPauseBuild === undefined ? null : (
              <button className="workspace-run-stop" type="button" aria-label="Pause build"
                disabled={pauseBuildDisabled} onClick={onPauseBuild}><Icon name="pause" />Pause</button>
            )}
          </span>
        )}
        {pausedBuild === undefined ? null : <WorkspaceLink address={pausedBuild} onNavigate={onNavigate}>Build paused</WorkspaceLink>}
        {reviewCount > 0 || statusUnknown || address.kind === "needs-you" ? (
          <WorkspaceLink address={{ kind: "needs-you" }} onNavigate={onNavigate}
            current={address.kind === "needs-you"}
            attention={reviewCount > 0 && address.kind !== "needs-you"}
            muted={reviewCount === 0 && !statusUnknown}
            label={disconnected && reviewCount > 0 ? `Needs you, last known count ${reviewCount}`
              : statusUnknown ? "Needs you, count unavailable" : undefined}>
            Needs you
            {reviewCount > 0 || statusUnknown ? (
              <span className="workspace-count" data-dimmed={disconnected || statusUnknown}>
                {statusUnknown && (!disconnected || reviewCount === 0) ? "?" : reviewCount}
              </span>
            ) : null}
          </WorkspaceLink>
        ) : null}
        {showAgents ? (
          <button
            className="workspace-crew"
            id="highbay-agents-toggle"
            type="button"
            data-open={agentsOpen || undefined}
            data-attention={agentsAttention || undefined}
            data-working={!disconnected && agentsWorking && !agentsAttention || undefined}
            aria-label={agentsAttention ? "Agents, needs attention" : !disconnected && agentsWorking ? "Agents, working" : undefined}
            aria-expanded={agentsOpen}
            aria-controls={agentsOpen ? "highbay-agents" : undefined}
            onClick={onAgents}
          >
            {activeFaces.length === 0 ? null : (
              <span className="workspace-crew-faces" aria-hidden="true">
                {activeFaces.map((face) => (
                  <span key={face.key} className="role-avatar" data-role={face.role} data-initial={face.initial} />
                ))}
              </span>
            )}
            Agents
            {agentsAttention ? (
              <span className="workspace-crew-attention" aria-hidden="true" />
            ) : !disconnected && agentsWorking ? (
              <span className="workspace-crew-live" data-pulse="true" aria-hidden="true" />
            ) : null}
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
          <DropdownItem onSelect={() => { pendingOption.current = onSupport; }}>Support info</DropdownItem>
        </DropdownMenu>
      </nav>
    </header>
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
