// Verify shows the exact startup proposal and opens its source and command
// details alongside it. The review never displays development values.
import React, { useState } from "react";
import type {
  LocalDependencyLaunch, ServiceLaunch, ServiceStartupReview, ServiceStartupStatus, StartupValue,
} from "../../types";
import { Badge, Button, DetailPane, Icon, LinkButton } from "../../ui";

type Resource = (
  | { kind: "service"; key: string; launch: ServiceLaunch; command: string }
  | { kind: "dependency"; key: string; launch: LocalDependencyLaunch }
) & { developmentSources: ServiceStartupReview["development_sources"] };

type StartupReview = Extract<ServiceStartupStatus["progress"], { state: "first_review" | "update_review" }>;

// startupResources puts service commands before the local dependencies they use.
function startupResources(review: ServiceStartupReview): Resource[] {
  const developmentSources = (launch: Resource["launch"]): Resource["developmentSources"] => {
    const names = new Set(Object.values(launch.env).flatMap((parts) =>
      parts.flatMap(({ source }) => source.kind === "development_env" ? [source.value] : [])));
    return Object.fromEntries(launch.sources.map(({ file }) =>
      [file, (review.development_sources[file] ?? []).filter((name) => names.has(name))]));
  };
  const services: Resource[] = Object.entries(review.setup.services).map(([key, launch]) => ({
    kind: "service", key, launch, command: review.commands[key], developmentSources: developmentSources(launch),
  }));
  for (const [key, launch] of Object.entries(review.setup.dependencies)) {
    services.push({ kind: "dependency", key, launch, developmentSources: developmentSources(launch) });
  }
  return services;
}

function resourceID(resource: Resource): string {
  return `${resource.kind}:${resource.key}`;
}

function resourceTitle(resource: Resource, serviceTitles?: ReadonlyMap<string, string>): string {
  return resource.kind === "service" ? serviceTitles?.get(resource.key) ?? resource.key : resource.key;
}

// resourceDependencies lists the named containers a command refers to.
function resourceDependencies(resource: Resource): string[] {
  if (resource.kind === "dependency") return [];
  return [...new Set([...resource.launch.args, ...Object.values(resource.launch.env)].flatMap((value) =>
    value.flatMap(({ source }) => source.kind === "dependency_address" ? [source.value.dependency_key] : [])))];
}

// startupValueText reads argument fragments in order and describes references
// whose values are resolved only when the scenario starts.
function startupValueText(value: StartupValue): string {
  return value.map(({ source }) => {
    switch (source.kind) {
      case "literal": return source.value;
      case "project_file": return source.value;
      case "development_env": return `${source.value} from your launch environment`;
      case "service_address": return `assigned ${source.value.listener.toUpperCase()} ${source.value.format} for ${source.value.service_key}`;
      case "dependency_address": return `assigned ${source.value.format} for ${source.value.dependency_key}`;
    }
  }).join("");
}

