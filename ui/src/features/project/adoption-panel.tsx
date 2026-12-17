// Discover summary, readiness findings, baseline test controls, per-request
// service selector, and captured check-output pane for existing repositories.
import React, { useId, useLayoutEffect, useRef, useState } from "react";
import { Badge, Button, DetailPane, PillSwitch, Select, WorkspaceLink } from "../../ui";
import { formatBytes } from "../../domain/attachments";
import type { WorkspaceAddress } from "../../domain/journey";
import type {
  BaselineTestFailure, DependencyFloorBlock, OutsideServiceDesignPackages, WorkspaceAdoption, WorkspaceChange,
} from "../../types";
import {
  adoptionReadinessBadge, baselineSummary, designStartNotice, findingBadge, hasServiceCheck, isGoRepositoryClass,
  repositoryClassLabel, resolveServiceSelection, resolveStrategySelection, shortCommit,
  type AdoptionService, type AdoptionStrategy, type BaselineOutputState, type BoundaryChoice, type BoundaryReview,
} from "../../domain/adoption";
import type { Transport } from "../../transport";
import { BaselineTestFailures } from "./baseline-test-failures";
import { BaselineTestSourceView } from "./baseline-test-source";
import { ServiceImportFiles } from "./service-import-files";

export interface ServiceCheckActionState {
  brief?: Pick<WorkspaceChange, "change_id" | "summary" | "action">;
  starting?: boolean;
  error?: string | null;
  onRetry?: () => void;
  onNavigate?: (address: WorkspaceAddress) => void;
}

interface AdoptionPanelProps {
  adoption: WorkspaceAdoption;
  disabled: boolean;
  startingBaseline: boolean;
  baselineError: string | null;
  canStartRepair?: boolean;
  startingRepair?: boolean;
  repairError?: string | null;
  primaryBaselineAction?: boolean;
  hideServiceNotice?: boolean;
  requestSaved?: boolean;
  serviceCheckAction?: ServiceCheckActionState;
  outputOpen?: boolean;
  placement?: "above" | "below";
  onRunBaseline: (commit: string) => void;
  onStartRepair?: (commit: string) => void;
  onOpenOutput: (opID: string, title?: string) => void;
  onOpenBaselineOutput: (opID: string, title: string) => void;
  onRefresh: () => void;
}

// DependencyUpdate shows the dependency versions that block design evaluation.
export function DependencyUpdate({
  block, disabled, starting, error, onPrepare,
}: {
  block: DependencyFloorBlock;
  disabled: boolean;
  starting: boolean;
  error: string | null;
  onPrepare?: () => void;
}) {
  return (
    <section className="adoption-card" aria-label="Dependency update">
      <h2>The design needs newer dependencies</h2>
      <ul className="adoption-findings">
        {block.modules.map((module) => (
          <li key={module.module}>
            <code>{module.module}</code> uses {module.resolved_version}. Highbay prepares an update to {module.floor}.
          </li>
        ))}
      </ul>
      <p className="adoption-finding-detail">
        Highbay starts a separate agent with the Architect settings from Models when available.
        You can review the update before applying it.
      </p>
      {error === null ? null : <p role="alert" className="workspace-error">{error}</p>}
      {onPrepare === undefined ? null : (
        <div className="adoption-actions">
          <Button variant="primary" disabled={disabled || starting} onClick={onPrepare}>
            {starting ? "Preparing update…" : "Prepare dependency update"}
          </Button>
        </div>
      )}
    </section>
  );
}

