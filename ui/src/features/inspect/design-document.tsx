// DesignDocument reads files from the evaluated design in view, renders generated
// blocks with provenance, resolves @symbol design cross-references, and preserves
// exact source ranges for inline edits.
import React, { useEffect, useMemo, useRef, useState } from "react";
import { documentLines, documentParts, firstChangedCharacter, generatedParts, relativeDocumentPath } from "../../domain/document-text";
import type { DesignPosition, WalkPosition, WorkspaceAddress } from "../../domain/journey";
import { Button, DesignDiagram, Icon, Select, Textarea, TextInput, WorkspaceLink, renderMessageMarkdown } from "../../ui";
import type { StudioFlow, StudioSnapshot } from "../../types";
import { DesignParagraph, type DocumentReference } from "./design-paragraph";

type DocumentPosition = Extract<DesignPosition, { kind: "document" }>;
const generatedFlowsPath = "docs/design/flows.md";

interface DocumentHeading {
  id: string;
  label: string;
  level: number;
  partStart: number;
  offset: number;
}

/** DocumentEditing keeps the write and the draft with the addressed change. */
export interface DocumentEditing {
  read: (file: string, evaluated: string) => { markdown: string; write: (markdown: string) => void; finish: () => void } | undefined;
  actions: (file: string) => React.ReactNode;
  feedback: (file: string, jump: (() => void) | undefined) => React.ReactNode;
  pending: (file: string) => boolean;
  disabled: boolean;
}

/** ActiveParagraph fixes the portion of the document the person chose to edit. */
interface ActiveParagraph {
  kind: "paragraph" | "section";
  file: string;
  start: number;
  end: number;
  source: string;
  words: string;
  write: (markdown: string) => void;
  finish: () => void;
}

