// DesignDocument reads files from the evaluated design in view.
import React, { useEffect, useMemo, useRef, useState } from "react";
import { documentLines, documentParts, firstChangedCharacter, generatedParts, relativeDocumentPath } from "../../domain/document-text";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import { Button, Icon, Textarea, WorkspaceLink, renderMessageMarkdown } from "../../ui";
import type { StudioSnapshot } from "../../types";
import { DesignParagraph } from "./design-paragraph";

type DocumentPosition = Extract<DesignPosition, { kind: "document" }>;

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

// DesignDocument opens a section of the saved Markdown or reads its exact source.
export function DesignDocument({ snapshot, position, address, onNavigate, editing, onAsk }: {
  snapshot: StudioSnapshot;
  position: DocumentPosition;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  editing?: DocumentEditing;
  onAsk?: (file: string, passage: string) => void;
}) {
  const [activeParagraph, setActiveParagraph] = useState<ActiveParagraph>();
  const [editingAgreement, setEditingAgreement] = useState(false);
  const [passage, setPassage] = useState<{ key: string; words: string }>();
  const article = useRef<HTMLElement | null>(null);
  const docs = snapshot.design_docs;
  const goSource = position.format === "go";
  const sources = Object.keys(docs.source_files);
  const firstDocument = docs.has_modular_index ? "docs/design/index.md" : docs.files[0];
  const file = position.file ?? (goSource ? sources[0] : firstDocument);
  const evaluated = file === undefined ? undefined : (goSource ? docs.source_files[file] : docs.markdown_files[file]);
  const agreed = snapshot.subject_kind === "confirmed";
  const editor = goSource || agreed && !editingAgreement ? undefined : editing;
  const editable = file === undefined || evaluated === undefined ? undefined : editor?.read(file, evaluated);
  const text = editable?.markdown ?? evaluated;
  const active = editor !== undefined && position.format === undefined && activeParagraph?.file === file ? activeParagraph : undefined;
  const display = active?.source ?? text;
  const pending = file !== undefined && editor?.pending(file) === true;
  const changedAt = evaluated === undefined || text === undefined || evaluated === text ? undefined : firstChangedCharacter(evaluated, text);
  const checkedGenerated = evaluated === undefined || display === evaluated ? [] : generatedParts(evaluated);
  let generatedIndex = 0;
  const jumpToEdit = changedAt === undefined ? undefined : () => {
    const targets = Array.from(article.current?.querySelectorAll<HTMLElement>("[data-document-offset]") ?? []);
    const target = targets.filter((item) => Number(item.dataset.documentOffset) <= changedAt).at(-1) ?? targets[0];
    target?.focus();
    target?.scrollIntoView({ block: "center" });
  };
  const headings: { id: string; label: string }[] = [];
  const view = (file?: string, section?: string, format?: DocumentPosition["format"]): WorkspaceAddress =>
    address({ kind: "document", file, section, format });
  const link = (label: string, destination: string, key: string) => {
    const target = file === undefined ? undefined : documentLink(file, destination, docs.markdown_files, docs.source_files);
    return target === undefined ? undefined : <WorkspaceLink key={key} address={view(target.file, target.section, target.source ? "go" : undefined)}
      onNavigate={onNavigate}>{label}</WorkspaceLink>;
  };
  const referenceFile = active?.file;
  const references = useMemo(() => referenceFile === undefined ? [] : documentReferences(snapshot, referenceFile), [snapshot, referenceFile]);
  const paragraphEditor = (key?: string) => active === undefined || editor === undefined ? null : (
    <React.Fragment key={key}>
      {pending ? <small className="document-pending" role="status">Pending update</small> : null}
      <DesignParagraph words={active.words} label={active.kind === "section" ? "New section" : undefined}
        references={references} preview={renderMessageMarkdown(active.words, { link })}
        disabled={editor.disabled} onChange={(words) => {
          setActiveParagraph({ ...active, words });
          if (active.kind === "section") {
            const title = words.trim().replace(/^#{1,4}\s*/, "");
            if (title === "") return;
            const gap = active.source.endsWith("\n\n") ? "" : active.source.endsWith("\n") ? "\n" : "\n\n";
            const section = /^#{1,4}\s/.test(words.trimStart()) ? words : "## " + words;
            active.write(active.source + gap + section + "\n");
          } else active.write(active.source.slice(0, active.start) + words + active.source.slice(active.end));
        }}
        onDone={() => { active.finish(); setActiveParagraph(undefined); }} />
    </React.Fragment>
  );
  const rendered = display !== undefined && position.format === undefined ? documentParts(display).map((part) => {
    const authored = part.kind === "authored";
    const checked = authored ? undefined : checkedGenerated[generatedIndex++];
    const content = authored ? display.slice(part.start, part.end) : checked === undefined || evaluated === undefined ?
      display.slice(part.contentStart, part.contentEnd) : evaluated.slice(checked.contentStart, checked.contentEnd);
    const lines = authored && editor !== undefined ? documentLines(content) : [];
    return <React.Fragment key={part.start}>{renderMessageMarkdown(content, {
      heading: (label, level, key, content) => {
        const base = headingID(label);
        let id = base;
        for (let suffix = 1; headings.some((heading) => heading.id === id); suffix++) id = `${base}-${suffix}`;
        headings.push({ id, label });
        return React.createElement(`h${Math.min(level + 1, 6)}`, { id: sectionID(id), key, tabIndex: -1 }, content);
      },
      link,
      paragraph: !authored || (editor === undefined && onAsk === undefined) || file === undefined ? undefined : (firstLine, pastLastLine, key, body) => {
        const paragraph = `${part.start}-${firstLine}`;
        const canEdit = editor !== undefined && !editor.disabled;
        const start = editor === undefined ? undefined : part.start + lines[firstLine].start;
        const end = editor === undefined ? undefined : part.start + lines[pastLastLine - 1].end;
        if (active?.kind === "paragraph" && active.start === start) return paragraphEditor(key);
        return <div className="document-paragraph" key={key}>
          <p data-document-paragraph={paragraph} data-document-offset={start} tabIndex={start === undefined ? undefined : -1}>{body}</p>
          {canEdit && editable !== undefined && start !== undefined && end !== undefined ? (
            <Button variant="ghost" aria-label="Edit paragraph"
              onClick={() => setActiveParagraph({ kind: "paragraph", file, start, end, source: display,
                words: display.slice(start, end), write: editable.write, finish: editable.finish })}><Icon name="edit" /></Button>
          ) : null}
          {pending && active === undefined && start !== undefined && end !== undefined && changedAt !== undefined &&
            changedAt >= start && changedAt <= end ? <small className="document-pending" role="status">Pending update</small> : null}
          {passage?.key !== paragraph || onAsk === undefined ? null : (
            <div className="document-question">
              <Button variant="secondary" onPointerDown={(event) => event.preventDefault()}
                onClick={() => onAsk(file, passage.words)}>Ask Architect</Button>
            </div>
          )}
        </div>;
      },
    })}</React.Fragment>;
  }) : undefined;
  const servicePaths = new Set(Object.values(docs.service_docs));
  const remaining = docs.files.filter((item) => item !== firstDocument && !servicePaths.has(item));

  useEffect(() => {
    if (position.section === undefined || position.format !== undefined) return;
    const heading = document.getElementById(sectionID(position.section));
    heading?.focus();
    heading?.scrollIntoView({ block: "start" });
  }, [file, position.section, position.format, evaluated]);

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
    <article className="inspect-record" aria-label="Selected design document" ref={article}>
      <div className="workspace-actions">
        <nav className="walk-paths" aria-label="Document format">
          <WorkspaceLink address={view(goSource ? undefined : file, position.section)} current={position.format === undefined}
            onNavigate={onNavigate}>Document</WorkspaceLink>
          {firstDocument === undefined ? null : (
            <WorkspaceLink address={view(goSource ? undefined : file, position.section, "markdown")} current={position.format === "markdown"}
              onNavigate={onNavigate}>Markdown</WorkspaceLink>
          )}
          {sources.length === 0 ? null : (
            <WorkspaceLink address={view(goSource ? file : undefined, undefined, "go")} current={goSource} onNavigate={onNavigate}>Goa source</WorkspaceLink>
          )}
        </nav>
        {goSource || !agreed || editing === undefined || active !== undefined ? null : (
          <Button variant="ghost" disabled={editing.disabled} onClick={() => setEditingAgreement(!editingAgreement)}>
            {editingAgreement ? "Read agreed design" : "Edit document"}
          </Button>
        )}
      </div>
      {file === undefined ? null : <div className="document-file">
        <code>{goSource ? file : file.slice(file.lastIndexOf("/") + 1)}</code>{editor?.actions(file)}
      </div>}
      {file === undefined ? null : editor?.feedback(file, jumpToEdit)}
      {text === undefined ? <p>{position.file === undefined ? "There is no design document in this evaluation." : "This file is unavailable in the selected design."}</p> : null}
      {text === undefined || position.format === undefined ? rendered : editor === undefined || editable === undefined ? (
        <pre tabIndex={0}><code>{text}</code></pre>
      ) : (
        <div className="document-source">
          {documentParts(text).map((part, index) => {
            const checked = part.kind === "authored" ? undefined : checkedGenerated[generatedIndex++];
            const content = checked === undefined || evaluated === undefined ? text.slice(part.start, part.end) :
              evaluated.slice(checked.start, checked.end);
            return part.kind === "generated" ? <pre key={index} tabIndex={0} data-document-offset={part.start}><code>{content}</code></pre> : (
              <React.Fragment key={index}>
                {pending && changedAt !== undefined && changedAt >= part.start && changedAt <= part.end ?
                  <small className="document-pending" role="status">Pending update</small> : null}
                <Textarea aria-label="Authored Markdown" data-document-offset={part.start} value={content} readOnly={editor.disabled}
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
      {active?.kind === "section" ? paragraphEditor() :
        file === undefined || text === undefined || position.format !== undefined || editor === undefined || editor.disabled ||
        editable === undefined || active !== undefined ? null : (
          <Button variant="ghost" onClick={() => setActiveParagraph({
            kind: "section", file, start: text.length, end: text.length, source: text, words: "## ", write: editable.write, finish: editable.finish,
          })}>Add section</Button>
        )}
    </article>
  </div>;
}

/** documentReferences offers links only to files and headings in this evaluated design. */
function documentReferences(snapshot: StudioSnapshot, from: string) {
  const docs = snapshot.design_docs;
  const references: { title: string; destination: string }[] = [];
  const add = (title: string, file: string, section?: string) => {
    if (file === from && section === undefined) return;
    const href = file === from ? "" : relativeDocumentPath(from, file);
    const destination = section === undefined ? href : href + "#" + section;
    if (!references.some((item) => item.destination === destination)) references.push({ title, destination });
  };
  const headings = (file: string) => {
    const names = new Set<string>();
    renderMessageMarkdown(docs.markdown_files[file], { heading: (title) => {
      names.add(headingID(title));
      return null;
    } });
    return names;
  };
  for (const service of snapshot.service_contracts) {
    const file = docs.service_docs[service.service_key];
    if (file === undefined || !Object.hasOwn(docs.markdown_files, file)) continue;
    add(service.title, file);
    const anchors = headings(file);
    for (const method of service.methods) {
      const section = [method.name, method.doc_symbol.split(".").at(-1) ?? method.name]
        .map(headingID).find((candidate) => anchors.has(candidate));
      if (section !== undefined) add(service.title + " · " + method.name, file, section);
    }
  }
  const flows = "docs/design/flows.md";
  const flowSections = Object.hasOwn(docs.markdown_files, flows) ? headings(flows) : new Set<string>();
  for (const flow of snapshot.flows) {
    const path = "docs/design/flows/" + flow.key + ".md";
    if (Object.hasOwn(docs.markdown_files, path)) add(flow.title, path);
    else {
      const section = [flow.title, flow.key].map(headingID).find((candidate) => flowSections.has(candidate));
      if (section !== undefined) add(flow.title, flows, section);
    }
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
