// Shared design-document Markdown renderer resolving @symbol chips, relative
// design/source links, generated provenance blocks, and embedded evaluated diagrams.
import React, { useLayoutEffect, useRef } from "react";
import { architectureViews } from "../domain/design-path";
import { documentParts } from "../domain/document-text";
import type { DesignPosition, WalkPosition, WorkspaceAddress } from "../domain/journey";
import type { StudioSnapshot } from "../types";
import { DesignDiagram } from "./design-diagram";
import { restoreDocumentReadingPlace } from "./document-reading-place";
import { Icon } from "./icon";
import { renderMessageMarkdown, type MarkdownOptions, type MarkdownSymbolKind } from "./message-markdown";
import { WorkspaceLink } from "./workspace-bar";

export interface DesignMarkdownResolverParams {
  file: string | undefined;
  snapshot: StudioSnapshot;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  flowAddress?: (position: Extract<WalkPosition, { kind: "flow" }>) => WorkspaceAddress;
  onSystemContextDiagram?: () => void;
  repositoryCommit?: string;
}

export interface DesignMarkdownResolvers {
  link: NonNullable<MarkdownOptions["link"]>;
  symbol: NonNullable<MarkdownOptions["symbol"]>;
  image: NonNullable<MarkdownOptions["image"]>;
}

export interface DesignMarkdownProps {
  markdown: string;
  file: string;
  snapshot: StudioSnapshot;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  flowAddress?: (position: Extract<WalkPosition, { kind: "flow" }>) => WorkspaceAddress;
  diagrams?: boolean;
  baseHeadingLevel?: 2 | 3;
  surface?: "document" | "card";
}

// createDesignMarkdownResolvers builds the single set of link, @symbol chip, and
// evaluated-diagram resolvers shared by Design doc, Walk, and Proposal surfaces.
export function createDesignMarkdownResolvers({
  file, snapshot, address, onNavigate, flowAddress, onSystemContextDiagram, repositoryCommit,
}: DesignMarkdownResolverParams): DesignMarkdownResolvers {
  const docs = snapshot.design_docs;
  const baseline = repositoryCommit ?? snapshot.repository_document_commit;

  const link: NonNullable<MarkdownOptions["link"]> = (label, destination, key) => {
    const target = file === undefined ? undefined : documentLink(file, destination);
    if (target === undefined) return undefined;
    let next: WorkspaceAddress;
    if (Object.hasOwn(docs.source_files, target.file)) {
      next = address({ kind: "source", file: target.file });
    } else if (Object.hasOwn(docs.markdown_files, target.file) || snapshot.repository_documents?.paths.includes(target.file)) {
      next = address({ kind: "document", ...target });
    } else if (baseline !== undefined && repositoryMarkdownLink(target.file)) {
      next = address({ kind: "document", ...target, repositoryCommit: baseline });
    } else {
      return undefined;
    }
    const savedReference = next.kind === "change" && next.proposal?.design?.kind === "document" &&
      next.proposal.design.repositoryCommit !== undefined;
    return <WorkspaceLink key={key} address={next} onNavigate={onNavigate}
      documentLink={savedReference || repositoryCommit !== undefined}>{label}</WorkspaceLink>;
  };

  const symbol: NonNullable<MarkdownOptions["symbol"]> = (kind, target, key) => {
    const resolved = resolveDesignSymbol(snapshot, kind, target, address);
    if (resolved.target === undefined) {
      return <span key={key} className="doc-chip">{resolved.mono ? <code>{resolved.label}</code> : resolved.label}</span>;
    }
    return (
      <span key={key} className="doc-chip">
        <WorkspaceLink address={resolved.target} onNavigate={onNavigate}>
          {resolved.mono ? <code>{resolved.label}</code> : resolved.label}
        </WorkspaceLink>
      </span>
    );
  };

  const image: NonNullable<MarkdownOptions["image"]> = (alt, target, key) => {
    const path = /^(?:\.\/)?diagrams\/(sequence\/)?([\w.-]+)\.svg$/.exec(target);
    if (path === null || snapshot.model_json.trim() === "") return undefined;
    const name = path[2];
    const sequence = path[1] !== undefined;
    const contextAlias = !sequence && name === "system-context";
    const firstContext = snapshot.system_context_views[0]?.view_key;
    const staticKey = contextAlias ? firstContext : name;
    const staticView = sequence || staticKey === undefined ? undefined :
      architectureViews(snapshot).find((item) => item.authored && item.view_key === staticKey);
    const flow = contextAlias || staticView !== undefined ? undefined : snapshot.flows.find((item) =>
      item.diagram_view_key === name || item.branches.some((branch) => branch.diagram_view_key === name),
    );
    const drawing = staticView ?? (flow === undefined ? undefined : { view_key: name, title: flow.title });
    if (drawing === undefined) return undefined;
    const branch = flow?.branches.find((item) => item.diagram_view_key === name);
    const walk = flow === undefined ? undefined : flowAddress?.({
      kind: "flow", flowKey: flow.key, diagram: "sequence",
      path: branch === undefined ? undefined : { kind: "branch", key: branch.label },
    });
    if (drawing.view_key === firstContext) onSystemContextDiagram?.();
    return (
      <div key={key} className="doc-diagram">
        <DesignDiagram
          embedded
          scope={alt.trim() || drawing.title}
          snapshot={snapshot}
          viewKey={drawing.view_key}
          presentation={flow === undefined ? undefined : "sequence"}
          address={address}
          onNavigate={onNavigate}
        />
        {walk === undefined ? null : (
          <WorkspaceLink address={walk} onNavigate={onNavigate}>
            Walk this sequence <Icon name="arrow" />
          </WorkspaceLink>
        )}
      </div>
    );
  };

  return { link, symbol, image };
}