// AdoptionPanel presents observed repository facts, readiness findings, and the
// baseline check state driven strictly by the server's WorkspaceAdoption state.
export function AdoptionPanel({
  adoption,
  disabled,
  startingBaseline,
  baselineError,
  canStartRepair = false,
  startingRepair = false,
  repairError = null,
  primaryBaselineAction = false,
  hideServiceNotice = false,
  requestSaved = false,
  serviceCheckAction,
  outputOpen = false,
  placement = "above",
  onRunBaseline,
  onStartRepair,
  onOpenOutput,
  onOpenBaselineOutput,
  onRefresh,
}: AdoptionPanelProps) {
  const serviceNoticeID = useId();
  const { repository, baseline, next_action: next } = adoption;
  if (repository.dependency_floor_block !== undefined) {
    const commit = repository.commit;
    const prepare = canStartRepair && commit !== undefined && onStartRepair !== undefined
      ? () => onStartRepair(commit) : undefined;
    return (
      <DependencyUpdate block={repository.dependency_floor_block} disabled={disabled}
        starting={startingRepair} error={repairError} onPrepare={prepare} />
    );
  }
  const headBadge = adoptionReadinessBadge(adoption);
  const currentCommit = repository.commit;
  const commitShort = shortCommit(currentCommit);
  const showBaseline = isGoRepositoryClass(repository.class) && currentCommit !== undefined;
  const servicePending = hasServiceCheck(adoption);
  const findings = hideServiceNotice
    ? repository.findings.filter((finding) => finding.code !== "no_serving_entrypoint")
    : repository.findings;
  const summary = showBaseline ? baselineSummary(adoption, requestSaved) : null;
  const canRunBaseline = showBaseline && currentCommit !== undefined && next === "run_baseline";
  const baselineButtonLabel = startingBaseline
    ? "Starting check…"
    : baseline !== undefined && !summary?.stale && (baseline.state === "setup_failed" || baseline.state === "interrupted")
      ? "Retry baseline check"
      : summary?.stale
        ? `Check commit ${commitShort}`
        : "Check baseline tests";
  const canViewOutput = baseline !== undefined && baseline.state !== "running" && baseline.op_id !== "";
  const baselineOnlyOutput = servicePending && baseline?.state === "passed";
  const outputButtonLabel = baseline?.state === "tests_failed"
    ? "View test output"
    : baselineOnlyOutput
      ? "View baseline test output"
      : "View check output";
  const outputPaneTitle = baselineOnlyOutput ? "Baseline test output" : "Baseline check output";
  const quietNotes = placement === "below" && findings.every((finding) => finding.severity === "info");
  const showHomeServiceFailure = serviceCheckAction !== undefined && next === "retry_service_imports";
  const homeServiceNotice = showHomeServiceFailure ? designStartNotice(adoption) : undefined;
  const retryBrief = serviceCheckAction?.brief;
  const retryStarting = serviceCheckAction?.starting === true;
  const retryError = serviceCheckAction?.error ?? null;

  return (
    <section
      className="adoption-card"
      data-placement={placement === "below" ? "below" : undefined}
      aria-label="Repository readiness"
    >
      <header className="adoption-head">
        <div className="adoption-title">
          <h2>{repositoryClassLabel(repository.class)}</h2>
          <div className="adoption-meta">
            {repository.module_path === undefined ? null : <code>{repository.module_path}</code>}
            {commitShort === undefined ? null : <span>Commit <code>{commitShort}</code></span>}
            {repository.dirty ? <span>Uncommitted changes</span> : null}
          </div>
        </div>
        {(showBaseline && next !== "review_service_imports" && !servicePending) || (requestSaved && headBadge.label === "Ready")
          ? null : <Badge variant={headBadge.variant}>{headBadge.label}</Badge>}
      </header>

      {findings.length > 0 ? (
        <ul className="adoption-findings" aria-label={quietNotes ? "Repository notes" : "Repository findings"}
          data-quiet={quietNotes || undefined}>
          {findings.map((finding) => {
            const badge = findingBadge(finding.severity);
            // The server's title and detail for missing assets list file paths
            // for the Architect, who also reads this finding. The person reads
            // this panel's plain words for that code instead.
            const missingAssets = finding.code === "missing_golden_path_assets";
            const title = missingAssets ? "Missing starting files" : finding.title;
            const detail = missingAssets
              ? "Highbay adds the missing starting files after you choose Start designing."
              : finding.detail;
            return (
              <li key={finding.code} className="adoption-finding" data-severity={finding.severity}>
                <div className="adoption-finding-head">
                  {quietNotes ? null : <Badge variant={badge.variant}>{badge.label}</Badge>}
                  <strong>{title}</strong>
                </div>
                <p className="adoption-finding-detail">{detail}</p>
              </li>
            );
          })}
        </ul>
      ) : null}

      {showHomeServiceFailure ? (
        <div className="adoption-baseline" aria-label="Service boundary check">
          {adoption.import_check_failure === undefined ? null : (
            <p className="workspace-error" role="alert">{adoption.import_check_failure.message}</p>
          )}
          {retryBrief === undefined ? null : (
            <p className="adoption-baseline-copy">
              Saved request: <strong>{retryBrief.summary}</strong>.
            </p>
          )}
          {homeServiceNotice !== undefined && (serviceCheckAction?.onRetry !== undefined || retryBrief !== undefined) ? (
            <p className="adoption-baseline-copy" id={serviceNoticeID}>{homeServiceNotice}</p>
          ) : null}
          {retryError !== null ? <p className="workspace-error" role="alert">{retryError}</p> : null}
          <div className="adoption-actions">
            {serviceCheckAction?.onRetry === undefined ? null : (
              <Button
                variant="primary"
                aria-describedby={homeServiceNotice === undefined ? undefined : serviceNoticeID}
                disabled={disabled || retryStarting}
                onClick={serviceCheckAction.onRetry}
              >
                {retryStarting ? "Starting…" : "Retry boundary check"}
              </Button>
            )}
            {retryBrief !== undefined && serviceCheckAction?.onNavigate !== undefined ? (
              <WorkspaceLink
                variant={serviceCheckAction.onRetry === undefined ? "accent" : undefined}
                address={{ kind: "change", id: retryBrief.change_id }}
                onNavigate={serviceCheckAction.onNavigate}
              >
                {serviceCheckAction.onRetry === undefined ? "Open saved request to retry" : "Open saved request"}
              </WorkspaceLink>
            ) : null}
            <Button variant="ghost" disabled={disabled || retryStarting} onClick={onRefresh}>
              Check again
            </Button>
          </div>
        </div>
      ) : null}

      {showBaseline && summary !== null ? (
        <div className="adoption-baseline">
          <div className="adoption-baseline-head">
            <strong>{summary.heading}</strong>
            <Badge variant={summary.badgeVariant}>{summary.badgeLabel}</Badge>
          </div>
          <p className="adoption-baseline-copy">{summary.detail}</p>
          {baselineError === null ? null : <p className="workspace-error" role="alert">{baselineError}</p>}
          {canStartRepair && repairError !== null ? <p className="workspace-error" role="alert">{repairError}</p> : null}
          <div className="adoption-actions">
            {canStartRepair && currentCommit !== undefined && onStartRepair !== undefined ? (
              <Button
                variant="primary"
                disabled={disabled || startingRepair}
                onClick={() => onStartRepair(currentCommit)}
              >
                {startingRepair ? "Starting repair…" : "Have Highbay fix tests first"}
              </Button>
            ) : null}
            {canRunBaseline && currentCommit !== undefined ? (
              <Button
                variant={primaryBaselineAction ? "primary" : "secondary"}
                disabled={disabled || startingBaseline}
                onClick={() => onRunBaseline(currentCommit)}
              >
                {baselineButtonLabel}
              </Button>
            ) : null}
            {canViewOutput ? (
              <Button
                variant={next === "fix_tests" ? "secondary" : "ghost"}
                disabled={disabled}
                aria-pressed={outputOpen || undefined}
                onClick={() => {
                  const open = baseline.state === "tests_failed" ? onOpenBaselineOutput : onOpenOutput;
                  open(baseline.op_id, outputPaneTitle);
                }}
              >
                {outputButtonLabel}
              </Button>
            ) : null}
            {next === "fix_tests" || next === "resolve_findings" ? (
              <Button variant="secondary" disabled={disabled} onClick={onRefresh}>
                {next === "fix_tests" ? "Refresh repository" : "Check again"}
              </Button>
            ) : null}
          </div>
        </div>
      ) : next === "resolve_findings" ? (
        <div className="adoption-actions">
          <Button variant="secondary" disabled={disabled} onClick={onRefresh}>
            Check again
          </Button>
        </div>
      ) : null}
    </section>
  );
}

