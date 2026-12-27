// SourceView reads the saved text immediately and links it only to a source
// index that identifies those same bytes.
import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { tabHasContent } from "../../domain/design-path";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import type { Transport } from "../../transport";
import type { GoSourceLocation, StudioSnapshot, StudioSourceIndex, StudioSourceSelection } from "../../types";
import { Button, ModalDialog, Select, SplitPane, TextInput, WorkspaceLink, tokenizeSource } from "../../ui";

type Position = Extract<DesignPosition, { kind: "source" }>;
type Target = StudioSourceSelection["target"];
type IndexRead = { key: string; index: StudioSourceIndex } | { key: string; status: number };
type LocatedName = { name: string; definition: GoSourceLocation };

interface SourceViewProps {
  snapshot: StudioSnapshot;
  position: Position;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  request: Transport;
  onRefresh: () => void;
}

const pageSize = 40;

export function SourceView({ snapshot, position, address, onNavigate, request, onRefresh }: SourceViewProps) {
  const [read, setRead] = useState<IndexRead>();
  const [attempt, setAttempt] = useState(0);
  const [search, setSearch] = useState<{ query: string; page: number }>();
  const [outlineOpen, setOutlineOpen] = useState(false);
  const [jumpTick, setJumpTick] = useState(0);
  const code = useRef<HTMLPreElement>(null);
  const refresh = useRef(onRefresh);
  refresh.current = onRefresh;
  const searchField = useRef<HTMLInputElement>(null);
  const searchButton = useRef<HTMLButtonElement>(null);
  const searchOpener = useRef<HTMLElement | null>(null);
  const lastJump = useRef<string | undefined>(undefined);
  const files = snapshot.design_docs.source_files;
  const fileNames = useMemo(() => Object.keys(files).filter((file) => file.endsWith(".go")).sort(), [files]);
  const head = snapshot.subject_kind === "repository_head" ? snapshot.head_commit : undefined;
  const change = snapshot.subject_kind === "repository_head" ? undefined : snapshot.change_id;
  const revision = snapshot.request_revision;
  const target = useMemo<Target | undefined>(() => {
    if (head !== undefined) return { type: "head_commit", value: head };
    if (change !== undefined && revision !== undefined) {
      return { type: "revision", value: { change_id: change, request_revision: revision } };
    }
  }, [head, change, revision]);
  const hasSource = tabHasContent(snapshot, "source");
  const key = JSON.stringify(target);
  const activeRead = read?.key === key ? read : undefined;
  const index = activeRead !== undefined && "index" in activeRead ? activeRead.index : undefined;
  const failure = activeRead !== undefined && "status" in activeRead ? activeRead.status : undefined;
  const declaration = position.declaration;
  const resolved = declaration === undefined || index === undefined ? undefined : findDeclaration(index, declaration);
  const waitingForDefaultFile = declaration === undefined && position.file === undefined && activeRead === undefined && target !== undefined;
  const fallbackFile = waitingForDefaultFile ? undefined : defaultSourceFile(index, fileNames);
  const file = resolved?.file ?? position.file ?? fallbackFile;
  const text = file !== undefined && fileNames.includes(file) ? files[file] : undefined;
  const line = resolved?.line ?? position.line;
  const column = resolved?.column ?? position.column;
  const tokens = useMemo(() => text === undefined ? [] : tokenizeSource(text), [text]);
  const outline = useMemo(() => sourceOutline(index, file), [index, file]);
  const references = useMemo(() => {
    const locations = new Map<string, GoSourceLocation>();
    for (const link of index?.references ?? []) {
      if (link.use.file === file) locations.set(`${link.use.line}:${link.use.column}`, link.definition);
    }
    return locations;
  }, [index, file]);

  useEffect(() => {
    if (!hasSource || target === undefined) return;
    const controller = new AbortController();
    void request("get_studio_source_index", { target }, controller.signal).then((result) => {
      if (controller.signal.aborted) return;
      if (result.ok && sameSourceTarget(result.result.target, target)) {
        setRead({ key, index: result.result });
      } else {
        setRead({ key, status: result.ok ? 409 : result.status });
        if (result.ok || result.status === 409) refresh.current();
      }
    });
    return () => controller.abort();
  }, [attempt, hasSource, key, request, target]);

  const openSearch = useCallback((query = "") => {
    const active = document.activeElement;
    searchOpener.current = active instanceof HTMLElement && active.closest(".goa-source") !== null ? active : searchButton.current;
    setSearch({ query, page: 0 });
  }, []);

  useEffect(() => {
    if (!hasSource) return;
    const searchShortcut = (event: KeyboardEvent) => {
      if (event.defaultPrevented || (!event.metaKey && !event.ctrlKey) || event.altKey || event.shiftKey) return;
      if (event.key.toLowerCase() !== "k") return;
      if (event.target instanceof HTMLElement && event.target.closest(".xterm, input, textarea, [contenteditable]") !== null) return;
      if (document.querySelector("dialog[open]") !== null) return;
      event.preventDefault();
      openSearch();
    };
    window.addEventListener("keydown", searchShortcut);
    return () => window.removeEventListener("keydown", searchShortcut);
  }, [hasSource, openSearch]);

  const searching = search !== undefined;
  useEffect(() => {
    if (searching) searchField.current?.focus();
  }, [searching]);

  useEffect(() => {
    if (line === undefined || file === undefined) {
      lastJump.current = undefined;
      if (code.current !== null) code.current.scrollTop = 0;
      return;
    }
    if (searching || outlineOpen) return;
    const marker = `${file}:${line}:${column ?? ""}`;
    const focus = code.current?.querySelector<HTMLElement>(`[data-line="${line}"]`);
    if (focus === undefined || focus === null || lastJump.current === marker) return;
    // The native dialog restores its previous focus as it closes. Focus
    // the source after that restoration so search and outline jumps win,
    // without stealing a deliberate focus move outside the source viewer.
    const frame = requestAnimationFrame(() => {
      lastJump.current = marker;
      const active = document.activeElement;
      const userEditingElsewhere = active instanceof HTMLElement &&
        active.closest(".goa-source") === null &&
        active.closest(".ui-dock, dialog[open], input, textarea, [contenteditable='true']") !== null;
      if (!userEditingElsewhere) {
        focus.focus({ preventScroll: true });
      }
      const token = focus.querySelector<HTMLElement>('[data-selected-token="true"]');
      scrollSourceLineIntoUpperView(code.current, focus, token);
    });
    return () => cancelAnimationFrame(frame);
  }, [file, line, column, text, searching, outlineOpen, jumpTick]);

  const jump = ({ file, line, column }: GoSourceLocation): WorkspaceAddress =>
    address({ kind: "source", file, line, column });

  function openLocation(next: WorkspaceAddress) {
    lastJump.current = undefined;
    setJumpTick((value) => value + 1);
    setSearch(undefined);
    setOutlineOpen(false);
    onNavigate(next);
  }

  // Search scans the source the viewer already holds. It never requires an
  // index, so incomplete Go and indirect Goa declarations remain findable.
  const term = search?.query.trim().toLowerCase() ?? "";
  const matches = useMemo(() => term === "" ? [] : findSource(files, fileNames, term), [files, fileNames, term]);
  const page = search?.page ?? 0;
  const shown = matches.slice(page * pageSize, (page + 1) * pageSize);
  const resultCount = matches.length === 0 ? "No matching file or line." :
    matches.length === 1 ? "1 match" :
    matches.length <= pageSize ? `${matches.length} matches` :
    `${page * pageSize + 1}–${page * pageSize + shown.length} of ${matches.length} matches`;
  const searchTitle = "Find in Goa source";

  if (!hasSource) {
    return <section className="goa-source-empty" aria-label="Goa source">
      <p>This design has no saved Goa source.</p>
      <WorkspaceLink address={address({ kind: "contracts" })}
        onNavigate={onNavigate}>Open Contracts</WorkspaceLink>
    </section>;
  }

  const codePane = waitingForDefaultFile ? (
    <p className="goa-source-note" role="status">Loading Goa source…</p>
  ) : file === undefined ? null : text === undefined ? (
    <p className="goa-source-note" role="status">This file is unavailable in the selected design. Choose a file from the list.</p>
  ) : (
    <pre className="goa-source-code" ref={code} aria-label={file} tabIndex={0}><code>
      {tokens.map((row, index) => (
        <span className="goa-source-line" key={index + 1} data-line={index + 1} tabIndex={-1}
          data-selected={line === index + 1 || undefined}
          data-jump-highlight={line === index + 1 || undefined}>
          {row.map((token) => {
            const location = token.kind === "identifier" ? references.get(`${index + 1}:${token.column}`) : undefined;
            return (
              <span key={token.column} data-token={token.kind}
                data-selected-token={line === index + 1 && column === token.column || undefined}>
                {location === undefined ? token.text : (
                  <WorkspaceLink address={jump(location)} onNavigate={openLocation}
                    title={`Go to definition in ${location.file}, line ${location.line}`}>{token.text}</WorkspaceLink>
                )}
              </span>
            );
          })}
        </span>
      ))}
    </code></pre>
  );

  return (
    <section className="goa-source" aria-label="Goa source" data-source-ready={activeRead !== undefined || target === undefined ? "true" : undefined}>
      <header className="goa-source-toolbar">
        {file === undefined ? null : <code className="goa-source-active-path">{file}</code>}
        <div className="goa-source-file-picker">
          <Select aria-label="Goa source file" value={text === undefined ? "" : file ?? ""}
            options={[
              ...(text === undefined ? [{ value: "", label: "Choose a file", disabled: true }] : []),
              ...fileNames.map((name) => ({ value: name, label: name })),
            ]}
            onValueChange={(name) => onNavigate(address({ kind: "source", file: name }))} />
        </div>
        <div className="goa-source-actions">
          {outline.length === 0 ? null : (
            <div className="goa-source-outline-action">
              <Button variant="secondary" onClick={() => setOutlineOpen(true)}>Outline</Button>
            </div>
          )}
          <Button ref={searchButton} variant="secondary" aria-keyshortcuts="Control+K Meta+K"
            onClick={() => openSearch()}>
            Find in source <kbd>{navigator.platform.startsWith("Mac") ? "⌘ K" : "Ctrl K"}</kbd>
          </Button>
        </div>
      </header>
      {failure === undefined ? null : (
        <div className="goa-source-note" role="status">
          <p>{failure === 409 ? "The design changed while opening its links." : "Source links could not load."}</p>
          <Button variant="ghost" onClick={() => {
            if (failure === 409) onRefresh();
            setRead(undefined);
            setAttempt((value) => value + 1);
          }}>{failure === 409 ? "Refresh design" : "Retry links"}</Button>
        </div>
      )}
      {declaration !== undefined && activeRead === undefined && target !== undefined ? (
        <p className="goa-source-note" role="status">Finding the declaration…</p>
      ) : null}
      {declaration === undefined || resolved !== undefined || (index === undefined && failure === undefined && target !== undefined) ? null : (
        <div className="goa-source-note">
          <p>A source line for <code>{declaration.method ?? declaration.service}</code> could not be resolved.</p>
          <Button variant="ghost" onClick={() => openSearch(declaration.method ?? declaration.service)}>
            Find declaration
          </Button>
        </div>
      )}
      {line === undefined || text === undefined || line <= tokens.length ? null : (
        <p className="goa-source-note" role="status">That line is unavailable in this version.</p>
      )}
      <div className="goa-source-workbench" data-outline={outline.length > 0 || undefined}>
        <SplitPane
          storageKey="highbay:source-split"
          layout="workbench"
          defaultRatio={0.24}
          minRatio={0.16}
          maxRatio={0.42}
          label="Resize source files and code panes"
          primary={
            <aside className="goa-source-rail" aria-label="Goa source files and outline">
              <nav className="goa-source-files" aria-label="Files">
                <h2>Files</h2>
                <ul className="goa-source-file-list">
                  {fileNames.map((name) => {
                    const slash = name.lastIndexOf("/");
                    const dir = slash === -1 ? "" : name.slice(0, slash + 1);
                    const base = slash === -1 ? name : name.slice(slash + 1);
                    return (
                      <li key={name}>
                        <WorkspaceLink
                          address={address({ kind: "source", file: name })}
                          current={name === file}
                          title={name}
                          onNavigate={openLocation}
                        >
                          {dir === "" ? null : <small className="goa-source-file-dir">{dir}</small>}
                          <code className="goa-source-file-name">{base}</code>
                        </WorkspaceLink>
                      </li>
                    );
                  })}
                </ul>
              </nav>
              {outline.length === 0 ? null : (
                <nav className="goa-source-outline" aria-label="In this file">
                  <h2>In this file</h2>
                  <SourceOutline items={outline} jump={jump} onNavigate={openLocation} />
                </nav>
              )}
            </aside>
          }
          secondary={codePane}
        />
      </div>
      <ModalDialog id="goa-source-outline" title="In this file" open={outlineOpen} onClose={() => setOutlineOpen(false)}>
        {outlineOpen ? <SourceOutline items={outline} jump={jump} onNavigate={openLocation} /> : null}
      </ModalDialog>
      <ModalDialog id="goa-source-search" title={searchTitle} open={search !== undefined} onClose={() => {
        setSearch(undefined);
        requestAnimationFrame(() => {
          const opener = searchOpener.current;
          (opener?.isConnected ? opener : searchButton.current)?.focus({ preventScroll: true });
        });
      }}>
        {search === undefined ? null : (
          <div className="goa-source-search">
            <TextInput ref={searchField} type="search" aria-label={searchTitle} placeholder="File name or code…"
              value={search.query} onChange={(event) => setSearch({ query: event.currentTarget.value, page: 0 })}
              onKeyDown={(event) => {
                if (event.key === "Enter" && shown[0] !== undefined) {
                  event.preventDefault();
                  openLocation(jump(shown[0].definition));
                }
              }} />
            {term === "" ? null : (
              <p className="highbay-muted" role="status">{resultCount}</p>
            )}
            <ol className="goa-source-results">
              {shown.map(({ name, definition }) => (
                <li key={`${definition.file}:${definition.line}`}>
                  <WorkspaceLink address={jump(definition)} onNavigate={openLocation}>
                    <small>{definition.file}{definition.line === 1 && name === definition.file ? "" : `:${definition.line}`}</small>
                    {name === definition.file ? null : <code>{name}</code>}
                  </WorkspaceLink>
                </li>
              ))}
            </ol>
            {matches.length <= pageSize ? null : (
              <div className="goa-source-actions">
                <Button variant="secondary" disabled={page === 0} onClick={() => setSearch({ ...search, page: page - 1 })}>Previous</Button>
                <Button variant="secondary" disabled={(page + 1) * pageSize >= matches.length}
                  onClick={() => setSearch({ ...search, page: page + 1 })}>Next</Button>
              </div>
            )}
          </div>
        )}
      </ModalDialog>
    </section>
  );
}