// DesignMarkdown renders a read-only design Markdown document with design-doc prose
// typography, generated provenance bands, @symbol chips, relative links, and diagrams.
export function DesignMarkdown({
  markdown, file, snapshot, address, onNavigate, flowAddress,
  diagrams = true, baseHeadingLevel = 2, surface = "document",
}: DesignMarkdownProps) {
  const documentRegion = useRef<HTMLDivElement | null>(null);
  useLayoutEffect(() => { restoreDocumentReadingPlace(documentRegion.current); });
  const resolvers = createDesignMarkdownResolvers({ file, snapshot, address, onNavigate, flowAddress });
  const heading: NonNullable<MarkdownOptions["heading"]> = (_label, level, key, content) => {
    if (surface === "document" && baseHeadingLevel === 2 && level === 1) {
      return <h2 className="doc-h1" key={key}>{content}</h2>;
    }
    const targetLevel = Math.min(level + (baseHeadingLevel - 1), 6);
    return React.createElement(`h${targetLevel}`, { key }, content);
  };

  return (
    <div ref={documentRegion} className="doc-paper" data-document-reading-file={file}
      data-doc-surface={surface === "card" ? "card" : undefined}>
      {documentParts(markdown).map((part) => {
        const authored = part.kind === "authored";
        const content = authored
          ? markdown.slice(part.start, part.end)
          : markdown.slice(part.contentStart, part.contentEnd);
        if (content.trim() === "") return null;
        const body = renderMessageMarkdown(content, {
          softBreak: "space",
          stripHtmlComments: true,
          heading,
          link: resolvers.link,
          symbol: resolvers.symbol,
          image: diagrams ? resolvers.image : undefined,
        });
        if (!authored) {
          return (
            <div className="doc-derived" key={part.start}>
              <span className="doc-source">Generated</span>
              {body}
            </div>
          );
        }
        return <React.Fragment key={part.start}>{body}</React.Fragment>;
      })}
    </div>
  );
}

