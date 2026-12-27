// ServiceBoundaryReview displays passing service-boundary check results,
// affected-file evidence, and the owner's available choices for keeping
// existing exceptions or opening an independent migration review.
import React, { useState } from "react";
import { Badge, Button, LinkButton, WorkspaceLink, WorkspaceWriteButton } from "../../ui";
import type { WorkspaceAddress } from "../../domain/journey";
import { shortCommit, type BoundaryChoice, type BoundaryReview, type OpenCheckOutput } from "../../domain/adoption";
import { displayFilePath } from "../../domain/file-paths";
import type { ServiceImportGroup } from "../../types";
import type { AffectedFilesSelection } from "./affected-files-pane";

// conciseFindingReason extracts the first plain-English sentence from a
// server-recorded group detail so cards name the specific rule cause (imported
// package, whole-file placement, shared package, direct Pulse, client layout)
// without rendering raw multiline diagnostics.
function conciseFindingReason(detail: string): string | undefined {
  const normalized = detail.replace(/\s+/g, " ").trim();
  if (normalized === "") return undefined;
  const end = normalized.indexOf(". ");
  const sentence = end === -1 ? normalized : normalized.slice(0, end + 1);
  const capped = sentence.length <= 160 ? sentence : `${sentence.slice(0, 157).replace(/\s+\S*$/, "")}…`;
  const punctuated = /[.!?…]$/.test(capped) ? capped : `${capped}.`;
  return /^[a-z]+ /.test(punctuated) ? punctuated.charAt(0).toUpperCase() + punctuated.slice(1) : punctuated;
}

// prioritizeBoundaryGroups moves the policy group explaining an unowned file
// to the front while preserving server order among the remaining groups, so a
// migration blocker is never collapsed behind a preview limit.
function prioritizeBoundaryGroups(
  groups: readonly ServiceImportGroup[],
  unowned: { count: number; file: string } | undefined,
): readonly ServiceImportGroup[] {
  if (unowned === undefined || groups.length <= 1) return groups;
  const index = groups.findIndex(
    (group) => group.file === unowned.file || group.policy === "Go files outside a declared service",
  );
  if (index <= 0) return groups;
  return [groups[index], ...groups.slice(0, index), ...groups.slice(index + 1)];
}

