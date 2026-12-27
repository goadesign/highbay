// ServiceBoundaryReview displays passing service-boundary check results,
// affected-file evidence, and the owner's available choices for keeping
// existing exceptions or opening an independent migration review.
import React, { useState } from "react";
import { Badge, Button, LinkButton, WorkspaceLink } from "../../ui";
import type { WorkspaceAddress } from "../../domain/journey";
import { shortCommit, type BoundaryChoice, type BoundaryReview, type OpenCheckOutput } from "../../domain/adoption";
import { displayFilePath } from "../../domain/file-paths";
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

// ServiceBoundaryReview leads with the concrete findings (policy, specific
// reason, and clickable file link) and inspection controls before any decision
// actions, keeping the two choices neutral so the page never nudges the owner
// to accept exceptions before inspecting them.
export function ServiceBoundaryReview({
  review, continuingRequest, subjectKind, omitHeading = false, omitCommit = false, statusLine, leadInspect = false,
  disabled, starting = false, outputOpen, onChoose, onNavigate, onOpenOutput, onOpenFiles,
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
  disabled: boolean;
  // starting says the request's Start waits for its reply. The choice the
  // owner pressed stays focused as busy; the other choice waits.
  starting?: boolean;
  outputOpen: boolean;
  onChoose?: (choice: BoundaryChoice) => void;
  onNavigate?: (address: WorkspaceAddress) => void;
  onOpenOutput: OpenCheckOutput;
  onOpenFiles: (selection: AffectedFilesSelection) => void;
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
    <section className="adoption-service adoption-boundary-review" data-embedded="true" aria-label="Service boundary exceptions">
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
      <ul className="adoption-findings" aria-label="Service boundary findings">
        {groups.map(({ policy, file, count, detail }) => {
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
      {onChoose === undefined ? null : <div className="adoption-boundary-outcomes">
        <div className="adoption-boundary-outcome">
          <Button variant="secondary"
            {...choice("leave_as_is", continuingRequest || carded ? keepBusyLabel : "Starting design…")}>
            {continuingRequest || carded ? keepLabel : "Keep and start design"}
          </Button>
          <p>{carded
            ? `Allows only ${exceptions}, blocks new violations, and lets Highbay use this commit for builds and pending work.`
            : continuingRequest
              ? `Design continues with only ${exceptions}. Highbay blocks new violations.`
              : `Only ${exceptions} may stay. Highbay blocks new violations.`}</p>
        </div>
        {unowned === undefined && !continuingRequest && !carded ? (
          <div className="adoption-boundary-outcome">
            <Button variant="secondary" {...choice("migrate_first", "Starting migration…")}>
              Fix imports first
            </Button>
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