// ServiceBoundaryReview keeps the evidence and both explicit choices together
// for a new request and for a saved request waiting on its baseline.
export function ServiceBoundaryReview({
  review, disabled, outputOpen, openFile, request, onChoose, onOpenOutput, onOpenFile, onCloseFile,
}: {
  review: BoundaryReview;
  disabled: boolean;
  outputOpen: boolean;
  openFile: string | undefined;
  request: Transport;
  onChoose: (choice: BoundaryChoice) => void;
  onOpenOutput: (opID: string, title: string) => void;
  onOpenFile: (opID: string, path: string) => void;
  onCloseFile: () => void;
}) {
  const { baseline, findings: { total, groups, migration } } = review;
  // A migration assigns each repair to the service that owns its file, so a
  // file no service owns leaves only Leave as is until that file moves.
  const unowned = migration.type === "unowned_files" ? migration.value : undefined;
  return (
    <section className="adoption-service adoption-boundary-review" data-embedded="true" aria-label="Service boundary exceptions">
      <div className="adoption-baseline-head">
        <strong>Service boundary exceptions</strong>
        <Badge variant="warning">{total} in commit {shortCommit(baseline.commit)}</Badge>
      </div>
      <p className="adoption-baseline-copy">
        Tests passed. Only these existing exceptions can be left as is. Highbay always blocks new violations.
      </p>
      <ServiceImportFiles key={`${baseline.op_id}:${baseline.commit}`} opID={baseline.op_id} commit={baseline.commit}
        summary={groups} selected={openFile} disabled={disabled} request={request}
        onOpen={(path) => onOpenFile(baseline.op_id, path)} onClose={onCloseFile} />
      <div className="adoption-actions">
        <Button variant="secondary" aria-pressed={outputOpen || undefined}
          onClick={() => onOpenOutput(baseline.op_id, "Service boundary exceptions and test output")}>
          View check output
        </Button>
        <a className="adoption-policies" href="https://github.com/goadesign/highbay/blob/main/docs/POLICIES.md#service-imports-and-clients"
          target="_blank" rel="noopener noreferrer">See which policies Highbay enforces</a>
      </div>
      <div className="adoption-boundary-outcomes">
        <div className="adoption-boundary-outcome">
          <Button variant="primary" disabled={disabled} onClick={() => onChoose("leave_as_is")}>
            Keep and start design
          </Button>
          <p>
            Design your request now. Only {total === 1 ? "this existing exception" : `these ${total} existing exceptions`} may
            stay.
          </p>
        </div>
        {unowned === undefined ? (
          <div className="adoption-boundary-outcome">
            <Button variant="secondary" disabled={disabled} onClick={() => onChoose("migrate_first")}>
              Fix imports first
            </Button>
            <p>Highbay opens a separate migration change for your review. Your request waits until it merges.</p>
          </div>
        ) : null}
      </div>
      {unowned === undefined ? null : (
        <p className="adoption-baseline-copy">
          {unowned.count === 1 ? "One Go file is" : `${unowned.count} Go files are`} outside every service in your
          design, so a migration can&apos;t fix {unowned.count === 1 ? "it" : "them"}. To migrate instead,
          {unowned.count === 1 ? " move it" : " move each one"} into a service or delete it, commit your changes,
          and choose <strong>Check commit</strong> in Discover.
        </p>
      )}
    </section>
  );
}

