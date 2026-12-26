// The workspace bar provides invariant global navigation (Project, location,
// cross-scope build shortcut and Needs you; the Agents box at the bottom
// right opens the team), while ChangeHeader anchors the four-stage
// Discover → Validate stepper inside a change so global controls never drift
// horizontally across live updates.
import React, { useLayoutEffect, useRef } from "react";
import { DropdownItem, DropdownMenu } from "./dropdown";
import { useFocusOnRemoval } from "./focus-on-removal";
import { Icon } from "./icon";
import { workspaceURL, type WorkspaceAddress } from "../domain/journey";

const stages = ["Discover", "Design", "Build", "Validate"] as const;

export type WorkspaceBarStage = typeof stages[number];

export interface WorkspaceBarProps {
  project: string;
  subject?: string;
  earlierProposalLatest?: WorkspaceAddress;
  agreed?: boolean;
  merged?: boolean;
  needsYouTray?: React.ReactNode;
  disconnected: boolean;
  address: WorkspaceAddress;
  buildStatus?: string;
  buildStatusAttention?: boolean;
  buildStatusPulse?: boolean;
  buildAddress?: WorkspaceAddress;
  onPauseBuild?: () => void;
  pauseBuildDisabled?: boolean;
  // pauseBuildPending is true only while this build's own pause request is
  // in flight, keeping the top-bar Pause button focusable and inert until
  // Build paused replaces it or a refusal restores it.
  pauseBuildPending?: boolean;
  pausedBuild?: WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  onNewChange: () => void;
  onSupport: () => void;
  onReference: () => void;
}

// WorkspaceBar keeps Project name and Needs you at invariant horizontal
// positions across live updates: cross-scope build status lives in the left
// context rail.
export function WorkspaceBar({
  project, subject, earlierProposalLatest, agreed, merged = false, needsYouTray, disconnected, address,
  buildStatus, buildStatusAttention, buildStatusPulse = false, buildAddress,
  onPauseBuild, pauseBuildDisabled, pauseBuildPending = false, pausedBuild,
  onNavigate, onNewChange, onSupport, onReference,
}: WorkspaceBarProps) {
  const pendingOption = useRef<(() => void) | undefined>(undefined);
  const pausedBuildLink = useRef<HTMLAnchorElement>(null);
  const recoverPauseFocus = useFocusOnRemoval(pausedBuildLink);
  const showLocation = address.kind !== "project-design" && (subject !== undefined || earlierProposalLatest !== undefined);
  return (
    <header className="workspace-bar">
      <nav className="workspace-where" aria-label="Current location">
        <WorkspaceLink address={{ kind: "project" }} title={`Go to ${project}`}
          current={address.kind === "project"} onNavigate={onNavigate}>
          {showLocation ? <span className="workspace-back" aria-hidden="true"><Icon name="chevron" /></span> : null}
          <span className="workspace-mark" aria-hidden="true">H</span>
          <span className="workspace-project-name">{project}</span>
        </WorkspaceLink>
        {!showLocation ? null : (
          <>
            <span className="workspace-separator" data-location="true" aria-hidden="true">/</span>
            {earlierProposalLatest === undefined ? (
              <>
                <span className="workspace-subject" title={subject}>{subject}</span>
                {merged ? <span className="workspace-agreed">Merged</span> : agreed ? <span className="workspace-agreed">Agreed</span> : null}
              </>
            ) : (
              <span className="workspace-subject" data-earlier-version title={subject}>
                <WorkspaceLink variant="accent" address={earlierProposalLatest} onNavigate={onNavigate}>
                  {subject === undefined ? null : <span className="workspace-earlier-name">{subject}</span>}
                  <span className="workspace-earlier-action">
                    <span>Earlier version</span>{" "}<span>Go to latest</span>
                  </span>
                </WorkspaceLink>
              </span>
            )}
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
            <button
              ref={recoverPauseFocus}
              className="workspace-run-stop"
              type="button"
              aria-label="Pause build"
              disabled={pauseBuildDisabled && !pauseBuildPending}
              aria-disabled={pauseBuildPending || undefined}
              aria-busy={pauseBuildPending || undefined}
              onClick={pauseBuildPending ? (event) => event.preventDefault() : onPauseBuild}
            ><Icon name="pause" />Pause</button>
          )}
        </span>
      ) : null}
      {pausedBuild === undefined ? null : (
        <span className="workspace-run">
          <WorkspaceLink ref={pausedBuildLink} address={pausedBuild} onNavigate={onNavigate}>Build paused</WorkspaceLink>
        </span>
      )}
      <nav className="workspace-nav" aria-label="Workspace">
        {needsYouTray}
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
          <DropdownItem onSelect={() => { pendingOption.current = onNewChange; }}>New request</DropdownItem>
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
  const header = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const element = header.current;
    const workspace = element?.parentElement;
    if (element === null || workspace == null) return;
    const measure = () => workspace.style.setProperty("--change-header-block-size", `${element.offsetHeight}px`);
    measure();
    const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    observer?.observe(element);
    return () => {
      observer?.disconnect();
      workspace.style.removeProperty("--change-header-block-size");
    };
  }, []);
  return (
    <div className="change-header" ref={header}>
      <ol className="workspace-journey" aria-label="Request stages">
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

export function WorkspaceLink({ ref, address, current, muted, attention, label, title, variant, children, onNavigate, documentLink, proposalLink }: {
  ref?: React.Ref<HTMLAnchorElement>;
  address: WorkspaceAddress;
  current?: boolean | "step";
  muted?: boolean;
  attention?: boolean;
  label?: string;
  title?: string;
  variant?: "primary" | "quiet" | "accent";
  children: React.ReactNode;
  onNavigate: (address: WorkspaceAddress) => void;
  documentLink?: boolean;
  proposalLink?: boolean;
}) {
  const waitingLink = address.kind === "build" && address.focus === "waiting-requests";
  return (
    <a ref={ref} className="workspace-link" href={workspaceURL(address)} data-variant={variant}
      data-document-link={documentLink || undefined}
      data-proposal-link={proposalLink || undefined}
      data-waiting-build-link={waitingLink || undefined}
      data-muted={muted || undefined} data-attention={attention || undefined} title={title}
      aria-current={current === true ? "page" : current || undefined} aria-label={label}
      onClick={(event) => {
        if (event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
        event.preventDefault();
        if (documentLink || proposalLink || waitingLink) event.currentTarget.focus({ preventScroll: true });
        onNavigate(address);
      }}>
      {children}
    </a>
  );
}
