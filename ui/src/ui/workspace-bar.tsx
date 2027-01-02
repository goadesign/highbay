// The workspace bar provides invariant global navigation (Project, location,
// cross-scope build shortcut and Project options), while ChangeHeader anchors the four-stage
// Discover → Validate stepper inside a change so global controls never drift
// horizontally across live updates.
import React, { useCallback, useContext, useLayoutEffect, useRef } from "react";
import { DropdownItem, DropdownMenu } from "./dropdown";
import { useFocusOnRemoval } from "./focus-on-removal";
import { Icon } from "./icon";
import { actionControl } from "./primitives";
import { WorkspaceRecoveryContent, WorkspaceReloadContext } from "./workspace-recovery";
import { workspaceURL, type WorkspaceAddress } from "../domain/journey";
import type { BuildRunActionState } from "../workspace-route";

// BuildStatusTone is how the top-bar build pill reads: progress while the
// build moves without the person, attention when the person must act, and
// failed when a check failed and no repair has started.
export type BuildStatusTone = "progress" | "attention" | "failed";

const stages = ["Discover", "Design", "Build", "Validate"] as const;

export type WorkspaceBarStage = typeof stages[number];

export interface WorkspaceBarProps {
  project: string;
  subject?: string;
  earlierProposalLatest?: WorkspaceAddress;
  agreed?: boolean;
  merged?: boolean;
  disconnected: boolean;
  // reconnecting shows the sticky temporary reconnect status strip beneath the
  // bar while keeping other global notices in normal document flow.
  reconnecting?: boolean;
  address: WorkspaceAddress;
  buildStatus?: string;
  buildStatusTone?: BuildStatusTone;
  // buildStatusPulse animates the pip only for progress, while work runs.
  buildStatusPulse?: boolean;
  buildAddress?: WorkspaceAddress;
  pauseBuild?: { state: BuildRunActionState; run: () => void };
  pausedBuild?: WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  onNewChange: () => void;
  onActivity: (opener: HTMLElement) => void;
  onProjectChannel: (opener: HTMLElement) => void;
  onModels: (opener: HTMLElement) => void;
  onSupport: () => void;
  onReference: () => void;
}

