// Verify shows the current startup proposal and opens cited configuration
// beside it. Development values are never displayed.
import React, { useState } from "react";
import {
  startupDependencies, startupFacts, startupResources,
  type StartupChanges, type StartupResource, type StartupReview,
} from "../../domain/service-startup";
import { Badge, Button, DetailPane, Icon, LinkButton, WorkspaceWriteButton } from "../../ui";
import { displayFilePath } from "../../domain/file-paths";

const list = new Intl.ListFormat("en", { type: "conjunction" });

function resourceTitle(resource: StartupResource, serviceTitles?: ReadonlyMap<string, string>): string {
  return resource.kind === "service" ? serviceTitles?.get(resource.key) ?? resource.key : resource.key;
}

// ServiceStartupReviewCard shows the full initial setup or the differences
// since the prior approval, with unchanged entries available for inspection.
export function ServiceStartupReviewCard({
  review, changes, busy, serviceTitles, onApprove, onMessageTester,
}: {
  review: StartupReview;
  changes?: StartupChanges;
  busy: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  onApprove?: (version: string) => void;
  onMessageTester?: () => void;
}) {
  const [detail, setDetail] = useState<{ resource: StartupResource; version: string }>();
  const { proposal } = review;
  const visibleDetail = detail?.version === proposal.version ? detail : undefined;
  const all = review.state === "first_review" ? startupResources(proposal) : [];
  const label = (item: StartupResource) => resourceTitle(item, serviceTitles);
  const toggleDetails = (item: StartupResource) =>
    setDetail(visibleDetail?.resource.id === item.id ? undefined : { resource: item, version: proposal.version });

  return (
    <section className="startup-review" aria-labelledby="startup-review-heading">
      <h3 id="startup-review-heading" data-service-startup-review="" tabIndex={-1}>Review service startup</h3>
      {all.length === 0 ? null : <strong>{list.format(all.map(label))}</strong>}
      <p className="build-detail-note">
        {review.state === "update_review"
          ? "Review the changes before Highbay uses this setup for the current and later builds."
          : "The Tester used your repository’s own files to prepare this setup. Later builds use it until it changes."}
      </p>
      {all.length === 0 ? null : (
        <ul className="startup-resources">
          {all.map((item) => {
            const sources = list.format([...new Set(item.launch.sources.map(({ file }) => file))].map(displayFilePath));
            const dependencies = startupDependencies(item);
            return (
              <li key={item.id}>
                <LinkButton data-startup-resource="" aria-expanded={visibleDetail?.resource.id === item.id}
                  onClick={() => toggleDetails(item)}>
                  <span>
                    <span className="startup-resource-title">{label(item)}</span>
                    <span className="startup-resource-source">
                      {item.kind === "dependency" ? "Local container · " : ""}From {sources}
                      {dependencies.length === 0 ? "" : " · Needs " + list.format(dependencies)}
                    </span>
                  </span>
                  <Icon name="chevron" />
                </LinkButton>
              </li>
            );
          })}
        </ul>
      )}
      {review.state === "update_review" && changes !== undefined ? <>
        {changes.changed.length === 0 ? (
          <p className="build-detail-note">The reviewed launch inputs match the approved setup.</p>
        ) : (
          <ul className="startup-change-list">
            {changes.changed.map(({ kind, resource, fields, revisedFiles }) => (
              <li key={resource.id} className="startup-change-card">
                <div className="startup-resource-title">
                  <strong>{kind === "added" ? "Add " : ""}{label(resource)}</strong>
                  <Badge variant={kind === "added" ? "accent" : "default"}>
                    {kind === "added" ? "New" : kind === "removed" ? "Removed" : "Changed"}
                  </Badge>
                </div>
                {kind === "changed" ? <>
                  {fields.length === 0 ? null : <dl className="startup-change-fields">
                    {fields.map(({ key, before, after }) => (
                      <React.Fragment key={key}>
                        <dt>{key.startsWith("env:") ? <code>{(after ?? before)?.label}</code> : (after ?? before)?.label}</dt>
                        <dd className="startup-change-values">
                          {before === undefined ? null : <span><span>Before </span><del><StartupFieldValue fact={before} /></del></span>}
                          {after === undefined ? <span>Removed</span> : <span>
                            {before === undefined ? "Added " : "After "}<StartupFieldValue fact={after} />
                          </span>}
                        </dd>
                      </React.Fragment>
                    ))}
                  </dl>}
                  {revisedFiles.length === 0 ? null : <p className="build-detail-note">
                    Updated configuration in <StartupFileList files={revisedFiles} />.
                  </p>}
                </> : <StartupResourceDetails resource={resource} title={label(resource)} />}
              </li>
            ))}
          </ul>
        )}
        {changes.unchanged.length === 0 ? null : (
          <div className="startup-unchanged">
            <p>Unchanged, as you approved them on <time dateTime={review.previous_approved_at}>
              {new Intl.DateTimeFormat("en", { month: "short", day: "numeric" }).format(new Date(review.previous_approved_at))}
            </time>:</p>
            <ul>{changes.unchanged.map((item) => (
              <li key={item.id}>
                <LinkButton variant="text" data-startup-resource="" aria-expanded={visibleDetail?.resource.id === item.id}
                  onClick={() => toggleDetails(item)}>{label(item)}</LinkButton>
              </li>
            ))}</ul>
          </div>
        )}
      </> : null}
      <div className="startup-actions">
        {onApprove === undefined ? null : <WorkspaceWriteButton variant="primary" disabled={busy}
          onClick={() => onApprove(proposal.version)}>
          {review.state === "update_review" ? "Use updated setup" : "Use this setup"}
        </WorkspaceWriteButton>}
        {onMessageTester === undefined ? null : <Button variant="secondary" disabled={busy} onClick={onMessageTester}>
          Ask the Tester for changes
        </Button>}
      </div>
      {onApprove === undefined ? null : (
        <p className="build-detail-note">Once you approve, verification starts when the build and tests are ready.</p>
      )}
      {visibleDetail === undefined ? null : (
        <DetailPane key={visibleDetail.resource.id} place="side" title={label(visibleDetail.resource)}
          returnTo="Review service startup" sub="Service startup, prepared by the Tester"
          onClose={() => setDetail(undefined)}>
          <StartupResourceDetails resource={visibleDetail.resource} title={label(visibleDetail.resource)} />
        </DetailPane>
      )}
    </section>
  );
}