function SourceOutline({ items, jump, onNavigate }: {
  items: LocatedName[];
  jump: (position: GoSourceLocation) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  return (
    <ul className="goa-source-declarations">
      {items.map(({ name, definition }) => (
        <li key={`${definition.line}:${definition.column}:${name}`}>
          <WorkspaceLink address={jump(definition)} onNavigate={onNavigate} title={name}>
            <code>{name}</code><small>{definition.line}</small>
          </WorkspaceLink>
        </li>
      ))}
    </ul>
  );
}

// defaultSourceFile picks the evaluated file declaring the first service from
// the source index when available, falling back to the first sorted Go file.
export function defaultSourceFile(
  index: StudioSourceIndex | undefined,
  fileNames: readonly string[],
): string | undefined {
  if (index !== undefined) {
    for (const service of index.services) {
      if (fileNames.includes(service.definition.file)) {
        return service.definition.file;
      }
    }
  }
  return fileNames[0];
}

function sourceOutline(index: StudioSourceIndex | undefined, file: string | undefined): LocatedName[] {
  if (index === undefined || file === undefined) return [];
  return [...index.services.flatMap((service) => [service, ...service.methods]), ...index.types, ...index.symbols]
    .filter((item) => item.definition.file === file)
    .sort((a, b) => a.definition.line - b.definition.line || a.definition.column - b.definition.column);
}

function findDeclaration(index: StudioSourceIndex, declaration: NonNullable<Position["declaration"]>) {
  const services = index.services.filter((service) => service.name === declaration.service);
  if (services.length !== 1) return undefined;
  if (declaration.method === undefined) return services[0].definition;
  const methods = services[0].methods.filter((method) => method.name === declaration.method);
  return methods.length === 1 ? methods[0].definition : undefined;
}

function sameSourceTarget(left: Target, right: Target): boolean {
  if (left.type === "head_commit") return right.type === "head_commit" && left.value === right.value;
  return right.type === "revision" && left.value.change_id === right.value.change_id &&
    left.value.request_revision === right.value.request_revision;
}

// scrollSourceLineIntoUpperView positions a searched or jumped source line
// near the upper quarter of the code viewport so its declaration body stays
// visible below instead of sticking at the bottom edge.
export function scrollSourceLineIntoUpperView(
  container: HTMLElement | null,
  line: HTMLElement,
  token?: HTMLElement | null,
) {
  if (container !== null) {
    const containerRect = container.getBoundingClientRect();
    const lineRect = line.getBoundingClientRect();
    const hasScrollableBox = container.scrollHeight > container.clientHeight + 1;
    if (hasScrollableBox && container.clientHeight > 0) {
      const topInset = Math.round(container.clientHeight * 0.22);
      const nextTop = Math.max(0, lineRect.top - containerRect.top + container.scrollTop - topInset);
      const maxTop = Math.max(0, container.scrollHeight - container.clientHeight);
      container.scrollTop = Math.min(nextTop, maxTop);
    }
    const target = token ?? line;
    if (container.scrollWidth > container.clientWidth + 1 && container.clientWidth > 0) {
      const targetRect = target.getBoundingClientRect();
      const leftMargin = 32;
      if (targetRect.left < containerRect.left + leftMargin) {
        container.scrollLeft = Math.max(0, targetRect.left - containerRect.left + container.scrollLeft - leftMargin);
      } else if (targetRect.right > containerRect.right - leftMargin) {
        container.scrollLeft = Math.max(
          0,
          targetRect.left - containerRect.left + container.scrollLeft - Math.round(container.clientWidth * 0.25),
        );
      }
    }
    if (typeof window !== "undefined") {
      const updated = line.getBoundingClientRect();
      const topbarBottom = (document.getElementById("highbay-workspace-top") ?? document.querySelector<HTMLElement>(".workspace-bar"))?.getBoundingClientRect().bottom ?? 52;
      const desiredTop = topbarBottom + Math.round(window.innerHeight * 0.22);
      if (!hasScrollableBox || updated.top < topbarBottom + 16 || updated.bottom > window.innerHeight - 64) {
        window.scrollBy(0, updated.top - desiredTop);
      }
    }
    return;
  }
  (token ?? line).scrollIntoView({ block: "center", inline: "nearest" });
}

function findSource(files: Record<string, string>, names: string[], term: string): LocatedName[] {
  const matchingNames: LocatedName[] = [];
  const matchingLines: LocatedName[] = [];
  for (const file of names) {
    const fileMatches = file.toLowerCase().includes(term);
    if (fileMatches) matchingNames.push({ name: file, definition: { file, line: 1, column: 1 } });
    for (const [index, line] of files[file].split("\n").entries()) {
      if ((index !== 0 || !fileMatches) && line.toLowerCase().includes(term)) {
        matchingLines.push({ name: line.trim(), definition: { file, line: index + 1, column: 1 } });
      }
    }
  }
  return matchingNames.concat(matchingLines);
}
