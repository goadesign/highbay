// BuildDetailPane renders the stable right-hand detail surface for the active
// List-Detail Build selection: setup preparation, a service slice with its
// pinned Builder checklist, acceptance tests, or verification attempts,
// persistent repair causes, and the in-place completion hero.
import React from "react";
import type { WorkspaceAddress } from "../../domain/journey";
import {
  formatRelativeTime, formatRoleModelBadge, formatSenderName, roleHasLiveWork,
} from "../../domain/roles";
import type {
  AutoVerifyFailure, BuildTargetProgress, BuildVerificationProgress,
  BuildWorkerBlocker, TeamRoleState, VerificationAttempt,
} from "../../types";
import {
  describeWorkerBlocker,
  type BuildRowStatus, type BuildSetupStepRow, type BuildStageListItem, type BuildTesterStatus,
} from "./build-model";
import {
  Alert, Badge, Button, Icon, LinkButton, RoleAvatar, WorkspaceLink,
  resolveScopedRoleLiveWork, roleMatchesChangeScope, useCheckSettling,
} from "../../ui";

// BuildServiceDetailRow carries the data required to render one service slice detail pane.
export interface BuildServiceDetailRow {
  id: string;
  title: string;
  detail: string;
  checked: boolean;
  active?: boolean;
  attention?: boolean;
  conflicts: readonly string[];
  address?: WorkspaceAddress;
  builder?: TeamRoleState;
  blocker?: BuildWorkerBlocker;
}

// BuildWorkerAttentionNotice surfaces one worker waiting on human input in its terminal.
export interface BuildWorkerAttentionNotice {
  key: string;
  message: string;
  role?: TeamRoleState;
}

// BuildDetailRecovery names one actionable recovery rendered inside the stable detail pane.
export interface BuildDetailRecovery {
  reason: string;
  action: string;
  recover: () => void;
}

export interface BuildDetailPaneProps {
  selectedRow?: BuildStageListItem;
  phase: BuildTargetProgress["phase"];
  paused: boolean;
  offline: boolean;
  busy: boolean;
  nowMs: number;
  allReady?: boolean;
  loadingSlices?: boolean;
  preparationSteps: readonly BuildSetupStepRow[];
  services: readonly BuildServiceDetailRow[];
  testerStatus?: BuildTesterStatus;
  testerRole?: TeamRoleState;
  testerBlocker?: BuildWorkerBlocker;
  verification?: BuildVerificationProgress;
  autoVerifyFailure?: AutoVerifyFailure;
  recovery?: BuildDetailRecovery;
  attentionPrompts?: readonly BuildWorkerAttentionNotice[];
  workChangeIDs?: ReadonlySet<string>;
  serviceTitles?: ReadonlyMap<string, string>;
  flowLabels?: ReadonlyMap<string, string>;
  flowServices?: ReadonlyMap<string, ReadonlySet<string>>;
  singleServiceKey?: string;
  verdict?: WorkspaceAddress;
  testFeedback?: React.ReactNode;
  onNavigate: (address: WorkspaceAddress) => void;
  onFocusAgent?: (role: TeamRoleState) => void;
  onOpenTerminal?: (role: TeamRoleState) => void;
  onVerifyNow?: () => void;
}

// BuildStatusMark renders an accessible non-color-only status icon for each Build stage row.
export function BuildStatusMark({ status, animated, settle = false }: {
  status: BuildRowStatus;
  animated: boolean;
  settle?: boolean;
}) {
  const settling = useCheckSettling(status === "done", settle);
  return (
    <span className="build-status-mark" data-status={status} data-check-settling={settling || undefined}
      data-animated={status === "active" && animated || undefined} aria-hidden="true">
      {status === "done" ? <Icon name="check" />
        : status === "failed" ? <Icon name="close" />
        : status === "attention" ? <Icon name="warn" />
        : null}
    </span>
  );
}

// BuildChecklist renders a calm, pulsing-when-active step checklist without a redundant Next footer.
export function BuildChecklist({ steps, animate }: {
  steps: readonly { title: string; status: "done" | "in_progress" | "pending"; detail?: string }[];
  animate: boolean;
}) {
  if (steps.length === 0) return null;
  return (
    <ol className="build-checklist">
      {steps.map((step, index) => (
        <li
          key={`${index}-${step.title}`}
          data-work-step=""
          data-status={step.status}
          data-animated={step.status === "in_progress" && animate || undefined}
          aria-current={step.status === "in_progress" ? "step" : undefined}
        >
          <span className="build-step-mark" aria-hidden="true">
            {step.status === "done" ? <Icon name="check" /> : null}
          </span>
          <span className="build-step-copy">
            <span>{step.title}</span>
            {step.detail === undefined ? null : <span className="build-step-detail">{step.detail}</span>}
          </span>
        </li>
      ))}
    </ol>
  );
}