// ServiceStartupReviewCard shows the current proposal, or the changes from the
// previous approval with a way to read the full proposed setup.
export function ServiceStartupReviewCard({
  review, busy, serviceTitles, onApprove, onMessageTester,
}: {
  review: StartupReview;
  busy: boolean;
  serviceTitles?: ReadonlyMap<string, string>;
  onApprove?: (version: string) => void;
  onMessageTester?: () => void;
}) {
  const [detail, setDetail] = useState<{ resource: Resource; version: string; removed: boolean }>();
  const [fullVersion, setFullVersion] = useState<string>();
  const { proposal } = review;
  const visibleDetail = detail?.version === proposal.version ? detail : undefined;
  const update = review.state === "update_review";
  const all = startupResources(proposal);
  const previous = new Map(update ? startupResources(review.previous).map((item) => [resourceID(item), item]) : []);
  const changed = all.filter((item) => JSON.stringify(item) !== JSON.stringify(previous.get(resourceID(item))));
  const removed = [...previous.values()].filter((item) => !all.some((present) => resourceID(present) === resourceID(item)));
  const full = !update || fullVersion === proposal.version;
  const visible = full ? all : changed;
  const label = (item: Resource) => resourceTitle(item, serviceTitles);
  const list = new Intl.ListFormat("en", { type: "conjunction" });

  return (
    <section className="startup-review" aria-labelledby="startup-review-heading">
      <h3 id="startup-review-heading" data-service-startup-review="" tabIndex={-1}>Review service startup</h3>
      <strong>{update ? "Changes to the approved setup" : list.format(all.map(label))}</strong>
      <p className="build-detail-note">
        {update
          ? "Review what changed. Later builds use the approved setup until it changes again."
          : "The Tester used your repository’s own files to prepare this setup. Later builds use it until it changes."}
      </p>
      {visible.length === 0 && removed.length === 0 ? (
        <p className="build-detail-note">The cited source files changed.</p>
      ) : null}
      {visible.length === 0 && removed.length === 0 ? null : (
        <ul className="startup-resources">
          {visible.map((item) => {
            const id = resourceID(item);
            const sources = list.format([...new Set(item.launch.sources.map(({ file }) => file))]);
            const dependencies = resourceDependencies(item);
            const selected = visibleDetail !== undefined && !visibleDetail.removed && resourceID(visibleDetail.resource) === id;
            return (
              <li key={id}>
                <LinkButton data-startup-resource="" aria-expanded={selected}
                  onClick={() => setDetail(selected ? undefined : { resource: item, version: proposal.version, removed: false })}>
                  <span>
                    <span className="startup-resource-title">{label(item)}
                      {update && !previous.has(id) ? <Badge variant="accent">New</Badge> : null}
                    </span>
                    <span className="startup-resource-source">
                      {item.kind === "dependency" ? "Local container · " : ""}From {sources}
                      {dependencies.length === 0 ? "" : ` · Needs ${list.format(dependencies)}`}
                    </span>
                  </span>
                  <Icon name="chevron" />
                </LinkButton>
              </li>
            );
          })}
          {removed.map((item) => {
            const id = resourceID(item);
            const selected = visibleDetail?.removed === true && resourceID(visibleDetail.resource) === id;
            return (
              <li key={id}>
                <LinkButton data-startup-resource="" aria-expanded={selected}
                  onClick={() => setDetail(selected ? undefined : { resource: item, version: proposal.version, removed: true })}>
                  <span><span className="startup-resource-title">{label(item)}</span>
                    <span className="startup-resource-source">Removed from this setup</span></span>
                  <Icon name="chevron" />
                </LinkButton>
              </li>
            );
          })}
        </ul>
      )}
      {update ? <LinkButton variant="text" onClick={() => setFullVersion(full ? undefined : proposal.version)}>
        {full ? "Show changes" : "View full setup"}
      </LinkButton> : null}
      <div className="startup-actions">
        {onApprove === undefined ? null : <Button variant="primary" disabled={busy}
          onClick={() => onApprove(proposal.version)}>
          {update ? "Use updated setup" : "Use this setup"}
        </Button>}
        {onMessageTester === undefined ? null : <Button variant="secondary" disabled={busy} onClick={onMessageTester}>
          Ask the Tester for changes
        </Button>}
      </div>
      <p className="build-detail-note">Verification starts automatically when the build and tests are ready.</p>
      {visibleDetail === undefined ? null : (
        <DetailPane place="side" title={label(visibleDetail.resource)} returnTo="Review service startup"
          sub={visibleDetail.removed ? "Previous service startup" : "Service startup, prepared by the Tester"}
          onClose={() => setDetail(undefined)}>
          <StartupResourceDetails resource={visibleDetail.resource} />
        </DetailPane>
      )}
    </section>
  );
}

// StartupResourceDetails states the reviewed inputs and cited configuration for
// one service or dependency.
function StartupResourceDetails({ resource }: { resource: Resource }) {
  const { launch, developmentSources } = resource;
  const dependencies = resourceDependencies(resource);
  return <dl className="startup-resource-details">
    {resource.kind === "service" ? <>
      <dt>Command package</dt><dd><code>./{resource.command}</code></dd>
      <dt>Ready when</dt><dd>
        {resource.launch.readiness.check.kind === "http"
          ? <><code>{resource.launch.readiness.check.value}</code> answers on its assigned HTTP port.</>
          : `The assigned ${resource.launch.readiness.listener.toUpperCase()} port accepts a connection.`}
      </dd>
    </> : <>
      <dt>Container image</dt><dd><code>{resource.launch.image}</code></dd>
      <dt>Port</dt><dd>{resource.launch.port}</dd>
      <dt>Local state</dt><dd><code>{resource.launch.data_dir}</code></dd>
    </>}
    {launch.args.length === 0 ? null : <>
      <dt>Arguments</dt><dd><ul>{launch.args.map((arg, index) => <li key={index}><code>{startupValueText(arg)}</code></li>)}</ul></dd>
    </>}
    {dependencies.length === 0 ? null : <><dt>Needs</dt><dd>{dependencies.join(", ")}</dd></>}
    {Object.keys(launch.env).length === 0 ? null : <>
      <dt>Environment</dt><dd><ul>
        {Object.entries(launch.env).map(([name, value]) => {
          const [first] = value;
          const sameName = value.length === 1 && first.source.kind === "development_env" && first.source.value === name;
          const description = sameName ? "from your launch environment" : startupValueText(value);
          return <li key={name}><code>{name}</code> · {description}</li>;
        })}
      </ul></dd>
    </>}
    <dt>Sources</dt><dd><ul>{launch.sources.map(({ file, section }, index) => {
      const names = developmentSources[file] ?? [];
      return <li key={index}><code>{file}</code> · {section}
        {names.map((name) => <React.Fragment key={name}> · <code>{name}</code></React.Fragment>)}
      </li>;
    })}</ul></dd>
  </dl>;
}