// ServiceBoundaryReview leads with the concrete findings (policy, specific
// reason, and clickable file link) and inspection controls before any decision
// actions, keeping the two choices neutral so the page never nudges the owner
// to accept exceptions before inspecting them.
export function ServiceBoundaryReview({
  review, continuingRequest, subjectKind, omitHeading = false, omitCommit = false, statusLine, leadInspect = false,
  previewGroups, disabled, starting = false, outputOpen, onChoose, onNavigate, onOpenOutput, onOpenFiles, ref,
}: {
  review: BoundaryReview;
  continuingRequest: boolean;
  subjectKind?: "proposal" | "confirmed";
  omitHeading?: boolean;
  // omitCommit leaves the checked commit to an enclosing page header so the
  // same digest never appears twice on screen.
  omitCommit?: boolean;
  // statusLine replaces the default Tests passed line when an enclosing card
  // combines the checkout commit, passing tests, and unchanged-subject note.
  statusLine?: React.ReactNode;
  // leadInspect emphasizes inspecting the affected files as the leading action
  // while keeping the decision choices neutral.
  leadInspect?: boolean;
  // previewGroups bounds how many policy groups show inline before an
  // expansion toggle so decision choices stay reachable when many policies fail.
  previewGroups?: number;
  disabled: boolean;
  // starting says the request's Start waits for its reply. The choice the
  // owner pressed stays focused as busy; the other choice waits.
  starting?: boolean;
  outputOpen: boolean;
  onChoose?: (choice: BoundaryChoice) => void;
  onNavigate?: (address: WorkspaceAddress) => void;
  onOpenOutput: OpenCheckOutput;
  onOpenFiles: (selection: AffectedFilesSelection) => void;
  // ref goes on the review's section, so a caller can recover focus that was
  // inside the review when the review leaves the page.
  ref?: React.Ref<HTMLElement>;
}) {
  const { baseline, findings: { total, groups, migration } } = review;
  // A migration assigns each repair to the service that owns its file, so a
  // file no service owns leaves only Leave as is until that file moves.
  const unowned = migration.type === "unowned_files" ? migration.value : undefined;
  const exceptions = total === 1 ? "this exception" : "these exceptions";
  const keepLabel = total === 1 ? "Keep existing exception" : "Keep existing exceptions";
  const keepBusyLabel = total === 1 ? "Confirming exception…" : "Confirming exceptions…";
  const carded = subjectKind !== undefined;
  // pressed is the choice the owner pressed last. Only these choices start
  // this review's request, so while a Start waits it is the busy one.
  const [pressed, setPressed] = useState<BoundaryChoice | null>(null);
  // Scope expansion to the exact check op_id so a fresh check starts collapsed.
  const [expandedOpID, setExpandedOpID] = useState<string | null>(null);
  const orderedGroups = prioritizeBoundaryGroups(groups, unowned);
  const canCollapse = previewGroups !== undefined && orderedGroups.length > previewGroups;
  const expanded = expandedOpID === baseline.op_id;
  const visibleGroups = canCollapse && !expanded ? orderedGroups.slice(0, previewGroups) : orderedGroups;
  const hiddenGroups = canCollapse && !expanded ? orderedGroups.slice(previewGroups) : [];
  const hiddenFindings = hiddenGroups.reduce((sum, group) => sum + group.count, 0);
  // Avoid repeating an unowned file path already linked in a visible finding
  // card; when the unowned example is distinct, render it as an actionable link.
  const unownedLinkedAbove = unowned !== undefined && visibleGroups.some((group) => group.file === unowned.file);
  const unownedExampleLink = unowned === undefined || unownedLinkedAbove ? null : (
    <LinkButton variant="text"
      onClick={(event) => onOpenFiles({ kind: "imports", opID: baseline.op_id, commit: baseline.commit,
        opening: { kind: "file", path: unowned.file }, opener: event.currentTarget })}>
      <code>{displayFilePath(unowned.file)}</code>
    </LinkButton>
  );
  const compactHead = omitHeading && omitCommit && statusLine === undefined;
  const choice = (option: BoundaryChoice, busyLabel: string) => ({
    disabled: disabled || (starting && pressed !== option),
    busy: starting && pressed === option,
    busyLabel,
    onClick: () => {
      setPressed(option);
      onChoose?.(option);
    },
  });
  return (
    <section ref={ref} className="adoption-service adoption-boundary-review" data-embedded="true" aria-label="Service boundary exceptions">
      {compactHead ? (
        <div className="boundary-review-summary">
          <Badge variant="warning">
            {total} {total === 1 ? "service boundary exception" : "service boundary exceptions"}
          </Badge>
          <span>Tests passed.</span>
        </div>
      ) : (
        <>
          <div className="adoption-baseline-head">
            {omitHeading ? null : <strong>Service boundary exceptions</strong>}
            <Badge variant="warning">
              {total} {total === 1 ? "service boundary exception" : "service boundary exceptions"}
            </Badge>
          </div>
          <p className="adoption-baseline-copy">
            {statusLine ?? (omitCommit
              ? "Tests passed."
              : <>Commit <code title={baseline.commit}>{shortCommit(baseline.commit)}</code>: tests passed.</>)}
          </p>
        </>
      )}
      <ul className="adoption-findings" aria-label="Service boundary findings">
        {visibleGroups.map(({ policy, file, count, detail }) => {
          const reason = conciseFindingReason(detail);
          return (
            <li key={policy} className="adoption-finding" data-severity="warning">
              <div className="adoption-finding-head">
                <strong>{policy}</strong>
                {count > 1 ? <Badge variant="outline">{count} findings</Badge> : null}
              </div>
              {reason === undefined ? null : <p className="adoption-finding-detail">{reason}</p>}
              <div className="adoption-finding-file">
                {count > 1 ? <span className="adoption-finding-example">Example:</span> : null}
                <LinkButton variant="text"
                  onClick={(event) => onOpenFiles({ kind: "imports", opID: baseline.op_id, commit: baseline.commit,
                    opening: { kind: "file", path: file }, opener: event.currentTarget })}>
                  <code>{displayFilePath(file)}</code>
                </LinkButton>
              </div>
            </li>
          );
        })}
      </ul>
      {canCollapse ? (
        <div className="boundary-findings-more">
          <LinkButton variant="text" aria-expanded={expanded}
            onClick={() => setExpandedOpID(expanded ? null : baseline.op_id)}>
            {expanded
              ? "Show fewer policies"
              : `Show ${hiddenGroups.length} more ${hiddenGroups.length === 1 ? "policy" : "policies"} (${hiddenFindings} ${hiddenFindings === 1 ? "finding" : "findings"})`}
          </LinkButton>
        </div>
      ) : null}
      <div className="adoption-actions">
        <Button variant={leadInspect ? "primary" : "secondary"}
          onClick={(event) => onOpenFiles({ kind: "imports", opID: baseline.op_id, commit: baseline.commit,
            opening: { kind: "list" }, opener: event.currentTarget })}>Review affected files</Button>
        <Button variant="secondary" aria-pressed={outputOpen || undefined}
          onClick={(event) => onOpenOutput(baseline.op_id, "Service boundary exceptions and test output", event.currentTarget)}>
          View check output
        </Button>
        <a className="adoption-policies" href="https://github.com/goadesign/highbay/blob/main/docs/POLICIES.md#service-imports-and-clients"
          target="_blank" rel="noopener noreferrer">See which policies Highbay enforces</a>
      </div>
      {unowned === undefined ? null : (
        <p className="adoption-baseline-copy">
          Highbay needs a service owner for each file to plan a migration.{" "}
          {unowned.count === 1
            ? <>Move {unownedExampleLink ?? "the unassigned file"} into a service or update the design, commit, then choose <strong>Check commit</strong>{onChoose !== undefined ? " in Discover" : ""}.</>
            : <>Move all {unowned.count} unassigned files{unownedExampleLink === null ? null : <> (including {unownedExampleLink})</>} into a service or update the design, commit, then choose <strong>Check commit</strong>{onChoose !== undefined ? " in Discover" : ""}.</>}{" "}
          <a className="adoption-policies"
            href="https://github.com/goadesign/highbay/blob/main/docs/POLICIES.md#starting-a-project"
            target="_blank" rel="noopener noreferrer">How to assign a file</a>
        </p>
      )}
      {onChoose === undefined ? null : <div className="adoption-boundary-outcomes">
        <div className="adoption-boundary-outcome">
          <WorkspaceWriteButton variant="secondary"
            {...choice("leave_as_is", continuingRequest || carded ? keepBusyLabel : "Starting design…")}>
            {continuingRequest || carded ? keepLabel : "Keep and start design"}
          </WorkspaceWriteButton>
          <p>{carded
            ? `Allows only ${exceptions}, blocks new violations, and lets Highbay use this commit for builds and pending work.`
            : continuingRequest
              ? `Design continues with only ${exceptions}. Highbay blocks new violations.`
              : `Only ${exceptions} may stay. Highbay blocks new violations.`}</p>
        </div>
        {unowned === undefined && !continuingRequest && !carded ? (
          <div className="adoption-boundary-outcome">
            <WorkspaceWriteButton variant="secondary" {...choice("migrate_first", "Starting migration…")}>
              Fix imports first
            </WorkspaceWriteButton>
            <p>Review a separate migration first. Your request waits until it merges.</p>
          </div>
        ) : null}
        {unowned === undefined && carded && onNavigate !== undefined ? (
          <div className="adoption-boundary-outcome">
            <WorkspaceLink address={{ kind: "project", discover: "import-fixes" }} onNavigate={onNavigate}>
              Review a separate migration
            </WorkspaceLink>
            <p>Opens migration scope in Discover before planning starts. Nothing starts yet.</p>
          </div>
        ) : null}
      </div>}
    </section>
  );
}