// WorkspaceBar keeps Project name and Project options at invariant horizontal
// positions across live updates: cross-scope build status lives in the left
// context rail. When reconnecting, the sticky top region includes the temporary
// reconnect strip and measures both together into --topbar-h.
export function WorkspaceBar({
  project, subject, earlierProposalLatest, agreed, merged = false, disconnected, reconnecting = false, address,
  buildStatus, buildStatusTone = "progress", buildStatusPulse = false, buildAddress,
  pauseBuild, pausedBuild,
  onNavigate, onNewChange, onSupport, onReference, onActivity, onProjectChannel, onModels,
}: WorkspaceBarProps) {
  const topRef = useRef<HTMLDivElement>(null);
  const reload = useContext(WorkspaceReloadContext);
  const showsRecovery = reconnecting || reload !== undefined;
  const topHeight = useRef(0);
  const pendingOption = useRef<(() => void) | undefined>(undefined);
  const choosePane = (open: (opener: HTMLElement) => void) => () => {
    const opener = document.activeElement;
    if (opener instanceof HTMLElement) open(opener);
  };
  const pausedBuildLink = useRef<HTMLAnchorElement>(null);
  const recoverPauseFocus = useFocusOnRemoval(pausedBuildLink);
  const pausing = pauseBuild?.state === "pausing";
  const showLocation = address.kind !== "project-design" && (subject !== undefined || earlierProposalLatest !== undefined);
  // Publish the measured top-region height (bar plus any reconnect strip) on
  // :root synchronously when reconnecting toggles and on resize, so fixed
  // detail panes, docks, and scroll anchors never lag a frame behind the strip.
  // When an arriving reconnect strip grows the sticky header over an already
  // visible focused control in main, nudge it into view without jumping recovery.
  const measureTop = useCallback(() => {
    const element = topRef.current;
    if (element === null) return;
    const doc = element.ownerDocument;
    const root = doc.documentElement;
    const nextHeight = element.offsetHeight;
    if (nextHeight <= 0) return;
    root.style.setProperty("--topbar-h", `${nextHeight}px`);
    const growth = topHeight.current > 0 ? nextHeight - topHeight.current : 0;
    topHeight.current = nextHeight;
    if (growth <= 0 || element.querySelector(".recovery-banner") === null) return;
    const active = doc.activeElement;
    const HTMLEl = doc.defaultView?.HTMLElement;
    if (HTMLEl === undefined || !(active instanceof HTMLEl)) return;
    if (element.contains(active) || active.closest("dialog") !== null) return;
    if (active.closest("#highbay-workspace-view > main") === null) return;
    const topBottom = element.getBoundingClientRect().bottom;
    const activeRect = active.getBoundingClientRect();
    const coveredAtTop = activeRect.top >= topBottom - growth - 1 && activeRect.top < topBottom;
    const view = doc.defaultView;
    const bottomPad = Number.parseFloat(view?.getComputedStyle(doc.body).scrollPaddingBlockEnd ?? "0") || 0;
    const safeBottom = (view?.innerHeight ?? 0) - bottomPad;
    const coveredAtBottom = safeBottom > 0 && activeRect.bottom > safeBottom && activeRect.bottom - growth <= safeBottom + 1;
    if (coveredAtTop || coveredAtBottom) {
      active.scrollIntoView?.({ block: "nearest", inline: "nearest" });
    }
  }, []);
  useLayoutEffect(() => {
    measureTop();
  }, [showsRecovery, reconnecting, measureTop]);
  useLayoutEffect(() => {
    const element = topRef.current;
    if (element === null) return;
    const root = element.ownerDocument.documentElement;
    const ResizeObs = element.ownerDocument.defaultView?.ResizeObserver;
    const observer = ResizeObs === undefined ? undefined : new ResizeObs(measureTop);
    observer?.observe(element);
    return () => {
      observer?.disconnect();
      topHeight.current = 0;
      root.style.removeProperty("--topbar-h");
    };
  }, [measureTop]);
  return (
    <div ref={topRef} className="workspace-top">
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
        <span className="workspace-run" data-tone={buildStatusTone}>
          <WorkspaceLink address={buildAddress} onNavigate={onNavigate} title="Open active build">
            <span
              className="workspace-run-pip"
              data-pulse={!disconnected && buildStatusTone === "progress" && buildStatusPulse || undefined}
              aria-hidden="true"
            />
            <span className="workspace-run-label">{buildStatus}</span>
          </WorkspaceLink>
          {pauseBuild === undefined ? null : (
            <button
              ref={recoverPauseFocus}
              className="workspace-run-stop"
              type="button"
              aria-label="Pause build"
              {...actionControl({
                availability: pauseBuild.state === "pausing" ? undefined
                  : pauseBuild.state === "resuming" ? "unavailable" : pauseBuild.state,
                busy: pausing,
                onClick: pauseBuild.run,
              })}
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
          <DropdownItem onSelect={() => { pendingOption.current = choosePane(onActivity); }}>Activity</DropdownItem>
          <DropdownItem onSelect={() => { pendingOption.current = choosePane(onProjectChannel); }}>Project channel</DropdownItem>
          <DropdownItem onSelect={() => { pendingOption.current = choosePane(onModels); }}>Models</DropdownItem>
          <DropdownItem onSelect={() => { pendingOption.current = onReference; }}>Reference</DropdownItem>
          <DropdownItem onSelect={() => { pendingOption.current = onSupport; }}>Support info</DropdownItem>
        </DropdownMenu>
      </nav>
    </header>
      {showsRecovery ? (
        <div className="recovery-banner" data-tone={reload === undefined ? "reconnecting" : "reload"} role="status"
          id={reload === undefined ? undefined : "highbay-update-banner"}>
          <WorkspaceRecoveryContent reconnecting={reconnecting} reload={reload}
            noticeID="highbay-update-message" reloadID="highbay-update-reload" />
        </div>
      ) : null}
    </div>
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
    const ResizeObs = element.ownerDocument.defaultView?.ResizeObserver;
    const observer = ResizeObs === undefined ? undefined : new ResizeObs(measure);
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

export function WorkspaceLink({ ref, address, current, muted, attention, label, title, variant, children, onNavigate, documentLink, proposalLink, flowLink }: {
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
  flowLink?: boolean;
}) {
  const waitingLink = address.kind === "build" && address.focus === "waiting-requests";
  return (
    <a ref={ref} className="workspace-link" href={workspaceURL(address)} data-variant={variant}
      data-document-link={documentLink || undefined}
      data-proposal-link={proposalLink || undefined}
      data-flow-link={flowLink || undefined}
      data-waiting-build-link={waitingLink || undefined}
      data-muted={muted || undefined} data-attention={attention || undefined} title={title}
      aria-current={current === true ? "page" : current || undefined} aria-label={label}
      onClick={(event) => {
        if (event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
        event.preventDefault();
        if (documentLink || proposalLink || flowLink || waitingLink) event.currentTarget.focus({ preventScroll: true });
        onNavigate(address);
      }}>
      {children}
    </a>
  );
}
