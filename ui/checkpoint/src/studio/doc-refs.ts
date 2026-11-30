// doc-refs.ts reads the design documents of a snapshot for the Design Doc
// view: which documents and source files there are to show, where the
// references the server found in a document ("@service:intake",
// "@method:intake.ingest_alert", ...) sit in its text, and what each one
// names in the design. The server parses the references; nothing here
// decides what is one. Nothing here draws.

import type { StudioDesignDocRefItem, StudioSnapshotResult } from "../types";

// DocEntry is one document or source file the view can show.
export interface DocEntry {
  // path is the path of the file in the repository.
  readonly path: string;
  // title is what the picker calls it.
  readonly title: string;
  // group is the part of the picker it belongs to.
  readonly group: "overview" | "services" | "decisions" | "other" | "source";
  // pending is true for the specification of a service that is not written
  // yet: it is listed and cannot be opened.
  readonly pending: boolean;
}

// StudioPlace names a place in the Studio that a reference, or a view, can
// send the user to: a flow in the Flows view, an element or relationship
// selected in the System (C4) view, or a file in the Design Doc view.
export type StudioPlace =
  | { readonly view: "flows"; readonly flowKey: string }
  | { readonly view: "system"; readonly selectedKey: string }
  | { readonly view: "doc"; readonly path: string };

// ResolvedRef is what a reference names: the words that show it, whether
// the design has something by that name (known), and the place it leads to.
// A known reference may lead nowhere: an event no service of the design
// publishes, subscribes to, hands over or runs.
export interface ResolvedRef {
  readonly label: string;
  readonly known: boolean;
  readonly place?: StudioPlace;
}

// DocPart is a run of a document's text: plain text, or a reference.
export type DocPart = string | StudioDesignDocRefItem;

// REF_KIND_LABELS names the kinds of reference in plain words.
export const REF_KIND_LABELS: Readonly<Record<StudioDesignDocRefItem["kind"], string>> = {
  service: "Service",
  method: "Method",
  event: "Event",
  client: "Client",
  flow: "Flow",
};

// INDEX_PATH is the document that introduces the design.
const INDEX_PATH = "docs/design/index.md";

// docEntries lists what the Design Doc view can show, in the order of its
// picker: the index, the specification of each service in the order of the
// design (written or not), the record of each decision, any other document,
// then the source files of the design, which are shown read-only.
export function docEntries(studio: StudioSnapshotResult): DocEntry[] {
  const docs = studio.design_docs;
  const written = new Set(docs.files);
  const entries: DocEntry[] = [];
  const listed = new Set<string>();
  const add = (entry: DocEntry) => {
    entries.push(entry);
    listed.add(entry.path);
  };
  if (written.has(INDEX_PATH)) {
    add({ path: INDEX_PATH, title: "System design", group: "overview", pending: false });
  }
  for (const contract of studio.service_contracts) {
    const path = docs.service_docs[contract.service_key] ?? "docs/design/" + contract.service_key + ".md";
    add({ path, title: contract.title, group: "services", pending: !written.has(path) });
  }
  for (const [key, path] of Object.entries(docs.decision_docs).sort(([a], [b]) => a.localeCompare(b))) {
    if (written.has(path)) {
      const prompt = studio.decisions.find((decision) => decision.key === key)?.prompt;
      add({ path, title: prompt ?? key, group: "decisions", pending: false });
    }
  }
  for (const path of docs.files) {
    if (!listed.has(path)) {
      add({ path, title: path, group: "other", pending: false });
    }
  }
  for (const path of Object.keys(docs.source_files).sort()) {
    add({ path, title: path, group: "source", pending: false });
  }
  return entries;
}

// defaultDoc returns the path of the entry the view opens on: the first one
// that can be opened.
export function defaultDoc(entries: readonly DocEntry[]): string | undefined {
  return entries.find((entry) => !entry.pending)?.path;
}

// refToken returns a reference as it is written in a document.
export function refToken(ref: Pick<StudioDesignDocRefItem, "kind" | "target">): string {
  return "@" + ref.kind + ":" + ref.target;
}

// REF_KINDS are the kinds of reference a document can make.
const REF_KINDS: ReadonlySet<string> = new Set(["service", "method", "event", "client", "flow"]);