// resolveDesignSymbol maps @service:, @method:, @flow:, @event:, and @client: tokens
// to exact evaluated snapshot routes without guessing across ambiguous exposures.
function resolveDesignSymbol(
  snapshot: StudioSnapshot,
  kind: MarkdownSymbolKind,
  target: string,
  address: (position: DesignPosition) => WorkspaceAddress,
): { label: string; mono: boolean; target?: WorkspaceAddress } {
  const docs = snapshot.design_docs;
  switch (kind) {
    case "service": {
      const service = snapshot.service_contracts.find((item) => item.service_key === target);
      if (service === undefined) return { label: target, mono: true };
      const docFile = docs.service_docs[service.service_key];
      const dest: DesignPosition = docFile !== undefined && Object.hasOwn(docs.markdown_files, docFile)
        ? { kind: "document", file: docFile }
        : { kind: "contracts", serviceKey: service.service_key };
      return { label: service.title, mono: false, target: address(dest) };
    }
    case "method": {
      for (const service of snapshot.service_contracts) {
        const matches = service.methods.filter(
          (item) => item.doc_symbol === target || `${service.service_key}.${item.name}` === target,
        );
        if (matches.length === 1) {
          return {
            label: target,
            mono: true,
            target: address({ kind: "contracts", serviceKey: service.service_key, exposure: matches[0].exposure_key }),
          };
        }
        if (matches.length > 1) {
          // Do not guess one transport when a method has multiple exposures.
          return {
            label: target,
            mono: true,
            target: address({ kind: "contracts", serviceKey: service.service_key }),
          };
        }
      }
      return { label: target, mono: true };
    }
    case "flow": {
      const flow = snapshot.flows.find((item) => item.key === target);
      if (flow === undefined) return { label: target, mono: true };
      return { label: flow.title, mono: false, target: address({ kind: "overview", flowKey: flow.key }) };
    }
    case "event": {
      for (const stream of snapshot.pulse_streams) {
        const prefix = stream.key + ".";
        if (target.startsWith(prefix)) {
          const topic = target.slice(prefix.length);
          if (Object.hasOwn(stream.topics, topic)) {
            return {
              label: target,
              mono: true,
              target: address({ kind: "contracts", serviceKey: `stream:${stream.key}`, exposure: topic }),
            };
          }
        }
      }
      for (const pool of snapshot.pulse_pools) {
        const prefix = pool.key + ".";
        if (target.startsWith(prefix)) {
          const job = target.slice(prefix.length);
          if (Object.hasOwn(pool.jobs, job)) {
            return {
              label: target,
              mono: true,
              target: address({ kind: "contracts", serviceKey: `pool:${pool.key}`, exposure: job }),
            };
          }
        }
      }
      return { label: target, mono: true };
    }
    case "client": {
      for (const service of snapshot.service_contracts) {
        const client = service.clients.find((item) => item.doc_symbol === target);
        if (client !== undefined) {
          const destService =
            snapshot.service_contracts.find((item) => item.container_key === client.target_key) ??
            snapshot.service_contracts.find((item) => item.service_key === client.target_key);
          if (destService === undefined) {
            return { label: target, mono: true };
          }
          return {
            label: target,
            mono: true,
            target: address({ kind: "contracts", serviceKey: destService.service_key }),
          };
        }
      }
      return { label: target, mono: true };
    }
  }
}

// documentLink resolves portable references relative to the displayed file.
function documentLink(file: string, destination: string) {
  if (/^(?:[^/#]+:|\/|\\)/.test(destination)) return undefined;
  try {
    const url = new URL(destination, "https://project.invalid/" + file);
    if (url.origin !== "https://project.invalid" || url.search !== "") return undefined;
    return {
      file: decodeURIComponent(url.pathname.slice(1)),
      section: url.hash === "" ? undefined : decodeURIComponent(url.hash.slice(1)),
    };
  } catch {
    return undefined;
  }
}

// repositoryMarkdownLink recognizes relative links that can open a repository
// reference. The owner read decides whether the path is an eligible file.
function repositoryMarkdownLink(file: string): boolean {
  return file.endsWith(".md") && (!file.includes("/") ||
    file.startsWith("docs/") && !file.startsWith("docs/design/"));
}
