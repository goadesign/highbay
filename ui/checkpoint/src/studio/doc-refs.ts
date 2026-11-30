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

// ResolvedRef is what a reference names: the words that show it, and the
// place it leads to. place is undefined when the design has nothing by that
// name.
export interface ResolvedRef {
  readonly label: string;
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

// docParts cuts a run of a document's text at the references the server
// found in that document. A reference is matched as written; where one is
// the beginning of another ("@service:intake" and "@service:intake_api")
// the longer one is tried first, and a match must not continue into a
// longer name.
export function docParts(text: string, refs: readonly StudioDesignDocRefItem[]): DocPart[] {
  const byToken = new Map(refs.map((ref) => [refToken(ref), ref]));
  const tokens = [...byToken.keys()].sort((a, b) => b.length - a.length);
  const parts: DocPart[] = [];
  let plain = 0;
  for (let at = text.indexOf("@"); at !== -1; at = text.indexOf("@", at + 1)) {
    const token = tokens.find((candidate) => text.startsWith(candidate, at) && !/[A-Za-z0-9_]/.test(text.charAt(at + candidate.length)));
    const ref = token === undefined ? undefined : byToken.get(token);
    if (token === undefined || ref === undefined) {
      continue;
    }
    if (at > plain) {
      parts.push(text.slice(plain, at));
    }
    parts.push(ref);
    plain = at + token.length;
    at = plain - 1;
  }
  if (plain < text.length) {
    parts.push(text.slice(plain));
  }
  return parts;
}

// resolveRef says what a reference names in the design and where it leads:
// a service, the service of a method, the calling service of a client and
// the first service that publishes an event lead to that service in the
// System (C4) view; a flow leads to the Flows view. A reference to something
// the design does not have keeps its target as its words and leads nowhere.
export function resolveRef(studio: StudioSnapshotResult, ref: Pick<StudioDesignDocRefItem, "kind" | "target">): ResolvedRef {
  const service = (key: string) => studio.service_contracts.find((contract) => contract.service_key === key);
  const at = (key: string): StudioPlace | undefined => {
    const contract = service(key);
    return contract === undefined ? undefined : { view: "system", selectedKey: contract.container_key ?? contract.service_key };
  };
  // owner is the part of a target before its first dot, rest what follows.
  const dot = ref.target.indexOf(".");
  const owner = dot === -1 ? ref.target : ref.target.slice(0, dot);
  const rest = dot === -1 ? "" : ref.target.slice(dot + 1);
  switch (ref.kind) {
    case "service":
      return { label: service(ref.target)?.title ?? ref.target, place: at(ref.target) };
    case "method":
      return {
        label: ref.target,
        place: service(owner)?.methods.some((method) => method.name === rest) === true ? at(owner) : undefined,
      };
    case "client":
      return {
        label: ref.target,
        place: service(owner)?.clients.some((client) => client.package_name === rest) === true ? at(owner) : undefined,
      };
    case "event": {
      const publisher = studio.service_contracts.find((contract) =>
        contract.publishes.some((event) => event.stream_key === owner && event.topic === rest)
      );
      return { label: rest === "" ? ref.target : rest, place: publisher === undefined ? undefined : at(publisher.service_key) };
    }
    case "flow": {
      const flow = studio.flows.find((item) => item.key === ref.target);
      return { label: flow?.title ?? ref.target, place: flow === undefined ? undefined : { view: "flows", flowKey: flow.key } };
    }
  }
}

// docOfSymbol returns the path of the first document that mentions the
// symbol ("@method:intake.ingest_alert"), or undefined when none does.
export function docOfSymbol(studio: StudioSnapshotResult, symbol: string): string | undefined {
  return studio.design_docs.refs.find((ref) => refToken(ref) === symbol)?.file;
}
