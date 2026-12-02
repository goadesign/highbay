// design-doc-view.tsx renders the Design Doc view of the Studio: the design
// documents the Architect writes (the index, one specification per service,
// one record per decision) and, read-only, the source files of the design.
// The user picks one; a document is drawn from its Markdown. Where a
// document names a service, a method, an event, a client or a flow of the
// design ("@service:intake"), the name is a button that leads to it in the
// System (C4) or Flows view.

import React, { useId, useMemo } from "react";
import type { StudioDesignDocRefItem, StudioSnapshotResult } from "../types";
import { Badge } from "../components/shadcn";
import { renderMessageMarkdown } from "../components/conversation";
import { MARK_TONES, MARK_WORDS, markOf, removedItems } from "./change-marks";
import { RemovedLine } from "./removed-line";
import { type DocEntry, type StudioPlace, REF_KIND_LABELS, defaultDoc, docEntries, docParts, resolveRef } from "./doc-refs";

// GROUP_TITLES names the parts of the picker, in order.
const GROUP_TITLES: ReadonlyArray<readonly [DocEntry["group"], string]> = [
  ["overview", "Overview"],
  ["services", "Services"],
  ["decisions", "Decisions"],
  ["other", "Other documents"],
  ["source", "Design source (read-only)"],
];

// DesignDocViewProps gives the view the snapshot, the file to show, and what
// to do when the user picks a file or follows a reference.
export interface DesignDocViewProps {
  studio: StudioSnapshotResult;
  // path is the file to show. The first document that can be opened is shown
  // when it names none.
  path: string | undefined;
  // onChoosePath receives the path of the file the user picks.
  onChoosePath: (path: string) => void;
  // onGo receives the place a reference leads to.
  onGo: (place: StudioPlace) => void;
}

// DesignDocView shows one design document or source file.
export function DesignDocView({ studio, path, onChoosePath, onGo }: DesignDocViewProps) {
  const entries = useMemo(() => docEntries(studio), [studio]);
  const pickerId = useId();
  // Until the user picks one, the view opens on the first document the
  // change on screen adds or changes, else on the first document.
  const open =
    entries.find((entry) => entry.path === path && !entry.pending)?.path ??
    entries.find((entry) => {
      const mark = markOf(studio, "doc", entry.path);
      return !entry.pending && (mark === "added" || mark === "changed");
    })?.path ??
    defaultDoc(entries);
  if (open === undefined) {
    return (
      <>
        <p className="studio-empty">
          No design document is written yet. The Architect writes one per service once the services are drafted.
        </p>
        <RemovedLine items={removedItems(studio, ["doc"])} />
      </>
    );
  }
  const docs = studio.design_docs;
  const markdown = docs.markdown_files[open];
  const refs = docs.refs.filter((ref) => ref.file === open);
  // docMark is what the change on screen does to a document, if anything.
  const docMark = (file: string) => {
    const mark = markOf(studio, "doc", file);
    return mark === "removed" ? undefined : mark;
  };
  const openMark = open === undefined ? undefined : docMark(open);
  return (
    <div className="studio-doc-view">
      <div className="studio-doc-bar">
        <label htmlFor={pickerId}>Document</label>
        <select
          id={pickerId}
          className="highbay-input studio-doc-picker"
          value={open}
          onChange={(event) => onChoosePath(event.target.value)}
        >
          {GROUP_TITLES.map(([group, title]) => {
            const listed = entries.filter((entry) => entry.group === group);
            return listed.length === 0 ? null : (
              <optgroup key={group} label={title}>
                {listed.map((entry) => {
                  const mark = docMark(entry.path);
                  return (
                    <option key={entry.path} value={entry.path} disabled={entry.pending}>
                      {(entry.pending ? entry.title + " (being written)" : entry.title) +
                        (mark === undefined ? "" : " · " + MARK_WORDS[mark])}
                    </option>
                  );
                })}
              </optgroup>
            );
          })}
        </select>
        {/* A source file is listed by its path already. */}
        {markdown !== undefined && <code className="studio-doc-path">{open}</code>}
        {openMark !== undefined && (
          <Badge variant={MARK_TONES[openMark]} data-mark="change" title="What this change does to the document.">
            {MARK_WORDS[openMark]}
          </Badge>
        )}
      </div>
      <RemovedLine items={removedItems(studio, ["doc"])} />
      {markdown !== undefined ? (
        <article className="studio-doc-page" data-doc-path={open}>
          {renderMessageMarkdown(markdown, {
            // The pane may carry a title of its own at the second level.
            headingLevel: 3,
            text: (text, key, inCode) => (
              <DocText key={key} text={text} inCode={inCode} refs={refs} studio={studio} onGo={onGo} />
            ),
          })}
        </article>
      ) : (
        // A source file is shown as written. It scrolls, so the keyboard
        // can reach it.
        <pre className="studio-doc-source" data-doc-path={open} tabIndex={0}>
          <code>{docs.source_files[open] ?? ""}</code>
        </pre>
      )}
    </div>
  );
}

// DocText renders a run of a document's text with its references as
// buttons. inCode is true for the text of inline code.
function DocText({
  text,
  inCode,
  refs,
  studio,
  onGo,
}: {
  text: string;
  inCode: boolean;
  refs: readonly StudioDesignDocRefItem[];
  studio: StudioSnapshotResult;
  onGo: (place: StudioPlace) => void;
}) {
  return (
    <>
      {docParts(text, refs, inCode).map((part, index) =>
        typeof part === "string" ? part : <DocRef key={index} reference={part} studio={studio} onGo={onGo} />
      )}
    </>
  );
}

// DocRef renders one reference: a button that leads to what it names; marked
// text when what it names leads nowhere; or marked text flagged as unknown
// when the design has nothing by that name.
function DocRef({
  reference,
  studio,
  onGo,
}: {
  reference: StudioDesignDocRefItem;
  studio: StudioSnapshotResult;
  onGo: (place: StudioPlace) => void;
}) {
  const { label, known, place } = resolveRef(studio, reference);
  const kind = REF_KIND_LABELS[reference.kind];
  if (known && place === undefined) {
    return (
      <span className="studio-doc-ref" data-ref-kind={reference.kind} data-ref-target={reference.target}>
        <span className="studio-doc-ref-kind">{kind}</span> {label}
      </span>
    );
  }
  if (place === undefined) {
    return (
      <span
        className="studio-doc-ref"
        data-ref-kind={reference.kind}
        data-unresolved="true"
        title={"The design has no " + kind.toLowerCase() + " named " + reference.target}
      >
        <span className="studio-doc-ref-kind">{kind}</span> {label}
      </span>
    );
  }
  return (
    <button
      type="button"
      className="studio-doc-ref"
      data-ref-kind={reference.kind}
      data-ref-target={reference.target}
      title={place.view === "flows" ? "Show this flow" : "Show it on the system's diagram"}
      onClick={() => onGo(place)}
    >
      <span className="studio-doc-ref-kind">{kind}</span> {label}
    </button>
  );
}
