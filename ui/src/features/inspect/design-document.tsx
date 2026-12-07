// DesignDocument reads files from the evaluated design in view.
import React, { useEffect } from "react";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import { WorkspaceLink, renderMessageMarkdown } from "../../ui";
import type { StudioSnapshotResult } from "../../types";

type DocumentPosition = Extract<DesignPosition, { kind: "document" }>;

// DesignDocument opens a section of the saved Markdown or reads its exact source.
export function DesignDocument({ snapshot, position, address, onNavigate }: {
  snapshot: StudioSnapshotResult;
  position: DocumentPosition;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  const docs = snapshot.design_docs;
  const goSource = position.format === "go";
  const sources = Object.keys(docs.source_files);
  const firstDocument = docs.has_modular_index ? "docs/design/index.md" : docs.files[0];
  const file = position.file ?? (goSource ? sources[0] : firstDocument);
  const text = file === undefined ? undefined : (goSource ? docs.source_files[file] : docs.markdown_files[file]);
  const headings: { id: string; label: string }[] = [];
  const view = (file?: string, section?: string, format?: DocumentPosition["format"]): WorkspaceAddress =>
    address({ kind: "document", file, section, format });
  const rendered = text !== undefined && position.format === undefined ? renderMessageMarkdown(text.replace(
    /^\s*<!--\s*\/?highbay:generated[^\n]*-->\s*$/gm, "",
  ), {
    heading: (label, level, key, content) => {
      const base = headingID(label);
      let id = base;
      for (let suffix = 1; headings.some((heading) => heading.id === id); suffix++) id = `${base}-${suffix}`;
      headings.push({ id, label });
      return React.createElement(`h${Math.min(level + 1, 6)}`, { id: sectionID(id), key, tabIndex: -1 }, content);
    },
    link: (label, destination, key) => {
      const target = file === undefined ? undefined : documentLink(file, destination, docs.markdown_files, docs.source_files);
      return target === undefined ? undefined : <WorkspaceLink key={key} address={view(target.file, target.section, target.source ? "go" : undefined)}
        onNavigate={onNavigate}>{label}</WorkspaceLink>;
    },
  }) : undefined;
  const servicePaths = new Set(Object.values(docs.service_docs));
  const remaining = docs.files.filter((item) => item !== firstDocument && !servicePaths.has(item));

  useEffect(() => {
    if (position.section === undefined || position.format !== undefined) return;
    const heading = document.getElementById(sectionID(position.section));
    heading?.focus();
    heading?.scrollIntoView({ block: "start" });
  }, [file, position.section, position.format, text]);

  return <div className="inspect-reading">
    <nav className="inspect-list" aria-label={goSource ? "Go sources" : "Design documents"}>
      {goSource ? sources.map((source) => (
        <WorkspaceLink key={source} address={view(source, undefined, "go")} current={source === file} onNavigate={onNavigate}>{source}</WorkspaceLink>
      )) : <>
        {firstDocument === undefined ? null : <WorkspaceLink address={view(firstDocument)} current={firstDocument === file}
          onNavigate={onNavigate}>System</WorkspaceLink>}
        {remaining.map((item) => <WorkspaceLink key={item} address={view(item)} current={item === file} onNavigate={onNavigate}>
          {documentTitle(item)}
        </WorkspaceLink>)}
        {snapshot.service_contracts.flatMap((service) => {
          const serviceFile = docs.service_docs[service.service_key];
          return serviceFile === undefined ? [] : <WorkspaceLink key={service.service_key} address={view(serviceFile)}
            current={serviceFile === file} onNavigate={onNavigate}>{service.title}</WorkspaceLink>;
        })}
        {headings.length < 2 ? null : <>
          <h3>In this document</h3>
          {headings.map((heading) => <WorkspaceLink key={heading.id} address={view(file, heading.id)}
            current={heading.id === position.section} onNavigate={onNavigate}>{heading.label}</WorkspaceLink>)}
        </>}
      </>}
    </nav>
    <article className="inspect-record" aria-label="Selected design document">
      <div className="workspace-actions">
        {position.format !== undefined ? <WorkspaceLink address={view(goSource ? undefined : file, position.section)} onNavigate={onNavigate}>Document</WorkspaceLink> : null}
        {goSource || position.format === "markdown" || text === undefined ? null : (
          <WorkspaceLink address={view(file, position.section, "markdown")} onNavigate={onNavigate}>Markdown</WorkspaceLink>
        )}
        {goSource || sources.length === 0 ? null : <WorkspaceLink address={view(undefined, undefined, "go")} onNavigate={onNavigate}>Go source</WorkspaceLink>}
      </div>
      {file === undefined ? null : <p><small>{file}</small></p>}
      {text === undefined ? <p>{position.file === undefined ? "There is no design document in this evaluation." : "This file is unavailable in the selected design."}</p> : null}
      {text === undefined || position.format === undefined ? rendered : <pre tabIndex={0}><code>{text}</code></pre>}
    </article>
  </div>;
}

// documentLink links only files in this evaluation using repository-relative addresses.
function documentLink(file: string, destination: string, markdown: Record<string, string>, source: Record<string, string>) {
  if (/^(?:[^/#]+:|\/|\\)/.test(destination)) return undefined;
  try {
    const url = new URL(destination, "https://project.invalid/" + file);
    if (url.origin !== "https://project.invalid" || url.search !== "") return undefined;
    const path = decodeURIComponent(url.pathname.slice(1));
    const goSource = Object.hasOwn(source, path);
    return !goSource && !Object.hasOwn(markdown, path) ? undefined : {
      file: path, section: url.hash === "" ? undefined : decodeURIComponent(url.hash.slice(1)), source: goSource,
    };
  } catch {
    return undefined;
  }
}

// headingID follows Markdown's visible words when creating a section label.
function headingID(heading: string): string {
  return heading.replace(/\[([^\]]+)\]\([^)]*\)/g, "$1").toLowerCase().trim().replace(/[^\p{L}\p{N}\p{M}\s_-]/gu, "").replace(/\s+/g, "-");
}

function sectionID(section: string): string {
  return "design-section-" + section;
}

function documentTitle(file: string): string {
  const title = (file.split("/").at(-1) ?? file).replace(/\.md$/, "").replaceAll("-", " ");
  return title.charAt(0).toUpperCase() + title.slice(1);
}