interface ServiceChoiceSectionProps {
  mainPackages: readonly string[];
  value: AdoptionService | undefined;
  disabled: boolean;
  omitHeading?: boolean;
  embedded?: boolean;
  onChange: (next: AdoptionService) => void;
}

// ServiceChoiceSection lets the user choose between adopting a verified main
// package or adding a new Goa service when no serving entrypoint was detected.
// A pure library with zero main packages shows the direct new-service scope
// with no empty dropdown or dead second option.
export function ServiceChoiceSection({
  mainPackages, value, disabled, omitHeading = false, embedded = false, onChange,
}: ServiceChoiceSectionProps) {
  const pickerID = useId();
  if (mainPackages.length === 0) {
    return (
      <div className="adoption-service" data-embedded={embedded || undefined} role="region" aria-label="Service target">
        <div className="adoption-service-head">
          {omitHeading ? null : <strong>Add a new service around this module</strong>}
          <p>No existing server or worker entrypoint was detected in this Go module. Highbay will add a new Goa service for your request.</p>
        </div>
      </div>
    );
  }
  const resolved = resolveServiceSelection(mainPackages, value);
  const currentMode = resolved.type;
  const selectedDir = resolved.type === "existing" ? resolved.value.package_dir : mainPackages[0];
  const options = mainPackages.map((pkg) => ({
    value: pkg,
    label: pkg === "." ? ". (module root)" : pkg,
  }));

  return (
    <div className="adoption-service" data-embedded={embedded || undefined} role="region" aria-label="Service target">
      <div className="adoption-service-head">
        {omitHeading ? null : <strong>Choose what Highbay should design</strong>}
        <p>No server or worker entrypoint was detected automatically. Pick an existing main package to adopt, or add a new Goa service.</p>
      </div>
      <PillSwitch
        label="Adoption target"
        options={[
          {
            key: "existing",
            label: "Adopt existing entrypoint",
            selected: currentMode === "existing",
            onSelect: () => {
              if (!disabled) onChange({ type: "existing", value: { package_dir: selectedDir } });
            },
          },
          {
            key: "new_service",
            label: "Add a new service",
            selected: currentMode === "new_service",
            onSelect: () => {
              if (!disabled) onChange({ type: "new_service", value: {} });
            },
          },
        ]}
      />
      {currentMode === "existing" ? (
        <div className="adoption-service-picker">
          <label htmlFor={pickerID}>Main package</label>
          <Select
            id={pickerID}
            value={selectedDir}
            options={options}
            disabled={disabled}
            aria-label="Main package to adopt"
            onValueChange={(packageDir) => onChange({ type: "existing", value: { package_dir: packageDir } })}
          />
        </div>
      ) : null}
    </div>
  );
}

