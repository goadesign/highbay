// DesignDocument reads files from the evaluated design in view, renders generated
// blocks with provenance, resolves @symbol design cross-references, and preserves
// exact source ranges for inline edits.
import React, { useEffect, useMemo, useRef, useState } from "react";
import { documentLines, documentParts, firstChangedCharacter, generatedParts, relativeDocumentPath } from "../../domain/document-text";
import { tabHasContent } from "../../domain/design-path";
import type { DesignPosition, WalkPosition, WorkspaceAddress } from "../../domain/journey";
import { formatBranchLabel } from "../../domain/roles";
import type { Transport } from "../../transport";
import {
  Button, Icon, Select, SplitPane, Textarea, TextInput, WorkspaceLink, createDesignMarkdownResolvers, headingIDs,
  renderMessageMarkdown, resolveDocumentSection, restoreDocumentReadingPlace, type SelectOption,
} from "../../ui";
import type { StudioFlow, StudioSnapshot } from "../../types";
import { DesignParagraph, type DocumentReference } from "./design-paragraph";

type DocumentPosition = Extract<DesignPosition, { kind: "document" }>;
type RepositoryRead = { key: string; markdown: string } | { key: string; status: number; message: string };
const generatedFlowsPath = "docs/design/flows.md";

interface DocumentHeading {
  id: string;
  label: string;
  level: number;
  parentLabel?: string;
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

// DesignDocument opens a section of the saved Markdown or reads the Markdown source.
export function DesignDocument({ snapshot, position, address, onNavigate, flowAddress, editing, onAsk, request, onRefresh }: {
  snapshot: StudioSnapshot;
  position: DocumentPosition;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  flowAddress?: (position: Extract<WalkPosition, { kind: "flow" }>) => WorkspaceAddress;
  editing?: DocumentEditing;
  onAsk?: (file: string, passage: string, section?: string) => void;
  request: Transport;
  onRefresh: () => void;
}) {
  const [activeParagraph, setActiveParagraph] = useState<ActiveParagraph>();
  const [editingAgreement, setEditingAgreement] = useState(false);
  const [passage, setPassage] = useState<{ key: string; words: string | null; section?: string }>();
  const [outlineFilter, setOutlineFilter] = useState<{ file?: string; query: string }>({ query: "" });
  const [repositoryRead, setRepositoryRead] = useState<RepositoryRead>();
  const [readAttempt, setReadAttempt] = useState(0);
  const refresh = useRef(onRefresh);
  refresh.current = onRefresh;
  const article = useRef<HTMLElement | null>(null);
  const missingSection = useRef<HTMLParagraphElement | null>(null);
  const openingSection = useRef(false);
  const docs = snapshot.design_docs;
  const hasGeneratedFlows = snapshot.flows.length > 0 && !Object.hasOwn(docs.markdown_files, generatedFlowsPath);
  const firstDocument = docs.has_modular_index ? "docs/design/index.md" : docs.files[0] ??
    (hasGeneratedFlows ? generatedFlowsPath : undefined);

  const file = position.file ?? firstDocument;
  const repositoryDocs = snapshot.repository_documents;
  const repositoryChange = snapshot.change_id;
  const repositoryRevision = snapshot.request_revision;
  const savedReference = position.repositoryCommit !== undefined && repositoryChange !== undefined &&
    repositoryRevision !== undefined && position.file !== undefined && !Object.hasOwn(docs.markdown_files, position.file) &&
    !(hasGeneratedFlows && position.file === generatedFlowsPath);
  const referencePaths = savedReference && position.file !== undefined ? [position.file] : repositoryDocs?.paths ?? [];
  const repositoryPath = position.file !== undefined && referencePaths.includes(position.file) ? position.file : undefined;
  const repositoryCommit = savedReference ? position.repositoryCommit : repositoryDocs?.commit;
  const repositoryKey = repositoryCommit === undefined || repositoryPath === undefined ? undefined :
    JSON.stringify([repositoryChange, repositoryRevision, repositoryCommit, repositoryPath]);
  const staleReference = savedReference && snapshot.repository_document_commit !== repositoryCommit;
  const referenceRead = !staleReference && repositoryRead?.key === repositoryKey ? repositoryRead : undefined;
  const referenceFailure = staleReference ? { status: 409 } :
    referenceRead !== undefined && "status" in referenceRead ? referenceRead : undefined;

  useEffect(() => {
    if (staleReference) {
      setRepositoryRead(undefined);
      return;
    }
    if (repositoryKey === undefined || repositoryCommit === undefined || repositoryPath === undefined) return;
    const controller = new AbortController();
    const read = savedReference && repositoryChange !== undefined && repositoryRevision !== undefined
      ? request("get_revision_repository_document", {
        change_id: repositoryChange, request_revision: repositoryRevision, expected_commit: repositoryCommit, path: repositoryPath,
      }, controller.signal)
      : request("get_repository_document", { commit: repositoryCommit, path: repositoryPath }, controller.signal);
    void read.then((result) => {
      if (controller.signal.aborted) return;
      if (result.ok) {
        setRepositoryRead({ key: repositoryKey, markdown: result.result.markdown });
      } else {
        setRepositoryRead({ key: repositoryKey, status: result.status, message: result.message });
        if (result.status === 409) refresh.current();
      }
    });
    return () => controller.abort();
  }, [readAttempt, repositoryChange, repositoryCommit, repositoryKey, repositoryPath, repositoryRevision,
    request, savedReference, staleReference]);

  const generatedFlows = hasGeneratedFlows && file === generatedFlowsPath;
  const evaluated = repositoryPath !== undefined
    ? (referenceRead !== undefined && "markdown" in referenceRead ? referenceRead.markdown : undefined)
    : file === undefined ? undefined :
      generatedFlows ? flowDocumentMarkdown(snapshot.flows, snapshot.model_json) : docs.markdown_files[file];
  const agreed = snapshot.subject_kind === "confirmed";
  const editor = repositoryPath !== undefined || generatedFlows || agreed && !editingAgreement ? undefined : editing;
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
    address({ kind: "document", file: targetFile, section, format,
      repositoryCommit: savedReference && targetFile === repositoryPath ? repositoryCommit : undefined });

  let renderedSystemContext = false;
  const { link, symbol, image } = createDesignMarkdownResolvers({
    file,
    snapshot,
    address,
    onNavigate,
    flowAddress,
    repositoryCommit: savedReference ? repositoryCommit : undefined,
    onSystemContextDiagram: () => { renderedSystemContext = true; },
  });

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

  let currentH2: string | undefined;
  let currentH3: string | undefined;
  const nextHeadingID = headingIDs();
  const renderDocHeading = (label: string, level: number, key: string, content: React.ReactNode, partStart: number, offset: number) => {
    const id = nextHeadingID(label);
    let parentLabel: string | undefined;
    if (level <= 1) {
      currentH2 = undefined;
      currentH3 = undefined;
    } else if (level === 2) {
      currentH2 = label;
      currentH3 = undefined;
    } else if (level === 3) {
      parentLabel = currentH2;
      currentH3 = label;
    } else {
      parentLabel = currentH3 ?? currentH2;
    }
    headings.push({ id, label, level, parentLabel, partStart, offset });
    const targeted = position.section === id || undefined;
    if (level === 1) {
      return <h2 className="doc-h1" id={sectionID(id)} key={key} tabIndex={-1} data-jump-highlight={targeted}>{content}</h2>;
    }
    return React.createElement(`h${Math.min(level, 6)}`, {
      id: sectionID(id), key, tabIndex: -1, "data-jump-highlight": targeted,
    }, content);
  };

  const referenceLines = repositoryPath !== undefined && display !== undefined ? documentLines(display) : [];
  const rendered = display === undefined ? undefined : repositoryPath !== undefined
    ? renderMessageMarkdown(display, {
      stripHtmlComments: true,
      link,
      heading: (label, level, key, words, line) =>
        renderDocHeading(label, level, key, words, 0, referenceLines[line].start),
    })
    : documentParts(display).map((part) => {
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
        const paragraph = `${snapshot.request_revision}:${file}:${part.start}-${firstLine}`;
        const canEdit = editor !== undefined && !editor.disabled;
        const start = editor === undefined ? undefined : part.start + lines[firstLine].start;
        const end = editor === undefined ? undefined : part.start + lines[pastLastLine - 1].end;
        if (active?.kind === "paragraph" && active.start === start) return paragraphEditor(key);
        return (
          <div className="document-paragraph" key={key}>
            <p data-document-paragraph={paragraph} data-document-offset={start}
              data-document-section={display === evaluated ? headings.at(-1)?.id : undefined}
              tabIndex={start === undefined ? undefined : -1}>{pBody}</p>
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
                {passage.words === null ? (
                  <p className="document-selection-notice" role="status">Select only authored design text to ask the Architect.</p>
                ) : (
                  <Button variant="secondary" onPointerDown={(event) => event.preventDefault()}
                    onClick={() => {
                      if (passage.words !== null) onAsk(file, passage.words, passage.section);
                    }}>Ask Architect</Button>
                )}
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
  });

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
  const labelCounts = new Map<string, number>();
  for (const heading of outlineHeadings) {
    labelCounts.set(heading.label, (labelCounts.get(heading.label) ?? 0) + 1);
  }
  const filterableOutline = outlineHeadings.length >= 8;
  const outlineQuery = filterableOutline && outlineFilter.file === file ? outlineFilter.query : "";
  const normalizedOutlineQuery = outlineQuery.trim().toLowerCase();
  const matchingHeadings = outlineHeadings.filter(({ label, parentLabel }) =>
    label.toLowerCase().includes(normalizedOutlineQuery) ||
    (normalizedOutlineQuery !== "" && (parentLabel?.toLowerCase().includes(normalizedOutlineQuery) ?? false)),
  );
  const repositoryFolders = new Map<string, { path: string; name: string }[]>();
  for (const path of referencePaths) {
    const separator = path.lastIndexOf("/");
    const folder = separator < 0 ? "." : path.slice(0, separator);
    const entries = repositoryFolders.get(folder) ?? [];
    entries.push({ path, name: path.slice(separator + 1) });
    repositoryFolders.set(folder, entries);
  }
  const mobileDocOptions: SelectOption[] = [
    ...(firstDocument === undefined ? [] : [{ value: firstDocument, label: firstDocument === generatedFlowsPath ? "Flows" : "System" }]),
    ...generalDocs.map((item) => ({ value: item, label: documentTitle(item) })),
    ...serviceEntries.map((entry) => ({ value: entry.file, label: `Service · ${entry.title}` })),
    ...decisionEntries.map((entry) => ({ value: entry.file, label: `Decision · ${entry.title}` })),
    ...Array.from(repositoryFolders, ([folder, entries]) => entries.map((item): SelectOption => ({
      value: item.path, label: item.name, group: ["Repository docs", folder === "." ? "Project folder" : folder],
    }))).flat(),
  ];
  const hasSelectedDocOption = file !== undefined && mobileDocOptions.some((opt) => opt.value === file);
  const section = repositoryPath !== undefined && position.section !== undefined
    ? resolveDocumentSection(headings, position.section)
    : position.section;
  const sourceHeading = headings.find(({ id }) => id === section);
  const systemDiagram = position.format === undefined && file === "docs/design/index.md" &&
    !renderedSystemContext && snapshot.system_context_views.length > 0
    ? image("System context", "diagrams/system-context.svg", "system-context") : null;

  useEffect(() => {
    if (restoreDocumentReadingPlace(article.current)) return;
    if (position.section === undefined) return;
    const heading = section === undefined ? null : document.getElementById(sectionID(section));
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
    } else {
      missingSection.current?.focus();
    }
  }, [file, position.section, position.format, evaluated, section]);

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
      if (selected === null || selected.rangeCount !== 1 || selected.isCollapsed) {
        setPassage(undefined);
        return;
      }
      const words = selected.toString();
      const range = selected.getRangeAt(0);
      const start = selectedParagraph(range.startContainer);
      const end = selectedParagraph(range.endContainer);
      const paragraph = end ?? start;
      const key = paragraph?.dataset.documentParagraph;
      if (key === undefined || !article.current?.contains(paragraph ?? null) || words.trim() === "") {
        setPassage(undefined);
        return;
      }
      const root = range.commonAncestorContainer;
      const ancestor = root instanceof Element ? root : root.parentElement;
      // The buttons beside paragraphs are excluded from text selection. If
      // other controls or generated content cross the range, keep the person's
      // selection visible and ask them to adjust it before quoting anything.
      const otherContent = ancestor?.querySelectorAll(".doc-derived, .document-paragraph-editor, .document-pending, button, input, select, textarea");
      const crossesOtherContent = Array.from(otherContent ?? []).some((element) =>
        range.intersectsNode(element) && getComputedStyle(element).userSelect !== "none");
      if (start === null || end === null || !article.current.contains(start) || !article.current.contains(end) || crossesOtherContent) {
        setPassage({ key, words: null });
        return;
      }
      setPassage({ key, words, section: start.dataset.documentSection });
    };
    document.addEventListener("selectionchange", rememberSelection);
    return () => document.removeEventListener("selectionchange", rememberSelection);
  }, [onAsk, position.format]);

  if (repositoryPath === undefined && !tabHasContent(snapshot, "document")) {
    return repositoryDocs?.state === "unavailable" ? (
      <p className="inspect-status" role="status">
        Repository docs could not be listed.{" "}
        <Button variant="ghost" onClick={onRefresh}>Try again</Button>
      </p>
    ) : (
      <p className="inspect-status">There's no design document here yet. The Architect writes one when a service changes.</p>
    );
  }

  return (
    <div className="doc-stage">
      <SplitPane
        storageKey="highbay:doc-split"
        layout="content"
        defaultRatio={0.22}
        minRatio={0.14}
        maxRatio={0.38}
        label="Resize design document navigation and reading panes"
        primary={
          <nav className="doc-nav" aria-label="Design documents">
        {mobileDocOptions.length > 1 || mobileDocOptions.length === 1 && referencePaths.length > 0 ? (
          <div className="doc-mobile-picker">
            <label className="doc-mobile-field">
              Document
              <Select
                aria-label="Design document"
                value={hasSelectedDocOption ? file ?? "" : ""}
                selectedLabel={repositoryPath}
                options={hasSelectedDocOption ? mobileDocOptions : [
                  { value: "", label: "Choose a document", disabled: true },
                  ...mobileDocOptions,
                ]}
                onValueChange={(nextFile) => {
                  if (nextFile !== "") onNavigate(view(nextFile, undefined, position.format));
                }}
              />
            </label>
          </div>
        ) : null}
        <div className="doc-desktop-nav">
          {firstDocument === undefined ? null : (
            <WorkspaceLink address={view(firstDocument)} current={firstDocument === file} onNavigate={onNavigate}>
              {firstDocument === generatedFlowsPath ? "Flows" : "System"}
            </WorkspaceLink>
          )}
          {generalDocs.map((item) => (
            <WorkspaceLink key={item} address={view(item)} current={item === file} onNavigate={onNavigate}>
              {documentTitle(item)}
            </WorkspaceLink>
          ))}
          {serviceEntries.length === 0 ? null : (
            <div className="doc-service-nav">
              <h2>Services</h2>
              <div className="doc-service-links">
                {serviceEntries.map((entry) => (
                  <WorkspaceLink key={entry.key} address={view(entry.file)} current={entry.file === file} onNavigate={onNavigate}>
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
                  <WorkspaceLink key={entry.key} address={view(entry.file)} current={entry.file === file} onNavigate={onNavigate}>
                    {entry.title}
                  </WorkspaceLink>
                ))}
              </div>
            </div>
          )}
        </div>
        {outlineHeadings.length > 0 ? (
          <div className="doc-outline">
            <h2>{repositoryPath === undefined ? "In this document" : `In ${repositoryPath.split("/").at(-1)}`}</h2>
            {!filterableOutline ? null : (
              <TextInput type="search" aria-label="Filter section headings" placeholder="Find a section…" value={outlineQuery}
                onChange={(event) => setOutlineFilter({ file, query: event.currentTarget.value })}
                onKeyDown={(event) => {
                  if (event.key === "Escape" && outlineQuery !== "") {
                    event.preventDefault();
                    setOutlineFilter({ file, query: "" });
                  }
                }} />
            )}
            {matchingHeadings.length > 0 ? null : <p className="highbay-muted">No matching sections.</p>}
            {matchingHeadings.length === 0 ? null : (
              <div className="doc-outline-picker">
                <Select aria-label="In this document" value={matchingHeadings.some(({ id }) => id === section) ? section ?? "" : ""}
                  options={[
                    { value: "", label: "Jump to a section", disabled: true },
                    ...matchingHeadings.map(({ id, label, level, parentLabel }) => ({
                      value: id,
                      label: level >= 3 && parentLabel !== undefined && (labelCounts.get(label) ?? 0) > 1
                        ? `${parentLabel} · ${label}`
                        : label,
                    })),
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
              {matchingHeadings.map((heading) => {
                const duplicateSub = heading.level >= 3 && heading.parentLabel !== undefined &&
                  (labelCounts.get(heading.label) ?? 0) > 1;
                const displayLabel = outlineQuery.trim() !== "" && duplicateSub
                  ? `${heading.parentLabel} · ${heading.label}`
                  : heading.label;
                return (
                  <div key={heading.id} className="doc-outline-item" data-level={heading.level <= 2 ? "top" : heading.level === 3 ? "sub" : "detail"}>
                    <WorkspaceLink address={view(file, heading.id, position.format)}
                      current={heading.id === section}
                      title={heading.parentLabel === undefined ? heading.label : `${heading.parentLabel} · ${heading.label}`}
                      onNavigate={onNavigate}>{displayLabel}</WorkspaceLink>
                  </div>
                );
              })}
            </div>
          </div>
        ) : null}
        {repositoryFolders.size > 0 ? (
          <section className="doc-desktop-nav" aria-label="Repository docs">
            <h2>Repository docs</h2>
            {Array.from(repositoryFolders, ([folder, entries]) => (
              <div className="doc-service-nav" key={folder}>
                <h3 className="doc-repository-folder">{folder === "." ? "Project folder" : folder}</h3>
                <div className="doc-service-links">
                  {entries.map((item) => (
                    <WorkspaceLink key={item.path} title={item.path} address={view(item.path)} current={item.path === file} onNavigate={onNavigate}>
                      {item.name}
                    </WorkspaceLink>
                  ))}
                </div>
              </div>
            ))}
          </section>
        ) : null}
        {repositoryDocs?.state === "unavailable" ? (
          <p role="status">Repository docs could not be listed. <Button variant="ghost" onClick={onRefresh}>Try again</Button></p>
        ) : null}
          </nav>
        }
        secondary={
          <article className="doc-paper" aria-label="Selected design document" ref={article} data-document-reading-file={file}>
        <div className="doc-filebar">
          <div className="doc-filebar-info" data-repository={repositoryPath === undefined ? undefined : true}>
            {file === undefined ? null : (
              <>
                <code>{repositoryPath ?? file.slice(file.lastIndexOf("/") + 1)}</code>
                {editor?.actions(file)}
              </>
            )}
            {generatedFlows || repositoryPath !== undefined || !agreed || editing === undefined || active !== undefined ? null : (
              <Button variant="ghost" disabled={editing.disabled} onClick={() => setEditingAgreement(!editingAgreement)}>
                {editingAgreement ? "Read agreed design" : "Edit document"}
              </Button>
            )}
          </div>
          <nav className="doc-mode" aria-label="Document format">
            <WorkspaceLink address={view(file, position.section)} current={position.format === undefined}
              onNavigate={onNavigate}>Document</WorkspaceLink>
            {firstDocument === undefined && repositoryPath === undefined ? null : (
              <WorkspaceLink address={view(file, position.section, "markdown")} current={position.format === "markdown"}
                onNavigate={onNavigate}>Markdown</WorkspaceLink>
            )}
          </nav>
        </div>
        {file === undefined ? null : editor?.feedback(file, jumpToEdit)}
        {text !== undefined && position.section !== undefined && sourceHeading === undefined ? (
          <p role="status" tabIndex={-1} ref={missingSection}>The linked section is missing from this document.</p>
        ) : null}
        {text === undefined && repositoryPath !== undefined ? (
          referenceFailure === undefined ? <p role="status">Reading repository document…</p> :
            referenceFailure.status === 409 ? (
              <p role="status">
                {savedReference ? "This design now uses a different version of the repository." : "The committed design changed."}{" "}
                {savedReference && snapshot.repository_document_commit !== undefined &&
                  snapshot.repository_document_commit !== repositoryCommit
                  ? <WorkspaceLink address={address({ ...position, repositoryCommit: snapshot.repository_document_commit })}
                    onNavigate={onNavigate}>Reopen document</WorkspaceLink>
                  : <Button variant="ghost" onClick={onRefresh}>Refresh design</Button>}
              </p>
            ) :
              <p role="status">{"message" in referenceFailure && (referenceFailure.status === 404 || referenceFailure.status === 422)
                ? referenceFailure.message : "The repository document could not be opened."}
                {referenceFailure.status === 422 || referenceFailure.status === 404 ? null :
                  <Button variant="ghost" onClick={() => { setRepositoryRead(undefined); setReadAttempt(readAttempt + 1); }}>Try again</Button>}
              </p>
        ) : null}
        {text === undefined && repositoryPath === undefined && repositoryDocs?.state !== "unavailable" ? (
          <p>{position.file !== undefined ? "This file is unavailable in the selected design." :
            referencePaths.length > 0 ? "Choose a repository document." : "There's no design document here yet. The Architect writes one when a service changes."}</p>
        ) : null}
        {text === undefined || position.format === undefined ? rendered : editor === undefined || editable === undefined ? (
          <pre className="doc-markdown-source" tabIndex={0}><code>{sourceText(text, 0)}</code></pre>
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
        }
      />
    </div>
  );
}

// multiParticipantSequenceViews inspects evaluated Model dynamic views and
// returns the set of view keys that span multiple services or multiple actors.
// Single-service linear flows render as numbered steps without redundant boxes.
export function multiParticipantSequenceViews(modelJSON: string | undefined): ReadonlySet<string> {
  const multi = new Set<string>();
  if (typeof modelJSON !== "string" || modelJSON.trim() === "") return multi;
  let parsed: unknown;
  try {
    parsed = JSON.parse(modelJSON);
  } catch {
    return multi;
  }
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) return multi;
  const personIDs = new Set<string>();
  const model = "model" in parsed ? parsed.model : undefined;
  if (typeof model === "object" && model !== null && !Array.isArray(model)) {
    const people = "people" in model ? model.people : undefined;
    if (Array.isArray(people)) {
      for (const person of people) {
        if (typeof person !== "object" || person === null || Array.isArray(person)) continue;
        const id = "id" in person ? person.id : undefined;
        if (typeof id === "string") personIDs.add(id);
      }
    }
  }
  const views = "views" in parsed ? parsed.views : undefined;
  if (typeof views !== "object" || views === null || Array.isArray(views)) return multi;
  const dynamicViews = "dynamicViews" in views ? views.dynamicViews : undefined;
  if (!Array.isArray(dynamicViews)) return multi;
  for (const view of dynamicViews) {
    if (typeof view !== "object" || view === null || Array.isArray(view)) continue;
    const key = "key" in view ? view.key : undefined;
    const elements = "elements" in view ? view.elements : undefined;
    if (typeof key !== "string" || !Array.isArray(elements)) continue;
    const actors = new Set<string>();
    const services = new Set<string>();
    for (const ref of elements) {
      if (typeof ref !== "object" || ref === null || Array.isArray(ref)) continue;
      const id = "id" in ref ? ref.id : undefined;
      if (typeof id !== "string") continue;
      if (personIDs.has(id)) actors.add(id);
      else services.add(id);
    }
    if (services.size >= 2 || actors.size >= 2) {
      multi.add(key);
    }
  }
  return multi;
}

// flowDocumentMarkdown uses the same evaluated steps and view keys as Walk.
// The virtual document can be read as Markdown without writing project files.
export function flowDocumentMarkdown(flows: readonly StudioFlow[], modelJSON = ""): string {
  const multiViews = multiParticipantSequenceViews(modelJSON);
  const oneLine = (words: string) => words.replace(/\s+/g, " ").trim();
  const picture = (title: string, viewKey?: string) => viewKey === undefined || !multiViews.has(viewKey) ? [] : [
    `![${oneLine(title).replaceAll("[", "\\[").replaceAll("]", "\\]")}](diagrams/${viewKey}.svg)`,
  ];
  const distinctStories = new Set(flows.map((flow) => oneLine(flow.story)));
  const groupByStory = distinctStories.size > 1;
  const flowHeading = groupByStory ? "### " : "## ";
  const subHeading = groupByStory ? "#### " : "### ";
  const renderFlow = (flow: StudioFlow): string[] => {
    const steps = new Map(flow.steps.map((step) => [step.key, step]));
    const shownSteps = (keys: readonly string[]) => keys.flatMap((key, index) => {
      const step = steps.get(key);
      return step === undefined ? [] : [
        `${index + 1}. ${oneLine(step.summary)}${step.sees === undefined ? "" : ` · ${oneLine(step.sees)}`}`,
      ];
    }).join("\n");
    return [
      flowHeading + oneLine(flow.title),
      flow.description ?? "",
      ...picture(flow.title, flow.diagram_view_key),
      shownSteps(flow.steps.filter((step) => step.branch_label === undefined).map((step) => step.key)),
      ...flow.branches.flatMap((branch) => {
        const label = oneLine(formatBranchLabel(branch.label));
        return [
          subHeading + label,
          ...picture(label, branch.diagram_view_key),
          shownSteps(branch.step_keys),
        ];
      }),
      ...flow.examples.flatMap((example) => [
        subHeading + oneLine(example.title),
        oneLine(example.input),
        "**Expected outcome** " + oneLine(example.expect),
      ]),
    ];
  };
  let sections: string[];
  if (groupByStory) {
    const byStory = new Map<string, StudioFlow[]>();
    const order: string[] = [];
    for (const flow of flows) {
      const story = oneLine(flow.story);
      let list = byStory.get(story);
      if (list === undefined) {
        list = [];
        byStory.set(story, list);
        order.push(story);
      }
      list.push(flow);
    }
    sections = order.flatMap((story) => [
      "## " + story,
      ...(byStory.get(story) ?? []).flatMap(renderFlow),
    ]);
  } else {
    sections = flows.flatMap(renderFlow);
  }
  return ["# Flows", "<!-- highbay:generated flows -->", ...sections.filter(Boolean), "<!-- /highbay:generated -->"].join("\n\n") + "\n";
}

// selectedParagraph identifies the authored paragraph containing a selection boundary.
function selectedParagraph(node: Node): HTMLElement | null {
  const element = node instanceof Element ? node : node.parentElement;
  return element?.closest<HTMLElement>("[data-document-paragraph]") ?? null;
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

function sectionID(section: string): string {
  return "design-section-" + section;
}

function documentTitle(file: string): string {
  const title = (file.split("/").at(-1) ?? file).replace(/\.md$/, "").replaceAll("-", " ");
  return title.charAt(0).toUpperCase() + title.slice(1);
}