// DesignDocument opens a section of the saved Markdown or reads its exact Goa source.
export function DesignDocument({ snapshot, position, address, onNavigate, flowAddress, editing, onAsk }: {
  snapshot: StudioSnapshot;
  position: DocumentPosition;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  flowAddress?: (position: Extract<WalkPosition, { kind: "flow" }>) => WorkspaceAddress;
  editing?: DocumentEditing;
  onAsk?: (file: string, passage: string) => void;
}) {
  const [activeParagraph, setActiveParagraph] = useState<ActiveParagraph>();
  const [editingAgreement, setEditingAgreement] = useState(false);
  const [passage, setPassage] = useState<{ key: string; words: string }>();
  const [outlineFilter, setOutlineFilter] = useState<{ file?: string; query: string }>({ query: "" });
  const lastMarkdownRef = useRef<{ file?: string; section?: string }>({});
  const article = useRef<HTMLElement | null>(null);
  const openingSection = useRef(false);
  const docs = snapshot.design_docs;
  const goSource = position.format === "go";
  const sources = Object.keys(docs.source_files);
  const hasGeneratedFlows = snapshot.flows.length > 0 && !Object.hasOwn(docs.markdown_files, generatedFlowsPath);
  const firstDocument = docs.has_modular_index ? "docs/design/index.md" : docs.files[0] ??
    (hasGeneratedFlows ? generatedFlowsPath : undefined);

  useEffect(() => {
    if (!goSource && position.file !== undefined) {
      lastMarkdownRef.current = { file: position.file, section: position.section };
    }
  }, [goSource, position.file, position.section]);

  const file = position.file ?? (goSource ? sources[0] : firstDocument);
  const generatedFlows = !goSource && hasGeneratedFlows && file === generatedFlowsPath;
  const evaluated = file === undefined ? undefined : goSource ? docs.source_files[file] :
    generatedFlows ? flowDocumentMarkdown(snapshot.flows) : docs.markdown_files[file];
  const agreed = snapshot.subject_kind === "confirmed";
  const editor = goSource || generatedFlows || agreed && !editingAgreement ? undefined : editing;
  const editable = file === undefined || evaluated === undefined ? undefined : editor?.read(file, evaluated);
  const text = editable?.markdown ?? evaluated;
  const active = editor !== undefined && position.format === undefined && activeParagraph?.file === file ? activeParagraph : undefined;
  const display = active?.source ?? text;
  const pending = file !== undefined && editor?.pending(file) === true;
  const changedAt = evaluated === undefined || text === undefined || evaluated === text ? undefined : firstChangedCharacter(evaluated, text);
  const checkedGenerated = evaluated === undefined || display === evaluated ? [] : generatedParts(evaluated);
  let generatedIndex = 0;
  let sourceGeneratedIndex = 0;

  const jumpToEdit = changedAt === undefined ? undefined : () => {
    const targets = Array.from(article.current?.querySelectorAll<HTMLElement>("[data-document-offset]") ?? []);
    const target = targets.filter((item) => Number(item.dataset.documentOffset) <= changedAt).at(-1) ?? targets[0];
    target?.focus();
    target?.scrollIntoView({ block: "center" });
  };

  const headings: DocumentHeading[] = [];
  const view = (targetFile?: string, section?: string, format?: DocumentPosition["format"]): WorkspaceAddress =>
    address({ kind: "document", file: targetFile, section, format });

  const returnMarkdownFile = goSource ? (lastMarkdownRef.current.file ?? firstDocument) : file;
  const returnMarkdownSection = goSource ? lastMarkdownRef.current.section : position.section;

  const link = (label: string, destination: string, key: string) => {
    const target = file === undefined ? undefined : documentLink(file, destination, docs.markdown_files, docs.source_files);
    return target === undefined ? undefined : (
      <WorkspaceLink key={key} address={view(target.file, target.section, target.source ? "go" : undefined)}
        onNavigate={onNavigate}>{label}</WorkspaceLink>
    );
  };

  const symbol = (kind: "service" | "method" | "flow" | "event" | "client", target: string, key: string) => {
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

  let renderedSystemContext = false;
  const image = (alt: string, target: string, key: string) => {
    const path = /^(?:\.\/)?diagrams\/(sequence\/)?([\w.-]+)\.svg$/.exec(target);
    if (path === null || snapshot.model_json.trim() === "") return undefined;
    const name = path[2];
    const staticView = path[1] !== undefined ? undefined : name === "system-context" ? snapshot.system_context_views[0] :
      [...snapshot.system_context_views, ...snapshot.services_views].find((view) => view.view_key === name);
    const flow = staticView !== undefined ? undefined : snapshot.flows.find((item) =>
      item.diagram_view_key === name || item.branches.some((branch) => branch.diagram_view_key === name),
    );
    const viewKey = staticView?.view_key ?? (flow === undefined ? undefined : name);
    if (viewKey === undefined) return undefined;
    const branch = flow?.branches.find((item) => item.diagram_view_key === name);
    const walk = flow === undefined ? undefined : flowAddress?.({
      kind: "flow", flowKey: flow.key, sequence: true,
      path: branch === undefined ? undefined : { kind: "branch", key: branch.label },
    });
    if (viewKey === snapshot.system_context_views[0]?.view_key) renderedSystemContext = true;
    return (
      <div key={key} className="doc-diagram">
        <DesignDiagram embedded scope={alt.trim() || staticView?.title || flow?.title || "System context"} snapshot={snapshot}
          viewKey={viewKey} presentation={flow === undefined ? undefined : "sequence"} address={address} onNavigate={onNavigate} />
        <WorkspaceLink address={walk ?? address({ kind: "architecture", viewKey })} onNavigate={onNavigate}>
          {walk === undefined ? "Open diagram" : "Walk this sequence"} <Icon name="arrow" />
        </WorkspaceLink>
      </div>
    );
  };

  const referenceFile = active?.file;
  const references = useMemo(() => referenceFile === undefined ? [] : documentReferences(snapshot, referenceFile), [snapshot, referenceFile]);

  const paragraphEditor = (key?: string) => active === undefined || editor === undefined ? null : (
    <React.Fragment key={key}>
      {pending ? <small className="document-pending" role="status">Pending update</small> : null}
      <DesignParagraph
        words={active.words}
        label={active.kind === "section" ? "New section" : undefined}
        references={references}
        preview={renderMessageMarkdown(active.words, { link, symbol, softBreak: "space", stripHtmlComments: true })}
        disabled={editor.disabled}
        onChange={(words) => {
          setActiveParagraph({ ...active, words });
          if (active.kind === "section") {
            const title = words.trim().replace(/^#{1,6}\s*/, "");
            if (title === "") {
              active.write(active.source);
              return;
            }
            const gap = active.source.endsWith("\n\n") ? "" : active.source.endsWith("\n") ? "\n" : "\n\n";
            const section = /^#{1,6}\s/.test(words.trimStart()) ? words : "## " + words;
            active.write(active.source + gap + section + "\n");
          } else {
            active.write(active.source.slice(0, active.start) + words + active.source.slice(active.end));
          }
        }}
        onDone={() => { active.finish(); setActiveParagraph(undefined); }}
      />
    </React.Fragment>
  );

  const renderDocHeading = (label: string, level: number, key: string, content: React.ReactNode, partStart: number, offset: number) => {
    const base = headingID(label);
    let id = base;
    for (let suffix = 1; headings.some((heading) => heading.id === id); suffix++) id = `${base}-${suffix}`;
    headings.push({ id, label, level, partStart, offset });
    if (level === 1) {
      return <h2 className="doc-h1" id={sectionID(id)} key={key} tabIndex={-1}>{content}</h2>;
    }
    return React.createElement(`h${Math.min(level, 6)}`, { id: sectionID(id), key, tabIndex: -1 }, content);
  };

  const rendered = display !== undefined && !goSource ? documentParts(display).map((part) => {
    const authored = part.kind === "authored";
    const checked = authored ? undefined : checkedGenerated[generatedIndex++];
    const content = authored ? display.slice(part.start, part.end) : checked === undefined || evaluated === undefined ?
      display.slice(part.contentStart, part.contentEnd) : evaluated.slice(checked.contentStart, checked.contentEnd);
    const lines = documentLines(content);
    const bodyOffset = authored ? part.start : checked === undefined ? part.contentStart :
      part.start + checked.contentStart - checked.start;
    const body = renderMessageMarkdown(content, {
      softBreak: "space",
      stripHtmlComments: true,
      heading: (label, level, key, words, line) => renderDocHeading(label, level, key, words, part.start, bodyOffset + lines[line].start),
      link,
      symbol,
      image: position.format !== undefined || authored && display !== evaluated ? undefined : image,
      paragraph: !authored || (editor === undefined && onAsk === undefined) || file === undefined ? undefined : (firstLine, pastLastLine, key, pBody) => {
        const paragraph = `${part.start}-${firstLine}`;
        const canEdit = editor !== undefined && !editor.disabled;
        const start = editor === undefined ? undefined : part.start + lines[firstLine].start;
        const end = editor === undefined ? undefined : part.start + lines[pastLastLine - 1].end;
        if (active?.kind === "paragraph" && active.start === start) return paragraphEditor(key);
        return (
          <div className="document-paragraph" key={key}>
            <p data-document-paragraph={paragraph} data-document-offset={start} tabIndex={start === undefined ? undefined : -1}>{pBody}</p>
            {canEdit && editable !== undefined && start !== undefined && end !== undefined ? (
              <Button variant="ghost" aria-label="Edit paragraph"
                onClick={() => setActiveParagraph({
                  kind: "paragraph", file, start, end, source: display,
                  words: display.slice(start, end), write: editable.write, finish: editable.finish,
                })}><Icon name="edit" /></Button>
            ) : null}
            {pending && active === undefined && start !== undefined && end !== undefined && changedAt !== undefined &&
              changedAt >= start && changedAt <= end ? <small className="document-pending" role="status">Pending update</small> : null}
            {passage?.key !== paragraph || onAsk === undefined ? null : (
              <div className="document-question">
                <Button variant="secondary" onPointerDown={(event) => event.preventDefault()}
                  onClick={() => onAsk(file, passage.words)}>Ask Architect</Button>
              </div>
            )}
          </div>
        );
      },
    });
    if (!authored && !generatedFlows) {
      return (
        <div className="doc-derived" key={part.start}>
          <span className="doc-source">Generated</span>
          {body}
        </div>
      );
    }
    return <React.Fragment key={part.start}>{body}</React.Fragment>;
  }) : undefined;

  // Exclude only files actually rendered under evaluated Services or Decision log so
  // non-service top-level docs like docs/design/flows.md always remain navigable.
  const serviceEntries = snapshot.service_contracts.flatMap((service) => {
    const serviceFile = docs.service_docs[service.service_key];
    return serviceFile !== undefined && Object.hasOwn(docs.markdown_files, serviceFile)
      ? [{ key: service.service_key, title: service.title, file: serviceFile }]
      : [];
  });
  const renderedServicePaths = new Set(serviceEntries.map((entry) => entry.file));
  const decisionEntries = Object.entries(docs.decision_docs)
    .filter(([, decisionFile]) => Object.hasOwn(docs.markdown_files, decisionFile))
    .map(([key, decisionFile]) => ({ key, title: documentTitle(decisionFile), file: decisionFile }));
  const renderedDecisionPaths = new Set(decisionEntries.map((entry) => entry.file));
  const generalDocs = [...docs.files, ...(hasGeneratedFlows ? [generatedFlowsPath] : [])].filter(
    (item) => item !== firstDocument && !renderedServicePaths.has(item) && !renderedDecisionPaths.has(item),
  );
  const outlineHeadings = headings.filter((heading) => heading.level >= 2);
  const filterableOutline = outlineHeadings.length >= 8;
  const outlineQuery = filterableOutline && outlineFilter.file === file ? outlineFilter.query : "";
  const matchingHeadings = outlineHeadings.filter(({ label }) => label.toLowerCase().includes(outlineQuery.trim().toLowerCase()));
  const sourceHeading = headings.find(({ id }) => id === position.section);
  const systemDiagram = position.format === undefined && file === "docs/design/index.md" &&
    !renderedSystemContext && snapshot.system_context_views.length > 0
    ? image("System context", "diagrams/system-context.svg", "system-context") : null;

  useEffect(() => {
    if (position.section === undefined || goSource) return;
    const heading = document.getElementById(sectionID(position.section));
    if (heading !== null) {
      heading.focus();
      heading.scrollIntoView({ block: "start" });
    } else if (position.format === "markdown" && sourceHeading !== undefined) {
      const field = article.current?.querySelector<HTMLTextAreaElement>(`textarea[data-document-offset="${sourceHeading.partStart}"]`);
      if (field === undefined || field === null) return;
      const prefix = text?.slice(sourceHeading.partStart, sourceHeading.offset).replaceAll("\r\n", "\n") ?? "";
      const line = prefix.split("\n").length - 1;
      field.focus({ preventScroll: true });
      field.setSelectionRange(prefix.length, prefix.length);
      field.scrollTop = line * Number.parseFloat(getComputedStyle(field).lineHeight);
      field.scrollIntoView({ block: "start" });
    }
  }, [file, position.section, position.format, evaluated, goSource]);

  // A read-only source points at the same heading as its rendered document.
  function sourceText(content: string, start: number) {
    if (sourceHeading === undefined || sourceHeading.offset < start || sourceHeading.offset >= start + content.length) return content;
    const offset = sourceHeading.offset - start;
    const lineEnd = content.indexOf("\n", offset);
    const end = lineEnd === -1 ? content.length : lineEnd;
    return <>{content.slice(0, offset)}<span id={sectionID(sourceHeading.id)} tabIndex={-1}>{content.slice(offset, end)}</span>{content.slice(end)}</>;
  }

  useEffect(() => {
    setActiveParagraph(undefined);
  }, [file, position.format]);

  useEffect(() => {
    setEditingAgreement(false);
  }, [snapshot.request_revision]);

  useEffect(() => {
    if (onAsk === undefined || position.format !== undefined) return;
    const rememberSelection = () => {
      const selected = document.getSelection();
      const words = selected?.toString().trim();
      const start = selected?.anchorNode;
      const paragraph = (start instanceof Element ? start : start?.parentElement)?.closest("[data-document-paragraph]");
      const key = paragraph?.getAttribute("data-document-paragraph");
      const end = selected?.focusNode;
      setPassage(key !== null && key !== undefined && paragraph !== null && paragraph !== undefined && article.current?.contains(paragraph) &&
        end !== null && end !== undefined && article.current.contains(end) && words !== undefined && words !== "" ?
          { key, words } : undefined);
    };
    document.addEventListener("selectionchange", rememberSelection);
    return () => document.removeEventListener("selectionchange", rememberSelection);
  }, [onAsk, position.format]);

  return (
    <div className="doc-stage">
      <nav className="doc-nav" aria-label={goSource ? "Design documents and Go sources" : "Design documents"}>
        {firstDocument === undefined ? null : (
          <WorkspaceLink address={view(firstDocument)} current={!goSource && firstDocument === file} onNavigate={onNavigate}>
            {firstDocument === generatedFlowsPath ? "Flows" : "System"}
          </WorkspaceLink>
        )}
        {generalDocs.map((item) => (
          <WorkspaceLink key={item} address={view(item)} current={!goSource && item === file} onNavigate={onNavigate}>
            {documentTitle(item)}
          </WorkspaceLink>
        ))}
        {serviceEntries.length === 0 ? null : (
          <div className="doc-service-nav">
            <h2>Services</h2>
            <div className="doc-service-links">
              {serviceEntries.map((entry) => (
                <WorkspaceLink key={entry.key} address={view(entry.file)} current={!goSource && entry.file === file} onNavigate={onNavigate}>
                  {entry.title}
                </WorkspaceLink>
              ))}
            </div>
          </div>
        )}
        {decisionEntries.length === 0 ? null : (
          <div className="doc-service-nav">
            <h2>Decision log</h2>
            <div className="doc-service-links">
              {decisionEntries.map((entry) => (
                <WorkspaceLink key={entry.key} address={view(entry.file)} current={!goSource && entry.file === file} onNavigate={onNavigate}>
                  {entry.title}
                </WorkspaceLink>
              ))}
            </div>
          </div>
        )}
        {!goSource && outlineHeadings.length > 0 ? (
          <div className="doc-outline">
            <h2>In this document</h2>
            {!filterableOutline ? null : (
              <TextInput type="search" aria-label="Filter section headings" placeholder="Find a section…" value={outlineQuery}
                onChange={(event) => setOutlineFilter({ file, query: event.currentTarget.value })} />
            )}
            {matchingHeadings.length > 0 ? null : <p className="highbay-muted">No matching sections.</p>}
            {matchingHeadings.length === 0 ? null : (
              <div className="doc-outline-picker">
                <Select aria-label="In this document" value={matchingHeadings.some(({ id }) => id === position.section) ? position.section ?? "" : ""}
                  options={[
                    { value: "", label: "Jump to a section", disabled: true },
                    ...matchingHeadings.map(({ id, label }) => ({ value: id, label })),
                  ]}
                  onValueChange={(section) => {
                    openingSection.current = true;
                    onNavigate(view(file, section, position.format));
                  }}
                  onCloseAutoFocus={(event) => {
                    if (!openingSection.current) return;
                    openingSection.current = false;
                    event.preventDefault();
                  }} />
              </div>
            )}
            <div className="doc-outline-links">
              {matchingHeadings.map((heading) => (
                <WorkspaceLink key={heading.id} address={view(file, heading.id, position.format)}
                  current={heading.id === position.section} onNavigate={onNavigate}>{heading.label}</WorkspaceLink>
              ))}
            </div>
          </div>
        ) : null}
        {sources.length === 0 ? null : (
          <div className="doc-outline">
            <h2>Goa source (read-only)</h2>
            <div className="doc-source-links">
              {sources.map((source) => (
                <WorkspaceLink key={source} address={view(source, undefined, "go")} current={goSource && source === file} onNavigate={onNavigate}>
                  <span title={source}>{source.replace(/^design\//, "")}</span>
                </WorkspaceLink>
              ))}
            </div>
          </div>
        )}
      </nav>
      <article className="doc-paper" aria-label="Selected design document" ref={article}>
        <div className="doc-filebar">
          <div className="doc-filebar-info">
            {file === undefined ? null : (
              <>
                <code>{goSource ? file : file.slice(file.lastIndexOf("/") + 1)}</code>
                {editor?.actions(file)}
              </>
            )}
            {goSource || generatedFlows || !agreed || editing === undefined || active !== undefined ? null : (
              <Button variant="ghost" disabled={editing.disabled} onClick={() => setEditingAgreement(!editingAgreement)}>
                {editingAgreement ? "Read agreed design" : "Edit document"}
              </Button>
            )}
          </div>
          <nav className="doc-mode" aria-label="Document format">
            <WorkspaceLink address={view(returnMarkdownFile, returnMarkdownSection)} current={position.format === undefined}
              onNavigate={onNavigate}>Document</WorkspaceLink>
            {firstDocument === undefined ? null : (
              <WorkspaceLink address={view(returnMarkdownFile, returnMarkdownSection, "markdown")} current={position.format === "markdown"}
                onNavigate={onNavigate}>Markdown</WorkspaceLink>
            )}
            {sources.length === 0 ? null : (
              <WorkspaceLink address={view(goSource ? file : sources[0], undefined, "go")} current={goSource}
                onNavigate={onNavigate}>Goa source</WorkspaceLink>
            )}
          </nav>
        </div>
        {file === undefined ? null : editor?.feedback(file, jumpToEdit)}
        {text === undefined ? (
          <p>{position.file === undefined ? "There is no design document in this evaluation." : "This file is unavailable in the selected design."}</p>
        ) : null}
        {text === undefined || position.format === undefined ? rendered : goSource ? (
          <pre className="doc-go-source" tabIndex={0}><code>{text}</code></pre>
        ) : editor === undefined || editable === undefined ? (
          <pre className="doc-go-source" tabIndex={0}><code>{sourceText(text, 0)}</code></pre>
        ) : (
          <div className="document-source">
            {documentParts(text).map((part, index) => {
              const checked = part.kind === "authored" ? undefined : checkedGenerated[sourceGeneratedIndex++];
              const content = checked === undefined || evaluated === undefined ? text.slice(part.start, part.end) :
                evaluated.slice(checked.start, checked.end);
              return part.kind === "generated" ? (
                <div className="doc-source-lock" key={index} data-document-offset={part.start}>
                  <span className="doc-source">Generated · Read-only</span>
                  <pre tabIndex={0}><code>{sourceText(content, part.start)}</code></pre>
                </div>
              ) : (
                <React.Fragment key={index}>
                  {pending && changedAt !== undefined && changedAt >= part.start && changedAt <= part.end ?
                    <small className="document-pending" role="status">Pending update</small> : null}
                  <Textarea aria-label="Authored Markdown" data-document-offset={part.start} value={content} readOnly={editor.disabled} wrap="off"
                    rows={Math.max(3, content.split("\n").length)}
                    onBlur={editable.finish}
                    onKeyDown={(event) => {
                      if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
                        event.preventDefault();
                        event.currentTarget.blur();
                      }
                    }}
                    onChange={(event) => editable.write(text.slice(0, part.start) + event.currentTarget.value + text.slice(part.end))} />
                </React.Fragment>
              );
            })}
          </div>
        )}
        {systemDiagram}
        {active?.kind === "section" ? paragraphEditor() :
          file === undefined || text === undefined || position.format !== undefined || editor === undefined || editor.disabled ||
          editable === undefined || active !== undefined ? null : (
            <div className="doc-add-section">
              <Button variant="ghost" onClick={() => setActiveParagraph({
                kind: "section", file, start: text.length, end: text.length, source: text, words: "## ", write: editable.write, finish: editable.finish,
              })}>Add section</Button>
            </div>
          )}
      </article>
    </div>
  );
}

// resolveDesignSymbol maps @service:, @method:, @flow:, @event:, and @client: tokens
// to exact evaluated snapshot routes without guessing across ambiguous exposures.
function resolveDesignSymbol(
  snapshot: StudioSnapshot,
  kind: "service" | "method" | "flow" | "event" | "client",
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

// flowDocumentMarkdown uses the same evaluated steps and view keys as Walk.
// The virtual document can be read as Markdown without writing project files.
function flowDocumentMarkdown(flows: readonly StudioFlow[]): string {
  const oneLine = (words: string) => words.replace(/\s+/g, " ").trim();
  const picture = (title: string, viewKey?: string) => viewKey === undefined ? [] : [
    `![${oneLine(title).replaceAll("[", "\\[").replaceAll("]", "\\]")}](diagrams/${viewKey}.svg)`,
  ];
  const sections = flows.flatMap((flow) => {
    const steps = new Map(flow.steps.map((step) => [step.key, step]));
    const shownSteps = (keys: readonly string[]) => keys.flatMap((key, index) => {
      const step = steps.get(key);
      return step === undefined ? [] : [
        `${index + 1}. ${oneLine(step.summary)}${step.sees === undefined ? "" : ` · ${oneLine(step.sees)}`}`,
      ];
    }).join("\n");
    return [
      "## " + oneLine(flow.title),
      flow.description ?? "",
      ...picture(flow.title, flow.diagram_view_key),
      shownSteps(flow.steps.filter((step) => step.branch_label === undefined).map((step) => step.key)),
      ...flow.branches.flatMap((branch) => [
        "### " + oneLine(branch.label),
        ...picture(branch.label, branch.diagram_view_key),
        shownSteps(branch.step_keys),
      ]),
      ...flow.examples.flatMap((example) => [
        "### " + oneLine(example.title),
        oneLine(example.input),
        "**Expected outcome** " + oneLine(example.expect),
      ]),
    ];
  });
  return ["# Flows", "<!-- highbay:generated flows -->", ...sections.filter(Boolean), "<!-- /highbay:generated -->"].join("\n\n") + "\n";
}

/** documentReferences builds the shared autocomplete index of real symbols and documents. */
function documentReferences(snapshot: StudioSnapshot, from: string): DocumentReference[] {
  const docs = snapshot.design_docs;
  const references: DocumentReference[] = [];
  const seen = new Set<string>();
  const add = (title: string, kind: string, insertText: string) => {
    if (seen.has(insertText)) return;
    seen.add(insertText);
    references.push({ title, kind, insertText });
  };
  for (const service of snapshot.service_contracts) {
    add(service.title, "service", `@service:${service.service_key}`);
    const seenSymbols = new Set<string>();
    for (const method of service.methods) {
      if (seenSymbols.has(method.doc_symbol)) continue;
      seenSymbols.add(method.doc_symbol);
      add(method.doc_symbol, "method", `@method:${method.doc_symbol}`);
    }
    for (const client of service.clients) {
      add(client.doc_symbol, "client", `@client:${client.doc_symbol}`);
    }
  }
  for (const flow of snapshot.flows) {
    add(flow.title, "flow", `@flow:${flow.key}`);
  }
  for (const stream of snapshot.pulse_streams) {
    for (const topic of Object.keys(stream.topics)) {
      add(`${stream.key}.${topic}`, "event", `@event:${stream.key}.${topic}`);
    }
  }
  for (const pool of snapshot.pulse_pools) {
    for (const job of Object.keys(pool.jobs)) {
      add(`${pool.key}.${job}`, "job", `@event:${pool.key}.${job}`);
    }
  }
  for (const file of docs.files) {
    if (file === from || !Object.hasOwn(docs.markdown_files, file)) continue;
    const href = relativeDocumentPath(from, file);
    add(documentTitle(file), "document", `[${documentTitle(file)}](${href})`);
  }
  return references;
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