interface StrategyChoiceSectionProps {
  outsideServiceDesignPackages: OutsideServiceDesignPackages | undefined;
  value: AdoptionStrategy | undefined;
  disabled: boolean;
  embedded?: boolean;
  onChange: (next: AdoptionStrategy) => void;
}

// StrategyChoiceSection shows observed layout differences beside the choice
// to design the request now or review a separate migration first.
export function StrategyChoiceSection({
  outsideServiceDesignPackages, value, disabled, embedded = false, onChange,
}: StrategyChoiceSectionProps) {
  const choiceID = useId();
  const selected = resolveStrategySelection(value);
  return (
    <div className="adoption-service" data-embedded={embedded || undefined} role="group" aria-labelledby={choiceID}>
      <div className="adoption-service-head">
        <strong id={choiceID}>Where should Highbay start?</strong>
        {outsideServiceDesignPackages === undefined ? null : (
          <p>
            {outsideServiceDesignPackages.count === 1
              ? "Your Goa service design is in "
              : `Highbay found Goa service designs in ${outsideServiceDesignPackages.count} folders outside the service layout, including `}
            {outsideServiceDesignPackages.example_dir === "."
              ? "the module root"
              : <code>{outsideServiceDesignPackages.example_dir}/</code>}.
            {" "}Highbay looks for each service design in <code>services/&lt;service&gt;/design/</code>.
          </p>
        )}
      </div>
      <div className="adoption-strategy-options">
        <Button variant="secondary" aria-pressed={selected === "adopt_with_request"} disabled={disabled}
          aria-labelledby={`${choiceID}-design`} aria-describedby={`${choiceID}-design-effect`}
          onClick={() => onChange("adopt_with_request")}>
          <strong id={`${choiceID}-design`}>Design my change</strong>
          <span id={`${choiceID}-design-effect`}>Review your feature and any repository changes it needs together.</span>
        </Button>
        <Button variant="secondary" aria-pressed={selected === "migrate_first"} disabled={disabled}
          aria-labelledby={`${choiceID}-migration`} aria-describedby={`${choiceID}-migration-effect`}
          onClick={() => onChange("migrate_first")}>
          <strong id={`${choiceID}-migration`}>Plan a separate migration first</strong>
          <span id={`${choiceID}-migration-effect`}>Review a migration that preserves existing behavior. Your request waits until it’s merged.</span>
        </Button>
      </div>
    </div>
  );
}