function StartupFileList({ files }: { files: string[] }) {
  return <>{list.formatToParts(files.map(displayFilePath)).map((part, index) =>
    part.type === "element" ? <code key={index}>{part.value}</code> : part.value)}</>;
}

function StartupFieldValue({ fact }: { fact: ReturnType<typeof startupFacts>[number] }) {
  return <>
    {fact.code === true ? <code>{fact.value}</code> : fact.value}
    {fact.files === undefined || fact.files.length === 0 ? null : (
      <span className="startup-field-source">Named in <StartupFileList files={fact.files} /></span>
    )}
  </>;
}

// StartupResourceDetails states the reviewed inputs and cited configuration for one entry.
function StartupResourceDetails({ resource, title }: { resource: StartupResource; title: string }) {
  const { launch } = resource;
  const facts = startupFacts(resource);
  const environment = facts.filter(({ key }) => key.startsWith("env:"));
  const citedByEnvironment = new Set(environment.flatMap(({ files }) => files ?? []));
  const sources = launch.sources.filter(({ file }) => !citedByEnvironment.has(file));

  return <dl className="startup-resource-details">
    {facts.filter(({ key }) => key !== "sources" && !key.startsWith("env:")).map((fact) => (
      <React.Fragment key={fact.key}><dt>{fact.label}</dt><dd><StartupFieldValue fact={fact} /></dd></React.Fragment>
    ))}
    {environment.length === 0 ? null : <>
      <dt className="startup-environment-label">Environment</dt><dd>
        <ul>{environment.map((fact) => (
          <li key={fact.key}><code>{fact.label}</code> · <StartupFieldValue fact={fact} /></li>
        ))}</ul>
        {citedByEnvironment.size === 0 ? null : <p className="startup-trust">
          Highbay passes these values to {title} when it starts it. It never stores or shows them.
        </p>}
      </dd>
    </>}
    {sources.length === 0 ? null : <>
      <dt>Sources</dt><dd><ul>{sources.map(({ file, section }) =>
        <li key={file + " " + section}><code>{displayFilePath(file)}</code> · {section}</li>)}</ul></dd>
    </>}
  </dl>;
}
