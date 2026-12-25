// The repository blockers that take the place of the request form in Discover:
// what to change for each blocker, the scan's evidence and paths, and the
// owner's Check again with its answer.
import React, { useId, useState } from "react";
import { Button } from "../../ui";
import type { RepositoryFinding, RepositoryFindingFileSummary, WorkspaceAdoption } from "../../types";
import { shortCommit } from "../../domain/adoption";

// FindingFilesRenderer receives the bounded list of files the scan can supply.
export type FindingFilesRenderer = (files: RepositoryFindingFileSummary, title: string) => React.ReactNode;

// useRepositoryRecheck records which visible state an explicit scan checked.
// Only a successful read can answer it, and a newer click owns the feedback.
function useRepositoryRecheck(onRefresh: () => Promise<boolean>) {
  const [check, setCheck] = useState<{ from: WorkspaceAdoption; read: boolean }>();
  function recheck(from: WorkspaceAdoption) {
    const pending = { from, read: false };
    setCheck(pending);
    void onRefresh().then((shown) => setCheck((current) =>
      current !== pending ? current : shown ? { from, read: true } : undefined));
  }
  return { check, recheck };
}

// BlockerFix names the next step and whether its guidance needs a commit reminder.
interface BlockerFix {
  action: string;
  needsCommitReminder: boolean;
}

// blockerFix names the next step for a blocker. source is where the scan read
// the files: the committed tree, or the folder before its first commit. A code
// whose fix depends on the case, such as where the enclosing module is, has
// none and keeps the scan's title.
function blockerFix(code: RepositoryFinding["code"], source: WorkspaceAdoption["repository"]["source"]): BlockerFix | undefined {
  switch (code) {
    case "go_work_present":
      return source === "committed_tree"
        ? { action: "Take Go workspace files out of the commit", needsCommitReminder: false }
        : { action: "Leave Go workspace files out of the first commit", needsCommitReminder: false };
    case "local_replace": return { action: "Fix the local replacements in go.mod", needsCommitReminder: true };
    case "custom_protoc_cmd": return { action: "Remove the custom protoc command", needsCommitReminder: true };
    case "unreadable_go_mod": return { action: "Fix go.mod so Go can read it", needsCommitReminder: true };
    case "unreadable_go_file": return { action: "Fix the Go files Highbay could not read", needsCommitReminder: false };
    case "no_git_head": return { action: "Create a first commit", needsCommitReminder: false };
    default: return undefined;
  }
}

// RepositoryBlockers takes the place of the request form while the scan finds
// blockers. It leads with what to change, keeps the scan's exact evidence (such
// as the path of an enclosing go.work) under each item, and confirms when a
// new check of the commit still finds them.
export function RepositoryBlockers({ adoption, blockers, disabled, inFeatureBrief, hasUnsavedRequest, headingRef, onRefresh, renderFindingFiles }: {
  adoption: WorkspaceAdoption;
  blockers: RepositoryFinding[];
  disabled: boolean;
  inFeatureBrief: boolean;
  hasUnsavedRequest: boolean;
  headingRef?: React.Ref<HTMLHeadingElement>;
  onRefresh: () => Promise<boolean>;
  renderFindingFiles: FindingFilesRenderer;
}) {
  const headingID = useId();
  // check follows one Check again: the state it was selected on, and whether
  // the read it started has been shown. Only a state shown after that read
  // answers it, so a refresh that lands while it runs says nothing. A read
  // that replaced the clicked one started later and scanned again, so its
  // result answers the check too. The answer covers only the checked commit:
  // a later scan of another commit is not what the person asked about.
  const { check, recheck } = useRepositoryRecheck(onRefresh);
  const { repository } = adoption;
  const commitShort = shortCommit(repository.commit);
  const fixes = blockers.map((finding) => blockerFix(finding.code, repository.source));
  const single = blockers.length === 1;
  const singleFix = fixes[0];
  const heading = !single ? "Fix these to continue"
    : singleFix === undefined ? blockers[0].title : `${singleFix.action} to continue`;
  const Heading = inFeatureBrief ? "h2" : "h1";
  const needsCommitReminder = fixes.every((fix) => fix?.needsCommitReminder === true);
  const relatedFindings = repository.findings.filter(({ severity, files }) => severity === "warning" && files.type === "listed");
  const checking = check?.read === false;
  const stillBlocked = check?.read === true && check.from !== adoption &&
    check.from.repository.commit === repository.commit;
  return (
    <section className="adoption-blockers" aria-labelledby={headingID}>
      {repository.module_path === undefined && commitShort === undefined ? null : (
        <div className="adoption-meta">
          {repository.module_path === undefined ? null : <code>{repository.module_path}</code>}
          {commitShort === undefined ? null : <span>Commit <code>{commitShort}</code></span>}
        </div>
      )}
      <Heading ref={headingRef} id={headingID} tabIndex={-1} data-check-destination={inFeatureBrief ? undefined : ""}>{heading}</Heading>
      {single ? (
        <BlockerEvidence finding={blockers[0]} renderFindingFiles={renderFindingFiles} />
      ) : (
        <ul className="adoption-blocker-list">
          {blockers.map((finding, index) => (
            <li key={finding.code}>
              <h3>{fixes[index]?.action ?? finding.title}</h3>
              <BlockerEvidence finding={finding} renderFindingFiles={renderFindingFiles} />
            </li>
          ))}
        </ul>
      )}
      {needsCommitReminder ? <p>{single ? "Commit the fix, then check again." : "Commit the fixes, then check again."}</p> : null}
      {hasUnsavedRequest ? <p>Your draft will be here when you can continue.</p> : null}
      <div className="adoption-actions">
        <Button variant="primary" disabled={disabled || checking} onClick={() => recheck(adoption)}>
          {checking ? "Checking…" : "Check again"}
        </Button>
        <p className="adoption-blocker-status" role="status">
          {!stillBlocked ? null : commitShort === undefined ? "The repository still has no commit."
            : `Commit ${commitShort} still has ${single ? "this problem" : "these problems"}.`}
        </p>
      </div>
      {relatedFindings.length === 0 ? null : (
        <ul className="adoption-findings" aria-label="Other repository findings">
          {relatedFindings.map((finding) => (
            <li className="adoption-finding" data-severity="warning" key={finding.code}>
              <strong>{finding.title}</strong>
              <p className="adoption-finding-detail">{finding.detail}</p>
              {finding.files.type === "listed" ? renderFindingFiles(finding.files.value, finding.title) : null}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

// BlockerEvidence shows the scanner's guidance and the paths it names.
function BlockerEvidence({ finding, renderFindingFiles }: {
  finding: RepositoryFinding;
  renderFindingFiles: FindingFilesRenderer;
}) {
  return (
    <>
      <p className="adoption-blocker-evidence">{finding.detail}</p>
      {finding.files.type === "listed" ? renderFindingFiles(finding.files.value, finding.title) : null}
    </>
  );
}