interface BaselineOutputPaneProps {
  output: BaselineOutputState;
  disabled: boolean;
  onClose: () => void;
  onLoadMore: () => void;
  onLoadFailures: () => void;
  onReadFailure: (cursor: string) => void;
  onReadFullOutput: () => void;
  onViewSource: (failure: Pick<BaselineTestFailure, "package" | "test">) => void;
  onReturnToOutput: () => void;
}

// BaselineOutputPane displays bounded pages of captured baseline check
// output in a detail pane docked beside the Work column (which slides by
// transform, never resized; see detail-pane.css). Expand widens the pane to
// the full sheet place for long logs; Collapse returns it to the side.
export function BaselineOutputPane({
  output, disabled, onClose, onLoadMore, onLoadFailures, onReadFailure, onReadFullOutput,
  onViewSource, onReturnToOutput,
}: BaselineOutputPaneProps) {
  const [expanded, setExpanded] = useState(false);
  const log = useRef<HTMLDivElement>(null);
  const body = useRef<HTMLDivElement>(null);
  const back = useRef<HTMLButtonElement>(null);
  const outputPosition = useRef<{ scrollTop: number; opener: HTMLButtonElement }>(null);
  const showingSource = output.source !== undefined;
  useLayoutEffect(() => {
    if (body.current === null) return;
    if (showingSource) {
      body.current.scrollTop = 0;
      back.current?.focus({ preventScroll: true });
    } else if (outputPosition.current !== null) {
      const { scrollTop, opener } = outputPosition.current;
      body.current.scrollTop = scrollTop;
      opener.focus({ preventScroll: true });
      outputPosition.current = null;
    }
  }, [showingSource]);
  return (
    <div data-baseline-output>
      <DetailPane
        place={expanded ? "sheet" : "side"}
        title={showingSource ? "Starting test source" : output.title}
        returnTo={showingSource ? "output" : "your tests"}
        onExpand={expanded ? undefined : () => setExpanded(true)}
        onClose={onClose}
        back={showingSource ? { onClick: onReturnToOutput, ref: back } : undefined}
        bodyRef={body}
      >
        {expanded ? (
          <div className="adoption-actions">
            <Button variant="ghost" onClick={() => setExpanded(false)}>Collapse</Button>
          </div>
        ) : null}
        {output.source === undefined ? null : (
          <BaselineTestSourceView source={output.source}
            onRetry={() => { if (output.source !== undefined) onViewSource(output.source); }} />
        )}
        <div hidden={showingSource}>
          {output.failures === undefined ? null : (
            <BaselineTestFailures
              evidence={output.failures}
              disabled={disabled}
              onLoad={onLoadFailures}
              onRead={(cursor) => {
                onReadFailure(cursor);
                log.current?.focus();
              }}
              onSource={(failure, opener) => {
                outputPosition.current = { scrollTop: body.current?.scrollTop ?? 0, opener };
                onViewSource(failure);
              }}
            />
          )}
          <div ref={log} role="region" aria-label="Check log" tabIndex={-1}>
            {output.fromFailure ? (
              <div className="adoption-actions">
                <Button variant="secondary" disabled={disabled} onClick={onReadFullOutput}>Read output from start</Button>
              </div>
            ) : null}
            {output.error !== null ? <p className="workspace-error" role="alert">{output.error}</p> : null}
            {output.capturedBytes > 0 || output.droppedBytes > 0 ? (
              <p className="adoption-output-meta">
                Captured {formatBytes(output.capturedBytes)}
                {output.droppedBytes > 0 ? ` (${formatBytes(output.droppedBytes)} truncated)` : ""}.
              </p>
            ) : null}
            {output.loading && output.text === "" ? (
              <p role="status">Loading check output…</p>
            ) : output.text !== "" ? (
              <pre className="adoption-output-pre" tabIndex={0}>{output.text}</pre>
            ) : output.error === null ? (
              <p className="adoption-baseline-copy">No output was captured for this check.</p>
            ) : null}
            {output.nextCursor !== undefined ? (
              <div className="adoption-actions">
                <Button variant="secondary" disabled={disabled || output.loading} onClick={onLoadMore}>
                  {output.loading ? "Loading…" : "Load more output"}
                </Button>
              </div>
            ) : null}
          </div>
        </div>
      </DetailPane>
    </div>
  );
}