// docParts cuts a run of a document's text at the references the server
// found in that document. It reads a reference the way the server's scanner
// does (internal/designeval/designdoc): an "@" that is not escaped by a
// backslash (outside code) and does not follow a letter, a digit or one of
// ".+-/:@" (as in an e-mail address or a path), then a kind, a colon and a
// target made of letters, digits and "._-/", without trailing ".", "-" or
// "/". An "@" inside a bare web address is part of the address. The server
// reads the document as Markdown, so underscores that close emphasis, as in
// _@service:orders_, are not part of the target it lists: outside code, a
// target the server did not list as written is looked up again without its
// trailing underscores. A reference the server did not list for the document stays
// text.
export function docParts(text: string, refs: readonly StudioDesignDocRefItem[], inCode = false): DocPart[] {
  const listed = new Map(refs.map((ref) => [refToken(ref), ref]));
  // Bare web addresses, which the server's Markdown reads as links.
  const addresses = [...text.matchAll(/(?:https?:\/\/|www\.)[^\s<]*/g)].map((match) => [
    match.index,
    match.index + match[0].length,
  ]);
  const parts: DocPart[] = [];
  let plain = 0;
  for (let at = text.indexOf("@"); at !== -1; at = text.indexOf("@", at + 1)) {
    if (addresses.some(([start, end]) => at > start && at < end)) {
      continue;
    }
    if (!inCode && escaped(text, at)) {
      continue;
    }
    if (at > 0 && /[A-Za-z0-9.+\-/:@]/.test(text.charAt(at - 1))) {
      continue;
    }
    const found = /^([a-z]+):([A-Za-z0-9][A-Za-z0-9._\-/]*)/.exec(text.slice(at + 1));
    if (found === null || !REF_KINDS.has(found[1])) {
      continue;
    }
    const target = found[2].replace(/[.\-/]+$/, "");
    const ref =
      listed.get("@" + found[1] + ":" + target) ??
      (inCode ? undefined : listed.get("@" + found[1] + ":" + target.replace(/_+$/, "").replace(/[.\-/]+$/, "")));
    if (ref === undefined) {
      continue;
    }
    if (at > plain) {
      parts.push(text.slice(plain, at));
    }
    parts.push(ref);
    plain = at + 1 + found[1].length + 1 + ref.target.length;
    at = plain - 1;
  }
  if (plain < text.length) {
    parts.push(text.slice(plain));
  }
  return parts;
}

// escaped reports whether the character at the given index follows an odd
// number of backslashes.
function escaped(text: string, at: number): boolean {
  let slashes = 0;
  for (let i = at - 1; i >= 0 && text.charAt(i) === "\\"; i--) {
    slashes++;
  }
  return slashes % 2 === 1;
}

// resolveRef says what a reference names in the design and where it leads,
// by the names the server checks references against
// (internal/designeval/studio_docs.go): a service, a method of a service, a
// client of a service, an event (a topic of an event stream or a job of a
// worker pool), and a flow. A service, a method and a client lead to their
// service on the system's diagram; an event to the first service that
// publishes, subscribes to, hands over or runs it; a flow to the Flows
// view.
export function resolveRef(
  studio: StudioSnapshotResult,
  ref: Pick<StudioDesignDocRefItem, "kind" | "target">
): ResolvedRef {
  const service = (key: string) => studio.service_contracts.find((contract) => contract.service_key === key);
  const at = (key: string): StudioPlace | undefined => {
    const contract = service(key);
    return contract === undefined ? undefined : { view: "system", selectedKey: contract.container_key ?? contract.service_key };
  };
  const known = (label: string, place: StudioPlace | undefined) => ({ label, known: true, place });
  const unknown = { label: ref.target, known: false };
  // owner is the part of a target before its first dot, rest what follows.
  const dot = ref.target.indexOf(".");
  const owner = dot === -1 ? ref.target : ref.target.slice(0, dot);
  const rest = dot === -1 ? "" : ref.target.slice(dot + 1);
  switch (ref.kind) {
    case "service": {
      const contract = service(ref.target);
      return contract === undefined ? unknown : known(contract.title, at(ref.target));
    }
    case "method":
      return service(owner)?.methods.some((method) => method.name === rest) === true ? known(ref.target, at(owner)) : unknown;
    case "client":
      return service(owner)?.clients.some((client) => client.package_name === rest) === true
        ? known(ref.target, at(owner))
        : unknown;
    case "event": {
      const stream = studio.pulse_streams.some((item) => item.key === owner && rest in item.topics);
      const pool = studio.pulse_pools.some((item) => item.key === owner && rest in item.jobs);
      if (!stream && !pool) {
        return unknown;
      }
      const user = studio.service_contracts.find((contract) =>
        stream
          ? [...contract.publishes, ...contract.subscribes].some((use) => use.stream_key === owner && use.topic === rest)
          : [...contract.dispatches, ...contract.processes].some((use) => use.pool_key === owner && use.job_type === rest)
      );
      return known(rest, user === undefined ? undefined : at(user.service_key));
    }
    case "flow": {
      const flow = studio.flows.find((item) => item.key === ref.target);
      return flow === undefined ? unknown : known(flow.title, { view: "flows", flowKey: flow.key });
    }
  }
}

// docOfSymbol returns the document that mentions the symbol
// ("@method:intake.ingest_alert"): the specification of the service it
// belongs to when that mentions it, otherwise the first document that
// does, or undefined when none does.
export function docOfSymbol(studio: StudioSnapshotResult, symbol: string): string | undefined {
  const mentions = studio.design_docs.refs.filter((ref) => refToken(ref) === symbol);
  const target = symbol.slice(symbol.indexOf(":") + 1);
  const dot = target.indexOf(".");
  const own = studio.design_docs.service_docs[dot === -1 ? target : target.slice(0, dot)];
  return (mentions.find((ref) => ref.file === own) ?? mentions[0])?.file;
}
