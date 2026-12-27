// ServiceBoundaryReview displays passing service-boundary check results,
// affected-file evidence, and the owner's available choices for keeping
// existing exceptions or opening an independent migration review.
import React, { useState } from "react";
import { Badge, Button, LinkButton, WorkspaceLink } from "../../ui";
import type { WorkspaceAddress } from "../../domain/journey";
import { shortCommit, type BoundaryChoice, type BoundaryReview, type OpenCheckOutput } from "../../domain/adoption";
import { displayFilePath } from "../../domain/file-paths";
import type { AffectedFilesSelection } from "./affected-files-pane";

// ServiceBoundaryReview shows the passing check and each choice with its effect
// before the check output and example paths. A delivered request keeps its scope
// when it confirms the exceptions; a proposal or agreed design also offers a
// link to review a separate migration in Discover when migration is available.
// omitHeading leaves the name to the page.
export function ServiceBoundaryReview({
  review, continuingRequest, subjectKind, omitHeading = false, secondary = false, disabled, starting = false, outputOpen,
  onChoose, onNavigate, onOpenOutput, onOpenFiles,
}: {
  review: BoundaryReview;
  continuingRequest: boolean;
  subjectKind?: "proposal" | "confirmed";
  omitHeading?: boolean;
  secondary?: boolean;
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
        <Badge variant="warning">{total} {total === 1 ? "exception" : "exceptions"} in commit {shortCommit(baseline.commit)}</Badge>
      </div>
      <p className="adoption-baseline-copy">Tests passed.</p>
      <div className="adoption-actions">
        <Button variant="secondary"
          onClick={(event) => onOpenFiles({ kind: "imports", opID: baseline.op_id, commit: baseline.commit,
            opening: { kind: "list" }, opener: event.currentTarget })}>Review affected files</Button>
      </div>
      {onChoose === undefined ? null : <div className="adoption-boundary-outcomes">
        <div className="adoption-boundary-outcome">
          <Button variant={secondary ? "secondary" : "primary"}
            {...choice("leave_as_is", continuingRequest || carded ? "Confirming exceptions…" : "Starting design…")}>
            {continuingRequest || carded ? "Keep existing exceptions" : "Keep and start design"}
          </Button>
          <p>{carded
            ? `Only ${exceptions} may stay on this commit.`
            : continuingRequest
              ? `Design continues with only ${exceptions}.`
              : `Only ${exceptions} may stay.`}
            {" "}Highbay blocks new violations.</p>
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
            <WorkspaceLink variant="accent" address={{ kind: "project", discover: "import-fixes" }} onNavigate={onNavigate}>
              Review a separate migration
            </WorkspaceLink>
            <p>{subjectKind === "confirmed" ? "This leaves your agreed design unchanged." : "This leaves your proposal unchanged."}</p>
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
      <div className="adoption-actions">
        <Button variant="secondary" aria-pressed={outputOpen || undefined}
          onClick={(event) => onOpenOutput(baseline.op_id, "Service boundary exceptions and test output", event.currentTarget)}>
          View check output
        </Button>
        <a className="adoption-policies" href="https://github.com/goadesign/highbay/blob/main/docs/POLICIES.md#service-imports-and-clients"
          target="_blank" rel="noopener noreferrer">See which policies Highbay enforces</a>
      </div>
      <strong>Examples by policy</strong>
      <ul className="adoption-findings" aria-label="Policy examples">
        {groups.map(({ policy, file }) => <li key={policy}>
          <div className="adoption-finding-head"><strong>{policy}</strong></div>
          <LinkButton variant="text"
            onClick={(event) => onOpenFiles({ kind: "imports", opID: baseline.op_id, commit: baseline.commit,
              opening: { kind: "file", path: file }, opener: event.currentTarget })}>
            <code>{displayFilePath(file)}</code>
          </LinkButton>
        </li>)}
      </ul>
    </section>
  );
}