// formatFailureFlowLabel resolves a plain-English flow title from the agreed
// design snapshot so raw snake_case flow keys never leak into Build chrome.
function formatFailureFlowLabel(flowKey: string, flowLabels?: ReadonlyMap<string, string>): string {
  const resolved = flowLabels?.get(flowKey);
  if (resolved !== undefined && resolved !== "") return resolved;
  const words = flowKey.replace(/[_-]+/g, " ").trim();
  return words === "" ? flowKey : words[0].toUpperCase() + words.slice(1);
}

// VerificationAttemptSummary renders one verification attempt and its holdout-safe failure reasons.
function VerificationAttemptSummary({
  attempt, label, tone, nowMs, showAge = true, serviceTitles, flowLabels,
}: {
  attempt: VerificationAttempt;
  label: string;
  tone: "failed" | "active" | "neutral";
  nowMs: number;
  showAge?: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  flowLabels?: ReadonlyMap<string, string>;
}) {
  const acceptedMs = Date.parse(attempt.accepted_at);
  const age = showAge && Number.isFinite(acceptedMs) ? formatRelativeTime(acceptedMs, nowMs) : "";
  return (
    <section className="build-attempt-card" data-tone={tone} role={tone === "failed" ? "alert" : undefined}>
      <div className="build-attempt-head">
        <h3 className="build-attempt-title">
          <BuildStatusMark status={tone === "failed" ? "failed" : tone === "active" ? "active" : "done"} animated={tone === "active"} />
          <span>{label}</span>
        </h3>
        {age === "" ? null : <time className="agent-work-age">{age}</time>}
      </div>
      {attempt.failure_reasons.length === 0 ? null : (
        <ul className="build-failure-list">
          {attempt.failure_reasons.map((item, index) => {
            const serviceLabel = item.service_key === undefined
              ? undefined
              : serviceTitles?.get(item.service_key) ?? item.service_key;
            const flowLabel = item.flow_key === undefined
              ? undefined
              : formatFailureFlowLabel(item.flow_key, flowLabels);
            const showServiceBadge = serviceLabel !== undefined &&
              (flowLabel === undefined || !flowLabel.startsWith(`${serviceLabel} · `));
            return (
              <li key={`${index}-${item.reason}`}>
                <span>{item.reason}</span>
                {showServiceBadge || flowLabel !== undefined ? (
                  <span className="build-failure-meta">
                    {showServiceBadge ? <Badge variant="outline">{serviceLabel}</Badge> : null}
                    {flowLabel === undefined ? null : <Badge variant="outline">{flowLabel}</Badge>}
                  </span>
                ) : null}
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}

// filterServiceFailureReasons keeps failure items attributed to serviceID plus
// any unattributed or holdout failures that name no specific service.
function filterServiceFailureReasons(
  reasons: VerificationAttempt["failure_reasons"],
  serviceID: string,
  flowServices?: ReadonlyMap<string, ReadonlySet<string>>,
): VerificationAttempt["failure_reasons"] {
  const matched = reasons.filter((item) => {
    if (item.service_key !== undefined) return item.service_key === serviceID;
    if (item.flow_key === undefined) return true;
    const touched = flowServices?.get(item.flow_key);
    if (touched === undefined || touched.size === 0) return true;
    return touched.has(serviceID);
  });
  return matched.length > 0 ? matched : reasons;
}

// BuildDetailBlockers renders all actionable worker/setup/verification blockers
// in one stable place inside the right detail pane so the stage list never shifts.
function BuildDetailBlockers({
  recovery, prompts, busy, onOpenTerminal,
}: {
  recovery?: BuildDetailRecovery;
  prompts: readonly BuildWorkerAttentionNotice[];
  busy: boolean;
  onOpenTerminal?: (role: TeamRoleState) => void;
}) {
  if (recovery === undefined && prompts.length === 0) return null;
  return <>
    {recovery === undefined ? null : (
      <Alert variant="warning" role="alert">
        <p>{recovery.reason}</p>
        <Button variant="primary" disabled={busy} onClick={recovery.recover}>{recovery.action}</Button>
      </Alert>
    )}
    {prompts.map((prompt) => (
      <div key={prompt.key} className="build-blocker-banner" role="alert">
        <p>{prompt.message}</p>
        {prompt.role === undefined || onOpenTerminal === undefined ? null : (
          <Button variant="secondary" disabled={busy} onClick={() => onOpenTerminal(prompt.role!)}>
            Open terminal
          </Button>
        )}
      </div>
    ))}
  </>;
}

// BuildDetailPane displays the selected stage row inside the fixed-height detail surface.
export function BuildDetailPane({
  selectedRow, phase, paused, offline, busy, nowMs, allReady = false, loadingSlices = false, preparationSteps, services,
  testerStatus, testerRole, testerBlocker, verification, autoVerifyFailure, recovery,
  attentionPrompts = [], workChangeIDs, serviceTitles, flowLabels, flowServices, singleServiceKey, verdict, testFeedback,
  onNavigate, onFocusAgent, onOpenTerminal, onVerifyNow,
}: BuildDetailPaneProps) {
  if (selectedRow === undefined) {
    return <p className="build-detail-note">{loadingSlices ? "Loading build progress…" : "Preparing build workspace…"}</p>;
  }

  const setupStopped = phase === "setup_blocked";
  // Persistent repair cause: keep the failed attempt that triggered repair visible
  // on both Verify and active repair service panes so failures never vanish mid-repair.
  const activeFailureAttempt: VerificationAttempt | undefined =
    verification?.repair_attempt ??
    (verification?.latest_attempt.state === "failed" || verification?.latest_attempt.state === "not_completed"
      ? verification.latest_attempt
      : undefined);

  if (selectedRow.kind === "prepare") {
    return <>
      <div className="build-detail-head">
        <div className="build-detail-title">
          <BuildStatusMark status={selectedRow.status} animated={selectedRow.pulse} />
          <h2>Build setup</h2>
        </div>
        <Badge variant={setupStopped ? "warning" : "accent"}>{setupStopped ? "Stopped" : "Preparing"}</Badge>
      </div>
      <BuildDetailBlockers recovery={recovery} prompts={attentionPrompts} busy={busy} onOpenTerminal={onOpenTerminal} />
      <p className="build-detail-note">
        {paused
          ? "Build is paused — setup is finishing in the background; work waits until you resume."
          : "Your agreement is saved. Highbay is preparing working copies and build agents automatically."}
      </p>
      <BuildChecklist
        steps={preparationSteps.map((step) => ({
          title: step.label,
          status: step.status === "active" ? "in_progress" : step.status,
        }))}
        animate={!offline && !paused && !setupStopped}
      />
    </>;
  }

  if (selectedRow.kind === "service") {
    const service = services.find((item) => `service:${item.id}` === selectedRow.key);
    if (service === undefined) return null;
    const role = service.builder;
    const inScope = role !== undefined && roleMatchesChangeScope(role, undefined, workChangeIDs);
    const work = !service.checked && role !== undefined
      ? resolveScopedRoleLiveWork(role, undefined, workChangeIDs)
      : undefined;
    const allStepsDone = work !== undefined && work.steps.length > 0 && work.steps.every((step) => step.status === "done");
    const working = !service.checked && !allStepsDone && inScope && role !== undefined && roleHasLiveWork(role);
    const animate = !offline && !paused && working && role.availability === "running";
    const serviceBadgeLabel = service.checked ? "Checked" : allStepsDone && selectedRow.status === "active" ? "Finishing" : service.detail;
    // Pin Builder attribution to this slice's own service key so a shared Builder moving
    // to another service never re-labels a completed slice.
    const workerLabel = formatSenderName("builder", service.id, serviceTitles, singleServiceKey);
    const modelBadge = role === undefined ? undefined : formatRoleModelBadge(role);
    const age = work?.updatedAtMs !== undefined ? formatRelativeTime(work.updatedAtMs, nowMs) : "";
    const blockerText = service.blocker !== undefined
      ? describeWorkerBlocker(service.blocker, serviceTitles)
      : undefined;
    const errorDetail = service.blocker?.blocker.kind === "needs_attention" &&
      service.blocker.blocker.reason === "error"
      ? role?.activity?.trim() || undefined
      : undefined;
    const blockerCoveredByBanner = service.blocker !== undefined && (
      (service.blocker.blocker.kind === "needs_attention" &&
        attentionPrompts.some((prompt) => prompt.role?.handle === service.blocker?.worker.handle ||
          prompt.key === `${service.blocker?.worker.role}:${service.blocker?.worker.service_key ?? ""}:${service.blocker?.worker.handle}`)) ||
      (service.blocker.blocker.kind !== "needs_attention" && recovery !== undefined)
    );
    const checkedStatusNote = phase === "review_ready"
      ? "Verification passed."
      : phase === "verifying"
        ? "Verification is running."
        : phase === "verification_failed"
          ? "Verification failed."
          : "Ready for verification.";
    const serviceFailureAttempt = phase === "repairing" && activeFailureAttempt !== undefined
      ? {
          ...activeFailureAttempt,
          failure_reasons: filterServiceFailureReasons(activeFailureAttempt.failure_reasons, service.id, flowServices),
        }
      : undefined;
    return <>
      <div className="build-detail-head">
        <div className="build-detail-title">
          <BuildStatusMark status={selectedRow.status} animated={selectedRow.pulse} />
          <h2>
            {service.address === undefined
              ? service.title
              : <WorkspaceLink variant="quiet" address={service.address} onNavigate={onNavigate}>{service.title}</WorkspaceLink>}
          </h2>
        </div>
        <Badge variant={service.checked ? "success" : selectedRow.status === "attention" ? "warning" : allStepsDone ? "default" : selectedRow.status === "active" ? "accent" : "default"}>
          {serviceBadgeLabel}
        </Badge>
      </div>
      <BuildDetailBlockers recovery={recovery} prompts={attentionPrompts} busy={busy} onOpenTerminal={onOpenTerminal} />
      {role === undefined ? null : (
        <div className="build-detail-worker">
          <RoleAvatar role="builder" />
          {onFocusAgent === undefined ? (
            <span className="build-detail-worker-name">{workerLabel}</span>
          ) : (
            <LinkButton variant="quiet" onClick={() => onFocusAgent(role)}>{workerLabel}</LinkButton>
          )}
          {modelBadge === undefined ? null : <span className="build-detail-model">{modelBadge}</span>}
          {!service.checked && role.availability === "connected" ? <span className="agent-work-external">in your session</span> : null}
          {!service.checked && age !== "" ? <time className="agent-work-age">{age}</time> : null}
        </div>
      )}
      {service.checked ? (
        <p className="build-detail-note">
          Checked by {workerLabel}. {checkedStatusNote}
        </p>
      ) : <>
        {blockerText !== undefined && !blockerCoveredByBanner ? (
          <p className="build-detail-note">
            {errorDetail === undefined ? blockerText : `${blockerText} ${errorDetail}`}
          </p>
        ) : errorDetail !== undefined ? (
          <p className="build-detail-note">{errorDetail}</p>
        ) : null}
        {serviceFailureAttempt !== undefined ? (
          <VerificationAttemptSummary
            attempt={serviceFailureAttempt}
            label={paused
              ? `Verification failure from Attempt #${serviceFailureAttempt.number}`
              : `Repairing verification failure from Attempt #${serviceFailureAttempt.number}`}
            tone="failed"
            nowMs={nowMs}
            showAge={false}
            serviceTitles={serviceTitles}
            flowLabels={flowLabels}
          />
        ) : null}
        {service.conflicts.length === 0 ? null : (
          <Alert variant="warning" role="alert">
            <p>Conflicting files to resolve:</p>
            <ul className="build-conflicts" aria-label="Conflicting files">
              {service.conflicts.map((file) => <li key={file}><code>{file}</code></li>)}
            </ul>
          </Alert>
        )}
        {work !== undefined ? <>
          <p className="agent-work-headline">{work.headline}</p>
          <BuildChecklist steps={work.steps} animate={animate} />
        </> : blockerText === undefined ? (
          <p className="build-detail-note">
            {paused ? "Paused until you resume the build." : "Waiting for the Builder to report its next step."}
          </p>
        ) : null}
      </>}
    </>;
  }

  if (selectedRow.kind === "tests" && testerStatus !== undefined) {
    const role = testerRole;
    const inScope = role !== undefined && roleMatchesChangeScope(role, undefined, workChangeIDs);
    const work = !testerStatus.ready && role !== undefined
      ? resolveScopedRoleLiveWork(role, undefined, workChangeIDs)
      : undefined;
    const allStepsDone = work !== undefined && work.steps.length > 0 && work.steps.every((step) => step.status === "done");
    const working = !testerStatus.ready && !allStepsDone && inScope && role !== undefined && roleHasLiveWork(role);
    const animate = !offline && !paused && working && role.availability === "running";
    const testerBadgeLabel = testerStatus.ready ? testerStatus.label : allStepsDone && selectedRow.status === "active" ? "Finishing" : testerStatus.label;
    const modelBadge = role === undefined ? undefined : formatRoleModelBadge(role);
    const age = work?.updatedAtMs !== undefined ? formatRelativeTime(work.updatedAtMs, nowMs) : "";
    const blockerText = testerBlocker !== undefined
      ? describeWorkerBlocker(testerBlocker, serviceTitles)
      : undefined;
    const blockerCoveredByBanner = testerBlocker !== undefined && (
      (testerBlocker.blocker.kind === "needs_attention" &&
        attentionPrompts.some((prompt) => prompt.role?.handle === testerBlocker.worker.handle ||
          prompt.key === `${testerBlocker.worker.role}:${testerBlocker.worker.service_key ?? ""}:${testerBlocker.worker.handle}`)) ||
      (testerBlocker.blocker.kind !== "needs_attention" && recovery !== undefined)
    );
    return <>
      <div className="build-detail-head">
        <div className="build-detail-title">
          <BuildStatusMark status={selectedRow.status} animated={selectedRow.pulse} />
          <h2>Acceptance tests</h2>
        </div>
        <Badge variant={testerStatus.ready ? "success" : selectedRow.status === "attention" ? "warning" : allStepsDone ? "default" : selectedRow.status === "active" ? "accent" : "default"}>
          {testerBadgeLabel}
        </Badge>
      </div>
      <BuildDetailBlockers recovery={recovery} prompts={attentionPrompts} busy={busy} onOpenTerminal={onOpenTerminal} />
      {role === undefined ? null : (
        <div className="build-detail-worker">
          <RoleAvatar role="test_writer" />
          {onFocusAgent === undefined ? (
            <span className="build-detail-worker-name">Tester</span>
          ) : (
            <LinkButton variant="quiet" onClick={() => onFocusAgent(role)}>Tester</LinkButton>
          )}
          {modelBadge === undefined ? null : <span className="build-detail-model">{modelBadge}</span>}
          {!testerStatus.ready && role.availability === "connected" ? <span className="agent-work-external">in your session</span> : null}
          {!testerStatus.ready && age !== "" ? <time className="agent-work-age">{age}</time> : null}
        </div>
      )}
      {testerStatus.ready ? (
        <p className="build-detail-note">
          Acceptance tests are accepted. {phase === "review_ready"
            ? "Verification passed."
            : phase === "verifying"
              ? "Verification is running."
              : phase === "verification_failed"
                ? "Verification failed."
                : "Ready for verification."}
        </p>
      ) : <>
        {testerStatus.detail === undefined ? null : <p className="build-detail-note">{testerStatus.detail}</p>}
        {blockerText === undefined || blockerCoveredByBanner ? null : <p className="build-detail-note">{blockerText}</p>}
        {testFeedback}
        {work !== undefined ? <>
          <p className="agent-work-headline">{work.headline}</p>
          <BuildChecklist steps={work.steps} animate={animate} />
        </> : blockerText === undefined && testFeedback === undefined ? (
          <p className="build-detail-note">
            {testerStatus.state === "reported"
              ? "Checking submitted acceptance tests against the design."
              : "Waiting for the Tester to submit acceptance tests."}
          </p>
        ) : null}
      </>}
    </>;
  }

  // Verify detail pane: Completion Hero, live attempt, persistent repair cause, or calm waiting.
  const latest = verification?.latest_attempt;
  const repair = verification?.repair_attempt;
  return <>
    <div className="build-detail-head">
      <div className="build-detail-title">
        <BuildStatusMark status={selectedRow.status} animated={selectedRow.pulse} />
        <h2>Verify</h2>
      </div>
      <Badge variant={selectedRow.status === "done" ? "success" : selectedRow.status === "failed" ? "destructive" : selectedRow.status === "attention" ? "warning" : selectedRow.status === "active" ? "accent" : "default"}>
        {selectedRow.summary}
      </Badge>
    </div>
    <BuildDetailBlockers recovery={recovery} prompts={attentionPrompts} busy={busy} onOpenTerminal={onOpenTerminal} />
    {phase === "review_ready" ? (
      <section className="build-hero" aria-label="Build verified">
        <div className="build-hero-head">
          <BuildStatusMark status="done" animated={false} />
          <strong>
            {latest !== undefined && latest.number > 1
              ? `Verification passed on Attempt #${latest.number}`
              : "Verification passed"}
          </strong>
        </div>
        <p className="build-detail-note">
          {latest !== undefined && latest.number > 1
            ? "All assembled services and acceptance tests passed after repair. Review the result or try the running services before merging."
            : "All assembled services and acceptance tests passed. Review the result or try the running services before merging."}
        </p>
        <div className="workspace-actions">
          {verdict === undefined ? null : (
            <WorkspaceLink variant="primary" address={verdict} onNavigate={onNavigate}>
              Review verified build <Icon name="arrow" />
            </WorkspaceLink>
          )}
        </div>
      </section>
    ) : null}
    {latest?.state === "running" ? (
      <VerificationAttemptSummary
        attempt={latest}
        label={`Running verification · Attempt #${latest.number}`}
        tone="active"
        nowMs={nowMs}
        serviceTitles={serviceTitles}
        flowLabels={flowLabels}
      />
    ) : null}
    {repair !== undefined && phase !== "review_ready" ? (
      <VerificationAttemptSummary
        attempt={repair}
        label={latest?.state === "running"
          ? `Verifying fix for Attempt #${repair.number}`
          : paused
            ? `Attempt #${repair.number} failed — paused`
            : `Attempt #${repair.number} failed — repairing`}
        tone="failed"
        nowMs={nowMs}
        serviceTitles={serviceTitles}
        flowLabels={flowLabels}
      />
    ) : latest !== undefined && (latest.state === "failed" || latest.state === "not_completed") ? (
      <VerificationAttemptSummary
        attempt={latest}
        label={latest.state === "not_completed"
          ? `Verification did not finish · Attempt #${latest.number}`
          : `Verification failed · Attempt #${latest.number}`}
        tone="failed"
        nowMs={nowMs}
        serviceTitles={serviceTitles}
        flowLabels={flowLabels}
      />
    ) : null}
    {phase === "verification_failed" ? (
      <p className="build-detail-note">
        {paused
          ? "Build is paused. Resume when you're ready for Builders to repair the failure above."
          : recovery !== undefined || attentionPrompts.length > 0
            ? "Repair is waiting on the blocked agent above before Builders can fix the failure."
            : "Highbay is sending these failures to the Builders to repair automatically. You don't need to act."}
      </p>
    ) : null}
    {phase === "repairing" ? (
      <p className="build-detail-note">
        {paused
          ? "Build is paused. Resume when you're ready for Builders to repair the failure above."
          : "Builders are repairing the failure above. Highbay will run verification again once updated slices are checked."}
      </p>
    ) : null}
    {autoVerifyFailure !== undefined && recovery === undefined && phase !== "review_ready" ? (
      <Alert variant="warning" role="alert">
        <p>Automatic verification could not start: {autoVerifyFailure.reason}</p>
        {onVerifyNow === undefined ? null : (
          <Button variant="primary" disabled={busy} onClick={onVerifyNow}>Run verification now</Button>
        )}
      </Alert>
    ) : null}
    {phase !== "review_ready" && verdict !== undefined && (latest?.state === "failed" || latest?.state === "not_completed" || repair !== undefined) ? (
      <div className="workspace-actions">
        <WorkspaceLink variant="accent" address={verdict} onNavigate={onNavigate}>Review result <Icon name="arrow" /></WorkspaceLink>
      </div>
    ) : null}
    {phase !== "review_ready" && latest === undefined && repair === undefined && autoVerifyFailure === undefined ? (
      <p className="build-detail-note">
        {paused
          ? "Build is paused. Verification waits until you resume."
          : allReady
            ? (testerStatus === undefined
                ? "All services are checked. Verification is starting automatically."
                : "All services are checked and acceptance tests are accepted. Verification is starting automatically.")
            : (testerStatus === undefined
                ? "Verification runs automatically once every service is checked."
                : "Verification runs automatically once every service is checked and acceptance tests are accepted.")}
      </p>
    ) : null}
  </>;
}
