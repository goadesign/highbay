// DesignCheckLocation shows where a design check found its problem. When the
// design in view holds the document, the file name opens it at the section
// around the line, or at its top while the view shows an edit in place of the
// checked text. Otherwise the location stays plain text, so no link points at
// a file this design cannot show.
import React from "react";
import type { DesignPosition, WorkspaceAddress } from "../domain/journey";
import type { StudioSnapshot } from "../types";
import { sectionAtLine } from "./document-sections";
import { WorkspaceLink } from "./workspace-bar";

// DocumentEdits reads the person's unsent or sent edit of a design document,
// which the document view shows in place of the checked text.
export interface DocumentEdits {
  read: (file: string, checked: string) => { markdown: string } | undefined;
}

export interface DesignCheckLocationProps {
  file: string;
  line?: number;
  snapshot: StudioSnapshot;
  edits: DocumentEdits | undefined;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
}

export function DesignCheckLocation({ file, line, snapshot, edits, address, onNavigate }: DesignCheckLocationProps) {
  const markdown = snapshot.design_docs.markdown_files[file];
  const lineText = line === undefined ? "" : `, line ${line}`;
  if (markdown === undefined) return <>{` (${file}${lineText})`}</>;
  // An edit can add or rename headings, so a section of the checked text can
  // name another part of the edited text the view shows. The link then opens
  // the document at its top.
  const shown = edits?.read(file, markdown)?.markdown ?? markdown;
  const section = line === undefined || shown !== markdown ? undefined : sectionAtLine(markdown, line);
  return (
    <>
      {" ("}
      <WorkspaceLink address={address({ kind: "document", file, section })} onNavigate={onNavigate}>{file}</WorkspaceLink>
      {`${lineText})`}
    </>
  );
}
